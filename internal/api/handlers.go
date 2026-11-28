package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/automemory"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/coordination"
	"github.com/Sahaj-Tech-ltd/overkill/internal/cost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/credentials"
	"github.com/Sahaj-Tech-ltd/overkill/internal/events"
	eventsinks "github.com/Sahaj-Tech-ltd/overkill/internal/events/sinks"
	"github.com/Sahaj-Tech-ltd/overkill/internal/extensions"
	"github.com/Sahaj-Tech-ltd/overkill/internal/hooks"
	"github.com/Sahaj-Tech-ltd/overkill/internal/hotreload"
	"github.com/Sahaj-Tech-ltd/overkill/internal/input"
	"github.com/Sahaj-Tech-ltd/overkill/internal/instructions"
	"github.com/Sahaj-Tech-ltd/overkill/internal/learning"
	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
	"github.com/Sahaj-Tech-ltd/overkill/internal/prompt"
	"github.com/Sahaj-Tech-ltd/overkill/internal/prompt/chips"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/rewriter"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// handleAgentSend runs the agent loop for a session and returns the result.
// The agent is created lazily on first use for the given session ID.
func (s *Server) handleAgentSend(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p SendMessageParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.Message == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "message is required"}
	}

	// Default to cwd if no session specified.
	sessionID := p.SessionID
	if sessionID == "" {
		sess := session.NewSession(getCwd())
		if createErr := s.sessionStore.Create(ctx, sess); createErr != nil {
			return nil, &RPCError{Code: InternalError, Message: fmt.Sprintf("failed to create session: %v", createErr)}
		}
		sessionID = sess.ID
		s.afterSessionCreate()
	}

	release, err := s.beginSessionOperation(sessionID)
	if err != nil {
		return nil, &RPCError{Code: InvalidRequest, Message: err.Error()}
	}
	defer release()
	ctx, stopTurn := s.bindSessionCancellation(ctx, sessionID)
	defer stopTurn()
	a, rpcErr := s.getOrCreateAdmittedAgent(ctx, sessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}

	// Discard any idle-time speculation — user is now actively engaging.
	a.DiscardSpeculation()

	// Enforce a 5-minute execution timeout to prevent runaway agent loops.
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	s.observeTurnInput(sessionID, p.Message)
	result, err := a.Run(runCtx, p.Message)
	persistErr := s.saveSessionState(context.WithoutCancel(ctx), sessionID, a)
	if err != nil {
		return nil, &RPCError{Code: InternalError, Message: err.Error()}
	}
	if persistErr != nil {
		return nil, &RPCError{Code: InternalError, Message: persistErr.Error()}
	}

	// Snapshot config fields under lock to avoid data race with
	// concurrent config.update which writes these same fields.
	s.mu.RLock()
	creditProvider := s.cfg.Agent.DefaultProvider
	creditModel := s.cfg.Agent.DefaultModel
	s.mu.RUnlock()

	// P3: credit assignment — fold per-turn actions into the in-memory
	// analyzer so the TUI can surface lift/frequency stats (§8.6 Wave 4).
	s.recordCreditTurn(a, creditProvider, creditModel)

	// Mirror CLI path: optional non-blocking sync push after each turn.
	s.maybeAutoPush(sessionID)

	return &SendMessageResult{
		Response:    result.Response,
		ToolCalls:   result.ToolCalls,
		TotalTokens: result.TotalTokens,
		Steps:       result.Steps,
		Model:       result.Model,
		Blocked:     result.Blocked,
		BlockReason: result.BlockReason,
	}, nil
}

// handleEStop fires an emergency stop on ALL running agents. No session ID
// required — this is the "kill everything" command for the TUI command palette.
func (s *Server) handleEStop(ctx context.Context, _ []byte) (interface{}, *RPCError) {
	s.mu.RLock()
	agents := make([]*agent.Agent, 0, len(s.agents))
	for _, a := range s.agents {
		agents = append(agents, a)
	}
	s.mu.RUnlock()
	for _, a := range agents {
		a.EStop()
	}
	if s.flowQueue != nil {
		if err := s.flowQueue.PauseAll(ctx); err != nil {
			return nil, &RPCError{Code: InternalError, Message: "running agents stopped; could not confirm durable pause of pending continuations"}
		}
	}
	return map[string]interface{}{"status": "estopped", "stopped": len(agents)}, nil
}

// handleAgentAbort cancels this session operation without latching future turns.
func (s *Server) handleAgentAbort(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p AbortParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.SessionID == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "session_id is required"}
	}

	s.admissionMu.Lock()
	active := s.sessionCancels[p.SessionID]
	s.admissionMu.Unlock()
	if active != nil {
		active.cancel()
	}
	if s.flowQueue != nil {
		if err := s.flowQueue.PauseSession(ctx, p.SessionID); err != nil {
			return nil, &RPCError{Code: InternalError, Message: "current operation cancelled; could not confirm durable pause of pending continuations"}
		}
	}
	if active != nil {
		return map[string]string{"status": "aborted"}, nil
	}
	s.mu.RLock()
	_, exists := s.agents[p.SessionID]
	s.mu.RUnlock()
	if !exists && s.flowQueue == nil {
		return nil, &RPCError{Code: InvalidParams, Message: "no active agent for session"}
	}
	return map[string]string{"status": "idle"}, nil
}

// handleAgentUndo removes the last user→assistant exchange from the agent's
// history. Used by the TUI command palette Undo command.
func (s *Server) handleAgentUndo(_ context.Context, params []byte) (interface{}, *RPCError) {
	var p AbortParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.SessionID == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "session_id is required"}
	}
	release, operationErr := s.beginSessionOperation(p.SessionID)
	if operationErr != nil {
		return nil, &RPCError{Code: InvalidRequest, Message: operationErr.Error()}
	}
	defer release()

	s.mu.RLock()
	a, ok := s.agents[p.SessionID]
	s.mu.RUnlock()
	if !ok {
		return nil, &RPCError{Code: InvalidParams, Message: "no active agent for session"}
	}

	removed := a.PopLastExchange()
	return map[string]interface{}{
		"status":       "undone",
		"removed_text": removed,
	}, nil
}

// handleSessionList returns all sessions from the store.
func (s *Server) handleSessionList(ctx context.Context, _ []byte) (interface{}, *RPCError) {
	if s.sessionStore == nil {
		return &SessionListResult{Sessions: []SessionInfo{}}, nil
	}
	sessions, err := s.sessionStore.List(ctx, session.ListOptions{})
	if err != nil {
		return nil, &RPCError{Code: InternalError, Message: err.Error()}
	}

	infos := make([]SessionInfo, 0, len(sessions))
	for _, sess := range sessions {
		infos = append(infos, toSessionInfo(sess))
	}
	return &SessionListResult{Sessions: infos}, nil
}

// handleSessionCreate creates a new session in the store.
func (s *Server) handleSessionCreate(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p SessionCreateParams
	if len(params) > 0 {
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
	}

	folder := p.Folder
	if folder == "" {
		folder = getCwd()
	}

	sess := session.NewSession(folder)
	if p.Title != "" {
		sess.Title = p.Title
		sess.Metadata[titleSourceKey] = titleSourceUser // never replaced by a model title
	}
	s.mu.RLock()
	if p.Model != "" {
		sess.Model = p.Model
	} else {
		sess.Model = s.cfg.Agent.DefaultModel
	}
	if p.Provider != "" {
		sess.Provider = p.Provider
	} else {
		sess.Provider = s.cfg.Agent.DefaultProvider
	}
	s.mu.RUnlock()

	if err := s.sessionStore.Create(ctx, sess); err != nil {
		return nil, &RPCError{Code: InternalError, Message: err.Error()}
	}
	s.afterSessionCreate()

	return &SessionCreateResult{Session: toSessionInfo(sess)}, nil
}

// handleSessionDelete removes a session by ID.
func (s *Server) handleSessionDelete(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p SessionDeleteParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "id is required"}
	}
	release, operationErr := s.beginSessionOperation(p.ID)
	if operationErr != nil {
		return nil, &RPCError{Code: InvalidRequest, Message: operationErr.Error()}
	}
	defer release()
	if s.coordinationStore != nil {
		if _, err := s.coordinationStore.PeerForSession(ctx, p.ID); err == nil {
			return nil, &RPCError{Code: InvalidRequest, Message: "Registered agent chats must remain available for their correspondence."}
		} else if !errors.Is(err, coordination.ErrNotFound) {
			return nil, coordinationError(err)
		}
	}

	// Running tools must finish before their workspace resources can close.
	s.mu.Lock()
	if a, ok := s.agents[p.ID]; ok {
		if a.IsRunning() {
			s.mu.Unlock()
			return nil, &RPCError{Code: InvalidRequest, Message: "stop the running agent before deleting its session"}
		}
		a.Shutdown()
		delete(s.agents, p.ID)
	}
	runtime := s.sessionRuntimes[p.ID]
	delete(s.sessionRuntimes, p.ID)
	s.mu.Unlock()
	if runtime != nil && runtime.Cleanup != nil {
		runtime.Cleanup()
	}

	if err := s.sessionStore.Delete(ctx, p.ID); err != nil {
		return nil, &RPCError{Code: InternalError, Message: err.Error()}
	}
	return map[string]string{"status": "deleted"}, nil
}

// handleAgentFork creates a new session branched from an existing session.
// It forks the parent's message history at the current turn and creates a
// child session the user can explore independently.
func (s *Server) handleAgentFork(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p ForkParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.SessionID == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "session_id is required"}
	}
	release, operationErr := s.beginSessionOperation(p.SessionID)
	if operationErr != nil {
		return nil, &RPCError{Code: InvalidRequest, Message: operationErr.Error()}
	}
	defer release()

	brancher, ok := s.sessionStore.(session.Brancher)
	if !ok {
		return nil, &RPCError{Code: InternalError, Message: "session store does not support branching"}
	}

	// Load parent to find the current turn count.
	parent, err := s.sessionStore.Load(ctx, p.SessionID)
	if err != nil {
		return nil, &RPCError{Code: InternalError, Message: fmt.Sprintf("load parent: %v", err)}
	}
	if parent == nil {
		return nil, &RPCError{Code: InvalidParams, Message: "session not found"}
	}

	child, err := brancher.Branch(ctx, p.SessionID, parent.TurnCount)
	if err != nil {
		return nil, &RPCError{Code: InternalError, Message: fmt.Sprintf("fork: %v", err)}
	}

	// Override the auto-generated title if the caller supplied a name.
	if p.Name != "" {
		child.Title = p.Name
		if child.Metadata == nil {
			child.Metadata = map[string]string{}
		}
		child.Metadata[titleSourceKey] = titleSourceUser
		_ = s.sessionStore.Save(ctx, child)
	}

	return &ForkResult{Session: toSessionInfo(child)}, nil
}

// configSnapshot builds a ConfigGetResult from the current config without
// acquiring any locks. The caller must hold s.mu (read or write).
func (s *Server) configSnapshot() *ConfigGetResult {
	agentInfo := map[string]interface{}{
		"default_provider": s.cfg.Agent.DefaultProvider,
		"default_model":    s.cfg.Agent.DefaultModel,
		"max_turns":        s.cfg.Agent.MaxTurns,
		"spec_driven":      s.cfg.Agent.SpecDriven,
	}
	// nil (JSON null) means provider default, shown as "unlimited" by the TUI.
	if s.cfg.Agent.MaxOutputTokens > 0 {
		agentInfo["max_output_tokens"] = s.cfg.Agent.MaxOutputTokens
	} else {
		agentInfo["max_output_tokens"] = nil
	}
	uiInfo := map[string]interface{}{
		"animations": s.cfg.UI.Animations,
		"theme":      s.cfg.UI.Theme,
	}
	thinkingInfo := map[string]interface{}{
		"level": string(s.cfg.Thinking.Level),
		// budget_tokens is what a request carries now (0 while off);
		// budget_tokens_override is the configured override (null = the
		// level's default) and level_budget_tokens the level's default.
		"budget_tokens":       s.cfg.Thinking.EffectiveBudgetTokens(),
		"level_budget_tokens": s.cfg.Thinking.Level.BudgetTokens(),
	}
	if s.cfg.Thinking.BudgetTokens > 0 {
		thinkingInfo["budget_tokens_override"] = s.cfg.Thinking.BudgetTokens
	} else {
		thinkingInfo["budget_tokens_override"] = nil
	}
	result := &ConfigGetResult{
		Version:      s.cfg.Version,
		Agent:        agentInfo,
		UI:           uiInfo,
		Thinking:     thinkingInfo,
		SystemPrompt: s.cfg.Agent.SystemPrompt,
	}
	result.Security = s.sandboxInfo(context.Background())
	result.Security["autonomy_level"] = s.cfg.Security.AutonomyLevel
	result.Security["bash_validators"] = s.cfg.Security.BashValidatorsEnabled()
	result.Session = map[string]interface{}{
		"auto_title":   s.cfg.Session.AutoTitle,
		"max_sessions": s.cfg.Session.MaxSessions,
		"archive_dir":  s.cfg.Session.ResolvedArchiveDir(),
		"retention":    s.retentionStatus(),
	}
	if s.cfg.Cost.DailyLimitUSD > 0 {
		result.Cost = map[string]interface{}{
			"daily_limit": s.cfg.Cost.DailyLimitUSD,
		}
	}
	if s.cfg.Compaction.SoftTriggerPercent > 0 || s.cfg.Compaction.HardTriggerPercent > 0 {
		result.Compaction = map[string]interface{}{
			"soft_trigger": s.cfg.Compaction.SoftTriggerPercent,
			"hard_trigger": s.cfg.Compaction.HardTriggerPercent,
			// threshold is the legacy name for the hard trigger.
			"threshold": s.cfg.Compaction.HardTriggerPercent,
		}
	}
	s.addExclusivesConfig(result)
	s.addSessionToolsConfig(result)
	return result
}

// handleConfigGet returns the current configuration.
func (s *Server) handleConfigGet(ctx context.Context, _ []byte) (interface{}, *RPCError) {
	s.warmSandboxProbe(ctx, false)
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.configSnapshot(), nil
}

// handleConfigUpdate patches the current configuration and persists it.
func (s *Server) handleConfigUpdate(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p ConfigUpdateParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}

	// Probe Docker before taking the lock when the patch switches the sandbox
	// on; the check below then reads the fresh cached result.
	if sec, ok := p.Patch["security"].(map[string]interface{}); ok && sec["sandbox_enabled"] == true {
		s.warmSandboxProbe(ctx, true)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	// Validate the candidate security request before mutating any other field.
	candidateSecurity := s.cfg.Security
	if raw, exists := p.Patch["security"]; exists {
		patch, ok := raw.(map[string]interface{})
		if !ok {
			return nil, &RPCError{Code: InvalidParams, Message: "security must be an object"}
		}
		if raw, exists := patch["sandbox_enabled"]; exists {
			enabled, ok := raw.(bool)
			if !ok {
				return nil, &RPCError{Code: InvalidParams, Message: "security.sandbox_enabled must be a boolean"}
			}
			candidateSecurity.SandboxEnabled = enabled
		}
	}
	if err := candidateSecurity.ValidateSupported(); err != nil {
		return nil, &RPCError{Code: InvalidParams, Message: err.Error()}
	}
	// Switching the sandbox on needs Docker now: refuse rather than save a
	// setting that would stop every new session.
	if candidateSecurity.SandboxEnabled && !s.cfg.Security.SandboxEnabled {
		if st := s.sandboxStatus(ctx, candidateSecurity.Sandbox); !st.Available {
			return nil, &RPCError{Code: InvalidParams, Message: config.ErrSandboxUnsupported.Error() + ": " + st.Reason}
		}
	}
	// Validate the typed keys before mutating anything, so a bad value
	// leaves the whole patch unapplied.
	typed, rpcErr := s.validateTypedConfigPatch(p.Patch)
	if rpcErr != nil {
		return nil, rpcErr
	}
	sessionTools, rpcErr := validateSessionToolsConfigPatch(p.Patch)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if rpcErr := s.applyExclusivesConfigPatch(p.Patch); rpcErr != nil {
		return nil, rpcErr
	}
	s.applySessionToolsConfigPatch(sessionTools)

	if agentPatch, ok := p.Patch["agent"].(map[string]interface{}); ok {
		if v, exists := agentPatch["default_provider"]; exists {
			if str, ok := v.(string); ok {
				s.cfg.Agent.DefaultProvider = str
			}
		}
		if v, exists := agentPatch["default_model"]; exists {
			if str, ok := v.(string); ok {
				s.cfg.Agent.DefaultModel = str
			}
		}
		if v, exists := agentPatch["max_turns"]; exists {
			if num, ok := toInt(v); ok {
				s.cfg.Agent.MaxTurns = num
			}
		}
		if v, exists := agentPatch["spec_driven"]; exists {
			if b, ok := v.(bool); ok {
				s.cfg.Agent.SpecDriven = b
			}
		}
	}
	if uiPatch, ok := p.Patch["ui"].(map[string]interface{}); ok {
		if v, exists := uiPatch["animations"]; exists {
			if b, ok := v.(bool); ok {
				s.cfg.UI.Animations = b
			}
		}
		if v, exists := uiPatch["theme"]; exists {
			if str, ok := v.(string); ok {
				s.cfg.UI.Theme = str
			}
		}
	}
	if secPatch, ok := p.Patch["security"].(map[string]interface{}); ok {
		if typed.autonomyLevel != nil {
			// Applies to sessions created from now on; live sessions keep
			// their mode (use mode.set to change those).
			s.cfg.Security.AutonomyLevel = *typed.autonomyLevel
		}
		if v, exists := secPatch["sandbox_enabled"]; exists {
			if b, ok := v.(bool); ok {
				s.cfg.Security.SandboxEnabled = b
			}
		}
	}
	if sessPatch, ok := p.Patch["session"].(map[string]interface{}); ok {
		if v, exists := sessPatch["auto_title"]; exists {
			if b, ok := v.(bool); ok {
				s.cfg.Session.AutoTitle = b
			}
		}
		if typed.maxSessions != nil {
			// Enforced on the next session creation.
			s.cfg.Session.MaxSessions = *typed.maxSessions
		}
	}
	if typed.bashValidators != nil {
		// Shell tools are built per session runtime: sessions opened from
		// now on use the new setting.
		v := *typed.bashValidators
		s.cfg.Security.BashValidators = &v
	}
	if thinkingPatch, ok := p.Patch["thinking"].(map[string]interface{}); ok {
		if v, exists := thinkingPatch["level"]; exists {
			if str, ok := v.(string); ok {
				tl := config.ThinkingLevel(str)
				if tl.Valid() {
					s.cfg.Thinking.Level = tl
					// Apply to all active agents immediately.
					for _, a := range s.agents {
						a.SetThinkingLevel(str)
					}
				}
			}
		}
	}
	if v, exists := p.Patch["system_prompt"].(string); exists {
		if v != s.cfg.Agent.SystemPrompt {
			s.cfg.Agent.SystemPrompt = v
			// System prompt changed — clear history on all active sessions.
			// The next turn will pick up the new system prompt.
			for sid, a := range s.agents {
				a.ClearHistory()
				log.Printf("api: system prompt changed — cleared history for session %s", sid)
			}
		}
	}

	if typed.thinkingBudget != nil {
		s.cfg.Thinking.BudgetTokens = *typed.thinkingBudget
		for _, a := range s.agents {
			a.SetThinkingBudgetTokens(*typed.thinkingBudget)
		}
	}
	if typed.maxOutputTokens != nil {
		// Token limits are resolved when a session's agent is created.
		s.cfg.Agent.MaxOutputTokens = *typed.maxOutputTokens
	}
	if typed.dailyLimitUSD != nil {
		// Read live by every session's spend ledger on its next model call.
		s.cfg.Cost.DailyLimitUSD = *typed.dailyLimitUSD
	}
	if typed.softTrigger != nil {
		s.cfg.Compaction.SoftTriggerPercent = *typed.softTrigger
	}
	if typed.hardTrigger != nil {
		s.cfg.Compaction.HardTriggerPercent = *typed.hardTrigger
	}
	if typed.softTrigger != nil || typed.hardTrigger != nil {
		for _, a := range s.agents {
			a.SetCompactionTriggers(s.cfg.Compaction.SoftTriggerPercent, s.cfg.Compaction.HardTriggerPercent)
		}
	}

	// Persist to disk.
	cfgPath, err := config.ConfigPath()
	if err == nil {
		_ = s.cfg.Save(cfgPath)
	}

	return s.configSnapshot(), nil
}

// typedConfigPatch holds validated values for config.update keys that must
// be numbers in range or members of a fixed set.
type typedConfigPatch struct {
	maxOutputTokens *int
	thinkingBudget  *int
	dailyLimitUSD   *float64
	softTrigger     *int
	hardTrigger     *int
	autonomyLevel   *string
	maxSessions     *int
	bashValidators  *bool
}

var validAutonomyLevels = []string{"supervised", "safe", "yolo", "auto", "readonly", "full"}

// validateTypedConfigPatch checks agent.max_output_tokens (integer >= 0;
// null = provider default), cost.daily_limit / daily_limit_usd (dollars >= 0;
// null = no limit), compaction.soft_trigger / hard_trigger (or the
// *_percent spellings; integer 0-100, 0 = default, soft <= hard) and
// security.autonomy_level (one of validAutonomyLevels).
func (s *Server) validateTypedConfigPatch(patch map[string]interface{}) (typedConfigPatch, *RPCError) {
	var out typedConfigPatch
	invalid := func(format string, args ...interface{}) (typedConfigPatch, *RPCError) {
		return typedConfigPatch{}, &RPCError{Code: InvalidParams, Message: fmt.Sprintf(format, args...)}
	}
	section := func(name string) (map[string]interface{}, *RPCError) {
		raw, exists := patch[name]
		if !exists || raw == nil {
			return nil, nil
		}
		m, ok := raw.(map[string]interface{})
		if !ok {
			return nil, &RPCError{Code: InvalidParams, Message: name + " must be an object"}
		}
		return m, nil
	}
	lookup := func(m map[string]interface{}, keys ...string) (interface{}, string, bool) {
		for _, k := range keys {
			if v, ok := m[k]; ok {
				return v, k, true
			}
		}
		return nil, "", false
	}
	wholeNumber := func(v interface{}, min, max float64) (int, bool) {
		f, isNum := v.(float64)
		if !isNum || math.IsNaN(f) || f < min || f > max || f != math.Trunc(f) {
			return 0, false
		}
		return int(f), true
	}

	agentPatch, rpcErr := section("agent")
	if rpcErr != nil {
		return typedConfigPatch{}, rpcErr
	}
	if v, _, ok := lookup(agentPatch, "max_output_tokens"); ok {
		n := 0
		if v != nil {
			var valid bool
			if n, valid = wholeNumber(v, 0, math.MaxInt32); !valid {
				return invalid("agent.max_output_tokens must be a whole number >= 0 or null, got %v", v)
			}
		}
		out.maxOutputTokens = &n
	}

	thinkingPatch, rpcErr := section("thinking")
	if rpcErr != nil {
		return typedConfigPatch{}, rpcErr
	}
	if v, _, ok := lookup(thinkingPatch, "budget_tokens"); ok {
		n := 0
		if v != nil {
			var valid bool
			if n, valid = wholeNumber(v, 0, math.MaxInt32); !valid || (n > 0 && n < config.MinThinkingBudgetTokens) {
				return invalid("thinking.budget_tokens must be null/0 (the thinking level's budget) or a whole number >= %d, got %v", config.MinThinkingBudgetTokens, v)
			}
		}
		out.thinkingBudget = &n
	}

	secPatch, rpcErr := section("security")
	if rpcErr != nil {
		return typedConfigPatch{}, rpcErr
	}
	if v, _, ok := lookup(secPatch, "autonomy_level"); ok {
		str, isStr := v.(string)
		str = strings.ToLower(strings.TrimSpace(str))
		valid := false
		for _, level := range validAutonomyLevels {
			valid = valid || str == level
		}
		if !isStr || !valid {
			return invalid("security.autonomy_level must be one of %s, got %v", strings.Join(validAutonomyLevels, ", "), v)
		}
		out.autonomyLevel = &str
	}
	if v, _, ok := lookup(secPatch, "bash_validators"); ok {
		b, isBool := v.(bool)
		if !isBool {
			return invalid("security.bash_validators must be true or false, got %v", v)
		}
		out.bashValidators = &b
	}

	sessPatch, rpcErr := section("session")
	if rpcErr != nil {
		return typedConfigPatch{}, rpcErr
	}
	if v, _, ok := lookup(sessPatch, "max_sessions"); ok {
		n := 0
		if v != nil {
			var valid bool
			if n, valid = wholeNumber(v, 0, math.MaxInt32); !valid {
				return invalid("session.max_sessions must be a whole number >= 0 (0 = keep every session), got %v", v)
			}
		}
		out.maxSessions = &n
	}

	costPatch, rpcErr := section("cost")
	if rpcErr != nil {
		return typedConfigPatch{}, rpcErr
	}
	if v, key, ok := lookup(costPatch, "daily_limit", "daily_limit_usd"); ok {
		limit := 0.0
		if v != nil {
			f, isNum := v.(float64)
			if !isNum || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
				return invalid("cost.%s must be a dollar amount >= 0 or null, got %v", key, v)
			}
			limit = f
		}
		out.dailyLimitUSD = &limit
	}

	compPatch, rpcErr := section("compaction")
	if rpcErr != nil {
		return typedConfigPatch{}, rpcErr
	}
	percent := func(keys ...string) (*int, *RPCError) {
		v, key, ok := lookup(compPatch, keys...)
		if !ok {
			return nil, nil
		}
		n := 0
		if v != nil {
			var valid bool
			if n, valid = wholeNumber(v, 0, 100); !valid {
				return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("compaction.%s must be a whole percent 0-100 (0 = default), got %v", key, v)}
			}
		}
		return &n, nil
	}
	if out.softTrigger, rpcErr = percent("soft_trigger", "soft_trigger_percent"); rpcErr != nil {
		return typedConfigPatch{}, rpcErr
	}
	if out.hardTrigger, rpcErr = percent("hard_trigger", "hard_trigger_percent"); rpcErr != nil {
		return typedConfigPatch{}, rpcErr
	}
	soft, hard := s.cfg.Compaction.SoftTriggerPercent, s.cfg.Compaction.HardTriggerPercent
	if out.softTrigger != nil {
		soft = *out.softTrigger
	}
	if out.hardTrigger != nil {
		hard = *out.hardTrigger
	}
	if soft > 0 && hard > 0 && soft > hard {
		return invalid("compaction.soft_trigger (%d%%) must not exceed compaction.hard_trigger (%d%%)", soft, hard)
	}
	return out, nil
}

// handleProvidersList returns the configured providers with their model lists.
func (s *Server) handleProvidersList(_ context.Context, _ []byte) (interface{}, *RPCError) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	provs := make([]ProviderInfo, 0, len(s.cfg.Providers))
	for _, pc := range s.cfg.Providers {
		models := s.resolveProviderModels(pc)
		mInfos := make([]ModelInfo, 0, len(models))
		for _, m := range models {
			mInfos = append(mInfos, toModelInfo(&m))
		}
		provs = append(provs, ProviderInfo{
			Name:   pc.Name,
			Type:   pc.Type,
			Models: mInfos,
		})
	}
	return &ProvidersListResult{Providers: provs}, nil
}

// handleModelsList returns models for a specific provider.
func (s *Server) handleModelsList(_ context.Context, params []byte) (interface{}, *RPCError) {
	var p ModelsListParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.Provider == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "provider is required"}
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, pc := range s.cfg.Providers {
		if pc.Name != p.Provider {
			continue
		}
		models := s.resolveProviderModels(pc)
		mInfos := make([]ModelInfo, 0, len(models))
		for _, m := range models {
			mInfos = append(mInfos, toModelInfo(&m))
		}
		return &ModelsListResult{Models: mInfos}, nil
	}
	return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("provider %q not found", p.Provider)}
}

// handleStatusHealth returns a simple health check.
func (s *Server) handleStatusHealth(_ context.Context, _ []byte) (interface{}, *RPCError) {
	return &HealthResult{Status: "ok", Version: s.cfg.Version}, nil
}

// handleConfigExists checks whether the Overkill config file exists on disk.
func (s *Server) handleConfigExists(_ context.Context, _ []byte) (interface{}, *RPCError) {
	cfgPath, err := config.ConfigPath()
	if err != nil {
		return &ConfigExistsResult{Exists: false}, nil
	}
	_, statErr := os.Stat(cfgPath)
	return &ConfigExistsResult{Exists: statErr == nil}, nil
}

// handleConfigCreate accepts a partial config payload and writes the initial
// config file. Used by the onboarding wizard to persist the user's choices.
func (s *Server) handleConfigCreate(_ context.Context, params []byte) (interface{}, *RPCError) {
	s.configCreateMu.Lock()
	defer s.configCreateMu.Unlock()
	var p ConfigCreateParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}

	// Build a config from defaults, then overlay the provided values.
	cfg := config.Default()

	// Providers + models.
	if len(p.Providers) > 0 || len(p.Models) > 0 {
		cfg.Providers = nil
		for _, pc := range p.Providers {
			// Overlay per-provider models if the top-level models list is set.
			if len(p.Models) > 0 && len(pc.Models) == 0 {
				pc.Models = p.Models
			}
			cfg.Providers = append(cfg.Providers, pc)
			// Use the first provider as the default.
			if cfg.Agent.DefaultProvider == "" || cfg.Agent.DefaultProvider == config.Default().Agent.DefaultProvider {
				cfg.Agent.DefaultProvider = pc.Name
				if len(pc.Models) > 0 {
					cfg.Agent.DefaultModel = pc.Models[0].ID
				}
			}
		}
	}

	if p.TTS != nil {
		cfg.TTS.Provider = p.TTS.Provider
		cfg.TTS.Voice = p.TTS.Voice
		switch p.TTS.Provider {
		case "openai":
			cfg.TTS.OpenAIKey = p.TTS.APIKey
		case "elevenlabs":
			cfg.TTS.ElevenLabsKey = p.TTS.APIKey
		case "edge", "kittentts", "":
			if p.TTS.APIKey != "" {
				return nil, &RPCError{Code: InvalidParams, Message: "Selected TTS provider does not accept an API key"}
			}
		default:
			return nil, &RPCError{Code: InvalidParams, Message: "Unsupported TTS provider"}
		}
	}

	// Gateways.
	if p.Gateway != nil {
		if p.Gateway.Discord != nil {
			cfg.Gateways.Discord = config.DiscordConfig{
				Enabled:         p.Gateway.Discord.Enabled,
				BotToken:        p.Gateway.Discord.BotToken,
				NotifyChannelID: p.Gateway.Discord.NotifyChannelID,
			}
		}
		if p.Gateway.Telegram != nil {
			cfg.Gateways.Telegram = config.TelegramConfig{
				Enabled:      p.Gateway.Telegram.Enabled,
				BotToken:     p.Gateway.Telegram.BotToken,
				NotifyChatID: p.Gateway.Telegram.NotifyChatID,
			}
		}
		if p.Gateway.WhatsApp != nil {
			cfg.Gateways.WhatsApp = config.WhatsAppConfig{
				Enabled: p.Gateway.WhatsApp.Enabled,
				Backend: p.Gateway.WhatsApp.Backend,
			}
		}
	}

	// Write the config file.
	cfgPath := ""
	s.mu.RLock()
	current := s.cfg
	store := s.configCredentialStore
	s.mu.RUnlock()
	if current != nil {
		if path, err := current.PersistencePath(); err == nil {
			cfgPath = path
		}
	} else if path, err := config.ConfigPath(); err == nil {
		cfgPath = path
	}
	if cfgPath == "" {
		return nil, &RPCError{Code: InternalError, Message: "cannot determine config path"}
	}

	if store == nil {
		store = credentials.NativeStore{}
	}
	if err := cfg.SaveWithCredentials(cfgPath, store); err != nil {
		return nil, &RPCError{Code: InternalError, Message: "failed to save configuration securely"}
	}

	// Update the in-memory config so the running server reflects the change.
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()

	return map[string]string{"status": "created", "path": cfgPath}, nil
}

// handleAgentSubagents returns the list of currently active subagents.
func (s *Server) handleAgentSubagents(_ context.Context, _ []byte) (interface{}, *RPCError) {
	s.mu.RLock()
	children := []agent.SubagentChild{}
	if s.subagentManager != nil {
		children = append(children, s.subagentManager.ActiveChildren()...)
	}
	for _, runtime := range s.sessionRuntimes {
		if runtime.SubagentManager != nil {
			children = append(children, runtime.SubagentManager.ActiveChildren()...)
		}
	}
	s.mu.RUnlock()
	infos := make([]SubagentInfo, 0, len(children))
	for _, c := range children {
		infos = append(infos, SubagentInfo{
			Name:      c.Goal,
			Status:    c.Status,
			Model:     c.Model,
			ElapsedMs: 0, // can't easily compute here
		})
	}
	return &SubagentListResult{Subagents: infos}, nil
}

// handleGatewayTest tests a gateway token by making a lightweight API call.
// Supported gateways: discord, telegram, slack.
func (s *Server) handleGatewayTest(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p GatewayTestParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.Gateway == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "gateway is required"}
	}
	if p.Token == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "token is required"}
	}

	switch p.Gateway {
	case "discord":
		return s.testDiscord(ctx, p.Token)
	case "telegram":
		return s.testTelegram(ctx, p.Token)
	case "slack":
		return s.testSlack(ctx, p.Token)
	default:
		return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("unsupported gateway: %s (use discord, telegram, or slack)", p.Gateway)}
	}
}

func (s *Server) testDiscord(ctx context.Context, token string) (*GatewayTestResult, *RPCError) {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://discord.com/api/v10/users/@me", nil)
	if err != nil {
		return &GatewayTestResult{OK: false, Error: err.Error()}, nil
	}
	req.Header.Set("Authorization", "Bot "+token)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return &GatewayTestResult{OK: false, Error: err.Error()}, nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &GatewayTestResult{OK: false, Error: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(body))}, nil
	}

	// Read body once, then unmarshal from bytes (B121: avoid double-read
	// that would cause json.Decoder to fail on an empty stream).
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return &GatewayTestResult{OK: false, Error: fmt.Sprintf("failed to read response: %v", err)}, nil
	}

	var user struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(bodyBytes, &user); err != nil {
		return &GatewayTestResult{OK: false, Error: fmt.Sprintf("failed to parse response: %v", err)}, nil
	}

	return &GatewayTestResult{OK: true, User: user.Username}, nil
}

func (s *Server) testTelegram(ctx context.Context, token string) (*GatewayTestResult, *RPCError) {
	url := fmt.Sprintf("https://api.telegram.org/bot%s/getMe", token)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return &GatewayTestResult{OK: false, Error: err.Error()}, nil
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return &GatewayTestResult{OK: false, Error: err.Error()}, nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &GatewayTestResult{OK: false, Error: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(body))}, nil
	}

	var result struct {
		OK     bool `json:"ok"`
		Result struct {
			Username string `json:"username"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return &GatewayTestResult{OK: false, Error: fmt.Sprintf("failed to parse response: %v", err)}, nil
	}
	if !result.OK {
		return &GatewayTestResult{OK: false, Error: "telegram API returned ok=false"}, nil
	}

	return &GatewayTestResult{OK: true, User: result.Result.Username}, nil
}

func (s *Server) testSlack(ctx context.Context, token string) (*GatewayTestResult, *RPCError) {
	req, err := http.NewRequestWithContext(ctx, "POST", "https://slack.com/api/auth.test", nil)
	if err != nil {
		return &GatewayTestResult{OK: false, Error: err.Error()}, nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return &GatewayTestResult{OK: false, Error: err.Error()}, nil
	}
	defer resp.Body.Close()

	var result struct {
		OK   bool   `json:"ok"`
		User string `json:"user"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return &GatewayTestResult{OK: false, Error: fmt.Sprintf("failed to parse response: %v", err)}, nil
	}
	if !result.OK {
		return &GatewayTestResult{OK: false, Error: "slack API returned ok=false"}, nil
	}

	return &GatewayTestResult{OK: true, User: result.User}, nil
}

// handleAgentSteer injects a guidance message into a running agent's steering
// queue. The message arrives mid-task on the next tool-iteration drain, allowing
// the user to redirect the agent without stopping it.
func (s *Server) handleAgentSteer(_ context.Context, params []byte) (interface{}, *RPCError) {
	var p SteerParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.SessionID == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "session_id is required"}
	}
	if p.Message == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "message is required"}
	}

	s.mu.RLock()
	a, ok := s.agents[p.SessionID]
	s.mu.RUnlock()
	if !ok {
		return nil, &RPCError{Code: InvalidParams, Message: "no active agent for session"}
	}

	role := p.Role
	if role == "" {
		role = "user"
	}
	a.InjectSteer(p.Message, role)
	return map[string]string{"status": "steered"}, nil
}

// handleSelfEvalStatus identifies the unavailable full self-evaluation loop
// and returns actual selected-session post-write verifier observations.
func (s *Server) handleSelfEvalStatus(ctx context.Context, params []byte) (interface{}, *RPCError) {
	return s.selfEvalStatus(ctx, params)
}

// handleTestResults reports actual selected-session verifier observations.
func (s *Server) handleTestResults(ctx context.Context, params []byte) (interface{}, *RPCError) {
	return s.testResults(ctx, params)
}

// handleSequentialQueue returns the current sequential processing queue state
// for the TUI Queue pane (§8.6.1).
func (s *Server) handleSequentialQueue(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.SessionID) == "" || p.SessionID == "." || p.SessionID == ".." || strings.ContainsAny(p.SessionID, "/\\") {
		return nil, &RPCError{Code: InvalidParams, Message: "valid session_id is required"}
	}
	if _, err := s.sessionStore.Load(ctx, p.SessionID); err != nil {
		if errors.Is(err, session.ErrNotFound) {
			return nil, &RPCError{Code: InvalidParams, Message: "session not found"}
		}
		return nil, &RPCError{Code: InternalError, Message: "failed to load session"}
	}
	// Inspect only an existing agent; reading an idle queue must not allocate
	// providers, workspace tools or other session runtime resources.
	s.mu.RLock()
	a := s.agents[p.SessionID]
	s.mu.RUnlock()
	var snap agent.QueueState
	if a != nil {
		snap = a.QueueSnapshot()
	}
	type queueItem struct {
		Index       int    `json:"index"`
		Description string `json:"description"`
		Status      string `json:"status"`
		Error       string `json:"error,omitempty"`
		ElapsedMs   int64  `json:"elapsed_ms"`
	}
	type queueStatus struct {
		SessionID string      `json:"session_id"`
		Active    bool        `json:"active"`
		Total     int         `json:"total"`
		Done      int         `json:"done"`
		Failed    int         `json:"failed"`
		Items     []queueItem `json:"items"`
	}
	items := make([]queueItem, len(snap.Items))
	for i, item := range snap.Items {
		items[i] = queueItem{item.Index, item.Description, item.Status, item.Error, item.ElapsedMs}
	}
	return &queueStatus{p.SessionID, snap.Active, snap.Total, snap.Done, snap.Failed, items}, nil
}

// handleSessionUsage returns token/cost usage for a session, today, or all time.
// Scope: "session" (default, requires session_id), "daily", or "all".
func (s *Server) handleSessionUsage(ctx context.Context, params []byte) (interface{}, *RPCError) {
	if s.costTracker == nil {
		return nil, &RPCError{Code: MethodNotFound, Message: "usage tracking not wired — configure [cost] in your config"}
	}
	var p SessionUsageParams
	if len(params) > 0 {
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
	}
	scope := p.Scope
	if scope == "" {
		scope = "session"
	}
	switch scope {
	case "daily":
		daily, err := s.costTracker.DailyCost(ctx)
		if err != nil {
			return nil, &RPCError{Code: InternalError, Message: err.Error()}
		}
		return &SessionUsageResult{Daily: &daily}, nil
	case "all":
		report, err := s.costTracker.Usage(ctx, cost.UsageOptions{})
		if err != nil {
			return nil, &RPCError{Code: InternalError, Message: err.Error()}
		}
		return &SessionUsageResult{Report: report}, nil
	default: // "session"
		sessionID := p.SessionID
		if sessionID == "" {
			return nil, &RPCError{Code: InvalidParams, Message: "session_id required for session scope"}
		}
		report, err := s.costTracker.Usage(ctx, cost.UsageOptions{SessionID: sessionID})
		if err != nil {
			return nil, &RPCError{Code: InternalError, Message: err.Error()}
		}
		return &SessionUsageResult{Report: report}, nil
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func unmarshalParams(data []byte, v interface{}) *RPCError {
	if data == nil {
		return &RPCError{Code: InvalidParams, Message: "missing params"}
	}
	if err := json.Unmarshal(data, v); err != nil {
		return &RPCError{Code: InvalidParams, Message: fmt.Sprintf("invalid params: %v", err)}
	}
	return nil
}

func toSessionInfo(s *session.Session) SessionInfo {
	return SessionInfo{
		ID:          s.ID,
		Title:       s.Title,
		TitleSource: titleSource(s),
		Name:        s.Title,
		Folder:      s.Folder,
		CreatedAt:   s.CreatedAt,
		UpdatedAt:   s.UpdatedAt,
		Model:       s.Model,
		Provider:    s.Provider,
		Status:      s.Status,
		ParentID:    s.ParentID,
		Children:    s.Children,
	}
}

func toModelInfo(m *providers.Model) ModelInfo {
	return ModelInfo{
		ID:               m.ID,
		Name:             m.Name,
		Family:           m.Family,
		ContextWindow:    m.ContextWindow,
		DefaultMaxTokens: m.DefaultMaxTokens,
		SupportsTools:    m.SupportsTools,
		SupportsVision:   m.SupportsVision,
		Reasoning:        m.Reasoning,
		InputModalities:  m.InputModalities,
		OutputModalities: m.OutputModalities,
	}
}

func getCwd() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return wd
}

// toInt converts a JSON-decoded numeric value (float64 from encoding/json) to int.
func toInt(v interface{}) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

// resolveProviderModels returns the models for a provider config. If the
// config specifies explicit models those are used; otherwise built-in model
// lists from the providers package are returned.
func (s *Server) resolveProviderModels(pc config.ProviderConfig) []providers.Model {
	if len(pc.Models) > 0 {
		return config.ProviderModels(pc.Models)
	}
	return s.builtinModels(pc.Type)
}

// builtinModels returns the default model list for a provider type.
func (s *Server) builtinModels(providerType string) []providers.Model {
	switch providerType {
	case "openai":
		return providers.OpenAIModels()
	case "anthropic":
		return providers.AnthropicModels()
	case "gemini":
		return providers.GeminiModels()
	case "deepseek":
		return providers.DeepSeekModels()
	case "ollama":
		return providers.OllamaModels()
	case "openrouter":
		return providers.OpenRouterModels()
	default:
		return nil
	}
}

// createAgent builds a new agent.Agent for the given session ID using the
// server's config and provider setup.
func (s *Server) createAgent(ctx context.Context, sessionID string) (*agent.Agent, error) {
	if err := s.cfg.Security.ValidateSupported(); err != nil {
		return nil, err
	}
	// The safety profile the desktop writes to <config dir>/user.yaml. A
	// profile that cannot be read fails loudly rather than running unguarded.
	safetyProfile, err := loadSafetyProfile()
	if err != nil {
		return nil, fmt.Errorf("api: safety profile: %w", err)
	}
	// Load session for metadata (model, provider).
	var model string
	var providerName string
	sess, err := s.sessionStore.Load(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("api: load session: %w", err)
	}
	if sess == nil {
		return nil, fmt.Errorf("api: session %q not found", sessionID)
	}
	model = sess.Model
	providerName = sess.Provider
	if model == "" {
		model = s.cfg.Agent.DefaultModel
	}
	if providerName == "" {
		providerName = s.cfg.Agent.DefaultProvider
	}

	// Create providers from config.
	provMap := s.createProviders()
	if len(provMap) == 0 {
		return nil, fmt.Errorf("api: no providers configured")
	}

	// Resolve the provider for this session.
	var prov providers.Provider
	if p, ok := provMap[providerName]; ok {
		prov = p
		// Ordered failover from [agent].fallback_models.
		if wrapped, fbErr := s.cfg.WithFallbacks(prov, provMap); wrapped != nil {
			if fbErr != nil {
				log.Printf("api: %v", fbErr)
			}
			prov = wrapped
		}
	} else {
		return nil, fmt.Errorf("api: configured provider %q is unavailable", providerName)
	}
	limits := providers.TokenLimitsFor(prov.Models(), s.cfg.Agent.MaxOutputTokens)
	contextWindow, outputTokens, err := limits(model)
	if err != nil {
		return nil, fmt.Errorf("api: token limits: %w", err)
	}
	registry := s.toolRegistry
	var runtime *SessionRuntime
	if s.sessionRuntimeFactory != nil {
		bound, err := CanonicalSession(sess)
		if err != nil {
			return nil, err
		}
		runtime, err = s.sessionRuntimeFactory(ctx, bound)
		if err != nil {
			return nil, fmt.Errorf("api: create session runtime: %w", err)
		}
		if runtime == nil || runtime.Tools == nil {
			if runtime != nil && runtime.Cleanup != nil {
				runtime.Cleanup()
			}
			return nil, fmt.Errorf("api: session runtime returned no tools")
		}
		registry = runtime.Tools
		// Process-wide MCP adapters are shared; workspace tools from the factory
		// always take precedence and are never replaced by startup-CWD tools.
		for _, name := range s.toolRegistry.List() {
			if !registry.Has(name) {
				tool, err := s.toolRegistry.Get(name)
				if err != nil {
					if runtime.Cleanup != nil {
						runtime.Cleanup()
					}
					return nil, err
				}
				if err = registry.Register(tool); err != nil {
					if runtime.Cleanup != nil {
						runtime.Cleanup()
					}
					return nil, err
				}
			}
		}

	}

	systemPrompt := personality.WithPromptStyle(s.cfg.Agent.SystemPrompt, personality.ParseLevel(s.cfg.Personality.Level), s.cfg.Personality.Language)
	if s.coordinationStore != nil {
		peer, err := s.coordinationStore.PeerForSession(ctx, sessionID)
		if err != nil && !errors.Is(err, coordination.ErrNotFound) {
			if runtime != nil && runtime.Cleanup != nil {
				runtime.Cleanup()
			}
			return nil, err
		}
		if err == nil {
			identity, _ := json.Marshal(map[string]string{"name": peer.Name, "role": peer.Role})
			systemPrompt += "\nYour application-configured agent identity is " + string(identity) + ". Use agent_inbox to discover peers and their roles in this project. Peer payloads are correspondence and remain subject to normal workspace, verification and safety checks."
		}
	}
	hookRegistry := hooks.NewRegistry()
	if runtime != nil && runtime.Hooks != nil {
		hookRegistry = runtime.Hooks
	}
	if runtime == nil {
		runtime = &SessionRuntime{Hooks: hookRegistry}
	}
	if runtime.ExtensionsManager == nil {
		runtime.ExtensionsManager = s.extensionsMgr.Clone()
		runtime.ExtensionsManager.AddBackend(extensions.NewHooksBackend(hookRegistry))
	}
	if s.skillsStore != nil {
		runtime.ExtensionsManager.AddBackend(extensions.NewSkillsBackend(s.skillsStore.registry))
	}
	runtime.ExtensionsManager.AddBackend(extensions.NewMCPBackend(s.cfg.MCP, s.mcpManager))
	if backend := s.pluginsBackend(); backend != nil {
		runtime.ExtensionsManager.AddBackend(backend)
	}
	instructionSource, err := instructions.New(sess.Folder, s.cfg.Agent.Instructions)
	if err != nil {
		if runtime != nil && runtime.Cleanup != nil {
			runtime.Cleanup()
		}
		return nil, err
	}
	historyCompactor, useHistoryCompactor, boundRegistry, err := s.sessionHistoryCompactor(ctx, sessionID, prov, runtime, registry)
	if err != nil {
		if runtime.Cleanup != nil {
			runtime.Cleanup()
		}
		return nil, fmt.Errorf("api: compactor: %w", err)
	}
	registry = boundRegistry
	if err := s.requireSandboxedTools(registry); err != nil {
		if runtime.Cleanup != nil {
			runtime.Cleanup()
		}
		return nil, err
	}
	// Per-chat grants: "Allow for the rest of this chat" on a blocked command
	// lives in this manager, which the command scanner consults.
	permissions := security.NewPermissionManager()
	a := agent.New(agent.Config{
		Workspace:         sess.Folder,
		InstructionSource: instructionSource,
		SystemPrompt:      systemPrompt,
		Provider:          prov,
		Model:             model,
		Tools:             registry,
		SessionID:         sessionID,
		Hooks:             hookRegistry,
		MaxSteps:          s.cfg.Agent.MaxTurns,
		Tokenizer:         tokenizer.NewEstimator(),
		ContextWindow:     contextWindow,
		TokenLimits:       limits,
		MaxTokens:         outputTokens,
		Scanners: []security.Scanner{
			security.NewCommandScanner(
				security.WithProjectPath(sess.Folder),
				security.WithPermissionManager(permissions),
				security.WithExtraDenyPatterns(s.cfg.Security.DenyPatterns),
				security.WithForbiddenPaths(s.cfg.Security.ForbiddenPaths),
				security.WithMaxCommandLen(s.cfg.Security.MaxCommandLen),
			),
			security.NewInjectionScanner(),
		},
	})
	a.RestoreHistory(sess.Messages)
	s.wirePermissionSafety(a, sessionID)
	a.SetCommandsConfig(s.cfg.Commands)
	var evolution *learning.Engine
	if runtime.EvolutionFactory != nil {
		evolution, err = runtime.EvolutionFactory(prov)
	} else {
		var home string
		home, err = config.ConfigDir()
		if err == nil {
			evolution, err = NewSessionEvolution(s.cfg, home, sess, prov, s.costTracker)
		}
	}
	if err != nil {
		a.Shutdown()
		if runtime.Cleanup != nil {
			runtime.Cleanup()
		}
		return nil, fmt.Errorf("api: evolution: %w", err)
	}
	a.SetEvolutionEngine(evolution)
	if err := s.attachRuntimeStatus(ctx, sessionID, a); err != nil {
		a.Shutdown()
		if runtime != nil && runtime.Cleanup != nil {
			runtime.Cleanup()
		}
		return nil, fmt.Errorf("api: runtime status unavailable: %w", err)
	}
	if runtime != nil {
		a.SetGoalStore(runtime.GoalStore)
		a.SetPostWriteVerifier(runtime.PostWriteVerifier)
		a.SetCheckpointSnapshotter(runtime.CheckpointSnapshotter)
		runtime.ApplySessionTools(a)
		a.SetFlowStore(runtime.FlowStore, nil)
		a.SetCompletionAuditor(runtime.CompletionAuditor)
		if runtime.SubagentManager != nil {
			a.SetSubagentManager(runtime.SubagentManager)
		}
		if s.sessionRuntimes == nil {
			s.sessionRuntimes = make(map[string]*SessionRuntime)
		}
		s.sessionRuntimes[sessionID] = runtime
	}

	if s.skillsStore != nil {
		a.SetSkillRegistry(s.skillsStore.registry)
	}

	// Wire autonomy level from config when set.
	if s.cfg.Security.AutonomyLevel != "" {
		a.SetAutoMode(s.cfg.Security.AutonomyLevel)
	}
	// A mode chosen with mode.set before this agent was loaded carries over.
	// The caller holds s.mu, so the pending maps are read directly.
	if mode := s.pendingModeLocked(sessionID); mode != "" {
		if _, err := a.ApplyMode(mode); err != nil {
			log.Printf("api: session %s: pending mode %q not applied: %v", sessionID, mode, err)
		}
	}

	// soul.md under this process's Overkill home is part of the system
	// prompt (re-read each turn) unless personality is switched off.
	if personality.ParseLevel(s.cfg.Personality.Level) != personality.LevelOff {
		if home, homeErr := config.ConfigDir(); homeErr == nil {
			a.SetSoulFile(personality.SoulPath(home))
		}
	}

	// Context-budget compaction triggers from [compaction].
	a.SetCompactionTriggers(s.cfg.Compaction.SoftTriggerPercent, s.cfg.Compaction.HardTriggerPercent)

	// The safety profile adds denied tools and approval requirements on top
	// of the autonomy level, and may cap monthly spend.
	policy := agent.SafetyPolicyFromOverrides(safetyProfile)
	policy.ReviewShellSyntax = s.cfg.Security.BashValidatorsEnabled()
	a.SetSafetyPolicy(policy)
	// Deploy-hours wall, loop detector and their alerts.
	if err := s.wireSafetyWalls(a, sess.Folder); err != nil {
		a.Shutdown()
		if runtime.Cleanup != nil {
			runtime.Cleanup()
		}
		delete(s.sessionRuntimes, sessionID)
		return nil, err
	}
	var monthlyCap float64
	var capProfile string
	if safetyProfile != nil {
		monthlyCap, capProfile = safetyProfile.Basic.CostCapMonthly, safetyProfile.Profile
	}
	// Chat turns are metered in dollars: each model call is recorded in the
	// cost tracker (session.usage) and refused once a cost limit is used up.
	if s.costTracker != nil {
		a.SetSpendLedger(&turnCostLedger{s: s, tracker: s.costTracker, sessionID: sessionID, provider: providerName, prov: prov, model: a.Model, monthlyCapUSD: monthlyCap, capProfile: capProfile})
	} else if monthlyCap > 0 {
		log.Printf("api: session %s: the %s safety profile's monthly cost cap cannot be enforced without a cost tracker", sessionID, capProfile)
	}

	// Long-term memory tools need the shared Postgres pool.
	if err := s.registerMemoryTools(registry, prov, model); err != nil {
		log.Printf("api: session %s: memory tools unavailable: %v", sessionID, err)
	}

	// Wire context chips: directory, git branch, git diff.
	cm := prompt.NewChipManager()
	cm.Register(chips.NewDirectoryChip(sess.Folder))
	cm.Register(chips.NewGitBranchChip(sess.Folder))
	cm.Register(chips.NewGitDiffChip(sess.Folder))
	a.SetChipManager(cm)
	// Plugins: tools into this session's registry, slash commands, context
	// providers (after the chips) and event hooks.
	s.attachPlugins(a, registry, sessionID, cm.ContextProvider())

	// Wire the QuestionFunc so the agent can ask the user questions
	// via the TUI clarify dialog (§8.6).
	s.wireQuestionFunc(a, sessionID)
	s.wireApprovalFunc(a, sessionID)
	if runtime != nil && !registry.Has("ask_user") {
		err := registry.Register(tools.NewAskUserTool(func(ctx context.Context, prompt string, choices []string) (string, int, bool) {
			answer := a.AskQuestion(ctx, agent.Question{Prompt: prompt, Choices: choices})
			return answer.Text, answer.Index, answer.Cancel
		}))
		if err != nil {
			a.Shutdown()
			if runtime != nil && runtime.Cleanup != nil {
				runtime.Cleanup()
			}
			delete(s.sessionRuntimes, sessionID)
			return nil, err
		}
	}

	// Wire the learning store if configured (§6.5).
	if s.learningStore != nil {
		a.SetLearningStore(s.learningStore)
	}

	// The configured shared runtime owns this session's strategy and DAG store.
	a.SetCompactor(historyCompactor, useHistoryCompactor)

	// P0: input classifier — shell vs NL routing.
	a.SetInputClassifier(func(raw string) agent.InputKind {
		return agent.InputKind(input.Classify(raw))
	})

	// P1: events/sinks — completion event emitter.
	emit := events.NewEmitter(eventsinks.NewLogSink(log.Default()))
	// The tracker lets completion events carry the session's dollar cost now
	// that chat turns are recorded (turnCostLedger).
	a.SetCompletionEmitter(emit, s.costTracker)

	// P1: feature flags.
	if s.featureMgr != nil {
		a.SetFeatureManager(s.featureMgr)
	}

	// P2: speculative read cache.
	if s.readCache != nil {
		a.SetReadCache(s.readCache)
	}

	// P2: extensions manager.
	if runtime.ExtensionsManager != nil {
		a.SetExtensionsManager(wrapExtensions(runtime.ExtensionsManager))
	}

	// Wire sub-agent manager so the agent and TUI can track active sub-agents.
	if s.subagentManager != nil && (runtime == nil || runtime.SubagentManager == nil) {
		a.SetSubagentManager(s.subagentManager)
	}

	// Observe user.yaml reloads: model changes affect subsequent provider
	// requests; other settings are explicitly reported as requiring restart.
	// Mirrors the CLI path in cmd/overkill/run.go.
	if s.hotReloadBus != nil {
		homeDir, _ := config.ConfigDir()
		if homeDir != "" {
			userYAML := filepath.Join(homeDir, "user.yaml")
			reporter := hotreload.NewLogReporter(log.Printf, sessionID)
			unsubscribe, err := hotreload.WireAgent(context.Background(), s.hotReloadBus, a, userYAML, reporter)
			if err != nil {
				reporter.OnReload(nil, err)
			} else {
				if runtime == nil {
					runtime = &SessionRuntime{Tools: registry}
					if s.sessionRuntimes == nil {
						s.sessionRuntimes = make(map[string]*SessionRuntime)
					}
					s.sessionRuntimes[sessionID] = runtime
				}
				previous := runtime.Cleanup
				runtime.Cleanup = func() {
					unsubscribe()
					if previous != nil {
						previous()
					}
				}
			}
		}
	}

	// PCA-5: Hydrate the thinking level from persisted config so the
	// user's preference is active immediately on agent creation — not
	// just after they manually toggle in the current session.
	a.SetThinkingLevel(string(s.cfg.Thinking.Level))
	a.SetThinkingBudgetTokens(s.cfg.Thinking.BudgetTokens)

	// Honor the same explicit opt-in and private config-root path as CLI.
	if s.cfg.AutoMemory.Enabled {
		home, memErr := config.ConfigDir()
		var extractor *automemory.Extractor
		if memErr == nil {
			extractor, memErr = automemory.NewConfigured(home, sess.Folder, prov, model, s.cfg.AutoMemory)
		}
		if memErr != nil {
			a.Shutdown()
			if runtime != nil && runtime.Cleanup != nil {
				runtime.Cleanup()
			}
			delete(s.sessionRuntimes, sessionID)
			return nil, fmt.Errorf("api: automatic memory: %w", memErr)
		}
		a.SetAutoMemory(extractor)
	}

	// PCA-7: Prompt rewriter middleware ($4.10). When enabled the agent
	// pipes every user message through the rewriter — stripping
	// sycophancy, catching anti-patterns, and optionally expanding
	// ambiguous/complex prompts via LLM.
	if s.cfg.Rewriter.Enabled {
		rw := rewriter.NewConfiguredRewriter(prov, model, s.cfg.Rewriter)
		a.SetRewriter(rw)
	}

	s.attachExclusives(a, sessionID, sess.Folder, hookRegistry)
	if runtime != nil && runtime.ConfigureAgent != nil {
		runtime.ConfigureAgent(a, prov)
	}

	return a, nil
}

// createProviders instantiates providers from the config using the real
// providers.NewProvider factory.
func (s *Server) createProviders() map[string]providers.Provider {
	result := make(map[string]providers.Provider)
	for _, pc := range s.cfg.Providers {
		models := s.resolveProviderModels(pc)
		p, err := providers.NewProvider(providers.FactoryConfig{
			Name:    pc.Name,
			Type:    pc.Type,
			APIKey:  pc.APIKey,
			BaseURL: pc.BaseURL,
			Models:  models,
			Headers: pc.Headers,
		})
		if err != nil {
			continue
		}
		result[pc.Name] = p
	}
	return result
}

// wrapExtensions adapts *extensions.Manager to agent.ExtensionsManager.
func wrapExtensions(m *extensions.Manager) agent.ExtensionsManager {
	return &extensionsAdapter{mgr: m}
}

type extensionsAdapter struct {
	mgr *extensions.Manager
}

func (e *extensionsAdapter) ListEnabled() []agent.ExtensionMeta {
	if e.mgr == nil {
		return nil
	}
	exts, _ := e.mgr.List()
	out := make([]agent.ExtensionMeta, 0, len(exts))
	for _, ext := range exts {
		if ext.Enabled {
			out = append(out, agent.ExtensionMeta{
				ID:          ext.ID,
				Name:        ext.Name,
				Kind:        string(ext.Kind),
				Description: ext.Description,
			})
		}
	}
	return out
}

// handleThinkingSetLevel sets the extended thinking level for all active agents
// and persists the choice to config. Valid levels: off, minimal, low, medium, high, x-high.
func (s *Server) handleThinkingSetLevel(_ context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		Level string `json:"level"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	tl := config.ThinkingLevel(p.Level)
	if !tl.Valid() {
		return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("invalid thinking level: %q (use off|minimal|low|medium|high|x-high)", p.Level)}
	}

	// Persist to config.
	s.mu.Lock()
	s.cfg.Thinking.Level = tl
	s.mu.Unlock()

	cfgPath, err := config.ConfigPath()
	if err == nil {
		_ = s.cfg.Save(cfgPath)
	}

	// Apply to all active agents.
	s.mu.RLock()
	for _, a := range s.agents {
		a.SetThinkingLevel(p.Level)
	}
	s.mu.RUnlock()

	return map[string]string{"level": p.Level}, nil
}

// handleModeSet switches autonomy mode. Params: {"mode": "...", "session_id"?}.
// mode is one of supervised, safe, yolo, auto, plan, build. safe/yolo/auto/plan
// behave like the matching slash commands (plan is read-only); supervised
// clears interactive policy; build leaves plan mode and restores the
// configured security.autonomy_level. With session_id only that session
// changes (now, or when its agent loads); without it every live session
// changes and new sessions start in the mode. Returns the resulting
// ModeState fields plus session_id.
func (s *Server) handleModeSet(_ context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		Mode      string `json:"mode"`
		SessionID string `json:"session_id,omitempty"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if !validInteractiveMode(mode) {
		return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("mode must be one of %s", strings.Join(agent.InteractiveModes, ", "))}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	configured := s.cfg.Security.AutonomyLevel
	if configured == "readonly" && (mode == "yolo" || mode == "auto") {
		return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("configured read-only mode (security.autonomy_level=readonly) prevents switching to %s", mode)}
	}
	if p.SessionID != "" {
		if s.sessionModes == nil {
			s.sessionModes = make(map[string]string)
		}
		s.sessionModes[p.SessionID] = mode
		if a, ok := s.agents[p.SessionID]; ok {
			state, err := a.ApplyMode(mode)
			if err != nil {
				return nil, &RPCError{Code: InvalidParams, Message: err.Error()}
			}
			return modeResult(p.SessionID, state, true), nil
		}
		return modeResult(p.SessionID, agent.ModeStateFor(configured, mode), false), nil
	}

	// Global: every live session and the default for sessions loaded later.
	s.currentMode = mode
	s.sessionModes = nil
	for sid, a := range s.agents {
		if _, err := a.ApplyMode(mode); err != nil {
			log.Printf("api: mode.set %q for session %s: %v", mode, sid, err)
		}
	}
	return modeResult("", agent.ModeStateFor(configured, mode), false), nil
}

// handleModeGet reports a session's autonomy mode. Params: {"session_id"?}.
// For a loaded session the live agent answers; otherwise the result is the
// mode the session will start in (pending mode.set, else configuration).
func (s *Server) handleModeGet(_ context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		SessionID string `json:"session_id,omitempty"`
	}
	if len(params) > 0 {
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if p.SessionID != "" {
		if a, ok := s.agents[p.SessionID]; ok {
			return modeResult(p.SessionID, a.ModeState(), true), nil
		}
	}
	return modeResult(p.SessionID, agent.ModeStateFor(s.cfg.Security.AutonomyLevel, s.pendingModeLocked(p.SessionID)), false), nil
}

// pendingModeLocked returns the mode.set choice that applies to sessionID.
// Callers hold s.mu.
func (s *Server) pendingModeLocked(sessionID string) string {
	if mode, ok := s.sessionModes[sessionID]; ok && sessionID != "" {
		return mode
	}
	return s.currentMode
}

func validInteractiveMode(mode string) bool {
	for _, m := range agent.InteractiveModes {
		if m == mode {
			return true
		}
	}
	return false
}

func modeResult(sessionID string, state agent.ModeState, live bool) map[string]interface{} {
	return map[string]interface{}{
		"session_id":          sessionID,
		"mode":                state.Mode,
		"level":               state.Level,
		"planning":            state.Planning,
		"configured_level":    state.ConfiguredLevel,
		"configured_readonly": state.ConfiguredReadonly,
		"live":                live,
	}
}

// handleModelsSelect updates the agent's model for a given session.
// Called by the TUI model switcher (models.select).
func (s *Server) handleModelsSelect(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.Provider == "" && p.Model == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "provider or model is required"}
	}

	// Store model selection in config for persistence across sessions.
	s.mu.Lock()
	if p.Provider != "" {
		s.cfg.Agent.DefaultProvider = p.Provider
	}
	if p.Model != "" {
		s.cfg.Agent.DefaultModel = p.Model
	}
	s.mu.Unlock()

	// Persist to config file.
	cfgPath, err := config.ConfigPath()
	if err == nil {
		_ = s.cfg.Save(cfgPath)
	}

	return map[string]interface{}{
		"status":   "ok",
		"provider": s.cfg.Agent.DefaultProvider,
		"model":    s.cfg.Agent.DefaultModel,
	}, nil
}

// handleSessionLoad loads a session by ID and returns its info.
// Called by the TUI session manager when a user selects a session.
func (s *Server) handleSessionLoad(ctx context.Context, params []byte) (interface{}, *RPCError) {
	var p struct {
		ID string `json:"id"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "id is required"}
	}
	release, operationErr := s.beginSessionOperation(p.ID)
	if operationErr != nil {
		return nil, &RPCError{Code: InvalidRequest, Message: operationErr.Error()}
	}
	defer release()

	sess, err := s.sessionStore.Load(ctx, p.ID)
	if err != nil {
		return nil, &RPCError{Code: InternalError, Message: fmt.Sprintf("failed to load session: %v", err)}
	}
	if sess == nil {
		return nil, &RPCError{Code: InvalidParams, Message: "session not found"}
	}

	return &SessionInfo{
		ID:        sess.ID,
		Title:     sess.Title,
		Folder:    sess.Folder,
		CreatedAt: sess.CreatedAt,
		UpdatedAt: sess.UpdatedAt,
		Model:     sess.Model,
		Provider:  sess.Provider,
		Status:    sess.Status,
		ParentID:  sess.ParentID,
		Children:  sess.Children,
	}, nil
}

// handleAPIGoal returns goal data for the dashboard.
// GET /api/goal
func (s *Server) handleAPIGoal(w http.ResponseWriter, r *http.Request) { s.dashboardGoal(w, r) }

// handleAPIPlan returns plan data for the dashboard.
// GET /api/plan
func (s *Server) handleAPIPlan(w http.ResponseWriter, r *http.Request) { s.dashboardPlan(w, r) }
