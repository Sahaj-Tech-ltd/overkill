package main

import (
	"context"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

func validEmailGatewayConfig() *config.Config {
	cfg := config.Default()
	cfg.Gateways.Email = config.DefaultEmailConfig()
	cfg.Gateways.Email.Enabled = true
	cfg.Gateways.Email.IMAPHost = "imap.example.com"
	cfg.Gateways.Email.SMTPHost = "smtp.example.com"
	cfg.Gateways.Email.Username = "bot@example.com"
	cfg.Gateways.Email.Password = "pw"
	cfg.Gateways.Email.AllowedSenders = "me@example.com"
	return cfg
}

func TestConfiguredGatewaysListsEmailOnlyWhenValid(t *testing.T) {
	cfg := validEmailGatewayConfig()
	if got := strings.Join(configuredGateways(cfg), ","); !strings.Contains(got, "email") {
		t.Errorf("configuredGateways = %q, want email", got)
	}
	cfg.Gateways.Email.AllowedSenders = ""
	if got := strings.Join(configuredGateways(cfg), ","); strings.Contains(got, "email") {
		t.Errorf("invalid email config listed: %q", got)
	}
}

func TestNewEmailBotFromGatewayConfig(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := validEmailGatewayConfig()
	bot, err := newEmailBot(cfg, nil)
	if err != nil || bot.Name() != "email" {
		t.Fatalf("newEmailBot = %v, %v", bot, err)
	}
	cfg.Gateways.Email.IMAPTLS = "none"
	if _, err := newEmailBot(cfg, nil); err == nil {
		t.Error("plaintext IMAP to a remote host accepted")
	}
}

type recordingNotifier struct{ target, text string }

func (r *recordingNotifier) Notify(_ context.Context, target, text string) error {
	r.target, r.text = target, text
	return nil
}

func TestBuildNotifySendersEmail(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := validEmailGatewayConfig()
	cfg.Gateways.Email.NotifyAddress = "me@example.com"

	rec := &recordingNotifier{}
	senders := buildNotifySenders(cfg, notifyBots{emailNotifier: rec}, silentLogger())
	if len(senders) != 1 || senders[0].name != "email" {
		t.Fatalf("senders = %+v", senders)
	}
	if err := senders[0].send(context.Background(), "done"); err != nil || rec.target != "me@example.com" || rec.text != "done" {
		t.Errorf("send went to %q with %q (%v)", rec.target, rec.text, err)
	}

	// Without a bot in the hub, a valid config still yields a send-only bot.
	if senders := buildNotifySenders(cfg, notifyBots{}, silentLogger()); len(senders) != 1 {
		t.Errorf("fallback senders = %d, want 1", len(senders))
	}
	cfg.Gateways.Email.Enabled = false
	if senders := buildNotifySenders(cfg, notifyBots{}, silentLogger()); len(senders) != 0 {
		t.Errorf("disabled email gateway still notifies: %d", len(senders))
	}
}
