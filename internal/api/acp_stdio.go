package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Sahaj-Tech-ltd/overkill/internal/acp/stdio"
	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/mcp"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

// StdioBackend adapts the server to the stdio Agent Client Protocol
// transport (`overkill acp stdio`). Sessions, agents, approvals, model and
// mode switches all go through the same code paths as the desktop and TUI
// clients; nothing here builds a second agent stack.
type StdioBackend struct {
	s *Server

	mu  sync.Mutex
	mcp map[string]*sessionMCP
}

type sessionMCP struct {
	manager *mcp.Manager
	cancel  context.CancelFunc
}

// StdioBackend returns the server's ACP stdio backend.
func (s *Server) StdioBackend() *StdioBackend {
	return &StdioBackend{s: s, mcp: make(map[string]*sessionMCP)}
}

var _ stdio.Backend = (*StdioBackend)(nil)

// Close stops client-supplied MCP servers.
func (b *StdioBackend) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, m := range b.mcp {
		m.cancel()
		m.manager.Stop()
		delete(b.mcp, id)
	}
}

func rpcToError(rpcErr *RPCError) error {
	if rpcErr == nil {
		return nil
	}
	return &stdio.RPCError{Code: rpcErr.Code, Message: rpcErr.Message}
}

// NewSession implements stdio.Backend.
func (b *StdioBackend) NewSession(ctx context.Context, cwd string) (string, error) {
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return "", &stdio.RPCError{Code: InvalidParams, Message: fmt.Sprintf("cwd %q is not an existing directory", cwd)}
	}
	sess := session.NewSession(filepath.Clean(cwd))
	b.s.mu.RLock()
	sess.Model, sess.Provider = b.s.cfg.Agent.DefaultModel, b.s.cfg.Agent.DefaultProvider
	b.s.mu.RUnlock()
	sess.Metadata["client"] = "acp-stdio"
	if err := b.s.sessionStore.Create(ctx, sess); err != nil {
		return "", fmt.Errorf("create session: %w", err)
	}
	return sess.ID, nil
}

func storedSession(sess *session.Session) stdio.StoredSession {
	return stdio.StoredSession{ID: sess.ID, Cwd: sess.Folder, Title: sess.Title, UpdatedAt: sess.UpdatedAt, Messages: sess.Messages}
}

func (b *StdioBackend) load(ctx context.Context, id string) (*session.Session, error) {
	if strings.TrimSpace(id) == "" || strings.ContainsAny(id, `/\`) {
		return nil, fmt.Errorf("%w: %q", stdio.ErrSessionNotFound, id)
	}
	sess, err := b.s.sessionStore.Load(ctx, id)
	if err != nil {
		if errors.Is(err, session.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", stdio.ErrSessionNotFound, id)
		}
		return nil, err
	}
	if sess == nil {
		return nil, fmt.Errorf("%w: %s", stdio.ErrSessionNotFound, id)
	}
	return sess, nil
}

// OpenSession implements stdio.Backend.
func (b *StdioBackend) OpenSession(ctx context.Context, id string) (stdio.StoredSession, error) {
	sess, err := b.load(ctx, id)
	if err != nil {
		return stdio.StoredSession{}, err
	}
	// A live agent may hold turns not yet visible in an older store copy.
	b.s.mu.RLock()
	a := b.s.agents[id]
	b.s.mu.RUnlock()
	out := storedSession(sess)
	if a != nil && !a.IsRunning() {
		out.Messages = a.History()
	}
	return out, nil
}

// ListSessions implements stdio.Backend.
func (b *StdioBackend) ListSessions(ctx context.Context, cwd string) ([]stdio.StoredSession, error) {
	opts := session.ListOptions{Limit: 1000}
	if cwd != "" {
		opts.Folder = filepath.Clean(cwd)
	}
	sessions, err := b.s.sessionStore.List(ctx, opts)
	if err != nil {
		return nil, err
	}
	out := make([]stdio.StoredSession, 0, len(sessions))
	for _, sess := range sessions {
		row := storedSession(sess)
		row.Messages = nil
		out = append(out, row)
	}
	return out, nil
}

// CloseSession implements stdio.Backend: the agent and its workspace
// runtime are released; the stored session stays.
func (b *StdioBackend) CloseSession(_ context.Context, id string) error {
	b.mu.Lock()
	if m := b.mcp[id]; m != nil {
		m.cancel()
		m.manager.Stop()
		delete(b.mcp, id)
	}
	b.mu.Unlock()
	b.s.mu.Lock()
	a, ok := b.s.agents[id]
	if ok && a.IsRunning() {
		b.s.mu.Unlock()
		return fmt.Errorf("%w: stop the running turn before closing the session", stdio.ErrBusy)
	}
	if ok {
		a.Shutdown()
		delete(b.s.agents, id)
	}
	runtime := b.s.sessionRuntimes[id]
	delete(b.s.sessionRuntimes, id)
	b.s.mu.Unlock()
	if runtime != nil && runtime.Cleanup != nil {
		runtime.Cleanup()
	}
	return nil
}

// modelRef joins provider and model into the ACP model ID.
func modelRef(provider, model string) string {
	if provider == "" {
		return model
	}
	return provider + "/" + model
}

// Settings implements stdio.Backend.
func (b *StdioBackend) Settings(ctx context.Context, id string) (stdio.Settings, error) {
	sess, err := b.load(ctx, id)
	if err != nil {
		return stdio.Settings{}, err
	}
	b.s.mu.RLock()
	defer b.s.mu.RUnlock()
	var st stdio.Settings
	provider, model := sess.Provider, sess.Model
	if provider == "" {
		provider = b.s.cfg.Agent.DefaultProvider
	}
	if model == "" {
		model = b.s.cfg.Agent.DefaultModel
	}
	a := b.s.agents[id]
	if a != nil {
		model = a.Model()
	}
	if model != "" {
		st.CurrentModel = modelRef(provider, model)
	}
	seen := map[string]bool{}
	for _, pc := range b.s.cfg.Providers {
		for _, m := range b.s.resolveProviderModels(pc) {
			ref := modelRef(pc.Name, m.ID)
			if seen[ref] {
				continue
			}
			seen[ref] = true
			name := m.Name
			if name == "" {
				name = m.ID
			}
			if len(b.s.cfg.Providers) > 1 {
				name += " (" + pc.Name + ")"
			}
			st.Models = append(st.Models, stdio.Model{ID: ref, Name: name})
		}
	}
	if st.CurrentModel != "" && !seen[st.CurrentModel] && len(st.Models) > 0 {
		st.Models = append([]stdio.Model{{ID: st.CurrentModel, Name: model}}, st.Models...)
	}
	var state agent.ModeState
	if a != nil {
		state = a.ModeState()
	} else {
		state = agent.ModeStateFor(b.s.cfg.Security.AutonomyLevel, b.s.pendingModeLocked(id))
	}
	st.CurrentMode = state.Level
	if state.Planning {
		st.CurrentMode = "plan"
	}
	return st, nil
}

// SetModel implements stdio.Backend through session.set_model.
func (b *StdioBackend) SetModel(ctx context.Context, id, modelID string) error {
	provider, model := "", strings.TrimSpace(modelID)
	if prefix, rest, ok := strings.Cut(model, "/"); ok {
		b.s.mu.RLock()
		for _, pc := range b.s.cfg.Providers {
			if pc.Name == prefix {
				provider, model = prefix, rest
				break
			}
		}
		b.s.mu.RUnlock()
	}
	// The client picks from the advertised list; a value outside it is a
	// client error rather than a free-form model name.
	if st, err := b.Settings(ctx, id); err != nil {
		return err
	} else if len(st.Models) > 0 {
		listed := false
		for _, m := range st.Models {
			listed = listed || m.ID == strings.TrimSpace(modelID)
		}
		if !listed {
			return &stdio.RPCError{Code: InvalidParams, Message: fmt.Sprintf("model %q is not one of the configured models", modelID)}
		}
	}
	params, _ := json.Marshal(map[string]string{"session_id": id, "provider": provider, "model": model})
	_, rpcErr := b.s.handleSessionSetModel(ctx, params)
	if rpcErr != nil && strings.Contains(rpcErr.Message, "session not found") {
		return fmt.Errorf("%w: %s", stdio.ErrSessionNotFound, id)
	}
	return rpcToError(rpcErr)
}

// SetMode implements stdio.Backend through mode.set.
func (b *StdioBackend) SetMode(ctx context.Context, id, mode string) (string, error) {
	if _, err := b.load(ctx, id); err != nil {
		return "", err
	}
	params, _ := json.Marshal(map[string]string{"session_id": id, "mode": mode})
	if _, rpcErr := b.s.handleModeSet(ctx, params); rpcErr != nil {
		return "", rpcToError(rpcErr)
	}
	st, err := b.Settings(ctx, id)
	if err != nil {
		return "", err
	}
	return st.CurrentMode, nil
}

// AttachMCP implements stdio.Backend: stdio MCP servers from the client run
// for the life of the session and their tools join its tool registry.
func (b *StdioBackend) AttachMCP(_ context.Context, id string, servers []stdio.MCPServer) error {
	var configured []config.MCPServer
	for _, server := range servers {
		if server.Type != "" && server.Type != "stdio" {
			log.Printf("acp stdio: session %s: MCP server %q uses unsupported transport %q; skipped", id, server.Name, server.Type)
			continue
		}
		if server.Command == "" || server.Name == "" {
			return &stdio.RPCError{Code: InvalidParams, Message: "MCP servers need a name and a command"}
		}
		env := make(map[string]string, len(server.Env))
		for _, v := range server.Env {
			env[v.Name] = v.Value
		}
		configured = append(configured, config.MCPServer{Name: server.Name, Command: server.Command, Args: server.Args, Env: env})
	}
	if len(configured) == 0 {
		return nil
	}
	manager := mcp.NewManager(config.MCPConfig{Servers: configured})
	ctx, cancel := context.WithCancel(context.Background())
	if err := manager.Start(ctx); err != nil {
		cancel()
		return fmt.Errorf("start MCP servers: %w", err)
	}
	b.mu.Lock()
	if old := b.mcp[id]; old != nil {
		old.cancel()
		old.manager.Stop()
	}
	b.mcp[id] = &sessionMCP{manager: manager, cancel: cancel}
	b.mu.Unlock()
	return nil
}

// registerMCPTools adds connected client MCP tools to the session's
// workspace registry. Only a per-session registry is used, so tools never
// leak into other sessions.
func (b *StdioBackend) registerMCPTools(id string) {
	b.mu.Lock()
	m := b.mcp[id]
	b.mu.Unlock()
	if m == nil {
		return
	}
	b.s.mu.RLock()
	runtime := b.s.sessionRuntimes[id]
	b.s.mu.RUnlock()
	if runtime == nil || runtime.Tools == nil {
		log.Printf("acp stdio: session %s: client MCP tools need a per-session tool registry; skipped", id)
		return
	}
	registry := runtime.Tools
	m.manager.RescanTools(registry.Has, func(adapter *mcp.ToolAdapter) error { return registry.Register(adapter) })
}

// providerProblem explains why no model provider can serve the session, or
// returns "" when one can.
func (b *StdioBackend) providerProblem(sess *session.Session) string {
	b.s.mu.RLock()
	defer b.s.mu.RUnlock()
	name := sess.Provider
	if name == "" {
		name = b.s.cfg.Agent.DefaultProvider
	}
	provMap := b.s.createProviders()
	if len(provMap) == 0 {
		if len(b.s.cfg.Providers) == 0 {
			return "no [[providers]] entry is configured"
		}
		return "none of the configured providers could be initialised (check their API keys)"
	}
	if name == "" {
		return "agent.default_provider is not set"
	}
	if _, ok := provMap[name]; !ok {
		return fmt.Sprintf("provider %q is not configured or has no API key", name)
	}
	return ""
}

// StartTurn implements stdio.Backend.
func (b *StdioBackend) StartTurn(ctx context.Context, id string, input stdio.TurnInput, hooks stdio.TurnHooks) (stdio.Turn, error) {
	sess, err := b.load(ctx, id)
	if err != nil {
		return stdio.Turn{}, err
	}
	if problem := b.providerProblem(sess); problem != "" {
		path, _ := config.ConfigPath()
		return stdio.Turn{}, fmt.Errorf("%w: %s. Add a provider to %s, for example:\n\n[agent]\ndefault_provider = \"anthropic\"\ndefault_model = \"claude-sonnet-4-5\"\n\n[[providers]]\nname = \"anthropic\"\ntype = \"anthropic\"\napi_key = \"env:ANTHROPIC_API_KEY\"\n\nor run `overkill setup`, then send the prompt again", stdio.ErrNoProvider, problem, path)
	}
	release, err := b.s.beginSessionOperation(id)
	if err != nil {
		return stdio.Turn{}, fmt.Errorf("%w: %v", stdio.ErrBusy, err)
	}
	turnCtx, stopTurn := b.s.bindSessionCancellation(ctx, id)
	a, rpcErr := b.s.getOrCreateAdmittedAgent(turnCtx, id)
	if rpcErr != nil {
		stopTurn()
		release()
		if strings.Contains(rpcErr.Message, "no providers configured") {
			return stdio.Turn{}, fmt.Errorf("%w: %s", stdio.ErrNoProvider, rpcErr.Message)
		}
		return stdio.Turn{}, rpcToError(rpcErr)
	}
	b.registerMCPTools(id)
	a.SetApprovalRequestFunc(hooks.Approve)
	if hooks.Ask != nil {
		a.SetQuestionFunc(hooks.Ask)
	}
	restore := func() {
		a.SetApprovalRequestFunc(nil)
		b.s.wireQuestionFunc(a, id)
	}
	a.DiscardSpeculation()
	b.s.observeTurnInput(id, input.Text)
	events, err := a.StreamWithAttachments(turnCtx, input.Text, input.Attachments)
	if err != nil {
		restore()
		stopTurn()
		release()
		return stdio.Turn{}, err
	}
	var once sync.Once
	finish := func() error {
		var persistErr error
		once.Do(func() {
			defer release()
			defer stopTurn()
			defer restore()
			persistErr = b.s.saveSessionState(context.WithoutCancel(ctx), id, a)
			b.s.mu.RLock()
			prov, mod := b.s.cfg.Agent.DefaultProvider, b.s.cfg.Agent.DefaultModel
			b.s.mu.RUnlock()
			b.s.recordCreditTurn(a, prov, mod)
			b.s.maybeAutoPush(id)
		})
		return persistErr
	}
	return stdio.Turn{Events: events, Finish: finish}, nil
}

// Plan implements stdio.Backend: the session plan's items, then open tasks.
func (b *StdioBackend) Plan(ctx context.Context, id string) []stdio.PlanEntry {
	var entries []stdio.PlanEntry
	if b.s.dashboardPlanReader != nil {
		if p, err := b.s.dashboardPlanReader(ctx, id); err == nil && p != nil {
			for _, item := range p.Items {
				status := "pending"
				if item.Done {
					status = "completed"
				}
				entries = append(entries, stdio.PlanEntry{Content: item.Text, Priority: "medium", Status: status})
			}
		}
	}
	if b.s.tasksStore != nil {
		if tasks, err := b.s.tasksStore.List(id); err == nil {
			for _, t := range tasks {
				var status string
				switch t.Status {
				case "open":
					status = "pending"
				case "in_progress":
					status = "in_progress"
				case "shipped":
					status = "completed"
				default:
					continue
				}
				entries = append(entries, stdio.PlanEntry{Content: t.Intent, Priority: "medium", Status: status})
			}
		}
	}
	return entries
}
