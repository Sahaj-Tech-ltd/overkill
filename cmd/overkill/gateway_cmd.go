package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/daemon"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

var (
	gatewayListOnly bool
	gatewayForce    bool
)

var gatewayCmd = &cobra.Command{
	Use:   "gateway",
	Short: "Run all configured messaging gateways",
	Long: `Runs every enabled messaging gateway (Telegram, Discord, Slack,
Signal, Matrix, Mattermost, email, WhatsApp) in one foreground process, sharing a
single agent and dispatcher. This is the same startup path the daemon uses,
so do not run it while 'overkill daemon' is up (both would poll the same bot
accounts); it refuses to start when a daemon is reachable unless --force.

Press Ctrl+C to stop all gateways.

  overkill gateway          run all enabled gateways
  overkill gateway --list   only print which gateways are configured

IRC, iMessage (BlueBubbles), WeCom, QQ and Twilio run here too.

The HTTP sidecar bridge runs separately: overkill bridge.`,
	RunE: runGateway,
}

// configuredGateways mirrors the enable conditions in startDaemonGateways so
// --list reports exactly what `overkill gateway` would start.
func configuredGateways(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	g := cfg.Gateways
	var out []string
	if g.Telegram.Enabled && g.Telegram.BotToken != "" {
		out = append(out, "telegram")
	}
	if g.Discord.Enabled && g.Discord.BotToken != "" {
		out = append(out, "discord")
	}
	if g.Slack.Enabled {
		appToken, botToken := g.Slack.AppToken, g.Slack.BotToken
		if appToken == "" {
			appToken = os.Getenv("SLACK_APP_TOKEN")
		}
		if botToken == "" {
			botToken = os.Getenv("SLACK_BOT_TOKEN")
		}
		if appToken != "" && botToken != "" {
			out = append(out, "slack")
		}
	}
	if g.Signal.Enabled {
		out = append(out, "signal")
	}
	if g.Matrix.Enabled {
		out = append(out, "matrix")
	}
	if g.Mattermost.Enabled && g.Mattermost.BotToken != "" {
		out = append(out, "mattermost")
	}
	if g.Email.Enabled && g.Email.Check() == nil {
		out = append(out, "email")
	}
	out = append(out, configuredChatGateways(cfg)...)
	for _, m := range moreGateways {
		if m.enabled(g) && m.check(g) == nil {
			out = append(out, m.name)
		}
	}
	if g.WhatsApp.Enabled {
		switch g.WhatsApp.Backend {
		case "whatsmeow":
			out = append(out, "whatsapp (whatsmeow)")
		case "cloud":
			if g.WhatsApp.Cloud.PhoneNumberID != "" && g.WhatsApp.Cloud.AccessToken != "" {
				out = append(out, "whatsapp (cloud)")
			}
		}
	}
	return out
}

var gatewayRelay string

func runGateway(cmd *cobra.Command, args []string) error {
	cfg, err := config.Load("")
	if err != nil {
		return fmt.Errorf("gateway: config: %w", err)
	}

	available := configuredGateways(cfg)
	// An enabled but invalid email section (e.g. empty allowed_senders)
	// is a hard error rather than a silently skipped gateway.
	var emailErr error
	if cfg.Gateways.Email.Enabled {
		emailErr = cfg.Gateways.Email.Check()
	}
	// Same for Teams / Google Chat / LINE / Feishu / DingTalk.
	chatErrs := chatGatewayErrors(cfg)
	moreErrs := moreGatewayErrors(cfg)
	if gatewayListOnly {
		if emailErr != nil {
			fmt.Printf("Email gateway enabled but not startable: %v\n", emailErr)
		}
		for _, err := range chatErrs {
			fmt.Printf("Gateway enabled but not startable: %v\n", err)
		}
		if s := webhookListenerSummary(cfg); s != "" {
			fmt.Println(s)
		}
		for _, err := range moreErrs {
			fmt.Printf("Gateway enabled but not startable: %v\n", err)
		}
		if len(available) == 0 {
			fmt.Println("No gateways enabled. Set enabled = true and tokens under [gateways.*].")
		} else {
			fmt.Printf("Configured gateways: %s\n", strings.Join(available, ", "))
		}
		if cfg.Gateways.Bridge.Enabled {
			fmt.Println("Bridge sidecar enabled (run separately: overkill bridge).")
		}
		return nil
	}
	if emailErr != nil {
		return fmt.Errorf("gateway: email: %w", emailErr)
	}
	if all := append(chatErrs, moreErrs...); len(all) > 0 {
		return fmt.Errorf("gateway: %w", errors.Join(all...))
	}
	if len(available) == 0 {
		return errors.New("gateway: no gateways enabled (set enabled = true and tokens under [gateways.*]; see --list)")
	}

	if !gatewayForce && daemonReachable() {
		return errors.New("gateway: the overkill daemon is running and already starts configured gateways; stop it first or pass --force")
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var relay gateway.AgentSender
	if gatewayRelay != "" {
		r, err := gateway.NewRelayAgent(gatewayRelay, os.Getenv("OVERKILL_GATEWAY_RELAY_TOKEN"))
		if err != nil {
			return fmt.Errorf("gateway: %w", err)
		}
		relay = r
		fmt.Println("Replies come from the Overkill desktop app's agent sessions.")
	}
	result := startGatewaysWithAgent(ctx, cfg, nil, nil, relay)
	if result == nil {
		return errors.New("gateway: startup failed (no provider configured or provider init failed; see messages above)")
	}
	fmt.Printf("%s✓ gateways running: %s%s\n", colorGreen, strings.Join(available, ", "), colorReset)
	fmt.Println("Press Ctrl+C to stop.")

	<-ctx.Done()
	fmt.Println("\nStopping gateways...")
	done := make(chan struct{})
	go func() { result.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		fmt.Fprintln(os.Stderr, "gateway: some gateways did not stop within 10s; exiting anyway")
	}
	return nil
}

// daemonReachable reports whether a daemon answers on its RPC socket.
func daemonReachable() bool {
	path, err := daemon.SocketPath()
	if err != nil {
		return false
	}
	_, err = daemon.NewClient(path).WithTimeout(500*time.Millisecond).Call("ping", nil)
	return err == nil
}

func init() {
	gatewayCmd.Flags().BoolVar(&gatewayListOnly, "list", false, "only print configured gateways, do not start them")
	gatewayCmd.Flags().BoolVar(&gatewayForce, "force", false, "start even if a running daemon was detected")
	gatewayCmd.Flags().StringVar(&gatewayRelay, "relay", "", "send every turn to this loopback relay (the desktop app) instead of Overkill's own agent; token in OVERKILL_GATEWAY_RELAY_TOKEN")
	rootCmd.AddCommand(gatewayCmd)
}
