package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// ---------------------------------------------------------------------------
// Safety profile (user.yaml)
// ---------------------------------------------------------------------------

// loadSafetyProfile reads the safety profile from <config dir>/user.yaml, the
// file the desktop writes. Nil means no profile: built-in behaviour.
func loadSafetyProfile() (*config.UserOverrides, error) {
	home, err := config.ConfigDir()
	if err != nil || home == "" {
		return nil, nil
	}
	return config.LoadSafetyProfile(filepath.Join(home, "user.yaml"))
}

// ---------------------------------------------------------------------------
// session.set_model
// ---------------------------------------------------------------------------

const maxModelRefLen = 256

func validModelRef(s string) bool {
	if s == "" || len(s) > maxModelRefLen {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// handleSessionSetModel switches an existing chat's model (and optionally its
// provider) for later turns. Params: {"session_id", "model", "provider"?}.
// provider defaults to the chat's current provider. The provider must be
// configured and the model's token limits must resolve on it, as when a chat
// is created. A loaded chat switches immediately; the change is refused while
// a turn is running. The choice is saved on the session, so a chat loaded
// later starts with it. Result: {session_id, provider, model, live}.
func (s *Server) handleSessionSetModel(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		SessionID string `json:"session_id"`
		Provider  string `json:"provider,omitempty"`
		Model     string `json:"model"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	p.Provider, p.Model = strings.TrimSpace(p.Provider), strings.TrimSpace(p.Model)
	if p.Model == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "model is required"}
	}
	if !validModelRef(p.Model) || (p.Provider != "" && !validModelRef(p.Provider)) {
		return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("model and provider must be names of at most %d bytes without spaces or control characters", maxModelRefLen)}
	}
	if err := s.statusSession(ctx, p.SessionID); err != nil {
		return nil, err
	}
	// A running turn holds the session operation: switching waits for no one.
	release, opErr := s.beginSessionOperation(p.SessionID)
	if opErr != nil {
		return nil, &RPCError{Code: InvalidRequest, Message: "a turn is running in this chat; switch the model after it finishes or is stopped (" + opErr.Error() + ")"}
	}
	defer release()

	sess, err := s.sessionStore.Load(ctx, p.SessionID)
	if err != nil || sess == nil {
		return nil, &RPCError{Code: InternalError, Message: "failed to load session"}
	}

	s.mu.RLock()
	providerName := p.Provider
	if providerName == "" {
		providerName = sess.Provider
	}
	if providerName == "" {
		providerName = s.cfg.Agent.DefaultProvider
	}
	provMap := s.createProviders()
	prov, ok := provMap[providerName]
	if ok {
		if wrapped, fbErr := s.cfg.WithFallbacks(prov, provMap); wrapped != nil {
			if fbErr != nil {
				log.Printf("api: %v", fbErr)
			}
			prov = wrapped
		}
	}
	maxOutput := s.cfg.Agent.MaxOutputTokens
	a := s.agents[p.SessionID]
	s.mu.RUnlock()
	if !ok {
		return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("provider %q is not configured", providerName)}
	}
	limits := providers.TokenLimitsFor(prov.Models(), maxOutput)
	if _, _, err := limits(p.Model); err != nil {
		return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("model %q cannot be used with provider %q: %v", p.Model, providerName, err)}
	}

	if a != nil {
		if err := a.SwitchModel(prov, limits, p.Model); err != nil {
			if errors.Is(err, agent.ErrTurnRunning) {
				return nil, &RPCError{Code: InvalidRequest, Message: "a turn is running in this chat; switch the model after it finishes or is stopped"}
			}
			return nil, &RPCError{Code: InternalError, Message: err.Error()}
		}
		if ledger, ok := a.SpendLedger().(*turnCostLedger); ok {
			ledger.setProvider(providerName, prov)
		}
	}
	sess.Model, sess.Provider = p.Model, providerName
	if err := s.sessionStore.Save(ctx, sess); err != nil {
		return nil, &RPCError{Code: InternalError, Message: fmt.Sprintf("model switched for this run but not saved on the session: %v", err)}
	}
	return map[string]interface{}{
		"session_id": p.SessionID,
		"provider":   providerName,
		"model":      p.Model,
		"live":       a != nil,
	}, nil
}

// ---------------------------------------------------------------------------
// goal.pause / goal.resume / goal.clear
// ---------------------------------------------------------------------------

// GoalController is the goal store operations behind the goal.* RPCs and the
// /goal slash command. *agent.GoalStore implements it.
type GoalController interface {
	Get(ctx context.Context, sessionID string) (*agent.Goal, error)
	Pause(ctx context.Context, sessionID string) error
	Resume(ctx context.Context, sessionID string) error
	Clear(ctx context.Context, sessionID string) error
}

// goalView is the goal shape GET /api/goal and the goal.* RPCs return.
func goalView(sessionID string, g *agent.Goal) map[string]any {
	status := g.Status
	if status == "" {
		status = "active"
		if !g.Active {
			status = "paused"
		}
	}
	return map[string]any{"session_id": sessionID, "objective": g.Text, "active": g.Active, "status": status, "token_budget": g.TokenBudget, "tokens_used": g.TokensUsed, "time_budget_s": g.TimeBudgetSeconds, "time_used_s": float64(g.TimeUsedNanoseconds) / 1e9}
}

// handleGoalControl pauses, resumes or clears a chat's standing goal with the
// same goal-store calls as /goal pause|resume|clear. Params: {"session_id"}.
// Like /goal, it is refused while a turn is running. Result:
// {session_id, goal} where goal is the GET /api/goal object after the change
// (null after goal.clear), plus "cleared" (whether a goal existed) for clear.
func (s *Server) handleGoalControl(ctx context.Context, method string, params []byte) (interface{}, *RPCError) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if err := s.statusSession(ctx, p.SessionID); err != nil {
		return nil, err
	}
	if s.goalControls == nil {
		return nil, &RPCError{Code: InvalidRequest, Message: "goals are unavailable (no goal store is configured)"}
	}
	release, opErr := s.beginSessionOperation(p.SessionID)
	if opErr != nil {
		return nil, &RPCError{Code: InvalidRequest, Message: "a turn is running in this chat; stop it or wait, then try again (" + opErr.Error() + ")"}
	}
	defer release()

	current, err := s.goalControls.Get(ctx, p.SessionID)
	if err != nil {
		return nil, &RPCError{Code: InternalError, Message: "failed to read goal"}
	}
	if method == "goal.clear" {
		if current != nil {
			if err := s.goalControls.Clear(ctx, p.SessionID); err != nil {
				return nil, &RPCError{Code: InternalError, Message: "goal clear failed: " + err.Error()}
			}
		}
		return map[string]any{"session_id": p.SessionID, "goal": nil, "cleared": current != nil}, nil
	}
	if current == nil {
		return nil, &RPCError{Code: InvalidParams, Message: "no goal is set for this chat"}
	}
	switch method {
	case "goal.pause":
		err = s.goalControls.Pause(ctx, p.SessionID)
	case "goal.resume":
		err = s.goalControls.Resume(ctx, p.SessionID)
	default:
		return nil, &RPCError{Code: MethodNotFound, Message: "unknown method: " + method}
	}
	if err != nil {
		return nil, &RPCError{Code: InternalError, Message: strings.TrimPrefix(method, "goal.") + " failed: " + err.Error()}
	}
	updated, err := s.goalControls.Get(ctx, p.SessionID)
	if err != nil || updated == nil {
		return nil, &RPCError{Code: InternalError, Message: "failed to read goal"}
	}
	return map[string]any{"session_id": p.SessionID, "goal": goalView(p.SessionID, updated)}, nil
}
