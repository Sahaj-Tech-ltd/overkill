package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"strings"
	"sync"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	discordbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/discord"
	matrixbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/matrix"
	mattermostbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/mattermost"
	signalbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/signal"
	slackbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/slack"
	telegrambot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/telegram"
	whatsappcloud "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/whatsapp/cloud"
	whatsappwm "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/whatsapp/whatsmeow"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls"
)

// daemonGatewayResult bundles the dispatcher + cleanups after starting
// configured gateway channels inside the daemon.
type daemonGatewayResult struct {
	Dispatcher *gateway.Dispatcher
	// wait blocks until every started gateway goroutine has returned
	// (they all exit when the start context is cancelled).
	wait func()
}

// Wait blocks until all gateway goroutines exit. Safe on nil.
func (r *daemonGatewayResult) Wait() {
	if r != nil && r.wait != nil {
		r.wait()
	}
}

// startDaemonGateways builds a minimal agent + dispatcher and starts
// all configured gateway channels. Returns the dispatcher so cron
// output can be routed through it. If no gateways are configured,
// returns nil dispatcher (shellOnFire fallback).
func startDaemonGateways(
	ctx context.Context,
	cfg *config.Config,
	database *sql.DB,
	activityFn func(),
) *daemonGatewayResult {
	return startGatewaysWithAgent(ctx, cfg, database, activityFn, nil)
}

// startGatewaysWithAgent starts the configured channels. When relay is set,
// every turn goes to it (the desktop app's Claude Code / Codex sessions) and
// no provider is needed; otherwise a minimal Overkill agent answers.
func startGatewaysWithAgent(
	ctx context.Context,
	cfg *config.Config,
	database *sql.DB,
	activityFn func(),
	relay gateway.AgentSender,
) *daemonGatewayResult {
	if cfg == nil {
		return nil
	}
	var gwWG sync.WaitGroup
	var ag gateway.AgentSender = relay
	var ownAgent *agent.Agent
	if ag == nil {
		built := buildGatewayAgent(ctx, cfg, &gwWG)
		if built == nil {
			return nil
		}
		ag = built
		ownAgent = built
	}

	// ── Session router ──
	homeDir, _ := config.ConfigDir()
	routerPath := filepath.Join(homeDir, "gateway-router.json")
	router, err := gateway.NewSessionRouter(routerPath)
	if err != nil {
		router = nil
	}

	// ── Dispatcher ──
	disp := gateway.NewDispatcher(ag, router)
	wireGatewaySafety(disp, cfg)
	disp.Logger = log.New(os.Stderr, "[gateway] ", log.LstdFlags)
	disp.ApplyGatewayLimits(gateway.GatewayLimitsCfg{
		MaxTextLen:      cfg.Gateways.MaxTextLen,
		MaxImageBytes:   cfg.Gateways.MaxImageBytes,
		RateLimitPerMin: cfg.Gateways.RateLimitPerMin,
		UpdateEveryMs:   cfg.Gateways.UpdateEveryMs,
	})
	if activityFn != nil {
		disp.OnActivity = activityFn
	}
	// /snapshot, /rollback, /snapshots and /fork for Overkill's own agent.
	// Relay turns run in the desktop app, which owns its own recovery.
	if ownAgent != nil {
		workspace, _ := os.Getwd()
		wireGatewayRecovery(disp, ownAgent, homeDir, workspace, database)
		attachGatewayLedger(ownAgent)
	}

	// ── Start configured channels ──
	if cfg.Gateways.Telegram.Enabled && cfg.Gateways.Telegram.BotToken != "" {
		gwWG.Add(1)
		go func() {
			defer gwWG.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("gateway telegram: panic: %v", r)
				}
			}()
			client := telegrambot.New(cfg.Gateways.Telegram.BotToken)
			bot := telegrambot.NewBot(client, disp, cfg.Gateways.Telegram.AllowedChats)
			bot.Logger = log.New(os.Stderr, "[telegram] ", log.LstdFlags)
			fmt.Fprintf(os.Stderr, "daemon: starting Telegram bot\n")
			if err := bot.Run(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "daemon: telegram bot exited: %v\n", err)
			}
		}()
	}

	if cfg.Gateways.Discord.Enabled && cfg.Gateways.Discord.BotToken != "" {
		gwWG.Add(1)
		go func() {
			defer gwWG.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("gateway discord: panic: %v", r)
				}
			}()
			bot := discordbot.NewBot(
				cfg.Gateways.Discord.BotToken, disp,
				cfg.Gateways.Discord.AllowedGuilds,
				cfg.Gateways.Discord.AllowedChannels,
				cfg.Gateways.Discord.RequireMention,
			)
			bot.Logger = log.New(os.Stderr, "[discord] ", log.LstdFlags)
			fmt.Fprintf(os.Stderr, "daemon: starting Discord bot\n")
			if err := bot.Run(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "daemon: discord bot exited: %v\n", err)
			}
		}()
	}

	// ── Slack ──
	if cfg.Gateways.Slack.Enabled {
		appToken := cfg.Gateways.Slack.AppToken
		if appToken == "" {
			appToken = os.Getenv("SLACK_APP_TOKEN")
		}
		botToken := cfg.Gateways.Slack.BotToken
		if botToken == "" {
			botToken = os.Getenv("SLACK_BOT_TOKEN")
		}
		if appToken != "" && botToken != "" {
			gwWG.Add(1)
			go func() {
				defer gwWG.Done()
				defer func() {
					if r := recover(); r != nil {
						log.Printf("gateway slack: panic: %v", r)
					}
				}()
				bot := slackbot.NewBot(botToken, appToken, disp, cfg.Gateways.Slack.AllowedUsers, cfg.Gateways.Slack.AllowedChannels)
				bot.Logger = log.New(os.Stderr, "[slack] ", log.LstdFlags)
				fmt.Fprintf(os.Stderr, "daemon: starting Slack bot\n")
				if err := bot.Run(ctx); err != nil {
					fmt.Fprintf(os.Stderr, "daemon: slack bot exited: %v\n", err)
				}
			}()
		} else {
			fmt.Fprintf(os.Stderr, "daemon: slack enabled but missing app_token or bot_token\n")
		}
	}

	// ── Signal ──
	if cfg.Gateways.Signal.Enabled {
		restURL := cfg.Gateways.Signal.RestAPIURL
		if restURL == "" {
			restURL = signalbot.DefaultRESTURL
		}
		gwWG.Add(1)
		go func() {
			defer gwWG.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("gateway signal: panic: %v", r)
				}
			}()
			bot := signalbot.NewBot(restURL, cfg.Gateways.Signal.Account, cfg.Gateways.Signal.AuthToken, disp)
			bot.Logger = log.New(os.Stderr, "[signal] ", log.LstdFlags)
			if cfg.Gateways.Signal.SeenTTLSec > 0 {
				bot.SeenTTL = time.Duration(cfg.Gateways.Signal.SeenTTLSec) * time.Second
			}
			fmt.Fprintf(os.Stderr, "daemon: starting Signal bot\n")
			if err := bot.Run(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "daemon: signal bot exited: %v\n", err)
			}
		}()
	}

	// ── Matrix ──
	if cfg.Gateways.Matrix.Enabled {
		hsURL := cfg.Gateways.Matrix.HomeserverURL
		if hsURL == "" {
			hsURL = "https://matrix.org"
		}
		gwWG.Add(1)
		go func() {
			defer gwWG.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("gateway matrix: panic: %v", r)
				}
			}()
			bot := matrixbot.NewBot(hsURL, cfg.Gateways.Matrix.UserID, cfg.Gateways.Matrix.AccessToken, cfg.Gateways.Matrix.Password, disp)
			bot.Logger = log.New(os.Stderr, "[matrix] ", log.LstdFlags)
			if cfg.Gateways.Matrix.SeenTTLSec > 0 {
				bot.SeenTTL = time.Duration(cfg.Gateways.Matrix.SeenTTLSec) * time.Second
			}
			if cfg.Gateways.Matrix.MemberCountTTLSec > 0 {
				bot.MemberCountTTL = time.Duration(cfg.Gateways.Matrix.MemberCountTTLSec) * time.Second
			}
			fmt.Fprintf(os.Stderr, "daemon: starting Matrix bot\n")
			if err := bot.Run(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "daemon: matrix bot exited: %v\n", err)
			}
		}()
	}

	// ── Mattermost ──
	if cfg.Gateways.Mattermost.Enabled && cfg.Gateways.Mattermost.BotToken != "" {
		gwWG.Add(1)
		go func() {
			defer gwWG.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("gateway mattermost: panic: %v", r)
				}
			}()
			bot := mattermostbot.NewBot(
				cfg.Gateways.Mattermost.ServerURL,
				cfg.Gateways.Mattermost.BotToken,
				cfg.Gateways.Mattermost.TeamName,
				disp,
			)
			bot.Logger = log.New(os.Stderr, "[mattermost] ", log.LstdFlags)
			fmt.Fprintf(os.Stderr, "daemon: starting Mattermost bot\n")
			if err := bot.Run(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "daemon: mattermost bot exited: %v\n", err)
			}
		}()
	}

	// ── Email ──
	if cfg.Gateways.Email.Enabled {
		bot, err := newEmailBot(cfg, disp)
		if err != nil {
			fmt.Fprintf(os.Stderr, "daemon: email gateway not started: %v\n", err)
		} else {
			gwWG.Add(1)
			go func() {
				defer gwWG.Done()
				defer func() {
					if r := recover(); r != nil {
						log.Printf("gateway email: panic: %v", r)
					}
				}()
				bot.Logger = log.New(os.Stderr, "[email] ", log.LstdFlags)
				fmt.Fprintf(os.Stderr, "daemon: starting email gateway\n")
				if err := bot.Run(ctx); err != nil {
					fmt.Fprintf(os.Stderr, "daemon: email gateway exited: %v\n", err)
				}
			}()
		}
	}

	// ── Teams / Google Chat / LINE / Feishu / DingTalk (chat_gateways.go) ──
	for _, cg := range buildChatGateways(cfg, disp) {
		if cg.err != nil {
			fmt.Fprintf(os.Stderr, "daemon: %s gateway not started: %v\n", cg.name, cg.err)
			continue
		}
		cg := cg
		gwWG.Add(1)
		go func() {
			defer gwWG.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("gateway %s: panic: %v", cg.name, r)
				}
			}()
			fmt.Fprintf(os.Stderr, "daemon: starting %s gateway\n", cg.name)
			runChatGateway(ctx, cg)
		}()
	}

	// ── IRC, iMessage, WeCom, QQ, Twilio (more_gateways.go) ──
	for _, g := range moreGateways {
		if !g.enabled(cfg.Gateways) {
			continue
		}
		bot, err := g.build(cfg, disp)
		if err != nil {
			fmt.Fprintf(os.Stderr, "daemon: %s gateway not started: %v\n", g.name, err)
			continue
		}
		name := g.name
		gwWG.Add(1)
		go func() {
			defer gwWG.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("gateway %s: panic: %v", name, r)
				}
			}()
			fmt.Fprintf(os.Stderr, "daemon: starting %s gateway\n", name)
			if err := bot.Run(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "daemon: %s gateway exited: %v\n", name, err)
			}
		}()
	}

	// ── WhatsApp ──
	wa, waErr := resolveWhatsApp(cfg.Gateways.WhatsApp)
	if cfg.Gateways.WhatsApp.Enabled && waErr != nil {
		fmt.Fprintf(os.Stderr, "daemon: %v\n", waErr)
	} else if cfg.Gateways.WhatsApp.Enabled {
		switch wa.Backend {
		case "whatsmeow":
			storePath := wa.StorePath
			gwWG.Add(1)
			go func() {
				defer gwWG.Done()
				defer func() {
					if r := recover(); r != nil {
						log.Printf("gateway whatsapp/whatsmeow: panic: %v", r)
					}
				}()
				bot := whatsappwm.NewBot(storePath, cfg.Gateways.WhatsApp.AllowedFrom, disp)
				bot.Logger = log.New(os.Stderr, "[whatsapp/whatsmeow] ", log.LstdFlags)
				fmt.Fprintf(os.Stderr, "daemon: starting WhatsApp (whatsmeow) bot\n")
				if err := bot.Run(ctx); err != nil {
					fmt.Fprintf(os.Stderr, "daemon: whatsapp/whatsmeow bot exited: %v\n", err)
				}
			}()
		case "cloud":
			wc := wa.Cloud
			if err := wa.check(); err == nil {
				listenAddr := wc.Listen
				gwWG.Add(1)
				go func() {
					defer gwWG.Done()
					defer func() {
						if r := recover(); r != nil {
							log.Printf("gateway whatsapp/cloud: panic: %v", r)
						}
					}()
					bot := whatsappcloud.NewBot(
						wc.PhoneNumberID, wc.AccessToken, wc.AppSecret, wc.VerifyToken,
						listenAddr, cfg.Gateways.WhatsApp.AllowedFrom, disp,
					)
					bot.Logger = log.New(os.Stderr, "[whatsapp/cloud] ", log.LstdFlags)
					if wc.SeenTTLSec > 0 {
						bot.SeenTTL = time.Duration(wc.SeenTTLSec) * time.Second
					}
					fmt.Fprintf(os.Stderr, "daemon: starting WhatsApp (cloud) bot\n")
					if err := bot.Run(ctx); err != nil {
						fmt.Fprintf(os.Stderr, "daemon: whatsapp/cloud bot exited: %v\n", err)
					}
				}()
			} else {
				fmt.Fprintf(os.Stderr, "daemon: %v\n", err)
			}
		default:
			fmt.Fprintf(os.Stderr, "daemon: whatsapp enabled but no backend set (whatsmeow|cloud)\n")
		}
	}

	return &daemonGatewayResult{Dispatcher: disp, wait: gwWG.Wait}
}

// buildGatewayAgent builds the minimal Overkill agent gateways use when no
// relay is configured. Returns nil when no provider is available.
func buildGatewayAgent(ctx context.Context, cfg *config.Config, gwWG *sync.WaitGroup) *agent.Agent {
	// ── Provider ──
	providerCfg, modelName := resolveProvider()
	if providerCfg == nil {
		providerCfg = detectProviderFromEnv()
	}
	if providerCfg == nil {
		fmt.Fprintf(os.Stderr, "daemon: no provider configured — gateway dispatch disabled\n")
		return nil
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
		fmt.Fprintf(os.Stderr, "daemon: provider init failed: %v\n", err)
		return nil
	}
	prov = applyFallbackModels(cfg, prov)

	// ── Agent (minimal) ──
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
	limits := providers.TokenLimitsFor(prov.Models(), cfg.Agent.MaxOutputTokens)
	contextWindow, outputTokens, err := limits(modelName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon: token limits: %v\n", err)
		return nil
	}
	hookRegistry, err := loadConfiguredHooks()
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon: user hooks: %v\n", err)
		return nil
	}
	ag := agent.New(agent.Config{
		Provider:    prov,
		Tools:       toolReg,
		Compressors: tools.NewCompressorRegistry(),
		Hooks:       hookRegistry,
		Scanners: []security.Scanner{
			security.NewCommandScanner(security.WithProjectPath(cwd)),
			security.NewInjectionScanner(),
		},
		Tokenizer:     tokenizer.NewEstimator(),
		Steering:      agent.NewSteeringQueue(agent.SteeringDrainAll),
		Model:         modelName,
		MaxTokens:     outputTokens,
		ContextWindow: contextWindow,
		TokenLimits:   limits,
		MaxSteps:      cfg.Agent.MaxTurns,
	})
	wireSafetyWalls(ag, cfg, cwd)
	// Plugins: the daemon's running host serves gateway agents too.
	detachPlugins := attachSharedPlugins(daemonPluginHost, toolReg, ag, "")
	gwWG.Add(1)
	go func() {
		defer gwWG.Done()
		<-ctx.Done()
		detachPlugins()
		ag.Shutdown()
	}()

	// Wire autonomy level from config when set.
	if cfg.Security.AutonomyLevel != "" {
		ag.SetAutoMode(cfg.Security.AutonomyLevel)
	}
	if home, herr := config.ConfigDir(); herr == nil {
		wireGatewayContextEngines(ag, prov, cfg, home, cwd)
	}
	return ag
}
