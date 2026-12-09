package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
)

// delegateInput models the JSON input accepted by the delegate_task tool.
type delegateInput struct {
	Goal     string             `json:"goal"`
	Context  string             `json:"context"`
	Tasks    []delegateSubTask  `json:"tasks"`
	Contract *subagent.Contract `json:"contract,omitempty"`
	Wait     bool               `json:"wait,omitempty"`
	Workdir  string             `json:"workdir,omitempty"`
}

// delegateSubTask represents a single entry in the tasks array for batch mode.
type delegateSubTask struct {
	Goal    string `json:"goal"`
	Context string `json:"context"`
	Model   string `json:"model"`
}

// DelegateTool delegates work to sub-agents via the subagent.Manager.
type DelegateTool struct {
	manager *subagent.Manager
}

// NewDelegateTool creates a DelegateTool backed by the given Manager.
// If manager is nil the tool is disabled and all calls return an error.
func NewDelegateTool(manager *subagent.Manager) *DelegateTool {
	return &DelegateTool{manager: manager}
}

// Name returns the tool identifier.
func (d *DelegateTool) Name() string {
	return "delegate_task"
}

// Description returns the model-facing tool description.
func (d *DelegateTool) Description() string {
	return "Delegate work to sub-agents. Pass goal (+context) for one task (auto-split if it lists independent items), tasks[] for a parallel batch, or a contract for an autonomous child verified by acceptance checks (wait=true blocks for its final report; otherwise poll with subagent_status/subagent_wait)."
}

// Schema returns the JSON schema for delegate_task input.
func (d *DelegateTool) Schema() json.RawMessage { return delegateSchema }

var delegateSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"goal":{"type":"string","description":"Goal for a single delegated task (used when tasks and contract are absent)."},` +
	`"context":{"type":"string","description":"Extra context for the single-task goal."},` +
	`"tasks":{"type":"array","description":"Batch mode: independent tasks run in parallel.","items":{"type":"object","properties":{"goal":{"type":"string"},"context":{"type":"string"},"model":{"type":"string","description":"Optional model override."}},"required":["goal"]}},` +
	`"contract":{"type":"object","description":"Contract mode: frozen agreement for an autonomous child.","properties":{` +
	`"id":{"type":"string"},"parent_session":{"type":"string"},"goal":{"type":"string"},` +
	`"scope":{"type":"array","items":{"type":"string"},"description":"Paths the child may write."},` +
	`"out_of_scope":{"type":"array","items":{"type":"string"},"description":"Glob patterns the child must not write."},` +
	`"inputs":{"type":"array","items":{"type":"object","properties":{"type":{"type":"string","enum":["file","prior_result","spec","note"]},"value":{"type":"string"}},"required":["type","value"]}},` +
	`"expected_outputs":{"type":"array","minItems":1,"items":{"type":"object","properties":{"kind":{"type":"string","enum":["file","symbol","behavior","test"]},"spec":{"type":"string"}},"required":["kind","spec"]}},` +
	`"integration_points":{"type":"array","items":{"type":"object","properties":{"description":{"type":"string"},"reference":{"type":"string"}},"required":["description"]}},` +
	`"acceptance":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"cmd":{"type":"string"},"expect_exit":{"type":"integer"},"expect_stdout_contains":{"type":"string"},"timeout_seconds":{"type":"integer"}},"required":["name","cmd"]}},` +
	`"budget":{"type":"object","properties":{"tokens":{"type":"integer","minimum":0},"steps":{"type":"integer","minimum":0},"wall_seconds":{"type":"integer","minimum":0,"description":"Wall-clock cap in seconds."}}},` +
	`"on_context_full":{"type":"string","enum":["compact_and_continue","handoff_to_parent","fail"]}` +
	`},"required":["id","goal","expected_outputs"]},` +
	`"wait":{"type":"boolean","description":"Contract mode: block until the child finishes and return its final report."},` +
	`"workdir":{"type":"string","description":"Contract mode: working directory for the child."}` +
	`}}`)

// Execute dispatches a single task or a batch of tasks to the sub-agent manager.
func (d *DelegateTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in delegateInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("delegate_task: invalid input: %w", err)
	}

	// Manager not configured.
	if d.manager == nil {
		return errorJSON("delegation is not configured"), nil
	}

	// Contract mode: drive an autonomous child against a frozen contract.
	if in.Contract != nil {
		return d.executeContract(ctx, in.Contract, in.Wait, in.Workdir)
	}

	// Determine mode: batch or single.
	if len(in.Tasks) > 0 {
		return d.executeBatch(ctx, in.Tasks)
	}

	if in.Goal != "" {
		return d.executeSingle(ctx, in.Goal, in.Context)
	}

	return errorJSON("goal is required"), nil
}

// executeContract spawns a contract-driven autonomous child via the manager's
// driver factory. When wait=true the call blocks until the child finishes
// and returns the FinalReport; otherwise it returns {id, status:"spawned"}.
func (d *DelegateTool) executeContract(ctx context.Context, c *subagent.Contract, wait bool, workdir string) (json.RawMessage, error) {
	if !d.manager.HasDriverFactory() {
		return errorJSON("contract delegation requires a driver factory; pass goal/context for legacy mode"), nil
	}
	spawnCtx := ctx
	if !wait {
		// A background child must outlive this tool call: the agent's turn
		// context is cancelled when the turn ends. It still stops on
		// subagent cancel and when the session runtime is cleaned up.
		spawnCtx = context.WithoutCancel(ctx)
	}
	id, err := d.manager.SpawnFromFactory(spawnCtx, c, workdir)
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	if !wait {
		out, err := json.Marshal(map[string]any{"id": id, "status": "spawned"})
		if err != nil {
			return nil, fmt.Errorf("delegate_task: marshal: %w", err)
		}
		return out, nil
	}
	rep, err := d.manager.AutonomousWait(ctx, id)
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	out, mErr := json.Marshal(map[string]any{"id": id, "final_report": rep})
	if mErr != nil {
		return nil, fmt.Errorf("delegate_task: marshal: %w", mErr)
	}
	return out, nil
}

// executeSingle spawns a task after attempting decomposition. If the goal
// contains multiple independent items (separated by "- ", "1. ", "also", etc.),
// the Decomposer splits them into parallel sub-agents automatically.
func (d *DelegateTool) executeSingle(ctx context.Context, goal, contextStr string) (json.RawMessage, error) {
	results, err := d.manager.SpawnDecomposed(ctx, goal, contextStr)
	if err != nil {
		return nil, err
	}

	// Single result? Return it directly. Multiple? Return array.
	if len(results) == 1 {
		out, err := json.Marshal(results[0])
		if err != nil {
			return nil, fmt.Errorf("delegate_task: marshal result: %w", err)
		}
		return out, nil
	}

	wrapper := map[string]any{"results": results}
	out, err := json.Marshal(wrapper)
	if err != nil {
		return nil, fmt.Errorf("delegate_task: marshal results: %w", err)
	}
	return out, nil
}

// executeBatch spawns a batch of GenericTasks and returns {"results": [...]}.
func (d *DelegateTool) executeBatch(ctx context.Context, tasks []delegateSubTask) (json.RawMessage, error) {
	genericTasks := make([]subagent.Task, len(tasks))
	for i, t := range tasks {
		genericTasks[i] = subagent.GenericTask{
			GoalStr:    t.Goal,
			ContextStr: t.Context,
			ModelVal:   t.Model,
			ToolsetVal: []string{"fs", "patch"},
		}
	}

	results, err := d.manager.SpawnBatchAutoSplit(ctx, genericTasks)
	if err != nil {
		return nil, err
	}

	wrapper := map[string]any{"results": results}
	out, err := json.Marshal(wrapper)
	if err != nil {
		return nil, fmt.Errorf("delegate_task: marshal results: %w", err)
	}
	return out, nil
}

// errorJSON returns a JSON object {"error": msg}.
func errorJSON(msg string) json.RawMessage {
	// json.Marshal on map[string]string is infallible in practice,
	// but we escape the message directly to avoid the panic code path.
	escaped := strings.ReplaceAll(msg, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return json.RawMessage(fmt.Sprintf(`{"error":"%s"}`, escaped))
}
