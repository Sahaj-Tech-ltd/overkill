package api

import (
	"context"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/speculation"
)

// speculationPollInterval is how often speculation.next re-reads the
// engine's state while a prediction is running.
const speculationPollInterval = 100 * time.Millisecond

// SpeculationNextResult is the speculation.next RPC result.
type SpeculationNextResult struct {
	// Available is false when the session has no speculation engine (no
	// live agent for the session, or the host did not attach one).
	Available bool `json:"available"`
	// State is the engine state after waiting: idle, running (wait ran out),
	// ready, accepted or discarded (feature flag off, model error, timeout
	// or a new message).
	State   string `json:"state,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// handleSpeculationNext serves speculation.next {session_id, wait_ms?}.
//
// The speculation engine (feature flag "speculation") predicts the user's
// next request after a turn ends, so its speculation_ready bus event arrives
// after the turn stream has already closed and cannot ride on /stream. The
// desktop and TUI call this once a turn is done: it waits while the
// prediction is running, up to wait_ms (default and cap: the engine's own
// MaxDuration, after which the engine always leaves "running"), and returns
// the prediction when one is ready.
func (s *Server) handleSpeculationNext(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		SessionID string `json:"session_id"`
		WaitMS    *int   `json:"wait_ms"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.SessionID == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "session_id is required"}
	}
	if p.WaitMS != nil && *p.WaitMS < 0 {
		return nil, &RPCError{Code: InvalidParams, Message: "wait_ms must be >= 0"}
	}
	s.mu.RLock()
	a := s.agents[p.SessionID]
	s.mu.RUnlock()
	if a == nil {
		return &SpeculationNextResult{Available: false}, nil
	}
	engine := a.Speculation()
	if engine == nil {
		return &SpeculationNextResult{Available: false}, nil
	}

	wait := engine.MaxDuration
	if p.WaitMS != nil {
		if requested := time.Duration(*p.WaitMS) * time.Millisecond; requested < wait {
			wait = requested
		}
	}
	state := waitWhileSpeculating(ctx, engine, wait)
	out := &SpeculationNextResult{Available: true, State: state.String()}
	if state == speculation.StateReady {
		if r := engine.Result(); r != nil {
			out.Summary = r.Summary
		}
	}
	return out, nil
}

// waitWhileSpeculating returns the engine's state once it is no longer
// running, the wait has elapsed, or ctx ends.
func waitWhileSpeculating(ctx context.Context, engine *speculation.Engine, wait time.Duration) speculation.State {
	state := engine.State()
	if state != speculation.StateRunning || wait <= 0 {
		return state
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(speculationPollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return engine.State()
		case <-deadline.C:
			return engine.State()
		case <-tick.C:
			if state = engine.State(); state != speculation.StateRunning {
				return state
			}
		}
	}
}
