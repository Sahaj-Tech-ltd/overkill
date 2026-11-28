package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/cost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	discordbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/discord"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plugin/pluginhost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls"
	"strings"

	_ "github.com/lib/pq"
)

var discordCmd = &cobra.Command{
	Use:   "discord",
	Short: "Run the Overkill Discord bot",
	Long: `Connect overkill to Discord using the Bot API (WebSocket gateway).

Set Discord config in [gateways.discord] section or use env vars:
  DISCORD_BOT_TOKEN (bot token from the Discord developer portal)

The bot responds to DMs unconditionally. In guild channels it only
responds when @mentioned (configurable via require_mention in config).`,
	RunE: runDiscord,
}

func runDiscord(cmd *cobra.Command, args []string) error {
	logger := log.New(os.Stderr, "[discord] ", log.LstdFlags)

	// Resolve provider.
	providerCfg, modelName := resolveProvider()
	if providerCfg == nil {
		providerCfg = detectProviderFromEnv()
	}
	if providerCfg == nil {
		return fmt.Errorf("no provider configured; set an API key env var or configure providers in config.toml")
	}

	apiKey := providerCfg.APIKey
	if apiKey == "" {
		apiKey = os.Getenv(providerEnvVar(providerCfg.Name))
	}

	prov, err := providers.NewProvider(providers.FactoryConfig{
		Name:    providerCfg.Name,
		Models:  providerCfg.ProviderModels(),
		Type:    providerCfg.Type,
		APIKey:  apiKey,
		BaseURL: providerCfg.BaseURL,
		Headers: providerCfg.Headers,
	})
	if err != nil {
		return fmt.Errorf("creating provider: %w", err)
	}

	// Tool registry.
	cwd, _ := os.Getwd()
	toolReg := tools.NewDefaultRegistry(tools.FactoryDeps{
		CWD:                   cwd,
		Sandbox:               commandSandbox(cfg, cwd),
		DisableBashValidators: !cfg.Security.BashValidatorsEnabled(),
		OuroborosWall: func() *walls.OuroborosWall {
			if cfg.Ouroboros.Enabled {
				ouroCfg := cfg.Ouroboros
				ouroKey := ouroCfg.APIKey
				if ouroKey == "" {
					ouroKey = os.Getenv(strings.ToUpper(ouroCfg.Provider) + "_API_KEY")
				}
				if ouroKey != "" && ouroCfg.Provider != "" {
					ouroProv, err := providers.NewProvider(providers.FactoryConfig{
						Name:    ouroCfg.Provider,
						Type:    ouroCfg.Provider,
						APIKey:  ouroKey,
						BaseURL: ouroCfg.BaseURL,
					})
					if err == nil {
						return walls.NewOuroborosWall(walls.OuroborosConfig{
							Enabled:      true,
							Provider:     ouroProv,
							Model:        ouroCfg.Model,
							StrictMode:   ouroCfg.StrictMode,
							SystemPrompt: ouroCfg.SystemPrompt,
						})
					}
				}
			}
			return walls.NewOuroborosWall(walls.OuroborosConfig{})
		}(),
	})

	logger.Printf("provider: %s, model: %s", providerCfg.Name, modelName)

	// Build agent.
	limits := providers.TokenLimitsFor(prov.Models(), cfg.Agent.MaxOutputTokens)
	contextWindow, outputTokens, err := limits(modelName)
	if err != nil {
		return fmt.Errorf("agent token limits: %w", err)
	}
	hookRegistry, err := loadConfiguredHooks()
	if err != nil {
		return fmt.Errorf("load user hooks: %w", err)
	}
	ag := agent.New(agent.Config{
		Provider:    prov,
		Tools:       toolReg,
		Compressors: tools.NewCompressorRegistry(),
		Hooks:       hookRegistry,
		Scanners: []security.Scanner{
			security.NewCommandScanner(
				security.WithProjectPath(cwd),
			),
			security.NewInjectionScanner(),
		},
		Tokenizer:     tokenizer.NewEstimator(),
		Steering:      agent.NewSteeringQueue(agent.SteeringDrainAll),
		Model:         modelName,
		MaxTokens:     outputTokens,
		ContextWindow: contextWindow,
		TokenLimits:   limits,
		SystemPrompt:  buildSystemPrompt(cfg),
	})
	wireSafetyWalls(ag, cfg, cwd)
	defer ag.Shutdown()
	// Plugins: tools, slash commands, context providers and event hooks.
	pluginHost, stopPlugins := startCommandPlugins(context.Background(), pluginhost.New(cfg), toolReg)
	defer stopPlugins()
	attachCommandAgent(pluginHost, ag, "discord", nil)

	// Wire goal store and cost tracker with a shared database connection.
	var sharedDB *sql.DB
	if cfg != nil && cfg.DatabaseURL != "" {
		var dbErr error
		sharedDB, dbErr = sql.Open("postgres", cfg.DatabaseURL)
		if dbErr == nil {
			defer sharedDB.Close()
			if gs, gerr := agent.NewGoalStore(sharedDB); gerr == nil {
				ag.SetGoalStore(gs)
			} else {
				logger.Printf("goal store init failed: %v", gerr)
			}
		} else {
			return fmt.Errorf("discord: open configured database: %w", dbErr)
		}
	}

	// Gateway session router.
	homeDir, _ := config.ConfigDir()
	routerPath := filepath.Join(homeDir, "gateway-router.json")
	router, err := gateway.NewSessionRouter(routerPath)
	if err != nil {
		logger.Printf("warning: session router init: %v (continuing without persistence)", err)
		router = nil
	}

	// Gateway dispatcher.
	disp := gateway.NewDispatcher(ag, router)
	wireGatewaySafety(disp, cfg)
	disp.Logger = logger
	wireGatewayRecovery(disp, ag, homeDir, cwd, sharedDB)
	attachGatewayLedger(ag)
	wireGatewayContextEngines(ag, prov, cfg, homeDir, cwd)

	// A configured usage database must initialize successfully; only the
	// deliberate no-database mode may start without a cost tracker.
	if sharedDB != nil {
		if ct, cerr := cost.NewPostgresTracker(sharedDB, cfg.Cost); cerr == nil {
			disp.CostTracker = ct
		} else {
			return fmt.Errorf("discord: initialize cost tracker: %w", cerr)
		}
	}

	// Discord bot config.
	botToken := os.Getenv("DISCORD_BOT_TOKEN")
	var allowedGuilds []string
	var allowedChannels []string
	requireMention := true // safe default: only respond when @mentioned in guilds

	if cfg != nil && cfg.Gateways.Discord.Enabled {
		if cfg.Gateways.Discord.BotToken != "" {
			botToken = cfg.Gateways.Discord.BotToken
		}
		allowedGuilds = cfg.Gateways.Discord.AllowedGuilds
		allowedChannels = cfg.Gateways.Discord.AllowedChannels
		requireMention = cfg.Gateways.Discord.RequireMention
	}

	if botToken == "" {
		return fmt.Errorf("DISCORD_BOT_TOKEN not set; pass via env var or [gateways.discord].bot_token in config")
	}

	bot := discordbot.NewBot(botToken, disp, allowedGuilds, allowedChannels, requireMention)
	bot.Logger = logger

	// Signal handling.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		logger.Printf("shutting down...")
		cancel()
	}()

	logger.Printf("starting Discord bot (require_mention=%v)", requireMention)
	if err := bot.Run(ctx); err != nil {
		return fmt.Errorf("discord bot: %w", err)
	}

	return nil
}

func init() {
	rootCmd.AddCommand(discordCmd)
}
