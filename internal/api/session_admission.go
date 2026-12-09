package api

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// sessionOperation is one admitted piece of work for a session. Background
// operations (model titles, auto-push) hold the slot too, but never for long
// and never in a turn's way: a turn that arrives while one runs waits for the
// done channel instead of being told the session is busy.
type sessionOperation struct {
	background bool
	done       chan struct{}
}

// admissionWait bounds how long a turn waits for background work to let go.
const admissionWait = 5 * time.Second

// beginSessionOperation serializes a turn AND its durable commit with other
// turns and session mutations. Agent.IsRunning alone ends before persistence.
func (s *Server) beginSessionOperation(id string) (func(), error) {
	return s.admitSessionOperation(id, false)
}

// beginBackgroundSessionOperation admits work that decorates a session rather
// than answering it. It never queues behind anything: if the session is busy
// the caller defers and retries later.
func (s *Server) beginBackgroundSessionOperation(id string) (func(), error) {
	return s.admitSessionOperation(id, true)
}

func (s *Server) admitSessionOperation(id string, background bool) (func(), error) {
	if id == "" {
		return nil, fmt.Errorf("session ID required")
	}
	op := s.takeSessionOperation(id, background)
	if op == nil {
		return nil, fmt.Errorf("session %q is busy; retry after its current operation finishes", id)
	}
	var releaseDatabase func()
	if s.flowQueue != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		release, acquired, err := s.flowQueue.TrySessionOperation(ctx, id)
		cancel()
		if err != nil || !acquired {
			s.dropSessionOperation(id, op)
			if err != nil {
				return nil, fmt.Errorf("session admission unavailable")
			}
			return nil, fmt.Errorf("session %q is busy in another application process", id)
		}
		releaseDatabase = release
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if releaseDatabase != nil {
				releaseDatabase()
			}
			s.dropSessionOperation(id, op)
		})
	}, nil
}

// takeSessionOperation reserves the session, or returns nil when it is already
// held. A turn arriving behind background work waits once for it to finish and
// then takes the slot; background work never waits and never overtakes a turn
// that is already queued.
func (s *Server) takeSessionOperation(id string, background bool) *sessionOperation {
	s.admissionMu.Lock()
	if s.sessionOperations == nil {
		s.sessionOperations = make(map[string]*sessionOperation)
	}
	if s.sessionBackgroundWaiters == nil {
		s.sessionBackgroundWaiters = make(map[string]int)
	}
	held := s.sessionOperations[id]
	if !background && held != nil && held.background {
		s.sessionBackgroundWaiters[id]++
		done := held.done
		s.admissionMu.Unlock()
		timedOut := false
		select {
		case <-done:
		case <-time.After(admissionWait):
			timedOut = true
		}
		s.admissionMu.Lock()
		s.sessionBackgroundWaiters[id]--
		if s.sessionBackgroundWaiters[id] <= 0 {
			delete(s.sessionBackgroundWaiters, id)
		}
		if timedOut {
			s.admissionMu.Unlock()
			return nil
		}
		held = s.sessionOperations[id]
	}
	if held != nil || (background && s.sessionBackgroundWaiters[id] > 0) {
		s.admissionMu.Unlock()
		return nil
	}
	op := &sessionOperation{background: background, done: make(chan struct{})}
	s.sessionOperations[id] = op
	s.admissionMu.Unlock()
	return op
}

func (s *Server) dropSessionOperation(id string, op *sessionOperation) {
	s.admissionMu.Lock()
	if s.sessionOperations[id] == op {
		delete(s.sessionOperations, id)
		close(op.done)
	}
	s.admissionMu.Unlock()
}

// A cancellation belongs to one admitted operation. The generation pointer
// prevents delayed cleanup or abort from cancelling a later turn of the session.
type sessionCancellation struct{ cancel context.CancelFunc }

func (s *Server) bindSessionCancellation(parent context.Context, id string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	entry := &sessionCancellation{cancel: cancel}
	s.admissionMu.Lock()
	if s.sessionCancels == nil {
		s.sessionCancels = make(map[string]*sessionCancellation)
	}
	s.sessionCancels[id] = entry
	s.admissionMu.Unlock()
	return ctx, func() {
		cancel()
		s.admissionMu.Lock()
		if s.sessionCancels[id] == entry {
			delete(s.sessionCancels, id)
		}
		s.admissionMu.Unlock()
	}
}
