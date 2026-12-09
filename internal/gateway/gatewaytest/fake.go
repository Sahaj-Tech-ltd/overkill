// Package gatewaytest holds test doubles shared by the gateway channel
// tests: a fake agent that records prompts and answers with a fixed reply.
package gatewaytest

import (
	"context"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

// Agent is a gateway.AgentSender that records every prompt and streams
// Reply back as one token. Delay, when set, is slept before answering.
type Agent struct {
	mu        sync.Mutex
	sessionID string
	inputs    []string
	Reply     string
	Delay     time.Duration
}

var _ gateway.AgentSender = (*Agent)(nil)

// NewDispatcher returns a dispatcher (no router) driving a.
func NewDispatcher(a *Agent) *gateway.Dispatcher {
	d := gateway.NewDispatcher(a, nil)
	d.UpdateEvery = 10 * time.Millisecond
	return d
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
	reply, delay := f.Reply, f.Delay
	f.mu.Unlock()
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

// Inputs returns the prompts received so far.
func (f *Agent) Inputs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.inputs...)
}

// WaitInputs polls until at least n prompts arrived or timeout passes.
func (f *Agent) WaitInputs(n int, timeout time.Duration) []string {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if got := f.Inputs(); len(got) >= n {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	return f.Inputs()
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

// Recorder collects request bodies a fake vendor API received.
type Recorder struct {
	mu   sync.Mutex
	reqs []Request
}

// Request is one recorded call.
type Request struct {
	Method, Path, Query, Auth string
	Header                    map[string]string
	Body                      []byte
}

// Add records a request.
func (r *Recorder) Add(q Request) {
	r.mu.Lock()
	r.reqs = append(r.reqs, q)
	r.mu.Unlock()
}

// All returns the recorded requests.
func (r *Recorder) All() []Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Request(nil), r.reqs...)
}

// Wait polls until match returns true for some recorded request.
func (r *Recorder) Wait(timeout time.Duration, match func(Request) bool) (Request, bool) {
	deadline := time.Now().Add(timeout)
	for {
		for _, q := range r.All() {
			if match(q) {
				return q, true
			}
		}
		if time.Now().After(deadline) {
			return Request{}, false
		}
		time.Sleep(5 * time.Millisecond)
	}
}
