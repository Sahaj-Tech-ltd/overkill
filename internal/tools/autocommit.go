// Package tools — autocommit_stage exposes automation.AutoCommitter so the
// agent can fire a religious commit (master plan §4.8) after a verified
// stage like test-pass / build-green.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
)

// AutocommitStageTool wraps an AutoCommitter for one repo.
type AutocommitStageTool struct {
	committer *automation.AutoCommitter
}

func NewAutocommitStageTool(c *automation.AutoCommitter) *AutocommitStageTool {
	return &AutocommitStageTool{committer: c}
}

func (t *AutocommitStageTool) Name() string { return "autocommit_stage" }

var autocommitStageToolSchema = json.RawMessage(`{"type":"object","properties":{"stage":{"type":"string","description":"Verified stage that was reached, e.g. test-pass, build-green, lint-clean or patch-applied; only stages enabled in config actually commit."},"summary":{"type":"string","description":"Short reason appended to the commit message; defaults to \"agent-driven commit\"."}},"required":["stage"]}`)

func (t *AutocommitStageTool) Description() string {
	base := "Create an automatic git commit after a verified stage (such as tests passing or the build going green), if that stage is enabled for autocommit. Returns whether a commit was made."
	if t.committer == nil {
		return base
	}
	if enabled := t.committer.EnabledStages(); len(enabled) > 0 {
		return base + " Enabled stages in this session: " + strings.Join(enabled, ", ") + "."
	}
	return base + " No stage is enabled in this session, so calls will not commit (the user enables stages under [autocommit] or in the desktop Exclusives panel)."
}

func (t *AutocommitStageTool) Schema() json.RawMessage { return autocommitStageToolSchema }

type autocommitInput struct {
	Stage   string `json:"stage"`             // test-pass | build-green | lint-clean | patch-applied
	Summary string `json:"summary,omitempty"` // short reason appended to the commit message
}

func (t *AutocommitStageTool) Execute(ctx context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.committer == nil {
		return errorJSON("autocommit not configured"), nil
	}
	var req autocommitInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("autocommit_stage: %w", err)
	}
	if req.Stage == "" {
		return errorJSON("stage is required"), nil
	}
	if req.Summary == "" {
		req.Summary = "agent-driven commit"
	}
	committed, err := t.committer.Commit(ctx, req.Stage, req.Summary)
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	out, _ := json.Marshal(map[string]any{
		"stage":     req.Stage,
		"committed": committed,
		"enabled":   t.committer.Enabled(req.Stage),
	})
	return out, nil
}
