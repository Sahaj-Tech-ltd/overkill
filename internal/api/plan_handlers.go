package api

import (
	"context"
	"errors"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

// PlanDeepParams is the payload for plan.deep.
type PlanDeepParams struct {
	SessionID string `json:"session_id"`
	// Root is the folder to analyse; relative paths resolve against the
	// session folder. Empty analyses the session folder.
	Root string `json:"root,omitempty"`
}

// PlanDeepResult reports the artifacts plan.deep wrote.
type PlanDeepResult struct {
	Title       string `json:"title"`
	Root        string `json:"root"`
	PlanPath    string `json:"plan_path"`
	DiagramPath string `json:"diagram_path"`
	HTMLPath    string `json:"html_path,omitempty"`
	Phases      int    `json:"phases"`
	ElapsedMS   int64  `json:"elapsed_ms"`
	// Message is the same Markdown the /deepplan chat command replies with.
	Message string `json:"message"`
}

// handlePlanDeep runs the DeepPlanner for a session's folder. It needs no
// agent or provider: the analysis is static and the conversation is not
// touched, so it can run while the chat is idle or busy.
func (s *Server) handlePlanDeep(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p PlanDeepParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.SessionID == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "session_id is required"}
	}
	if s.sessionStore == nil {
		return nil, &RPCError{Code: InternalError, Message: "session store unavailable"}
	}
	sess, err := s.sessionStore.Load(ctx, p.SessionID)
	if err != nil || sess == nil {
		if err == nil || errors.Is(err, session.ErrNotFound) {
			return nil, &RPCError{Code: InvalidParams, Message: "unknown session"}
		}
		return nil, &RPCError{Code: InternalError, Message: err.Error()}
	}
	s.mu.RLock()
	cfg := s.cfg.Commands
	s.mu.RUnlock()
	out, err := agent.RunDeepPlan(ctx, sess.Folder, p.Root, cfg)
	if err != nil {
		return nil, &RPCError{Code: InternalError, Message: err.Error()}
	}
	return &PlanDeepResult{
		Title:       out.Title,
		Root:        out.Root,
		PlanPath:    out.PlanPath,
		DiagramPath: out.DiagramPath,
		HTMLPath:    out.HTMLPath,
		Phases:      len(out.Phases),
		ElapsedMS:   out.Elapsed.Milliseconds(),
		Message:     agent.FormatDeepPlanReport(out),
	}, nil
}
