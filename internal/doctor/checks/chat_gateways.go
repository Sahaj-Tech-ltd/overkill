package checks

import (
	"context"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/doctor"
)

// registerChatGatewayChecks adds settings checks (no network) for the
// Teams, Google Chat, LINE, Feishu/Lark and DingTalk gateways and for the
// shared webhook listener.
func registerChatGatewayChecks(r *doctor.Runner, d Deps) {
	type gw struct {
		id, name, section string
		enabled           func(*config.Config) bool
		check             func(*config.Config) error
		allowed           func(*config.Config) string
		extra             func(*config.Config) (warn, fix string)
		ok                func(*config.Config) string
	}
	gws := []gw{
		{
			id: "gateway.teams_config", name: "Microsoft Teams gateway settings", section: "teams",
			enabled: func(c *config.Config) bool { return c.Gateways.Teams.Enabled },
			check:   func(c *config.Config) error { return c.Gateways.Teams.Check() },
			allowed: func(c *config.Config) string { return c.Gateways.Teams.AllowedUsers },
			ok: func(c *config.Config) string {
				return "Teams gateway configured; messaging endpoint https://<public-host>/teams"
			},
		},
		{
			id: "gateway.googlechat_config", name: "Google Chat gateway settings", section: "googlechat",
			enabled: func(c *config.Config) bool { return c.Gateways.GoogleChat.Enabled },
			check:   func(c *config.Config) error { return c.Gateways.GoogleChat.Check() },
			allowed: func(c *config.Config) string { return c.Gateways.GoogleChat.AllowedUsers },
			extra: func(c *config.Config) (string, string) {
				g := c.Gateways.GoogleChat.Resolved()
				if g.ServiceAccountJSON == "" {
					return "no service_account_json: answers slower than ~25 s and notifications cannot be delivered",
						"paste the Chat app's service account JSON key into service_account_json"
				}
				if strings.HasPrefix(g.Audience, "https://") && g.AddonEmail == "" {
					return "audience is the endpoint URL: any Chat app pointed at this URL gets tokens the gateway accepts",
						"set the Chat app's authentication audience to the project number and use that here"
				}
				return "", ""
			},
			ok: func(c *config.Config) string {
				return "Google Chat gateway configured; HTTP endpoint https://<public-host>/googlechat"
			},
		},
		{
			id: "gateway.line_config", name: "LINE gateway settings", section: "line",
			enabled: func(c *config.Config) bool { return c.Gateways.Line.Enabled },
			check:   func(c *config.Config) error { return c.Gateways.Line.Check() },
			allowed: func(c *config.Config) string { return c.Gateways.Line.AllowedUsers },
			ok: func(c *config.Config) string {
				return "LINE gateway configured; webhook URL https://<public-host>/line"
			},
		},
		{
			id: "gateway.feishu_config", name: "Feishu/Lark gateway settings", section: "feishu",
			enabled: func(c *config.Config) bool { return c.Gateways.Feishu.Enabled },
			check:   func(c *config.Config) error { return c.Gateways.Feishu.Check() },
			allowed: func(c *config.Config) string { return c.Gateways.Feishu.AllowedUsers },
			extra: func(c *config.Config) (string, string) {
				if c.Gateways.Feishu.Resolved().EncryptKey == "" {
					return "no encrypt_key: events are authenticated by the plaintext verification token only",
						"set an Encrypt Key in the Feishu console and in encrypt_key"
				}
				return "", ""
			},
			ok: func(c *config.Config) string {
				return "Feishu/Lark gateway configured; request URL https://<public-host>/feishu"
			},
		},
		{
			id: "gateway.dingtalk_config", name: "DingTalk gateway settings", section: "dingtalk",
			enabled: func(c *config.Config) bool { return c.Gateways.DingTalk.Enabled },
			check:   func(c *config.Config) error { return c.Gateways.DingTalk.Check() },
			allowed: func(c *config.Config) string { return c.Gateways.DingTalk.AllowedUsers },
			ok: func(c *config.Config) string {
				return "DingTalk gateway configured (Stream mode, no public URL needed)"
			},
		},
	}
	for _, g := range gws {
		g := g
		r.Register(doctor.SubsystemCheck{
			ID:       g.id,
			Name:     g.name,
			Category: doctor.CatBackend,
			Fn: func(ctx context.Context) doctor.Result {
				if d.Cfg == nil || !g.enabled(d.Cfg) {
					return skip(g.name + ": gateway not configured")
				}
				if err := g.check(d.Cfg); err != nil {
					return warnf("fix [gateways."+g.section+"] in config.toml; the gateway will not start", "%v", err)
				}
				if g.extra != nil {
					if warn, fix := g.extra(d.Cfg); warn != "" {
						return warnf(fix, "%s", warn)
					}
				}
				if len(config.AllowedUserSet(g.allowed(d.Cfg))) == 0 {
					return warnf("list the user IDs allowed to drive the agent in allowed_users",
						"allowed_users is empty: anyone who can message the bot can drive the agent")
				}
				return okf("%s", g.ok(d.Cfg))
			},
		})
	}

	r.Register(doctor.SubsystemCheck{
		ID:       "gateway.webhook_listener",
		Name:     "Webhook listener",
		Category: doctor.CatBackend,
		Fn: func(ctx context.Context) doctor.Result {
			if d.Cfg == nil || len(d.Cfg.Gateways.WebhookGatewaysEnabled()) == 0 {
				return skip("no webhook gateway enabled")
			}
			g := d.Cfg.Gateways
			if err := g.CheckWebhookListen(); err != nil {
				return warnf("set [gateways] webhook_listen = \"127.0.0.1:8789\"", "%v", err)
			}
			if !g.WebhookListenIsLoopback() {
				return warnf("bind 127.0.0.1 and publish the port with a tunnel or reverse proxy that terminates HTTPS",
					"webhook_listen %s is reachable from the network without TLS", g.WebhookListenAddr())
			}
			return okf("webhook listener on %s serving %s; publish it over HTTPS (Cloudflare Tunnel, Tailscale Funnel, ngrok)",
				g.WebhookListenAddr(), strings.Join(g.WebhookGatewaysEnabled(), ", "))
		},
	})
}
