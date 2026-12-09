package agent

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

// Escalation kinds: what kind of block the user is asked to lift.
const (
	// EscalationBlockedCommand: the command scanner blocked a tool call on
	// deny patterns a PermissionManager grant can override.
	EscalationBlockedCommand = "blocked_command"
	// EscalationReaderMode: the privilege gate is in reader mode and the
	// call is write-like.
	EscalationReaderMode = "reader_mode"
)

// EscalationRequest describes a blocked tool call the user may allow.
type EscalationRequest struct {
	Kind     string
	Tool     string
	Args     string
	Reason   string
	Patterns []string // deny-pattern ids (blocked_command only)
}

// EscalationDecision is the user's answer to an escalation prompt.
type EscalationDecision int

const (
	EscalateDeny    EscalationDecision = iota
	EscalateOnce                       // this call only
	EscalateSession                    // this call and the rest of the chat
)

// EscalationFunc asks the user whether a blocked call may run. It blocks
// until answered (or the caller's own timeout refuses it).
type EscalationFunc func(ctx context.Context, req EscalationRequest) EscalationDecision

// SetEscalation wires the escalation prompt. The PermissionManager must be
// the one the agent's command scanner was built with
// (security.WithPermissionManager) so a grant lifts the scanner's block.
// Pass a nil fn to keep blocks final (the default).
func (a *Agent) SetEscalation(fn EscalationFunc) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.escalationFn = fn
}

func (a *Agent) escalation() EscalationFunc {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.autoMode != nil && a.autoMode.Level == AutonomyAuto {
		// Auto never asks; a block stays a block.
		return nil
	}
	return a.escalationFn
}

func escalationKey(tool, args string) string { return tool + "\x00" + args }

// markApproved remembers the pattern ids cleared for one exact tool call so
// executeTool can tell the tool's own scanner (shell, pty_shell) about them.
func (a *Agent) markApproved(tool, args string, ids []string) {
	if len(ids) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.approvedCalls == nil {
		a.approvedCalls = make(map[string][]string)
	}
	key := escalationKey(tool, args)
	a.approvedCalls[key] = append(a.approvedCalls[key], ids...)
}

func (a *Agent) takeApproved(tool, args string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := escalationKey(tool, args)
	ids := a.approvedCalls[key]
	delete(a.approvedCalls, key)
	return ids
}

// escalateScan asks the user to lift an overridable scanner block. It
// returns true when the call may proceed (the grant was recorded and the
// rescan passed).
func (a *Agent) escalateScan(scanner security.Scanner, payload, tool, args, reason string, result *security.ScanResult) bool {
	fn := a.escalation()
	if fn == nil || result == nil || !result.Overridable || len(result.Grants) == 0 {
		return false
	}
	granter, ok := scanner.(interface {
		Grant([]string, security.PermissionAction) bool
	})
	if !ok {
		return false
	}
	dec := fn(context.Background(), EscalationRequest{Kind: EscalationBlockedCommand, Tool: tool, Args: args, Reason: reason, Patterns: append([]string(nil), result.Grants...)})
	a.recordPermission(tool, args, escalationDecisionName(dec), "high", EscalationBlockedCommand, reason)
	action := security.ActionAllowOnce
	switch dec {
	case EscalateOnce:
	case EscalateSession:
		action = security.ActionAllowProject
	default:
		return false
	}
	if !granter.Grant(result.Grants, action) {
		return false
	}
	again, err := scanner.Scan(payload)
	if err != nil || again == nil || again.Blocked {
		return false
	}
	if again.Overridden {
		a.markApproved(tool, args, again.Grants)
	}
	return true
}

// escalateReader asks the user to let a write-like call through reader mode.
func (a *Agent) escalateReader(name string, input json.RawMessage, why string) bool {
	fn := a.escalation()
	if fn == nil {
		return false
	}
	dec := fn(context.Background(), EscalationRequest{Kind: EscalationReaderMode, Tool: name, Args: string(input), Reason: why})
	a.recordPermission(name, string(input), escalationDecisionName(dec), "medium", EscalationReaderMode, why)
	switch dec {
	case EscalateOnce:
		return true
	case EscalateSession:
		a.SetPrivilegeMode(security.ModeWriter)
		return true
	}
	return false
}

func escalationDecisionName(d EscalationDecision) string {
	switch d {
	case EscalateOnce:
		return "allow_once"
	case EscalateSession:
		return "allow_session"
	}
	return "deny"
}

// recordPermission appends one decision to the attached ledger, if any.
func (a *Agent) recordPermission(tool, args, decision, risk, kind, reason string) {
	a.mu.RLock()
	ledger := a.permLedger
	a.mu.RUnlock()
	if ledger == nil {
		return
	}
	_ = ledger.Append(security.LedgerEntry{
		Tool:     tool,
		Args:     strings.TrimSpace(args),
		Decision: decision,
		Risk:     risk,
		Kind:     kind,
		Reason:   reason,
	})
}
