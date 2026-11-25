package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChatGatewayDefaults(t *testing.T) {
	g := Default().Gateways
	if g.WebhookListenAddr() != "127.0.0.1:8789" || g.WebhookListen != DefaultWebhookListen {
		t.Fatalf("webhook_listen default = %q", g.WebhookListen)
	}
	if !g.Teams.RequireMention || !g.Line.RequireMention || !g.Feishu.RequireMention || !g.DingTalk.RequireMention {
		t.Fatal("require_mention should default to true")
	}
	if g.Teams.Enabled || g.GoogleChat.Enabled || g.Line.Enabled || g.Feishu.Enabled || g.DingTalk.Enabled {
		t.Fatal("new gateways must be off by default")
	}
	if g.Feishu.Domain != "feishu" || (FeishuConfig{}).Resolved().Domain != "feishu" {
		t.Fatal("feishu domain default")
	}
	if (DingTalkConfig{ClientID: "ding"}).Resolved().RobotCode != "ding" {
		t.Fatal("robot_code should default to client_id")
	}
	if len(g.WebhookGatewaysEnabled()) != 0 {
		t.Fatal("no webhook gateway should be enabled by default")
	}
}

func TestChatGatewayLoadFromTOML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := `version = 1
[gateways]
webhook_listen = "127.0.0.1:9900"

[gateways.teams]
enabled = true
app_id = "11111111-2222-3333-4444-555555555555"
app_password = "pw"
tenant_id = ""
allowed_users = "aad-1, aad-2"
notify_conversation_id = "19:abc@thread.v2"

[gateways.googlechat]
enabled = true
audience = "123456789012"

[gateways.line]
enabled = true
channel_secret = "s"
channel_access_token = "t"
require_mention = false

[gateways.feishu]
enabled = true
app_id = "cli_x"
app_secret = "sec"
verification_token = "vt"
domain = "Lark"

[gateways.dingtalk]
enabled = true
client_id = "ding"
client_secret = "dsec"
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.Gateways
	if g.WebhookListenAddr() != "127.0.0.1:9900" {
		t.Fatalf("webhook_listen = %q", g.WebhookListen)
	}
	// Omitted require_mention keeps the default; explicit false wins.
	if !g.Teams.RequireMention || g.Line.RequireMention || !g.Feishu.RequireMention || !g.DingTalk.RequireMention {
		t.Fatalf("require_mention: teams=%v line=%v feishu=%v dingtalk=%v", g.Teams.RequireMention, g.Line.RequireMention, g.Feishu.RequireMention, g.DingTalk.RequireMention)
	}
	for name, err := range map[string]error{
		"teams": g.Teams.Check(), "googlechat": g.GoogleChat.Check(), "line": g.Line.Check(),
		"feishu": g.Feishu.Check(), "dingtalk": g.DingTalk.Check(),
	} {
		if err != nil {
			t.Errorf("%s Check: %v", name, err)
		}
	}
	if g.Feishu.Resolved().Domain != "lark" {
		t.Error("domain not normalised")
	}
	if got := AllowedUserSet(g.Teams.AllowedUsers); len(got) != 2 || !got["aad-2"] {
		t.Errorf("allowed users = %v", got)
	}
	if got := strings.Join(g.WebhookGatewaysEnabled(), ","); got != "teams,googlechat,line,feishu" {
		t.Errorf("webhook gateways = %q", got)
	}
	if errs := cfg.Validate(); len(errs) != 0 {
		t.Errorf("Validate: %v", errs)
	}
}

func TestChatGatewayChecks(t *testing.T) {
	for _, k := range []string{"OVERKILL_TEAMS_APP_PASSWORD", "OVERKILL_GOOGLECHAT_SERVICE_ACCOUNT_JSON",
		"OVERKILL_LINE_CHANNEL_SECRET", "OVERKILL_LINE_CHANNEL_ACCESS_TOKEN", "OVERKILL_FEISHU_APP_SECRET",
		"OVERKILL_FEISHU_ENCRYPT_KEY", "OVERKILL_DINGTALK_CLIENT_SECRET"} {
		t.Setenv(k, "")
	}
	bad := map[string]error{
		"teams no id":          TeamsConfig{AppPassword: "x"}.Check(),
		"teams no pw":          TeamsConfig{AppID: "a"}.Check(),
		"teams bad tenant":     TeamsConfig{AppID: "a", AppPassword: "x", TenantID: "a/b"}.Check(),
		"gchat no aud":         GoogleChatConfig{}.Check(),
		"gchat http aud":       GoogleChatConfig{Audience: "http://x"}.Check(),
		"gchat bad sa":         GoogleChatConfig{Audience: "1", ServiceAccountJSON: "{"}.Check(),
		"gchat sa no key":      GoogleChatConfig{Audience: "1", ServiceAccountJSON: `{"client_email":"a@b"}`}.Check(),
		"gchat sa bad pem":     GoogleChatConfig{Audience: "1", ServiceAccountJSON: `{"client_email":"a@b","private_key":"nope"}`}.Check(),
		"gchat bad space":      GoogleChatConfig{Audience: "1", NotifySpace: "room1"}.Check(),
		"gchat bad addon":      GoogleChatConfig{Audience: "https://x/y", AddonEmail: "nope"}.Check(),
		"line no secret":       LineConfig{ChannelAccessToken: "t"}.Check(),
		"line no token":        LineConfig{ChannelSecret: "s"}.Check(),
		"feishu no secret":     FeishuConfig{AppID: "a", VerificationToken: "v"}.Check(),
		"feishu no token":      FeishuConfig{AppID: "a", AppSecret: "s"}.Check(),
		"feishu bad domain":    FeishuConfig{AppID: "a", AppSecret: "s", VerificationToken: "v", Domain: "x"}.Check(),
		"dingtalk no id":       DingTalkConfig{ClientSecret: "s"}.Check(),
		"dingtalk no secret":   DingTalkConfig{ClientID: "c"}.Check(),
		"webhook listen":       GatewayConfig{WebhookListen: "nonsense"}.CheckWebhookListen(),
		"webhook listen range": GatewayConfig{WebhookListen: "127.0.0.1:99999"}.CheckWebhookListen(),
	}
	for name, err := range bad {
		if err == nil {
			t.Errorf("%s: Check passed", name)
		}
	}
	good := map[string]error{
		"teams":       TeamsConfig{AppID: "a", AppPassword: "x", TenantID: "contoso.onmicrosoft.com"}.Check(),
		"gchat num":   GoogleChatConfig{Audience: "123"}.Check(),
		"gchat url":   GoogleChatConfig{Audience: "https://bot.example.com/googlechat"}.Check(),
		"line":        LineConfig{ChannelSecret: "s", ChannelAccessToken: "t"}.Check(),
		"feishu":      FeishuConfig{AppID: "a", AppSecret: "s", VerificationToken: "v", Domain: "lark"}.Check(),
		"dingtalk":    DingTalkConfig{ClientID: "c", ClientSecret: "s"}.Check(),
		"listen":      GatewayConfig{}.CheckWebhookListen(),
		"listen any":  GatewayConfig{WebhookListen: "0.0.0.0:8789"}.CheckWebhookListen(),
		"listen ipv6": GatewayConfig{WebhookListen: "[::1]:8789"}.CheckWebhookListen(),
	}
	for name, err := range good {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Env fallbacks for secrets.
	t.Setenv("OVERKILL_LINE_CHANNEL_SECRET", "env-secret")
	t.Setenv("OVERKILL_LINE_CHANNEL_ACCESS_TOKEN", "env-token")
	if err := (LineConfig{}).Check(); err != nil {
		t.Errorf("env fallback: %v", err)
	}
	if (GatewayConfig{WebhookListen: "0.0.0.0:8789"}).WebhookListenIsLoopback() || !(GatewayConfig{}).WebhookListenIsLoopback() {
		t.Error("WebhookListenIsLoopback")
	}
	// Validate reports an enabled but invalid section.
	t.Setenv("OVERKILL_LINE_CHANNEL_SECRET", "")
	cfg := Default()
	cfg.Gateways.Line.Enabled = true
	found := false
	for _, err := range cfg.Validate() {
		if strings.Contains(err.Error(), "gateways.line.channel_secret") {
			found = true
		}
	}
	if !found {
		t.Error("Validate did not report the invalid LINE section")
	}
}

func TestChatGatewaySecretsAreCredentialFields(t *testing.T) {
	want := map[string]bool{
		"gateways.teams.app_password":              false,
		"gateways.googlechat.service_account_json": false,
		"gateways.line.channel_secret":             false,
		"gateways.line.channel_access_token":       false,
		"gateways.feishu.app_secret":               false,
		"gateways.feishu.verification_token":       false,
		"gateways.feishu.encrypt_key":              false,
		"gateways.dingtalk.client_secret":          false,
	}
	cfg := Default()
	for _, f := range cfg.credentialFields() {
		if _, ok := want[f.name]; ok && f.secret {
			want[f.name] = true
		}
	}
	for name, ok := range want {
		if !ok {
			t.Errorf("%s is not registered as a secret credential field", name)
		}
	}
}
