// Package pluginhost runs installed plugins for one Overkill process and
// connects them to the parts of the runtime that use them: plugin tools go
// into tool registries, plugin slash commands and context providers into
// agents, and agent events (tool calls, replies, compaction, errors, session
// switches) out to subscribed plugins.
//
// internal/plugin owns the wire protocol and process supervision; this
// package is the glue, kept separate so internal/plugin does not import the
// agent.
package pluginhost

import (
	"context"
	"fmt"
	"log"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plugin"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// Host owns the plugin manager for one process.
type Host struct {
	cfg config.PluginsConfig
	// full is the whole configuration, read for host.config_get.
	full *config.Config
	m    *plugin.Manager

	mu       sync.Mutex
	attached map[*tools.Registry]bool
	extra    func() []*tools.Registry
	onChange []func()
	session  plugin.SessionInfo
	started  bool

	// Agent events are queued and delivered to plugins off the agent's
	// goroutine: writing to a plugin's stdin can block when the plugin
	// stops reading, and that must never stall a turn. A full queue drops
	// the event (events are fire-and-forget).
	events   chan hostEvent
	stopCh   chan struct{}
	stopOnce sync.Once
	// fire delivers one event (the manager's FireEvent; tests replace it).
	fire func(event string, payload any)
}

type hostEvent struct {
	name    string
	payload map[string]any
}

// eventQueueSize bounds queued agent events per process. It is a buffer
// size, not a policy value: overflow only drops fire-and-forget events.
const eventQueueSize = 256

// New builds a Host for cfg, or returns nil when plugins.enabled is false.
// Nothing runs until Start.
func New(cfg *config.Config) *Host {
	if cfg == nil {
		cfg = config.Default()
	}
	if !cfg.Plugins.IsEnabled() {
		return nil
	}
	root := cfg.Plugins.Dir
	if root == "" {
		root = plugin.DefaultPluginsDir()
	}
	h := &Host{cfg: cfg.Plugins, full: cfg, attached: map[*tools.Registry]bool{}, events: make(chan hostEvent, eventQueueSize), stopCh: make(chan struct{})}
	h.m = plugin.NewManager(root, h, cfg.Plugins.Disabled)
	h.fire = h.m.FireEvent
	h.m.SetOptions(plugin.Options{
		MaxRestarts:    cfg.Plugins.MaxRestartsOrDefault(),
		ContextTimeout: cfg.Plugins.ContextTimeout(),
		OnChange:       h.sync,
	})
	return h
}

// Manager exposes the underlying manager (status, commands).
func (h *Host) Manager() *plugin.Manager {
	if h == nil {
		return nil
	}
	return h.m
}

// Root is the plugins directory.
func (h *Host) Root() string {
	if h == nil {
		return ""
	}
	return h.m.Root()
}

// Start discovers and launches enabled plugins. It returns at once; plugins
// connect in the background.
func (h *Host) Start(ctx context.Context) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return nil
	}
	h.started = true
	h.mu.Unlock()
	go h.deliver()
	return h.m.Start(ctx)
}

// deliver sends queued agent events to subscribed plugins until Stop.
func (h *Host) deliver() {
	for {
		select {
		case <-h.stopCh:
			return
		case ev := <-h.events:
			func() {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("plugins: event %s delivery panic: %v", ev.name, r)
					}
				}()
				h.fire(ev.name, ev.payload)
			}()
		}
	}
}

// enqueue queues one plugin event without blocking.
func (h *Host) enqueue(name string, payload map[string]any) {
	select {
	case <-h.stopCh:
	case h.events <- hostEvent{name: name, payload: payload}:
	default:
		log.Printf("plugins: event queue full, dropped %s", name)
	}
}

// WaitReady waits up to plugins.start_timeout_sec for every enabled plugin's
// first start attempt, then syncs the attached registries. One-shot runs
// call it so plugin tools exist on the first turn.
func (h *Host) WaitReady(ctx context.Context) {
	if h == nil {
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, h.cfg.StartTimeout())
	defer cancel()
	h.m.WaitReady(waitCtx)
	h.sync()
}

// Stop shuts every plugin down.
func (h *Host) Stop() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() { close(h.stopCh) })
	h.m.Stop()
}

// Attach keeps reg in sync with plugin tools: present tools are registered
// now, tools registered later are added as they arrive.
func (h *Host) Attach(reg *tools.Registry) {
	if h == nil || reg == nil {
		return
	}
	h.mu.Lock()
	h.attached[reg] = true
	h.mu.Unlock()
	h.SyncRegistry(reg)
}

// Detach stops syncing reg (call when a session's registry is discarded).
func (h *Host) Detach(reg *tools.Registry) {
	if h == nil || reg == nil {
		return
	}
	h.mu.Lock()
	delete(h.attached, reg)
	h.mu.Unlock()
}

// SetRegistries installs a function returning further registries to keep
// in sync (a server's per-session registries).
func (h *Host) SetRegistries(fn func() []*tools.Registry) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.extra = fn
	h.mu.Unlock()
	h.sync()
}

// OnChange registers a callback run after plugins change (connect, stop,
// new tool or command).
func (h *Host) OnChange(fn func()) {
	if h == nil || fn == nil {
		return
	}
	h.mu.Lock()
	h.onChange = append(h.onChange, fn)
	h.mu.Unlock()
}

func (h *Host) sync() {
	h.mu.Lock()
	regs := make([]*tools.Registry, 0, len(h.attached))
	for reg := range h.attached {
		regs = append(regs, reg)
	}
	extra := h.extra
	callbacks := append([]func(){}, h.onChange...)
	h.mu.Unlock()
	if extra != nil {
		regs = append(regs, extra()...)
	}
	for _, reg := range regs {
		h.SyncRegistry(reg)
	}
	for _, fn := range callbacks {
		fn()
	}
}

// SyncRegistry registers every connected plugin tool reg lacks (call when a
// new session registry is built).
func (h *Host) SyncRegistry(reg *tools.Registry) {
	if h == nil || reg == nil {
		return
	}
	h.m.RescanTools(reg.Has, func(a *plugin.ToolAdapter) error { return reg.Register(a) })
}

// Rescan picks up plugins installed (or removed) since Start without a
// restart; see plugin.Manager.Rescan.
func (h *Host) Rescan() ([]string, error) {
	if h == nil {
		return nil, nil
	}
	return h.m.Rescan()
}

// Status is the live plugin list.
func (h *Host) Status() []plugin.Status {
	if h == nil {
		return nil
	}
	return h.m.Status()
}

// SetEnabled turns a plugin on or off now; persisting plugins.disabled is
// the caller's job.
func (h *Host) SetEnabled(name string, enabled bool) error {
	if h == nil {
		return fmt.Errorf("plugins are turned off (plugins.enabled = false)")
	}
	return h.m.SetEnabled(name, enabled)
}

// SlashCommands lists plugin commands as typed in the chat.
func (h *Host) SlashCommands() []plugin.SlashCommand {
	if h == nil {
		return nil
	}
	return h.m.SlashCommands()
}

// AttachAgent connects an agent to the plugins: unknown slash commands go
// to plugin commands, and agent events go to subscribed plugins. Context
// providers are installed separately with ContextProvider, because the agent
// holds a single provider the caller may already compose.
func (h *Host) AttachAgent(a *agent.Agent, sessionID string) {
	if h == nil || a == nil {
		return
	}
	a.SetExternalSlashHandler(func(ctx context.Context, name, args string) (string, bool) {
		cmd, ok := h.m.ResolveSlash(name)
		if !ok {
			return "", false
		}
		out, err := h.m.RunSlash(ctx, cmd, args)
		if err != nil {
			return fmt.Sprintf("Plugin command /%s failed: %v", cmd.Name, err), true
		}
		return out, true
	})
	a.SetEventFn(func(event string, payload map[string]any) {
		h.forward(event, payload)
	})
	h.SessionSwitched(sessionID, "", 0)
}

// SessionSwitched records the active session for host.session_get and fires
// session_switch to subscribed plugins.
func (h *Host) SessionSwitched(id, title string, messages int) {
	if h == nil || id == "" {
		return
	}
	h.mu.Lock()
	changed := h.session.ID != id
	h.session = plugin.SessionInfo{ID: id, Title: title, MessageCount: messages}
	h.mu.Unlock()
	if changed {
		h.enqueue(plugin.EventSessionSwitch, map[string]any{"session_id": id})
	}
}

// forward maps agent events onto the plugin event names.
func (h *Host) forward(event string, payload map[string]any) {
	with := func(key, value string) map[string]any {
		out := map[string]any{key: value}
		for k, v := range payload {
			out[k] = v
		}
		return out
	}
	switch event {
	case "user_message":
		h.enqueue(plugin.EventChatMessage, with("role", "user"))
	case "tool_call":
		h.enqueue(plugin.EventToolCall, with("kind", event))
	case "agent_reply":
		h.enqueue(plugin.EventChatMessage, with("role", "assistant"))
	case "compact":
		// Agent.Compact emits "compact" for every compaction (manual,
		// automatic and pre-emptive), with token counts before and after.
		h.enqueue(plugin.EventCompact, with("kind", event))
	case "error", "recovery", "tool_call_blocked", "auto_compact_failed", "pre_compact_failed":
		h.enqueue(plugin.EventError, with("kind", event))
	}
}

// ContextProvider returns an agent context provider that appends plugin
// context snippets (plugins.context_max_chars) to base's output.
func (h *Host) ContextProvider(base func(ctx context.Context, sessionID string) string) func(ctx context.Context, sessionID string) string {
	if h == nil {
		return base
	}
	return func(ctx context.Context, sessionID string) string {
		out := ""
		if base != nil {
			out = base(ctx, sessionID)
		}
		if extra := plugin.ProvideAndAssemble(ctx, h.m, "", sessionID, h.cfg.ContextMaxCharsOrDefault()); extra != "" {
			out += extra
		}
		return out
	}
}

// ── plugin.HostBridge ─────────────────────────────────────────────────

// SessionInfo answers host.session_get with the most recently active session.
func (h *Host) SessionInfo() plugin.SessionInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session
}

// Toast logs a plugin's host.toast; the manager keeps recent toasts for
// status and slash-command replies.
func (h *Host) Toast(kind, text string) {
	log.Printf("plugin toast (%s): %s", kind, text)
}

// ConfigValue answers host.config_get for keys the plugin's manifest
// declares. Credentials are never handed out: keys that may hold one are
// refused (SecretConfigKey), and only plain values (strings, numbers,
// booleans and lists of them) are returned, never whole sections that
// could carry credentials inside.
func (h *Host) ConfigValue(key string) (any, bool) {
	if h.full == nil || SecretConfigKey(key) {
		return nil, false
	}
	v, ok := ResolveConfigPath(h.full, key)
	if !ok || !plainConfigValue(reflect.ValueOf(v)) {
		return nil, false
	}
	return v, true
}

// SecretConfigKey reports whether a dotted config key may hold a
// credential: anything under providers, the database URL, environment and
// header maps, and any segment naming a key, token, secret, password or
// credential.
func SecretConfigKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" || lower == "providers" || strings.HasPrefix(lower, "providers.") || strings.Contains(lower, "database_url") {
		return true
	}
	for _, part := range strings.Split(lower, ".") {
		if part == "env" || part == "headers" {
			return true
		}
		for _, word := range []string{"key", "token", "secret", "password", "credential", "auth"} {
			if strings.Contains(part, word) {
				return true
			}
		}
	}
	return false
}

// plainConfigValue accepts scalars and slices of scalars.
func plainConfigValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if !plainConfigValue(v.Index(i)) {
				return false
			}
		}
		return true
	}
	return false
}

// ResolveConfigPath walks a dotted path ("session.max_sessions",
// "acp.peers.0.name") through a struct by TOML tag (then field name,
// case-insensitively); numeric segments index slices. Unexported fields are
// never read.
func ResolveConfigPath(root any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}
	current := reflect.ValueOf(root)
	for _, part := range strings.Split(path, ".") {
		for current.Kind() == reflect.Ptr {
			if current.IsNil() {
				return nil, false
			}
			current = current.Elem()
		}
		switch current.Kind() {
		case reflect.Struct:
			field := fieldByTOML(current, part)
			if !field.IsValid() {
				return nil, false
			}
			current = field
		case reflect.Slice, reflect.Array:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= current.Len() {
				return nil, false
			}
			current = current.Index(idx)
		case reflect.Map:
			if current.Type().Key().Kind() != reflect.String {
				return nil, false
			}
			v := current.MapIndex(reflect.ValueOf(part).Convert(current.Type().Key()))
			if !v.IsValid() {
				return nil, false
			}
			current = v
		default:
			return nil, false
		}
	}
	for current.Kind() == reflect.Ptr {
		if current.IsNil() {
			return nil, false
		}
		current = current.Elem()
	}
	if !current.IsValid() || !current.CanInterface() {
		return nil, false
	}
	return current.Interface(), true
}

func fieldByTOML(v reflect.Value, name string) reflect.Value {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
		if tag == name {
			return v.Field(i)
		}
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.IsExported() && strings.EqualFold(f.Name, name) {
			return v.Field(i)
		}
	}
	return reflect.Value{}
}
