// Package agent — harness-event digest.
//
// The harness learns things the model never sees: a red-team review was
// recommended, history was compacted, the truth-source check flagged a
// reply, a background task finished. The digest collects those events,
// deduplicates them, bounds them, and hands them to the next model request
// as a short system-prompt block ("Harness notes since your last request").
package agent

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// DigestItem is one harness note.
type DigestItem struct {
	Kind string
	Text string
	Key  string
	At   time.Time
}

// HarnessDigestConfig bounds the digest. Zero values take the defaults.
type HarnessDigestConfig struct {
	// MaxItems caps pending notes and the notes one turn carries (default 8).
	MaxItems int
	// MaxChars caps the rendered block (default 1500).
	MaxChars int
	// Kinds limits which agent events become notes. Empty = DefaultDigestKinds.
	Kinds []string
	// DedupeWindow suppresses an identical note re-raised within this
	// window (default 10m).
	DedupeWindow time.Duration
}

// Defaults for HarnessDigestConfig, also documented in docs/context-engines.md.
const (
	DefaultDigestMaxItems     = 8
	DefaultDigestMaxChars     = 1500
	DefaultDigestDedupeWindow = 10 * time.Minute
)

// DefaultDigestKinds are the agent events the digest turns into notes when
// no explicit list is configured. Host notes (AddHarnessNote) are always
// accepted.
var DefaultDigestKinds = []string{
	"red_team_recommended",
	"auto_compacted",
	"auto_compact_failed",
	"compact",
	"pre_compact_done",
	"pre_compact_failed",
	"behavioral_flag",
	"diagnostic_suggestion",
	"recovery",
	"verification",
}

// DigestSource is polled each time the digest is drained; it returns notes
// produced outside the agent (e.g. journal alerts).
type DigestSource func() []DigestItem

// HarnessDigest is safe for concurrent use.
type HarnessDigest struct {
	mu       sync.Mutex
	cfg      HarnessDigestConfig
	kinds    map[string]bool
	pending  []DigestItem
	lastSeen map[string]time.Time
	sources  []DigestSource
	now      func() time.Time
}

// NewHarnessDigest builds a digest with cfg (defaults filled in).
func NewHarnessDigest(cfg HarnessDigestConfig) *HarnessDigest {
	if cfg.MaxItems <= 0 {
		cfg.MaxItems = DefaultDigestMaxItems
	}
	if cfg.MaxChars <= 0 {
		cfg.MaxChars = DefaultDigestMaxChars
	}
	if cfg.DedupeWindow <= 0 {
		cfg.DedupeWindow = DefaultDigestDedupeWindow
	}
	kinds := cfg.Kinds
	if len(kinds) == 0 {
		kinds = DefaultDigestKinds
	}
	set := make(map[string]bool, len(kinds))
	for _, k := range kinds {
		if k = strings.TrimSpace(k); k != "" {
			set[k] = true
		}
	}
	return &HarnessDigest{cfg: cfg, kinds: set, lastSeen: map[string]time.Time{}, now: time.Now}
}

// MaxItems reports the per-turn note cap.
func (d *HarnessDigest) MaxItems() int {
	if d == nil {
		return 0
	}
	return d.cfg.MaxItems
}

// Kinds lists the agent events the digest accepts.
func (d *HarnessDigest) Kinds() []string {
	if d == nil {
		return nil
	}
	out := make([]string, 0, len(d.kinds))
	for k := range d.kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// AddSource registers a polled note source.
func (d *HarnessDigest) AddSource(src DigestSource) {
	if d == nil || src == nil {
		return
	}
	d.mu.Lock()
	d.sources = append(d.sources, src)
	d.mu.Unlock()
}

// Observe turns an agent event into a note when its kind is accepted and
// it carries something worth telling the model.
func (d *HarnessDigest) Observe(event string, payload map[string]any) {
	if d == nil || !d.kinds[event] {
		return
	}
	text := formatDigestEvent(event, payload)
	if text == "" {
		return
	}
	d.Add(event, text)
}

// Add queues a note (deduplicated by kind+text within the dedupe window).
func (d *HarnessDigest) Add(kind, text string) {
	if d == nil {
		return
	}
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return
	}
	if kind == "" {
		kind = "note"
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.addLocked(DigestItem{Kind: kind, Text: text, Key: kind + "\x00" + strings.ToLower(text), At: d.now()})
}

func (d *HarnessDigest) addLocked(it DigestItem) {
	if it.Key == "" {
		it.Key = it.Kind + "\x00" + strings.ToLower(it.Text)
	}
	if it.At.IsZero() {
		it.At = d.now()
	}
	if last, ok := d.lastSeen[it.Key]; ok && it.At.Sub(last) < d.cfg.DedupeWindow {
		return
	}
	d.lastSeen[it.Key] = it.At
	fam := digestFamily(it.Kind)
	for _, p := range d.pending {
		if p.Key == it.Key {
			return
		}
		// One compaction is reported by several events (compact, then
		// auto_compacted or pre_compact_done); keep the first while pending.
		if fam != "" && digestFamily(p.Kind) == fam {
			return
		}
	}
	d.pending = append(d.pending, it)
	if len(d.pending) > d.cfg.MaxItems {
		d.pending = d.pending[len(d.pending)-d.cfg.MaxItems:]
	}
	// Keep the dedupe map bounded.
	if len(d.lastSeen) > 4*d.cfg.MaxItems+64 {
		cutoff := it.At.Add(-d.cfg.DedupeWindow)
		for k, t := range d.lastSeen {
			if t.Before(cutoff) {
				delete(d.lastSeen, k)
			}
		}
	}
}

// Pending reports queued notes without draining them (sources not polled).
func (d *HarnessDigest) Pending() []DigestItem {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]DigestItem(nil), d.pending...)
}

// Take polls the sources and drains every queued note.
func (d *HarnessDigest) Take() []DigestItem {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	sources := append([]DigestSource(nil), d.sources...)
	d.mu.Unlock()
	var polled []DigestItem
	for _, src := range sources {
		func() {
			defer func() { _ = recover() }()
			polled = append(polled, src()...)
		}()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, it := range polled {
		it.Text = strings.Join(strings.Fields(it.Text), " ")
		if it.Text == "" {
			continue
		}
		if it.Kind == "" {
			it.Kind = "note"
		}
		d.addLocked(it)
	}
	out := d.pending
	d.pending = nil
	return out
}

// Render formats notes as the system-prompt block, bounded by MaxChars.
func (d *HarnessDigest) Render(items []DigestItem) string {
	if d == nil || len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("HARNESS NOTES (events the harness observed since your last turn; act on them if relevant, do not repeat them verbatim to the user):\n")
	header := b.Len()
	limit := d.cfg.MaxChars
	for i, it := range items {
		line := fmt.Sprintf("- [%s] %s\n", it.Kind, it.Text)
		if limit > 0 && b.Len()+len(line) > limit {
			if b.Len() == header {
				b.WriteString(truncateRunes(line, limit-header))
				b.WriteString("\n")
			}
			if rest := len(items) - i; rest > 0 && b.Len() > header {
				fmt.Fprintf(&b, "- (%d more note(s) omitted)\n", rest)
			}
			break
		}
		b.WriteString(line)
	}
	return strings.TrimRight(b.String(), "\n")
}

// DigestSummary is a one-line description of notes for UI chips.
func DigestSummary(items []DigestItem) string {
	if len(items) == 0 {
		return ""
	}
	seen := map[string]bool{}
	var kinds []string
	for _, it := range items {
		label := digestKindLabel(it.Kind)
		if !seen[label] {
			seen[label] = true
			kinds = append(kinds, label)
		}
	}
	noun := "note"
	if len(items) != 1 {
		noun = "notes"
	}
	return fmt.Sprintf("%d harness %s added to context: %s", len(items), noun, strings.Join(kinds, ", "))
}

func digestKindLabel(kind string) string {
	switch kind {
	case "red_team_recommended":
		return "red-team recommended"
	case "auto_compacted", "compact", "pre_compact_done":
		return "history compacted"
	case "auto_compact_failed", "pre_compact_failed":
		return "compaction failed"
	case "behavioral_flag":
		return "reply flagged"
	case "diagnostic_suggestion":
		return "diagnostic suggestion"
	case "recovery":
		return "recovery analysis"
	case "verification":
		return "verification failed"
	case "prompt_compressed":
		return "prompt compressed"
	case "journal_alert":
		return "journal alert"
	default:
		return strings.ReplaceAll(kind, "_", " ")
	}
}

// digestFamily groups event kinds that describe the same harness action,
// so one action yields one note ("" = no family).
func digestFamily(kind string) string {
	switch kind {
	case "auto_compacted", "compact", "pre_compact_done":
		return "compaction_done"
	case "auto_compact_failed", "pre_compact_failed":
		return "compaction_failed"
	}
	return ""
}

func payloadString(p map[string]any, key string) string {
	if p == nil {
		return ""
	}
	switch v := p[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case []string:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if item = strings.TrimSpace(item); item != "" {
				parts = append(parts, item)
			}
		}
		return strings.Join(parts, "; ")
	case fmt.Stringer:
		return strings.TrimSpace(v.String())
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func payloadInt(p map[string]any, key string) int {
	if p == nil {
		return 0
	}
	switch v := p[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return strings.Join(out, sep)
}

// formatDigestEvent renders one agent event as a note ("" = skip).
func formatDigestEvent(event string, p map[string]any) string {
	switch event {
	case "red_team_recommended":
		return joinNonEmpty(" ", fmt.Sprintf("A red-team review was recommended after %s.", orUnknown(payloadString(p, "tool"))),
			sentence(payloadString(p, "reason")), sentence(payloadString(p, "hint")))
	case "auto_compacted", "compact":
		before, after := payloadInt(p, "tokens_before"), payloadInt(p, "tokens_after")
		if before > 0 || after > 0 {
			return fmt.Sprintf("Conversation history was compacted (%d → %d tokens); earlier turns are now summarized, so re-read files rather than relying on old tool output.", before, after)
		}
		return "Conversation history was compacted; earlier turns are now summarized."
	case "pre_compact_done":
		return "History was compacted ahead of a large task; earlier turns are now summarized."
	case "auto_compact_failed", "pre_compact_failed":
		return joinNonEmpty(" ", "Automatic compaction failed, so the context is close to its limit.", sentence(payloadString(p, "error")))
	case "behavioral_flag":
		ex := payloadString(p, "excerpts")
		if len([]rune(ex)) > 200 {
			ex = string([]rune(ex)[:200]) + "…"
		}
		return joinNonEmpty(" ", fmt.Sprintf("The %s check flagged your last reply (severity %s).", orUnknown(payloadString(p, "wall")), orUnknown(payloadString(p, "severity"))),
			prefixed("Flagged text: ", ex), "Correct or qualify unsupported claims.")
	case "diagnostic_suggestion":
		return joinNonEmpty(" ", fmt.Sprintf("The diagnostic escalator suggests tier %s (%s).", orUnknown(payloadString(p, "tier")), orUnknown(payloadString(p, "name"))),
			sentence(payloadString(p, "description")), prefixed("Command: ", payloadString(p, "command")))
	case "recovery":
		return joinNonEmpty(" ", prefixed("Recovery analysis: ", sentence(payloadString(p, "what_went_wrong"))),
			prefixed("Root cause: ", sentence(payloadString(p, "root_cause"))), prefixed("Suggested fix: ", sentence(payloadString(p, "immediate_fix"))))
	case "verification":
		check, ok := p["check"].(VerificationCheck)
		if !ok {
			if ptr, isPtr := p["check"].(*VerificationCheck); isPtr && ptr != nil {
				check, ok = *ptr, true
			}
		}
		if !ok || check.Passed {
			return ""
		}
		switch check.Status {
		case "", "running", "pending", "skipped", "passed":
			return ""
		}
		return joinNonEmpty(" ", fmt.Sprintf("Post-write verification %q failed on %s.", orUnknown(check.Name), orUnknown(check.File)), sentence(check.Error))
	case "prompt_compressed":
		return fmt.Sprintf("Your system prompt was compressed to save %d tokens because the context is nearly full; ask for or re-read anything that seems missing.", payloadInt(p, "saved_tokens"))
	}
	return ""
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func prefixed(prefix, s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return prefix + s
}

func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len([]rune(s)) > 300 {
		s = string([]rune(s)[:300]) + "…"
	}
	if strings.HasSuffix(s, ".") || strings.HasSuffix(s, "…") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") {
		return s
	}
	return s + "."
}
