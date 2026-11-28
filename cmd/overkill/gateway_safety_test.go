package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/gatewaytest"
)

type captureReply struct {
	mu    sync.Mutex
	texts []string
}

func (r *captureReply) PostInitial(_ context.Context, _ gateway.Inbound, text string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.texts = append(r.texts, text)
	return "h", nil
}
func (r *captureReply) Update(context.Context, string, string) error { return nil }
func (r *captureReply) Final(_ context.Context, _ string, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.texts = append(r.texts, text)
	return nil
}
func (r *captureReply) Error(context.Context, string, error) error { return nil }
func (r *captureReply) StartTyping() func()                        { return func() {} }

func (r *captureReply) wait(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		if len(r.texts) > 0 {
			out := r.texts[len(r.texts)-1]
			r.mu.Unlock()
			return out
		}
		r.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no reply")
	return ""
}

func TestWireGatewaySafety_PairingAndVisionFromProviderKey(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	var gotKey, gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-api-key")
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req)
		gotModel = req.Model
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"a red error dialog"}]}`))
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Providers = []config.ProviderConfig{{Name: "claude", Type: "anthropic", APIKey: "sk-test", BaseURL: srv.URL + "/v1"}}
	cfg.Vision.Model = "vision-test-model"
	cfg.Gateways.Pairing.Channels = map[string]string{"telegram": "open"}

	ag := &gatewaytest.Agent{Reply: "seen"}
	disp := gatewaytest.NewDispatcher(ag)
	wireGatewaySafety(disp, cfg)
	if disp.Vision == nil {
		t.Fatalf("vision describer not wired: %s", disp.VisionUnavailable)
	}
	gate, ok := disp.Pairing.(*gateway.StorePairingGate)
	if !ok || !gate.Required("discord") || gate.Required("telegram") {
		t.Fatalf("pairing gate %#v: discord should pair, telegram is configured open", disp.Pairing)
	}

	reply := &captureReply{}
	disp.Handle(context.Background(), gateway.Inbound{Channel: "telegram", ChatKey: "1", From: "u", Text: "what is this?",
		Images: []gateway.InboundImage{{Bytes: []byte("\x89PNG"), Mime: "image/png"}}}, reply)
	inputs := ag.WaitInputs(1, 3*time.Second)
	if len(inputs) != 1 || !strings.Contains(inputs[0], "a red error dialog") || !strings.Contains(inputs[0], "what is this?") {
		t.Fatalf("agent prompt = %q, want the caption and the text", inputs)
	}
	if gotKey != "sk-test" || gotModel != "vision-test-model" {
		t.Fatalf("describer called with key %q model %q", gotKey, gotModel)
	}

	// Unknown sender on a pairing channel is challenged, not answered.
	challenge := &captureReply{}
	disp.Handle(context.Background(), gateway.Inbound{Channel: "discord", ChatKey: "c", From: "stranger", Text: "hi"}, challenge)
	if text := challenge.wait(t); !strings.Contains(text, "pairing code") {
		t.Fatalf("stranger got %q, want a pairing challenge", text)
	}
	if got := ag.Inputs(); len(got) != 1 {
		t.Fatalf("agent ran for an unpaired sender: %q", got)
	}
}

func TestWireGatewaySafety_NoVisionKeyIsHonest(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	cfg := config.Default()
	cfg.Gateways.Pairing.Enabled = false
	ag := &gatewaytest.Agent{Reply: "ok"}
	disp := gatewaytest.NewDispatcher(ag)
	wireGatewaySafety(disp, cfg)
	if disp.Vision != nil {
		t.Fatal("no key configured, but a describer was built")
	}
	disp.Handle(context.Background(), gateway.Inbound{Channel: "telegram", ChatKey: "1", From: "u",
		Images: []gateway.InboundImage{{Bytes: []byte("x"), Mime: "image/png"}}}, &captureReply{})
	inputs := ag.WaitInputs(1, 3*time.Second)
	if len(inputs) != 1 || !strings.Contains(inputs[0], "could not be read") || !strings.Contains(inputs[0], "no vision model is configured") {
		t.Fatalf("agent prompt = %q, want an honest no-vision note", inputs)
	}

	cfg.Vision.Provider = "openai"
	if d, why := buildVisionDescriber(cfg); d != nil || !strings.Contains(why, "not supported") {
		t.Fatalf("unsupported provider: describer %v, reason %q", d, why)
	}

	// provider = "off" is an explicit opt-out even when a key is available.
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test")
	cfg.Vision.Provider = "off"
	if d, why := buildVisionDescriber(cfg); d != nil || !strings.Contains(why, "turned off") {
		t.Fatalf("provider off: describer %v, reason %q", d, why)
	}
}
