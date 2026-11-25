// Package gatewaytest holds test doubles shared by the gateway channel
// packages: a fake AgentSender and a helper that builds a real
// Dispatcher around it. Only tests import it.
package gatewaytest

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

// Agent is a fake gateway.AgentSender. Stream records the input and
// answers with Reply (or ReplyFn(input) when set) after Delay.
type Agent struct {
	mu        sync.Mutex
	sessionID string
	inputs    []string
	Reply     string
	ReplyFn   func(in string) string
	Delay     time.Duration
}

// Inputs returns every prompt the dispatcher sent so far.
func (f *Agent) Inputs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.inputs...)
}

// WaitInputs waits until at least n prompts arrived and returns them.
func (f *Agent) WaitInputs(t testing.TB, n int) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if got := f.Inputs(); len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("agent got %d inputs, want %d: %q", len(f.Inputs()), n, f.Inputs())
	return nil
}

func (f *Agent) SessionID() string { f.mu.Lock(); defer f.mu.Unlock(); return f.sessionID }
func (f *Agent) SetSessionID(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessionID = id
}

func (f *Agent) Stream(ctx context.Context, in string) (<-chan agent.StreamEvent, error) {
	f.mu.Lock()
	f.inputs = append(f.inputs, in)
	reply, fn, delay := f.Reply, f.ReplyFn, f.Delay
	f.mu.Unlock()
	if fn != nil {
		reply = fn(in)
	}
	ch := make(chan agent.StreamEvent, 2)
	go func() {
		defer close(ch)
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return
			}
		}
		ch <- agent.StreamEvent{Type: agent.EventToken, Content: reply}
	}()
	return ch, nil
}

func (f *Agent) EStop()                                    {}
func (f *Agent) Interrupt()                                {}
func (f *Agent) SetQuestionFunc(agent.QuestionFunc)        {}
func (f *Agent) Undo() (string, error)                     { return "", nil }
func (f *Agent) Retry(context.Context) (string, error)     { return "", nil }
func (f *Agent) Steer(string) string                       { return "" }
func (f *Agent) Fork(string) (string, error)               { return "", nil }
func (f *Agent) Snapshot(string) (string, error)           { return "", nil }
func (f *Agent) Rollback(int) (string, error)              { return "", nil }
func (f *Agent) Snapshots() (string, error)                { return "", nil }
func (f *Agent) SetGoal(context.Context, string) error     { return nil }
func (f *Agent) GetGoal(context.Context) (string, error)   { return "", nil }
func (f *Agent) PauseGoal(context.Context) error           { return nil }
func (f *Agent) ResumeGoal(context.Context) error          { return nil }
func (f *Agent) ClearGoal(context.Context) error           { return nil }
func (f *Agent) ExportHistory(path string) (string, error) { return path, nil }
func (f *Agent) SetThinkingLevel(string)                   {}
func (f *Agent) ThinkingLevel() string                     { return "off" }
func (f *Agent) Mode() string                              { return "build" }
func (f *Agent) IsBusy() bool                              { return false }
func (f *Agent) Compact(context.Context) (*agent.CompactResult, error) {
	return &agent.CompactResult{}, nil
}

// Dispatcher returns a real gateway.Dispatcher (with a session router in
// a temp dir) that hands every turn to ag.
func Dispatcher(t testing.TB, ag gateway.AgentSender) *gateway.Dispatcher {
	t.Helper()
	router, err := gateway.NewSessionRouter(filepath.Join(t.TempDir(), "router.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := gateway.NewDispatcher(ag, router)
	d.UpdateEvery = 10 * time.Millisecond
	d.MaxReqsPerMinute = 1000
	return d
}

// Eventually polls cond until it is true or 10s pass.
func Eventually(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
