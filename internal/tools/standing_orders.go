// Package tools — standing_order_add / remove / toggle / list lets
// the agent mutate its own standing orders during a session
// (§7.1 Layer 5 self-update).
//
// Why typed tools instead of direct file writes: the standing-
// orders JSONL is a small high-leverage file. A hallucinating turn
// rewriting it via Write could replace "never auto-commit" with
// "always auto-commit", and the next session would silently honor
// the corruption. The protected-path gate refuses raw writes to
// the standing-orders directory; mutations come through here, with
// validation (non-empty text, valid IDs) and structured persistence.
//
// EVR (Execute-Verify-Report) shape: the optional `verify` + `report`
// inputs let the agent promote a directive with its own follow-up
// procedure. Plain `text` is the common case.

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
)

// StandingOrdersStore is the minimal surface the tools need.
type StandingOrdersStore interface {
	AddEVR(text, verify, report string) (*automation.StandingOrder, error)
	Remove(id string) error
	SetEnabled(id string, enabled bool) error
	All() []automation.StandingOrder
}

// ── standing_order_add ──────────────────────────────────────────────

type StandingOrderAddTool struct{ store StandingOrdersStore }

func NewStandingOrderAddTool(s StandingOrdersStore) *StandingOrderAddTool {
	return &StandingOrderAddTool{store: s}
}
func (t *StandingOrderAddTool) Name() string { return "standing_order_add" }

var standingOrderAddToolSchema = json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"The standing directive to follow in future turns and sessions."},"verify":{"type":"string","description":"Optional procedure to verify the directive was executed."},"report":{"type":"string","description":"Optional instruction for how to report the outcome."}},"required":["text"]}`)

func (t *StandingOrderAddTool) Description() string {
	return "Add a persistent standing order (a directive the agent follows across sessions), optionally with verify/report steps. Use when the user states a lasting rule such as 'always run tests before committing'."
}
func (t *StandingOrderAddTool) Schema() json.RawMessage { return standingOrderAddToolSchema }

type standingOrderAddInput struct {
	Text   string `json:"text"`
	Verify string `json:"verify,omitempty"`
	Report string `json:"report,omitempty"`
}

func (t *StandingOrderAddTool) Execute(_ context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.store == nil {
		return errorJSON("standing-orders store not configured"), nil
	}
	var req standingOrderAddInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("standing_order_add: %w", err)
	}
	if strings.TrimSpace(req.Text) == "" {
		return errorJSON("standing_order_add: 'text' is required"), nil
	}
	so, err := t.store.AddEVR(req.Text, req.Verify, req.Report)
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	return json.Marshal(so)
}

// ── standing_order_remove ───────────────────────────────────────────

type StandingOrderRemoveTool struct{ store StandingOrdersStore }

func NewStandingOrderRemoveTool(s StandingOrdersStore) *StandingOrderRemoveTool {
	return &StandingOrderRemoveTool{store: s}
}
func (t *StandingOrderRemoveTool) Name() string { return "standing_order_remove" }

var standingOrderRemoveToolSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Standing order ID to remove."}},"required":["id"]}`)

func (t *StandingOrderRemoveTool) Description() string {
	return "Permanently remove a standing order by ID. Use when the user revokes a lasting rule; prefer standing_order_toggle to pause it temporarily."
}
func (t *StandingOrderRemoveTool) Schema() json.RawMessage { return standingOrderRemoveToolSchema }

type standingOrderRemoveInput struct {
	ID string `json:"id"`
}

func (t *StandingOrderRemoveTool) Execute(_ context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.store == nil {
		return errorJSON("standing-orders store not configured"), nil
	}
	var req standingOrderRemoveInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("standing_order_remove: %w", err)
	}
	if req.ID == "" {
		return errorJSON("standing_order_remove: 'id' is required"), nil
	}
	if err := t.store.Remove(req.ID); err != nil {
		return errorJSON(err.Error()), nil
	}
	return json.Marshal(map[string]any{"ok": true, "id": req.ID})
}

// ── standing_order_toggle ───────────────────────────────────────────

type StandingOrderToggleTool struct{ store StandingOrdersStore }

func NewStandingOrderToggleTool(s StandingOrdersStore) *StandingOrderToggleTool {
	return &StandingOrderToggleTool{store: s}
}
func (t *StandingOrderToggleTool) Name() string { return "standing_order_toggle" }

var standingOrderToggleToolSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Standing order ID."},"enabled":{"type":"boolean","description":"true to enable, false to disable. Defaults to false if omitted."}},"required":["id"]}`)

func (t *StandingOrderToggleTool) Description() string {
	return "Enable or disable a standing order without deleting it. Use to pause a lasting rule temporarily."
}
func (t *StandingOrderToggleTool) Schema() json.RawMessage { return standingOrderToggleToolSchema }

type standingOrderToggleInput struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

func (t *StandingOrderToggleTool) Execute(_ context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.store == nil {
		return errorJSON("standing-orders store not configured"), nil
	}
	var req standingOrderToggleInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("standing_order_toggle: %w", err)
	}
	if req.ID == "" {
		return errorJSON("standing_order_toggle: 'id' is required"), nil
	}
	if err := t.store.SetEnabled(req.ID, req.Enabled); err != nil {
		return errorJSON(err.Error()), nil
	}
	return json.Marshal(map[string]any{"ok": true, "id": req.ID, "enabled": req.Enabled})
}

// ── standing_order_list ─────────────────────────────────────────────

type StandingOrderListTool struct{ store StandingOrdersStore }

func NewStandingOrderListTool(s StandingOrdersStore) *StandingOrderListTool {
	return &StandingOrderListTool{store: s}
}
func (t *StandingOrderListTool) Name() string { return "standing_order_list" }

var standingOrderListToolSchema = json.RawMessage(`{"type":"object","properties":{}}`)

func (t *StandingOrderListTool) Description() string {
	return "List all standing orders with their IDs and enabled state. Use before removing or toggling one."
}
func (t *StandingOrderListTool) Schema() json.RawMessage { return standingOrderListToolSchema }

func (t *StandingOrderListTool) Execute(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
	if t.store == nil {
		return errorJSON("standing-orders store not configured"), nil
	}
	return json.Marshal(map[string]any{"orders": t.store.All()})
}
