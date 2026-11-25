package checks

import (
	"context"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/doctor"
)

// registerMoreGatewayChecks adds settings checks (no network: shape and
// security rules only) for the IRC, iMessage, WeCom, QQ and Twilio
// gateways.
func registerMoreGatewayChecks(r *doctor.Runner, d Deps) {
	type gw struct {
		id, name, section string
		enabled           func(config.GatewayConfig) bool
		check             func(config.GatewayConfig) error
		// advice returns a warning (fix, detail) for a valid but risky
		// config, or "" and the OK detail.
		advice func(config.GatewayConfig) (fix, detail string)
	}
	list := []gw{
		{
			id: "gateway.irc_config", name: "IRC gateway settings", section: "irc",
			enabled: func(g config.GatewayConfig) bool { return g.IRC.Enabled },
			check:   func(g config.GatewayConfig) error { return g.IRC.Check() },
			advice: func(g config.GatewayConfig) (string, string) {
				if len(g.IRC.AllowedNickList()) == 0 {
					return "set allowed_nicks (and use registered nicks on a network with services)",
						"allowed_nicks is empty: anyone who can message the bot can drive the agent"
				}
				return "", "IRC gateway configured"
			},
		},
		{
			id: "gateway.imessage_config", name: "iMessage (BlueBubbles) gateway settings", section: "imessage",
			enabled: func(g config.GatewayConfig) bool { return g.IMessage.Enabled },
			check:   func(g config.GatewayConfig) error { return g.IMessage.Check() },
			advice: func(g config.GatewayConfig) (string, string) {
				return "", "iMessage gateway configured"
			},
		},
		{
			id: "gateway.wecom_config", name: "WeCom gateway settings", section: "wecom",
			enabled: func(g config.GatewayConfig) bool { return g.WeCom.Enabled },
			check:   func(g config.GatewayConfig) error { return g.WeCom.Check() },
			advice: func(g config.GatewayConfig) (string, string) {
				return "", "WeCom gateway configured (callback path /wecom/callback on " + g.WeCom.Resolved().Listen + ")"
			},
		},
		{
			id: "gateway.qq_config", name: "QQ bot gateway settings", section: "qq",
			enabled: func(g config.GatewayConfig) bool { return g.QQ.Enabled },
			check:   func(g config.GatewayConfig) error { return g.QQ.Check() },
			advice: func(g config.GatewayConfig) (string, string) {
				if len(g.QQ.AllowedUserList()) == 0 && !g.QQ.Sandbox {
					return "set allowed_users to your openid (the gateway logs ignored ids)",
						"allowed_users is empty: every QQ user who can message the bot can drive the agent"
				}
				return "", "QQ bot gateway configured"
			},
		},
		{
			id: "gateway.twilio_config", name: "Twilio gateway settings", section: "twilio",
			enabled: func(g config.GatewayConfig) bool { return g.Twilio.Enabled },
			check:   func(g config.GatewayConfig) error { return g.Twilio.Check() },
			advice: func(g config.GatewayConfig) (string, string) {
				t := g.Twilio.Resolved()
				return "", "Twilio gateway configured (webhooks " + t.PublicURL + "/twilio/sms and /twilio/voice)"
			},
		},
	}
	for _, g := range list {
		g := g
		r.Register(doctor.SubsystemCheck{
			ID:       g.id,
			Name:     g.name,
			Category: doctor.CatBackend,
			Fn: func(ctx context.Context) doctor.Result {
				if d.Cfg == nil || !g.enabled(d.Cfg.Gateways) {
					return skip(g.name + ": not configured")
				}
				if err := g.check(d.Cfg.Gateways); err != nil {
					return warnf("fix [gateways."+g.section+"] in config.toml; the gateway will not start", "%v", err)
				}
				fix, detail := g.advice(d.Cfg.Gateways)
				if fix != "" {
					return warnf(fix, "%s", detail)
				}
				return okf("%s", detail)
			},
		})
	}
}
