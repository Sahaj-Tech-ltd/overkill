// Package agent — Caveman Mode + prompt compression (master plan §4.4).
//
// As the token budget approaches its cap, escalate the system prompt with
// a directive to be progressively terser. Three tiers — chatty (default),
// curt (50% budget), caveman (80%+) — so the agent voluntarily compresses
// its own output before it forces a hard compaction.
//
// The mutation is purely additive: we append a directive to the existing
// system prompt rather than replace it. Callers with no budget estimator
// get the original prompt unchanged.
package agent

import (
	"context"
	"fmt"
	"time"
)

// briefDeadline gives the prompt compressor a tight budget so it never
// blocks the user-visible turn for long. briefDeadline is the default compressor deadline (compaction.prompt_compress_timeout_sec).
const briefDeadline = 8 * time.Second

// CavemanLevel reports the current bluntness tier.
type CavemanLevel int

const (
	CavemanOff   CavemanLevel = iota // no mutation
	CavemanCurt                      // utilization >= 0.50
	CavemanBlunt                     // utilization >= 0.65
	CavemanFull                      // utilization >= 0.80
)

// LevelFromUtilization maps a utilization fraction to a CavemanLevel.
func LevelFromUtilization(u float64) CavemanLevel {
	switch {
	case u >= 0.80:
		return CavemanFull
	case u >= 0.65:
		return CavemanBlunt
	case u >= 0.50:
		return CavemanCurt
	default:
		return CavemanOff
	}
}

// String returns a short label.
func (l CavemanLevel) String() string {
	switch l {
	case CavemanCurt:
		return "curt"
	case CavemanBlunt:
		return "blunt"
	case CavemanFull:
		return "caveman"
	default:
		return "off"
	}
}

// Directive is the line appended to the system prompt for a given level.
// Returns empty for CavemanOff so callers can skip the append.
func (l CavemanLevel) Directive() string {
	switch l {
	case CavemanCurt:
		return "TOKEN BUDGET — be concise. Skip preamble, restate nothing, prefer code blocks over prose."
	case CavemanBlunt:
		return "TOKEN BUDGET CRITICAL — terse only. One-sentence answers. Drop pleasantries. Show diff/code, not narration."
	case CavemanFull:
		return "TOKEN BUDGET EXHAUSTED. Caveman speak. Tools direct. No words wasted. Diff only. No 'here is' or 'sure'. Bullet > sentence."
	default:
		return ""
	}
}

// applyPromptCompression invokes the compressor when a) one is wired and
// b) budget utilization >= compressTrigger. Best-effort: any error or
// empty result returns the original prompt.
func (a *Agent) applyPromptCompression(prompt string) string {
	return a.applyPromptCompressionCtx(context.Background(), prompt)
}

// applyPromptCompressionCtx is applyPromptCompression bounded by the turn's
// context, so cancellation and usage accounting follow the turn.
func (a *Agent) applyPromptCompressionCtx(parent context.Context, prompt string) string {
	if a == nil || a.promptCompressor == nil {
		return prompt
	}
	rep := a.BudgetReport()
	if rep == nil || rep.MaxTokens <= 0 {
		return prompt
	}
	if rep.Utilization < a.compressTrigger {
		return prompt
	}
	// The assembled prompt is usually identical across the steps of one
	// turn; compress it once and reuse the result.
	st := &a.ctxEngines
	st.mu.Lock()
	if st.compressIn != "" && st.compressIn == prompt {
		out := st.compressOut
		st.mu.Unlock()
		return out
	}
	st.mu.Unlock()
	ctx, cancel := a.compressContext(parent)
	defer cancel()
	out, saved, err := a.promptCompressor.Compress(ctx, prompt)
	if err != nil || out == "" {
		return prompt
	}
	st.mu.Lock()
	st.compressIn, st.compressOut, st.compressSaved = prompt, out, saved
	st.mu.Unlock()
	if saved > 0 {
		a.emit("prompt_compressed", map[string]any{
			"saved_tokens": saved,
			"utilization":  rep.Utilization,
		})
		a.queueStreamNotice("prompt_compressed", fmt.Sprintf("saved about %d tokens at %.0f%% of the context budget", saved, rep.Utilization*100))
	}
	return out
}

// compressContext bounds one compressor call by the configured timeout
// (SetPromptCompressTimeout), defaulting to contextWithBriefDeadline.
func (a *Agent) compressContext(parent context.Context) (context.Context, context.CancelFunc) {
	a.mu.RLock()
	d := a.compressTimeout
	a.mu.RUnlock()
	if d <= 0 {
		d = briefDeadline
	}
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, d)
}

// SetPromptCompressTimeout overrides the per-call compressor deadline
// (<= 0 restores the 8s default).
func (a *Agent) SetPromptCompressTimeout(d time.Duration) {
	a.mu.Lock()
	a.compressTimeout = d
	a.mu.Unlock()
}

// PromptCompressorStatus reports whether a compressor is wired and its
// utilization trigger.
func (a *Agent) PromptCompressorStatus() (wired bool, trigger float64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.promptCompressor != nil, a.compressTrigger
}

// applyCaveman appends the directive for the agent's current utilization
// onto the system prompt. Returns the original prompt when no estimator is
// wired or utilization is below the first threshold.
func (a *Agent) applyCaveman(prompt string) string {
	if a == nil || a.budgetEstimator == nil {
		return prompt
	}
	rep := a.BudgetReport()
	if rep == nil || rep.MaxTokens <= 0 {
		return prompt
	}
	lvl := LevelFromUtilization(rep.Utilization)
	dir := lvl.Directive()
	if dir == "" {
		return prompt
	}
	if prompt == "" {
		return dir
	}
	return prompt + "\n\n" + dir
}
