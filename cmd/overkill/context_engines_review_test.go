package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/introspection"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// Gateways build their tool registry without IntrospectDir; the context
// engines must still give the agent overkill_introspect, reading the same
// per-workspace folder the prompt section and /introspect describe.
func TestGatewayAgentGetsIntrospectTool(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	reg := tools.NewRegistry()
	prov := providers.NewMockProvider("mock", []providers.Model{{ID: "m"}}, func(providers.Request) (providers.Response, error) {
		return providers.Response{Content: "ok"}, nil
	})
	a := agent.New(agent.Config{Provider: prov, Tools: reg, Model: "m", MaxSteps: 2})
	t.Cleanup(a.Shutdown)
	wireGatewayContextEngines(a, prov, config.Default(), home, ws)
	if !a.HasTool("overkill_introspect") {
		t.Fatal("gateway agent has no overkill_introspect tool")
	}
	dir := introspection.WorkspaceDir(home, ws)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "CODEBASE.md"), []byte("# map of the demo repo"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool, err := reg.Get("overkill_introspect")
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"topic":"codebase"}`))
	if err != nil || !strings.Contains(string(out), "map of the demo repo") {
		t.Fatalf("tool read %v %s", err, out)
	}
	// Wiring again (session re-bind) keeps the single registration.
	wireGatewayContextEngines(a, prov, config.Default(), home, ws)
	if !a.HasTool("overkill_introspect") {
		t.Fatal("tool lost on re-wire")
	}
}

const compressorPrefix = "You are a prompt compressor"

// compressRecorder answers compressor calls and records main-call prompts.
type compressRecorder struct {
	mu        sync.Mutex
	fail      bool
	compCalls int
	prompts   []string
}

func isCompressorCall(req providers.Request) bool {
	if strings.HasPrefix(req.SystemPrompt, compressorPrefix) {
		return true
	}
	for _, m := range req.Messages {
		if m.Role == "system" && strings.HasPrefix(m.Content, compressorPrefix) {
			return true
		}
	}
	return false
}

func (r *compressRecorder) handler(req providers.Request) (providers.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if isCompressorCall(req) {
		r.compCalls++
		if r.fail {
			return providers.Response{}, errors.New("compressor down")
		}
		return providers.Response{Content: "COMPRESSED-PROMPT"}, nil
	}
	r.prompts = append(r.prompts, req.SystemPrompt)
	return providers.Response{Content: "ok"}, nil
}

func compressionAgent(t *testing.T, rec *compressRecorder) (*agent.Agent, providers.Provider) {
	t.Helper()
	long := "LONG-ORIGINAL-GUIDANCE " + strings.Repeat("Explain every tool carefully and at length. ", 120)
	prov := providers.NewMockProvider("mock", []providers.Model{{ID: "cheap", CostOut: 0.1}, {ID: "main", CostOut: 10}}, rec.handler)
	a := agent.New(agent.Config{Provider: prov, Tools: tools.NewRegistry(), Tokenizer: tokenizer.NewEstimator(), Model: "main", MaxTokens: 256, ContextWindow: 3000, MaxSteps: 2, SystemPrompt: long})
	t.Cleanup(a.Shutdown)
	return a, prov
}

// compaction.prompt_compress drives a real compressor call; standing orders
// stay verbatim after it.
func TestPromptCompressionCompressesNearTheLimit(t *testing.T) {
	home := t.TempDir()
	rec := &compressRecorder{}
	a, prov := compressionAgent(t, rec)
	cfg := config.Default()
	cfg.Compaction.PromptCompress = true
	cfg.Compaction.PromptCompressTrigger = 0.1
	if err := os.WriteFile(filepath.Join(home, "standing-orders.jsonl"), []byte(`{"id":"0000aaaa-1111","text":"Never push without asking","enabled":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wireContextEngines(a, prov, contextEngineEnv{cfg: cfg, home: home, workspace: t.TempDir()})
	if _, err := a.Run(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.compCalls == 0 || len(rec.prompts) == 0 {
		t.Fatalf("compressor calls=%d main calls=%d", rec.compCalls, len(rec.prompts))
	}
	got := rec.prompts[len(rec.prompts)-1]
	if !strings.Contains(got, "COMPRESSED-PROMPT") || strings.Contains(got, "LONG-ORIGINAL-GUIDANCE") {
		t.Fatalf("main call did not get the compressed prompt:\n%.400s", got)
	}
	if !strings.Contains(got, "Never push without asking") {
		t.Fatalf("standing order lost by compression:\n%s", got)
	}
}

// A failing compressor leaves the original prompt in place.
func TestPromptCompressionFailureKeepsOriginal(t *testing.T) {
	rec := &compressRecorder{fail: true}
	a, prov := compressionAgent(t, rec)
	cfg := config.Default()
	cfg.Compaction.PromptCompress = true
	cfg.Compaction.PromptCompressTrigger = 0.1
	wireContextEngines(a, prov, contextEngineEnv{cfg: cfg, home: t.TempDir()})
	if _, err := a.Run(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.compCalls == 0 {
		t.Fatal("compressor never called")
	}
	if got := rec.prompts[len(rec.prompts)-1]; !strings.Contains(got, "LONG-ORIGINAL-GUIDANCE") {
		t.Fatalf("original prompt lost after compressor failure:\n%.300s", got)
	}
}

type failingTool struct{}

func (failingTool) Name() string { return "probe" }
func (failingTool) Execute(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("command not found: rg")
}

func reflexionRun(t *testing.T, enabled bool) []providers.Message {
	t.Helper()
	var mu sync.Mutex
	var second []providers.Message
	calls := 0
	prov := providers.NewMockProvider("mock", []providers.Model{{ID: "m"}}, func(req providers.Request) (providers.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return providers.Response{ToolCalls: []providers.ToolCall{{ID: "c1", Name: "probe", Arguments: `{}`}}}, nil
		}
		if second == nil {
			second = append([]providers.Message(nil), req.Messages...)
		}
		return providers.Response{Content: "done"}, nil
	})
	reg := tools.NewRegistry()
	if err := reg.Register(failingTool{}); err != nil {
		t.Fatal(err)
	}
	a := agent.New(agent.Config{Provider: prov, Tools: reg, Model: "m", MaxSteps: 3})
	t.Cleanup(a.Shutdown)
	a.SetAutoMode("yolo")
	cfg := config.Default()
	cfg.Reflexion.Enabled = enabled
	wireContextEngines(a, prov, contextEngineEnv{cfg: cfg})
	if _, err := a.Run(context.Background(), "find things"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	return second
}

func hasReflexionNote(msgs []providers.Message) bool {
	for _, m := range msgs {
		if strings.Contains(m.Content, "[reflexion] probe failed") {
			return true
		}
	}
	return false
}

// reflexion.enabled adds a note after a failed tool call, before the next
// model request; turning it off removes it.
func TestReflexionNoteReachesNextRequest(t *testing.T) {
	if msgs := reflexionRun(t, true); !hasReflexionNote(msgs) {
		t.Fatalf("no reflexion note in the follow-up request: %+v", msgs)
	}
	if msgs := reflexionRun(t, false); hasReflexionNote(msgs) {
		t.Fatal("reflexion note added while reflexion.enabled is off")
	}
}
