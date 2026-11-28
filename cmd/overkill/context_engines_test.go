package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/introspection"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

type ceRecorder struct {
	mu      sync.Mutex
	prompts []string
}

func (r *ceRecorder) handler(req providers.Request) (providers.Response, error) {
	r.mu.Lock()
	r.prompts = append(r.prompts, req.SystemPrompt)
	r.mu.Unlock()
	return providers.Response{Content: "ok"}, nil
}

func (r *ceRecorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.prompts) == 0 {
		return ""
	}
	return r.prompts[len(r.prompts)-1]
}

func newCEAgent(t *testing.T) (*agent.Agent, *ceRecorder, providers.Provider) {
	t.Helper()
	rec := &ceRecorder{}
	prov := providers.NewMockProvider("mock", []providers.Model{{ID: "cheap", CostOut: 0.1, ContextWindow: 128000}, {ID: "test-model", CostOut: 10}}, rec.handler)
	a := agent.New(agent.Config{Provider: prov, Tools: tools.NewRegistry(), Tokenizer: tokenizer.NewEstimator(), Model: "test-model", MaxTokens: 1024, ContextWindow: 200000, MaxSteps: 3})
	t.Cleanup(a.Shutdown)
	return a, rec, prov
}

func TestContextEnginesDefaultsWireEverything(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	a, rec, prov := newCEAgent(t)
	cfg := config.Default()
	wireContextEngines(a, prov, contextEngineEnv{cfg: cfg, home: home, workspace: ws})

	if wired, _ := a.PromptCompressorStatus(); wired {
		t.Fatal("prompt compression should be off by default")
	}
	if a.HarnessDigest() == nil {
		t.Fatal("harness digest should be on by default")
	}
	names := map[string]bool{}
	for _, c := range a.SlashCommands() {
		names[c.Name] = true
	}
	for _, want := range []string{"orders", "introspect", "harness"} {
		if !names[want] {
			t.Fatalf("slash command /%s not registered (%v)", want, names)
		}
	}

	// Standing orders added through /orders reach the next prompt verbatim.
	res, err := a.Run(context.Background(), "/orders add Always run the tests first")
	if err != nil || !strings.Contains(res.Response, "Always run the tests first") {
		t.Fatalf("/orders add: %v %q", err, res.Response)
	}
	if _, err := a.Run(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.last(), "STANDING ORDERS (always honor):\n1. Always run the tests first") {
		t.Fatalf("orders not injected:\n%s", rec.last())
	}
	res, _ = a.Run(context.Background(), "/orders off 1")
	if !strings.Contains(res.Response, "[off]") {
		t.Fatalf("/orders off: %q", res.Response)
	}
	if _, err := a.Run(context.Background(), "again"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.last(), "Always run the tests first") {
		t.Fatal("disabled order still injected")
	}
	// The file the desktop panel and CLI share holds it.
	data, err := os.ReadFile(filepath.Join(home, "standing-orders.jsonl"))
	if err != nil || !strings.Contains(string(data), "Always run the tests first") {
		t.Fatalf("orders file: %v %q", err, data)
	}
}

func TestContextEnginesSwitchesOff(t *testing.T) {
	home := t.TempDir()
	a, rec, prov := newCEAgent(t)
	cfg := config.Default()
	cfg.Reflexion.Enabled = false
	cfg.HarnessDigest.Enabled = false
	cfg.StandingOrders.Inject = false
	cfg.Introspection.Inject = false
	orders := filepath.Join(home, "standing-orders.jsonl")
	if err := os.WriteFile(orders, []byte(`{"id":"0000aaaa-1111","text":"secret rule","enabled":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wireContextEngines(a, prov, contextEngineEnv{cfg: cfg, home: home, workspace: t.TempDir()})
	if a.HarnessDigest() != nil {
		t.Fatal("digest should be off")
	}
	if _, err := a.Run(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.last(), "secret rule") {
		t.Fatal("orders injected while standing_orders.inject is off")
	}
	res, _ := a.Run(context.Background(), "/orders")
	if !strings.Contains(res.Response, "not injected") || !strings.Contains(res.Response, "secret rule") {
		t.Fatalf("/orders should still list and explain: %q", res.Response)
	}
	res, _ = a.Run(context.Background(), "/harness")
	if !strings.Contains(res.Response, "off") {
		t.Fatalf("/harness = %q", res.Response)
	}
}

func TestPromptCompressionWiredFromConfig(t *testing.T) {
	a, _, prov := newCEAgent(t)
	cfg := config.Default()
	cfg.Compaction.PromptCompress = true
	cfg.Compaction.PromptCompressTrigger = 0.55
	wireContextEngines(a, prov, contextEngineEnv{cfg: cfg})
	wired, trigger := a.PromptCompressorStatus()
	if !wired || trigger != 0.55 {
		t.Fatalf("compressor wired=%v trigger=%v", wired, trigger)
	}
	cfg.Compaction.PromptCompress = false
	wireContextEngines(a, prov, contextEngineEnv{cfg: cfg})
	if wired, _ := a.PromptCompressorStatus(); wired {
		t.Fatal("turning the key off should unwire the compressor")
	}
}

func TestReflexionWiredFromConfig(t *testing.T) {
	a, _, prov := newCEAgent(t)
	cfg := config.Default()
	cfg.Reflexion.MaxNotesPerTurn = 4
	wireContextEngines(a, prov, contextEngineEnv{cfg: cfg})
	rf := newReflectorAdapter(nil)
	if !rf.IsFailure("bash", "", "exit status 1") {
		t.Fatal("adapter should classify an error as a failure")
	}
	if note := rf.FormatNote("bash", rf.Reflect(agent.Failure{ToolName: "bash", Error: "command not found: rg"})); note == "" {
		t.Fatal("reflexion note is empty")
	}
}

func TestJournalAlertSourceFeedsDigestOnce(t *testing.T) {
	dir := t.TempDir()
	since := time.Now().Add(-time.Minute)
	alerts := []journal.Alert{
		{ID: "a1", Type: journal.AlertTaskCompleted, Message: "nightly build finished", Timestamp: time.Now()},
		{ID: "a2", Type: journal.AlertPatternDetected, Message: "other session", SessionID: "someone-else", Timestamp: time.Now()},
		{ID: "a3", Type: journal.AlertFrustration, Message: "old", Timestamp: since.Add(-time.Hour)},
		{ID: "a4", Type: journal.AlertFrustration, Message: "acked", Timestamp: time.Now(), Acknowledged: true},
	}
	data, _ := json.Marshal(alerts)
	if err := os.WriteFile(filepath.Join(dir, "alerts.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	src := newJournalAlertSource(dir, func() string { return "mine" }, since)
	got := src.poll()
	if len(got) != 1 || !strings.Contains(got[0].Text, "nightly build finished") || got[0].Kind != "journal_alert" {
		t.Fatalf("poll = %+v", got)
	}
	if again := src.poll(); len(again) != 0 {
		t.Fatalf("unchanged file re-polled: %+v", again)
	}
}

func TestIntrospectionSlashAndPromptSection(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# Demo\n\nA demo service.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n\n// TODO: flags\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, rec, prov := newCEAgent(t)
	wireContextEngines(a, prov, contextEngineEnv{cfg: config.Default(), home: home, workspace: ws})
	res, _ := a.Run(context.Background(), "/introspect")
	if !strings.Contains(res.Response, "codebase: not generated") {
		t.Fatalf("/introspect status = %q", res.Response)
	}
	res, _ = a.Run(context.Background(), "/introspect regenerate codebase,model")
	if !strings.Contains(res.Response, "in the background") {
		t.Fatalf("/introspect regenerate = %q", res.Response)
	}
	dir := introspection.WorkspaceDir(home, ws)
	deadline := time.Now().Add(30 * time.Second)
	for introspectionJobFor(dir) != "" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	st := introspection.Status(dir)
	if !st[0].Exists || !st[3].Exists {
		t.Fatalf("notes not written: %+v", st)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "MODEL_CARD.md"))
	if !strings.Contains(string(data), "test-model (in use)") {
		t.Fatalf("model card = %s", data)
	}
	// Done note reaches the agent; the prompt lists the notes.
	if _, err := a.Run(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	prompt := rec.last()
	if !strings.Contains(prompt, "INTROSPECTION NOTES about this workspace: codebase") {
		t.Fatalf("introspection section missing:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Introspection notes regenerated: codebase, model") {
		t.Fatalf("completion note missing from harness notes:\n%s", prompt)
	}
	if _, err := introspectionTypes("bogus"); err == nil {
		t.Fatal("unknown topic accepted")
	}
}

func TestOrdersSlashReplyResolvesByNumberAndID(t *testing.T) {
	a, _, prov := newCEAgent(t)
	home := t.TempDir()
	wireContextEngines(a, prov, contextEngineEnv{cfg: config.Default(), home: home})
	for _, text := range []string{"one", "two"} {
		if res, _ := a.Run(context.Background(), "/orders add "+text); !strings.Contains(res.Response, text) {
			t.Fatalf("add %s: %q", text, res.Response)
		}
	}
	res, _ := a.Run(context.Background(), "/orders rm 9")
	if !strings.Contains(res.Response, "no standing order 9") {
		t.Fatalf("rm out of range: %q", res.Response)
	}
	res, _ = a.Run(context.Background(), "/orders rm 1")
	if !strings.Contains(res.Response, "Removed: one") || !strings.Contains(res.Response, "1. [on ] two") {
		t.Fatalf("rm 1: %q", res.Response)
	}
	res, _ = a.Run(context.Background(), "/orders frobnicate")
	if !strings.HasPrefix(res.Response, "Usage:") {
		t.Fatalf("bad verb: %q", res.Response)
	}
}
