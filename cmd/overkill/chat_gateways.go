package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	dingtalkbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/dingtalk"
	feishubot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/feishu"
	googlechatbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/googlechat"
	linebot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/line"
	teamsbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/teams"
)

// The Teams, Google Chat, LINE, Feishu/Lark and DingTalk gateways. Each
// builder validates its [gateways.<name>] section with Check() and does
// not listen or connect; Run does. The webhook ones share the listener on
// [gateways] webhook_listen.

func init() {
	pairingChannels = append(pairingChannels, "teams", "googlechat", "line", "feishu", "dingtalk")
}

// chatGatewayBot is what every one of these gateways implements.
type chatGatewayBot interface {
	gateway.Channel
	gateway.Notifier
}

// chatGateway is one configured gateway: its bot (nil when the section is
// invalid) or the reason it cannot start, plus its notify target.
type chatGateway struct {
	name   string
	bot    chatGatewayBot
	err    error
	notify string // notify target ("" = none)
}

// webhookListener returns the shared listener for cfg's webhook_listen.
func webhookListener(cfg *config.Config) *gateway.WebhookListener {
	l := gateway.SharedWebhookListener(cfg.Gateways.WebhookListenAddr())
	l.Logger = log.New(os.Stderr, "[webhooks] ", log.LstdFlags)
	return l
}

func newTeamsBot(cfg *config.Config, d *gateway.Dispatcher) (*teamsbot.Bot, error) {
	t := cfg.Gateways.Teams
	if err := t.Check(); err != nil {
		return nil, err
	}
	r := t.Resolved()
	return teamsbot.NewBot(teamsbot.Config{
		AppID:          r.AppID,
		AppPassword:    r.AppPassword,
		TenantID:       r.TenantID,
		RequireMention: r.RequireMention,
		AllowedUsers:   config.AllowedUserSet(r.AllowedUsers),
		Listener:       webhookListener(cfg),
		MaxTextLen:     cfg.Gateways.MaxTextLen,
	}, d)
}

func newGoogleChatBot(cfg *config.Config, d *gateway.Dispatcher) (*googlechatbot.Bot, error) {
	g := cfg.Gateways.GoogleChat
	if err := g.Check(); err != nil {
		return nil, err
	}
	r := g.Resolved()
	allowed := map[string]bool{}
	for u := range config.AllowedUserSet(r.AllowedUsers) {
		if strings.Contains(u, "@") {
			u = strings.ToLower(u)
		}
		allowed[u] = true
	}
	return googlechatbot.NewBot(googlechatbot.Config{
		ServiceAccountJSON: r.ServiceAccountJSON,
		Audience:           r.Audience,
		AddonEmail:         r.AddonEmail,
		AllowedUsers:       allowed,
		Listener:           webhookListener(cfg),
		MaxTextLen:         cfg.Gateways.MaxTextLen,
	}, d)
}

func newLineBot(cfg *config.Config, d *gateway.Dispatcher) (*linebot.Bot, error) {
	l := cfg.Gateways.Line
	if err := l.Check(); err != nil {
		return nil, err
	}
	r := l.Resolved()
	return linebot.NewBot(linebot.Config{
		ChannelSecret:      r.ChannelSecret,
		ChannelAccessToken: r.ChannelAccessToken,
		RequireMention:     r.RequireMention,
		AllowedUsers:       config.AllowedUserSet(r.AllowedUsers),
		Listener:           webhookListener(cfg),
		MaxTextLen:         cfg.Gateways.MaxTextLen,
		MaxImageBytes:      cfg.Gateways.MaxImageBytes,
	}, d)
}

func newFeishuBot(cfg *config.Config, d *gateway.Dispatcher) (*feishubot.Bot, error) {
	f := cfg.Gateways.Feishu
	if err := f.Check(); err != nil {
		return nil, err
	}
	r := f.Resolved()
	return feishubot.NewBot(feishubot.Config{
		AppID:             r.AppID,
		AppSecret:         r.AppSecret,
		VerificationToken: r.VerificationToken,
		EncryptKey:        r.EncryptKey,
		Domain:            r.Domain,
		RequireMention:    r.RequireMention,
		AllowedUsers:      config.AllowedUserSet(r.AllowedUsers),
		Listener:          webhookListener(cfg),
		MaxTextLen:        cfg.Gateways.MaxTextLen,
	}, d)
}

func newDingTalkBot(cfg *config.Config, d *gateway.Dispatcher) (*dingtalkbot.Bot, error) {
	k := cfg.Gateways.DingTalk
	if err := k.Check(); err != nil {
		return nil, err
	}
	r := k.Resolved()
	return dingtalkbot.NewBot(dingtalkbot.Config{
		ClientID:       r.ClientID,
		ClientSecret:   r.ClientSecret,
		RobotCode:      r.RobotCode,
		RequireMention: r.RequireMention,
		AllowedUsers:   config.AllowedUserSet(r.AllowedUsers),
		MaxTextLen:     cfg.Gateways.MaxTextLen,
	}, d)
}

// buildChatGateways builds every enabled gateway of this family. Bots get
// a stderr logger named after the gateway.
func buildChatGateways(cfg *config.Config, d *gateway.Dispatcher) []chatGateway {
	if cfg == nil {
		return nil
	}
	g := cfg.Gateways
	var out []chatGateway
	add := func(name, notify string, build func() (chatGatewayBot, error)) {
		cg := chatGateway{name: name, notify: strings.TrimSpace(notify)}
		cg.bot, cg.err = build()
		if cg.err == nil {
			setBotLogger(cg.bot, log.New(os.Stderr, "["+name+"] ", log.LstdFlags))
		} else {
			cg.bot = nil
		}
		out = append(out, cg)
	}
	if g.Teams.Enabled {
		add("teams", g.Teams.NotifyConversationID, func() (chatGatewayBot, error) {
			b, err := newTeamsBot(cfg, d)
			if err != nil {
				return nil, err
			}
			return b, nil
		})
	}
	if g.GoogleChat.Enabled {
		add("googlechat", g.GoogleChat.NotifySpace, func() (chatGatewayBot, error) {
			b, err := newGoogleChatBot(cfg, d)
			if err != nil {
				return nil, err
			}
			return b, nil
		})
	}
	if g.Line.Enabled {
		add("line", g.Line.NotifyTo, func() (chatGatewayBot, error) {
			b, err := newLineBot(cfg, d)
			if err != nil {
				return nil, err
			}
			return b, nil
		})
	}
	if g.Feishu.Enabled {
		add("feishu", g.Feishu.NotifyChatID, func() (chatGatewayBot, error) {
			b, err := newFeishuBot(cfg, d)
			if err != nil {
				return nil, err
			}
			return b, nil
		})
	}
	if g.DingTalk.Enabled {
		add("dingtalk", g.DingTalk.NotifyTo, func() (chatGatewayBot, error) {
			b, err := newDingTalkBot(cfg, d)
			if err != nil {
				return nil, err
			}
			return b, nil
		})
	}
	return out
}

func setBotLogger(b chatGatewayBot, l *log.Logger) {
	switch v := b.(type) {
	case *teamsbot.Bot:
		v.Logger = l
	case *googlechatbot.Bot:
		v.Logger = l
	case *linebot.Bot:
		v.Logger = l
	case *feishubot.Bot:
		v.Logger = l
	case *dingtalkbot.Bot:
		v.Logger = l
	}
}

// chatGatewayErrors returns "name: reason" for every enabled gateway of
// this family whose section is invalid (they are hard errors for
// `overkill gateway`, like an invalid email section). It also checks
// webhook_listen when a webhook gateway is enabled.
func chatGatewayErrors(cfg *config.Config) []error {
	if cfg == nil {
		return nil
	}
	g := cfg.Gateways
	var errs []error
	for _, s := range []struct {
		name    string
		enabled bool
		check   func() error
	}{
		{"teams", g.Teams.Enabled, g.Teams.Check},
		{"googlechat", g.GoogleChat.Enabled, g.GoogleChat.Check},
		{"line", g.Line.Enabled, g.Line.Check},
		{"feishu", g.Feishu.Enabled, g.Feishu.Check},
		{"dingtalk", g.DingTalk.Enabled, g.DingTalk.Check},
	} {
		if s.enabled {
			if err := s.check(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", s.name, err))
			}
		}
	}
	if len(g.WebhookGatewaysEnabled()) > 0 {
		if err := g.CheckWebhookListen(); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// configuredChatGateways lists the startable gateways of this family for
// `overkill gateway --list` and the startup banner.
func configuredChatGateways(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	g := cfg.Gateways
	var out []string
	if g.Teams.Enabled && g.Teams.Check() == nil {
		out = append(out, "teams")
	}
	if g.GoogleChat.Enabled && g.GoogleChat.Check() == nil {
		out = append(out, "googlechat")
	}
	if g.Line.Enabled && g.Line.Check() == nil {
		out = append(out, "line")
	}
	if g.Feishu.Enabled && g.Feishu.Check() == nil {
		out = append(out, "feishu")
	}
	if g.DingTalk.Enabled && g.DingTalk.Check() == nil {
		out = append(out, "dingtalk")
	}
	return out
}

// webhookListenerSummary describes the shared listener for --list, e.g.
// "Webhook listener 127.0.0.1:8789: teams /teams, line /line". Empty when
// no webhook gateway is enabled.
func webhookListenerSummary(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	paths := map[string]string{
		"teams": teamsbot.DefaultPath, "googlechat": googlechatbot.DefaultPath,
		"line": linebot.DefaultPath, "feishu": feishubot.DefaultPath,
	}
	var parts []string
	for _, name := range cfg.Gateways.WebhookGatewaysEnabled() {
		parts = append(parts, name+" "+paths[name])
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("Webhook listener %s (publish it over HTTPS with a tunnel or reverse proxy): %s",
		cfg.Gateways.WebhookListenAddr(), strings.Join(parts, ", "))
}

// runChatGateway runs cg.bot until ctx is cancelled, restarting it with
// backoff (5s doubling to 2 min) when Run fails, e.g. because the webhook
// port is taken.
func runChatGateway(ctx context.Context, cg chatGateway) {
	delay := 5 * time.Second
	for {
		err := cg.bot.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		fmt.Fprintf(os.Stderr, "daemon: %s gateway exited: %v; restarting in %v\n", cg.name, err, delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay *= 2; delay > 2*time.Minute {
			delay = 2 * time.Minute
		}
	}
}

// chatNotifySenders returns a notify sender for every gateway of this
// family with a notify target. It uses the running bot when the hub has
// one and otherwise a send-only bot built from the config (builders never
// listen or connect).
func chatNotifySenders(cfg *config.Config, bots notifyBots, logger *log.Logger) []notifySender {
	if cfg == nil {
		return nil
	}
	g := cfg.Gateways
	targets := []struct {
		name, target string
		enabled      bool
	}{
		{"teams", g.Teams.NotifyConversationID, g.Teams.Enabled},
		{"googlechat", g.GoogleChat.NotifySpace, g.GoogleChat.Enabled},
		{"line", g.Line.NotifyTo, g.Line.Enabled},
		{"feishu", g.Feishu.NotifyChatID, g.Feishu.Enabled},
		{"dingtalk", g.DingTalk.NotifyTo, g.DingTalk.Enabled},
	}
	var built map[string]chatGateway
	var out []notifySender
	for _, t := range targets {
		target := strings.TrimSpace(t.target)
		if target == "" {
			continue
		}
		if !t.enabled {
			logger.Printf("notify-poller: %s notify target set but the gateway is disabled; skipping", t.name)
			continue
		}
		notifier := bots.chatNotifiers[t.name]
		if notifier == nil {
			if built == nil {
				built = map[string]chatGateway{}
				for _, cg := range buildChatGateways(cfg, nil) {
					built[cg.name] = cg
				}
			}
			cg := built[t.name]
			if cg.err != nil || cg.bot == nil {
				logger.Printf("notify-poller: %s notify target set but config invalid: %v", t.name, cg.err)
				continue
			}
			notifier = cg.bot
		}
		name := t.name
		out = append(out, notifySender{
			name: name,
			send: func(ctx context.Context, text string) error {
				return notifier.Notify(ctx, target, text)
			},
		})
		logger.Printf("notify-poller: %s to %s", name, target)
	}
	return out
}
