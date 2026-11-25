package checks

import (
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/doctor"
)

func TestChatGatewayDoctorChecks(t *testing.T) {
	t.Setenv("OVERKILL_LINE_CHANNEL_SECRET", "")
	t.Setenv("OVERKILL_FEISHU_ENCRYPT_KEY", "")

	// Disabled: skipped.
	d := newTestDeps(t, config.Default())
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.line_config"); r.Status != doctor.SevSkip {
		t.Fatalf("disabled LINE: %s %s", r.Status, r.Detail)
	}
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.webhook_listener"); r.Status != doctor.SevSkip {
		t.Fatalf("no webhook gateway: %s", r.Status)
	}

	// Enabled but invalid: warn with the reason.
	cfg := config.Default()
	cfg.Gateways.Line = config.LineConfig{Enabled: true, ChannelAccessToken: "t"}
	d = newTestDeps(t, cfg)
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.line_config"); r.Status != doctor.SevWarn || !strings.Contains(r.Detail, "channel_secret") {
		t.Fatalf("invalid LINE: %s %s", r.Status, r.Detail)
	}

	// Valid without allowed_users: warn; with it: ok.
	cfg.Gateways.Line.ChannelSecret = "s"
	d = newTestDeps(t, cfg)
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.line_config"); r.Status != doctor.SevWarn || !strings.Contains(r.Detail, "allowed_users") {
		t.Fatalf("open LINE: %s %s", r.Status, r.Detail)
	}
	cfg.Gateways.Line.AllowedUsers = "Ualice"
	d = newTestDeps(t, cfg)
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.line_config"); r.Status != doctor.SevOK || !strings.Contains(r.Detail, "/line") {
		t.Fatalf("valid LINE: %s %s", r.Status, r.Detail)
	}
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.webhook_listener"); r.Status != doctor.SevOK {
		t.Fatalf("webhook listener: %s %s", r.Status, r.Detail)
	}
	cfg.Gateways.WebhookListen = "0.0.0.0:8789"
	d = newTestDeps(t, cfg)
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.webhook_listener"); r.Status != doctor.SevWarn {
		t.Fatalf("public webhook listener: %s %s", r.Status, r.Detail)
	}

	// Feishu without an encrypt key warns.
	cfg = config.Default()
	cfg.Gateways.Feishu = config.FeishuConfig{Enabled: true, AppID: "a", AppSecret: "s", VerificationToken: "v", AllowedUsers: "ou_1"}
	d = newTestDeps(t, cfg)
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.feishu_config"); r.Status != doctor.SevWarn || !strings.Contains(r.Detail, "encrypt_key") {
		t.Fatalf("feishu without encrypt key: %s %s", r.Status, r.Detail)
	}
}
