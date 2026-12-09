package api

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

// permissionListMax caps how many ledger entries one session.permissions
// call returns; the client asks for fewer with "limit".
const permissionListMax = 500

var escalationChoices = []string{"Allow once", "Allow for the rest of this chat", "Deny"}

// wirePermissionSafety attaches the permission ledger, the privilege gate and
// the escalation prompt to a chat agent. Escalations are asked through the
// same clarification channel as tool approvals, so the desktop chat and the
// TUI show them in their existing approval dialog.
func (s *Server) wirePermissionSafety(a *agent.Agent, sessionID string) {
	if home, err := config.ConfigDir(); err == nil {
		if ledger, lerr := security.NewLedger(security.SessionLedgerPath(home, sessionID)); lerr == nil {
			a.SetPermissionLedger(ledger)
		} else {
			log.Printf("api: session %s: permission ledger unavailable: %v", sessionID, lerr)
		}
	}
	mode := security.ModeWriter
	ask := true
	if s.cfg != nil {
		if strings.EqualFold(strings.TrimSpace(s.cfg.Security.PrivilegeMode), string(security.ModeReader)) {
			mode = security.ModeReader
		}
		ask = s.cfg.Security.AskToOverrideBlocks
	}
	a.SetPrivilegeGate(security.NewPrivilegeGate(mode))
	if !ask {
		return
	}
	a.SetEscalation(s.escalationPrompt(sessionID))
}

// escalationPrompt asks the chat's client (desktop approval dialog, TUI)
// whether a blocked call may run, through the clarification channel.
func (s *Server) escalationPrompt(sessionID string) agent.EscalationFunc {
	return func(ctx context.Context, req agent.EscalationRequest) agent.EscalationDecision {
		qctx, cancel := context.WithTimeout(ctx, approvalTimeout)
		defer cancel()
		detail := strings.TrimSpace(req.Args)
		if len(detail) > 1500 {
			detail = detail[:1500] + "…"
		}
		var prompt string
		switch req.Kind {
		case agent.EscalationReaderMode:
			prompt = fmt.Sprintf("This chat is in read-only (reader) mode. Let %s make changes?\n\n%s\n\n\"Allow for the rest of this chat\" switches the chat to writer mode.", req.Tool, detail)
		default:
			prompt = fmt.Sprintf("Overkill's command check blocked %s.\n%s\n\n%s\n\nRun it anyway?", req.Tool, req.Reason, detail)
		}
		answer := s.askQuestion(qctx, sessionID, agent.Question{Prompt: prompt, Choices: append([]string(nil), escalationChoices...)})
		if answer.Cancel {
			return agent.EscalateDeny
		}
		switch {
		case answer.Index == 0 || answer.Text == escalationChoices[0]:
			return agent.EscalateOnce
		case answer.Index == 1 || answer.Text == escalationChoices[1]:
			return agent.EscalateSession
		}
		return agent.EscalateDeny
	}
}

// handleSessionPermissions serves session.permissions: the chat's recent
// permission decisions (newest first) and its privilege mode.
func (s *Server) handleSessionPermissions(_ context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		SessionID string `json:"session_id"`
		Limit     int    `json:"limit,omitempty"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "session_id required"}
	}
	limit := p.Limit
	if limit <= 0 || limit > permissionListMax {
		limit = permissionListMax
	}
	s.mu.RLock()
	a := s.agents[p.SessionID]
	s.mu.RUnlock()
	var entries []security.LedgerEntry
	mode := ""
	live := a != nil
	if live {
		decisions := a.PermissionLog()
		for i := len(decisions) - 1; i >= 0 && len(entries) < limit; i-- {
			entries = append(entries, decisions[i])
		}
		mode = string(a.PrivilegeMode())
	} else if home, err := config.ConfigDir(); err == nil {
		// Not loaded in this process: read the decisions saved on disk.
		if ledger, lerr := security.ReadLedger(security.SessionLedgerPath(home, p.SessionID)); lerr == nil {
			entries = ledger.Recent(limit)
		}
	}
	if entries == nil {
		entries = []security.LedgerEntry{}
	}
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{"ts": e.Time, "tool": e.Tool, "args": e.Args, "decision": e.Decision, "risk": e.Risk, "kind": e.Kind, "reason": e.Reason})
	}
	return map[string]any{"session_id": p.SessionID, "entries": out, "privilege_mode": mode, "live": live}, nil
}

// handleSessionPrivilege serves session.privilege: read or set a loaded
// chat's privilege-gate mode ("reader" asks before write-like tools).
func (s *Server) handleSessionPrivilege(_ context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		SessionID string `json:"session_id"`
		Mode      string `json:"mode,omitempty"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	s.mu.RLock()
	a := s.agents[p.SessionID]
	s.mu.RUnlock()
	if a == nil {
		return nil, &RPCError{Code: InvalidParams, Message: "this chat is not loaded; send a message first"}
	}
	switch security.PrivilegeMode(strings.ToLower(strings.TrimSpace(p.Mode))) {
	case "":
	case security.ModeReader:
		a.SetPrivilegeMode(security.ModeReader)
	case security.ModeWriter:
		a.SetPrivilegeMode(security.ModeWriter)
	default:
		return nil, &RPCError{Code: InvalidParams, Message: "mode must be reader or writer"}
	}
	return map[string]any{"session_id": p.SessionID, "privilege_mode": string(a.PrivilegeMode())}, nil
}
