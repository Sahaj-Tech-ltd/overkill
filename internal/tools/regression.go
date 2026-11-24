// Package tools — regression_record / regression_list / regression_verify
// surface walls.RegressionBank to the agent (master plan §6.5 Wall 3).
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/walls"
)

// RegressionRecordTool persists a new regression after a bug-fix.
type RegressionRecordTool struct {
	bank *walls.RegressionBank
}

func NewRegressionRecordTool(b *walls.RegressionBank) *RegressionRecordTool {
	return &RegressionRecordTool{bank: b}
}

func (t *RegressionRecordTool) Name() string { return "regression_record" }

var regressionRecordToolSchema = json.RawMessage(`{"type":"object","properties":{"title":{"type":"string","description":"Short name of the bug."},"symptom":{"type":"string","description":"Observable failure the bug caused."},"root_cause":{"type":"string","description":"Optional root-cause explanation."},"test_cmd":{"type":"string","description":"Command that reproduces/guards the bug and passes once fixed; must not contain shell metacharacters ; & | backtick $ ( ) { } [ ]."},"commit_sha":{"type":"string","description":"Optional commit SHA of the fix."}},"required":["title","test_cmd"]}`)

func (t *RegressionRecordTool) Description() string {
	return "Record a fixed bug in the regression bank with a test command that guards against it returning. Use right after a verified bug fix."
}

func (t *RegressionRecordTool) Schema() json.RawMessage { return regressionRecordToolSchema }

type regressionRecordInput struct {
	Title     string `json:"title"`
	Symptom   string `json:"symptom"`
	RootCause string `json:"root_cause,omitempty"`
	TestCmd   string `json:"test_cmd"`
	CommitSHA string `json:"commit_sha,omitempty"`
}

func (t *RegressionRecordTool) Execute(ctx context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.bank == nil {
		return errorJSON("regression bank not configured"), nil
	}
	var req regressionRecordInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("regression_record: %w", err)
	}
	// Validate TestCmd early — block dangerous shell metacharacters before
	// they hit the bank. The bank also validates, but defense-in-depth is
	// warranted for a tool surface reachable from LLM tool calls.
	if strings.ContainsAny(req.TestCmd, ";&|`$(){}[]") {
		return errorJSON("regression_record: test_cmd contains dangerous characters"), nil
	}
	rec, err := t.bank.Record(&walls.Regression{
		Title:     req.Title,
		Symptom:   req.Symptom,
		RootCause: req.RootCause,
		TestCmd:   req.TestCmd,
		CommitSHA: req.CommitSHA,
	})
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	out, err := json.Marshal(map[string]any{"id": rec.ID, "created_at": rec.CreatedAt})
	if err != nil {
		return nil, fmt.Errorf("regression_record: marshal: %w", err)
	}
	return out, nil
}

// RegressionListTool returns all known regressions newest-first.
type RegressionListTool struct {
	bank *walls.RegressionBank
}

func NewRegressionListTool(b *walls.RegressionBank) *RegressionListTool {
	return &RegressionListTool{bank: b}
}

func (t *RegressionListTool) Name() string { return "regression_list" }

var regressionListToolSchema = json.RawMessage(`{"type":"object","properties":{}}`)

func (t *RegressionListTool) Description() string {
	return "List all recorded regressions newest-first with their symptoms and test commands."
}

func (t *RegressionListTool) Schema() json.RawMessage { return regressionListToolSchema }

func (t *RegressionListTool) Execute(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
	if t.bank == nil {
		return errorJSON("regression bank not configured"), nil
	}
	list, err := t.bank.List()
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	out, err := json.Marshal(map[string]any{"regressions": list, "count": len(list)})
	if err != nil {
		return nil, fmt.Errorf("regression_list: marshal: %w", err)
	}
	return out, nil
}

// RegressionVerifyTool re-runs every recorded TestCmd and reports pass/fail.
type RegressionVerifyTool struct {
	bank *walls.RegressionBank
}

func NewRegressionVerifyTool(b *walls.RegressionBank) *RegressionVerifyTool {
	return &RegressionVerifyTool{bank: b}
}

func (t *RegressionVerifyTool) Name() string { return "regression_verify" }

var regressionVerifyToolSchema = json.RawMessage(`{"type":"object","properties":{"timeout_seconds":{"type":"integer","description":"Overall timeout in seconds; defaults to 300 when omitted or <= 0."}}}`)

func (t *RegressionVerifyTool) Description() string {
	return "Re-run every recorded regression test command and report pass/fail per entry plus an all_passing flag. Use before declaring a change done to confirm no old bug returned."
}

func (t *RegressionVerifyTool) Schema() json.RawMessage { return regressionVerifyToolSchema }

type regressionVerifyInput struct {
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

func (t *RegressionVerifyTool) Execute(ctx context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.bank == nil {
		return errorJSON("regression bank not configured"), nil
	}
	var req regressionVerifyInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("regression_verify: %w", err)
	}
	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	results, err := t.bank.Verify(ctx, timeout)
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	failed := 0
	for _, r := range results {
		if !r.Passed {
			failed++
		}
	}
	out, err := json.Marshal(map[string]any{
		"results":     results,
		"total":       len(results),
		"failed":      failed,
		"all_passing": failed == 0,
	})
	if err != nil {
		return nil, fmt.Errorf("regression_verify: marshal: %w", err)
	}
	return out, nil
}
