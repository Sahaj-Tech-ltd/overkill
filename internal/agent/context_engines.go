// Package agent — context engines: named prompt sections, host-registered
// slash commands, stream notices and the harness-event digest.
//
// These are the agent-side hooks the host (cmd/overkill) uses to feed
// standing orders, introspection notes and harness events into each
// request, and to give the user slash commands that work from the desktop
// chat, the TUI and the gateways alike (they all reach Run or Stream).
package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// PromptSection is one host-supplied block rendered into every request's
// system prompt.
type PromptSection struct {
	// Name identifies the section; adding a section with an existing name
	// replaces it.
	Name string
	// Render returns the block, or "" for nothing this request. It must
	// respect ctx; the agent bounds each call with Timeout.
	Render func(ctx context.Context, sessionID string) string
	// MaxChars caps the rendered block (0 = no cap).
	MaxChars int
	// Timeout bounds Render (0 = 3s).
	Timeout time.Duration
	// Verbatim sections are appended after prompt compression so they reach
	// the model exactly as written (user instructions such as standing
	// orders). Other sections are reference data and may be compressed.
	Verbatim bool
}

// SlashHandler runs a host-registered slash command. args is everything
// after the command word. The returned text is the reply shown to the user.
type SlashHandler func(ctx context.Context, args string) string

// SlashInfo describes a host-registered slash command for command lists.
type SlashInfo struct {
	Name        string
	Usage       string
	Description string
}

type slashEntry struct {
	info SlashInfo
	fn   SlashHandler
}

// StreamNotice is a short status line surfaced to streaming clients as an
// EventStatus with Phase set (the desktop renders known phases as chips).
type StreamNotice struct {
	Phase   string
	Content string
}

// maxPendingNotices bounds the notice queue so non-streaming callers (which
// never drain it) cannot grow it without limit.
const maxPendingNotices = 16

type contextEngineState struct {
	mu       sync.Mutex
	sections []PromptSection
	slash    map[string]slashEntry
	notices  []StreamNotice

	digest     *HarnessDigest
	turnDigest []DigestItem
	turnKeys   map[string]bool

	// Single-entry cache for the prompt compressor: the same assembled
	// prompt (common across steps of one turn) is compressed once.
	compressIn    string
	compressOut   string
	compressSaved int
}

// AddPromptSection installs or replaces a named prompt section.
func (a *Agent) AddPromptSection(s PromptSection) {
	if a == nil || s.Name == "" || s.Render == nil {
		return
	}
	st := &a.ctxEngines
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.sections {
		if st.sections[i].Name == s.Name {
			st.sections[i] = s
			return
		}
	}
	st.sections = append(st.sections, s)
}

// RemovePromptSection drops a named section.
func (a *Agent) RemovePromptSection(name string) {
	if a == nil {
		return
	}
	st := &a.ctxEngines
	st.mu.Lock()
	defer st.mu.Unlock()
	out := st.sections[:0]
	for _, s := range st.sections {
		if s.Name != name {
			out = append(out, s)
		}
	}
	st.sections = out
}

// PromptSectionNames lists installed sections in render order.
func (a *Agent) PromptSectionNames() []string {
	if a == nil {
		return nil
	}
	st := &a.ctxEngines
	st.mu.Lock()
	defer st.mu.Unlock()
	names := make([]string, 0, len(st.sections))
	for _, s := range st.sections {
		names = append(names, s.Name)
	}
	return names
}

// renderPromptSections renders every section whose Verbatim flag matches,
// in installation order, each bounded by its timeout and size cap and run
// through the injection scanners. Panics and timeouts drop that section.
func (a *Agent) renderPromptSections(ctx context.Context, verbatim bool) string {
	if a == nil {
		return ""
	}
	st := &a.ctxEngines
	st.mu.Lock()
	sections := make([]PromptSection, 0, len(st.sections))
	for _, s := range st.sections {
		if s.Verbatim == verbatim {
			sections = append(sections, s)
		}
	}
	st.mu.Unlock()
	if len(sections) == 0 {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var parts []string
	for _, s := range sections {
		text := renderOneSection(ctx, s, a.SessionID())
		if text == "" {
			continue
		}
		parts = append(parts, scanInjection(a.scanners, text))
	}
	return strings.Join(parts, "\n\n")
}

func renderOneSection(ctx context.Context, s PromptSection, sessionID string) (out string) {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	sctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			out = ""
		}
	}()
	text := strings.TrimSpace(s.Render(sctx, sessionID))
	if text == "" || sctx.Err() != nil {
		return ""
	}
	return truncateRunes(text, s.MaxChars)
}

// truncateRunes caps s at max runes (0 = no cap) with a marker.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	const marker = "\n…(truncated)"
	keep := max - len([]rune(marker))
	if keep < 0 {
		keep = 0
	}
	return string(runes[:keep]) + marker
}

// EnsureTool registers t in the agent's tool registry unless a tool with
// the same name is already there. Hosts use it when a context engine points
// the model at a tool (overkill_introspect) that a runtime's own registry
// may not include. Reports whether t was added.
func (a *Agent) EnsureTool(t tools.Tool) bool {
	if a == nil || t == nil || a.toolRegistry == nil {
		return false
	}
	if a.toolRegistry.Has(t.Name()) {
		return false
	}
	return a.toolRegistry.Register(t) == nil
}

// HasTool reports whether the agent's registry holds a tool named name.
func (a *Agent) HasTool(name string) bool {
	return a != nil && a.toolRegistry != nil && a.toolRegistry.Has(name)
}

// RegisterSlashCommand adds a host slash command (/name ...). Built-in
// agent commands keep priority; names are case-insensitive.
func (a *Agent) RegisterSlashCommand(info SlashInfo, fn SlashHandler) {
	if a == nil || fn == nil {
		return
	}
	name := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(info.Name), "/"))
	if name == "" {
		return
	}
	info.Name = name
	st := &a.ctxEngines
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.slash == nil {
		st.slash = map[string]slashEntry{}
	}
	st.slash[name] = slashEntry{info: info, fn: fn}
}

// SlashCommands lists host-registered slash commands, sorted by name.
func (a *Agent) SlashCommands() []SlashInfo {
	if a == nil {
		return nil
	}
	st := &a.ctxEngines
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]SlashInfo, 0, len(st.slash))
	for _, e := range st.slash {
		out = append(out, e.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// handleHostSlash runs a host-registered slash command when input is one.
func (a *Agent) handleHostSlash(ctx context.Context, input string) (string, bool) {
	if a == nil {
		return "", false
	}
	trimmed := strings.TrimSpace(input)
	if !strings.HasPrefix(trimmed, "/") {
		return "", false
	}
	fields := strings.Fields(strings.TrimPrefix(trimmed, "/"))
	if len(fields) == 0 {
		return "", false
	}
	name := strings.ToLower(fields[0])
	if _, builtin := knownCommands[name]; builtin {
		return "", false
	}
	st := &a.ctxEngines
	st.mu.Lock()
	entry, ok := st.slash[name]
	st.mu.Unlock()
	if !ok {
		return "", false
	}
	args := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(trimmed, "/"), fields[0]))
	if ctx == nil {
		ctx = context.Background()
	}
	var reply string
	func() {
		defer func() {
			if r := recover(); r != nil {
				reply = fmt.Sprintf("/%s failed: %v", name, r)
			}
		}()
		reply = entry.fn(ctx, args)
	}()
	return reply, true
}

// queueStreamNotice records a status notice for the current stream.
func (a *Agent) queueStreamNotice(phase, content string) {
	if a == nil || phase == "" {
		return
	}
	st := &a.ctxEngines
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.notices) >= maxPendingNotices {
		st.notices = st.notices[1:]
	}
	st.notices = append(st.notices, StreamNotice{Phase: phase, Content: content})
}

// takeStreamNotices drains queued notices.
func (a *Agent) takeStreamNotices() []StreamNotice {
	if a == nil {
		return nil
	}
	st := &a.ctxEngines
	st.mu.Lock()
	defer st.mu.Unlock()
	out := st.notices
	st.notices = nil
	return out
}

// SetHarnessDigest installs (or with nil removes) the harness-event digest.
// Every agent event is offered to it; matching events become notes that the
// next model request carries in its system prompt.
func (a *Agent) SetHarnessDigest(d *HarnessDigest) {
	if a == nil {
		return
	}
	st := &a.ctxEngines
	st.mu.Lock()
	st.digest = d
	st.turnDigest = nil
	st.turnKeys = nil
	st.mu.Unlock()
}

// HarnessDigest returns the installed digest (nil when none).
func (a *Agent) HarnessDigest() *HarnessDigest {
	if a == nil {
		return nil
	}
	st := &a.ctxEngines
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.digest
}

// AddHarnessNote pushes a note from outside the agent's own event stream
// (journal alerts, host checks). No-op without a digest.
func (a *Agent) AddHarnessNote(kind, text string) {
	if d := a.HarnessDigest(); d != nil {
		d.Add(kind, text)
	}
}

func (a *Agent) observeHarnessEvent(event string, payload map[string]any) {
	if a == nil || event == harnessDigestEvent {
		return
	}
	st := &a.ctxEngines
	st.mu.Lock()
	d := st.digest
	st.mu.Unlock()
	if d != nil {
		d.Observe(event, payload)
	}
}

// beginDigestTurn starts a new user turn: notes carried by the previous
// turn's requests are dropped (the model has answered with them in view).
func (a *Agent) beginDigestTurn() {
	if a == nil {
		return
	}
	st := &a.ctxEngines
	st.mu.Lock()
	st.turnDigest = nil
	st.turnKeys = nil
	st.mu.Unlock()
}

// harnessDigestEvent is published when notes enter the context.
const harnessDigestEvent = "harness_digest"

// harnessDigestSection drains new digest notes into the current turn and
// renders every note the turn carries. Newly added notes produce a stream
// notice and a harness_digest event.
func (a *Agent) harnessDigestSection() string {
	if a == nil {
		return ""
	}
	st := &a.ctxEngines
	st.mu.Lock()
	d := st.digest
	st.mu.Unlock()
	if d == nil {
		return ""
	}
	fresh := d.Take()
	st.mu.Lock()
	if st.turnKeys == nil {
		st.turnKeys = map[string]bool{}
	}
	var added []DigestItem
	for _, it := range fresh {
		if st.turnKeys[it.Key] {
			continue
		}
		st.turnKeys[it.Key] = true
		st.turnDigest = append(st.turnDigest, it)
		added = append(added, it)
	}
	limit := d.MaxItems()
	if limit > 0 && len(st.turnDigest) > limit {
		st.turnDigest = st.turnDigest[len(st.turnDigest)-limit:]
	}
	items := append([]DigestItem(nil), st.turnDigest...)
	st.mu.Unlock()
	if len(added) > 0 {
		summary := DigestSummary(added)
		a.queueStreamNotice(harnessDigestEvent, summary)
		kinds := make([]string, 0, len(added))
		for _, it := range added {
			kinds = append(kinds, it.Kind)
		}
		a.emit(harnessDigestEvent, map[string]any{"session_id": a.SessionID(), "count": len(added), "kinds": kinds, "summary": summary})
	}
	return d.Render(items)
}
