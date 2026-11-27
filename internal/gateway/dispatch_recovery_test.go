package gateway

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
)

type fakeCheckpoints struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeCheckpoints) record(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}
func (f *fakeCheckpoints) Snapshot(_ context.Context, sid, name string) (string, error) {
	f.record("snapshot " + sid + " " + name)
	return "snapshot cp-1 saved", nil
}
func (f *fakeCheckpoints) Rollback(_ context.Context, sid string, n int) (string, error) {
	f.record("rollback " + sid)
	return "restored cp-1", nil
}
func (f *fakeCheckpoints) List(_ context.Context, sid string) (string, error) {
	f.record("list " + sid)
	return "1 snapshot", nil
}

func TestDispatch_SnapshotCommandsUseCheckpointBackend(t *testing.T) {
	r, _ := NewSessionRouter("")
	_ = r.Bind("telegram", "42", "", "sess-42")
	d := NewDispatcher(&fakeAgent{}, r)
	cps := &fakeCheckpoints{}
	d.Checkpoints = cps
	for _, tc := range []struct{ cmd, want string }{
		{"/snapshot before-refactor", "cp-1 saved"},
		{"/snapshots", "1 snapshot"},
		{"/rollback 0", "restored cp-1"},
	} {
		reply := &fakeReply{}
		d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "42", Text: tc.cmd}, reply)
		if got := waitFinal(t, reply); !strings.Contains(got, tc.want) {
			t.Fatalf("%s: reply %q, want %q", tc.cmd, got, tc.want)
		}
	}
	want := []string{"snapshot sess-42 before-refactor", "list sess-42", "rollback sess-42"}
	if strings.Join(cps.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %v, want %v", cps.calls, want)
	}
}

func TestDispatch_ForkTargetsChatSession(t *testing.T) {
	r, _ := NewSessionRouter("")
	_ = r.Bind("telegram", "42", "", "sess-42")
	a := &fakeAgent{sessionID: "other-chat"}
	d := NewDispatcher(a, r)
	reply := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "42", Text: "/fork try-b"}, reply)
	got := waitFinal(t, reply)
	if !strings.Contains(got, "fork-try-b") || !strings.Contains(got, "/attach fork-try-b") {
		t.Fatalf("fork reply %q", got)
	}
	if a.SessionID() != "sess-42" {
		t.Fatalf("fork ran against session %q, want sess-42", a.SessionID())
	}
}

// /think must reach the agent (whose /think toggles preambles and sequential
// mode) instead of setting the provider thinking level.
type thinkAgent struct {
	fakeAgent
	levels []string
}

func (t *thinkAgent) SetThinkingLevel(level string) { t.levels = append(t.levels, level) }

func TestDispatch_ThinkDelegatesToAgent(t *testing.T) {
	a := &thinkAgent{fakeAgent: fakeAgent{feed: []agent.StreamEvent{{Type: agent.EventToken, Content: "Thinking on"}}}}
	r, _ := NewSessionRouter("")
	d := NewDispatcher(a, r)
	d.UpdateEvery = 5 * time.Millisecond
	reply := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "7", Text: "/think"}, reply)
	if got := waitFinal(t, reply); !strings.Contains(got, "Thinking on") {
		t.Fatalf("reply %q", got)
	}
	a.mu.Lock()
	input := a.gotInput
	a.mu.Unlock()
	if input != "/think" {
		t.Fatalf("agent got %q, want /think", input)
	}
	if len(a.levels) != 0 {
		t.Fatalf("thinking level changed: %v", a.levels)
	}
}
