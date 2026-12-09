package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// HostVersion is what the host advertises during plugin.initialize. Plugins
// can use it for back-compat decisions.
const HostVersion = "0.1.0"

// Client is one running plugin: a subprocess plus the JSON-RPC connection
// over its stdio. The client owns the manifest and the sets of tools,
// commands, and event subscriptions the plugin registered.
type Client struct {
	name string
	cmd  *exec.Cmd
	conn *Conn

	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	bridge HostBridge

	mu         sync.RWMutex
	connected  bool
	manifest   Manifest
	tools      map[string]ToolDecl
	commands   map[string]CommandDecl
	events     map[string]struct{}
	hasContext bool
	lastErr    error
	disabled   bool
	// shuttingDown signals a deliberate teardown so the supervise
	// loop's post-Wait restart logic can skip bumping the restart
	// counter. Without it, an intentional Shutdown SIGTERM'd exit
	// looked identical to a crash and counted toward MaxRestarts.
	shuttingDown atomic.Bool

	// staticManifest, when set (from plugin.toml), is compared against the
	// manifest the plugin returns from initialize; mismatches mark the
	// client unhealthy.
	staticManifest *Manifest

	// onChange, when set by the Manager, is called after the plugin
	// registers a tool or command.
	onChange func()

	// exited is closed once Wait has reaped the process. Shutdown waits on it
	// instead of reading cmd.ProcessState, which cmd.Wait owns.
	exited     chan struct{}
	exitedOnce sync.Once
}

func (c *Client) notifyChange() {
	if c.onChange != nil {
		c.onChange()
	}
}

// NewClient prepares a client; call Start to spawn it.
func NewClient(name string, command string, args []string, env map[string]string, bridge HostBridge) *Client {
	cmd := exec.Command(command, args...)
	if len(env) > 0 {
		envv := os.Environ()
		for k, v := range env {
			envv = append(envv, k+"="+v)
		}
		cmd.Env = envv
	}
	return &Client{
		name:     name,
		cmd:      cmd,
		bridge:   bridge,
		tools:    make(map[string]ToolDecl),
		commands: make(map[string]CommandDecl),
		events:   make(map[string]struct{}),
	}
}

// Name returns the plugin name from discovery (may differ from the manifest
// name; if so, the manifest name wins after initialize).
func (c *Client) Name() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.manifest.Name != "" {
		return c.manifest.Name
	}
	return c.name
}

// SetStaticManifest is called by discovery when a plugin.toml was loaded.
func (c *Client) SetStaticManifest(m Manifest) { c.staticManifest = &m }

// Start spawns the process, runs the initialize handshake, and registers
// the inbound host.* handlers.
func (c *Client) Start(ctx context.Context) error {
	stdin, err := c.cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("plugin: stdin: %w", err)
	}
	stdout, err := c.cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("plugin: stdout: %w", err)
	}
	stderr, err := c.cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("plugin: stderr: %w", err)
	}
	c.stdin = stdin
	c.stdout = stdout
	c.stderr = stderr

	if err := c.cmd.Start(); err != nil {
		return fmt.Errorf("plugin: start %s: %w", c.name, err)
	}
	c.conn = NewConn(stdin, stdout)
	// Seed permissions from the static plugin.toml manifest, if any, so
	// registrations the plugin issues during the initialize window are
	// checked against the user-installed manifest. The dynamic manifest
	// from plugin.initialize replaces this once it lands.
	if c.staticManifest != nil {
		c.mu.Lock()
		c.manifest = *c.staticManifest
		c.mu.Unlock()
	}
	c.installHostHandlers()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[plugin] conn.Serve goroutine panic: %v\n%s", r, debug.Stack())
			}
		}()
		if err := c.conn.Serve(ctx); err != nil {
			log.Printf("[plugin] serve error: %v", err)
		}
	}()

	// Drain stderr so a chatty plugin doesn't block on a full pipe.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[plugin] stderr drain goroutine panic: %v\n%s", r, debug.Stack())
			}
		}()
		buf := make([]byte, 4096)
		for {
			if _, err := stderr.Read(buf); err != nil {
				return
			}
		}
	}()

	initParams := map[string]any{
		"host_version": HostVersion,
		"capabilities": map[string]any{
			"tools":            true,
			"commands":         true,
			"events":           true,
			"context_provider": true,
		},
	}
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := c.conn.Call(initCtx, "plugin.initialize", initParams)
	if err != nil {
		c.setError(err)
		return fmt.Errorf("plugin: initialize %s: %w", c.name, err)
	}
	var initResp struct {
		Name        string   `json:"name"`
		Version     string   `json:"version"`
		Description string   `json:"description"`
		Manifest    Manifest `json:"manifest"`
	}
	if err := json.Unmarshal(raw, &initResp); err != nil {
		c.setError(err)
		return fmt.Errorf("plugin: decode initialize %s: %w", c.name, err)
	}
	manifest := initResp.Manifest
	if manifest.Name == "" {
		manifest.Name = initResp.Name
	}
	if manifest.Version == "" {
		manifest.Version = initResp.Version
	}
	if manifest.Description == "" {
		manifest.Description = initResp.Description
	}
	if err := ValidateManifest(manifest); err != nil {
		c.setError(err)
		return err
	}
	if c.staticManifest != nil {
		if c.staticManifest.Name != "" && c.staticManifest.Name != manifest.Name {
			err := fmt.Errorf("plugin: manifest name mismatch (toml=%s init=%s)", c.staticManifest.Name, manifest.Name)
			c.setError(err)
			return err
		}
	}
	c.mu.Lock()
	c.manifest = manifest
	c.connected = true
	c.lastErr = nil
	c.mu.Unlock()
	return nil
}

// installHostHandlers wires the host.* methods plugins are allowed to call.
func (c *Client) installHostHandlers() {
	c.conn.Handle("host.register_tool", func(_ context.Context, params json.RawMessage) (any, error) {
		var t ToolDecl
		if err := json.Unmarshal(params, &t); err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
		}
		if t.Name == "" {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: "tool name required"}
		}
		c.mu.Lock()
		c.tools[t.Name] = t
		c.mu.Unlock()
		c.notifyChange()
		return map[string]bool{"ok": true}, nil
	})

	c.conn.Handle("host.register_command", func(_ context.Context, params json.RawMessage) (any, error) {
		var d CommandDecl
		if err := json.Unmarshal(params, &d); err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
		}
		if d.ID == "" {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: "command id required"}
		}
		c.mu.Lock()
		c.commands[d.ID] = d
		c.mu.Unlock()
		c.notifyChange()
		return map[string]bool{"ok": true}, nil
	})

	c.conn.Handle("host.subscribe", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct {
			Event string `json:"event"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
		}
		c.mu.RLock()
		allowed := c.manifest.Permissions.AllowsEvent(p.Event)
		c.mu.RUnlock()
		if !allowed {
			return nil, permissionError("event " + p.Event + " not declared in manifest.permissions.events")
		}
		c.mu.Lock()
		c.events[p.Event] = struct{}{}
		c.mu.Unlock()
		return map[string]bool{"ok": true}, nil
	})

	c.conn.Handle("host.context_provider", func(_ context.Context, params json.RawMessage) (any, error) {
		c.mu.Lock()
		c.hasContext = true
		c.mu.Unlock()
		return map[string]bool{"ok": true}, nil
	})

	// host.call_tool: even though the full host-to-tool bridge isn't
	// wired yet, register an explicit handler that gates on
	// manifest.permissions.tools_call. Without this handler, the JSON-RPC
	// dispatch returned "method not found" for every plugin that tried
	// to use the documented ToolsCall manifest field — the schema was
	// silently unenforced. Now: undeclared tools get a clear
	// permission_denied; declared tools get "not implemented" so the
	// plugin author sees the contract is honoured and the feature is
	// pending.
	c.conn.Handle("host.call_tool", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
		}
		c.mu.RLock()
		allowed := c.manifest.Permissions.AllowsTool(p.Name)
		c.mu.RUnlock()
		if !allowed {
			return nil, permissionError("tool " + p.Name + " not declared in manifest.permissions.tools_call")
		}
		return nil, &RPCError{Code: ErrCodeInternal, Message: "host.call_tool not yet wired to host tool registry"}
	})

	c.conn.Handle("host.toast", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
		}
		if c.bridge != nil {
			c.bridge.Toast(p.Kind, p.Text)
		}
		return map[string]bool{"ok": true}, nil
	})

	c.conn.Handle("host.session_get", func(_ context.Context, _ json.RawMessage) (any, error) {
		if c.bridge == nil {
			return SessionInfo{}, nil
		}
		return c.bridge.SessionInfo(), nil
	})

	c.conn.Handle("host.config_get", func(_ context.Context, params json.RawMessage) (any, error) {
		var p struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
		}
		c.mu.RLock()
		allowed := c.manifest.Permissions.AllowsConfigKey(p.Key)
		c.mu.RUnlock()
		if !allowed {
			return nil, permissionError("config key " + p.Key + " not declared in manifest.permissions.config_keys")
		}
		if c.bridge == nil {
			return map[string]any{"value": nil}, nil
		}
		v, _ := c.bridge.ConfigValue(p.Key)
		return map[string]any{"value": v}, nil
	})
}

// CallTool invokes a tool registered by this plugin.
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("plugin: not started")
	}
	var argsAny any = map[string]any{}
	if len(args) > 0 {
		var v any
		if err := json.Unmarshal(args, &v); err == nil {
			argsAny = v
		}
	}
	return c.conn.Call(ctx, "tool.call", map[string]any{
		"name": name,
		"args": argsAny,
	})
}

// InvokeCommand fires a slash-command invocation at the plugin.
func (c *Client) InvokeCommand(ctx context.Context, id, args string) error {
	_, err := c.InvokeCommandResult(ctx, id, args)
	return err
}

// InvokeCommandResult is InvokeCommand that also returns the plugin's result.
func (c *Client) InvokeCommandResult(ctx context.Context, id, args string) (json.RawMessage, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("plugin: not started")
	}
	return c.conn.Call(ctx, "command.invoke", map[string]any{
		"id":   id,
		"args": args,
	})
}

// FireEvent delivers a notification for a subscribed event.
func (c *Client) FireEvent(event string, payload any) error {
	if c.conn == nil {
		return fmt.Errorf("plugin: not started")
	}
	c.mu.RLock()
	_, ok := c.events[event]
	c.mu.RUnlock()
	if !ok {
		return nil
	}
	return c.conn.Notify("event.fire", map[string]any{
		"event":   event,
		"payload": payload,
	})
}

// Provide asks the plugin's context provider for snippets. Returns nil when
// the plugin didn't register a context provider or if the call times out.
func (c *Client) Provide(ctx context.Context, prompt, sessionID string) ([]ContextSnippet, error) {
	c.mu.RLock()
	ok := c.hasContext
	c.mu.RUnlock()
	if !ok || c.conn == nil {
		return nil, nil
	}
	raw, err := c.conn.Call(ctx, "context.provide", map[string]any{
		"prompt_so_far": prompt,
		"session_id":    sessionID,
	})
	if err != nil {
		return nil, err
	}
	var resp ContextResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	return resp.Snippets, nil
}

// Shutdown sends plugin.shutdown then SIGTERMs the process with a grace
// period before SIGKILL.
func (c *Client) Shutdown(ctx context.Context) error {
	// Mark deliberate shutdown BEFORE signalling the process so the
	// supervise loop's post-Wait restart check sees the flag and
	// doesn't bump the restart counter on this clean exit.
	c.shuttingDown.Store(true)
	if c.conn != nil {
		shutdownCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, _ = c.conn.Call(shutdownCtx, "plugin.shutdown", map[string]any{})
		cancel()
		c.conn.Close()
	}
	// SIGTERM the process and rely on the supervise goroutine's
	// already-pending client.Wait() to reap it. Calling cmd.Wait in
	// a second goroutine here used to race the supervise loop —
	// cmd.Wait may only be called once. We just signal and time-box
	// with a kill escalation; the actual Wait happens elsewhere.
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Signal(syscall.SIGTERM)
		// Give the process up to 3 seconds to exit, then escalate to SIGKILL.
		// Wait belongs to the supervise goroutine, so watch its exit channel
		// rather than reading cmd.ProcessState, which only Wait may touch.
		select {
		case <-c.exitedCh():
		case <-time.After(3 * time.Second):
			_ = c.cmd.Process.Kill()
			select {
			case <-c.exitedCh():
			case <-time.After(2 * time.Second):
			}
		}
	}
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	c.mu.Lock()
	c.connected = false
	c.mu.Unlock()
	return nil
}

// IsShuttingDown reports whether Shutdown has been called. Supervise
// uses this to decide whether a process exit was deliberate.
func (c *Client) IsShuttingDown() bool {
	return c.shuttingDown.Load()
}

// Connected reports whether the plugin completed initialize and hasn't died.
func (c *Client) Connected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.connected
}

// Manifest returns the post-initialize manifest.
func (c *Client) Manifest() Manifest {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.manifest
}

// Tools returns a snapshot of registered tools.
func (c *Client) Tools() []ToolDecl {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]ToolDecl, 0, len(c.tools))
	for _, t := range c.tools {
		out = append(out, t)
	}
	return out
}

// Commands returns a snapshot of registered commands.
func (c *Client) Commands() []CommandDecl {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]CommandDecl, 0, len(c.commands))
	for _, d := range c.commands {
		out = append(out, d)
	}
	return out
}

// SubscribedEvents returns the current subscription set.
func (c *Client) SubscribedEvents() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.events))
	for ev := range c.events {
		out = append(out, ev)
	}
	return out
}

// HasContextProvider reports whether the plugin opted into context provision.
func (c *Client) HasContextProvider() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.hasContext
}

// LastError surfaces the last failure for the /plugins dialog.
func (c *Client) LastError() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastErr
}

func (c *Client) setError(err error) {
	c.mu.Lock()
	c.lastErr = err
	c.connected = false
	c.mu.Unlock()
}

// Wait blocks until the underlying process exits, returning its error (or
// nil for a clean exit).
func (c *Client) Wait() error {
	if c.cmd == nil {
		return nil
	}
	err := c.cmd.Wait()
	c.exitedOnce.Do(func() { close(c.exitedCh()) })
	return err
}

// exitedCh reports that Wait has reaped the process. cmd.ProcessState belongs
// to Wait, so every other goroutine observes exit through this channel.
func (c *Client) exitedCh() chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.exited == nil {
		c.exited = make(chan struct{})
	}
	return c.exited
}
