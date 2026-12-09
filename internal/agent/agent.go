package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/audit"
	"github.com/Sahaj-Tech-ltd/overkill/internal/automemory"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/cost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/events"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
	"github.com/Sahaj-Tech-ltd/overkill/internal/hooks"
	"github.com/Sahaj-Tech-ltd/overkill/internal/instructions"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/learning"
	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/skills"
	"github.com/Sahaj-Tech-ltd/overkill/internal/speculation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/speculative"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls/deployhours"
)

// InputKind classifies user input routing (shell vs NL).
type InputKind int

const (
	InputKindNL InputKind = iota
	InputKindShell
	InputKindAmbiguous
)

// ExtensionsManager is satisfied by extensions.Manager. Tiny interface so
// agent doesn't depend on the extensions package for listing.
type ExtensionsManager interface {
	ListEnabled() []ExtensionMeta
}

// ExtensionMeta is the minimal metadata for one extension, used in prompt
// rendering. Kept simple to avoid importing the extensions package.
type ExtensionMeta struct {
	ID          string
	Name        string
	Kind        string
	Description string
}

// SubagentManager is the subset of subagent.Manager that the agent needs.
// Defined here to avoid import cycles (agent ← subagent → providers ✗).
type SubagentManager interface {
	ActiveCount() int
	ActiveChildren() []SubagentChild
}

// SubagentChild is a live sub-agent handle returned by the manager.
type SubagentChild struct {
	ID        string
	Goal      string
	Model     string
	Status    string
	StartedAt string
}

type Agent struct {
	mu sync.RWMutex
	// ctxEngines holds host prompt sections, host slash commands, stream
	// notices and the harness-event digest (context_engines.go).
	ctxEngines            contextEngineState
	evolutionEngine       *learning.Engine
	provider              providers.Provider
	toolRegistry          *tools.Registry
	compressors           *tools.CompressorRegistry
	hooks                 *hooks.Registry
	hookStartOnce         sync.Once
	hookEndOnce           sync.Once
	scanners              []security.Scanner
	tokenizer             *tokenizer.Estimator
	budgetEstimator       *BudgetEstimator
	forethinker           *Forethinker
	steering              *SteeringQueue
	specDriver            *SpecDriver
	recovery              *ErrorRecovery
	bus                   *EventBus
	model                 string
	tokenLimits           providers.TokenLimitResolver
	maxTokens             int
	systemPrompt          string
	instructionSource     *instructions.Source
	systemPromptOverrides map[string]string // model ID → custom override
	history               []providers.Message
	maxSteps              int
	disableAtMentions     bool
	mentionWorkspace      string
	commandsCfg           config.CommandsConfig // /deepplan, /variant, /diff limits; see SetCommandsConfig
	_sessionID            string
	_sidMu                sync.RWMutex
	approvalFn            ApprovalFunc
	approvalRequestFn     ApprovalRequestFunc
	allowedTools          map[string]bool
	questionFn            QuestionFunc
	permLedger            *security.Ledger
	escalationFn          EscalationFunc      // asks to lift overridable blocks (nil: blocks are final)
	approvedCalls         map[string][]string // pattern ids cleared per exact tool call
	// maxToolOutputChars is the safety-net truncation limit. Compressors
	// run first; if output still exceeds this, it's truncated with a
	// "[...truncated N chars, showing first X...]" marker. Default 8000.
	maxToolOutputChars int
	// privilege is the optional write-gate. Stored as atomic.Pointer so
	// the hot read in react.go's tool dispatch path doesn't need a.mu
	// (SetPrivilegeGate writes via Store).
	privilege atomic.Pointer[security.PrivilegeGate]
	// safety is the user.yaml safety profile as enforced for this session
	// (see SetSafetyPolicy). Nil means no profile: built-in behaviour.
	safety atomic.Pointer[safetyRules]
	// deployGate is the deploy-hours wall (deploy_hours.go).
	deployGate atomic.Pointer[deployhours.Gate]
	// loops watches each turn for repeated calls and failures (loop_detect.go).
	loops loopDetector
	// alertSink receives safety-wall alerts (loop detector, deploy hours).
	alertSink atomic.Pointer[alertSinkBox]
	// configuredReadonly is the configuration ceiling, independent of an
	// optional runtime gate. Installing a writer gate cannot bypass it.
	configuredReadonly atomic.Bool
	// planReadonly is an interactive planning restriction, independent of the
	// configured ceiling and optional writer gate.
	planReadonly atomic.Bool
	// Serialize snapshot+effect pairs for mutation-like calls in a streamed
	// batch. A snapshot must not race another mutation from this agent.
	toolMutationMu sync.Mutex
	// contextProviderFn, if set, is invoked once per turn before the model
	// call. The returned snippet is appended to the system prompt. Used by
	// plugins (and anything else) to inject per-turn context like git status,
	// jira ticket, etc. Errors and timeouts inside the callback are the
	// caller's responsibility — the agent treats an empty return as "nothing
	// to add" and never blocks the loop on it.
	contextProviderFn func(ctx context.Context, sessionID string) string
	// externalSlash handles slash commands the agent does not know (plugin
	// commands); see SetExternalSlashHandler.
	externalSlash ExternalSlashHandler
	// eventFn, if set, is fired (best-effort, fire-and-forget) at known
	// lifecycle moments: tool_call, compact, error. Plugins subscribe.
	eventFn func(event string, payload map[string]any)
	// rewriter, if set, is invoked once per turn against the most-recent user
	// message. The rewritten text replaces the message before the system
	// prompt is built. Errors fall back to the original message; never blocks.
	rewriter PromptRewriter
	// compactor, when set, owns the compaction strategy. When nil the agent
	// falls back to its legacy single-LLM-call summary path. Stored as an
	// atomic.Pointer because checkBudget reads it from the hot Run() loop
	// without taking a.mu (the path can fire while buildRequest already
	// holds RLock — RWMutex isn't reentrant, so RLocking again would
	// deadlock with a concurrent SetCompactor caller waiting for Lock).
	// The boxed struct lets us atomic-swap a Go interface (two-word value
	// — not safe under a plain field read).
	compactor atomic.Pointer[compactorBox]
	// useCompactor is an atomic Bool because checkBudget reads it from the
	// same hot path that motivated the compactor pointer. SetCompactor
	// writes it.
	useCompactor       atomic.Bool
	compactionInFlight atomic.Bool

	// running is true while the agent loop (Run) is executing a turn.
	// Set at entry, cleared on exit via defer. Gateway dispatch and TUI
	// use this to block commands that would interrupt a running agent
	// (goal changes, steering, forks — /stop and /estop bypass).
	running atomic.Bool

	// userInputObserver, if set, is invoked once per Run with the raw user
	// input before scanners or rewriter. Used by the frustration detector
	// (and anything else that wants a non-blocking peek). Best-effort:
	// panics are recovered. Stored as atomic.Pointer so Run can read it
	// without holding a.mu (which the setter takes).
	userInputObserver atomic.Pointer[userInputObserverBox]

	// flowStore, if set, persists agent state when the loop hits
	// maxSteps so a follow-up alarm can resume the task. Nil-safe —
	// when unset, max-steps exits with EventError as before.
	flowStore FlowStore
	// flowAlarmSink, if set, is called when a checkpoint succeeds so
	// the wiring layer can schedule an alarm that picks up the flow.
	// Decoupled so the agent doesn't depend on automation.AlarmClock
	// directly.
	flowAlarmSink func(state *FlowState)

	// receipts is the cryptographic tool-call audit chain (§7.1
	// Emergency Controls). Always allocated. Append happens on every
	// tool dispatch; VerifyChain proves no entries were edited after
	// the fact.
	receipts *ReceiptChain

	// autoMode governs autonomous execution behavior (safe/yolo/auto).
	// When non-nil and Level == AutonomyAuto, the agent loads plans,
	// batches clarifying questions, and executes phases autonomously.
	// Set via SetAutoMode; nil means legacy behavior.
	autoMode *AutoMode

	// seqEnabled toggles sequential multi-item processing (§8.6.1).
	// When true, the agent decomposes user input into discrete work
	// items and processes them one at a time via the sequential
	// processor. Toggled by /think slash command.
	sequentialExecution *sequentialExecution
	seqEnabled          bool
	// thinkingLevel controls the model's extended thinking budget.
	// Valid values: off, minimal, low, medium, high, x-high.
	thinkingLevel string
	// thinkingBudgetTokens overrides the level's token budget when > 0
	// (config thinking.budget_tokens).
	thinkingBudgetTokens int
	// mode tracks the current plan/build mode. "plan" means
	// analysis-only; "build" (default) allows execution.
	mode string
	// thinkConfig governs preamble streaming before tool calls.
	// When Enabled, the agent emits a short natural-language preamble
	// via the event callback before every tool execution.
	thinkConfig ThinkConfig
	// classifier is the content classifier for pre-action reflection
	// (§8.6.2). Allocated once, reused across turns.
	classifier *ContentClassifier
	// toolInventory tracks available tool affordances for modality
	// decisions. Updated when tools are registered.
	toolInventory *ToolInventory

	// queueState holds the current sequential processing queue state
	// for the TUI Queue pane to display. Written by runSequential,
	// read by the API handler. Protected by mu.
	queueState               *QueueState
	verificationObservations verificationObservations

	// postWriteVerifier checks files written by tool calls for
	// well-formedness (Batch G2). Optional; nil disables. Separate
	// mutex from a.mu so the hot path isn't extended.
	verifierMu        sync.RWMutex
	postWriteVerifier PostWriteVerifier

	// reflector runs Reflexion-class self-correction (paper #51
	// AlphaGRPO recipe). On a failed tool result it produces a
	// structured "you tried X, it failed because Y, try Z" note
	// that gets injected as a system message before the next model
	// call. Optional; nil disables. Shares verifierMu since both
	// hook into the same post-tool-batch site.
	reflector Reflector
	// reflectionBudget caps how many reflection notes we inject per
	// turn (one tool batch can have many failures; we don't want to
	// flood the next prompt). 2 is the default; 0 disables.
	reflectionBudget int

	// hallucinationScanner annotates the assembled response with
	// [?] markers after unverified identifier references (Batch G3).
	// Optional; nil disables. Uses a.mu since reads happen on the
	// post-stream path that already holds the lock.
	hallucinationScanner HallucinationScanner

	// bookmarkStore persists user bookmarks for session recall (§7.4).
	// Optional; nil disables. Wired by cmd/overkill via
	// SetSessionBookmarkStore when a PostgreSQL connection is available.
	bookmarkStore SessionBookmarkStore

	// stopCh is closed when an external estop fires. The streaming
	// loop selects on it alongside ctx.Done() so an estop interrupts
	// in-flight tool dispatch as fast as cancellation.
	stopMu sync.Mutex
	stopCh chan struct{}

	// streamCancel is set when Stream() is called, wrapping the caller's
	// context with WithCancel. Interrupt() calls it to abort the current
	// stream. No-op when nil (no stream running).
	streamMu     sync.Mutex
	streamCancel context.CancelFunc

	// modelRouter, if set, is invoked at the start of each Run with a
	// classification of the user input + history. The returned model ID
	// replaces a.model for that turn only. Failures fall back to the static
	// model. See SetModelRouter.
	modelRouter atomic.Pointer[modelRouterBox]

	// usageObserver, if set, is fired after each step with the per-call
	// token usage. Wired by cmd/overkill to feed cost.Tracker.Record().
	// Best-effort: panics are recovered. atomic.Pointer for the same
	// reason as userInputObserver.
	usageObserver atomic.Pointer[usageObserverBox]

	// promptCompressor, if set, is invoked on the assembled system prompt
	// when token utilization is high (>= compressTrigger). Failures fall
	// back to the original prompt; never blocks Run().
	promptCompressor PromptCompressor
	compressTrigger  float64       // utilization fraction; default 0.7
	compressTimeout  time.Duration // per-call compressor deadline; 0 = 8s

	// skillRegistry, if set, contributes an "Active skills:" section to the
	// system prompt every turn. See skills_prompt.go for selection rules.
	skillRegistry *skills.Registry

	// memoryRetriever, if set, is consulted each turn for top-K memories
	// relevant to the latest user message. The result renders into the
	// system prompt between skills and personality. Best-effort: errors,
	// panics, and timeouts never block the turn (see renderMemorySection).
	memoryRetriever MemoryRetriever

	// personalityProviderFn, if set, returns a personality directive block
	// appended to the system prompt each turn. Separate from contextProviderFn
	// because personality is a long-lived character directive, while context
	// is per-turn factual (git status, jira ticket). Errors/panics are
	// recovered; empty return means "no personality directive this turn".
	personalityProviderFn func() string

	// soulPath, if set, names the user-edited soul.md re-read every turn so
	// edits apply without restarting the session. See SetSoulFile.
	soulPath string

	// spendLedger, if set, gates every model call on configured dollar
	// limits and records each call's usage. See SetSpendLedger.
	spendLedger atomic.Pointer[spendLedgerBox]

	// modeLevel is the autonomy level last selected by configuration or an
	// interactive mode change, reported by ModeState when no AutoMode
	// controller is installed (supervised, full, readonly).
	modeLevel string
	// configuredLevel is the trusted configuration level; leaving plan mode
	// with "build" restores it.
	configuredLevel string

	// diagEscalator climbs the 10-tier diagnostic ladder (§4.13) on each
	// agent step error. Lazily constructed by emitRecovery; per-session
	// state.
	diagEscalator *diagnosticEscalator

	// sessionCancel parent every background goroutine the
	// agent spawns (auto-compaction, lifecycle workers). Shutdown()
	// cancels sessionCtx so leaked goroutines wind down promptly. Set
	// in New(); never replaced.
	sessionCtx    context.Context
	sessionCancel context.CancelFunc
	afterTurnMu   sync.Mutex
	afterTurnDone chan struct{}

	// forkFn, if set, is called by Fork() to create a session branch.
	// Wired by the cmd layer to session.PostgresStore.Clone. Nil means
	// Fork() returns an error.
	forkFn func(ctx context.Context, parentID, name string) (newID string, err error)

	// checkpointSnapshotter, if set, is invoked automatically before
	// destructive tool calls so the user always has a rollback target.
	// §4.8: "AI WILL delete features, AI WILL go rogue — git is the
	// safety net." Nil-safe.
	checkpointSnapshotter CheckpointSnapshotter

	// checkpointManager handles explicit user-facing /snapshot and
	// /rollback commands via the gateway. Uses git under the hood.
	// Nil-safe — when unset, slash commands return "not configured".
	checkpointManager *CheckpointManager
	// btw holds the latest /btw side exchange and its limits (btw.go).
	btw btwState

	// learningRecorder receives a class key on each Run() that succeeds
	// after a prior Run() failed with the same class — the "I recovered
	// from this" signal (§6.2). Nil-safe.
	learningRecorder LearningRecorder
	// lastErrorClass holds the diagnostic class from the most recent
	// emitRecovery. Consumed (and cleared) by the next successful Run().
	lastErrorClass string

	// learningStore persists user corrections and retrieves them for
	// injection into the system prompt (§6.5). Nil-safe — when unset,
	// correction recording and retrieval are no-ops.
	learningStore *learning.Store

	// memoryArchiver, if set, receives each evicted message during
	// Compact so the original full-text survives in cold storage and
	// can be retrieved later via memory_search (master plan §6.1
	// hot/cold paging). Nil-safe — archive failures never block
	// compaction.
	memoryArchiver MemoryArchiver

	// lastPreCompactAt throttles the §4.4 pre-compaction checkpoint
	// at ≈48% so we don't compact more than once per minute even
	// when the user is firing back-to-back big tasks. Zero value =
	// never pre-compacted.
	lastPreCompactAt time.Time

	// beatRecorder fires §6.3 relationship milestones from inside
	// the hot path. Nil-safe — see recordBeat helper.
	beatRecorder BeatRecorder

	// responseFilter transforms the assembled assistant content
	// before it's committed to history (§4.10 sycophancy reducer).
	// Nil-safe; runs once per turn, post-stream.
	responseFilter ResponseFilter

	// completionEmitter, if set, receives a CompletionEvent when every
	// Run() exits (§8.7.2). Nil-safe — absent emitter is a no-op.
	completionEmitter *events.Emitter
	// costTracker, if set, is queried at session end to populate
	// CompletionEvent.CostUSD. When nil, cost is reported as 0.
	costTracker cost.Tracker

	// flightRecorder is the journal's append-only flight recorder (§4.19).
	// When set, every user input, agent reply, and tool call is logged to
	// ~/.overkill/journal/raw/ as JSONL. Nil-safe — absent recorder is a
	// no-op during Run(). Set via SetFlightRecorder.
	flightRecorder *journal.FlightRecorder

	// featureManager gates prompt sections behind feature flags (P1).
	// Nil-safe — when unset, all features are treated as enabled.
	featureManager *features.Manager

	// readCache caches file reads for speculative tool execution (P2).
	// Nil-safe — when unset, file reads go directly to disk.
	readCache *speculative.ReadCache

	// extensionsManager tracks loaded extensions for prompt rendering (P2).
	// When nil, no extension set is available (safe default).
	extensionsManager ExtensionsManager

	// subagentManager tracks active sub-agents for the TUI subagent panel.
	// When nil, sub-agent listing is disabled (safe default).
	subagentManager SubagentManager

	// inputClassifier, if set, is called to classify raw user input before
	// the agent loop. Nil-safe — unset means all input is treated as NL.
	inputClassifier func(string) InputKind

	// goalStore persists standing objectives per session. When set, the
	// active goal is injected into the system prompt every turn. Nil-safe
	// — when unset, goal features are not available.
	goalStore *GoalStore

	// sessionMetrics accumulates per-Run stats for drift detection (P3).
	sessionMetrics sessionMetrics

	// speculation, if set, predicts the next action after a turn
	// completes (idle-time speculative execution). See speculation.Engine.
	speculation *speculation.Engine
	// bootNotice is appended to the system prompt for bootNoticeTurns
	// completed turns (see SetBootNotice).
	bootNotice      string
	bootNoticeTurns int
	// autoMemory, if set, extracts durable facts from the transcript
	// on AfterTurn (port from Claude Code's extractMemories).
	autoMemory          *automemory.Extractor
	autoMemoryMessages  int
	autoMemoryProcessed int

	// completionAuditor, if set, verifies agent output against claims
	// after task completion (anti-lazy-LLM). Runs build, tests, git diff,
	// and optional sub-agent semantic verification.
	completionAuditor *audit.Auditor
}

// sessionMetrics tracks per-session stats for drift detection (P3).
// Reset on each new session; aggregated by cmd/overkill on session end.
type sessionMetrics struct {
	mu                sync.Mutex
	toolCalls         int
	errors            int
	recoveries        int
	turns             int
	totalTurnDuration time.Duration
}

// SetSpeculation enables idle-time speculative execution.
func (a *Agent) SetSpeculation(e *speculation.Engine) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.speculation = e
}

// Speculation returns the idle-time speculation engine, or nil when none is
// attached. The engine predicts the next request after a turn ends, so its
// result is read after the turn stream has closed (RPC speculation.next).
func (a *Agent) Speculation() *speculation.Engine {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.speculation
}

// SetCompletionAuditor wires the anti-lazy-LLM completion auditor.
// Pass nil to disable. The auditor is invoked after Run() completes
// in auto/build mode to verify the agent actually did what it claimed.
func (a *Agent) SetCompletionAuditor(aud *audit.Auditor) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.completionAuditor = aud
}

// RunCompletionAudit takes a pre-task snapshot and a set of claims
// about what the agent accomplished, and verifies them against
// the current repo state. Returns nil when no auditor is wired.
func (a *Agent) RunCompletionAudit(ctx context.Context, pre *audit.Snapshot, claims []audit.Claim) *audit.Report {
	a.mu.RLock()
	auditor := a.completionAuditor
	a.mu.RUnlock()
	if auditor == nil {
		return nil
	}
	return auditor.Audit(ctx, pre, claims)
}

// AuditAndRetry runs the completion audit and, if it fails, compacts
// the conversation, injects the audit findings as revision context,
// and retries agent.Run(). Returns the audit report + any retry error.
// Max 3 retries to prevent infinite loops.
func (a *Agent) AuditAndRetry(ctx context.Context, pre *audit.Snapshot, claims []audit.Claim, input string) (*audit.Report, error) {
	const maxRetries = 3

	report := a.RunCompletionAudit(ctx, pre, claims)
	if report == nil || report.Passed {
		return report, nil
	}

	// Emit event so user sees what's happening.
	if a.eventFn != nil {
		a.eventFn("audit", map[string]any{
			"phase":    "retry",
			"findings": len(report.Findings),
			"passed":   false,
		})
	}

	for i := 0; i < maxRetries; i++ {
		revision := report.ToRevisionPrompt()
		if revision == "" {
			return report, nil
		}

		// Inject audit findings and retry.
		retryInput := fmt.Sprintf("%s\n\n## Audit Findings (retry %d/%d)\n%s", input, i+1, maxRetries, revision)
		if _, err := a.Run(ctx, retryInput); err != nil {
			return report, fmt.Errorf("audit retry %d: %w", i+1, err)
		}

		// Re-audit after retry.
		report = a.RunCompletionAudit(ctx, pre, claims)
		if report == nil || report.Passed {
			return report, nil
		}
	}

	return report, fmt.Errorf("audit: failed after %d retries", maxRetries)
}

// SetAutoMemory enables post-turn memory extraction.
func (a *Agent) SetAutoMemory(e *automemory.Extractor) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e != nil {
		e.SetUsageObserver(func(ctx context.Context, model string, usage providers.Usage) error {
			recordSpend(ctx, model, usage)
			err := recordGoalUsage(ctx, usage)
			if obs := a.usageObserver.Load(); obs != nil && (usage.InputTokens > 0 || usage.OutputTokens > 0) {
				func() { defer func() { _ = recover() }(); obs.fn(model, usage) }()
			}
			return err
		})
	}
	a.autoMemory = e
}

// DiscardSpeculation cancels any running speculation (called when
// the user sends a new message).
func (a *Agent) DiscardSpeculation() {
	a.mu.RLock()
	spec := a.speculation
	a.mu.RUnlock()
	if spec != nil {
		spec.Discard()
	}
}

// Done is closed when the agent is shut down. Lets out-of-package observers
// (event forwarders, bus subscribers) release resources with the session.
func (a *Agent) Done() <-chan struct{} {
	if a == nil || a.sessionCtx == nil {
		return nil
	}
	return a.sessionCtx.Done()
}

// SetBootNotice appends text to the system prompt for the next `turns`
// completed turns (e.g. the §4.16 recalibration probe after a model swap).
// Empty text or turns <= 0 clears it.
func (a *Agent) SetBootNotice(text string, turns int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if text == "" || turns <= 0 {
		a.bootNotice, a.bootNoticeTurns = "", 0
		return
	}
	a.bootNotice, a.bootNoticeTurns = text, turns
}

// BootNotice returns the active boot notice ("" when none or expired).
func (a *Agent) BootNotice() string { return a.bootNoticeSection() }

func (a *Agent) bootNoticeSection() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.bootNoticeTurns <= 0 {
		return ""
	}
	return a.bootNotice
}

func (a *Agent) consumeBootNoticeTurn() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bootNoticeTurns > 0 {
		a.bootNoticeTurns--
		if a.bootNoticeTurns == 0 {
			a.bootNotice = ""
		}
	}
}

// SessionMetrics returns a snapshot of the current session's metrics.
func (a *Agent) SessionMetrics() (toolCalls int, errors int, recoveries int, turns int, totalTurnDuration time.Duration) {
	if a == nil {
		return
	}
	a.sessionMetrics.mu.Lock()
	defer a.sessionMetrics.mu.Unlock()
	return a.sessionMetrics.toolCalls, a.sessionMetrics.errors, a.sessionMetrics.recoveries, a.sessionMetrics.turns, a.sessionMetrics.totalTurnDuration
}

// PromptCompressor is the small interface the agent calls before assembling
// each turn's system prompt. compaction.PromptCompressor satisfies this via
// a thin shim defined in cmd/overkill (kept here so the agent stays free of
// the compaction → providers import chain on this code path).
type PromptCompressor interface {
	Compress(ctx context.Context, prompt string) (compressed string, savedTokens int, err error)
}

// SetPromptCompressor wires the compressor + trigger threshold (utilization
// fraction). threshold <= 0 defaults to 0.7. Pass nil to disable.
func (a *Agent) SetPromptCompressor(c PromptCompressor, threshold float64) {
	a.mu.Lock()
	a.promptCompressor = c
	if threshold <= 0 {
		threshold = 0.7
	}
	a.compressTrigger = threshold
	a.mu.Unlock()
}

// SetUsageObserver wires a callback fired after every step with the
// per-step token usage. Pass nil to clear.
func (a *Agent) SetUsageObserver(fn func(modelID string, usage providers.Usage)) {
	if fn == nil {
		a.usageObserver.Store(nil)
		return
	}
	a.usageObserver.Store(&usageObserverBox{fn: fn})
}

// SetAutoMode configures autonomous execution behavior. Pass a level string
// ("safe", "yolo", "auto") to enable; pass "" or "supervised" for legacy
// behavior. Auto mode loads plan files, batches upfront questions, and
// chains phases without human input. "readonly" independently denies mutating
// tool calls; other levels do not install an approval policy or OS sandbox.
func (a *Agent) SetAutoMode(level string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.configuredReadonly.Store(level == "readonly")
	a.planReadonly.Store(false)
	a.configuredLevel = level
	a.mode = ""
	a.setAutoModeLocked(level)
}

// Interactive mode changes cannot clear the trusted configuration ceiling.
func (a *Agent) setInteractiveAutoMode(level string, planning bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.planReadonly.Store(planning)
	if planning {
		a.mode = "plan"
	} else {
		a.mode = "build"
	}
	a.setAutoModeLocked(level)
}

func (a *Agent) setAutoModeLocked(level string) {
	a.modeLevel = level
	switch level {
	case "safe", "yolo", "auto":
		a.autoMode = NewAutoMode(level)
		if level == "auto" {
			a.autoMode.SetSelfEval(NewSelfEvaluateLoop(nil, a.recovery, nil))
		}
	default:
		a.autoMode = nil
	}
}

// SetThinkingLevel sets the extended thinking budget for the model.
// Valid values: off, minimal, low, medium, high, x-high.
// The value is passed through to the provider's request builder;
// providers that don't support thinking silently ignore it.
func (a *Agent) SetThinkingLevel(level string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.thinkingLevel = level
}

// SetThinkingBudgetTokens sets the thinking token budget override
// (0 = use the level's default budget).
func (a *Agent) SetThinkingBudgetTokens(n int) {
	if n < 0 {
		n = 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.thinkingBudgetTokens = n
}

// ThinkingBudgetTokens returns the thinking token budget override.
func (a *Agent) ThinkingBudgetTokens() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.thinkingBudgetTokens
}

// ThinkingLevel returns the current thinking level setting.
func (a *Agent) ThinkingLevel() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.thinkingLevel
}

// Mode returns the current plan/build mode. Defaults to "build" if unset.
// Plan read-only mode (from /plan or ApplyMode("plan")) always reports "plan".
func (a *Agent) Mode() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.planReadonly.Load() {
		return "plan"
	}
	if a.mode == "" {
		return "build"
	}
	return a.mode
}

// SetMode sets the agent's plan/build mode.
func (a *Agent) SetMode(m string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mode = m
}

// AutoMode returns the current auto-mode controller, or nil if disabled.
func (a *Agent) AutoMode() *AutoMode {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.autoMode
}

// usageObserverBox wraps the func so it can be stored in atomic.Pointer
// (which only accepts concrete struct pointers, not bare func values).
type usageObserverBox struct {
	fn func(modelID string, usage providers.Usage)
}

// ModelRouter is the small interface the agent calls into to pick a model.
// SmartRouter (internal/routing) satisfies a thin adapter; tests inject a fake.
type ModelRouter interface {
	// PickModel returns the model ID to use for this turn given a routing
	// snapshot. Implementations should be fast (<10ms) — they sit on the
	// hot path of every user message.
	PickModel(snap RouteSnapshot) (modelID string, reason string, ok bool)
}

// RouteSnapshot is the data the router sees per Run. Kept tiny so we can
// avoid importing the routing package from agent (one-way deps).
type RouteSnapshot struct {
	UserInput      string
	HistoryLen     int
	ToolCallCount  int
	HasAttachments bool
}

// SetModelRouter wires a per-turn model picker. Pass nil to disable.
func (a *Agent) SetModelRouter(r ModelRouter) {
	if r == nil {
		a.modelRouter.Store(nil)
		return
	}
	a.modelRouter.Store(&modelRouterBox{ModelRouter: r})
}

// SetInputClassifier wires a function that classifies raw user input into
// shell vs NL vs ambiguous. Pass nil to clear (all input treated as NL).
func (a *Agent) SetInputClassifier(fn func(string) InputKind) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.inputClassifier = fn
}

// ClassifyInput runs the installed classifier against raw input. When no
// classifier is set, returns InputKindNL (everything is natural language).
func (a *Agent) ClassifyInput(raw string) InputKind {
	a.mu.RLock()
	fn := a.inputClassifier
	a.mu.RUnlock()
	if fn == nil {
		return InputKindNL
	}
	return fn(raw)
}

// modelRouterBox wraps the interface so it can be stored in
// atomic.Pointer (which only takes concrete pointer types).
type modelRouterBox struct{ ModelRouter }

// SetUserInputObserver wires a callback fired once per Run with the user's
// raw text. Pass nil to clear.
func (a *Agent) SetUserInputObserver(fn func(input string)) {
	if fn == nil {
		a.userInputObserver.Store(nil)
		return
	}
	a.userInputObserver.Store(&userInputObserverBox{fn: fn})
}

// userInputObserverBox: same box pattern as usageObserverBox.
type userInputObserverBox struct {
	fn func(input string)
}

// SetFlowStore wires durable flow checkpointing. When set, hitting
// maxSteps mid-stream saves the agent's state via the store and
// invokes the alarm sink (if also configured) so a follow-up alarm
// can resume the task. Pass nil to disable — max-steps exits as
// EventError, no checkpoint persisted.
func (a *Agent) SetFlowStore(store FlowStore, alarmSink func(*FlowState)) {
	a.mu.Lock()
	a.flowStore = store
	a.flowAlarmSink = alarmSink
	a.mu.Unlock()
}

// SetLearningStore wires the correction learning store (§6.5). When set,
// the agent queries for relevant past corrections before each Run() and
// records new corrections after successful turns. Pass nil to disable.
func (a *Agent) SetLearningStore(store *learning.Store) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.learningStore = store
}

// EStop broadcasts an emergency-stop to every in-flight run loop on
// this agent. The streaming/react paths select on the channel and
// abort within the next loop iteration (typically <1s for tool calls,
// instantaneous for token streaming). Idempotent — subsequent calls
// after the channel is closed are no-ops.
func (a *Agent) EStop() {
	if a == nil {
		return
	}
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	select {
	case <-a.stopCh:
		// already stopped; nothing to do
	default:
		close(a.stopCh)
	}
}

// Interrupt cancels the currently running stream for this agent by
// cancelling the per-stream context. Safe to call from any goroutine.
// No-op if no stream is running. Unlike EStop (which halts ALL future
// runs), Interrupt only cancels the in-flight turn — subsequent runs
// proceed normally.
func (a *Agent) Interrupt() {
	if a == nil {
		return
	}
	a.streamMu.Lock()
	defer a.streamMu.Unlock()
	if a.streamCancel != nil {
		a.streamCancel()
		a.streamCancel = nil
	}
}

// Steer queues a guidance message for mid-run injection into the
// agent loop. The message is appended to the SteeringQueue and will
// be drained into history between tool iterations. Returns a
// confirmation string.
func (a *Agent) Steer(msg string) string {
	if a == nil {
		return "steering not available: nil agent"
	}
	a.mu.RLock()
	sq := a.steering
	a.mu.RUnlock()
	if sq == nil {
		return "steering queue not available"
	}
	sq.Append(msg)
	return fmt.Sprintf("steering queued: %s", msg)
}

// StopCh exposes the estop channel for the streaming loop. Receiving
// on the returned channel signals "stop now"; the channel is closed
// on EStop.
func (a *Agent) StopCh() <-chan struct{} {
	if a == nil {
		// Return a never-closing channel for nil agents so callers
		// don't have to nil-check before selecting.
		return make(chan struct{})
	}
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	return a.stopCh
}

// ResetStop replaces the stop channel after an estop, so the agent
// can resume serving new runs. Called by Shutdown / Reconfigure paths
// when the wiring layer decides the agent is healthy again.
func (a *Agent) ResetStop() {
	if a == nil {
		return
	}
	a.stopMu.Lock()
	defer a.stopMu.Unlock()
	// Only replace if the current channel is closed — replacing an
	// open channel would leave any prior receivers blocked.
	select {
	case <-a.stopCh:
		a.stopCh = make(chan struct{})
	default:
		// still open, nothing to do
	}
}

// Receipts returns the cryptographic tool-call audit chain. Snapshot
// is a copy — safe for external persistence or display.
func (a *Agent) Receipts() []Receipt {
	if a == nil || a.receipts == nil {
		return nil
	}
	return a.receipts.Snapshot()
}

// RestoreHistory replaces the agent's in-memory history with the
// supplied messages. Used by flow resume to re-hydrate the conversation
// before continuing from a checkpoint. Caller owns the slice; we copy
// to avoid sharing the underlying array with the resume orchestrator.
func (a *Agent) RestoreHistory(history []providers.Message) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.history = append([]providers.Message(nil), history...)
}

// FireSessionStart fires the on_session_start hook (master plan §6.3). Safe
// to call repeatedly; Run and Stream fire it on the first admitted turn.
func (a *Agent) FireSessionStart(ctx context.Context) {
	if a == nil || a.hooks == nil {
		return
	}
	a.hookStartOnce.Do(func() {
		_, _ = a.hooks.Fire(ctx, hooks.OnSessionStart, hooks.Event{
			SessionID: a.SessionID(),
		})
	})
}

// FireSessionEnd fires on_session_end once per agent lifetime. Shutdown gives
// user-defined cleanup scripts a bounded context independent of a cancelled turn.
func (a *Agent) FireSessionEnd(ctx context.Context) {
	if a == nil || a.hooks == nil {
		return
	}
	a.hookEndOnce.Do(func() {
		_, _ = a.hooks.Fire(ctx, hooks.OnSessionEnd, hooks.Event{
			SessionID: a.SessionID(),
		})
	})
}

// HistoryCompactor abstracts the compaction strategy used by Agent.Compact.
// Tiny on purpose — keeps the agent free of the compaction package import.
type HistoryCompactor interface {
	Compact(ctx context.Context, msgs []providers.Message, model string, maxTokens int) (compactedMsgs []providers.Message, summary string, err error)
}

// SetCompactor installs a compaction strategy. When use is false the agent
// keeps its in-built ad-hoc compaction path even if c is non-nil — handy as a
// kill switch. Pass (nil, false) to revert to the legacy path.
func (a *Agent) SetCompactor(c HistoryCompactor, use bool) {
	if a == nil {
		return
	}
	if c == nil {
		a.compactor.Store(nil)
	} else {
		a.compactor.Store(&compactorBox{HistoryCompactor: c})
	}
	a.useCompactor.Store(use && c != nil)
}

// compactorBox wraps the HistoryCompactor interface so it can be stored
// atomically. Storing a bare interface in atomic.Pointer is impossible —
// atomic.Pointer wants a concrete pointer type.
type compactorBox struct{ HistoryCompactor }

// PromptRewriter is implemented by anything that can transform a user prompt
// before the agent ships it to the model. The agent itself does not depend on
// the rewriter package — a tiny interface here keeps the import graph clean.
type PromptRewriter interface {
	RewritePrompt(ctx context.Context, text string) (string, error)
}

// SetRewriter installs the prompt rewriter middleware. Pass nil to disable.
func (a *Agent) SetRewriter(r PromptRewriter) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rewriter = r
}

type Config struct {
	Provider    providers.Provider
	Tools       *tools.Registry
	Compressors *tools.CompressorRegistry
	Hooks       *hooks.Registry
	Scanners    []security.Scanner
	Tokenizer   *tokenizer.Estimator
	Forethinker *Forethinker
	Steering    *SteeringQueue
	SpecDriver  *SpecDriver
	Model       string
	MaxTokens   int
	// ContextWindow is the total model context capacity; MaxTokens caps output.
	// Zero keeps the legacy MaxTokens-based budget estimator behavior.
	TokenLimits           providers.TokenLimitResolver
	ContextWindow         int
	SystemPrompt          string
	InstructionSource     *instructions.Source
	SystemPromptOverrides map[string]string // model ID → custom system prompt
	MaxSteps              int
	// DisableAtMentions requires all file reads to go through contained tools.
	DisableAtMentions bool
	// Workspace anchors @path reads; empty disables automatic file preload.
	Workspace string
	SessionID string
	// MaxToolOutputChars is the safety-net truncation limit applied to
	// every tool output before it enters history. Compressors run first;
	// if output still exceeds this limit, it is truncated with a
	// "[...truncated N chars, showing first X...]" marker. Default 8000.
	// Set to 0 to disable universal truncation.
	MaxToolOutputChars int
}

func New(cfg Config) *Agent {
	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 20
	}

	var budgetEst *BudgetEstimator
	if cfg.Tokenizer != nil {
		capacity := cfg.ContextWindow
		if capacity <= 0 {
			capacity = cfg.MaxTokens
		}
		budgetEst = NewBudgetEstimator(cfg.Tokenizer, capacity)
	}

	forethinker := cfg.Forethinker
	if forethinker == nil {
		forethinker = NewForethinker()
	}

	specDrv := cfg.SpecDriver
	if specDrv == nil {
		specDrv = NewSpecDriver()
	}

	// Session-scoped context so background goroutines (auto-compaction,
	// future async lifecycle work) can be cancelled on Shutdown without
	// having to plumb a ctx through every code path. Plain
	// context.Background() leaked goroutines when the TUI quit mid-Compact.
	sCtx, sCancel := context.WithCancel(context.Background())

	return &Agent{
		provider:              cfg.Provider,
		toolRegistry:          cfg.Tools,
		compressors:           cfg.Compressors,
		hooks:                 cfg.Hooks,
		scanners:              cfg.Scanners,
		tokenizer:             cfg.Tokenizer,
		budgetEstimator:       budgetEst,
		forethinker:           forethinker,
		steering:              cfg.Steering,
		specDriver:            specDrv,
		recovery:              NewErrorRecovery(nil),
		bus:                   NewEventBus(),
		model:                 cfg.Model,
		maxTokens:             cfg.MaxTokens,
		tokenLimits:           cfg.TokenLimits,
		systemPrompt:          cfg.SystemPrompt,
		instructionSource:     cfg.InstructionSource,
		systemPromptOverrides: cfg.SystemPromptOverrides,
		maxSteps:              maxSteps,
		disableAtMentions:     cfg.DisableAtMentions,
		mentionWorkspace:      cfg.Workspace,
		_sessionID:            cfg.SessionID,
		maxToolOutputChars:    defaultMaxToolOutput(cfg.MaxToolOutputChars),
		history:               make([]providers.Message, 0),
		allowedTools:          make(map[string]bool),
		sessionCtx:            sCtx,
		sessionCancel:         sCancel,
		receipts:              NewReceiptChain(),
		stopCh:                make(chan struct{}),
		classifier:            NewContentClassifier(),
		toolInventory:         NewToolInventory(),
	}
}

const defaultMaxToolOutputChars = 8000

// defaultMaxToolOutput returns the effective limit: 0 means disabled
// (0 → 0), otherwise the given value or the default.
func defaultMaxToolOutput(n int) int {
	if n == 0 {
		return 0 // disabled
	}
	if n > 0 {
		return n
	}
	return defaultMaxToolOutputChars
}

// Shutdown cancels the agent's session-scoped context so background
// goroutines (auto-compaction etc.) wind down. Safe to call multiple
// times. Session-end hooks receive at most five seconds in total.
func (a *Agent) Shutdown() {
	if a == nil || a.sessionCancel == nil {
		return
	}
	a.sessionCancel()
	a.afterTurnMu.Lock()
	afterTurnDone := a.afterTurnDone
	a.afterTurnMu.Unlock()
	if afterTurnDone != nil {
		<-afterTurnDone
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.FireSessionEnd(ctx)
}

// Bus returns the agent's internal event bus. Subscribers receive structured
// lifecycle events (tool_impact, budget_warning, recovery, confidence). Returns
// nil only if the agent itself is nil.
func (a *Agent) Bus() *EventBus {
	if a == nil {
		return nil
	}
	return a.bus
}

// SetRecoveryWriter installs a journal writer used by the error-recovery
// pipeline to persist lessons learned. Pass nil to disable persistence; the
// in-memory recovery report still flows through events either way.
func (a *Agent) SetRecoveryWriter(w JournalEntryWriter) {
	a.mu.Lock()
	defer a.mu.Unlock()
	// Preserve any previously-installed AlertSink + sessionID. Old code
	// replaced the whole ErrorRecovery, silently dropping a sink wired
	// by an earlier SetRecoveryAlertSink call. Wiring order in tui.go
	// (SetRecoveryAlertSink → SetRecoveryWriter) meant FireDeferralAlert
	// never fired in practice.
	var prevSink AlertSink
	var prevSessionID string
	if a.recovery != nil {
		prevSink = a.recovery.sink
		prevSessionID = a.recovery.sessionID
	}
	a.recovery = NewErrorRecovery(w)
	if prevSink != nil {
		a.recovery.SetAlertSink(prevSink, prevSessionID)
	}
}

// SetRecoveryAlertSink wires an AlertSink onto the active ErrorRecovery so
// emitRecovery fires AlertTaskDeferred. Safe to call multiple times.
func (a *Agent) SetRecoveryAlertSink(s AlertSink, sessionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recovery == nil {
		a.recovery = NewErrorRecovery(nil)
	}
	a.recovery.SetAlertSink(s, sessionID)
}

// SetFlightRecorder wires the journal flight recorder (§4.19). When set, every
// user input, agent reply, and tool call is written to ~/.overkill/journal/raw/
// as append-only JSONL. Nil-safe — pass nil to disable flight recording.
func (a *Agent) SetFlightRecorder(fr *journal.FlightRecorder) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.flightRecorder = fr
}

// SetFeatureManager wires the feature-flag manager (P1). When set, the
// agent gates prompt sections behind feature flags. Pass nil to disable.
func (a *Agent) SetFeatureManager(fm *features.Manager) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.featureManager = fm
}

// SetReadCache wires the speculative read cache (P2). When set, file-read
// tool paths check the cache before hitting disk. Pass nil to disable.
func (a *Agent) SetReadCache(c *speculative.ReadCache) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.readCache = c
}

// ReadCache returns the speculative read cache, or nil when unset.
func (a *Agent) ReadCache() *speculative.ReadCache {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.readCache
}

// SetExtensionsManager wires the extensions manager (P2). When set, the
// agent renders enabled extensions into the system prompt. Pass nil to disable.
func (a *Agent) SetExtensionsManager(em ExtensionsManager) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.extensionsManager = em
}

// SetSubagentManager wires the sub-agent manager so the agent can list
// active sub-agents (for the TUI subagent panel). Pass nil to disable.
func (a *Agent) SetSubagentManager(sm SubagentManager) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.subagentManager = sm
}

// SetGoalStore wires the goal store. When set, the active goal is injected
// into the system prompt every turn. Pass nil to disable goal features.
func (a *Agent) SetGoalStore(gs *GoalStore) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.goalStore = gs
}

// SetGoal sets or updates the standing goal for the current session.
func (a *Agent) SetGoal(ctx context.Context, text string) error {
	if a.goalStore == nil {
		return fmt.Errorf("agent: goal store not wired")
	}
	return a.goalStore.Set(ctx, a.SessionID(), text)
}

// GetGoal returns the current goal text or empty string if none.
func (a *Agent) GetGoal(ctx context.Context) (string, error) {
	if a.goalStore == nil {
		return "", fmt.Errorf("agent: goal store not wired")
	}
	g, err := a.goalStore.Get(ctx, a.SessionID())
	if err != nil {
		return "", err
	}
	if g == nil {
		return "", nil
	}
	return g.Text, nil
}

// PauseGoal pauses the goal (sets active=false) for the current session.
func (a *Agent) PauseGoal(ctx context.Context) error {
	if a.goalStore == nil {
		return fmt.Errorf("agent: goal store not wired")
	}
	return a.goalStore.Pause(ctx, a.SessionID())
}

// ResumeGoal resumes the goal (sets active=true) for the current session.
func (a *Agent) ResumeGoal(ctx context.Context) error {
	if a.goalStore == nil {
		return fmt.Errorf("agent: goal store not wired")
	}
	return a.goalStore.Resume(ctx, a.SessionID())
}

// ClearGoal removes the goal for the current session.
func (a *Agent) ClearGoal(ctx context.Context) error {
	if a.goalStore == nil {
		return fmt.Errorf("agent: goal store not wired")
	}
	return a.goalStore.Clear(ctx, a.SessionID())
}

// SetCompletionEmitter wires the completion-event emitter (§8.7.2). When set,
// the emitter is called once at the end of every Run() with a populated
// CompletionEvent. Pass nil to disable. costTracker is optional; pass nil if
// per-session cost data is not available.
func (a *Agent) SetCompletionEmitter(e *events.Emitter, tracker cost.Tracker) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.completionEmitter = e
	a.costTracker = tracker
}

type RunResult struct {
	sequential  bool
	Plan        *PlanExecutionObservation `json:"plan,omitempty"`
	Response    string                    `json:"response"`
	ToolCalls   int                       `json:"tool_calls"`
	TotalTokens int                       `json:"total_tokens"`
	Steps       int                       `json:"steps"`
	Model       string                    `json:"model"`
	Blocked     bool                      `json:"blocked"`
	BlockReason string                    `json:"block_reason,omitempty"`
	Confidence  *ConfidenceAssessment     `json:"confidence,omitempty"`
}

func (a *Agent) Run(ctx context.Context, userInput string) (runResult *RunResult, runErr error) {
	// Gate: if already running, reject the call (harness should have checked).
	if a.running.Swap(true) {
		return nil, fmt.Errorf("agent: already running — wait for current turn to finish or use /stop")
	}
	defer a.running.Store(false)
	ctx, stopRun := a.stopAwareRunContext(ctx)
	defer stopRun()
	a.FireSessionStart(ctx)
	result, err := a.runAdmitted(ctx, userInput)
	if err == nil && result != nil && !result.Blocked && !result.sequential {
		a.fireAfterTurn(ctx)
	}
	return result, err
}

// runAdmitted executes under Run's admission. Sequential items reuse the
// outer admission and goal context; external callers must always use Run.
func (a *Agent) runAdmitted(ctx context.Context, userInput string) (runResult *RunResult, runErr error) {
	runStart := time.Now()
	if err := func() error {
		if isSequentialItem(ctx) {
			return nil
		}
		return a.beginFlowTurn(ctx)
	}(); err != nil {
		return nil, err
	}
	a.archivePlanObservation()
	ctx = a.observedVerificationContext(ctx)

	if obs := a.userInputObserver.Load(); obs != nil {
		func() {
			defer func() { _ = recover() }()
			obs.fn(userInput)
		}()
	}
	a.emit("user_message", map[string]any{"content": userInput, "session_id": a.SessionID()})

	// §7.5 slash commands: handle /safe, /auto, /yolo, /plan, /build
	// before entering the agent loop. Commands return an immediate response
	// and short-circuit normal processing.
	if msg, handled := a.handleHostSlash(ctx, userInput); handled {
		return &RunResult{Response: msg, Model: a.Model()}, nil
	}
	if cmd := ParseSlashCommand(userInput); cmd != nil {
		if msg, handled := a.handleSlashCommandContext(ctx, cmd); handled {
			if cmd.Command != "build" || !a.hasFreshLoadedPlan() {
				return &RunResult{Response: msg, Model: a.Model()}, nil
			}
		}
	} else if msg, handled := a.handleExternalSlash(ctx, userInput); handled {
		return &RunResult{Response: msg, Model: a.Model()}, nil
	}

	goalCtx, goalTurn, goalErr := a.beginGoalTurn(ctx)
	if goalErr != nil {
		return nil, goalErr
	}
	ctx = goalCtx
	if goalTurn != nil {
		defer goalTurn.cancel(nil)
		defer func() {
			if err := goalTurn.RecordTurnEnd(ctx, 0); err != nil {
				if runErr == nil {
					runErr = err
				} else {
					runErr = fmt.Errorf("%w; goal accounting: %v", runErr, err)
				}
			}
		}()
	}

	// §7.1 per-task complexity-based timeout: bound the rest of Run()
	// by an auto-scaled budget so simple tasks can't burn arbitrary
	// wall-clock. The caller's ctx still cancels first if shorter.
	a.mu.RLock()
	histLen := len(a.history)
	a.mu.RUnlock()
	taskBudget := taskTimeoutFor(userInput, histLen)
	taskCtx, taskCancel := context.WithTimeout(ctx, taskBudget)
	defer taskCancel()
	a.emit("task_timeout_armed", map[string]any{
		"timeout_ms": taskBudget.Milliseconds(),
		"session_id": a.SessionID(),
	})
	ctx = taskCtx

	// §4.4 pre-compaction checkpoint: if utilization is in the
	// approaching-soft-trigger band (≈48–50%) AND the user just
	// queued a large task, compact NOW so the big task runs in a
	// fresh window. Best-effort — failures emit, never block.
	a.preCompactCheck(ctx, userInput)

	// Smart model routing (master plan §5.2): per-turn model selection
	// based on input complexity. Falls back silently to the static model.
	if box := a.modelRouter.Load(); box != nil {
		a.mu.RLock()
		hist := len(a.history)
		a.mu.RUnlock()
		snap := RouteSnapshot{
			UserInput:      userInput,
			HistoryLen:     hist,
			ToolCallCount:  0, // filled in by the live loop; first turn is 0
			HasAttachments: containsAtMention(userInput),
		}
		func() {
			defer func() { _ = recover() }()
			if id, reason, ok := box.PickModel(snap); ok && id != "" {
				prev := a.Model()
				a.SetModel(id)
				if prev != id {
					a.emit("model_routed", map[string]any{
						"from":   prev,
						"to":     id,
						"reason": reason,
					})
				}
			}
		}()
	}

	for _, scanner := range a.scanners {
		result, err := scanner.Scan(userInput)
		if err != nil {
			return nil, fmt.Errorf("agent: security scan failed: %w", err)
		}
		if result.Blocked {
			return &RunResult{
				Blocked:     true,
				BlockReason: fmt.Sprintf("blocked by %s: %s", scanner.Name(), result.Findings[0].Description),
				Model:       a.Model(),
			}, nil
		}
	}

	var planErr error
	ctx, userInput, planErr = a.beginLoadedPlan(ctx, userInput)
	if planErr != nil {
		return nil, planErr
	}
	defer a.finishLoadedPlan(ctx)

	// §8.6.2 Pre-action reflection: classify content, check user model,
	// inventory tools, decide modality. Injects a modality hint into the
	// system prompt when relevant (e.g. "offer audio for this research").
	a.mu.RLock()
	reflection := a.reflectBeforeAction(userInput)
	a.mu.RUnlock()

	// §8.6.1 Sequential multi-item processing: when /think is active
	// and input contains 2+ work items, decompose and process one at a time.
	a.mu.RLock()
	seq := a.seqEnabled
	a.mu.RUnlock()
	if seq && len(sequentialItems(userInput)) >= 2 && ctx.Value(loadedPlanKey{}) == nil {
		return a.runSequential(ctx, userInput, reflection)
	}

	// The shared request builder adds a current capability-aware modality hint
	// for Run and Stream, without mutating the session's system prompt.

	a.beginDigestTurn()
	a.mu.Lock()
	a.history = append(a.history, providers.Message{
		Role:    "user",
		Content: userInput,
	})
	a.autoMemoryMessages++
	a.mu.Unlock()

	// §4.19 journal: record user input to flight recorder. Best-effort —
	// failure here never blocks the agent loop.
	a.recordFlight(journal.EntryUserInput, userInput)

	// Pre-load any files the user referenced with @path so the model has
	// their contents in-context without needing to call a tool.
	if attached := func() string {
		if isSequentialItem(ctx) {
			return sequentialSource(ctx)
		}
		return a.loadInputMentions(ctx, userInput)
	}(); attached != "" {
		a.appendMessage(providers.Message{
			Role: "system",
			Content: func() string {
				if isSequentialItem(ctx) {
					return attached
				}
				return "files referenced via @path:\n" + attached
			}(),
		})
	}

	if a.specDriver != nil && a.specDriver.IsEnabled() && a.specDriver.ShouldSpec(userInput) {
		a.appendMessage(providers.Message{
			Role:    "system",
			Content: a.specDriver.BuildSpecPrompt(userInput),
		})
	}

	// §6.5 learning: inject relevant past corrections into conversation
	// so the model knows about user preferences before responding.
	a.injectLearningCorrections(userInput)

	a.resetLoops()
	result := &RunResult{
		Model: a.Model(),
	}

	for step := 0; step < a.maxSteps; step++ {
		select {
		case <-ctx.Done():
			a.checkpointContextExit(ctx, userInput, step, "cancelled_by_user")
			return nil, fmt.Errorf("agent: context cancelled: %w", ctx.Err())
		default:
		}

		// Compact before constructing a provider request, then enforce capacity.
		if err := a.checkBudget(ctx); err != nil {
			if ctx.Err() != nil {
				a.checkpointContextExit(ctx, userInput, step, "cancelled_by_user")
			}
			return nil, err
		}

		stepResult, err := a.step(ctx)
		if err != nil {
			if ctx.Err() != nil {
				a.checkpointContextExit(ctx, userInput, step, "cancelled_by_user")
			}
			if a.hooks != nil {
				a.hooks.Fire(ctx, hooks.OnError, hooks.Event{
					Error:     err,
					SessionID: a.SessionID(),
				})
			}
			a.emitRecovery(err)
			stepErr := fmt.Errorf("agent: step %d: %w", step+1, err)
			a.emitCompletion(ctx, userInput, "failure", runStart, []string{stepErr.Error()})
			return nil, stepErr
		}

		result.Steps++
		result.ToolCalls += len(stepResult.ToolCalls)
		result.TotalTokens += stepResult.Tokens.InputTokens + stepResult.Tokens.OutputTokens
		// Track per-session metrics for drift detection (P3).
		a.sessionMetrics.mu.Lock()
		a.sessionMetrics.toolCalls += len(stepResult.ToolCalls)
		a.sessionMetrics.turns++
		a.sessionMetrics.mu.Unlock()

		if obs := a.usageObserver.Load(); obs != nil && (stepResult.Tokens.InputTokens > 0 || stepResult.Tokens.OutputTokens > 0) {
			modelID := a.Model()
			func() {
				defer func() { _ = recover() }()
				obs.fn(modelID, stepResult.Tokens)
			}()
		}

		if stepResult.Done {
			if stepResult.LoopStop != "" {
				result.Blocked = true
				result.BlockReason = stepResult.LoopStop
				result.Response = stepResult.LoopStop
				a.emitCompletion(ctx, userInput, "failure", runStart, []string{stepResult.LoopStop})
				return result, nil
			}
			if stepResult.VerificationFailure != "" {
				result.Blocked = true
				result.BlockReason = stepResult.VerificationFailure
				result.Response = stepResult.Thought
				a.emitCompletion(ctx, userInput, "failure", runStart, []string{stepResult.VerificationFailure})
				return result, nil
			}
			result.Response = stepResult.Thought
			if err := a.evaluateCompletion(ctx, userInput, result, nil); err != nil {
				a.emitCompletion(ctx, userInput, "failure", runStart, []string{err.Error()})
				return result, err
			}
			result.Confidence = a.assessTurnConfidence(userInput)
			if result.Blocked {
				a.emitCompletion(ctx, userInput, "failure", runStart, []string{result.BlockReason})
				return result, nil
			}
			// §6.2: if a prior Run failed with a known class and this one
			// completed cleanly, count it as a recovery. Self-learning's
			// "you've solved this 3 times" trigger fires from these.
			a.recordRecoverySuccess()
			// Track recoveries for drift detection (P3).
			a.sessionMetrics.mu.Lock()
			a.sessionMetrics.recoveries++
			a.sessionMetrics.mu.Unlock()
			// §6.5 learning: record a correction if the user's message
			// looks like one, so future turns benefit from the feedback.
			a.recordCorrectionIfNeeded(userInput, result.Response)
			a.emitCompletion(ctx, userInput, "success", runStart, nil)
			a.extractAutoMemory(ctx)
			return result, nil
		}
	}

	if ctx.Err() != nil {
		a.checkpointContextExit(ctx, userInput, a.maxSteps, "cancelled_by_user")
		return nil, ctx.Err()
	}
	select {
	case <-a.StopCh():
		a.checkpointInterrupt(userInput, a.maxSteps, "halted_by_estop")
		return nil, errAgentEmergencyStop
	default:
	}
	maxStepsErr := fmt.Errorf("agent: exceeded max steps (%d)", a.maxSteps)
	if err := a.checkpointRunExit(userInput, a.maxSteps, fmt.Sprintf("exceeded max steps (%d)", a.maxSteps)); err != nil {
		return nil, fmt.Errorf("flow checkpoint failed: %w", err)
	}
	a.emitCompletion(ctx, userInput, "failure", runStart, []string{maxStepsErr.Error()})
	return nil, maxStepsErr
}

// emitImpact runs the forethought assessment for a pending tool call and
// publishes a tool_impact event. Defensive — never returns or panics.
func (a *Agent) emitImpact(toolName string, input json.RawMessage) {
	a.mu.RLock()
	f := a.forethinker
	a.mu.RUnlock()
	if f == nil {
		return
	}
	defer func() { _ = recover() }()
	ia := f.Assess(toolName, input)
	if ia == nil {
		return
	}
	risk := "low"
	switch ia.RiskLevel {
	case RiskMedium:
		risk = "medium"
	case RiskHigh:
		risk = "high"
	}
	a.emit("tool_impact", map[string]any{
		"tool":           toolName,
		"risk":           risk,
		"protected":      ia.Protected,
		"affected_paths": ia.AffectedPaths,
		"reasoning":      ia.Reasoning,
		"session_id":     a.SessionID(),
	})
}

// checkBudget compacts synchronously at a turn boundary. The provider must not
// receive an oversized request while a background summary races its history.
func (a *Agent) checkBudget(ctx context.Context) error {
	if err := checkGoalBudget(ctx); err != nil {
		return err
	}
	if a.tokenLimits != nil {
		capacity, output, err := a.tokenLimits(a.Model())
		if err != nil {
			return fmt.Errorf("agent: token limits: %w", err)
		}
		a.mu.Lock()
		a.maxTokens = output
		if a.budgetEstimator != nil {
			a.budgetEstimator.maxTokens = capacity
		}
		a.mu.Unlock()
	}
	if a.budgetEstimator == nil {
		return nil
	}
	report := a.BudgetReport()
	if report == nil || !report.ShouldWarn {
		return nil
	}
	a.emit("budget_warning", map[string]any{
		"utilization": report.Utilization, "total_estimate": report.TotalEstimate,
		"max_tokens": report.MaxTokens, "should_compact": report.ShouldCompact,
		"session_id": a.SessionID(),
	})
	var compactErr error
	if report.ShouldCompact && a.useCompactor.Load() && a.compactor.Load() != nil && a.compactionInFlight.CompareAndSwap(false, true) {
		func() {
			defer a.compactionInFlight.Store(false)
			compactCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			res, err := a.Compact(compactCtx)
			compactErr = err
			if err != nil {
				a.emit("auto_compact_failed", map[string]any{"error": err.Error()})
			} else if res != nil {
				a.emit("auto_compacted", map[string]any{"tokens_before": res.TokensBefore, "tokens_after": res.TokensAfter})
			}
		}()
		report = a.BudgetReport()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if report != nil && report.HardExceeded {
		if compactErr != nil {
			return fmt.Errorf("agent: context budget exceeded (%d/%d estimated tokens); compaction failed: %w", report.TotalEstimate, report.MaxTokens, compactErr)
		}
		return fmt.Errorf("agent: context budget exceeded (%d/%d estimated tokens); compact the conversation or choose a larger context model", report.TotalEstimate, report.MaxTokens)
	}
	return nil
}

// assessTurnConfidence scores how confident the agent should be in its own
// answer using AssessConfidence. Defensive: any panic returns nil.
func (a *Agent) assessTurnConfidence(userInput string) (out *ConfidenceAssessment) {
	a.startConfidenceObservation()
	defer func() { a.finishConfidenceObservation(out) }()
	defer func() {
		if r := recover(); r != nil {
			out = nil
		}
	}()
	a.mu.RLock()
	hist := make([]providers.Message, len(a.history))
	copy(hist, a.history)
	model := a.model
	a.mu.RUnlock()
	return AssessConfidence(userInput, hist, model)
}

// emitRecovery generates a structured recovery report and ships it through
// the event channel + journal writer (if any). Errors here are swallowed —
// the original step error is what callers see.
func (a *Agent) emitRecovery(stepErr error) {
	a.mu.RLock()
	rec := a.recovery
	hist := make([]providers.Message, len(a.history))
	copy(hist, a.history)
	a.mu.RUnlock()
	if rec == nil {
		return
	}
	defer func() { _ = recover() }()
	report := rec.Analyze(stepErr, hist)
	if report == nil {
		return
	}
	if err := rec.RecordLesson(report); err != nil {
		// Lesson persistence failing silently meant the recovery system
		// could appear empty even when reports were being analysed. Fire
		// an event so the journal + telemetry catch it.
		a.emit("recovery_write_failed", map[string]any{
			"error":      err.Error(),
			"session_id": a.SessionID(),
		})
	}
	rec.FireDeferralAlert(report)
	a.emit("recovery", map[string]any{
		"what_went_wrong": report.WhatWentWrong,
		"root_cause":      report.RootCause,
		"learning_plan":   report.LearningPlan,
		"immediate_fix":   report.ImmediateFix,
		"session_id":      a.SessionID(),
	})
	a.emit("error", map[string]any{
		"error":      stepErr.Error(),
		"session_id": a.SessionID(),
	})
	// Track errors for drift detection (P3).
	a.sessionMetrics.mu.Lock()
	a.sessionMetrics.errors++
	a.sessionMetrics.mu.Unlock()

	// §6.3 beat — first failure ever in this relationship. Recorder
	// dedups via the milestone map; this fires every call but only
	// the first-of-kind takes effect.
	a.recordBeat(BeatFirstFailure, stepErr.Error())

	// Master plan §4.13: auto-escalate the diagnostic ladder. We classify
	// the error, advance the per-class ladder, and emit a suggestion the
	// recovery report (or the human) can act on. Cheap — no LLM call, just
	// table lookup and counter increment.
	a.mu.Lock()
	if a.diagEscalator == nil {
		a.diagEscalator = newDiagnosticEscalator()
	}
	esc := a.diagEscalator
	a.mu.Unlock()
	sugg := esc.suggest(stepErr.Error())
	// Record the class so the NEXT successful Run() can fire a learning
	// signal ("the user / I recovered from a compile error"). Cleared by
	// recordRecoverySuccess on Done; overwritten by the next error.
	a.mu.Lock()
	a.lastErrorClass = sugg.Class
	a.mu.Unlock()
	a.emit("diagnostic_suggestion", map[string]any{
		"class":       sugg.Class,
		"tier":        sugg.Tier,
		"name":        sugg.Name,
		"description": sugg.Description,
		"command":     sugg.Command,
		"exhausted":   sugg.Exhausted,
		"session_id":  a.SessionID(),
	})
}

func (a *Agent) History() []providers.Message {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return a.durableHistoryLocked()
}

func (a *Agent) SetHistory(messages []providers.Message) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.history = make([]providers.Message, len(messages))
	copy(a.history, messages)
}

func (a *Agent) ClearHistory() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.history = make([]providers.Message, 0)
}

// PopLastExchange removes the last user→assistant exchange from history.
// It walks backwards from the end, finds the last "user" message, and
// truncates everything from that point onward. Returns the text of the
// removed user message ("" if nothing was removed).
func (a *Agent) PopLastExchange() string {
	a.mu.Lock()
	defer a.mu.Unlock()

	// Walk backwards to find the last user message.
	for i := len(a.history) - 1; i >= 0; i-- {
		if a.history[i].Role == "user" {
			removed := a.history[i].Content
			a.history = a.history[:i]
			return removed
		}
	}
	return ""
}

// Undo removes the last exchange from session history. If the last message
// is an assistant response, it removes that AND the user message before it.
// If the last message is a lone user message (no assistant reply yet), only
// that one is removed. Returns an error when history is too short to undo.
func (a *Agent) Undo() (string, error) {
	a.mu.RLock()
	n := len(a.history)
	a.mu.RUnlock()

	if n == 0 {
		return "", fmt.Errorf("nothing to undo — history is empty")
	}
	if n == 1 {
		return "", fmt.Errorf("nothing to undo — only one message in history")
	}

	removed := a.PopLastExchange()
	if removed == "" {
		return "", fmt.Errorf("nothing to undo — no user message found in history")
	}
	return fmt.Sprintf("Undone — removed last exchange (%q)", truncateForStatus(removed)), nil
}

// Retry replays the last user message. It removes the last exchange from
// history then re-runs the agent loop with the recovered user text, so the
// model gets a fresh shot at the same prompt.
func (a *Agent) Retry(ctx context.Context) (string, error) {
	userText := a.PopLastExchange()
	if userText == "" {
		return "", fmt.Errorf("nothing to retry — no user message found in history")
	}

	result, err := a.Run(ctx, userText)
	if err != nil {
		return "", fmt.Errorf("retry failed: %w", err)
	}
	return result.Response, nil
}

// truncateForStatus truncates a string to 60 chars for status messages.
func truncateForStatus(s string) string {
	const max = 60
	// Collapse newlines to spaces so a multi-line prompt doesn't break the
	// single-line status reply.
	flat := strings.ReplaceAll(s, "\n", " ")
	flat = strings.Join(strings.Fields(flat), " ")
	if len(flat) <= max {
		return flat
	}
	return flat[:max] + "…"
}

func (a *Agent) buildRequest(contexts ...context.Context) providers.Request {
	requestCtx := context.Background()
	if len(contexts) > 0 && contexts[0] != nil {
		requestCtx = contexts[0]
	}
	a.mu.RLock()
	msgs := make([]providers.Message, len(a.history))
	copy(msgs, a.history)
	rw := a.rewriter
	a.mu.RUnlock()

	// Rewriter middleware: pipe the most-recent user message through the
	// installed rewriter (if any). Errors and panics never block — fall back
	// to the original text. Mutations are confined to the local msgs slice
	// ONLY — we do NOT write back to a.history. Rewriting is a per-request
	// view transformation; it must not permanently alter conversation history.
	if rw != nil {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role != "user" {
				continue
			}
			func() {
				defer func() { _ = recover() }()
				ctx, cancel := context.WithTimeout(requestCtx, 5*time.Second)
				defer cancel()
				rewritten, err := rw.RewritePrompt(ctx, msgs[i].Content)
				if err == nil && rewritten != "" && rewritten != msgs[i].Content {
					msgs[i].Content = rewritten
				}
			}()
			break
		}
	}

	prompt := BuildSystemPrompt(a.systemPrompt, a.toolRegistry)
	// Skills (master plan §6.4 wire-up): always-on skills plus trigger-matched
	// skills against the latest user message render into the prompt every turn.
	// No-op when no skill registry is installed.
	var latestUser string
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			latestUser = msgs[i].Content
			break
		}
	}
	if skillBlock := a.renderSkillSection(latestUser); skillBlock != "" {
		prompt = prompt + "\n\n" + skillBlock
	}
	if hint := a.reflectBeforeAction(latestUser).ModalitySystemHint(); hint != "" {
		prompt += "\n\n" + hint
	}
	// Extensions (P2): render enabled extensions into the system prompt
	// so the model knows what plugins/skills/hooks are active.
	if extBlock := a.renderExtensionsSection(); extBlock != "" {
		prompt = prompt + "\n\n" + extBlock
	}
	if memories := func() string {
		if isSequentialItem(requestCtx) {
			return ""
		}
		return a.autoMemoryPrompt()
	}(); memories != "" {
		prompt += "\n\n" + memories
	}
	// Memory recall (master plan §6.1): top-K retrieval against latest user
	// input. Slots between skills and personality so memory is framed as
	// reference data while identity directives keep the last word.
	if memBlock := func() string {
		if isSequentialItem(requestCtx) {
			return ""
		}
		return a.renderMemorySection(requestCtx, latestUser)
	}(); memBlock != "" {
		prompt = prompt + "\n\n" + memBlock
	}
	// Personality directive (§4.16): long-lived character/tone block. Comes
	// AFTER skills so skills can't be drowned by tone instructions, and BEFORE
	// per-turn context so factual data wins when it conflicts with vibes.
	// The user's soul.md comes first so dynamic directives can refine it.
	if soul := a.soulSection(); soul != "" {
		prompt = prompt + "\n\n" + soul
	}
	if persona := a.personalitySection(); persona != "" {
		prompt = prompt + "\n\n" + persona
	}
	if notice := a.bootNoticeSection(); notice != "" {
		prompt = prompt + "\n\n" + notice
	}
	// Append plugin/host-supplied per-turn context (git status, jira ticket,
	// project conventions, etc.). The comment used to claim "the callback
	// is responsible for its own timeouts" — in practice nothing enforced
	// that, and a blocking plugin would stall every Run. Wrap in a 5s
	// budget so a misbehaving callback degrades to "no extra context" for
	// this turn instead of hanging the loop.
	pctx, pcancel := context.WithTimeout(requestCtx, 5*time.Second)
	if extra := a.providedContext(pctx); extra != "" {
		// B051: enforce a per-turn character budget on plugin context.
		// Without this, the combined output of skills + memory +
		// personality + context + goal can silently exceed the model's
		// context window, causing mid-prompt truncation.
		const maxContextChars = 4000
		if len(extra) > maxContextChars {
			extra = extra[:maxContextChars-20] + "\n\n*(truncated)*"
		}
		extra = scanInjection(a.scanners, extra)
		prompt = prompt + "\n\n" + extra
	}
	pcancel()
	// Goal injection: if a goal store is wired and an active goal exists
	// for the current session, append it to the system prompt so the model
	// keeps the standing objective in mind every turn.
	if a.goalStore != nil {
		gctx, gcancel := context.WithTimeout(requestCtx, 3*time.Second)
		if g, err := a.goalStore.Get(gctx, a.SessionID()); err == nil && g != nil && g.Active {
			prompt = prompt + "\n\n[GOAL] " + g.Text
		}
		gcancel()
	}
	// Host reference sections (introspection notes, ...). Compressible.
	if extra := a.renderPromptSections(requestCtx, false); extra != "" {
		prompt += "\n\n" + extra
	}
	// Caveman Mode (master plan §4.4): escalate bluntness as token budget
	// approaches the cap so the model voluntarily compresses its output.
	prompt = a.applyCaveman(prompt)
	// LLMLingua-style prompt compression (master plan §4.4): when budget
	// utilization is high, run the assembled prompt through a compressor
	// LLM call. Failures fall back to the original prompt silently.
	prompt = a.applyPromptCompressionCtx(requestCtx, prompt)
	// Reload scoped instructions after compression so current guidance is retained verbatim.
	prompt = a.withInstructions(prompt)
	prompt = a.withEvolutionGuidance(requestCtx, prompt)
	// Verbatim host sections (standing orders) and harness notes are added
	// after compression so they reach the model exactly as written.
	if extra := a.renderPromptSections(requestCtx, true); extra != "" {
		prompt += "\n\n" + extra
	}
	if digest := a.harnessDigestSection(); digest != "" {
		prompt += "\n\n" + digest
	}

	thinkingLevel := a.ThinkingLevel()

	return providers.Request{
		Model:         a.Model(),
		Messages:      msgs,
		Tools:         a.buildToolDefs(),
		MaxTokens:     a.maxTokens,
		SystemPrompt:  prompt,
		ThinkingLevel: thinkingLevel,

		ThinkingBudgetTokens: a.ThinkingBudgetTokens(),
	}
}

func (a *Agent) buildToolDefs() []providers.Tool {
	var toolDefs []providers.Tool
	if a.toolRegistry != nil {
		for _, name := range a.toolRegistry.List() {
			t, err := a.toolRegistry.Get(name)
			if err != nil || t == nil {
				// Registry.List returned a name the registry now refuses
				// to resolve — only happens if the registry was mutated
				// concurrently between List and Get. Skip the entry and
				// emit so the inconsistency is visible instead of
				// crashing on a nil t.Name() call below.
				a.emit("tool_registry_inconsistent", map[string]any{
					"name":  name,
					"error": fmt.Sprintf("%v", err),
				})
				continue
			}
			if a.toolHidden(t.Name()) {
				// Denied by the session's safety profile.
				continue
			}
			definition := providers.Tool{Name: t.Name(), Description: "Execute tool: " + t.Name()}
			if described, ok := t.(interface{ Description() string }); ok {
				definition.Description = described.Description()
			}
			if described, ok := t.(interface{ Schema() json.RawMessage }); ok {
				definition.Parameters = described.Schema()
			}
			toolDefs = append(toolDefs, definition)
		}
	}
	return toolDefs
}

func (a *Agent) SetModel(modelID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.model = modelID
}

// ToolNames returns the names of registered tools, used by the TUI status
// dialog. Returns an empty slice if no registry is wired.
func (a *Agent) ToolNames() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.toolRegistry == nil {
		return nil
	}
	return a.toolRegistry.List()
}

func (a *Agent) Model() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.model
}

// effectiveSystemPrompt returns the system prompt to use for the current
// model. If a model-specific override exists, it wins over the default.
func (a *Agent) effectiveSystemPrompt() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.systemPromptOverrides != nil {
		if override, ok := a.systemPromptOverrides[a.model]; ok && override != "" {
			return override
		}
	}
	return a.systemPrompt
}

// IsBusy returns true when the agent loop is actively running or history is
// non-empty (a turn was started). Used by gateway dispatch to guard against
// commands that would interrupt a running agent.
func (a *Agent) IsBusy() bool {
	return a.running.Load()
}

// IsRunning is an alias for IsBusy — returns true when Run() is executing.
func (a *Agent) IsRunning() bool {
	return a.running.Load()
}

func (a *Agent) SessionID() string {
	a._sidMu.RLock()
	defer a._sidMu.RUnlock()
	return a._sessionID
}

// SetSessionID assigns the active session id. Used after the agent is wired
// to associate streaming events and ledger entries with the right session.
func (a *Agent) SetSessionID(id string) {
	a._sidMu.Lock()
	defer a._sidMu.Unlock()
	a._sessionID = id
}

// SetForker wires the session forking backend. Pass nil to disable.
func (a *Agent) SetForker(fn func(ctx context.Context, parentID, name string) (string, error)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forkFn = fn
}

// Fork creates a new session branched from the current one with an
// optional display name. The child inherits the full message history
// and the parent is linked via ParentID. Returns the new session ID.
// Returns an error when no forker is configured or no session is active.
func (a *Agent) Fork(name string) (string, error) {
	a.mu.RLock()
	fn := a.forkFn
	sid := a.SessionID()
	a.mu.RUnlock()
	if fn == nil {
		return "", fmt.Errorf("fork: no session store configured")
	}
	if sid == "" {
		return "", fmt.Errorf("fork: no active session")
	}
	return fn(context.Background(), sid, name)
}

// Snapshot creates a git-based filesystem checkpoint with the given name.
// Returns the new commit hash. Requires SetCheckpointManager to have been
// called first.
func (a *Agent) Snapshot(name string) (string, error) {
	a.mu.RLock()
	cm := a.checkpointManager
	a.mu.RUnlock()
	if cm == nil {
		return "", fmt.Errorf("snapshot: checkpoint manager not configured")
	}
	return cm.Snapshot(name)
}

// Rollback rolls back to the Nth most recent checkpoint (0 = latest).
// Requires SetCheckpointManager to have been called first.
func (a *Agent) Rollback(n int) (string, error) {
	a.mu.RLock()
	cm := a.checkpointManager
	a.mu.RUnlock()
	if cm == nil {
		return "", fmt.Errorf("rollback: checkpoint manager not configured")
	}
	return cm.Rollback(n)
}

// Snapshots returns a human-readable listing of saved checkpoints.
// Requires SetCheckpointManager to have been called first.
func (a *Agent) Snapshots() (string, error) {
	a.mu.RLock()
	cm := a.checkpointManager
	a.mu.RUnlock()
	if cm == nil {
		return "", fmt.Errorf("snapshots: checkpoint manager not configured")
	}
	return cm.FormatSnapshots()
}

func (a *Agent) BudgetReport() *BudgetReport {
	if a.budgetEstimator == nil {
		return nil
	}

	a.mu.RLock()
	msgs := make([]providers.Message, len(a.history))
	copy(msgs, a.history)
	isolated := a.sequentialExecution != nil && a.sequentialExecution.frame != nil
	a.mu.RUnlock()

	toolDefs := a.buildToolDefs()
	systemPrompt := a.withInstructions(BuildSystemPrompt(a.systemPrompt, a.toolRegistry))
	systemPrompt = a.withEvolutionGuidance(context.Background(), systemPrompt)
	// Include skill section in token estimates so budget reports reflect the
	// actual prompt size the model will see.
	var latestUser string
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			latestUser = msgs[i].Content
			break
		}
	}
	if skillBlock := a.renderSkillSection(latestUser); skillBlock != "" {
		systemPrompt = systemPrompt + "\n\n" + skillBlock
	}
	if memories := func() string {
		if isolated {
			return ""
		}
		return a.autoMemoryPrompt()
	}(); memories != "" {
		systemPrompt += "\n\n" + memories
	}
	if memBlock := func() string {
		if isolated {
			return ""
		}
		return a.renderMemorySection(context.Background(), latestUser)
	}(); memBlock != "" {
		systemPrompt = systemPrompt + "\n\n" + memBlock
	}
	if soul := a.soulSection(); soul != "" {
		systemPrompt = systemPrompt + "\n\n" + soul
	}
	if persona := a.personalitySection(); persona != "" {
		systemPrompt = systemPrompt + "\n\n" + persona
	}
	if notice := a.bootNoticeSection(); notice != "" {
		systemPrompt = systemPrompt + "\n\n" + notice
	}

	return a.budgetEstimator.Estimate(msgs, systemPrompt, toolDefs)
}

func (a *Agent) Inject(msg providers.Message) error {
	if msg.Role == "system" {
		return fmt.Errorf("agent: Inject rejected role=%q from untrusted caller", msg.Role)
	}
	a.appendMessage(msg)
	return nil
}

// InjectSteer pushes a steered message into the agent's steering queue so it
// arrives mid-task on the next tool-iteration drain. If no steering queue is
// configured this is a no-op.
func (a *Agent) InjectSteer(content, role string) {
	a.mu.RLock()
	sq := a.steering
	a.mu.RUnlock()
	if sq == nil {
		return
	}
	sq.Inject(SteeredMessage{Content: content, Role: role})
}

// ExportHistory writes the current session's message history to a
// markdown file at the given path. Creates parent directories as needed.
// Returns the absolute path written.
func (a *Agent) ExportHistory(path string) (string, error) {
	a.mu.RLock()
	history := make([]providers.Message, len(a.history))
	copy(history, a.history)
	a.mu.RUnlock()

	if len(history) == 0 {
		return "", fmt.Errorf("export: no messages in session")
	}

	// Block writes to system paths — ExportHistory is a convenience tool,
	// not an arbitrary filesystem write primitive.
	cleaned := filepath.Clean(path)
	if strings.HasPrefix(cleaned, "/etc/") ||
		strings.HasPrefix(cleaned, "/proc/") ||
		strings.HasPrefix(cleaned, "/sys/") ||
		strings.HasPrefix(cleaned, "/root/") ||
		strings.HasPrefix(cleaned, "/boot/") ||
		cleaned == "/etc" || cleaned == "/root" || cleaned == "/boot" {
		return "", fmt.Errorf("export: path %q is forbidden", cleaned)
	}

	dir := filepath.Dir(cleaned)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("export: create dir: %w", err)
	}

	f, err := os.Create(cleaned)
	if err != nil {
		return "", fmt.Errorf("export: create file: %w", err)
	}
	defer f.Close()

	for _, m := range history {
		switch m.Role {
		case "user":
			fmt.Fprintf(f, "## User\n\n%s\n\n", m.Content)
		case "assistant":
			fmt.Fprintf(f, "## Assistant\n\n%s\n\n", m.Content)
		default:
			title := strings.ToUpper(m.Role[:1]) + m.Role[1:]
			fmt.Fprintf(f, "## %s\n\n%s\n\n", title, m.Content)
		}
	}

	return cleaned, nil
}

// CompactResult summarizes the outcome of a Compact call.
type CompactResult struct {
	TokensBefore   int    `json:"tokens_before"`
	TokensAfter    int    `json:"tokens_after"`
	Summary        string `json:"summary"`
	MessagesBefore int    `json:"messages_before"`
	MessagesAfter  int    `json:"messages_after"`
}

// Compact summarizes the current conversation history into a single message,
// drastically reducing token usage while preserving key decisions and state.
func (a *Agent) Compact(ctx context.Context) (compactResult *CompactResult, compactErr error) {
	a.mu.Lock()
	a.captureSequentialLocked()
	history := make([]providers.Message, len(a.history))
	copy(history, a.history)
	a.mu.Unlock()

	if len(history) == 0 {
		return &CompactResult{}, nil
	}

	goalCtx, goalTurn, err := a.beginGoalTurn(ctx)
	if err != nil {
		return nil, err
	}
	ctx = goalCtx
	if goalTurn != nil {
		defer goalTurn.cancel(nil)
		defer func() {
			if err := goalTurn.RecordTurnEnd(ctx, 0); err != nil {
				compactErr = err
			}
		}()
	}

	// Master plan §6.3: before/after compaction hooks.
	if a.hooks != nil {
		_, _ = a.hooks.Fire(ctx, hooks.BeforeCompaction, hooks.Event{
			Point:     hooks.BeforeCompaction,
			SessionID: a.SessionID(),
			Metadata:  map[string]any{"messages": len(history)},
		})
		defer func(messagesBefore int) {
			_, _ = a.hooks.Fire(ctx, hooks.AfterCompaction, hooks.Event{
				Point:     hooks.AfterCompaction,
				SessionID: a.SessionID(),
				Metadata:  map[string]any{"messages_before": messagesBefore},
			})
		}(len(history))
	}

	tokensBefore := 0
	if a.tokenizer != nil {
		for _, m := range history {
			tokensBefore += a.tokenizer.Estimate(m.Content) + 4
		}
	}

	var c HistoryCompactor
	if box := a.compactor.Load(); box != nil {
		c = box.HistoryCompactor
	}
	useC := a.useCompactor.Load()

	model := a.Model()
	var summary string
	var compacted []providers.Message
	if useC && c != nil {
		// Delegate to the LCM 3-level escalation compactor.
		capacity := a.maxTokens
		if a.budgetEstimator != nil && a.budgetEstimator.maxTokens > 0 {
			capacity = a.budgetEstimator.maxTokens
		}
		messages, s, err := c.Compact(ctx, history, model, capacity)
		if err != nil {
			return nil, fmt.Errorf("agent: compact (lcm): %w", err)
		}
		if s == "" {
			return nil, fmt.Errorf("agent: compact: lcm returned empty summary")
		}
		summary = s
		compacted = messages
	} else {
		// Legacy ad-hoc compact path (kept as a kill switch).
		compactPrompt := "Summarize the conversation above into a single concise paragraph. " +
			"Preserve: 1) key decisions made, 2) files changed and the nature of the changes, " +
			"3) outstanding tasks or open questions, 4) important context the user has shared. " +
			"Be specific. Do not greet or sign off. Output the summary text only."

		msgs := append([]providers.Message{}, history...)
		msgs = append(msgs, providers.Message{Role: "user", Content: compactPrompt})

		req := providers.Request{
			Model:        model,
			Messages:     msgs,
			MaxTokens:    a.maxTokens,
			SystemPrompt: "You produce dense factual summaries of prior conversation.",
		}

		if err := checkModelCall(ctx); err != nil {
			return nil, err
		}
		resp, err := a.currentProvider().Complete(ctx, req)
		if usageErr := recordProviderUsage(ctx, usageResponseModel(req.Model, resp), resp.Usage, resp.UsageReported); usageErr != nil {
			return nil, usageErr
		}
		if err != nil {
			return nil, fmt.Errorf("agent: compact: %w", err)
		}

		summary = resp.Content
		if summary == "" {
			return nil, fmt.Errorf("agent: compact: provider returned empty summary")
		}
	}

	// §6.1 hot/cold paging: archive the evicted messages to cold
	// storage BEFORE we replace history. The summary becomes the hot
	// view; the raw text remains retrievable via memory_search.
	// Best-effort — failures are emitted, never abort compaction.
	a.archiveCompactedMessages(history)

	newHistory := compacted
	if len(newHistory) == 0 {
		newHistory = []providers.Message{{Role: "assistant", Content: "[compacted history] " + summary}}
		// The current user request remains actionable even for compactors that
		// implement only the summary return value.
		if last := history[len(history)-1]; last.Role == "user" {
			newHistory = append(newHistory, last)
		}
	}

	a.mu.Lock()
	msgsBefore := len(a.history)
	a.captureSequentialLocked()
	a.history = newHistory
	if a.sequentialExecution != nil && a.sequentialExecution.frame != nil {
		a.sequentialExecution.frame.cursor = len(newHistory)
	}
	a.mu.Unlock()

	tokensAfter := 0
	if a.tokenizer != nil {
		for _, message := range newHistory {
			tokensAfter += a.tokenizer.Estimate(message.Content) + 4
		}
	}

	a.emit("compact", map[string]any{
		"tokens_before": tokensBefore,
		"tokens_after":  tokensAfter,
		"session_id":    a.SessionID(),
	})

	return &CompactResult{
		TokensBefore:   tokensBefore,
		TokensAfter:    tokensAfter,
		Summary:        summary,
		MessagesBefore: msgsBefore,
		MessagesAfter:  len(newHistory),
	}, nil
}

// Approval represents a user decision on a tool execution request.
type Approval struct {
	Allow   bool
	Persist bool // remember choice for the rest of the session
	// Unasked marks a decision the ApprovalFunc made without asking anyone
	// (e.g. the API's default level). It is not written to the ledger.
	Unasked bool
}

// ApprovalFunc is invoked by the agent before executing a risky tool. It must
// block until the user decides. If nil, the agent auto-allows.
type ApprovalFunc func(toolName string, args string, risk string) Approval

// ApprovalRequest describes one tool call awaiting a decision. ToolCallID is
// the provider-assigned call ID (the same ID carried by the EventToolStart
// for this call); it is empty on paths that have no call ID. Ctx ends when
// the turn is cancelled.
type ApprovalRequest struct {
	Ctx        context.Context
	ToolCallID string
	ToolName   string
	Args       string
	Risk       string
}

// ApprovalRequestFunc is the call-aware form of ApprovalFunc. When set it is
// used instead of ApprovalFunc. It must block until the user decides or
// req.Ctx ends (which counts as a refusal).
type ApprovalRequestFunc func(req ApprovalRequest) Approval

// SetContextProvider installs a callback that returns extra system-prompt
// text to inject before each turn. Used by the TUI to bridge plugin context
// providers without the agent depending on the plugin package. Empty return
// means "nothing to add". The callback should respect ctx for cancellation.
func (a *Agent) SetContextProvider(fn func(ctx context.Context, sessionID string) string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.contextProviderFn = fn
}

// SetChipManager wires a prompt.ChipManager as the agent's context provider.
// The manager's Render method is called each turn to produce per-turn context
// from all registered chips (directory, git branch, git diff, etc.). This
// replaces any previously installed contextProviderFn. Pass nil to disable
// chip-based context injection.
func (a *Agent) SetChipManager(cm interface {
	Render(ctx context.Context) string
	ContextProvider() func(ctx context.Context, sessionID string) string
}) {
	if cm == nil {
		a.SetContextProvider(nil)
		return
	}
	a.SetContextProvider(cm.ContextProvider())
}

// SetPersonalityProvider installs a callback that returns the personality
// directive appended to the system prompt each turn (§4.16). Pass nil to
// disable. The callback is recovered: a panic returns "" silently.
func (a *Agent) SetPersonalityProvider(fn func() string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.personalityProviderFn = fn
}

// SetSoulFile names the soul.md whose content is added to the system prompt
// every turn (re-read each time, so edits apply mid-session). Pass "" to
// disable. Missing or empty files contribute nothing.
func (a *Agent) SetSoulFile(path string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.soulPath = path
}

// SetCompactionTriggers applies compaction.soft_trigger_percent and
// hard_trigger_percent to this agent's context budget. Zero or out-of-range
// values keep the current threshold. Automatic compaction still waits for the
// 80% budget warning, so a soft trigger below 80 compacts at 80.
func (a *Agent) SetCompactionTriggers(softPct, hardPct int) {
	if a.budgetEstimator != nil {
		a.budgetEstimator.SetTriggerPercents(softPct, hardPct)
	}
}

// soulSection returns the framed soul.md block, or "" when none is set.
func (a *Agent) soulSection() string {
	a.mu.RLock()
	path := a.soulPath
	a.mu.RUnlock()
	return personality.LoadSoulPrompt(path)
}

// personalitySection returns the directive block from the installed provider,
// or "" when none is wired. Always safe to call.
func (a *Agent) personalitySection() (out string) {
	a.mu.RLock()
	fn := a.personalityProviderFn
	a.mu.RUnlock()
	if fn == nil {
		return ""
	}
	defer func() {
		if r := recover(); r != nil {
			out = ""
		}
	}()
	return fn()
}

// SetEventFn installs a fire-and-forget event callback used to notify
// subscribers (plugins, journal, telemetry) about lifecycle moments.
// Known events: "tool_call", "compact", "error", "chat_message".
func (a *Agent) SetEventFn(fn func(event string, payload map[string]any)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.eventFn = fn
}

// emit fires the event callback if installed and publishes a parallel event
// on the internal bus. Non-blocking, no error path. Either delivery channel
// (callback or bus) being nil is fine — best-effort fanout.
func (a *Agent) emit(event string, payload map[string]any) {
	a.mu.RLock()
	fn := a.eventFn
	bus := a.bus
	a.mu.RUnlock()
	if fn != nil {
		func() {
			defer func() { _ = recover() }()
			fn(event, payload)
		}()
	}
	if bus != nil {
		bus.Emit(EventKind(event), payload)
	}
	a.observeHarnessEvent(event, payload)
}

// scanInjection runs the injection-class scanners over plugin-supplied
// text and returns the Sanitized result. Non-injection scanners are
// skipped (command scanners would block legitimate text). On any
// error or absence of scanners, the original string is returned —
// fail-open is the right call here because dropping useful project
// context to a false positive is worse than the alternative.
func scanInjection(scanners []security.Scanner, text string) string {
	for _, sc := range scanners {
		if sc.Name() != "injection" {
			continue
		}
		res, err := sc.Scan(text)
		if err == nil && res != nil && res.Sanitized != "" {
			return res.Sanitized
		}
	}
	return text
}

// providedContext returns extra system-prompt content from the context
// provider callback, or empty string if none. Wrapped in recover so a
// misbehaving plugin can't take down the agent.
func (a *Agent) providedContext(ctx context.Context) (out string) {
	if isSequentialItem(ctx) {
		return ""
	}
	a.mu.RLock()
	fn := a.contextProviderFn
	a.mu.RUnlock()
	if fn == nil {
		return ""
	}
	defer func() {
		if r := recover(); r != nil {
			out = ""
		}
	}()
	return fn(ctx, a.SessionID())
}

// SetApprovalFunc installs a callback to gate risky tool calls. Pass nil to
// disable approval prompts.
func (a *Agent) SetApprovalFunc(fn ApprovalFunc) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.approvalFn = fn
	if a.allowedTools == nil {
		a.allowedTools = make(map[string]bool)
	}
}

// SetApprovalRequestFunc installs a call-aware approval callback. It takes
// precedence over SetApprovalFunc; pass nil to fall back to it.
func (a *Agent) SetApprovalRequestFunc(fn ApprovalRequestFunc) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.approvalRequestFn = fn
	if a.allowedTools == nil {
		a.allowedTools = make(map[string]bool)
	}
}

// SetPermissionLedger attaches a ledger that records every approval decision
// for the /permissions overlay.
func (a *Agent) SetPermissionLedger(l *security.Ledger) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.permLedger = l
}

// SetPrivilegeGate wires a privilege gate that pre-checks every tool call.
// Pass nil to disable (default). When wired in ReaderMode, write-like calls
// return security.ErrWriteDenied without ever reaching the tool.
func (a *Agent) SetPrivilegeGate(g *security.PrivilegeGate) {
	a.privilege.Store(g)
}

// PrivilegeMode returns the effective mode, or empty when no gate is wired.
func (a *Agent) PrivilegeMode() security.PrivilegeMode {
	if a.configuredReadonly.Load() || a.planReadonly.Load() {
		return security.ModeReader
	}
	g := a.privilege.Load()
	if g == nil {
		return ""
	}
	return g.Mode()
}

// SetPrivilegeMode flips the optional gate's mode. Configured readonly still
// takes precedence; only a trusted SetAutoMode configuration change clears it.
func (a *Agent) SetPrivilegeMode(m security.PrivilegeMode) {
	if g := a.privilege.Load(); g != nil {
		g.SetMode(m)
	}
}

// PermissionLog returns a snapshot of decisions for the active session.
// Returns nil if no ledger is attached.
func (a *Agent) PermissionLog() []security.LedgerEntry {
	a.mu.RLock()
	l := a.permLedger
	a.mu.RUnlock()
	if l == nil {
		return nil
	}
	return l.Entries()
}

// isDangerousCall reports whether a shell tool call runs a command on the
// dangerous list. Non-shell tools are never "dangerous" in this sense.
func isDangerousCall(toolName, args string) bool {
	switch toolName {
	case "shell", "bash", "pty_shell":
	default:
		return false
	}
	var in map[string]any
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return IsDangerousTool(args)
	}
	for _, key := range []string{"command", "cmd", "input", "script"} {
		if v, ok := in[key].(string); ok && IsDangerousTool(v) {
			return true
		}
	}
	return false
}

// approvalCheck is invoked from the react/stream loops to ask the user before
// running a risky tool. It returns true if the call may proceed.
func (a *Agent) approvalCheck(toolName, args, risk string) bool {
	return a.approvalCheckFor(context.Background(), "", toolName, args, risk)
}

// approvalCheckFor is approvalCheck with the call's context and ID, passed to
// a call-aware approval callback.
func (a *Agent) approvalCheckFor(ctx context.Context, callID, toolName, args, risk string) bool {
	// Evaluated before taking a.mu: the wall may run git to find the branch.
	wallAsks := a.deployHoursConfirm(toolName, args)
	a.mu.RLock()
	fn := a.approvalFn
	if reqFn := a.approvalRequestFn; reqFn != nil {
		fn = func(toolName, args, risk string) Approval {
			return reqFn(ApprovalRequest{Ctx: ctx, ToolCallID: callID, ToolName: toolName, Args: args, Risk: risk})
		}
	}
	auto := a.autoMode
	level := AutonomyLevel("supervised")
	if auto != nil {
		level = auto.Level
	}
	// "Allow for this chat" never covers a dangerous command or a call the
	// deploy-hours wall asks about; those always ask.
	if a.allowedTools[toolName] && !isDangerousCall(toolName, args) && !wallAsks {
		a.mu.RUnlock()
		return true
	}
	a.mu.RUnlock()

	if a.PolicyRequiresApproval(toolName, args, risk) {
		// The safety profile requires a decision at every autonomy level.
		if fn == nil {
			// Nobody can be asked: refuse what needs approval.
			a.recordPermission(toolName, args, "deny", risk, "unattended", "the safety profile requires approval and nobody can be asked")
			return false
		}
	} else if auto == nil {
		// No autonomy level (legacy supervised): a client, when there is one,
		// is asked about every medium- and high-risk tool; headless runs go ahead.
		if fn == nil {
			return true
		}
	} else {
		// Yolo asks only for dangerous shell commands (git push, rm -rf, curl|sh…);
		// safe asks for everything; auto never asks.
		dangerous := risk == "high"
		if level == AutonomyYolo {
			dangerous = isDangerousCall(toolName, args)
		}
		if !level.NeedsApproval(dangerous) {
			return true
		}
		if fn == nil {
			// Nobody can be asked: refuse what needs approval.
			a.recordPermission(toolName, args, "deny", risk, "unattended", "the "+string(level)+" autonomy level requires approval and nobody can be asked")
			return false
		}
	}

	dec := fn(toolName, args, risk)
	if dec.Persist && dec.Allow {
		a.mu.Lock()
		a.allowedTools[toolName] = true
		a.mu.Unlock()
	}
	decision := "deny"
	if dec.Allow {
		if dec.Persist {
			decision = "allow_session"
		} else {
			decision = "allow_once"
		}
	}
	if !dec.Unasked {
		a.recordPermission(toolName, args, decision, risk, "approval", "")
	}
	return dec.Allow
}

func (a *Agent) appendMessage(msg providers.Message) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.history = append(a.history, msg)
	if msg.Role == "user" {
		a.autoMemoryMessages++
	}
}

func (a *Agent) appendToolResultMessage(toolCallID, toolName string, output json.RawMessage, toolErr error) {
	content := string(output)
	if toolErr != nil {
		content = fmt.Sprintf("error: %s", toolErr.Error())
	} else if a.compressors != nil && len(output) > 0 {
		// Tool-output compression middleware (master plan §4.4 / RTK pattern).
		// Per-tool compressors trim large outputs before they hit history.
		// On error or no-op the registry returns the original payload so the
		// agent never silently drops data.
		if compressed, saved, err := a.compressors.Compress(toolName, output); err == nil && saved > 0 {
			content = string(compressed)
			a.emit("tool_compressed", map[string]any{
				"tool":           toolName,
				"bytes_saved":    saved,
				"bytes_original": len(output),
				"bytes_after":    len(compressed),
			})
		}
	}

	// Universal safety-net truncation (master plan §4.4 / CompressorRegistry safety net).
	// Applies AFTER per-tool compressors so even unregistered tools (or
	// compressors that returned no savings) are bounded before entering
	// context. The limit is a simple character count — token-precise
	// truncation happens on the model side via maxTokens.
	if a.maxToolOutputChars > 0 && len(content) > a.maxToolOutputChars {
		truncated := len(content) - a.maxToolOutputChars
		content = content[:a.maxToolOutputChars] +
			fmt.Sprintf("\n[...truncated %d chars, showing first %d...]", truncated, a.maxToolOutputChars)
		a.emit("tool_truncated", map[string]any{
			"tool":          toolName,
			"chars_dropped": truncated,
			"chars_kept":    a.maxToolOutputChars,
		})
	}

	content = secureToolOutputContext(toolName, content)
	a.appendMessage(providers.Message{
		Role:       "tool",
		Content:    content,
		ToolCallID: toolCallID,
	})
}

// emitCompletion fires the completion event if an emitter is wired. It is
// best-effort: errors are emitted on the event bus but never returned.
func (a *Agent) emitCompletion(ctx context.Context, intent, outcome string, startedAt time.Time, errs []string) {
	a.mu.RLock()
	emitter := a.completionEmitter
	tracker := a.costTracker
	sessionID := a.SessionID()
	a.mu.RUnlock()

	if emitter == nil {
		return
	}

	var costUSD float64
	if tracker != nil {
		if summary, err := tracker.SessionCost(ctx, sessionID); err == nil {
			costUSD = summary.TotalUSD
		}
	}

	artefacts := a.collectArtefacts()

	evt := events.CompletionEvent{
		SessionID:  sessionID,
		Intent:     intent,
		Outcome:    outcome,
		Artefacts:  artefacts,
		DurationMs: time.Since(startedAt).Milliseconds(),
		CostUSD:    costUSD,
		Errors:     errs,
		EmittedAt:  time.Now(),
	}

	go func() {
		defer func() { _ = recover() }()
		emitCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := emitter.Emit(emitCtx, evt); err != nil {
			a.emit("completion_emit_failed", map[string]any{
				"error":      err.Error(),
				"session_id": sessionID,
			})
		}
	}()
}

// collectArtefacts inspects the current conversation history and extracts
// write-class tool calls as file artefacts. Lightweight — no LLM calls.
func (a *Agent) collectArtefacts() []events.Artefact {
	a.mu.RLock()
	hist := make([]providers.Message, len(a.history))
	copy(hist, a.history)
	a.mu.RUnlock()

	var artefacts []events.Artefact
	seen := make(map[string]struct{})

	for _, msg := range hist {
		for _, tc := range msg.ToolCalls {
			ref := extractArtefactRef(tc.Name, tc.Arguments)
			if ref == "" {
				continue
			}
			if _, dup := seen[ref]; dup {
				continue
			}
			seen[ref] = struct{}{}
			artefacts = append(artefacts, events.Artefact{
				Kind: artefactKind(tc.Name),
				Ref:  ref,
			})
		}
	}
	return artefacts
}

// extractArtefactRef pulls a meaningful reference (path, URL, SHA) out of
// tool call arguments for write-class tools. Returns "" for unknown tools.
func extractArtefactRef(toolName, args string) string {
	switch toolName {
	case "fs_write", "write_file", "edit_file", "patch":
		var a struct {
			Path string `json:"path"`
			File string `json:"file"`
		}
		_ = json.Unmarshal([]byte(args), &a)
		if a.Path != "" {
			return a.Path
		}
		return a.File
	case "fs_delete":
		var a struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal([]byte(args), &a)
		return a.Path
	case "git":
		var a struct {
			Args []string `json:"args"`
		}
		if err := json.Unmarshal([]byte(args), &a); err == nil {
			for i, arg := range a.Args {
				if arg == "commit" && i+1 < len(a.Args) {
					return "git:commit"
				}
			}
		}
	}
	return ""
}

func artefactKind(toolName string) string {
	switch toolName {
	case "fs_write", "write_file", "edit_file", "patch", "fs_delete":
		return "file"
	case "git":
		return "commit"
	}
	return "file"
}

// recordFlight appends a flight-recorder entry. Best-effort only — failures
// are silently dropped so the journal never blocks the agent loop (§4.19).
// Safe to call with a nil flightRecorder; nil receivers are no-ops.
func (a *Agent) recordFlight(entryType journal.EntryType, content string) {
	if a.flightRecorder == nil {
		return
	}
	// Recover from panics so a journal bug can't crash the agent.
	defer func() { _ = recover() }()
	_ = a.flightRecorder.Record(entryType, content, nil)
}

// injectLearningCorrections queries the learning store for past corrections
// relevant to the user's input and appends them as a system message so the
// model can adjust its response.
func (a *Agent) injectLearningCorrections(userInput string) {
	a.mu.RLock()
	store := a.learningStore
	a.mu.RUnlock()
	if store == nil {
		return
	}

	corrections, err := store.FindCorrections(userInput, 3)
	if err != nil || len(corrections) == 0 {
		return
	}

	prompt := learning.FormatPrompt(corrections)
	if prompt != "" {
		a.appendMessage(providers.Message{
			Role:    "system",
			Content: prompt,
		})
	}
}

// recordCorrectionIfNeeded checks whether the user's message is a correction
// and, if so, stores it in the learning store for future reference.
func (a *Agent) recordCorrectionIfNeeded(userInput, assistantResponse string) {
	a.mu.RLock()
	store := a.learningStore
	a.mu.RUnlock()
	if store == nil {
		return
	}

	if !learning.IsCorrection(userInput) {
		return
	}

	correct := learning.ExtractCorrect(userInput)
	if correct == "" {
		return
	}

	corr := learning.NewCorrection(userInput, assistantResponse, correct)
	if err := store.Save(corr); err != nil {
		a.emit("learning_save_failed", map[string]any{
			"error":      err.Error(),
			"session_id": a.SessionID(),
		})
	}
}

// QueueSnapshot returns the current sequential processing queue state
// for the TUI Queue pane. Thread-safe.
func (a *Agent) QueueSnapshot() QueueState {
	a.mu.RLock()
	queue := a.queueState
	a.mu.RUnlock()
	if queue == nil {
		return QueueState{}
	}
	return queue.Snapshot()
}

// ─────────────────────────────────────────────────────────────────────
// §8.6.1–8.6.2 Sequential processing + situational reflection hooks
// ─────────────────────────────────────────────────────────────────────

// reflectBeforeAction runs the pre-action reflection pipeline (§8.6.2).
// Classifies content, checks available tools, and returns a modality hint.
// classifier and toolInventory are initialized in New() — no lazy init needed.
func (a *Agent) reflectBeforeAction(input string) SituationalReflection {

	user := UserModel{
		IsLateNight: isLateNight(),
	}
	var names []string
	if a.toolRegistry != nil {
		names = a.toolRegistry.List()
	}
	return ReflectBeforeAction(input, user, NewEnabledToolInventory(names))
}

// runSequential decomposes a multi-item input and processes each item
// through the full agent loop independently (§8.6.1).
func (a *Agent) runSequential(ctx context.Context, input string, reflection SituationalReflection) (*RunResult, error) {
	if len(sequentialItems(input)) < 2 {
		a.mu.Lock()
		previous := a.seqEnabled
		a.seqEnabled = false
		a.mu.Unlock()
		defer func() { a.mu.Lock(); a.seqEnabled = previous; a.mu.Unlock() }()
		return a.runAdmitted(ctx, input)
	}
	queue, err := a.beginSequential(input, nil)
	if err != nil {
		return nil, err
	}
	defer a.finishSequential()
	workspace, err := openSequentialWorkspace(ctx, a.mentionWorkspace)
	if err != nil {
		return nil, err
	}
	defer workspace.Close()
	a.mu.RLock()
	total := len(a.sequentialExecution.items)
	a.mu.RUnlock()
	for i := 0; i < total; i++ {
		if ctx.Err() != nil {
			if _, beginErr := a.beginSequentialItem(i); beginErr == nil {
				a.checkpointContextExit(ctx, input, 0, "cancelled_by_user")
				a.finishSequentialItem(nil, context.Cause(ctx))
			}
			for j := i; j < total; j++ {
				queue.UpdateItem(j+1, "skipped", "", 0)
			}
			return nil, context.Cause(ctx)
		}
		scope, err := a.beginSequentialItem(i)
		if err != nil {
			return nil, err
		}
		a.mu.RLock()
		item := a.sequentialExecution.items[i]
		a.mu.RUnlock()
		queue.UpdateItem(item.Index, "active", "", 0)
		itemCtx, cancel, err := a.sequentialItemContext(ctx, scope)
		if err != nil {
			return nil, err
		}
		prompt, err := workspace.ItemPrompt(itemCtx, item, total, a.sequentialFileBudget())
		var result *RunResult
		if err == nil {
			itemCtx, userPrompt := withSequentialPrompt(itemCtx, prompt)
			result, err = a.runAdmitted(itemCtx, userPrompt)
		}
		if result != nil && result.Blocked {
			err = fmt.Errorf("sequential item blocked: %s", result.BlockReason)
		}
		if err == nil && result != nil && !result.Blocked {
			a.fireAfterTurn(itemCtx)
		}
		if itemCtx.Err() != nil && !a.sequentialCheckpointed() {
			a.checkpointContextExit(itemCtx, input, 0, "cancelled_by_user")
		}
		checkpointed := a.finishSequentialItem(result, err)
		cancel()
		status := "done"
		message := ""
		if err != nil {
			status = "failed"
			message = err.Error()
		}
		queue.UpdateItem(item.Index, status, message, time.Since(item.StartedAt))
		if ctx.Err() != nil || checkpointed {
			for j := i + 1; j < total; j++ {
				queue.UpdateItem(j+1, "skipped", "", 0)
			}
			if err != nil {
				return nil, err
			}
			if cause := context.Cause(ctx); cause != nil {
				return nil, cause
			}
			return nil, fmt.Errorf("sequential queue checkpoint saved")
		}
	}
	return a.sequentialSummary(), nil
}

// isLateNight checks if the current local time is between 10 PM and 6 AM.
func isLateNight() bool {
	hour := time.Now().Hour()
	return hour >= 22 || hour < 6
}

// joinStrings joins a slice of strings with a separator.
func joinStrings(parts []string, sep string) string {
	if len(parts) == 0 {
		return ""
	}
	result := parts[0]
	for i := 1; i < len(parts); i++ {
		result += sep + parts[i]
	}
	return result
}

// fireAfterTurn runs best-effort completion hooks within the admitted turn.
// File hooks share one bounded deadline; turn/session cancellation terminates
// them before admission is released, rather than orphaning background scripts.
func (a *Agent) fireAfterTurn(parent context.Context) {
	a.afterTurnMu.Lock()
	if parent.Err() != nil || a.sessionCtx.Err() != nil {
		a.afterTurnMu.Unlock()
		return
	}
	done := make(chan struct{})
	a.afterTurnDone = done
	a.afterTurnMu.Unlock()
	defer func() {
		a.afterTurnMu.Lock()
		a.afterTurnDone = nil
		close(done)
		a.afterTurnMu.Unlock()
	}()
	a.recordEvolutionTurn(parent)
	a.consumeBootNoticeTurn()
	// Speculation: start predicting the next action while the user
	// hasn't typed yet. Cancelled when user sends a new message. Reset
	// first: a prior cycle left the engine Ready/Discarded/Accepted and
	// Start is a no-op outside Idle; a finished turn makes it stale anyway.
	a.mu.RLock()
	spec := a.speculation
	a.mu.RUnlock()
	if spec != nil {
		spec.Reset()
		spec.Start()
	}

	if a.hooks == nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(a.sessionCtx, cancel)
	defer stop()
	_, _ = a.hooks.Fire(ctx, hooks.AfterTurn, hooks.Event{Point: hooks.AfterTurn, SessionID: a.SessionID()})
}

func (a *Agent) loadInputMentions(ctx context.Context, input string) string {
	if a.disableAtMentions {
		return ""
	}
	return loadWorkspaceMentions(ctx, a.mentionWorkspace, input)
}
