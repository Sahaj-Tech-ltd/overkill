package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// alertSinkBox lets an interface value live in an atomic.Pointer.
type alertSinkBox struct{ sink AlertSink }

// SetAlertSink wires the alert store that safety walls (loop detector,
// deploy-hours wall) report to. The desktop Alerts panel and the TUI boot
// banner read the same store. Pass nil to disable.
func (a *Agent) SetAlertSink(s AlertSink) {
	if s == nil {
		a.alertSink.Store(nil)
		return
	}
	a.alertSink.Store(&alertSinkBox{sink: s})
}

// raiseAlert writes one alert; failures never affect the turn.
func (a *Agent) raiseAlert(kind, message string) {
	box := a.alertSink.Load()
	if box == nil || box.sink == nil {
		return
	}
	defer func() { _ = recover() }()
	_ = box.sink.Create(kind, message, a.SessionID())
}

// LoopVerdict is one loop detection.
type LoopVerdict struct {
	// Kind is "repeat" (same call, same arguments) or "failure" (same
	// failure again and again, whatever the arguments).
	Kind  string
	Tool  string
	Count int
	// Detail names what repeated (the failure text, or the arguments).
	Detail string
	// Stop is true when the turn is stopped rather than steered.
	Stop bool
	// Note is the text given to the model (steer) or the user (stop).
	Note string
}

type loopEntry struct {
	key     string // tool + canonical arguments + normalised outcome
	tool    string
	failSig string // tool + normalised failure text; "" on success
}

// loopDetector holds the current turn's recent calls.
type loopDetector struct {
	mu      sync.Mutex
	cfg     config.LoopDetectionConfig
	set     bool
	recent  []loopEntry
	steers  int
	stopped bool
}

// SetLoopDetection configures the loop detector. A zero config (never set)
// uses config.DefaultLoopDetection; Enabled=false switches it off.
func (a *Agent) SetLoopDetection(cfg config.LoopDetectionConfig) {
	a.loops.mu.Lock()
	defer a.loops.mu.Unlock()
	if cfg.Action == "" {
		cfg.Action = config.LoopSteer
	}
	a.loops.cfg, a.loops.set = cfg, true
}

// LoopDetection returns the detector's effective configuration.
func (a *Agent) LoopDetection() config.LoopDetectionConfig {
	a.loops.mu.Lock()
	defer a.loops.mu.Unlock()
	return a.loops.config()
}

func (d *loopDetector) config() config.LoopDetectionConfig {
	if !d.set {
		return config.DefaultLoopDetection()
	}
	return d.cfg
}

// resetLoops starts a new turn: earlier turns' calls never count.
func (a *Agent) resetLoops() {
	a.loops.mu.Lock()
	a.loops.recent, a.loops.steers, a.loops.stopped = nil, 0, false
	a.loops.mu.Unlock()
}

var (
	loopDigits = regexp.MustCompile(`0x[0-9a-fA-F]+|[0-9]+`)
	loopSpace  = regexp.MustCompile(`\s+`)
)

func canonicalArgs(args string) string {
	var v any
	if err := json.Unmarshal([]byte(args), &v); err != nil {
		return strings.TrimSpace(args)
	}
	b, err := json.Marshal(v) // map keys sorted
	if err != nil {
		return strings.TrimSpace(args)
	}
	return string(b)
}

func normaliseFailure(s string) string {
	s = loopDigits.ReplaceAllString(s, "#")
	s = strings.TrimSpace(loopSpace.ReplaceAllString(s, " "))
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}

// outcomeDigest fingerprints a call's result with digits normalised, so
// timings and counters do not make identical outcomes look different.
// Re-running the same command after an edit changed its output is
// progress, not a loop.
func outcomeDigest(output json.RawMessage, toolErr error) string {
	text := string(output)
	if toolErr != nil {
		text += "\n" + toolErr.Error()
	}
	sum := sha256.Sum256([]byte(loopSpace.ReplaceAllString(loopDigits.ReplaceAllString(text, "#"), " ")))
	return hex.EncodeToString(sum[:8])
}

// failureText extracts a failure from a tool result: the Go error, an
// "error" field, or a non-zero shell exit with its last output line.
func failureText(output json.RawMessage, toolErr error) string {
	if toolErr != nil {
		return toolErr.Error()
	}
	var out struct {
		Error    any    `json:"error"`
		ExitCode *int   `json:"exit_code"`
		TimedOut bool   `json:"timed_out"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		Output   string `json:"output"` // pty_shell
	}
	if len(output) == 0 || json.Unmarshal(output, &out) != nil {
		return ""
	}
	if s, ok := out.Error.(string); ok && strings.TrimSpace(s) != "" {
		return s
	}
	if out.TimedOut || (out.ExitCode != nil && *out.ExitCode != 0) {
		text := out.Stderr
		if strings.TrimSpace(text) == "" {
			text = out.Stdout
		}
		if strings.TrimSpace(text) == "" {
			text = out.Output
		}
		lines := strings.Split(strings.TrimSpace(text), "\n")
		last := strings.TrimSpace(lines[len(lines)-1])
		if last == "" && !out.TimedOut {
			// A silent non-zero exit (grep with no match, test -f) says
			// nothing about whether two different commands failed the
			// same way; only identical calls count (the repeat check).
			return ""
		}
		code := 0
		if out.ExitCode != nil {
			code = *out.ExitCode
		}
		return fmt.Sprintf("exit %d: %s", code, last)
	}
	return ""
}

// observeLoops records a batch of tool results and returns a detection, if
// any. A detection clears the matching calls from the window, so the same
// loop has to repeat in full before it is reported again.
func (a *Agent) observeLoops(calls []providers.ToolCall, results []ToolResult) *LoopVerdict {
	d := &a.loops
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg := d.config()
	if !cfg.Enabled || d.stopped {
		return nil
	}
	byID := make(map[string]string, len(calls))
	for _, c := range calls {
		if c.ID != "" {
			byID[c.ID] = c.Arguments
		}
	}
	var found *LoopVerdict
	for i, tr := range results {
		args, ok := byID[tr.ToolCallID]
		if !ok && i < len(calls) {
			args = calls[i].Arguments
		}
		entry := loopEntry{key: tr.ToolName + "\x00" + canonicalArgs(args) + "\x00" + outcomeDigest(tr.Output, tr.Error), tool: tr.ToolName}
		fail := failureText(tr.Output, tr.Error)
		if fail != "" {
			entry.failSig = tr.ToolName + "\x00" + normaliseFailure(fail)
		}
		d.recent = append(d.recent, entry)
		if w := cfg.Window; w > 0 && len(d.recent) > w {
			d.recent = d.recent[len(d.recent)-w:]
		}
		if found != nil {
			continue
		}
		if n := cfg.RepeatThreshold; n > 0 && d.count(func(e loopEntry) bool { return e.key == entry.key }) >= n {
			found = &LoopVerdict{Kind: "repeat", Tool: tr.ToolName, Count: n, Detail: shortText(canonicalArgs(args), 160)}
			d.drop(func(e loopEntry) bool { return e.key == entry.key })
		} else if n := cfg.FailureThreshold; n > 0 && entry.failSig != "" && d.count(func(e loopEntry) bool { return e.failSig == entry.failSig }) >= n {
			found = &LoopVerdict{Kind: "failure", Tool: tr.ToolName, Count: n, Detail: shortText(normaliseFailure(fail), 160)}
			d.drop(func(e loopEntry) bool { return e.failSig == entry.failSig })
		}
	}
	if found == nil {
		return nil
	}
	found.Stop = cfg.Action == config.LoopStop || (cfg.StopAfterSteers > 0 && d.steers >= cfg.StopAfterSteers)
	what := fmt.Sprintf("called %s with the same arguments %d times this turn and got the same result each time (%s)", found.Tool, found.Count, found.Detail)
	if found.Kind == "failure" {
		what = fmt.Sprintf("hit the same %s failure %d times this turn: %s", found.Tool, found.Count, found.Detail)
	}
	if found.Stop {
		d.stopped = true
		found.Note = "Loop detector stopped this turn: the agent " + what + ". Tell it what to do differently, or change loop_detection in config.toml."
	} else {
		d.steers++
		found.Note = "Loop detector: you " + what + ". Repeating it will not change the result. Read the last output, change the approach (different command, arguments or file), or stop and tell the user what is blocking you."
	}
	return found
}

func (d *loopDetector) count(match func(loopEntry) bool) int {
	n := 0
	for _, e := range d.recent {
		if match(e) {
			n++
		}
	}
	return n
}

func (d *loopDetector) drop(match func(loopEntry) bool) {
	kept := d.recent[:0]
	for _, e := range d.recent {
		if !match(e) {
			kept = append(kept, e)
		}
	}
	d.recent = kept
}

// handleLoops runs the detector after a tool batch. On a steer it appends a
// system note for the next model call; on a stop it returns the verdict so
// the loop can end the turn. Both publish a loop_detected event and alert.
func (a *Agent) handleLoops(calls []providers.ToolCall, results []ToolResult) *LoopVerdict {
	v := a.observeLoops(calls, results)
	if v == nil {
		return nil
	}
	action := "steer"
	if v.Stop {
		action = "stop"
	} else {
		a.appendMessage(providers.Message{Role: "system", Content: v.Note})
	}
	a.emit("loop_detected", map[string]any{
		"kind":       v.Kind,
		"tool":       v.Tool,
		"count":      v.Count,
		"detail":     v.Detail,
		"action":     action,
		"message":    v.Note,
		"session_id": a.SessionID(),
	})
	a.raiseAlert("loop_detected", v.Note)
	return v
}

func shortText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
