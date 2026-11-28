package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const fixtureEnv = "OVERKILL_PLUGIN_PROCESS_FIXTURE"

// TestPluginProcessFixture is the plugin process the manager tests launch:
// the test binary re-run with fixtureEnv set. It speaks the plugin protocol
// on stdin/stdout. OVERKILL_PLUGIN_PROCESS_FIXTURE=crash exits at once.
func TestPluginProcessFixture(t *testing.T) {
	mode := os.Getenv(fixtureEnv)
	if mode == "" {
		t.Skip("plugin process fixture")
	}
	if mode == "crash" {
		os.Exit(3)
	}
	manifest := Manifest{Name: "fx", Version: "1.2.3", Description: "Fixture plugin", Permissions: Permissions{Events: []string{EventChatMessage}}}
	conn := NewConn(os.Stdout, os.Stdin)
	register := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Call(ctx, "host.register_tool", ToolDecl{Name: "echo", Description: "Echo the input", RiskLevel: "low", ArgsSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)})
		_, _ = conn.Call(ctx, "host.register_command", CommandDecl{ID: "hello", Title: "Hello", Description: "Say hello"})
		_, _ = conn.Call(ctx, "host.subscribe", map[string]string{"event": EventChatMessage})
	}
	conn.Handle("plugin.initialize", func(context.Context, json.RawMessage) (any, error) {
		go register()
		return map[string]any{"name": manifest.Name, "version": manifest.Version, "manifest": manifest}, nil
	})
	conn.Handle("tool.call", func(_ context.Context, p json.RawMessage) (any, error) {
		var in struct {
			Args struct {
				Text string `json:"text"`
			} `json:"args"`
		}
		_ = json.Unmarshal(p, &in)
		return map[string]string{"echo": in.Args.Text}, nil
	})
	conn.Handle("command.invoke", func(ctx context.Context, p json.RawMessage) (any, error) {
		var in struct {
			ID   string `json:"id"`
			Args string `json:"args"`
		}
		_ = json.Unmarshal(p, &in)
		_, _ = conn.Call(ctx, "host.toast", map[string]string{"kind": "info", "text": "toast from " + in.ID})
		return map[string]string{"text": "hello " + in.Args}, nil
	})
	conn.Handle("event.fire", func(context.Context, json.RawMessage) (any, error) { return nil, nil })
	conn.Handle("plugin.shutdown", func(context.Context, json.RawMessage) (any, error) {
		go func() { time.Sleep(50 * time.Millisecond); os.Exit(0) }()
		return map[string]bool{"ok": true}, nil
	})
	_ = conn.Serve(context.Background())
	os.Exit(0)
}

// installFixturePlugin lays out <root>/<name>/plugin.toml with a copy of the
// test binary as its entry.
func installFixturePlugin(t *testing.T, root, name, mode string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, name)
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
	manifest := fmt.Sprintf(`name = %q
version = "1.2.3"
description = "Fixture plugin"
entry = %q
args = ["-test.run=^TestPluginProcessFixture$"]

[env]
%s = %q

[permissions]
events = ["chat_message"]
`, name, entry, fixtureEnv, mode)
	if err := os.WriteFile(filepath.Join(dir, "plugin.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

type toastSink struct {
	mu     sync.Mutex
	toasts []string
}

func (*toastSink) SessionInfo() SessionInfo       { return SessionInfo{ID: "s"} }
func (*toastSink) ConfigValue(string) (any, bool) { return nil, false }
func (s *toastSink) Toast(kind, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toasts = append(s.toasts, kind+":"+text)
}

func statusOf(m *Manager, name string) Status {
	for _, s := range m.Status() {
		if s.Name == name {
			return s
		}
	}
	return Status{}
}

func waitFor(t *testing.T, what string, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestManagerRunsPluginProcessEndToEnd(t *testing.T) {
	root := t.TempDir()
	installFixturePlugin(t, root, "fx", "serve")
	sink := &toastSink{}
	m := NewManager(root, sink, nil)
	changes := make(chan struct{}, 64)
	m.SetOptions(Options{MaxRestarts: 2, OnChange: func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	readyCtx, readyCancel := context.WithTimeout(ctx, 20*time.Second)
	m.WaitReady(readyCtx)
	readyCancel()
	waitFor(t, "fixture tools and commands", 20*time.Second, func() bool {
		s := statusOf(m, "fx")
		return s.State == "running" && s.Tools == 1 && s.Commands == 1 && len(s.Events) == 1
	})
	select {
	case <-changes:
	default:
		t.Fatal("OnChange never fired")
	}
	s := statusOf(m, "fx")
	if s.Version != "1.2.3" || s.Description != "Fixture plugin" || s.MaxRestarts != 2 {
		t.Fatalf("status = %+v", s)
	}

	// Tools: adapters carry the plugin's declarations and call the process.
	var adapters []*ToolAdapter
	added := m.RescanTools(func(string) bool { return false }, func(a *ToolAdapter) error { adapters = append(adapters, a); return nil })
	if added != 1 || adapters[0].Name() != "plugin:fx:echo" {
		t.Fatalf("rescan added %d %+v", added, adapters)
	}
	if !adapters[0].Available() || adapters[0].RiskLevel() != "low" || !strings.Contains(adapters[0].Description(), "Echo") {
		t.Fatalf("adapter declarations not applied: available=%v risk=%q desc=%q", adapters[0].Available(), adapters[0].RiskLevel(), adapters[0].Description())
	}
	raw, err := m.CallTool(ctx, "fx", "echo", json.RawMessage(`{"text":"ping"}`))
	if err != nil || !strings.Contains(string(raw), "ping") {
		t.Fatalf("CallTool = %s, %v", raw, err)
	}

	// Slash commands: bare id resolves, plugin-qualified id resolves, and
	// the result includes the text and toasts.
	cmds := m.SlashCommands()
	if len(cmds) != 1 || cmds[0].Name != "hello" || cmds[0].Plugin != "fx" {
		t.Fatalf("slash commands = %+v", cmds)
	}
	if _, ok := m.ResolveSlash("fx:hello"); !ok {
		t.Fatal("qualified name did not resolve")
	}
	if _, ok := m.ResolveSlash("nope"); ok {
		t.Fatal("unknown command resolved")
	}
	cmd, _ := m.ResolveSlash("Hello")
	out, err := m.RunSlash(ctx, cmd, "world")
	if err != nil || !strings.Contains(out, "hello world") || !strings.Contains(out, "toast from hello") {
		t.Fatalf("RunSlash = %q, %v", out, err)
	}
	if got := statusOf(m, "fx").Toasts; len(got) != 1 || got[0].Text != "toast from hello" {
		t.Fatalf("status toasts = %+v", got)
	}
	sink.mu.Lock()
	forwarded := append([]string(nil), sink.toasts...)
	sink.mu.Unlock()
	if len(forwarded) != 1 || forwarded[0] != "info:[fx] toast from hello" {
		t.Fatalf("bridge toasts = %v", forwarded)
	}

	// Switching off stops the process and hides tools and commands;
	// switching on starts it again.
	if err := m.SetEnabled("fx", false); err != nil {
		t.Fatal(err)
	}
	if s := statusOf(m, "fx"); s.State != "disabled" || s.Tools != 0 {
		t.Fatalf("after disable: %+v", s)
	}
	if adapters[0].Available() {
		t.Fatal("adapter of a disabled plugin still available")
	}
	if len(m.SlashCommands()) != 0 {
		t.Fatal("disabled plugin commands still listed")
	}
	if err := m.SetEnabled("fx", true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "re-enabled plugin", 20*time.Second, func() bool {
		s := statusOf(m, "fx")
		return s.State == "running" && s.Tools == 1
	})
	if s := statusOf(m, "fx"); s.Restarts != 0 {
		t.Fatalf("deliberate stop counted as a restart: %+v", s)
	}
	if err := m.SetEnabled("missing", true); err == nil {
		t.Fatal("unknown plugin toggled")
	}
}

func TestManagerGivesUpOnCrashingPlugin(t *testing.T) {
	root := t.TempDir()
	installFixturePlugin(t, root, "boom", "crash")
	m := NewManager(root, nil, nil)
	m.SetOptions(Options{MaxRestarts: 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	waitFor(t, "crash state", 20*time.Second, func() bool { return statusOf(m, "boom").State == "crashed" })
	s := statusOf(m, "boom")
	if !s.GaveUp || s.Restarts < 1 || s.LastError == "" {
		t.Fatalf("crashed status = %+v", s)
	}
	// Turning it back on grants a fresh restart budget.
	if err := m.SetEnabled("boom", true); err != nil {
		t.Fatal(err)
	}
	if s := statusOf(m, "boom"); s.GaveUp {
		t.Fatalf("re-enable kept gave-up: %+v", s)
	}
}

func TestManagerDisabledPluginIsListedButNotStarted(t *testing.T) {
	root := t.TempDir()
	installFixturePlugin(t, root, "fx", "serve")
	m := NewManager(root, nil, []string{"fx"})
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	m.WaitReady(ctx)
	cancel()
	s := statusOf(m, "fx")
	if s.State != "disabled" || s.Running || s.Version != "1.2.3" {
		t.Fatalf("status = %+v", s)
	}
}
