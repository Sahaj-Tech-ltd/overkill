package main

import (
	"context"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

func chatGatewaysConfig() *config.Config {
	cfg := config.Default()
	g := &cfg.Gateways
	g.Teams = config.TeamsConfig{Enabled: true, AppID: "app", AppPassword: "pw", RequireMention: true, NotifyConversationID: "19:conv"}
	g.GoogleChat = config.GoogleChatConfig{Enabled: true, Audience: "123456789012"}
	g.Line = config.LineConfig{Enabled: true, ChannelSecret: "s", ChannelAccessToken: "t", NotifyTo: "Uuser"}
	g.Feishu = config.FeishuConfig{Enabled: true, AppID: "cli", AppSecret: "s", VerificationToken: "v", NotifyChatID: "oc_1"}
	g.DingTalk = config.DingTalkConfig{Enabled: true, ClientID: "ding", ClientSecret: "s", NotifyTo: "cidX"}
	return cfg
}

func TestConfiguredGatewaysListsChatGateways(t *testing.T) {
	cfg := chatGatewaysConfig()
	got := strings.Join(configuredGateways(cfg), ",")
	for _, name := range []string{"teams", "googlechat", "line", "feishu", "dingtalk"} {
		if !strings.Contains(got, name) {
			t.Errorf("configuredGateways = %q, missing %s", got, name)
		}
	}
	if errs := chatGatewayErrors(cfg); len(errs) != 0 {
		t.Errorf("chatGatewayErrors = %v", errs)
	}
	if s := webhookListenerSummary(cfg); !strings.Contains(s, "127.0.0.1:8789") || !strings.Contains(s, "teams /teams") ||
		!strings.Contains(s, "line /line") || strings.Contains(s, "dingtalk") {
		t.Errorf("summary = %q", s)
	}

	cfg.Gateways.Line.ChannelSecret = ""
	t.Setenv("OVERKILL_LINE_CHANNEL_SECRET", "")
	if got := strings.Join(configuredGateways(cfg), ","); strings.Contains(got, "line") {
		t.Errorf("invalid LINE config listed: %q", got)
	}
	errs := chatGatewayErrors(cfg)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "line:") {
		t.Errorf("chatGatewayErrors = %v", errs)
	}
}

func TestBuildChatGatewaysFromConfig(t *testing.T) {
	cfg := chatGatewaysConfig()
	cfg.Gateways.Feishu.Domain = "nope"
	built := buildChatGateways(cfg, nil)
	if len(built) != 5 {
		t.Fatalf("built %d gateways", len(built))
	}
	for _, cg := range built {
		switch cg.name {
		case "feishu":
			if cg.err == nil || cg.bot != nil {
				t.Errorf("invalid feishu section built: %+v", cg)
			}
		default:
			if cg.err != nil || cg.bot == nil || cg.bot.Name() != cg.name {
				t.Errorf("%s: %+v", cg.name, cg)
			}
		}
	}
	cfg.Gateways.Teams.Enabled = false
	if n := len(buildChatGateways(cfg, nil)); n != 4 {
		t.Errorf("disabled teams still built (%d)", n)
	}
}

func TestBuildNotifySendersChatGateways(t *testing.T) {
	cfg := chatGatewaysConfig()
	rec := &recordingNotifier{}
	senders := buildNotifySenders(cfg, notifyBots{chatNotifiers: map[string]gateway.Notifier{"line": rec}}, silentLogger())
	names := map[string]notifySender{}
	for _, s := range senders {
		names[s.name] = s
	}
	// Google Chat has no notify target set; the other four do.
	for _, n := range []string{"teams", "line", "feishu", "dingtalk"} {
		if _, ok := names[n]; !ok {
			t.Errorf("no %s sender (got %v)", n, senders)
		}
	}
	if _, ok := names["googlechat"]; ok {
		t.Error("googlechat sender without notify_space")
	}
	if err := names["line"].send(context.Background(), "done"); err != nil || rec.target != "Uuser" || rec.text != "done" {
		t.Errorf("line send went to %q with %q (%v)", rec.target, rec.text, err)
	}
	cfg.Gateways.Line.Enabled = false
	for _, s := range buildNotifySenders(cfg, notifyBots{}, silentLogger()) {
		if s.name == "line" {
			t.Error("disabled LINE gateway still notifies")
		}
	}
}

func TestPairingChannelsIncludeChatGateways(t *testing.T) {
	got := strings.Join(pairingChannels, ",")
	for _, name := range []string{"teams", "googlechat", "line", "feishu", "dingtalk"} {
		if !strings.Contains(got, name) {
			t.Errorf("pairingChannels = %q, missing %s", got, name)
		}
	}
}
