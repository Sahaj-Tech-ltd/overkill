package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

func validMoreGatewaysConfig() *config.Config {
	cfg := config.Default()
	g := &cfg.Gateways
	g.IRC = config.DefaultIRCConfig()
	g.IRC.Enabled, g.IRC.Server, g.IRC.Nick, g.IRC.Channels = true, "irc.example.com", "overkill", "#dev"
	g.IMessage = config.IMessageConfig{Enabled: true, ServerURL: "https://bb.example.com", Password: "p", AllowedHandles: "+15550102000"}
	g.WeCom = config.WeComConfig{Enabled: true, CorpID: "ww1", CorpSecret: "s", AgentID: 1000002, Token: "t",
		EncodingAESKey: "jWmYm7qr5nMoAUwZRjGtBxmz3KA1tkAj3ykkR6q2B2C"}
	g.QQ = config.QQConfig{Enabled: true, AppID: "102000001", ClientSecret: "s"}
	g.Twilio = config.TwilioConfig{Enabled: true, AccountSID: "ACzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", AuthToken: "t",
		PhoneNumber: "+15550100000", PublicURL: "https://hooks.example.com", AllowedNumbers: "+15550102000", Voice: true}
	return cfg
}

func TestConfiguredGatewaysListsMoreGateways(t *testing.T) {
	cfg := validMoreGatewaysConfig()
	got := configuredGateways(cfg)
	for _, name := range []string{"irc", "imessage", "wecom", "qq", "twilio"} {
		if !slices.Contains(got, name) {
			t.Errorf("configuredGateways = %q, missing %s", got, name)
		}
	}
	if errs := moreGatewayErrors(cfg); len(errs) != 0 {
		t.Errorf("errors on a valid config: %v", errs)
	}
	cfg.Gateways.Twilio.AllowedNumbers = ""
	cfg.Gateways.IMessage.AllowedHandles = ""
	got = configuredGateways(cfg)
	if slices.Contains(got, "twilio") || slices.Contains(got, "imessage") {
		t.Errorf("invalid sections listed: %q", got)
	}
	errs := moreGatewayErrors(cfg)
	if len(errs) != 2 || !strings.Contains(errs[0].Error()+errs[1].Error(), "allowed_numbers") {
		t.Errorf("errors = %v", errs)
	}
}

func TestBuildMoreGatewayBotsFromConfig(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := validMoreGatewaysConfig()
	for _, g := range moreGateways {
		bot, err := g.build(cfg, nil)
		if err != nil {
			t.Errorf("%s: %v", g.name, err)
			continue
		}
		if bot.Name() != g.name {
			t.Errorf("%s bot is named %q", g.name, bot.Name())
		}
	}
	cfg.Gateways.IRC.TLS = false
	cfg.Gateways.IRC.SASLPassword = "pw"
	if _, err := newIRCBot(cfg, nil); err == nil {
		t.Error("IRC SASL password over plaintext accepted")
	}
}

func TestBuildNotifySendersMoreGateways(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := validMoreGatewaysConfig()
	cfg.Gateways.Twilio.NotifyNumber = "+15550102000"
	cfg.Gateways.IRC.NotifyTarget = "#ops"

	rec := &recordingNotifier{}
	senders := buildNotifySenders(cfg, notifyBots{moreNotifiers: map[string]gateway.Notifier{"twilio": rec}}, silentLogger())
	var names []string
	for _, s := range senders {
		names = append(names, s.name)
	}
	// IRC has no running bot here and cannot send without one.
	if !slices.Equal(names, []string{"twilio"}) {
		t.Fatalf("senders = %q", names)
	}
	if err := senders[0].send(context.Background(), "done"); err != nil || rec.target != "+15550102000" || rec.text != "done" {
		t.Errorf("send went to %q with %q (%v)", rec.target, rec.text, err)
	}
	// Twilio is a REST sender: without a hub bot a send-only bot is built.
	if senders := buildNotifySenders(cfg, notifyBots{}, silentLogger()); len(senders) != 1 {
		t.Errorf("fallback senders = %d, want 1", len(senders))
	}
}

func TestPairingChannelsIncludeMoreGateways(t *testing.T) {
	for _, name := range []string{"irc", "imessage", "wecom", "qq", "twilio"} {
		if !slices.Contains(pairingChannels, name) {
			t.Errorf("pairingChannels missing %s", name)
		}
	}
}
