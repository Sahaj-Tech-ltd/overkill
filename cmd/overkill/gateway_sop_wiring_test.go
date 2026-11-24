package main

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

func TestConfiguredGatewaysMatchesStartConditions(t *testing.T) {
	cfg := config.Default()
	if got := configuredGateways(cfg); len(got) != 0 {
		t.Fatalf("default config should enable nothing, got %v", got)
	}
	cfg.Gateways.Telegram.BotToken = "t" // token without enabled = not started
	cfg.Gateways.Discord.Enabled = true
	cfg.Gateways.Discord.BotToken = "d"
	cfg.Gateways.Matrix.Enabled = true
	got := strings.Join(configuredGateways(cfg), ",")
	if got != "discord,matrix" {
		t.Fatalf("got %q", got)
	}
}

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestSOPWebhookSettingsRequireToken(t *testing.T) {
	listen, token, err := sopWebhookSettings(envMap(nil))
	if err != nil || listen != "" || token != "" {
		t.Fatalf("unset env must leave webhook off: %q %q %v", listen, token, err)
	}
	if _, _, err := sopWebhookSettings(envMap(map[string]string{"OVERKILL_SOP_WEBHOOK_LISTEN": "127.0.0.1:9"})); err == nil {
		t.Fatal("listen without token must be refused")
	}
	if _, _, err := sopWebhookSettings(envMap(map[string]string{"OVERKILL_SOP_WEBHOOK_TOKEN": "short"})); err == nil {
		t.Fatal("short token must be refused")
	}
	listen, _, err = sopWebhookSettings(envMap(map[string]string{"OVERKILL_SOP_WEBHOOK_TOKEN": "0123456789abcdef"}))
	if err != nil || listen != config.DefaultSOPWebhookAddr || !isLoopbackListen(listen) {
		t.Fatalf("token alone must bind loopback default: %q %v", listen, err)
	}
	if isLoopbackListen("0.0.0.0:7801") {
		t.Fatal("0.0.0.0 is not loopback")
	}
}

type memSOPStore struct{}

func (memSOPStore) SaveSOP(*automation.SOP) error       { return nil }
func (memSOPStore) LoadSOPs() ([]automation.SOP, error) { return nil, nil }
func (memSOPStore) DeleteSOP(string) error              { return nil }

func TestStartSOPWebhookServesWithBearerAuth(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	engine := automation.NewSOPEngine(memSOPStore{}, func(string) (string, error) { return "", nil })
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	token := "0123456789abcdef-token"
	if !startSOPWebhook(ctx, &wg, engine, envMap(map[string]string{"OVERKILL_SOP_WEBHOOK_TOKEN": token, "OVERKILL_SOP_WEBHOOK_LISTEN": addr})) {
		t.Fatal("webhook not started")
	}
	var status int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/sop")
		if err == nil {
			status = resp.StatusCode
			resp.Body.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request: status %d, want 401", status)
	}
	req, _ := http.NewRequest("GET", "http://"+addr+"/sop", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated request: status %d", resp.StatusCode)
	}
}
