package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls/deployhours"
)

// SetDeployHoursGate installs the deploy-hours wall (internal/walls/
// deployhours). During a risky window it makes risky calls ask for explicit
// approval at every autonomy level (action = confirm), or refuses them
// (action = block). nil removes the wall.
func (a *Agent) SetDeployHoursGate(g *deployhours.Gate) { a.deployGate.Store(g) }

// DeployHoursGate returns the installed wall (nil when none).
func (a *Agent) DeployHoursGate() *deployhours.Gate { return a.deployGate.Load() }

// deployHoursVerdict applies the wall to one tool call.
func (a *Agent) deployHoursVerdict(toolName, args string) deployhours.Verdict {
	g := a.deployGate.Load()
	if g == nil || !g.Enabled() {
		return deployhours.Verdict{}
	}
	return g.Check(deployAction(toolName, args))
}

// deployHoursConfirm reports whether the wall requires a decision now.
func (a *Agent) deployHoursConfirm(toolName, args string) bool {
	v := a.deployHoursVerdict(toolName, args)
	return v.Active && !v.Block
}

// ApprovalNotice is extra text for an approval prompt: why a wall asks.
// Empty when no wall is involved.
func (a *Agent) ApprovalNotice(toolName, args string) string {
	return a.deployHoursVerdict(toolName, args).Reason()
}

// noteDeployHours publishes an active wall decision (event and alert).
func (a *Agent) noteDeployHours(toolName string, v deployhours.Verdict) {
	if !v.Active {
		return
	}
	action := "confirm"
	if v.Block {
		action = "block"
	}
	a.emit("deploy_hours", map[string]any{
		"tool":       toolName,
		"category":   v.Category,
		"detail":     v.Detail,
		"window":     v.Window,
		"action":     action,
		"reason":     v.Reason(),
		"session_id": a.SessionID(),
	})
	a.raiseAlert("deploy_hours", v.Reason())
}

var patchTarget = regexp.MustCompile(`(?m)^(?:\+\+\+|---) (?:[ab]/)?(\S+)`)

// deployAction describes a tool call to the wall, reusing the forethought
// command parser for shell writes.
func deployAction(toolName, args string) deployhours.Action {
	act := deployhours.Action{Tool: toolName}
	var raw map[string]any
	_ = json.Unmarshal([]byte(args), &raw)
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := raw[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	switch toolName {
	case "shell", "bash", "pty_shell", "execute_command":
		act.Command = str("command", "cmd", "script")
		if act.Command == "" && raw == nil {
			act.Command = args
		}
		if hasWriteOps(act.Command) {
			act.Paths = extractPathsFromCommand(act.Command)
		}
		return act
	case "git":
		act.GitPush = strings.EqualFold(str("action"), "push")
		return act
	}
	if !security.IsWriteLikeTool(toolName, json.RawMessage(args)) {
		return act
	}
	for _, k := range []string{"path", "file_path", "file", "target", "destination"} {
		if p := str(k); p != "" {
			act.Paths = append(act.Paths, p)
		}
	}
	if list, ok := raw["paths"].([]any); ok {
		for _, item := range list {
			if p, ok := item.(string); ok {
				act.Paths = append(act.Paths, p)
			}
		}
	}
	for _, k := range []string{"patch", "diff", "content"} {
		if text := str(k); strings.Contains(text, "+++ ") {
			for _, m := range patchTarget.FindAllStringSubmatch(text, -1) {
				if m[1] != "/dev/null" {
					act.Paths = append(act.Paths, m[1])
				}
			}
		}
	}
	return act
}

// denialError is the tool result for a call the approval flow refused. When
// a safety wall forced the question, the model learns which wall and why,
// and a headless run (no approval client) says nobody could approve it
// rather than blaming a user who was never asked.
func (a *Agent) denialError(toolName, args string) error {
	notice := a.ApprovalNotice(toolName, args)
	if notice == "" {
		return fmt.Errorf("tool %q denied by user", toolName)
	}
	a.mu.RLock()
	fn := a.approvalFn
	a.mu.RUnlock()
	if fn == nil {
		return fmt.Errorf("tool %q refused: %s, and no one is connected to approve it", toolName, notice)
	}
	return fmt.Errorf("tool %q denied by user (%s)", toolName, notice)
}
