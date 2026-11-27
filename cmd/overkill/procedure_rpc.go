package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/daemon"
)

// procedureResult is what every procedure action returns (CLI --json and the
// daemon's sop.act RPC).
type procedureResult struct {
	Procedure *automation.SOP `json:"procedure"`
	// Outcome: "ok" (state changed), "completed" (all steps ran),
	// "waiting_approval" (stopped at a step that needs approve),
	// "started" (the daemon is running the steps in the background),
	// "failed" (a step failed; see error).
	Outcome string `json:"outcome"`
	Error   string `json:"error,omitempty"`
}

type procedureActParams struct {
	Op     string `json:"op"` // approve | pause | resume | cancel | run
	ID     string `json:"id"`
	StepID string `json:"step_id,omitempty"`
}

// actOnProcedure applies one action to engine. When background is set
// (inside the daemon), step execution runs on runCtx in a goroutine and the
// outcome is "started"; otherwise it runs to completion or the next approval.
func actOnProcedure(runCtx context.Context, engine *automation.SOPEngine, p procedureActParams, background bool) (procedureResult, error) {
	if p.ID == "" {
		return procedureResult{}, errors.New("procedure id required")
	}
	sop, ok := engine.Get(p.ID)
	if !ok {
		return procedureResult{}, fmt.Errorf("procedure %s: %w", p.ID, automation.ErrNotFound)
	}
	execute := func(run func() error) (procedureResult, error) {
		if background {
			go func() {
				if err := run(); err != nil && !errors.Is(err, automation.ErrStepWaiting) {
					log.Printf("procedure %s: %v", p.ID, err)
				}
			}()
			return procedureResult{Procedure: sop, Outcome: "started"}, nil
		}
		err := run()
		latest, _ := engine.Get(p.ID)
		switch {
		case err == nil:
			return procedureResult{Procedure: latest, Outcome: "completed"}, nil
		case errors.Is(err, automation.ErrStepWaiting):
			return procedureResult{Procedure: latest, Outcome: "waiting_approval"}, nil
		default:
			return procedureResult{Procedure: latest, Outcome: "failed", Error: err.Error()}, err
		}
	}
	switch p.Op {
	case "pause", "cancel":
		var err error
		if p.Op == "pause" {
			err = engine.Pause(p.ID)
		} else {
			err = engine.Cancel(p.ID)
		}
		if err != nil {
			return procedureResult{}, err
		}
		latest, _ := engine.Get(p.ID)
		return procedureResult{Procedure: latest, Outcome: "ok"}, nil
	case "approve":
		if p.StepID == "" {
			// No step named: approve the step the procedure is waiting on.
			for _, step := range sop.Steps {
				if step.Status == automation.StepWaiting {
					p.StepID = step.ID
					break
				}
			}
			if p.StepID == "" {
				return procedureResult{}, fmt.Errorf("procedure %s has no step waiting for approval: %w", p.ID, automation.ErrInvalidState)
			}
		}
		if err := engine.ApproveStep(p.ID, p.StepID); err != nil {
			return procedureResult{}, err
		}
		sop, _ = engine.Get(p.ID)
		return execute(func() error { return engine.Execute(runCtx, p.ID) })
	case "run":
		if sop.Status != automation.SOPStatusActive {
			return procedureResult{}, fmt.Errorf("procedure %s is %s, not active: %w", p.ID, sop.Status, automation.ErrInvalidState)
		}
		return execute(func() error { return engine.Execute(runCtx, p.ID) })
	case "resume":
		if sop.Status != automation.SOPStatusPaused {
			return procedureResult{}, fmt.Errorf("procedure %s is %s, not paused: %w", p.ID, sop.Status, automation.ErrInvalidState)
		}
		return execute(func() error { return engine.Resume(runCtx, p.ID) })
	}
	return procedureResult{}, fmt.Errorf("unknown procedure action %q", p.Op)
}

// registerProcedureHandlers exposes the daemon's live SOP engine so the CLI
// (and through it the desktop) changes the engine the daemon and its SOP
// webhook actually use, instead of a second copy that would overwrite it.
func registerProcedureHandlers(ctx context.Context, srv *daemon.Server, engine *automation.SOPEngine) {
	srv.Register("sop.list", func(context.Context, daemon.Request) (daemon.Response, error) {
		body, err := json.Marshal(sortedProcedures(engine.List()))
		return daemon.Response{Result: body}, err
	})
	srv.Register("sop.create", func(_ context.Context, req daemon.Request) (daemon.Response, error) {
		var sop automation.SOP
		if err := json.Unmarshal(req.Params, &sop); err != nil {
			return daemon.Response{}, fmt.Errorf("sop.create: parse: %w", err)
		}
		if err := engine.Create(&sop); err != nil {
			return daemon.Response{}, err
		}
		created, _ := engine.Get(sop.ID)
		body, err := json.Marshal(created)
		return daemon.Response{Result: body}, err
	})
	srv.Register("sop.act", func(_ context.Context, req daemon.Request) (daemon.Response, error) {
		var p procedureActParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return daemon.Response{}, fmt.Errorf("sop.act: parse: %w", err)
		}
		result, err := actOnProcedure(ctx, engine, p, true)
		if err != nil {
			return daemon.Response{}, err
		}
		body, err := json.Marshal(result)
		return daemon.Response{Result: body}, err
	})
}
