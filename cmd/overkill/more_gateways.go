package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	imessagebot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/imessage"
	ircbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/irc"
	qqbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/qq"
	twiliobot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/twilio"
	wecombot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/wecom"
)

// The IRC, iMessage (BlueBubbles), WeCom, QQ and Twilio gateways are
// registered through this table so the shared wiring (hub, daemon,
// `overkill gateway`, notify poller) only needs one loop each.
type moreGateway struct {
	name    string
	enabled func(config.GatewayConfig) bool
	check   func(config.GatewayConfig) error
	build   func(*config.Config, *gateway.Dispatcher) (gateway.Channel, error)
	// notifyTarget returns the configured push target ("" = none).
	notifyTarget func(config.GatewayConfig) string
	// sendOnly: a bot built with a nil dispatcher can Notify without Run
	// (REST senders). IRC needs its live connection, so it is false.
	sendOnly bool
}

var moreGateways = []moreGateway{
	{
		name:         "irc",
		enabled:      func(g config.GatewayConfig) bool { return g.IRC.Enabled },
		check:        func(g config.GatewayConfig) error { return g.IRC.Check() },
		build:        func(c *config.Config, d *gateway.Dispatcher) (gateway.Channel, error) { return newIRCBot(c, d) },
		notifyTarget: func(g config.GatewayConfig) string { return g.IRC.Resolved().NotifyTarget },
	},
	{
		name:         "imessage",
		enabled:      func(g config.GatewayConfig) bool { return g.IMessage.Enabled },
		check:        func(g config.GatewayConfig) error { return g.IMessage.Check() },
		build:        func(c *config.Config, d *gateway.Dispatcher) (gateway.Channel, error) { return newIMessageBot(c, d) },
		notifyTarget: func(g config.GatewayConfig) string { return g.IMessage.Resolved().NotifyHandle },
		sendOnly:     true,
	},
	{
		name:         "wecom",
		enabled:      func(g config.GatewayConfig) bool { return g.WeCom.Enabled },
		check:        func(g config.GatewayConfig) error { return g.WeCom.Check() },
		build:        func(c *config.Config, d *gateway.Dispatcher) (gateway.Channel, error) { return newWeComBot(c, d) },
		notifyTarget: func(g config.GatewayConfig) string { return g.WeCom.Resolved().NotifyUser },
		sendOnly:     true,
	},
	{
		name:         "qq",
		enabled:      func(g config.GatewayConfig) bool { return g.QQ.Enabled },
		check:        func(g config.GatewayConfig) error { return g.QQ.Check() },
		build:        func(c *config.Config, d *gateway.Dispatcher) (gateway.Channel, error) { return newQQBot(c, d) },
		notifyTarget: func(g config.GatewayConfig) string { return g.QQ.Resolved().NotifyUser },
		sendOnly:     true,
	},
	{
		name:         "twilio",
		enabled:      func(g config.GatewayConfig) bool { return g.Twilio.Enabled },
		check:        func(g config.GatewayConfig) error { return g.Twilio.Check() },
		build:        func(c *config.Config, d *gateway.Dispatcher) (gateway.Channel, error) { return newTwilioBot(c, d) },
		notifyTarget: func(g config.GatewayConfig) string { return g.Twilio.Resolved().NotifyNumber },
		sendOnly:     true,
	},
}

func init() {
	// These channels have direct messages, so their senders can be paired.
	pairingChannels = append(pairingChannels, "irc", "imessage", "wecom", "qq", "twilio")
}

// moreGatewayErrors returns "name: error" for each enabled section that
// fails its Check (an enabled but invalid section is a hard error for
// `overkill gateway`, like email).
func moreGatewayErrors(cfg *config.Config) []error {
	var out []error
	if cfg == nil {
		return out
	}
	for _, g := range moreGateways {
		if g.enabled(cfg.Gateways) {
			if err := g.check(cfg.Gateways); err != nil {
				out = append(out, fmt.Errorf("%s: %w", g.name, err))
			}
		}
	}
	return out
}

func gatewayLogger(name string) *log.Logger {
	return log.New(os.Stderr, "["+name+"] ", log.LstdFlags)
}

// newIRCBot builds the IRC gateway from [gateways.irc].
func newIRCBot(cfg *config.Config, d *gateway.Dispatcher) (*ircbot.Bot, error) {
	c := cfg.Gateways.IRC
	if err := c.Check(); err != nil {
		return nil, err
	}
	r := c.Resolved()
	b, err := ircbot.NewBot(ircbot.Config{
		Server:         r.Server,
		Port:           r.Port,
		TLS:            r.TLS,
		Nick:           r.Nick,
		SASLUser:       r.SASLUser,
		SASLPassword:   r.SASLPassword,
		Channels:       r.ChannelList(),
		RequireMention: r.RequireMention,
		AllowedNicks:   r.AllowedNickList(),
		MaxTextLen:     cfg.Gateways.MaxTextLen,
	}, d)
	if err != nil {
		return nil, err
	}
	b.Logger = gatewayLogger("irc")
	return b, nil
}

// imessageStateFile records the last handled BlueBubbles message.
const imessageStateFile = "gateway-imessage-state.json"

// newIMessageBot builds the iMessage (BlueBubbles) gateway.
func newIMessageBot(cfg *config.Config, d *gateway.Dispatcher) (*imessagebot.Bot, error) {
	c := cfg.Gateways.IMessage
	if err := c.Check(); err != nil {
		return nil, err
	}
	r := c.Resolved()
	home, err := config.ConfigDir()
	if err != nil {
		return nil, fmt.Errorf("imessage: overkill home: %w", err)
	}
	b, err := imessagebot.NewBot(imessagebot.Config{
		ServerURL:      r.ServerURL,
		Password:       r.Password,
		PollInterval:   time.Duration(r.PollSeconds) * time.Second,
		AllowedHandles: r.AllowedHandleList(),
		StatePath:      filepath.Join(home, imessageStateFile),
		MaxTextLen:     cfg.Gateways.MaxTextLen,
	}, d)
	if err != nil {
		return nil, err
	}
	b.Logger = gatewayLogger("imessage")
	return b, nil
}

// newWeComBot builds the WeCom gateway (callback server on r.Listen).
func newWeComBot(cfg *config.Config, d *gateway.Dispatcher) (*wecombot.Bot, error) {
	c := cfg.Gateways.WeCom
	if err := c.Check(); err != nil {
		return nil, err
	}
	r := c.Resolved()
	b, err := wecombot.NewBot(wecombot.Config{
		CorpID:         r.CorpID,
		CorpSecret:     r.CorpSecret,
		AgentID:        r.AgentID,
		Token:          r.Token,
		EncodingAESKey: r.EncodingAESKey,
		Listen:         r.Listen,
		AllowedUsers:   r.AllowedUserList(),
		MaxTextLen:     cfg.Gateways.MaxTextLen,
	}, d)
	if err != nil {
		return nil, err
	}
	b.Logger = gatewayLogger("wecom")
	return b, nil
}

// newQQBot builds the QQ official bot gateway (WebSocket).
func newQQBot(cfg *config.Config, d *gateway.Dispatcher) (*qqbot.Bot, error) {
	c := cfg.Gateways.QQ
	if err := c.Check(); err != nil {
		return nil, err
	}
	r := c.Resolved()
	b, err := qqbot.NewBot(qqbot.Config{
		AppID:        r.AppID,
		ClientSecret: r.ClientSecret,
		Sandbox:      r.Sandbox,
		AllowedUsers: r.AllowedUserList(),
		MaxTextLen:   cfg.Gateways.MaxTextLen,
	}, d)
	if err != nil {
		return nil, err
	}
	b.Logger = gatewayLogger("qq")
	return b, nil
}

// newTwilioBot builds the Twilio SMS/voice gateway (webhooks on r.Listen).
func newTwilioBot(cfg *config.Config, d *gateway.Dispatcher) (*twiliobot.Bot, error) {
	c := cfg.Gateways.Twilio
	if err := c.Check(); err != nil {
		return nil, err
	}
	r := c.Resolved()
	b, err := twiliobot.NewBot(twiliobot.Config{
		AccountSID:     r.AccountSID,
		AuthToken:      r.AuthToken,
		PhoneNumber:    r.PhoneNumber,
		PublicURL:      r.PublicURL,
		AllowedNumbers: r.AllowedNumberList(),
		Voice:          r.Voice,
		VoiceName:      r.VoiceName,
		MaxCallLength:  time.Duration(r.MaxCallMinutes) * time.Minute,
		Listen:         r.Listen,
		MaxTextLen:     cfg.Gateways.MaxTextLen,
	}, d)
	if err != nil {
		return nil, err
	}
	b.Logger = gatewayLogger("twilio")
	return b, nil
}
