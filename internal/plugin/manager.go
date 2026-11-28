package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
)

// MaxRestarts is the default number of times a crashed plugin is respawned
// before the manager gives up until the next launch (plugins.max_restarts).
const MaxRestarts = 3

// Options tunes a Manager. Zero values take the documented defaults.
type Options struct {
	// MaxRestarts caps respawns of a crashing plugin (default MaxRestarts).
	MaxRestarts int
	// OnChange is called (from a background goroutine) whenever a plugin
	// connects, stops, or registers a tool or command, so hosts can sync
	// tool registries and command lists without polling.
	OnChange func()
	// ContextTimeout bounds each plugin's context.provide call (default
	// DefaultContextTimeout).
	ContextTimeout time.Duration
}

// DefaultContextTimeout is how long Provide waits for each plugin.
const DefaultContextTimeout = 2 * time.Second

// Manager owns N Clients keyed by plugin name. It performs discovery,
// supervises restarts with exponential backoff, and routes RPCs.
type Manager struct {
	root     string
	bridge   HostBridge
	disabled map[string]bool

	mu       sync.RWMutex
	clients  map[string]*Client
	restarts map[string]int
	stopped  bool
	stopCh   chan struct{}
	wg       sync.WaitGroup

	opts Options
	// known is every plugin discovery found at Start, so Status can list
	// disabled plugins and ones still starting.
	known map[string]Discovered
	// running holds a stop channel per supervised plugin (live disable).
	running map[string]chan struct{}
	// settled records plugins whose first start attempt finished (connected
	// or failed); WaitReady waits on it.
	settled map[string]bool
	// gaveUp records plugins that hit MaxRestarts.
	gaveUp map[string]bool
	ctx    context.Context
	// toasts keeps each plugin's most recent host.toast messages.
	toasts map[string][]Toast
}

// Toast is one host.toast message from a plugin.
type Toast struct {
	Kind string    `json:"kind"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// maxToasts is how many recent toasts are kept per plugin for status.
const maxToasts = 20

// NewManager constructs a Manager rooted at the given directory. `disabled`
// is the set of plugin names to skip (typically cfg.Plugins.Disabled).
func NewManager(root string, bridge HostBridge, disabled []string) *Manager {
	dis := make(map[string]bool, len(disabled))
	for _, d := range disabled {
		dis[d] = true
	}
	return &Manager{
		root:     root,
		bridge:   bridge,
		disabled: dis,
		clients:  make(map[string]*Client),
		restarts: make(map[string]int),
		stopCh:   make(chan struct{}),
		known:    make(map[string]Discovered),
		running:  make(map[string]chan struct{}),
		settled:  make(map[string]bool),
		gaveUp:   make(map[string]bool),
		toasts:   make(map[string][]Toast),
	}
}

// SetOptions installs options; call before Start.
func (m *Manager) SetOptions(o Options) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.opts = o
	m.mu.Unlock()
}

func (m *Manager) maxRestarts() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.opts.MaxRestarts > 0 {
		return m.opts.MaxRestarts
	}
	return MaxRestarts
}

// changed notifies the OnChange hook without blocking the caller.
func (m *Manager) changed() {
	m.mu.RLock()
	fn := m.opts.OnChange
	m.mu.RUnlock()
	if fn == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("plugin: OnChange panic: %v", r)
			}
		}()
		fn()
	}()
}

// Root is the plugins directory this manager discovers from.
func (m *Manager) Root() string {
	if m == nil {
		return ""
	}
	return m.root
}

// Start runs discovery and spawns a supervisor for each plugin. Returns
// immediately; readiness is observable via Status.
func (m *Manager) Start(ctx context.Context) error {
	if m == nil {
		return nil
	}
	found, err := Discover(m.root)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.ctx = ctx
	for _, d := range found {
		m.known[d.Name] = d
	}
	m.mu.Unlock()
	for _, d := range found {
		if m.isDisabled(d.Name) {
			continue
		}
		m.launch(d)
	}
	return nil
}

// Rescan re-reads the plugins directory after Start: plugins installed
// since then are launched (unless disabled), and plugins removed from disk
// that are no longer running leave the list. It returns the names of the
// plugins it launched. Before Start it does nothing.
func (m *Manager) Rescan() ([]string, error) {
	if m == nil {
		return nil, nil
	}
	m.mu.RLock()
	started := m.ctx != nil && !m.stopped
	m.mu.RUnlock()
	if !started {
		return nil, nil
	}
	found, err := Discover(m.root)
	if err != nil {
		return nil, err
	}
	onDisk := make(map[string]bool, len(found))
	var fresh []Discovered
	m.mu.Lock()
	for _, d := range found {
		onDisk[d.Name] = true
		if _, ok := m.known[d.Name]; !ok {
			m.known[d.Name] = d
			fresh = append(fresh, d)
		}
	}
	for name := range m.known {
		if !onDisk[name] && m.running[name] == nil && m.clients[name] == nil {
			delete(m.known, name)
		}
	}
	m.mu.Unlock()
	var launched []string
	for _, d := range fresh {
		if m.isDisabled(d.Name) {
			continue
		}
		m.launch(d)
		launched = append(launched, d.Name)
	}
	m.changed()
	return launched, nil
}

func (m *Manager) isDisabled(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.disabled[name]
}

// launch starts a supervisor goroutine for one discovered plugin.
func (m *Manager) launch(d Discovered) {
	m.mu.Lock()
	if m.stopped || m.running[d.Name] != nil || m.ctx == nil {
		m.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	m.running[d.Name] = stop
	delete(m.settled, d.Name)
	ctx := m.ctx
	m.mu.Unlock()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("plugin: supervise goroutine panic: %v\n%s", r, debug.Stack())
			}
		}()
		m.supervise(ctx, d, stop)
	}()
}

// SetEnabled turns a discovered plugin on or off in this process: disabling
// shuts its process down and hides its tools and commands; enabling starts
// it with a fresh restart budget. Persisting the choice (plugins.disabled)
// is the caller's job.
func (m *Manager) SetEnabled(name string, enabled bool) error {
	if m == nil {
		return fmt.Errorf("plugin: manager not initialized")
	}
	m.mu.Lock()
	d, ok := m.known[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("plugin: unknown plugin %q", name)
	}
	if enabled {
		delete(m.disabled, name)
		m.restarts[name] = 0
		delete(m.gaveUp, name)
		m.mu.Unlock()
		m.launch(d)
		m.changed()
		return nil
	}
	m.disabled[name] = true
	stop := m.running[name]
	delete(m.running, name)
	client := m.clients[name]
	delete(m.clients, name)
	m.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	if client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = client.Shutdown(ctx)
		cancel()
	}
	m.changed()
	return nil
}

// WaitReady blocks until every enabled plugin's first start attempt has
// finished (connected or failed) or ctx ends. Tools a plugin registers
// right after initialize may land a moment later; OnChange reports them.
func (m *Manager) WaitReady(ctx context.Context) {
	if m == nil {
		return
	}
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		m.mu.RLock()
		pending := 0
		for name := range m.running {
			if !m.settled[name] {
				pending++
			}
		}
		m.mu.RUnlock()
		if pending == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (m *Manager) settle(name string) {
	m.mu.Lock()
	m.settled[name] = true
	m.mu.Unlock()
}

func (m *Manager) supervise(ctx context.Context, d Discovered, stop <-chan struct{}) {
	defer func() {
		// Leave the slot free so SetEnabled can start the plugin again
		// (after a crash give-up, or a stop while disabled).
		m.mu.Lock()
		if m.running[d.Name] == stop {
			delete(m.running, d.Name)
		}
		m.settled[d.Name] = true
		m.mu.Unlock()
	}()
	backoff := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case <-stop:
			return
		default:
		}
		if m.restartsFor(d.Name) >= m.maxRestarts() {
			m.mu.Lock()
			m.gaveUp[d.Name] = true
			m.mu.Unlock()
			m.changed()
			return
		}
		client := NewClient(d.Name, d.EntryPath, d.EntryArgs, d.Env, m.pluginBridge(d.Name))
		client.onChange = m.changed
		if d.StaticManifest != nil {
			client.SetStaticManifest(*d.StaticManifest)
		}
		err := client.Start(ctx)
		// Publish the client only while this supervisor still owns the
		// slot: a disable (or Stop) that landed while the plugin was
		// starting must not leave a running process behind it.
		if !m.installClient(d.Name, client, stop) {
			_ = client.Shutdown(context.Background())
			return
		}
		m.settle(d.Name)
		m.changed()
		if err != nil {
			m.bumpRestart(d.Name)
			select {
			case <-ctx.Done():
				return
			case <-m.stopCh:
				return
			case <-stop:
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		// Success — wait for the process to exit, then decide whether to
		// restart. A deliberate Shutdown (Manager.Stop, reconfigure,
		// crash-replace) sets shuttingDown on the Client; skip the
		// restart-counter bump in that case so an intentional teardown
		// doesn't blow the MaxRestarts budget.
		waitErr := client.Wait()
		if client.IsShuttingDown() {
			return
		}
		if waitErr != nil {
			client.setError(fmt.Errorf("plugin process exited: %v", waitErr))
		} else {
			client.setError(fmt.Errorf("plugin process exited"))
		}
		m.bumpRestart(d.Name)
		m.changed()
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case <-stop:
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// installClient publishes c as name's client when the supervisor owning
// stop still holds the plugin's slot (not disabled or stopped meanwhile).
// It reports whether c was installed; the caller shuts c down otherwise.
func (m *Manager) installClient(name string, c *Client, stop <-chan struct{}) bool {
	m.mu.Lock()
	if m.stopped || m.running[name] != stop {
		m.mu.Unlock()
		return false
	}
	old, hadOld := m.clients[name]
	m.clients[name] = c
	m.mu.Unlock()
	if hadOld && old != c {
		_ = old.Shutdown(context.Background())
	}
	return true
}

func (m *Manager) bumpRestart(name string) {
	m.mu.Lock()
	m.restarts[name]++
	m.mu.Unlock()
}

func (m *Manager) restartsFor(name string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.restarts[name]
}

// Stop sends shutdown to every client and waits briefly.
func (m *Manager) Stop() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.stopped = true
	close(m.stopCh)
	clients := make([]*Client, 0, len(m.clients))
	for _, c := range m.clients {
		clients = append(clients, c)
	}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, c := range clients {
		_ = c.Shutdown(ctx)
	}
	// Wait for supervisor goroutines to observe the stop signal +
	// exit before returning. Old code returned with goroutines still
	// alive (sleeping in backoff), which could write to m.clients
	// after the caller freed the Manager.
	m.wg.Wait()
}

// Tools returns every connected plugin's tools, flattened.
func (m *Manager) Tools() []ToolWithPlugin {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []ToolWithPlugin
	for name, c := range m.clients {
		if !c.Connected() {
			continue
		}
		for _, t := range c.Tools() {
			out = append(out, ToolWithPlugin{Plugin: name, Tool: t})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Plugin != out[j].Plugin {
			return out[i].Plugin < out[j].Plugin
		}
		return out[i].Tool.Name < out[j].Tool.Name
	})
	return out
}

// Commands returns every connected plugin's slash commands.
func (m *Manager) Commands() []CommandWithPlugin {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []CommandWithPlugin
	for name, c := range m.clients {
		if !c.Connected() {
			continue
		}
		for _, d := range c.Commands() {
			out = append(out, CommandWithPlugin{Plugin: name, Command: d})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Plugin != out[j].Plugin {
			return out[i].Plugin < out[j].Plugin
		}
		return out[i].Command.ID < out[j].Command.ID
	})
	return out
}

// Subscribers returns the plugins that subscribed to the given event.
func (m *Manager) Subscribers(event string) []*Client {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*Client
	for _, c := range m.clients {
		if !c.Connected() {
			continue
		}
		for _, ev := range c.SubscribedEvents() {
			if ev == event {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// ContextProviders returns connected plugins that registered as providers.
func (m *Manager) ContextProviders() []*Client {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []*Client
	for _, c := range m.clients {
		if !c.Connected() {
			continue
		}
		if c.HasContextProvider() {
			out = append(out, c)
		}
	}
	return out
}

// Status returns a snapshot for the /plugins dialog: every discovered plugin
// (including disabled ones and ones still starting) plus any client the
// manager holds.
func (m *Manager) Status() []Status {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make(map[string]bool, len(m.known)+len(m.clients))
	for name := range m.known {
		names[name] = true
	}
	for name := range m.clients {
		names[name] = true
	}
	limit := m.opts.MaxRestarts
	if limit <= 0 {
		limit = MaxRestarts
	}
	out := make([]Status, 0, len(names))
	for name := range names {
		s := Status{Name: name, Restarts: m.restarts[name], Disabled: m.disabled[name], GaveUp: m.gaveUp[name], MaxRestarts: limit}
		if d, ok := m.known[name]; ok && d.StaticManifest != nil {
			s.Version, s.Description = d.StaticManifest.Version, d.StaticManifest.Description
		}
		if c, ok := m.clients[name]; ok {
			man := c.Manifest()
			if man.Version != "" {
				s.Version = man.Version
			}
			if man.Description != "" {
				s.Description = man.Description
			}
			s.Running = c.Connected()
			for _, t := range c.Tools() {
				s.ToolNames = append(s.ToolNames, t.Name)
			}
			for _, d := range c.Commands() {
				s.CommandIDs = append(s.CommandIDs, d.ID)
			}
			sort.Strings(s.ToolNames)
			sort.Strings(s.CommandIDs)
			s.Tools, s.Commands = len(s.ToolNames), len(s.CommandIDs)
			s.Events = c.SubscribedEvents()
			sort.Strings(s.Events)
			s.ContextProvider = c.HasContextProvider()
			if e := c.LastError(); e != nil {
				s.LastError = e.Error()
			}
		}
		switch {
		case s.Disabled:
			s.State = "disabled"
		case s.Running:
			s.State = "running"
		case s.GaveUp:
			s.State = "crashed"
		case s.LastError != "":
			s.State = "failed"
		default:
			s.State = "starting"
		}
		s.Toasts = append([]Toast(nil), m.toasts[name]...)
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// lookupTool returns a connected plugin's tool declaration.
func (m *Manager) lookupTool(plugin, tool string) (ToolDecl, bool) {
	if m == nil {
		return ToolDecl{}, false
	}
	m.mu.RLock()
	c, ok := m.clients[plugin]
	m.mu.RUnlock()
	if !ok || !c.Connected() {
		return ToolDecl{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	t, ok := c.tools[tool]
	return t, ok
}

// RescanTools registers an adapter for every connected plugin tool the
// registry does not have yet. Adapters of stopped plugins stay registered
// but report themselves unavailable, so they drop out of the tool list.
func (m *Manager) RescanTools(has func(name string) bool, register func(*ToolAdapter) error) int {
	added := 0
	for _, tw := range m.Tools() {
		adapter := NewToolAdapter(m, tw.Plugin, tw.Tool.Name)
		if has(adapter.Name()) {
			continue
		}
		if err := register(adapter); err == nil {
			added++
		}
	}
	return added
}

// SlashCommand is a plugin command as the chat sees it: Name is what the
// user types after "/" (the bare command id when no other plugin uses it,
// otherwise "<plugin>:<id>").
type SlashCommand struct {
	Name        string `json:"name"`
	Plugin      string `json:"plugin"`
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

// SlashCommands lists connected plugins' commands with their chat names.
func (m *Manager) SlashCommands() []SlashCommand {
	cmds := m.Commands()
	count := map[string]int{}
	for _, c := range cmds {
		count[strings.ToLower(c.Command.ID)]++
	}
	out := make([]SlashCommand, 0, len(cmds))
	for _, c := range cmds {
		name := strings.ToLower(c.Command.ID)
		if count[name] > 1 {
			name = strings.ToLower(c.Plugin) + ":" + name
		}
		out = append(out, SlashCommand{Name: name, Plugin: c.Plugin, ID: c.Command.ID, Title: c.Command.Title, Description: c.Command.Description})
	}
	return out
}

// ResolveSlash maps a typed command name (without "/") to its plugin
// command. "<plugin>:<id>" always works; the bare id works when unique.
func (m *Manager) ResolveSlash(name string) (SlashCommand, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return SlashCommand{}, false
	}
	for _, c := range m.SlashCommands() {
		if c.Name == name || strings.ToLower(c.Plugin)+":"+strings.ToLower(c.ID) == name {
			return c, true
		}
	}
	return SlashCommand{}, false
}

// RunSlash invokes a plugin command and returns what to show in the chat:
// the command's text result when it returns one, plus any toasts the plugin
// sent while it ran.
func (m *Manager) RunSlash(ctx context.Context, cmd SlashCommand, args string) (string, error) {
	if m == nil {
		return "", fmt.Errorf("plugin: manager not initialized")
	}
	m.mu.RLock()
	c, ok := m.clients[cmd.Plugin]
	before := len(m.toasts[cmd.Plugin])
	m.mu.RUnlock()
	if !ok || !c.Connected() {
		return "", fmt.Errorf("plugin %q is not running", cmd.Plugin)
	}
	raw, err := c.InvokeCommandResult(ctx, cmd.ID, args)
	if err != nil {
		return "", err
	}
	var lines []string
	if text := resultText(raw); text != "" {
		lines = append(lines, text)
	}
	m.mu.RLock()
	toasts := m.toasts[cmd.Plugin]
	if before > len(toasts) {
		before = 0
	}
	for _, t := range toasts[before:] {
		lines = append(lines, t.Text)
	}
	m.mu.RUnlock()
	if len(lines) == 0 {
		return fmt.Sprintf("Ran /%s (plugin %s).", cmd.Name, cmd.Plugin), nil
	}
	return strings.Join(lines, "\n"), nil
}

// resultText pulls a display string out of a command.invoke result.
func resultText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil {
		for _, key := range []string{"text", "message", "output", "result"} {
			if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// pluginBridge wraps the host bridge so toasts are recorded per plugin.
func (m *Manager) pluginBridge(name string) HostBridge {
	return &recordingHostBridge{m: m, name: name}
}

type recordingHostBridge struct {
	m    *Manager
	name string
}

func (b *recordingHostBridge) SessionInfo() SessionInfo {
	if b.m.bridge == nil {
		return SessionInfo{}
	}
	return b.m.bridge.SessionInfo()
}

func (b *recordingHostBridge) ConfigValue(key string) (any, bool) {
	if b.m.bridge == nil {
		return nil, false
	}
	return b.m.bridge.ConfigValue(key)
}

func (b *recordingHostBridge) Toast(kind, text string) {
	b.m.mu.Lock()
	list := append(b.m.toasts[b.name], Toast{Kind: kind, Text: text, At: time.Now().UTC()})
	if len(list) > maxToasts {
		list = list[len(list)-maxToasts:]
	}
	b.m.toasts[b.name] = list
	b.m.mu.Unlock()
	if b.m.bridge != nil {
		b.m.bridge.Toast(kind, "["+b.name+"] "+text)
	}
}

// Counts returns (running, failed) for the status bar.
func (m *Manager) Counts() (int, int) {
	if m == nil {
		return 0, 0
	}
	r, f := 0, 0
	for _, s := range m.Status() {
		if s.Running {
			r++
		} else if s.LastError != "" {
			f++
		}
	}
	return r, f
}

// CallTool routes a tool invocation to the owning plugin.
func (m *Manager) CallTool(ctx context.Context, plugin, name string, args json.RawMessage) (json.RawMessage, error) {
	if m == nil {
		return nil, fmt.Errorf("plugin: manager not initialized")
	}
	m.mu.RLock()
	c, ok := m.clients[plugin]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("plugin: unknown plugin %q", plugin)
	}
	if !c.Connected() {
		return nil, fmt.Errorf("plugin: %q not connected", plugin)
	}
	return c.CallTool(ctx, name, args)
}

// InvokeCommand routes a slash-command selection to the owning plugin.
func (m *Manager) InvokeCommand(ctx context.Context, plugin, id, args string) error {
	if m == nil {
		return fmt.Errorf("plugin: manager not initialized")
	}
	m.mu.RLock()
	c, ok := m.clients[plugin]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("plugin: unknown plugin %q", plugin)
	}
	if !c.Connected() {
		return fmt.Errorf("plugin: %q not connected", plugin)
	}
	return c.InvokeCommand(ctx, id, args)
}

// FireEvent broadcasts an event to every subscribed plugin.
func (m *Manager) FireEvent(event string, payload any) {
	if m == nil {
		return
	}
	for _, c := range m.Subscribers(event) {
		_ = c.FireEvent(event, payload)
	}
}

// Provide queries every context provider in parallel with a 2s timeout per
// plugin. Plugins that error or time out are silently skipped.
func (m *Manager) Provide(ctx context.Context, prompt, sessionID string) []ContextSnippet {
	providers := m.ContextProviders()
	if len(providers) == 0 {
		return nil
	}
	type item struct {
		plugin   string
		snippets []ContextSnippet
	}
	results := make(chan item, len(providers))
	for _, c := range providers {
		c := c
		go func() {
			it := item{plugin: c.Name()}
			defer func() {
				if r := recover(); r != nil {
					log.Printf("plugin: context provider goroutine panic: %v\n%s", r, debug.Stack())
				}
				// Always send so the collector never blocks forever.
				results <- it
			}()
			m.mu.RLock()
			timeout := m.opts.ContextTimeout
			m.mu.RUnlock()
			if timeout <= 0 {
				timeout = DefaultContextTimeout
			}
			callCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			snippets, err := c.Provide(callCtx, prompt, sessionID)
			if err != nil {
				return
			}
			it = item{plugin: c.Name(), snippets: snippets}
		}()
	}
	var out []ContextSnippet
	for range providers {
		it := <-results
		out = append(out, it.snippets...)
	}
	return out
}
