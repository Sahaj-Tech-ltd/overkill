package pluginhost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plugin"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

const hostFixtureEnv = "OVERKILL_PLUGINHOST_FIXTURE"

// TestHostPluginFixture is the plugin process the host test launches.
func TestHostPluginFixture(t *testing.T) {
	if os.Getenv(hostFixtureEnv) == "" {
		t.Skip("plugin process fixture")
	}
	conn := plugin.NewConn(os.Stdout, os.Stdin)
	conn.Handle("plugin.initialize", func(context.Context, json.RawMessage) (any, error) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = conn.Call(ctx, "host.register_tool", plugin.ToolDecl{Name: "shout", Description: "Upper-case text"})
			_, _ = conn.Call(ctx, "host.register_command", plugin.CommandDecl{ID: "ping", Title: "Ping"})
			_, _ = conn.Call(ctx, "host.context_provider", map[string]any{})
		}()
		return map[string]any{"name": "hostfx", "version": "0.1.0", "manifest": plugin.Manifest{Name: "hostfx", Version: "0.1.0"}}, nil
	})
	conn.Handle("tool.call", func(_ context.Context, p json.RawMessage) (any, error) {
		var in struct {
			Args struct {
				Text string `json:"text"`
			} `json:"args"`
		}
		_ = json.Unmarshal(p, &in)
		return map[string]string{"text": strings.ToUpper(in.Args.Text)}, nil
	})
	conn.Handle("command.invoke", func(context.Context, json.RawMessage) (any, error) {
		return "pong", nil
	})
	conn.Handle("context.provide", func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"snippets": []plugin.ContextSnippet{{Title: "fixture", Content: "HOST_FIXTURE_CONTEXT"}}}, nil
	})
	conn.Handle("event.fire", func(context.Context, json.RawMessage) (any, error) { return nil, nil })
	conn.Handle("plugin.shutdown", func(context.Context, json.RawMessage) (any, error) {
		go func() { time.Sleep(50 * time.Millisecond); os.Exit(0) }()
		return map[string]bool{"ok": true}, nil
	})
	_ = conn.Serve(context.Background())
	os.Exit(0)
}

func installHostFixture(t *testing.T, root string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "hostfx")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	entry := "fixture"
	if runtime.GOOS == "windows" {
		entry += ".exe"
	}
	if err := os.Link(exe, filepath.Join(dir, entry)); err != nil {
		src, err := os.Open(exe)
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.OpenFile(filepath.Join(dir, entry), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(dst, src)
		src.Close()
		if cerr := dst.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	manifest := fmt.Sprintf("name = \"hostfx\"\nversion = \"0.1.0\"\nentry = %q\nargs = [\"-test.run=^TestHostPluginFixture$\"]\n\n[env]\n%s = \"1\"\n", entry, hostFixtureEnv)
	if err := os.WriteFile(filepath.Join(dir, "plugin.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHostLoadsPluginToolsCommandsAndContext(t *testing.T) {
	root := t.TempDir()
	installHostFixture(t, root)
	cfg := config.Default()
	cfg.Plugins.Dir = root
	host := New(cfg)
	if host == nil {
		t.Fatal("plugins are on by default; New returned nil")
	}
	reg := tools.NewRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := host.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer host.Stop()
	host.Attach(reg)
	late := tools.NewRegistry()
	host.SetRegistries(func() []*tools.Registry { return []*tools.Registry{late} })
	host.WaitReady(ctx)

	deadline := time.Now().Add(20 * time.Second)
	// The plugin's context contribution can land after its tools and commands,
	// so make the readiness wait cover it too.
	provider := host.ContextProvider(func(context.Context, string) string { return "BASE" })
	ready := func() bool {
		return reg.Has("plugin:hostfx:shout") && late.Has("plugin:hostfx:shout") &&
			len(host.SlashCommands()) == 1 && strings.Contains(provider(ctx, "s1"), "HOST_FIXTURE_CONTEXT")
	}
	for time.Now().Before(deadline) && !ready() {
		time.Sleep(20 * time.Millisecond)
	}
	if !reg.Has("plugin:hostfx:shout") || !late.Has("plugin:hostfx:shout") {
		t.Fatalf("plugin tool not synced into registries; status %+v", host.Status())
	}
	tool, err := reg.Get("plugin:hostfx:shout")
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Execute(ctx, json.RawMessage(`{"text":"hi"}`))
	if err != nil || !strings.Contains(string(out), "HI") {
		t.Fatalf("Execute = %s, %v", out, err)
	}
	cmds := host.SlashCommands()
	if len(cmds) != 1 || cmds[0].Name != "ping" {
		t.Fatalf("commands = %+v", cmds)
	}
	got := provider(ctx, "s1")
	if !strings.HasPrefix(got, "BASE") || !strings.Contains(got, "HOST_FIXTURE_CONTEXT") {
		t.Fatalf("context = %q", got)
	}

	// Switching the plugin off makes its tool unavailable in the registry.
	if err := host.SetEnabled("hostfx", false); err != nil {
		t.Fatal(err)
	}
	for _, name := range reg.List() {
		if name == "plugin:hostfx:shout" {
			t.Fatal("disabled plugin tool still offered to the model")
		}
	}
}

func TestHostDisabledAndNilSafe(t *testing.T) {
	cfg := config.Default()
	off := false
	cfg.Plugins.Enabled = &off
	if New(cfg) != nil {
		t.Fatal("plugins.enabled = false must not build a host")
	}
	var h *Host
	h.Attach(tools.NewRegistry())
	h.Stop()
	if h.Status() != nil || h.SlashCommands() != nil || h.Root() != "" {
		t.Fatal("nil host should report nothing")
	}
	if err := h.SetEnabled("x", true); err == nil {
		t.Fatal("nil host toggle should explain plugins are off")
	}
	base := func(context.Context, string) string { return "B" }
	if got := h.ContextProvider(base)(context.Background(), ""); got != "B" {
		t.Fatalf("nil host provider = %q", got)
	}
}

func TestSecretConfigKey(t *testing.T) {
	for _, key := range []string{"providers", "providers.0.api_key", "database_url", "ouroboros.api_key", "mcp.servers.0.env.FOO", "mcp.servers.0.headers.X", "sync.token", "gateway.slack.bot_token", "a.client_secret", "x.password", "x.oauth"} {
		if !SecretConfigKey(key) {
			t.Errorf("%q should be secret", key)
		}
	}
	for _, key := range []string{"session.max_sessions", "agent.default_model", "plugins.dir"} {
		if SecretConfigKey(key) {
			t.Errorf("%q should be readable", key)
		}
	}
}

func TestConfigValueReturnsOnlyPlainValues(t *testing.T) {
	cfg := config.Default()
	cfg.Session.MaxSessions = 7
	cfg.Agent.DefaultModel = "m1"
	cfg.MCP.Servers = []config.MCPServer{{Name: "srv", Command: "x", Env: map[string]string{"TOKEN_VALUE": "hidden"}}}
	h := &Host{full: cfg}
	if v, ok := h.ConfigValue("session.max_sessions"); !ok || v != 7 {
		t.Fatalf("max_sessions = %v %v", v, ok)
	}
	if v, ok := h.ConfigValue("agent.default_model"); !ok || v != "m1" {
		t.Fatalf("default_model = %v %v", v, ok)
	}
	if v, ok := h.ConfigValue("mcp.servers.0.name"); !ok || v != "srv" {
		t.Fatalf("mcp name = %v %v", v, ok)
	}
	for _, key := range []string{"mcp.servers.0", "mcp", "session", "mcp.servers.0.env.TOKEN_VALUE", "does.not.exist"} {
		if v, ok := h.ConfigValue(key); ok {
			t.Errorf("%q returned %v", key, v)
		}
	}
}

func TestHostForwardsAgentEventsOffTheAgentGoroutine(t *testing.T) {
	cfg := config.Default()
	cfg.Plugins.Dir = t.TempDir()
	host := New(cfg)
	type fired struct {
		name    string
		payload map[string]any
	}
	got := make(chan fired, 16)
	release := make(chan struct{})
	host.fire = func(name string, payload any) {
		<-release // a plugin that is not reading its stdin
		got <- fired{name, payload.(map[string]any)}
	}
	if err := host.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer host.Stop()

	done := make(chan struct{})
	go func() {
		host.forward("compact", map[string]any{"tokens_before": 10, "tokens_after": 4})
		host.forward("error", map[string]any{"error": "boom"})
		host.forward("pre_compact_done", map[string]any{})     // not a compaction event
		host.forward("tool_call", map[string]any{"tool": "x"}) // tool hook
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("forward blocked the agent while the plugin was not reading")
	}
	close(release)
	want := []string{plugin.EventCompact, plugin.EventError, plugin.EventToolCall}
	for i, name := range want {
		select {
		case ev := <-got:
			if ev.name != name {
				t.Fatalf("event %d = %s, want %s", i, ev.name, name)
			}
			if name == plugin.EventCompact && ev.payload["tokens_after"] != 4 {
				t.Fatalf("compact payload = %+v", ev.payload)
			}
			if name == plugin.EventError && ev.payload["kind"] != "error" {
				t.Fatalf("error payload = %+v", ev.payload)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("event %s never delivered", name)
		}
	}
	select {
	case ev := <-got:
		t.Fatalf("unexpected extra event %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestHostRescanLoadsPluginInstalledAfterStart(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.Plugins.Dir = root
	host := New(cfg)
	if launched, err := host.Rescan(); err != nil || len(launched) != 0 {
		t.Fatalf("rescan before Start = %v, %v; want nothing", launched, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := host.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer host.Stop()
	reg := tools.NewRegistry()
	host.Attach(reg)
	if len(host.Status()) != 0 {
		t.Fatalf("status before install = %+v", host.Status())
	}

	installHostFixture(t, root)
	launched, err := host.Rescan()
	if err != nil || len(launched) != 1 || launched[0] != "hostfx" {
		t.Fatalf("rescan = %v, %v; want [hostfx]", launched, err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) && !reg.Has("plugin:hostfx:shout") {
		time.Sleep(20 * time.Millisecond)
	}
	if !reg.Has("plugin:hostfx:shout") {
		t.Fatalf("plugin installed after start never loaded; status %+v", host.Status())
	}
	if again, _ := host.Rescan(); len(again) != 0 {
		t.Fatalf("second rescan relaunched %v", again)
	}
}
