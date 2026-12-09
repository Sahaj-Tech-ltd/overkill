package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// LATSRaceRequest starts a multi-branch race (internal/lats): the same task is
// attempted by several independent child agents, each in its own git
// worktree, and the best-scoring branch wins.
type LATSRaceRequest struct {
	Task string `json:"task"`
	// Branches is how many parallel branches to run (0: the configured
	// default; capped by orchestration.lats.max_branches).
	Branches int `json:"branches,omitempty"`
	// Approaches optionally names one approach per branch.
	Approaches []string `json:"approaches,omitempty"`
}

// LATSRacer runs races for one session. internal/orchestration.Service
// implements it; the tools package only sees this interface because the
// implementation builds child agents (which import tools).
type LATSRacer interface {
	StartRace(req LATSRaceRequest) (string, error)
	WaitRace(ctx context.Context, id string) (any, error)
	RaceStatus(id string) (any, bool)
}

// LATSRaceTool exposes LATS multi-branch exploration to the agent.
type LATSRaceTool struct{ racer LATSRacer }

// NewLATSRaceTool builds the lats_race tool.
func NewLATSRaceTool(racer LATSRacer) *LATSRaceTool { return &LATSRaceTool{racer: racer} }

func (t *LATSRaceTool) Name() string { return "lats_race" }

func (t *LATSRaceTool) Description() string {
	return "Race several independent attempts at one coding task (LATS). Each branch is a separate child agent with fs and patch tools in its own git worktree; branches run in parallel, each is scored (completion plus the configured check command), the first passing branch cancels the rest, and the winner's commit is kept on its own branch (or merged when configured). Use for tasks with several credible approaches. Pass race_id alone to read a running race's progress."
}

func (t *LATSRaceTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"task":{"type":"string","description":"The task every branch attempts."},` +
		`"branches":{"type":"integer","minimum":2,"description":"How many branches to run in parallel (default and maximum come from orchestration.lats)."},` +
		`"approaches":{"type":"array","items":{"type":"string"},"description":"Optional approach hint per branch, e.g. \"minimal change\", \"rewrite the parser\"."},` +
		`"wait":{"type":"boolean","description":"Block until the race finishes and return the result (default true)."},` +
		`"race_id":{"type":"string","description":"Read the progress of an existing race instead of starting one."}` +
		`}}`)
}

func (t *LATSRaceTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Task       string   `json:"task"`
		Branches   int      `json:"branches"`
		Approaches []string `json:"approaches"`
		Wait       *bool    `json:"wait"`
		RaceID     string   `json:"race_id"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("lats_race: invalid input: %w", err)
	}
	if t.racer == nil {
		return errorJSON("LATS is not available in this runtime"), nil
	}
	if in.RaceID != "" {
		status, ok := t.racer.RaceStatus(in.RaceID)
		if !ok {
			return errorJSON("no race " + in.RaceID), nil
		}
		return json.Marshal(status)
	}
	if strings.TrimSpace(in.Task) == "" {
		return errorJSON("task is required"), nil
	}
	id, err := t.racer.StartRace(LATSRaceRequest{Task: in.Task, Branches: in.Branches, Approaches: in.Approaches})
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	if in.Wait != nil && !*in.Wait {
		return json.Marshal(map[string]any{"race_id": id, "status": "running"})
	}
	result, err := t.racer.WaitRace(ctx, id)
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	return json.Marshal(result)
}
