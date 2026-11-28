package tools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Success-path tests inject their runner explicitly. Production defaults must
// never manufacture a successful delegation when credentials are unavailable.
func newTestManager() *subagent.Manager {
	manager := subagent.NewManager(subagent.Config{MaxDepth: 2, MaxChildren: 5})
	manager.SetWorkerFactory(func(cfg subagent.RealWorkerConfig) (subagent.WorkerRunner, error) {
		return delegateTestRunner{cfg: cfg}, nil
	})
	return manager
}

type delegateTestRunner struct{ cfg subagent.RealWorkerConfig }

func (r delegateTestRunner) Run(ctx context.Context) (*subagent.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &subagent.Result{TaskIndex: r.cfg.TaskIndex, Status: "completed", Summary: r.cfg.Goal, ExitReason: "completed"}, nil
}

func TestDelegateTool_Name(t *testing.T) {
	d := NewDelegateTool(nil)
	assert.Equal(t, "delegate_task", d.Name())
}

func TestDelegateTool_DisabledWhenNilManager(t *testing.T) {
	d := NewDelegateTool(nil)

	input, _ := json.Marshal(map[string]string{
		"goal": "do something",
	})

	out, err := d.Execute(context.Background(), input)
	require.NoError(t, err)

	var result map[string]string
	require.NoError(t, json.Unmarshal(out, &result))
	assert.Contains(t, result["error"], "not configured")
}

func TestDelegateTool_SingleGoal(t *testing.T) {
	d := NewDelegateTool(newTestManager())

	input, _ := json.Marshal(map[string]string{
		"goal": "fix the auth bug",
	})

	out, err := d.Execute(context.Background(), input)
	require.NoError(t, err)

	var result subagent.Result
	require.NoError(t, json.Unmarshal(out, &result))
	assert.Equal(t, "completed", result.Status)
	assert.Equal(t, "fix the auth bug", result.Summary)
	assert.Empty(t, result.FilesWritten)
}

func TestDelegateTool_BatchTasks(t *testing.T) {
	d := NewDelegateTool(newTestManager())

	input, _ := json.Marshal(map[string]any{
		"tasks": []map[string]string{
			{"goal": "refactor auth module"},
			{"goal": "add rate limiting"},
		},
	})

	out, err := d.Execute(context.Background(), input)
	require.NoError(t, err)

	var wrapper struct {
		Results []*subagent.Result `json:"results"`
	}
	require.NoError(t, json.Unmarshal(out, &wrapper))
	require.Len(t, wrapper.Results, 2)
	for i, r := range wrapper.Results {
		assert.Equal(t, "completed", r.Status, "task %d status", i)
		assert.Equal(t, i, r.TaskIndex)
		assert.Empty(t, r.FilesWritten)
	}
}

func TestDelegateTool_ValidationNoGoal(t *testing.T) {
	d := NewDelegateTool(newTestManager())

	out, err := d.Execute(context.Background(), json.RawMessage(`{}`))
	require.NoError(t, err)

	var result map[string]string
	require.NoError(t, json.Unmarshal(out, &result))
	assert.Contains(t, result["error"], "goal")
}

func TestDelegateTool_ContractRequiresFactory(t *testing.T) {
	d := NewDelegateTool(newTestManager())
	c := map[string]any{
		"contract": map[string]any{
			"id":   "c1",
			"goal": "do thing",
			"expected_outputs": []map[string]string{
				{"kind": "file", "spec": "out.go"},
			},
			"on_context_full": "compact_and_continue",
		},
	}
	in, _ := json.Marshal(c)
	out, err := d.Execute(context.Background(), in)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(out, &got))
	assert.Contains(t, got["error"], "driver factory")
}

func TestDelegateTool_ContractWithFactory_SpawnsAndWaits(t *testing.T) {
	mgr := newTestManager()
	mgr.SetDriverFactory(func(c *subagent.Contract) (subagent.StepDriver, error) {
		return &fakeStepDriver{specs: []string{"out.go"}, completeAt: 2}, nil
	})
	d := NewDelegateTool(mgr)
	in, _ := json.Marshal(map[string]any{
		"wait": true,
		"contract": map[string]any{
			"id":   "c-wait",
			"goal": "do thing",
			"expected_outputs": []map[string]string{
				{"kind": "file", "spec": "out.go"},
			},
			"on_context_full": "compact_and_continue",
		},
	})
	out, err := d.Execute(context.Background(), in)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(out, &got))
	assert.Equal(t, "c-wait", got["id"])
	assert.NotNil(t, got["final_report"])
}

// fakeStepDriver is the minimal driver for delegate contract tests.
type fakeStepDriver struct {
	steps      int
	completeAt int
	specs      []string
}

func (f *fakeStepDriver) Step(ctx context.Context) subagent.StepResult {
	f.steps++
	return subagent.StepResult{ToolCalls: 1}
}
func (f *fakeStepDriver) Budget() subagent.BudgetSnapshot {
	return subagent.BudgetSnapshot{CurrentTokens: 10, MaxTokens: 100000}
}
func (f *fakeStepDriver) Compact(ctx context.Context) (subagent.BudgetSnapshot, error) {
	return f.Budget(), nil
}
func (f *fakeStepDriver) CheckOutput(ctx context.Context, _ []subagent.Output) []string {
	if f.completeAt > 0 && f.steps >= f.completeAt {
		return f.specs
	}
	return nil
}

func TestDelegateTool_DefaultRequiresToolCapableWorker(t *testing.T) {
	for _, batch := range []bool{false, true} {
		manager := subagent.NewManager(subagent.Config{MaxDepth: 2, MaxChildren: 5})
		tool := NewDelegateTool(manager)
		input := json.RawMessage(`{"goal":"read and patch a workspace file"}`)
		expectedCount := 1
		if batch {
			input = json.RawMessage(`{"tasks":[{"goal":"first file"},{"goal":"second file"}]}`)
			expectedCount = 2
		}
		out, err := tool.Execute(context.Background(), input)
		require.ErrorIs(t, err, subagent.ErrUnsupportedCapability)
		assert.Contains(t, err.Error(), "tool-capable contract driver")
		assert.Empty(t, out, "unconfigured tools must not return invented completed payloads")
		assert.Zero(t, manager.ActiveCount())
		cost := manager.CostSummary()
		assert.Equal(t, expectedCount, cost.ChildrenCount)
		assert.Zero(t, cost.TotalIn)
		assert.Zero(t, cost.TotalOut)
		assert.Zero(t, cost.TotalCost)
	}
}

func TestDelegateTool_DefaultContractRequiresActualDriver(t *testing.T) {
	manager := subagent.NewManager(subagent.Config{})
	tool := NewDelegateTool(manager)
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"wait":true,"contract":{"id":"unsupported-tools","goal":"edit a file","expected_outputs":[{"kind":"file","spec":"out.go"}],"on_context_full":"compact_and_continue"}}`))
	require.NoError(t, err)
	var response map[string]any
	require.NoError(t, json.Unmarshal(out, &response))
	assert.Contains(t, response["error"], "driver factory")
	assert.NotContains(t, response, "final_report")
	assert.NotContains(t, response, "status")
	assert.Empty(t, manager.AutonomousList())
	assert.Zero(t, manager.CostSummary().ChildrenCount)
}

// gatedStepDriver completes its output only once release is closed, and
// reports a context error from Step when its context is cancelled.
type gatedStepDriver struct {
	release chan struct{}
	spec    string
}

func (g *gatedStepDriver) Step(ctx context.Context) subagent.StepResult {
	select {
	case <-g.release:
		return subagent.StepResult{ToolCalls: 1}
	case <-ctx.Done():
		return subagent.StepResult{Err: ctx.Err()}
	}
}
func (g *gatedStepDriver) Budget() subagent.BudgetSnapshot {
	return subagent.BudgetSnapshot{CurrentTokens: 10, MaxTokens: 100000}
}
func (g *gatedStepDriver) Compact(ctx context.Context) (subagent.BudgetSnapshot, error) {
	return g.Budget(), nil
}
func (g *gatedStepDriver) CheckOutput(ctx context.Context, _ []subagent.Output) []string {
	select {
	case <-g.release:
		return []string{g.spec}
	default:
		return nil
	}
}

// delegate_task {contract} without wait returns at once; the child must keep
// running after the agent's turn (the tool call's context) ends.
func TestDelegateTool_ContractWithoutWaitOutlivesTheTurn(t *testing.T) {
	mgr := newTestManager()
	driver := &gatedStepDriver{release: make(chan struct{}), spec: "out.go"}
	mgr.SetDriverFactory(func(c *subagent.Contract) (subagent.StepDriver, error) { return driver, nil })
	d := NewDelegateTool(mgr)
	in, _ := json.Marshal(map[string]any{"contract": map[string]any{
		"id": "c-bg", "goal": "do thing",
		"expected_outputs": []map[string]string{{"kind": "file", "spec": "out.go"}},
	}})
	turn, endTurn := context.WithCancel(context.Background())
	out, err := d.Execute(turn, in)
	require.NoError(t, err)
	assert.Contains(t, string(out), "spawned")
	endTurn()
	time.Sleep(100 * time.Millisecond)
	close(driver.release)
	waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rep, err := mgr.AutonomousWait(waitCtx, "c-bg")
	require.NoError(t, err)
	require.NotNil(t, rep)
	assert.Equal(t, "completed", rep.Status, "reason: %s", rep.Reason)
}
