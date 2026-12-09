package stdio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// ErrNoProvider marks a turn that cannot start because no model provider is
// configured. Backends wrap it with a message saying how to configure one.
var ErrNoProvider = errors.New("no model provider is configured")

// ErrSessionNotFound marks an unknown session ID.
var ErrSessionNotFound = errors.New("session not found")

// ErrBusy marks a session that already has a turn or mutation in progress.
var ErrBusy = errors.New("session is busy")

// StoredSession is a persisted session as the backend reports it.
type StoredSession struct {
	ID        string
	Cwd       string
	Title     string
	UpdatedAt time.Time
	Messages  []providers.Message
}

// Model is one selectable model.
type Model struct {
	ID          string // value sent back in set_model / set_config_option
	Name        string
	Description string
}

// Settings is a session's model and mode state.
type Settings struct {
	Models       []Model
	CurrentModel string
	CurrentMode  string // an Overkill interactive mode or autonomy level
}

// TurnInput is one prompt converted for the agent.
type TurnInput struct {
	Text        string
	Attachments []providers.Attachment
}

// TurnHooks route a turn's interactive needs to the client.
type TurnHooks struct {
	// Approve answers tool approvals (session/request_permission).
	Approve agent.ApprovalRequestFunc
	// Ask answers the agent's multiple-choice questions (ask_user).
	Ask agent.QuestionFunc
}

// Turn is a running agent turn. Events closes when the turn ends; Finish
// must then be called exactly once to persist the session and release it.
type Turn struct {
	Events <-chan agent.StreamEvent
	Finish func() error
}

// Backend is the Overkill runtime behind the protocol. internal/api's Server
// implements it so ACP sessions use the same agent wiring as every other
// client.
type Backend interface {
	NewSession(ctx context.Context, cwd string) (string, error)
	// OpenSession returns a stored session (wrapping ErrSessionNotFound when
	// it does not exist).
	OpenSession(ctx context.Context, id string) (StoredSession, error)
	ListSessions(ctx context.Context, cwd string) ([]StoredSession, error)
	// CloseSession releases the session's in-memory agent.
	CloseSession(ctx context.Context, id string) error
	Settings(ctx context.Context, id string) (Settings, error)
	SetModel(ctx context.Context, id, modelID string) error
	// SetMode applies an Overkill interactive mode and returns the mode now
	// in force.
	SetMode(ctx context.Context, id, mode string) (string, error)
	// AttachMCP starts the client-supplied MCP servers for the session.
	AttachMCP(ctx context.Context, id string, servers []MCPServer) error
	// StartTurn admits and starts a turn whose approvals and questions go to
	// the client through hooks.
	StartTurn(ctx context.Context, id string, input TurnInput, hooks TurnHooks) (Turn, error)
	// Plan returns the session's plan and open tasks as ACP plan entries.
	Plan(ctx context.Context, id string) []PlanEntry
}

// modes lists the session modes offered to clients, in menu order. IDs are
// Overkill's own interactive modes (agent.ApplyMode).
var modes = []SessionMode{
	{ID: "supervised", Name: "Ask", Description: "Ask before edits, commands and other risky tools"},
	{ID: "safe", Name: "Safe", Description: "Ask before every tool call, including reads"},
	{ID: "plan", Name: "Plan", Description: "Read-only planning; no file changes or commands"},
	{ID: "yolo", Name: "YOLO", Description: "Run tools freely; ask only for dangerous shell commands"},
	{ID: "auto", Name: "Auto", Description: "Never ask; run every tool and self-check the result"},
}

// commands are the slash commands Overkill's agent understands in prompts.
var commands = []AvailableCommand{
	{Name: "plan", Description: "Switch to read-only plan mode"},
	{Name: "build", Description: "Leave plan mode and execute the current plan", Input: &AvailableCommandInput{Hint: "optional plan file"}},
	{Name: "safe", Description: "Ask before every tool call"},
	{Name: "yolo", Description: "Ask only for dangerous shell commands"},
	{Name: "auto", Description: "Run without asking and self-evaluate"},
	{Name: "think", Description: "Process a multi-item request one item at a time"},
	{Name: "compact", Description: "Compact the conversation context"},
}

// Options configures an Agent.
type Options struct {
	Name    string
	Version string
	// ConfigPath is named in the error returned when no provider is set up.
	ConfigPath string
	// Logf receives diagnostics (never stdout).
	Logf func(format string, args ...any)
}

// Agent serves the agent side of ACP over a Conn.
type Agent struct {
	backend Backend
	opts    Options
	conn    *Conn

	mu       sync.Mutex
	sessions map[string]*sessionState
	client   ClientCapabilities
}

type sessionState struct {
	id  string
	cwd string

	mu       sync.Mutex
	cancel   context.CancelFunc // non-nil while a prompt runs
	denied   map[string]bool    // tools rejected for the rest of the session
	plan     []PlanEntry
	planSent bool
}

// NewAgent builds a protocol agent over backend.
func NewAgent(backend Backend, opts Options) *Agent {
	if opts.Name == "" {
		opts.Name = "overkill"
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	return &Agent{backend: backend, opts: opts, sessions: make(map[string]*sessionState)}
}

// Serve runs the protocol over in/out until in ends or ctx is cancelled.
func (a *Agent) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	a.conn = NewConn(in, out, a, a.opts.Logf)
	err := a.conn.Serve(ctx)
	a.mu.Lock()
	for _, s := range a.sessions {
		s.mu.Lock()
		if s.cancel != nil {
			s.cancel()
		}
		s.mu.Unlock()
	}
	a.mu.Unlock()
	return err
}

func decode(params json.RawMessage, v any) *RPCError {
	if len(params) == 0 || string(params) == "null" {
		params = json.RawMessage("{}")
	}
	if err := json.Unmarshal(params, v); err != nil {
		return &RPCError{Code: CodeInvalidParams, Message: "invalid params: " + err.Error()}
	}
	return nil
}

func backendError(err error) *RPCError {
	switch {
	case errors.Is(err, ErrSessionNotFound):
		return &RPCError{Code: CodeResourceNotFound, Message: err.Error()}
	case errors.Is(err, ErrBusy):
		return &RPCError{Code: CodeInvalidRequest, Message: err.Error()}
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	return &RPCError{Code: CodeInternalError, Message: err.Error()}
}

// HandleNotification implements Handler.
func (a *Agent) HandleNotification(_ context.Context, method string, params json.RawMessage) {
	switch method {
	case "session/cancel":
		var p SessionRef
		if decode(params, &p) != nil {
			return
		}
		if s := a.session(p.SessionID); s != nil {
			s.mu.Lock()
			if s.cancel != nil {
				s.cancel()
			}
			s.mu.Unlock()
		}
	default:
		a.opts.Logf("acp stdio: ignoring notification %s", method)
	}
}

// HandleRequest implements Handler.
func (a *Agent) HandleRequest(ctx context.Context, method string, params json.RawMessage) (any, *RPCError, func()) {
	switch method {
	case "initialize":
		r, err := a.initialize(params)
		return r, err, nil
	case "authenticate":
		return map[string]any{}, nil, nil
	case "session/new":
		return a.newSession(ctx, params)
	case "session/load":
		return a.loadSession(ctx, params, true)
	case "session/resume":
		return a.loadSession(ctx, params, false)
	case "session/list":
		r, err := a.listSessions(ctx, params)
		return r, err, nil
	case "session/close":
		r, err := a.closeSession(ctx, params)
		return r, err, nil
	case "session/prompt":
		return a.prompt(ctx, params)
	case "session/set_mode":
		return a.setMode(ctx, params)
	case "session/set_model":
		r, err := a.setModel(ctx, params)
		return r, err, nil
	case "session/set_config_option":
		r, err := a.setConfigOption(ctx, params)
		return r, err, nil
	}
	return nil, &RPCError{Code: CodeMethodNotFound, Message: "method not found: " + method}, nil
}

func (a *Agent) initialize(params json.RawMessage) (any, *RPCError) {
	var p InitializeRequest
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.client = p.ClientCapabilities
	a.mu.Unlock()
	empty := &struct{}{}
	return InitializeResponse{
		// The agent answers with the version it speaks; clients offering a
		// newer one (T3 Code offers 2) accept a v1 response.
		ProtocolVersion: ProtocolVersion,
		AgentCapabilities: AgentCapabilities{
			LoadSession:         true,
			PromptCapabilities:  PromptCapabilities{Image: true, EmbeddedContext: true},
			MCPCapabilities:     MCPCapabilities{},
			SessionCapabilities: SessionCapabilities{List: empty, Resume: empty, Close: empty},
		},
		AuthMethods: []any{},
		AgentInfo:   Implementation{Name: a.opts.Name, Title: "Overkill", Version: a.opts.Version},
	}, nil
}

func (a *Agent) session(id string) *sessionState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[id]
}

func (a *Agent) register(id, cwd string) *sessionState {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s, ok := a.sessions[id]; ok {
		s.cwd = cwd
		return s
	}
	s := &sessionState{id: id, cwd: cwd, denied: make(map[string]bool)}
	a.sessions[id] = s
	return s
}

func checkCwd(cwd string) *RPCError {
	if strings.TrimSpace(cwd) == "" || !filepath.IsAbs(cwd) {
		return &RPCError{Code: CodeInvalidParams, Message: "cwd must be an absolute path"}
	}
	return nil
}

func (a *Agent) newSession(ctx context.Context, params json.RawMessage) (any, *RPCError, func()) {
	var p NewSessionRequest
	if err := decode(params, &p); err != nil {
		return nil, err, nil
	}
	if err := checkCwd(p.Cwd); err != nil {
		return nil, err, nil
	}
	id, err := a.backend.NewSession(ctx, p.Cwd)
	if err != nil {
		return nil, backendError(err), nil
	}
	s := a.register(id, p.Cwd)
	if len(p.MCPServers) > 0 {
		if err := a.backend.AttachMCP(ctx, id, p.MCPServers); err != nil {
			return nil, backendError(err), nil
		}
	}
	setup, rpcErr := a.setup(ctx, id)
	if rpcErr != nil {
		return nil, rpcErr, nil
	}
	setup.SessionID = id
	return setup, nil, func() { a.announce(ctx, s) }
}

func (a *Agent) loadSession(ctx context.Context, params json.RawMessage, replay bool) (any, *RPCError, func()) {
	var p LoadSessionRequest
	if err := decode(params, &p); err != nil {
		return nil, err, nil
	}
	if p.SessionID == "" {
		return nil, &RPCError{Code: CodeInvalidParams, Message: "sessionId is required"}, nil
	}
	stored, err := a.backend.OpenSession(ctx, p.SessionID)
	if err != nil {
		return nil, backendError(err), nil
	}
	cwd := p.Cwd
	if cwd == "" {
		cwd = stored.Cwd
	}
	if err := checkCwd(cwd); err != nil {
		return nil, err, nil
	}
	s := a.register(stored.ID, cwd)
	if len(p.MCPServers) > 0 {
		if err := a.backend.AttachMCP(ctx, stored.ID, p.MCPServers); err != nil {
			return nil, backendError(err), nil
		}
	}
	if replay {
		// History is streamed before the response, as session/load requires.
		for _, update := range replayHistory(stored.Cwd, stored.Messages) {
			a.notify(s.id, update)
		}
	}
	setup, rpcErr := a.setup(ctx, stored.ID)
	if rpcErr != nil {
		return nil, rpcErr, nil
	}
	return setup, nil, func() { a.announce(ctx, s) }
}

// announce sends the post-setup notifications: slash commands and the plan.
func (a *Agent) announce(ctx context.Context, s *sessionState) {
	a.notify(s.id, SessionUpdate{SessionUpdate: "available_commands_update", AvailableCommands: commands})
	a.sendPlan(ctx, s, false)
}

func modeList(current string) []SessionMode {
	out := append([]SessionMode(nil), modes...)
	for _, m := range out {
		if m.ID == current {
			return out
		}
	}
	if current != "" {
		// A configured level outside the menu (full, readonly) stays visible.
		out = append(out, SessionMode{ID: current, Name: strings.ToUpper(current[:1]) + current[1:], Description: "Configured autonomy level"})
	}
	return out
}

func configOptions(st Settings) []ConfigOption {
	modeOpt := ConfigOption{ID: "mode", Name: "Mode", Category: "mode", Type: "select", CurrentValue: st.CurrentMode}
	for _, m := range modeList(st.CurrentMode) {
		modeOpt.Options = append(modeOpt.Options, ConfigSelectOption{Value: m.ID, Name: m.Name, Description: m.Description})
	}
	out := []ConfigOption{modeOpt}
	if len(st.Models) > 0 {
		modelOpt := ConfigOption{ID: "model", Name: "Model", Category: "model", Type: "select", CurrentValue: st.CurrentModel}
		for _, m := range st.Models {
			modelOpt.Options = append(modelOpt.Options, ConfigSelectOption{Value: m.ID, Name: m.Name, Description: m.Description})
		}
		out = append(out, modelOpt)
	}
	return out
}

func (a *Agent) setup(ctx context.Context, id string) (SessionSetup, *RPCError) {
	st, err := a.backend.Settings(ctx, id)
	if err != nil {
		return SessionSetup{}, backendError(err)
	}
	setup := SessionSetup{
		Modes:         &SessionModeState{CurrentModeID: st.CurrentMode, AvailableModes: modeList(st.CurrentMode)},
		ConfigOptions: configOptions(st),
	}
	if len(st.Models) > 0 {
		models := &SessionModelState{CurrentModelID: st.CurrentModel}
		for _, m := range st.Models {
			models.AvailableModels = append(models.AvailableModels, ModelInfo{ModelID: m.ID, Name: m.Name, Description: m.Description})
		}
		setup.Models = models
	}
	return setup, nil
}

func (a *Agent) listSessions(ctx context.Context, params json.RawMessage) (any, *RPCError) {
	var p ListSessionsRequest
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	stored, err := a.backend.ListSessions(ctx, p.Cwd)
	if err != nil {
		return nil, backendError(err)
	}
	const page = 100
	start := 0
	if p.Cursor != "" {
		n, convErr := strconv.Atoi(p.Cursor)
		if convErr != nil || n < 0 {
			return nil, &RPCError{Code: CodeInvalidParams, Message: "invalid cursor"}
		}
		start = n
	}
	resp := ListSessionsResponse{Sessions: []SessionInfo{}}
	for i := start; i < len(stored) && i < start+page; i++ {
		info := SessionInfo{SessionID: stored[i].ID, Cwd: stored[i].Cwd, Title: stored[i].Title}
		if !stored[i].UpdatedAt.IsZero() {
			info.UpdatedAt = stored[i].UpdatedAt.UTC().Format(time.RFC3339)
		}
		resp.Sessions = append(resp.Sessions, info)
	}
	if start+page < len(stored) {
		resp.NextCursor = strconv.Itoa(start + page)
	}
	return resp, nil
}

func (a *Agent) closeSession(ctx context.Context, params json.RawMessage) (any, *RPCError) {
	var p SessionRef
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	a.mu.Lock()
	s := a.sessions[p.SessionID]
	delete(a.sessions, p.SessionID)
	a.mu.Unlock()
	if s != nil {
		s.mu.Lock()
		if s.cancel != nil {
			s.cancel()
		}
		s.mu.Unlock()
	}
	if err := a.backend.CloseSession(ctx, p.SessionID); err != nil {
		return nil, backendError(err)
	}
	return map[string]any{}, nil
}

// knownSession returns the session's state, registering a stored session the
// client names without loading it first (a client resuming across restarts).
func (a *Agent) knownSession(ctx context.Context, id string) (*sessionState, *RPCError) {
	if id == "" {
		return nil, &RPCError{Code: CodeInvalidParams, Message: "sessionId is required"}
	}
	if s := a.session(id); s != nil {
		return s, nil
	}
	stored, err := a.backend.OpenSession(ctx, id)
	if err != nil {
		return nil, backendError(err)
	}
	return a.register(stored.ID, stored.Cwd), nil
}

func (a *Agent) setMode(ctx context.Context, params json.RawMessage) (any, *RPCError, func()) {
	var p SetModeRequest
	if err := decode(params, &p); err != nil {
		return nil, err, nil
	}
	s, rpcErr := a.knownSession(ctx, p.SessionID)
	if rpcErr != nil {
		return nil, rpcErr, nil
	}
	if _, err := a.applyMode(ctx, s, p.ModeID); err != nil {
		return nil, err, nil
	}
	return map[string]any{}, nil, nil
}

func (a *Agent) applyMode(ctx context.Context, s *sessionState, mode string) (string, *RPCError) {
	valid := false
	for _, m := range modes {
		valid = valid || m.ID == mode
	}
	if !valid {
		return "", &RPCError{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown mode %q", mode)}
	}
	current, err := a.backend.SetMode(ctx, s.id, mode)
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) {
			return "", rpcErr
		}
		return "", &RPCError{Code: CodeInvalidParams, Message: err.Error()}
	}
	return current, nil
}

func (a *Agent) setModel(ctx context.Context, params json.RawMessage) (any, *RPCError) {
	var p SetModelRequest
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	s, rpcErr := a.knownSession(ctx, p.SessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if strings.TrimSpace(p.ModelID) == "" {
		return nil, &RPCError{Code: CodeInvalidParams, Message: "modelId is required"}
	}
	if err := a.backend.SetModel(ctx, s.id, p.ModelID); err != nil {
		return nil, backendError(err)
	}
	return map[string]any{}, nil
}

func (a *Agent) setConfigOption(ctx context.Context, params json.RawMessage) (any, *RPCError) {
	var p SetConfigOptionRequest
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	s, rpcErr := a.knownSession(ctx, p.SessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	var value string
	if err := json.Unmarshal(p.Value, &value); err != nil {
		return nil, &RPCError{Code: CodeInvalidParams, Message: "value must be a string"}
	}
	switch p.ConfigID {
	case "mode":
		if _, err := a.applyMode(ctx, s, value); err != nil {
			return nil, err
		}
	case "model":
		if err := a.backend.SetModel(ctx, s.id, value); err != nil {
			return nil, backendError(err)
		}
	default:
		return nil, &RPCError{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown config option %q", p.ConfigID)}
	}
	st, err := a.backend.Settings(ctx, s.id)
	if err != nil {
		return nil, backendError(err)
	}
	return SetConfigOptionResponse{ConfigOptions: configOptions(st)}, nil
}

func (a *Agent) notify(sessionID string, update SessionUpdate) {
	if a.conn == nil {
		return
	}
	if err := a.conn.Notify("session/update", SessionNotification{SessionID: sessionID, Update: update}); err != nil {
		a.opts.Logf("acp stdio: session/update: %v", err)
	}
}

// sendPlan emits the session plan when it changed (or always when force and
// it is non-empty).
func (a *Agent) sendPlan(ctx context.Context, s *sessionState, force bool) {
	entries := a.backend.Plan(ctx, s.id)
	s.mu.Lock()
	changed := !reflect.DeepEqual(entries, s.plan) || (force && len(entries) > 0)
	if !s.planSent && len(entries) == 0 {
		changed = false
	}
	if changed {
		s.plan, s.planSent = entries, true
	}
	s.mu.Unlock()
	if changed {
		a.notify(s.id, SessionUpdate{SessionUpdate: "plan", Entries: entries})
	}
}
