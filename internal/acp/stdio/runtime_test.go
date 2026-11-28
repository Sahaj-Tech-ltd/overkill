package stdio_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Sahaj-Tech-ltd/overkill/internal/acp/stdio"
	"github.com/Sahaj-Tech-ltd/overkill/internal/api"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// fixtureProvider is an OpenAI-compatible model endpoint. A user message
// containing RUN_TOOL gets an fs write tool call; SLOW streams one chunk and
// then holds the stream open until the request is cancelled; anything else
// gets a short text reply. After a tool result it replies "Tool finished.".
type fixtureProvider struct {
	*httptest.Server
	mu     sync.Mutex
	models []string
}

func newFixtureProvider(t *testing.T) *fixtureProvider {
	f := &fixtureProvider{}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fixtureProvider) lastModel() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.models) == 0 {
		return ""
	}
	return f.models[len(f.models)-1]
}

func sse(w io.Writer, payload any) {
	data, _ := json.Marshal(payload)
	fmt.Fprintf(w, "data: %s\n\n", data)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

func textDelta(text string, finish any) map[string]any {
	return map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": text}, "finish_reason": finish}}}
}

func (f *fixtureProvider) serve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
		Tools []any `json:"tools"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.models = append(f.models, body.Model)
	f.mu.Unlock()
	if !body.Stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	last := struct {
		Role    string
		Content string
	}{}
	if n := len(body.Messages); n > 0 {
		last.Role = body.Messages[n-1].Role
		last.Content = fmt.Sprint(body.Messages[n-1].Content)
	}
	done := func() {
		sse(w, map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5}})
		fmt.Fprint(w, "data: [DONE]\n\n")
	}
	switch {
	case last.Role == "tool":
		sse(w, textDelta("Tool finished.", "stop"))
	case last.Role == "user" && strings.Contains(last.Content, "RUN_TOOL") && len(body.Tools) > 0:
		args := `{"action":"write","path":"hello.txt","content":"hi from acp"}`
		sse(w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_write_1", "type": "function", "function": map[string]any{"name": "fs", "arguments": args}}}}, "finish_reason": "tool_calls"}}})
	case last.Role == "user" && strings.Contains(last.Content, "SLOW"):
		sse(w, textDelta("Working", nil))
		select {
		case <-r.Context().Done():
			return
		case <-time.After(30 * time.Second):
		}
		sse(w, textDelta(" too late", "stop"))
	default:
		sse(w, textDelta("Hello ", nil))
		sse(w, textDelta("from the fixture.", "stop"))
	}
	done()
}

type harness struct {
	t         *testing.T
	client    *testClient
	workspace string
	store     session.Store
	cfg       *config.Config
	server    *api.Server
	stop      func()
}

func testConfig(providerURL string) *config.Config {
	cfg := config.Default()
	cfg.DatabaseURL = ""
	cfg.Rewriter.Enabled = false
	cfg.Agent.MaxTurns = 6
	cfg.Agent.DefaultProvider, cfg.Agent.DefaultModel = "fixture", "gpt-4o-mini"
	if providerURL != "" {
		cfg.Providers = []config.ProviderConfig{{Name: "fixture", Type: "openai", APIKey: "test-only", BaseURL: providerURL, Models: []config.ModelConfig{
			{ID: "gpt-4o-mini", MaxTokens: 128000, MaxOutputTokens: 4096},
			{ID: "gpt-4o", MaxTokens: 128000, MaxOutputTokens: 4096},
		}}}
	} else {
		cfg.Providers = nil
	}
	return cfg
}

// startAgent runs a stdio Agent over in-memory pipes against a real
// api.Server, a file session store and the fixture provider.
func startAgent(t *testing.T, cfg *config.Config, store session.Store, workspace string) *harness {
	t.Helper()
	registry := tools.NewRegistry()
	require.NoError(t, registry.Register(tools.NewFSTool(workspace)))
	server := api.NewServer(api.ServerConfig{Config: cfg, SessionStore: store, Tools: registry})
	backend := server.StdioBackend()
	a := stdio.NewAgent(backend, stdio.Options{Name: "overkill", Version: "test", ConfigPath: "/test/config.toml", Logf: t.Logf})
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = a.Serve(ctx, inR, outW)
		_ = outW.Close()
	}()
	h := &harness{t: t, client: newTestClient(t, outR, inW), workspace: workspace, store: store, cfg: cfg, server: server}
	h.stop = func() {
		_ = inW.Close()
		select {
		case <-served:
		case <-time.After(30 * time.Second):
			t.Error("agent did not stop after stdin closed")
		}
		cancel()
		backend.Close()
		server.Close()
	}
	t.Cleanup(h.stop)
	return h
}

func setupEnv(t *testing.T) (workspace string, store session.Store) {
	t.Helper()
	t.Setenv("OVERKILL_HOME", t.TempDir())
	t.Setenv("OVERKILL_NO_HALLUSCAN", "1")
	t.Setenv("DATABASE_URL", "")
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	fs, err := session.NewFileStore(filepath.Join(t.TempDir(), "sessions"))
	require.NoError(t, err)
	return workspace, fs
}

func (h *harness) initialize(version int) map[string]any {
	var resp map[string]any
	h.client.mustCall("initialize", map[string]any{
		"protocolVersion":    version,
		"clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": false, "writeTextFile": false}, "terminal": false},
		"clientInfo":         map[string]any{"name": "test-client", "version": "1"},
	}, &resp)
	return resp
}

type setup struct {
	SessionID string `json:"sessionId"`
	Modes     struct {
		CurrentModeID  string `json:"currentModeId"`
		AvailableModes []struct {
			ID string `json:"id"`
		} `json:"availableModes"`
	} `json:"modes"`
	Models struct {
		CurrentModelID  string `json:"currentModelId"`
		AvailableModels []struct {
			ModelID string `json:"modelId"`
		} `json:"availableModels"`
	} `json:"models"`
	ConfigOptions []struct {
		ID           string `json:"id"`
		Category     string `json:"category"`
		CurrentValue string `json:"currentValue"`
	} `json:"configOptions"`
}

func (h *harness) newSession() setup {
	var s setup
	h.client.mustCall("session/new", map[string]any{"cwd": h.workspace, "mcpServers": []any{}}, &s)
	require.NotEmpty(h.t, s.SessionID)
	return s
}

func (h *harness) prompt(sessionID, text string) (string, []update) {
	h.t.Helper()
	var resp struct {
		StopReason string `json:"stopReason"`
	}
	h.client.mustCall("session/prompt", map[string]any{"sessionId": sessionID, "prompt": []any{map[string]any{"type": "text", "text": text}}}, &resp)
	return resp.StopReason, h.client.drainUpdates()
}

func TestInitializeNegotiatesV1(t *testing.T) {
	workspace, store := setupEnv(t)
	h := startAgent(t, testConfig(newFixtureProvider(t).URL), store, workspace)
	for _, offered := range []int{1, 2} {
		resp := h.initialize(offered)
		require.Equal(t, float64(1), resp["protocolVersion"], "offered %d", offered)
		_, isV2 := resp["info"]
		require.False(t, isV2, "a v1 response must not carry the v2 info key")
		caps := resp["agentCapabilities"].(map[string]any)
		require.Equal(t, true, caps["loadSession"])
		require.Equal(t, true, caps["promptCapabilities"].(map[string]any)["image"])
		require.Equal(t, []any{}, resp["authMethods"])
		require.Equal(t, "overkill", resp["agentInfo"].(map[string]any)["name"])
		require.Contains(t, caps["sessionCapabilities"].(map[string]any), "list")
	}
	// T3 Code's negotiating request carries v2 fields alongside v1 ones.
	var resp map[string]any
	h.client.mustCall("initialize", map[string]any{"protocolVersion": 2, "info": map[string]any{"name": "t3-code", "version": "x"}, "capabilities": map[string]any{}, "clientCapabilities": map[string]any{}}, &resp)
	require.Equal(t, float64(1), resp["protocolVersion"])
}

func TestNewSessionPromptStreams(t *testing.T) {
	workspace, store := setupEnv(t)
	h := startAgent(t, testConfig(newFixtureProvider(t).URL), store, workspace)
	h.initialize(1)
	s := h.newSession()
	require.Equal(t, "supervised", s.Modes.CurrentModeID)
	require.GreaterOrEqual(t, len(s.Modes.AvailableModes), 5)
	require.Equal(t, "fixture/gpt-4o-mini", s.Models.CurrentModelID)
	require.Len(t, s.Models.AvailableModels, 2)
	require.Len(t, s.ConfigOptions, 2)
	require.Equal(t, "mode", s.ConfigOptions[0].Category)
	require.Equal(t, "model", s.ConfigOptions[1].Category)
	h.client.waitUpdate(func(u update) bool { return u.Kind == "available_commands_update" })

	stop, updates := h.prompt(s.SessionID, "Say hello")
	require.Equal(t, "end_turn", stop)
	require.Equal(t, "Hello from the fixture.", agentText(updates))
	for _, u := range updates {
		require.Equal(t, s.SessionID, u.SessionID)
	}
	stored, err := store.Load(context.Background(), s.SessionID)
	require.NoError(t, err)
	require.Equal(t, workspace, stored.Folder)
	require.GreaterOrEqual(t, len(stored.Messages), 2)
}

func TestPromptToolCallPermissionAllow(t *testing.T) {
	workspace, store := setupEnv(t)
	h := startAgent(t, testConfig(newFixtureProvider(t).URL), store, workspace)
	h.initialize(1)
	s := h.newSession()
	h.client.setAnswer(selectOption("allow_once"))

	stop, updates := h.prompt(s.SessionID, "RUN_TOOL please")
	require.Equal(t, "end_turn", stop)
	perm := <-h.client.permits
	require.Equal(t, s.SessionID, perm.SessionID)
	require.Equal(t, "call_write_1", perm.ToolCall["toolCallId"])
	require.Equal(t, "edit", perm.ToolCall["kind"])
	var optionKinds []string
	for _, o := range perm.Options {
		optionKinds = append(optionKinds, o["kind"].(string))
	}
	require.ElementsMatch(t, []string{"allow_once", "allow_always", "reject_once", "reject_always"}, optionKinds)

	calls := findTool(updates, "tool_call")
	require.Len(t, calls, 1, "each tool call is announced once: %v", kinds(updates))
	require.Equal(t, "call_write_1", calls[0]["toolCallId"])
	require.Equal(t, "Write hello.txt", calls[0]["title"])
	require.Equal(t, filepath.Join(workspace, "hello.txt"), calls[0]["locations"].([]any)[0].(map[string]any)["path"])
	require.Equal(t, map[string]any{"action": "write", "path": "hello.txt", "content": "hi from acp"}, calls[0]["rawInput"])

	finals := findTool(updates, "tool_call_update")
	last := finals[len(finals)-1]
	require.Equal(t, "completed", last["status"], "%v", finals)
	diff := last["content"].([]any)[0].(map[string]any)
	require.Equal(t, "diff", diff["type"])
	require.Equal(t, "hi from acp", diff["newText"])
	require.Contains(t, agentText(updates), "Tool finished.")
	data, err := os.ReadFile(filepath.Join(workspace, "hello.txt"))
	require.NoError(t, err)
	require.Equal(t, "hi from acp", string(data))
}

func TestPromptToolCallPermissionReject(t *testing.T) {
	workspace, store := setupEnv(t)
	h := startAgent(t, testConfig(newFixtureProvider(t).URL), store, workspace)
	h.initialize(1)
	s := h.newSession()
	h.client.setAnswer(selectOption("reject_once"))

	stop, updates := h.prompt(s.SessionID, "RUN_TOOL please")
	require.Equal(t, "end_turn", stop)
	<-h.client.permits
	finals := findTool(updates, "tool_call_update")
	require.NotEmpty(t, finals)
	last := finals[len(finals)-1]
	require.Equal(t, "failed", last["status"])
	require.Contains(t, fmt.Sprint(last["content"]), "denied")
	_, err := os.Stat(filepath.Join(workspace, "hello.txt"))
	require.True(t, os.IsNotExist(err), "rejected write must not happen")

	// reject_always refuses the tool for the rest of the session without
	// asking again.
	h.client.setAnswer(selectOption("reject_always"))
	_, _ = h.prompt(s.SessionID, "RUN_TOOL again")
	<-h.client.permits
	stop, updates = h.prompt(s.SessionID, "RUN_TOOL third time")
	require.Equal(t, "end_turn", stop)
	select {
	case p := <-h.client.permits:
		t.Fatalf("tool rejected for the session was asked again: %v", p)
	default:
	}
	finals = findTool(updates, "tool_call_update")
	require.Equal(t, "failed", finals[len(finals)-1]["status"])
}

func TestCancelMidTurn(t *testing.T) {
	workspace, store := setupEnv(t)
	h := startAgent(t, testConfig(newFixtureProvider(t).URL), store, workspace)
	h.initialize(1)
	s := h.newSession()
	pending := h.client.start("session/prompt", map[string]any{"sessionId": s.SessionID, "prompt": []any{map[string]any{"type": "text", "text": "SLOW work"}}})
	h.client.waitUpdate(func(u update) bool { return u.Kind == "agent_message_chunk" && u.text() == "Working" })
	h.client.notify("session/cancel", map[string]any{"sessionId": s.SessionID})
	select {
	case f := <-pending:
		require.Nil(t, f.Error)
		var resp struct {
			StopReason string `json:"stopReason"`
		}
		require.NoError(t, json.Unmarshal(f.Result, &resp))
		require.Equal(t, "cancelled", resp.StopReason)
	case <-time.After(20 * time.Second):
		t.Fatal("cancelled prompt did not return")
	}
	// The session accepts the next prompt.
	stop, _ := h.prompt(s.SessionID, "Say hello")
	require.Equal(t, "end_turn", stop)
}

func TestLoadSessionReplaysHistory(t *testing.T) {
	workspace, store := setupEnv(t)
	provider := newFixtureProvider(t)
	h := startAgent(t, testConfig(provider.URL), store, workspace)
	h.initialize(1)
	s := h.newSession()
	h.client.setAnswer(selectOption("allow_once"))
	stop, _ := h.prompt(s.SessionID, "RUN_TOOL please")
	require.Equal(t, "end_turn", stop)
	h.stop()

	// A fresh process (new server, same store) replays the session.
	h2 := startAgent(t, testConfig(provider.URL), store, workspace)
	h2.initialize(1)
	var list struct {
		Sessions []struct {
			SessionID string `json:"sessionId"`
			Cwd       string `json:"cwd"`
			Title     string `json:"title"`
		} `json:"sessions"`
	}
	h2.client.mustCall("session/list", map[string]any{"cwd": workspace}, &list)
	require.Len(t, list.Sessions, 1)
	require.Equal(t, s.SessionID, list.Sessions[0].SessionID)
	require.NotEmpty(t, list.Sessions[0].Title)

	var loaded setup
	h2.client.mustCall("session/load", map[string]any{"sessionId": s.SessionID, "cwd": workspace, "mcpServers": []any{}}, &loaded)
	require.Equal(t, "supervised", loaded.Modes.CurrentModeID)
	replay := h2.client.drainUpdates()
	got := kinds(replay)
	require.Contains(t, got, "user_message_chunk")
	require.Contains(t, got, "tool_call")
	require.Contains(t, got, "tool_call_update")
	require.Contains(t, got, "agent_message_chunk")
	require.Equal(t, "RUN_TOOL please", replay[0].text())
	require.Contains(t, agentText(replay), "Tool finished.")

	var missing *rpcError
	_, missing = h2.client.call("session/load", map[string]any{"sessionId": "does-not-exist", "cwd": workspace, "mcpServers": []any{}})
	require.NotNil(t, missing)
	require.Equal(t, stdio.CodeResourceNotFound, missing.Code)

	stop, updates := h2.prompt(s.SessionID, "Say hello")
	require.Equal(t, "end_turn", stop)
	require.Equal(t, "Hello from the fixture.", agentText(updates))
}

func TestSetModelAndMode(t *testing.T) {
	workspace, store := setupEnv(t)
	provider := newFixtureProvider(t)
	h := startAgent(t, testConfig(provider.URL), store, workspace)
	h.initialize(1)
	s := h.newSession()

	h.client.mustCall("session/set_model", map[string]any{"sessionId": s.SessionID, "modelId": "fixture/gpt-4o"}, nil)
	stop, _ := h.prompt(s.SessionID, "Say hello")
	require.Equal(t, "end_turn", stop)
	require.Equal(t, "gpt-4o", provider.lastModel())
	stored, err := store.Load(context.Background(), s.SessionID)
	require.NoError(t, err)
	require.Equal(t, "gpt-4o", stored.Model)

	_, rpcErr := h.client.call("session/set_model", map[string]any{"sessionId": s.SessionID, "modelId": "fixture/no-such-model"})
	require.NotNil(t, rpcErr)

	h.client.mustCall("session/set_mode", map[string]any{"sessionId": s.SessionID, "modeId": "plan"}, nil)
	var cfgResp struct {
		ConfigOptions []struct {
			ID           string `json:"id"`
			CurrentValue string `json:"currentValue"`
		} `json:"configOptions"`
	}
	h.client.mustCall("session/set_config_option", map[string]any{"sessionId": s.SessionID, "configId": "model", "value": "fixture/gpt-4o-mini"}, &cfgResp)
	current := map[string]string{}
	for _, o := range cfgResp.ConfigOptions {
		current[o.ID] = o.CurrentValue
	}
	require.Equal(t, "plan", current["mode"])
	require.Equal(t, "fixture/gpt-4o-mini", current["model"])

	h.client.mustCall("session/set_config_option", map[string]any{"sessionId": s.SessionID, "configId": "mode", "value": "auto"}, &cfgResp)
	for _, o := range cfgResp.ConfigOptions {
		current[o.ID] = o.CurrentValue
	}
	require.Equal(t, "auto", current["mode"])

	// Auto mode runs the write without asking.
	stop, updates := h.prompt(s.SessionID, "RUN_TOOL please")
	require.Equal(t, "end_turn", stop)
	select {
	case p := <-h.client.permits:
		t.Fatalf("auto mode asked for permission: %v", p)
	default:
	}
	finals := findTool(updates, "tool_call_update")
	require.Equal(t, "completed", finals[len(finals)-1]["status"])

	_, rpcErr = h.client.call("session/set_mode", map[string]any{"sessionId": s.SessionID, "modeId": "bogus"})
	require.NotNil(t, rpcErr)
	require.Equal(t, stdio.CodeInvalidParams, rpcErr.Code)

	// A slash command that changes mode is reported to the client.
	stop, updates = h.prompt(s.SessionID, "/safe")
	require.Equal(t, "end_turn", stop)
	var modeUpdate map[string]any
	for _, u := range updates {
		if u.Kind == "current_mode_update" {
			modeUpdate = u.Raw
		}
	}
	require.NotNil(t, modeUpdate, "%v", kinds(updates))
	require.Equal(t, "safe", modeUpdate["currentModeId"])
}

func TestPromptWithoutProviderFailsClearly(t *testing.T) {
	workspace, store := setupEnv(t)
	h := startAgent(t, testConfig(""), store, workspace)
	resp := h.initialize(1)
	require.Equal(t, float64(1), resp["protocolVersion"])
	s := h.newSession()
	_, rpcErr := h.client.call("session/prompt", map[string]any{"sessionId": s.SessionID, "prompt": []any{map[string]any{"type": "text", "text": "hi"}}})
	require.NotNil(t, rpcErr)
	require.Contains(t, rpcErr.Message, "no model provider is configured")
	require.Contains(t, rpcErr.Message, "[[providers]]")
	require.Contains(t, string(rpcErr.Data), "no_provider_configured")
	// The agent keeps serving.
	h.initialize(1)
}

func TestProtocolErrors(t *testing.T) {
	workspace, store := setupEnv(t)
	h := startAgent(t, testConfig(newFixtureProvider(t).URL), store, workspace)
	h.initialize(1)
	_, rpcErr := h.client.call("session/new", map[string]any{"cwd": "relative/dir", "mcpServers": []any{}})
	require.NotNil(t, rpcErr)
	require.Equal(t, stdio.CodeInvalidParams, rpcErr.Code)
	_, rpcErr = h.client.call("session/prompt", map[string]any{"sessionId": "nope", "prompt": []any{map[string]any{"type": "text", "text": "x"}}})
	require.NotNil(t, rpcErr)
	require.Equal(t, stdio.CodeResourceNotFound, rpcErr.Code)
	_, rpcErr = h.client.call("unknown/method", map[string]any{})
	require.NotNil(t, rpcErr)
	require.Equal(t, stdio.CodeMethodNotFound, rpcErr.Code)
	s := h.newSession()
	_, rpcErr = h.client.call("session/prompt", map[string]any{"sessionId": s.SessionID, "prompt": []any{map[string]any{"type": "audio", "data": "aGk=", "mimeType": "audio/wav"}}})
	require.NotNil(t, rpcErr)
	require.Equal(t, stdio.CodeInvalidParams, rpcErr.Code)
	h.client.mustCall("session/close", map[string]any{"sessionId": s.SessionID}, nil)
}
