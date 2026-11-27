package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/pipeline"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// specStageRunner is the pipeline_run wiring from cmd/overkill (an executor
// built with an empty pipeline.Config) reduced to the spec stage so the test
// does not shell out to the Go toolchain.
type specStageRunner struct{ exec *pipeline.Executor }

func (r specStageRunner) Run(ctx context.Context, request string) (json.RawMessage, error) {
	res, err := r.exec.RunStage(ctx, pipeline.StageSpec, request)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func TestPipelineRunToolUsesAgentProvider(t *testing.T) {
	reg := tools.NewRegistry()
	if err := reg.Register(tools.NewPipelineTool(specStageRunner{exec: pipeline.NewExecutor(pipeline.Config{})})); err != nil {
		t.Fatal(err)
	}
	p := &mockProvider{responses: []providers.Response{{Content: "spec from the agent's provider"}}}
	a := newTestAgent(p, reg, nil, nil)

	out, err := a.executeTool(context.Background(), "pipeline_run", json.RawMessage(`{"request":"add a flag"}`))
	if err != nil {
		t.Fatalf("executeTool: %v", err)
	}
	if strings.Contains(string(out), "provider is nil") {
		t.Fatalf("pipeline_run still has no provider: %s", out)
	}
	if !strings.Contains(string(out), "spec from the agent's provider") {
		t.Fatalf("pipeline output did not come from the agent provider: %s", out)
	}
}

func TestSoulFileIsLoadedIntoSystemPromptEachTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memories", "soul.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("Always sign off with 'aye'."), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newTestAgent(&mockProvider{}, nil, nil, nil)
	if strings.Contains(a.buildRequest(context.Background()).SystemPrompt, "sign off") {
		t.Fatal("soul content present before SetSoulFile")
	}
	a.SetSoulFile(path)
	if got := a.buildRequest(context.Background()).SystemPrompt; !strings.Contains(got, "Always sign off with 'aye'.") {
		t.Fatalf("soul.md missing from system prompt:\n%s", got)
	}
	if err := os.WriteFile(path, []byte("Speak like a pirate."), 0o600); err != nil {
		t.Fatal(err)
	}
	got := a.buildRequest(context.Background()).SystemPrompt
	if !strings.Contains(got, "Speak like a pirate.") || strings.Contains(got, "sign off") {
		t.Fatalf("edited soul.md not picked up on the next turn:\n%s", got)
	}
	a.SetSoulFile("")
	if strings.Contains(a.buildRequest(context.Background()).SystemPrompt, "pirate") {
		t.Fatal("SetSoulFile(\"\") must stop loading soul.md")
	}
}

type fakeSpendLedger struct {
	mu       sync.Mutex
	checkErr error
	checks   int
	records  []fakeSpendRecord
}

type fakeSpendRecord struct {
	model string
	usage providers.Usage
}

func (l *fakeSpendLedger) Check(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.checks++
	return l.checkErr
}

func (l *fakeSpendLedger) Record(_ context.Context, model string, usage providers.Usage) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, fakeSpendRecord{model, usage})
	return nil
}

func (l *fakeSpendLedger) snapshot() (int, []fakeSpendRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.checks, append([]fakeSpendRecord(nil), l.records...)
}

func TestSpendLedgerRecordsRunTurns(t *testing.T) {
	p := &mockProvider{responses: []providers.Response{{Content: "hi", Usage: providers.Usage{InputTokens: 12, OutputTokens: 3}}}}
	a := newTestAgent(p, nil, nil, nil)
	ledger := &fakeSpendLedger{}
	a.SetSpendLedger(ledger)

	if _, err := a.Run(context.Background(), "hello"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	checks, records := ledger.snapshot()
	if checks == 0 {
		t.Fatal("ledger was never checked before the model call")
	}
	if len(records) != 1 || records[0].model != "test-model" || records[0].usage.InputTokens != 12 || records[0].usage.OutputTokens != 3 {
		t.Fatalf("records = %+v, want one test-model 12/3 record", records)
	}
}

func TestSpendLedgerRecordsStreamTurns(t *testing.T) {
	p := &mockProvider{responses: []providers.Response{{Content: "ok", Usage: providers.Usage{InputTokens: 7, OutputTokens: 2}}}}
	a := newTestAgent(p, nil, nil, nil)
	ledger := &fakeSpendLedger{}
	a.SetSpendLedger(ledger)

	var observed []providers.Usage
	var obsMu sync.Mutex
	a.SetUsageObserver(func(_ string, u providers.Usage) {
		obsMu.Lock()
		observed = append(observed, u)
		obsMu.Unlock()
	})

	events, err := a.Stream(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for ev := range events {
		if ev.Type == EventError {
			t.Fatalf("stream error: %v", ev.Error)
		}
	}
	_, records := ledger.snapshot()
	if len(records) != 1 || records[0].usage.InputTokens != 7 || records[0].usage.OutputTokens != 2 {
		t.Fatalf("records = %+v, want one 7/2 record", records)
	}
	obsMu.Lock()
	defer obsMu.Unlock()
	if len(observed) != 1 {
		t.Fatalf("usage observer fired %d times in Stream, want 1", len(observed))
	}
}

func TestSpendLedgerRefusesTurnWhenLimitReached(t *testing.T) {
	p := &mockProvider{responses: []providers.Response{{Content: "should not be produced"}}}
	a := newTestAgent(p, nil, nil, nil)
	limitErr := errors.New("cost: daily limit exceeded: $5.00 spent today")
	a.SetSpendLedger(&fakeSpendLedger{checkErr: limitErr})

	if _, err := a.Run(context.Background(), "hello"); !errors.Is(err, limitErr) {
		t.Fatalf("Run err = %v, want the ledger's limit error", err)
	}
	if _, err := a.Stream(context.Background(), "hello"); !errors.Is(err, limitErr) {
		t.Fatalf("Stream err = %v, want the ledger's limit error", err)
	}
	p.mu.Lock()
	calls := p.callCount
	p.mu.Unlock()
	if calls != 0 {
		t.Fatalf("provider called %d times despite exhausted limit", calls)
	}
}

func TestApplyModePlanIsReadOnlyAndBuildRestoresConfig(t *testing.T) {
	reg := tools.NewRegistry()
	writes := 0
	if err := reg.Register(&mockTool{name: "write_file", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		writes++
		return json.RawMessage(`{"ok":true}`), nil
	}}); err != nil {
		t.Fatal(err)
	}
	a := newTestAgent(&mockProvider{}, reg, nil, nil)
	a.SetAutoMode("supervised")

	state, err := a.ApplyMode("plan")
	if err != nil {
		t.Fatal(err)
	}
	if !state.Planning || state.Mode != "plan" || state.Level != "safe" || a.Mode() != "plan" {
		t.Fatalf("plan state = %+v, Mode() = %q", state, a.Mode())
	}
	if _, err := a.executeTool(context.Background(), "write_file", json.RawMessage(`{"path":"x","content":"y"}`)); !errors.Is(err, security.ErrWriteDenied) {
		t.Fatalf("write in plan mode: err = %v, want ErrWriteDenied", err)
	}
	if writes != 0 {
		t.Fatal("write tool ran in plan mode")
	}

	state, err = a.ApplyMode("build")
	if err != nil {
		t.Fatal(err)
	}
	if state.Planning || state.Mode != "build" || state.Level != "supervised" {
		t.Fatalf("build state = %+v, want supervised build", state)
	}
	if _, err := a.executeTool(context.Background(), "write_file", json.RawMessage(`{"path":"x","content":"y"}`)); err != nil {
		t.Fatalf("write after build: %v", err)
	}

	for _, mode := range []string{"safe", "yolo", "auto", "supervised"} {
		state, err := a.ApplyMode(mode)
		if err != nil || state.Level != mode || state.Planning {
			t.Fatalf("ApplyMode(%q) = %+v, %v", mode, state, err)
		}
	}
	if _, err := a.ApplyMode("acceptEdits"); err == nil {
		t.Fatal("unknown mode must be rejected")
	}
}

func TestApplyModeCannotLiftConfiguredReadonly(t *testing.T) {
	a := newTestAgent(&mockProvider{}, nil, nil, nil)
	a.SetAutoMode("readonly")
	for _, mode := range []string{"yolo", "auto"} {
		if _, err := a.ApplyMode(mode); err == nil {
			t.Fatalf("ApplyMode(%q) under configured readonly must fail", mode)
		}
	}
	state, err := a.ApplyMode("build")
	if err != nil || state.Level != "readonly" || !state.ConfiguredReadonly {
		t.Fatalf("build under readonly = %+v, %v", state, err)
	}
}

func TestModeStateFor(t *testing.T) {
	cases := []struct {
		configured, pending string
		want                ModeState
	}{
		{"", "", ModeState{Level: "supervised", Mode: "build", ConfiguredLevel: "supervised"}},
		{"yolo", "", ModeState{Level: "yolo", Mode: "build", ConfiguredLevel: "yolo"}},
		{"supervised", "plan", ModeState{Level: "safe", Planning: true, Mode: "plan", ConfiguredLevel: "supervised"}},
		{"safe", "auto", ModeState{Level: "auto", Mode: "build", ConfiguredLevel: "safe"}},
		{"auto", "build", ModeState{Level: "auto", Mode: "build", ConfiguredLevel: "auto"}},
		{"readonly", "yolo", ModeState{Level: "readonly", Mode: "build", ConfiguredLevel: "readonly", ConfiguredReadonly: true}},
	}
	for _, c := range cases {
		if got := ModeStateFor(c.configured, c.pending); got != c.want {
			t.Errorf("ModeStateFor(%q, %q) = %+v, want %+v", c.configured, c.pending, got, c.want)
		}
	}
}

func TestPlanFilesUseOverkillHomeAndWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "plans"), 0o750); err != nil {
		t.Fatal(err)
	}
	homePlan := filepath.Join(home, "plans", "old-plan.md")
	if err := os.WriteFile(homePlan, []byte("# Old\n\n## Phase A\nolder work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wsPlan := filepath.Join(workspace, "PLAN.md")
	if err := os.WriteFile(wsPlan, []byte("# Workspace Plan\n\n## Phase one\ndo the thing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "plans", "rendered.html"), []byte("<html></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	found := FindPlanFiles(workspace)
	if len(found) < 2 || found[0] != wsPlan {
		t.Fatalf("FindPlanFiles = %v, want workspace PLAN.md first", found)
	}
	hasHome := false
	for _, f := range found {
		hasHome = hasHome || f == homePlan
	}
	if !hasHome {
		t.Fatalf("FindPlanFiles = %v, missing plan under OVERKILL_HOME", found)
	}

	view := handlePlanView()
	if !strings.Contains(view, filepath.Join(home, "plans", "rendered.html")) {
		t.Fatalf("/plan view ignored OVERKILL_HOME: %s", view)
	}

	a := New(Config{Provider: &mockProvider{}, Tools: tools.NewRegistry(), Tokenizer: tokenizer.NewEstimator(), Model: "m", MaxTokens: 4096, Workspace: workspace, SessionID: "s"})
	msg, handled := a.handleSlashCommand(ParseSlashCommand("/build"))
	if !handled || !strings.Contains(msg, "Workspace Plan") {
		t.Fatalf("/build did not load the workspace plan: %q", msg)
	}
}

func TestSetCompactionTriggers(t *testing.T) {
	a := newTestAgent(&mockProvider{}, nil, nil, nil)
	a.SetCompactionTriggers(30, 60)
	soft, hard := a.budgetEstimator.thresholds()
	if soft != 0.3 || hard != 0.6 {
		t.Fatalf("thresholds = %v/%v, want 0.3/0.6", soft, hard)
	}
	a.SetCompactionTriggers(0, 101)
	soft, hard = a.budgetEstimator.thresholds()
	if soft != 0.3 || hard != 0.6 {
		t.Fatalf("out-of-range triggers changed thresholds to %v/%v", soft, hard)
	}
}
