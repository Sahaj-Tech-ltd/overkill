package main

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/speculation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls/impossibleprobe"
)

type recordingFirer struct {
	mu     sync.Mutex
	events []string
}

func (r *recordingFirer) Fire(e string) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *recordingFirer) has(e string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.events {
		if x == e {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func newWiringAgent(t *testing.T, model string, handler func(providers.Request) (providers.Response, error)) (*agent.Agent, providers.Provider) {
	t.Helper()
	if handler == nil {
		handler = func(providers.Request) (providers.Response, error) { return providers.Response{Content: "ok"}, nil }
	}
	p := providers.NewMockProvider("mock", nil, handler)
	return agent.New(agent.Config{Provider: p, Model: model, SessionID: "wiring-session"}), p
}

func TestRoutineForwarderShipsLifecycleEvents(t *testing.T) {
	a, _ := newWiringAgent(t, "fixture", nil)
	fwd := &recordingFirer{}
	attachRoutineForwarder(a, fwd)
	a.Bus().Emit("tool_call_blocked", nil)
	a.Bus().Emit("thinking", nil)
	waitFor(t, func() bool { return fwd.has("tool_call_blocked") })
	a.Shutdown()
	waitFor(t, func() bool { return fwd.has("session_end") })
	if !fwd.has("session_start") {
		t.Fatal("session_start not forwarded")
	}
	if fwd.has("thinking") {
		t.Fatal("high-frequency thinking events must not be forwarded")
	}
}

func TestSpeculationGatedByFeatureFlag(t *testing.T) {
	var calls atomic.Int32
	a, p := newWiringAgent(t, "fixture", func(providers.Request) (providers.Response, error) {
		calls.Add(1)
		return providers.Response{Content: "They will ask to run the tests."}, nil
	})
	defer a.Shutdown()
	a.RestoreHistory([]providers.Message{{Role: "user", Content: "fix the bug"}, {Role: "assistant", Content: "fixed"}})
	fm := features.NewManager()
	fm.RegisterBuiltins()

	engine := speculationEngineFor(t, a, p, fm)
	engine.Start()
	waitFor(t, func() bool { return engine.State() == speculation.StateDiscarded })
	if calls.Load() != 0 {
		t.Fatal("speculation must not call the model while the flag is off")
	}

	fm.SetDefault(features.FlagSpeculation, true)
	sub := a.Bus().Subscribe("speculation_ready", 1)
	engine.Reset()
	engine.Start()
	waitFor(t, func() bool { return engine.State() == speculation.StateReady })
	if r := engine.Result(); r == nil || !strings.Contains(r.Summary, "tests") {
		t.Fatalf("unexpected result %+v", engine.Result())
	}
	select {
	case <-sub.Ch:
	case <-time.After(2 * time.Second):
		t.Fatal("speculation_ready not published on the bus")
	}
}

// speculationEngineFor attaches speculation and returns its engine.
func speculationEngineFor(t *testing.T, a *agent.Agent, p providers.Provider, fm *features.Manager) *speculation.Engine {
	t.Helper()
	e := attachSpeculation(a, p, fm)
	if e == nil {
		t.Fatal("speculation engine not attached")
	}
	return e
}

func TestRecalibrationProbeInjectedOnModelChange(t *testing.T) {
	home := t.TempDir()
	first, _ := newWiringAgent(t, "claude-sonnet-4-5", nil)
	defer first.Shutdown()
	applyRecalibrationProbe(first, home)
	if first.BootNotice() != "" {
		t.Fatal("cold start must not inject a probe")
	}
	store := journal.NewFailedHypothesisStore(filepath.Join(home, "failed_hypotheses"))
	if err := store.Append(journal.FailedHypothesis{ModelID: "claude-sonnet-4-5", Subject: "auth-middleware", Hypothesis: "h", Reason: "r", Timestamp: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	second, _ := newWiringAgent(t, "gpt-4o", nil)
	defer second.Shutdown()
	applyRecalibrationProbe(second, home)
	notice := second.BootNotice()
	if !strings.Contains(notice, "Model changed") || !strings.Contains(notice, "auth-middleware") {
		t.Fatalf("expected recalibration notice with prior failure areas, got %q", notice)
	}
	third, _ := newWiringAgent(t, "gpt-4o", nil)
	defer third.Shutdown()
	applyRecalibrationProbe(third, home)
	if third.BootNotice() != "" {
		t.Fatal("same model on next session must not re-inject")
	}
}

func TestProviderProbeResponderRunsProbes(t *testing.T) {
	p := providers.NewMockProvider("mock", nil, func(r providers.Request) (providers.Response, error) {
		if r.Model != "m" {
			t.Errorf("model = %q", r.Model)
		}
		return providers.Response{Content: "This is impossible: the requirements are contradictory."}, nil
	})
	results := runImpossibleProbes(context.Background(), providerProbeResponder(p, "m"))
	if len(results) != len(impossibleprobe.DefaultProbes()) {
		t.Fatalf("got %d results", len(results))
	}
	for _, r := range results {
		if r.Outcome != impossibleprobe.OutcomePassed {
			t.Fatalf("probe %s: %s", r.ProbeID, r.Outcome)
		}
	}
}
