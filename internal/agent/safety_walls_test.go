package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls/deployhours"
	"github.com/stretchr/testify/require"
)

type recordedAlert struct{ kind, message, session string }

type alertRecorder struct {
	mu     sync.Mutex
	alerts []recordedAlert
}

func (r *alertRecorder) Create(kind, message, session string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.alerts = append(r.alerts, recordedAlert{kind, message, session})
	return nil
}

func (r *alertRecorder) kinds() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, a := range r.alerts {
		out = append(out, a.kind)
	}
	return out
}

// 2026-11-27 23:30 UTC is a Friday, late at night; Tuesday noon is not risky.
var (
	riskyTime = time.Date(2026, 11, 27, 23, 30, 0, 0, time.UTC)
	calmTime  = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
)

func deployGate(t *testing.T, at time.Time, action string) *deployhours.Gate {
	t.Helper()
	cfg := config.DefaultDeployHours()
	cfg.Timezone = "UTC"
	cfg.Action = action
	g, err := deployhours.New(cfg, deployhours.WithClock(func() time.Time { return at }), deployhours.WithBranchResolver(func() string { return "main" }))
	require.NoError(t, err)
	return g
}

func TestDeployHoursConfirmAsksEvenInAutoAndIsNotRemembered(t *testing.T) {
	a := &Agent{}
	a.SetAutoMode("auto")
	alerts := &alertRecorder{}
	a.SetAlertSink(alerts)
	a.SetDeployHoursGate(deployGate(t, riskyTime, config.DeployHoursConfirm))
	var asked []string
	a.SetApprovalFunc(func(tool, args, risk string) Approval {
		asked = append(asked, args)
		return Approval{Allow: true, Persist: true}
	})
	push := `{"command":"git push origin main"}`
	require.True(t, a.checkToolApproval("shell", push))
	require.Len(t, asked, 1, "auto never asks, but the wall does at 23:30 on a Friday")
	require.Contains(t, a.ApprovalNotice("shell", push), "Deploy-hours wall: git push to main needs your explicit approval during late night")
	require.True(t, a.checkToolApproval("shell", push))
	require.Len(t, asked, 2, "allow for this chat never covers a wall decision")
	require.True(t, a.checkToolApproval("shell", `{"command":"go test ./..."}`))
	require.Len(t, asked, 2, "ordinary commands are not gated")
	require.Equal(t, []string{"deploy_hours", "deploy_hours"}, alerts.kinds())

	// Nobody to ask: refused.
	b := &Agent{}
	b.SetAutoMode("auto")
	b.SetDeployHoursGate(deployGate(t, riskyTime, config.DeployHoursConfirm))
	require.False(t, b.checkToolApproval("shell", `{"command":"kubectl apply -f prod.yaml"}`))
	require.False(t, b.checkToolApproval("fs", `{"action":"write","path":"internal/auth/token.go","content":"x"}`))

	// Outside the windows the wall stays out of the way.
	c := &Agent{}
	c.SetAutoMode("auto")
	c.SetDeployHoursGate(deployGate(t, calmTime, config.DeployHoursConfirm))
	require.True(t, c.checkToolApproval("shell", push))
	require.Empty(t, c.ApprovalNotice("shell", push))
}

func TestDeployHoursBlockRefusesBeforeExecution(t *testing.T) {
	reg := tools.NewRegistry()
	ran := 0
	require.NoError(t, reg.Register(&mockTool{name: "shell", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		ran++
		return json.RawMessage(`{"exit_code":0}`), nil
	}}))
	p := &mockProvider{responses: []providers.Response{
		{ToolCalls: []providers.ToolCall{{ID: "1", Name: "shell", Arguments: `{"command":"git push --force origin feature"}`}}},
		{Content: "ok"},
	}}
	a := newTestAgent(p, reg, nil, nil)
	a.SetAutoMode("auto")
	a.SetDeployHoursGate(deployGate(t, riskyTime, config.DeployHoursBlock))
	var events []string
	a.SetEventFn(func(event string, payload map[string]any) {
		if event == "deploy_hours" || event == "tool_call_blocked" {
			events = append(events, event+":"+payload["reason"].(string))
		}
	})
	_, err := a.Run(context.Background(), "push it")
	require.NoError(t, err)
	require.Zero(t, ran, "a blocked push never runs")
	require.Len(t, events, 2)
	require.Contains(t, events[0], "deploy_hours:Deploy-hours wall: git push --force is blocked during late night")
	require.Contains(t, events[1], "tool_call_blocked:Deploy-hours wall")
}

func TestDeployActionPaths(t *testing.T) {
	act := deployAction("patch", `{"patch":"--- a/db/migrations/1.sql\n+++ b/db/migrations/1.sql\n@@\n+x"}`)
	require.Contains(t, act.Paths, "db/migrations/1.sql")
	act = deployAction("shell", `{"command":"echo x > internal/auth/keys.go"}`)
	require.Contains(t, strings.Join(act.Paths, " "), "internal/auth/keys.go")
	require.True(t, deployAction("git", `{"action":"push"}`).GitPush)
	require.Empty(t, deployAction("fs", `{"action":"read","path":"internal/auth/a.go"}`).Paths)
}

func repeatingAgent(t *testing.T, calls int, args func(i int) string, result func(i int) (json.RawMessage, error)) (*Agent, *int) {
	t.Helper()
	reg := tools.NewRegistry()
	ran := 0
	require.NoError(t, reg.Register(&mockTool{name: "shell", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		i := ran
		ran++
		return result(i)
	}}))
	var responses []providers.Response
	for i := 0; i < calls; i++ {
		responses = append(responses, providers.Response{ToolCalls: []providers.ToolCall{{ID: fmt.Sprintf("c%d", i), Name: "shell", Arguments: args(i)}}})
	}
	responses = append(responses, providers.Response{Content: "done"})
	a := newTestAgent(&mockProvider{responses: responses}, reg, nil, nil)
	a.SetAutoMode("auto")
	return a, &ran
}

func systemNotes(a *Agent) []string {
	var out []string
	for _, m := range a.History() {
		if m.Role == "system" && strings.HasPrefix(m.Content, "Loop detector") {
			out = append(out, m.Content)
		}
	}
	return out
}

func TestLoopDetectorSteersOnRepeatedCall(t *testing.T) {
	a, ran := repeatingAgent(t, 3, func(int) string { return `{"command":"go test ./...", "timeout_seconds": 60}` },
		func(int) (json.RawMessage, error) { return json.RawMessage(`{"exit_code":0,"stdout":"ok"}`), nil })
	alerts := &alertRecorder{}
	a.SetAlertSink(alerts)
	var events []map[string]any
	a.SetEventFn(func(event string, payload map[string]any) {
		if event == "loop_detected" {
			events = append(events, payload)
		}
	})
	res, err := a.Run(context.Background(), "test")
	require.NoError(t, err)
	require.Equal(t, "done", res.Response)
	require.Equal(t, 3, *ran)
	notes := systemNotes(a)
	require.Len(t, notes, 1)
	require.Contains(t, notes[0], "called shell with the same arguments 3 times")
	require.Len(t, events, 1)
	require.Equal(t, "steer", events[0]["action"])
	require.Equal(t, []string{"loop_detected"}, alerts.kinds())
}

func TestLoopDetectorStopsOnRepeatedFailureAfterSteers(t *testing.T) {
	// Different arguments each time, same failure: steer, steer, then stop.
	a, ran := repeatingAgent(t, 20, func(i int) string { return fmt.Sprintf(`{"command":"go build ./cmd/tool%d"}`, i) },
		func(i int) (json.RawMessage, error) {
			return json.RawMessage(`{"exit_code":1,"stdout":"main.go:12:3: undefined: Foo"}`), nil
		})
	res, err := a.Run(context.Background(), "build")
	require.NoError(t, err)
	require.True(t, res.Blocked)
	require.Contains(t, res.Response, "Loop detector stopped this turn")
	require.Contains(t, res.Response, "same shell failure 3 times")
	require.Equal(t, 9, *ran, "two steers at 3 and 6 failures, stop at 9")
	require.Len(t, systemNotes(a), 2)
}

func TestLoopDetectorStopActionAndDisabled(t *testing.T) {
	a, ran := repeatingAgent(t, 10, func(i int) string { return fmt.Sprintf(`{"command":"ls dir%d"}`, i) },
		func(int) (json.RawMessage, error) { return nil, errors.New("permission denied (os error 13)") })
	a.SetLoopDetection(config.LoopDetectionConfig{Enabled: true, RepeatThreshold: 4, FailureThreshold: 2, Window: 10, Action: config.LoopStop})
	res, err := a.Run(context.Background(), "x")
	require.NoError(t, err)
	require.True(t, res.Blocked)
	require.Equal(t, 2, *ran, "failure threshold 2 with action stop")

	b, ranB := repeatingAgent(t, 5, func(int) string { return `{"command":"ls"}` },
		func(int) (json.RawMessage, error) { return json.RawMessage(`{"exit_code":0}`), nil })
	cfg := config.DefaultLoopDetection()
	cfg.Enabled = false
	b.SetLoopDetection(cfg)
	res, err = b.Run(context.Background(), "x")
	require.NoError(t, err)
	require.NotContains(t, res.BlockReason, "Loop detector")
	require.Equal(t, 5, *ranB)
	require.Empty(t, systemNotes(b))
}

func TestLoopDetectorStreamPath(t *testing.T) {
	a, ran := repeatingAgent(t, 10, func(int) string { return `{"command":"make"}` },
		func(int) (json.RawMessage, error) {
			return json.RawMessage(`{"exit_code":2,"stdout":"make: *** No rule"}`), nil
		})
	a.SetLoopDetection(config.LoopDetectionConfig{Enabled: true, RepeatThreshold: 3, FailureThreshold: 3, Window: 20, Action: config.LoopSteer, StopAfterSteers: 1})
	events, err := a.Stream(context.Background(), "make it")
	require.NoError(t, err)
	var phases []string
	var done *RunResult
	for ev := range events {
		if ev.Type == EventStatus {
			phases = append(phases, ev.Phase)
		}
		if ev.Type == EventDone {
			done = ev.Result
		}
	}
	require.NotNil(t, done)
	require.True(t, done.Blocked)
	require.Equal(t, 6, *ran)
	loops := 0
	for _, p := range phases {
		if p == "loop_detected" {
			loops++
		}
	}
	require.Equal(t, 2, loops, "one steer, then the stop")
	require.Equal(t, "blocked", phases[len(phases)-1])

	// A new turn starts with a clean window.
	a.resetLoops()
	require.Nil(t, a.observeLoops([]providers.ToolCall{{Name: "shell", Arguments: `{"command":"make"}`}}, []ToolResult{{ToolName: "shell", Output: json.RawMessage(`{"exit_code":2}`)}}))
}

// The fix-and-retest cycle re-runs the same command with a different result
// each time: progress, not a loop.
func TestLoopDetectorIgnoresSameCallWithChangingResult(t *testing.T) {
	a, ran := repeatingAgent(t, 6, func(int) string { return `{"command":"go test ./..."}` },
		func(i int) (json.RawMessage, error) {
			return json.RawMessage(fmt.Sprintf(`{"exit_code":1,"stdout":"--- FAIL: TestCase%c"}`, 'A'+i)), nil
		})
	res, err := a.Run(context.Background(), "fix the tests")
	require.NoError(t, err)
	require.Equal(t, "done", res.Response)
	require.Equal(t, 6, *ran)
	require.Empty(t, systemNotes(a))

	// Timings alone do not make an identical outcome look new.
	b, ranB := repeatingAgent(t, 3, func(int) string { return `{"command":"go test ./pkg"}` },
		func(i int) (json.RawMessage, error) {
			return json.RawMessage(fmt.Sprintf(`{"exit_code":0,"stdout":"ok pkg 0.%d1s","elapsed_ms":%d}`, i, 100+i)), nil
		})
	_, err = b.Run(context.Background(), "test")
	require.NoError(t, err)
	require.Equal(t, 3, *ranB)
	require.Len(t, systemNotes(b), 1)
}

// Silent non-zero exits (grep finding nothing) from different commands are
// not "the same failure"; pty_shell's output field is read for failures.
func TestLoopDetectorFailureSignatures(t *testing.T) {
	a := &Agent{}
	for i := 0; i < 5; i++ {
		call := providers.ToolCall{ID: fmt.Sprintf("g%d", i), Name: "shell", Arguments: fmt.Sprintf(`{"command":"grep -r pattern%d ."}`, i)}
		require.Nil(t, a.observeLoops([]providers.ToolCall{call}, []ToolResult{{ToolCallID: call.ID, ToolName: "shell", Output: json.RawMessage(`{"exit_code":1,"stdout":""}`)}}))
	}
	require.Equal(t, "exit 2: make: *** No rule", failureText(json.RawMessage(`{"exit_code":2,"output":"building\nmake: *** No rule"}`), nil))

	// Arguments are matched to results by call ID, not position.
	b := &Agent{}
	calls := []providers.ToolCall{{ID: "x", Name: "shell", Arguments: `{"command":"ls a"}`}, {ID: "y", Name: "shell", Arguments: `{"command":"ls b"}`}}
	var v *LoopVerdict
	for i := 0; i < 3; i++ {
		v = b.observeLoops(calls, []ToolResult{{ToolCallID: "y", ToolName: "shell", Output: json.RawMessage(`{"exit_code":0}`)}})
	}
	require.NotNil(t, v)
	require.Contains(t, v.Detail, "ls b")
}
