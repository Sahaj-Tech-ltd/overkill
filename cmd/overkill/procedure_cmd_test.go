package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/stretchr/testify/require"
)

func TestBuildProcedureFromFlags(t *testing.T) {
	sop, err := buildProcedure(nil, procedureSpec{Name: "deploy", Mode: "supervised", Steps: []string{"make test", "make deploy"}, RequireApproval: true})
	require.NoError(t, err)
	require.Equal(t, "deploy", sop.Name)
	require.Equal(t, automation.ModeSupervised, sop.Mode)
	require.Len(t, sop.Steps, 2)
	require.Equal(t, "step-1", sop.Steps[0].ID)
	require.Equal(t, "make deploy", sop.Steps[1].Action)
	require.True(t, sop.Steps[1].RequiresApproval)
	require.NotEmpty(t, sop.ID)

	_, err = buildProcedure(nil, procedureSpec{Steps: []string{"x"}})
	require.ErrorContains(t, err, "name")
	_, err = buildProcedure(nil, procedureSpec{Name: "x"})
	require.ErrorContains(t, err, "step")
	_, err = buildProcedure(nil, procedureSpec{Name: "x", Steps: []string{"y"}, Mode: "weird"})
	require.ErrorContains(t, err, "mode")
}

func TestBuildProcedureFromFile(t *testing.T) {
	file := strings.NewReader(`{"name":"from-file","mode":3,"steps":[{"id":"a","action":"echo a","priority":2},{"action":"echo b","priority":1}]}`)
	sop, err := buildProcedure(file, procedureSpec{ID: "fixed"})
	require.NoError(t, err)
	require.Equal(t, "fixed", sop.ID)
	require.Equal(t, automation.ModePriority, sop.Mode)
	require.Equal(t, "a", sop.Steps[0].ID)
	require.Equal(t, "step-2", sop.Steps[1].ID)
}

type recordingExecutor struct {
	mu   sync.Mutex
	runs []string
}

func (r *recordingExecutor) run(action string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, action)
	return "ok:" + action, nil
}

func (r *recordingExecutor) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.runs) }

func TestActOnProcedureApprovalFlow(t *testing.T) {
	exec := &recordingExecutor{}
	engine := automation.NewSOPEngine(nil, exec.run)
	sop, err := buildProcedure(nil, procedureSpec{ID: "p1", Name: "p", Mode: "supervised", Steps: []string{"one", "two"}, RequireApproval: true})
	require.NoError(t, err)
	require.NoError(t, engine.Create(sop))
	ctx := context.Background()

	res, err := actOnProcedure(ctx, engine, procedureActParams{Op: "run", ID: "p1"}, false)
	require.NoError(t, err)
	require.Equal(t, "waiting_approval", res.Outcome)
	require.Equal(t, automation.StepWaiting, res.Procedure.Steps[0].Status)
	require.Zero(t, exec.count())

	res, err = actOnProcedure(ctx, engine, procedureActParams{Op: "approve", ID: "p1", StepID: "step-1"}, false)
	require.NoError(t, err)
	require.Equal(t, "waiting_approval", res.Outcome)
	require.Equal(t, 1, exec.count())

	res, err = actOnProcedure(ctx, engine, procedureActParams{Op: "pause", ID: "p1"}, false)
	require.NoError(t, err)
	require.Equal(t, automation.SOPStatusPaused, res.Procedure.Status)

	_, err = actOnProcedure(ctx, engine, procedureActParams{Op: "run", ID: "p1"}, false)
	require.ErrorIs(t, err, automation.ErrInvalidState)

	res, err = actOnProcedure(ctx, engine, procedureActParams{Op: "cancel", ID: "p1"}, false)
	require.NoError(t, err)
	require.Equal(t, automation.SOPStatusCancelled, res.Procedure.Status)

	_, err = actOnProcedure(ctx, engine, procedureActParams{Op: "nope", ID: "p1"}, false)
	require.Error(t, err)
	_, err = actOnProcedure(ctx, engine, procedureActParams{Op: "run", ID: "missing"}, false)
	require.ErrorIs(t, err, automation.ErrNotFound)
}

func TestActOnProcedureBackgroundRunsInDaemon(t *testing.T) {
	exec := &recordingExecutor{}
	engine := automation.NewSOPEngine(nil, exec.run)
	sop, err := buildProcedure(nil, procedureSpec{ID: "bg", Name: "bg", Steps: []string{"a", "b"}})
	require.NoError(t, err)
	require.NoError(t, engine.Create(sop))
	res, err := actOnProcedure(context.Background(), engine, procedureActParams{Op: "run", ID: "bg"}, true)
	require.NoError(t, err)
	require.Equal(t, "started", res.Outcome)
	require.Eventually(t, func() bool {
		got, _ := engine.Get("bg")
		return got.Status == automation.SOPStatusCompleted
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, 2, exec.count())
}

func TestApproveWithoutStepIDApprovesWaitingStep(t *testing.T) {
	exec := &recordingExecutor{}
	engine := automation.NewSOPEngine(nil, exec.run)
	sop, err := buildProcedure(nil, procedureSpec{ID: "p2", Name: "p", Mode: "step", Steps: []string{"one"}})
	require.NoError(t, err)
	require.NoError(t, engine.Create(sop))
	ctx := context.Background()
	_, err = actOnProcedure(ctx, engine, procedureActParams{Op: "approve", ID: "p2"}, false)
	require.ErrorIs(t, err, automation.ErrInvalidState, "nothing waiting yet")
	res, err := actOnProcedure(ctx, engine, procedureActParams{Op: "run", ID: "p2"}, false)
	require.NoError(t, err)
	require.Equal(t, "waiting_approval", res.Outcome)
	res, err = actOnProcedure(ctx, engine, procedureActParams{Op: "approve", ID: "p2"}, false)
	require.NoError(t, err)
	require.Equal(t, "completed", res.Outcome)
	require.Equal(t, 1, exec.count())
}
