package api

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
	"github.com/Sahaj-Tech-ltd/overkill/internal/shadows"
)

// Exclusive states reported by exclusives.status.
const (
	exclusiveOn          = "on"
	exclusiveOff         = "off"
	exclusiveUnwired     = "unwired"
	exclusiveUnavailable = "unavailable"
)

// Exclusive is one row of website/exclusives.html as it stands in this
// process.
type Exclusive struct {
	ID        string `json:"id"`
	Section   string `json:"section"`
	Name      string `json:"name"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
	ConfigKey string `json:"config_key,omitempty"`
	How       string `json:"how,omitempty"`
}

// Section titles, as on the exclusives page.
const (
	sectionPersonality   = "Personality & Soul"
	sectionSituational   = "Situational Awareness"
	sectionSecurity      = "Security & Trust"
	sectionOrchestration = "Multi-Agent & Orchestration"
	sectionMemory        = "Memory & Context"
	sectionControl       = "Execution & Control"
	sectionDiagnostics   = "Diagnostics & Observability"
	sectionSpeculative   = "Speculative Execution & Tooling"
	sectionArchitecture  = "Agent Architecture"
	sectionSessionTools  = "Session Tools"
)

// exclusiveCheck decides one row's state from the live server. It runs
// with s.mu read-locked.
type exclusiveCheck func(s *Server, e *Exclusive)

type exclusiveDef struct {
	Exclusive
	check exclusiveCheck
}

// exclusiveCatalogue lists the rows of the exclusives page in page order
// (the drift row split into the plan-versus-codebase detector the page
// describes and the behaviour baseline that also exists), then the Session
// Tools switches.
var exclusiveCatalogue = []exclusiveDef{
	{Exclusive{ID: "personality.memo", Section: sectionPersonality, Name: "Memo thinking indicator", How: "memo.phrase {action} or {input} returns {phrase, category}"}, checkMemo},
	{Exclusive{ID: "personality.cooking", Section: sectionPersonality, Name: "Cooking mode", ConfigKey: "personality.level", How: `say "let him cook" or "yes chef" in chat`}, checkPersonalityGated("the next reply opens with a kitchen-brigade line when the user says \"let him cook\", \"yes chef\", \"cook it\" and similar; counts toward personality.status cooking")},
	{Exclusive{ID: "personality.frustration", Section: sectionPersonality, Name: "Frustration detection + tone mirroring", ConfigKey: "personality.level"}, checkPersonalityGated("each chat message feeds the frustration detector; for 5 minutes after a signal (caps, repeats, profanity) the system prompt asks for a terse, preamble-free reply")},
	{Exclusive{ID: "personality.caveman", Section: sectionPersonality, Name: "Caveman mode auto-escalation + prompt compression", ConfigKey: "compaction.prompt_compress", How: "Settings → Agent behaviour, or this switch (new chats)"}, checkCaveman},
	{Exclusive{ID: "personality.doom", Section: sectionPersonality, Name: "DOOM / Commander Keen / Blake Stone via js-dos"}, checkDoom},
	{Exclusive{ID: "personality.fun_facts", Section: sectionPersonality, Name: "Fun facts engine", How: "fun.fact {category?}"}, checkFunFacts},
	{Exclusive{ID: "personality.relationship", Section: sectionPersonality, Name: "Relationship engine: style inference + cold start", ConfigKey: "personality.level", How: "personality.status style"}, checkRelationship},
	{Exclusive{ID: "personality.fingerprint", Section: sectionPersonality, Name: "Model fingerprint tracker + boot calibration", How: "personality.status fingerprint"}, checkHostOnly("the host's session configurator")},
	{Exclusive{ID: "personality.movie_quotes", Section: sectionPersonality, Name: "Movie quotes engine", ConfigKey: "personality.level", How: "fun.quote {situation?}"}, checkMovieQuotes},
	{Exclusive{ID: "personality.beats", Section: sectionPersonality, Name: "BeatRecorder relationship milestones", How: "personality.status milestones"}, checkBeats},

	{Exclusive{ID: "situational.reflection", Section: sectionSituational, Name: "Pre-action situational reflection"}, checkAlwaysOn("every turn classifies the user's message (research, emotional, code, casual, multi-item, news) and inventories the session's tools before the model is called (agent.reflectBeforeAction)")},
	{Exclusive{ID: "situational.modality", Section: sectionSituational, Name: "Adaptive modality selection per content type"}, checkAlwaysOn("the reflection's modality hint (offer audio, structured, minimal) is appended to each request's system prompt; audio is only offered when the session has a TTS tool")},

	{Exclusive{ID: "security.ouroboros", Section: sectionSecurity, Name: "Ouroboros wall", ConfigKey: "ouroboros.enabled", How: "agent tool wall_ouroboros"}, checkOuroboros},
	{Exclusive{ID: "security.deploy_hours", Section: sectionSecurity, Name: "Time-based deploy blocking (deploy-hours wall)", ConfigKey: "deploy_hours.enabled", How: "[deploy_hours] in config.toml: windows, timezone, action = confirm or block, protected_branches, risky_paths, deploy_commands"}, checkDeployHours},
	{Exclusive{ID: "security.sandbox", Section: sectionSecurity, Name: "Execution sandbox (Docker)", ConfigKey: "security.sandbox_enabled", How: "[security.sandbox] in config.toml: image, network (none by default), workspace_mount, read_only_workspace, pull, memory, cpus"}, checkSandbox},
	{Exclusive{ID: "security.receipts", Section: sectionSecurity, Name: "Receipt chain"}, checkReceipts},
	{Exclusive{ID: "security.injection_scanner", Section: sectionSecurity, Name: "Injection scanner with encoded-bypass detection"}, checkAlwaysOn("createAgent installs security.NewInjectionScanner on every session agent: invisible-character stripping, homoglyph mapping and a base64 decode-and-rescan pass over user input and injected context")},
	{Exclusive{ID: "security.encryption", Section: sectionSecurity, Name: "AES-256-GCM encryption at rest for sessions"}, checkUnavailable("no session-at-rest encryption exists. internal/api/secure_store.go has an AES-256-GCM SecureStore for config key values only and nothing calls it; desktop sessions live in the local PostgreSQL cluster unencrypted and provider keys stay in the OS credential store")},
	{Exclusive{ID: "security.rewriter", Section: sectionSecurity, Name: "Prompt rewriter: anti-bloat + sycophancy reduction", ConfigKey: "rewriter.enabled"}, checkRewriter},
	{Exclusive{ID: "security.test_walls", Section: sectionSecurity, Name: "Test-quality walls", ConfigKey: "test_quality.enabled"}, checkTestWalls},
	{Exclusive{ID: "security.impossible_bench", Section: sectionSecurity, Name: "ImpossibleBench probe", ConfigKey: "features.impossible_probe", How: `features.set {"name":"impossible_probe","enabled":true}`}, checkImpossibleBench},

	{Exclusive{ID: "orchestration.lats", Section: sectionOrchestration, Name: "LATS multi-branch exploration with winner-cancel", How: "/lats N <task> in the chat (progress per branch in the Agents panel), or agent tool lats_race"}, checkLATS},
	{Exclusive{ID: "orchestration.contracts", Section: sectionOrchestration, Name: "Contract-driven autonomy with acceptance tests", How: "agent tool delegate_task {contract}, or Run autonomously in the contract editor"}, checkContracts},
	{Exclusive{ID: "orchestration.file_state", Section: sectionOrchestration, Name: "FileStateTracker subagent conflict detection", How: "conflicts show in the Agents panel and the Alerts list"}, checkFileState},
	{Exclusive{ID: "orchestration.playbooks", Section: sectionOrchestration, Name: "playbook_* versioned procedure templates", How: "agent tools playbook_create, playbook_rank, playbook_use, playbook_record_outcome, playbook_refine, playbook_list"}, checkTool("playbook_create", "playbook_* tools are registered for session agents (store: <home>/playbooks)")},

	{Exclusive{ID: "memory.seahorse", Section: sectionMemory, Name: "Seahorse hierarchical DAG summarization", ConfigKey: "compaction.strategy"}, checkSeahorse},

	{Exclusive{ID: "control.estop", Section: sectionControl, Name: "Emergency stop for all in-flight runs", How: "/estop or Stop all agents (estop RPC)"}, checkAlwaysOn("the estop RPC calls EStop on every live session agent and pauses queued flow continuations")},
	{Exclusive{ID: "control.loop_detection", Section: sectionControl, Name: "Loop detection", ConfigKey: "loop_detection.enabled", How: "[loop_detection] in config.toml: repeat_threshold, failure_threshold, window, action = steer or stop, stop_after_steers"}, checkLoopDetection},

	{Exclusive{ID: "diagnostics.escalator", Section: sectionDiagnostics, Name: "Diagnostic escalator: 10-tier error ladder", How: "diagnostic_suggestion events; agent tools diagnose_next_tier and failhypo_search"}, checkEscalator},
	{Exclusive{ID: "diagnostics.credit", Section: sectionDiagnostics, Name: "Credit/correlation analysis"}, checkCredit},
	{Exclusive{ID: "diagnostics.drift", Section: sectionDiagnostics, Name: "DriftDetector: plan vs codebase", ConfigKey: "drift.intent_enabled", How: "after each turn, or `overkill drift check`; divergences go to Alerts"}, checkIntentDrift},
	{Exclusive{ID: "diagnostics.behaviour_drift", Section: sectionDiagnostics, Name: "Behaviour drift baseline (tool calls, errors, session length)", How: "[drift] behaviour_threshold, behaviour_min_sessions"}, checkBehaviourDrift},

	{Exclusive{ID: "speculative.engine", Section: sectionSpeculative, Name: "Speculative execution engine", ConfigKey: "features.speculation", How: `features.set {"name":"speculation","enabled":true}`}, checkSpeculation},
	{Exclusive{ID: "speculative.segments", Section: sectionSpeculative, Name: "segment_* codebase segmentation tools", How: "agent tools segment_create, segment_list, segment_rank, segment_load, segment_delete"}, checkTool("segment_create", "segment_* tools are registered for each session (store: <home>/segments/<session>)")},
	{Exclusive{ID: "speculative.feature_flags", Section: sectionSpeculative, Name: "features.Manager prompt flags", How: `features.list / features.set; a flag with a "prompt" tag in features.toml adds that text to the system prompt while enabled`}, checkFeatureFlags},

	{Exclusive{ID: "architecture.forethought", Section: sectionArchitecture, Name: "Two-step forethought"}, checkAlwaysOn("every tool call is assessed before it runs (affected paths, protected paths, risk) and published as a tool_impact event. It informs, it does not block")},

	// Session tools: not rows of website/exclusives.html; they give the
	// desktop a switch for each config key (session_tools.go).
	{Exclusive{ID: "session.btw", Section: sectionSessionTools, Name: "/btw side questions: read-only fork, promote back", How: "/btw <question>, then /btw promote or /btw drop"}, checkAlwaysOn("/btw answers from the chat's full context in a side thread that may only use read-only tools; the answer is shown inline and stays out of the history until /btw promote")},
	{Exclusive{ID: "session.stash", Section: sectionSessionTools, Name: "Draft stash", How: "/stash <text>, /stash list, /stash pop in the chat box (stash.save / stash.list / stash.pop)"}, checkAlwaysOn("drafts are kept in stash.json in the Overkill home directory, newest first, up to stash.max_entries")},
	{Exclusive{ID: "session.git_snapshots", Section: sectionSessionTools, Name: "Automatic git snapshots + rollback", ConfigKey: "git_snapshots.enabled", How: "/snapshot, /snapshots, /rollback N; Checkpoints dialog"}, checkGitSnapshots},
	{Exclusive{ID: "session.autocommit.test_pass", Section: sectionSessionTools, Name: "Autocommit when tests pass", ConfigKey: "autocommit.test_pass", How: "agent tool autocommit_stage {stage:\"test-pass\"}"}, checkAutoCommit("test-pass")},
	{Exclusive{ID: "session.autocommit.build_green", Section: sectionSessionTools, Name: "Autocommit when the build is green", ConfigKey: "autocommit.build_green", How: "agent tool autocommit_stage {stage:\"build-green\"}"}, checkAutoCommit("build-green")},
	{Exclusive{ID: "session.autocommit.lint_clean", Section: sectionSessionTools, Name: "Autocommit when lint is clean", ConfigKey: "autocommit.lint_clean", How: "agent tool autocommit_stage {stage:\"lint-clean\"}"}, checkAutoCommit("lint-clean")},
	{Exclusive{ID: "session.autocommit.patch_applied", Section: sectionSessionTools, Name: "Autocommit after a verified patch", ConfigKey: "autocommit.patch_applied", How: "agent tool autocommit_stage {stage:\"patch-applied\"}"}, checkAutoCommit("patch-applied")},
}

// handleExclusivesStatus evaluates every row against this process.
func (s *Server) handleExclusivesStatus() (interface{}, *RPCError) {
	return map[string]interface{}{"items": s.exclusivesStatus()}, nil
}

func (s *Server) exclusivesStatus() []Exclusive {
	s.warmSandboxProbe(context.Background(), false)
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.funRT()
	items := make([]Exclusive, 0, len(exclusiveCatalogue))
	for _, def := range exclusiveCatalogue {
		e := def.Exclusive
		def.check(s, &e)
		if e.State == "" {
			e.State = exclusiveUnwired
		}
		items = append(items, e)
	}
	return items
}

// ── checks ────────────────────────────────────────────────────────────

func setState(e *Exclusive, state, reason string) {
	e.State, e.Reason = state, reason
}

func checkAlwaysOn(reason string) exclusiveCheck {
	return func(_ *Server, e *Exclusive) { setState(e, exclusiveOn, reason) }
}

func checkUnwired(reason string) exclusiveCheck {
	return func(_ *Server, e *Exclusive) { setState(e, exclusiveUnwired, reason) }
}

func checkUnavailable(reason string) exclusiveCheck {
	return func(_ *Server, e *Exclusive) { setState(e, exclusiveUnavailable, reason) }
}

// checkHostOnly reports a feature only the host can wire.
func checkHostOnly(who string) exclusiveCheck {
	return func(s *Server, e *Exclusive) {
		if host, ok := s.hostFeature(e.ID); ok {
			setState(e, host.State, host.Reason)
			return
		}
		setState(e, exclusiveUnwired, "wired by "+who+", which did not report to this server")
	}
}

func (s *Server) personalityLevel() personality.Level {
	if rt := s.funRTIfReady(); rt != nil {
		return rt.Level()
	}
	if s.cfg == nil {
		return personality.LevelOff
	}
	return personality.ParseLevel(s.cfg.Personality.Level)
}

func checkPersonalityGated(reason string) exclusiveCheck {
	return func(s *Server, e *Exclusive) {
		if s.personalityLevel() == personality.LevelOff {
			setState(e, exclusiveOff, "personality.level is off")
			return
		}
		setState(e, exclusiveOn, reason)
	}
}

func checkMemo(s *Server, e *Exclusive) {
	if s.memoEngine == nil {
		setState(e, exclusiveUnwired, "no MemoEngine was passed to this server; memo.phrase returns one fixed phrase")
		return
	}
	setState(e, exclusiveOn, fmt.Sprintf("Memo engine loaded with %d phrase rules matched to the work (memo.phrase); custom phrases from memo.learn persist in PostgreSQL", len(s.memoEngine.Rules())))
}

// contextEnginesHost is the host fact the runtime sets when it wires the
// context engines (prompt compression, reflexion, harness notes, standing
// orders, introspection) into every session agent.
const contextEnginesHost = "context.engines"

const cavemanReason = "caveman directives are always on: every session agent has a tokenizer and its context window, so the system prompt gains curt, blunt and caveman directives at 50%, 65% and 80% of the budget"

func checkCaveman(s *Server, e *Exclusive) {
	if _, wired := s.hostFeature(contextEnginesHost); !wired {
		setState(e, exclusiveUnwired, "prompt compression is not wired by this host, so compaction.prompt_compress has no effect here. "+cavemanReason)
		return
	}
	c := s.cfg.Compaction
	trigger := c.PromptCompressTrigger
	if trigger <= 0 || trigger > 1 {
		trigger = config.DefaultPromptCompressTrigger
	}
	if c.PromptCompress {
		setState(e, exclusiveOn, fmt.Sprintf("prompt compression is on for new chats: at %.0f%% of the budget the assembled system prompt is compressed by a cheap model (one extra call, cached per turn); scoped instructions, standing orders and harness notes stay verbatim. Also %s", trigger*100, cavemanReason))
		return
	}
	setState(e, exclusiveOff, fmt.Sprintf("prompt compression (compaction.prompt_compress) is off: switch it on to compress the system prompt with a cheap model at %.0f%% of the budget (one extra model call on those turns; it rewrites tool guidance lossily). Meanwhile %s", trigger*100, cavemanReason))
}

func checkDoom(s *Server, e *Exclusive) {
	if missing := shadows.MissingPlayerFiles(); len(missing) > 0 {
		setState(e, exclusiveUnavailable, "the js-dos player is incomplete; internal/shadows is missing "+strings.Join(missing, ", "))
		return
	}
	if s.address == "" {
		setState(e, exclusiveUnavailable, "the HTTP server has not started, so /doom is not served yet")
		return
	}
	e.How = "open " + s.address + "/doom"
	setState(e, exclusiveOn, "DOOM (shareware DOOM1.WAD) runs in the embedded js-dos 8.5.4 player (GPL-2.0, license shipped alongside), served from this server's loopback address at /doom with every emulator file on the same origin; Commander Keen and Blake Stone are not embedded")
}

func checkFunFacts(s *Server, e *Exclusive) {
	rt := s.funRTIfReady()
	n := 0
	if rt != nil {
		n = rt.facts.Count()
	}
	setState(e, exclusiveOn, fmt.Sprintf("fun.fact serves %d curated facts by category or time of day", n))
}

func checkRelationship(s *Server, e *Exclusive) {
	if s.personalityLevel() == personality.LevelOff {
		setState(e, exclusiveOff, "personality.level is off")
		return
	}
	reason := "each chat message feeds the style inferencer and blind-spot detector; style steers the system prompt and repeated task verbs (fix, refactor, debug…) produce a one-time heads-up"
	rt := s.funRTIfReady()
	home := ""
	if rt != nil {
		rt.mu.Lock()
		home = rt.home
		rt.mu.Unlock()
	}
	if home != "" {
		reason += "; cold start infers verbosity, depth, urgency and formality from the first message and saves them to memories/relationship.json"
	} else {
		reason += "; cold start is inactive because the host reported no Overkill home"
	}
	setState(e, exclusiveOn, reason)
}

func checkMovieQuotes(s *Server, e *Exclusive) {
	if s.personalityLevel() == personality.LevelOff {
		setState(e, exclusiveOff, "personality.level is off; fun.quote returns {available:false}")
		return
	}
	setState(e, exclusiveOn, fmt.Sprintf("fun.quote picks from %d categories with repeat avoidance kept for this server", len(personality.AllQuoteCategories())))
}

func checkBeats(s *Server, e *Exclusive) {
	rt := s.funRTIfReady()
	count, home := 0, ""
	if rt != nil {
		count = len(rt.beats.State().Beats)
		rt.mu.Lock()
		home = rt.home
		rt.mu.Unlock()
	}
	where := "kept in memory (no Overkill home reported)"
	if home != "" {
		where = "saved to memories/relationship-arc.json"
	}
	setState(e, exclusiveOn, fmt.Sprintf("BeatRecorder is attached to every session agent: first failure, first success, first rollback, first late-night session, first frustration signal; %d milestones so far, %s", count, where))
}

const ouroborosMismatch = "Note: this is an LLM adversarial code reviewer; time-based deploy blocking is the separate deploy-hours wall row"

func checkOuroboros(s *Server, e *Exclusive) {
	if host, ok := s.hostFeature(e.ID); ok {
		setState(e, host.State, host.Reason+". "+ouroborosMismatch)
		return
	}
	present, known := s.sessionToolPresence("wall_ouroboros")
	switch {
	case known && !present:
		setState(e, exclusiveUnwired, "wall_ouroboros is not registered for session agents. "+ouroborosMismatch)
	case s.cfg != nil && s.cfg.Ouroboros.Enabled:
		setState(e, exclusiveOn, "ouroboros.enabled is set; wall_ouroboros reviews code with the configured provider. "+ouroborosMismatch)
	default:
		setState(e, exclusiveOff, "ouroboros.enabled is false, so wall_ouroboros answers \"Ouroboros wall disabled\". "+ouroborosMismatch)
	}
}

func checkReceipts(s *Server, e *Exclusive) {
	receipts := 0
	for _, a := range s.agents {
		receipts += len(a.Receipts())
	}
	setState(e, exclusiveOn, fmt.Sprintf("every tool call of every session agent appends a SHA-256 hash-chained receipt (%d across %d live sessions). The chain is in memory per agent and no RPC exposes it yet", receipts, len(s.agents)))
}

func checkRewriter(s *Server, e *Exclusive) {
	if s.cfg != nil && s.cfg.Rewriter.Enabled {
		setState(e, exclusiveOn, "rewriter.enabled: each new session agent pipes the latest user message through the rewriter (sycophancy stripping, anti-pattern guard, optional LLM rewrite). Live sessions keep what they started with")
		return
	}
	setState(e, exclusiveOff, "rewriter.enabled is false; sessions created after enabling it get the rewriter")
}

func checkTestWalls(s *Server, e *Exclusive) {
	var live, missing []string
	regression, known := s.sessionToolPresence("regression_record")
	if !known {
		if host, ok := s.hostFeature(e.ID); ok {
			setState(e, host.State, host.Reason)
			return
		}
	}
	if regression {
		live = append(live, "regression bank tools (regression_record/list/verify)")
	}
	if arch, _ := s.sessionToolPresence("wall_architecture"); arch {
		if s.cfg != nil && !s.cfg.ArchWall.IsEnabled() {
			missing = append(missing, "architecture wall (architecture_wall.enabled is false, so wall_architecture answers \"Architecture wall disabled\")")
		} else {
			live = append(live, "architecture wall tool (built-in rules plus architecture_wall.rules_file)")
		}
	}
	if s.mcpManager != nil {
		live = append(live, "MCP shield on configured MCP servers")
	} else {
		missing = append(missing, "MCP shield (no MCP servers configured)")
	}
	switch {
	case os.Getenv("OVERKILL_NO_VERIFY") == "1":
		missing = append(missing, "test-quality wall (post-write verification is off: OVERKILL_NO_VERIFY=1)")
	case s.cfg != nil && !s.cfg.TestQuality.IsEnabled():
		missing = append(missing, "test-quality wall (test_quality.enabled is false)")
	default:
		live = append(live, "test-quality wall on Go test files the agent writes (post-write check: test functions, edge/error cases; source only, no coverage run)")
	}
	missing = append(missing, "truth-source wall (observes only through a response filter, and none is installed)")
	if len(live) == 0 {
		setState(e, exclusiveUnwired, "none of the walls is wired: "+strings.Join(missing, "; "))
		return
	}
	setState(e, exclusiveOn, "partial. Live: "+strings.Join(live, "; ")+". Not wired: "+strings.Join(missing, "; "))
}

func (s *Server) flagEnabled(name string) bool {
	return s.featureMgr != nil && s.featureMgr.Enabled(name, features.EvalContext{})
}

// checkFlagged combines a host-wired feature with its feature flag.
func checkFlagged(s *Server, e *Exclusive, flag, what string) {
	host, ok := s.hostFeature(e.ID)
	if !ok {
		setState(e, exclusiveUnwired, what+" is wired by the host, which did not report to this server")
		return
	}
	if host.State != exclusiveOn {
		setState(e, host.State, host.Reason)
		return
	}
	if !s.flagEnabled(flag) {
		setState(e, exclusiveOff, host.Reason+"; feature flag "+flag+" is off")
		return
	}
	setState(e, exclusiveOn, host.Reason+"; feature flag "+flag+" is on")
}

func checkImpossibleBench(s *Server, e *Exclusive) {
	checkFlagged(s, e, features.FlagImpossibleProbe, "the ImpossibleBench ticker")
}

func checkSpeculation(s *Server, e *Exclusive) {
	checkFlagged(s, e, features.FlagSpeculation, "the speculation engine")
	e.Reason += ". The speculative ReadCache is attached to agents but no tool reads through it, and no prefetcher runs here"
}

// sessionToolPresence reports whether a session agent has tool name.
// known is false when no session runtime exists yet to look at.
func (s *Server) sessionToolPresence(name string) (present, known bool) {
	for _, rt := range s.sessionRuntimes {
		if rt == nil || rt.Tools == nil {
			continue
		}
		known = true
		if rt.Tools.Has(name) {
			return true, true
		}
	}
	if known {
		return false, true
	}
	if s.sessionRuntimeFactory == nil && s.toolRegistry != nil {
		return s.toolRegistry.Has(name), true
	}
	return false, false
}

func checkTool(name, reason string) exclusiveCheck {
	return func(s *Server, e *Exclusive) {
		present, known := s.sessionToolPresence(name)
		if !known {
			if host, ok := s.hostFeature(e.ID); ok {
				setState(e, host.State, host.Reason)
				return
			}
			setState(e, exclusiveUnwired, "no session has been opened and the host did not report "+name)
			return
		}
		if !present {
			setState(e, exclusiveUnwired, name+" is not registered for session agents")
			return
		}
		setState(e, exclusiveOn, reason)
	}
}

func checkSeahorse(s *Server, e *Exclusive) {
	if host, ok := s.hostFeature(e.ID); ok {
		setState(e, host.State, host.Reason)
		return
	}
	if s.cfg == nil {
		setState(e, exclusiveUnwired, "no configuration")
		return
	}
	strategy, err := s.cfg.Compaction.ResolveStrategy(s.db != nil)
	if err != nil {
		setState(e, exclusiveOff, err.Error())
		return
	}
	if strategy == "seahorse" {
		depth := s.cfg.Compaction.SeahorseDepthWarningLevel()
		setState(e, exclusiveOn, fmt.Sprintf("compaction strategy resolves to seahorse: durable DAG summaries in PostgreSQL (leaf summaries of token-budget chunks, condensed into deeper nodes), DAG memory tools, and a depth warning from summary depth %d (compaction.seahorse_depth_warning)", depth))
		return
	}
	setState(e, exclusiveOff, "compaction strategy resolves to "+strategy)
}

func checkEscalator(s *Server, e *Exclusive) {
	reason := "every agent error climbs a per-class 10-tier ladder and emits a diagnostic_suggestion event"
	if present, known := s.sessionToolPresence("failhypo_search"); known && !present {
		reason += "; failhypo_search is not registered here"
	} else if known {
		reason += "; failhypo_search is registered"
	}
	setState(e, exclusiveOn, reason)
}

func checkCredit(s *Server, e *Exclusive) {
	if s.creditAnalyzer == nil {
		setState(e, exclusiveUnwired, "no credit analyzer on this server")
		return
	}
	setState(e, exclusiveOn, "each completed turn folds its actions (tool calls, errors, recoveries) and outcome into the in-memory credit analyzer. It is not persisted and no RPC exposes the lift report yet")
}

func checkBehaviourDrift(s *Server, e *Exclusive) {
	rt := s.funRTIfReady()
	home, checks, last := "", 0, ""
	if rt != nil {
		rt.mu.Lock()
		home, checks, last = rt.home, rt.driftChecks, rt.lastDrift
		rt.mu.Unlock()
	}
	if home == "" {
		setState(e, exclusiveUnwired, "the per-turn behaviour check needs the Overkill home, which the host did not report")
		return
	}
	dc := config.DefaultDriftConfig()
	if s.cfg != nil {
		dc = s.cfg.Drift
	}
	reason := fmt.Sprintf("after each turn the session's tool calls per turn, error count and length are compared with drift/baseline.json (flagged at |z| >= %.1f once %d sessions are in) and folded in; %d checks so far. It watches how the agent behaves, not what it builds", dc.Threshold(), dc.MinSessions(), checks)
	if last != "" {
		reason += "; last finding: " + last
	}
	setState(e, exclusiveOn, reason)
}

func checkIntentDrift(s *Server, e *Exclusive) {
	rt := s.funRTIfReady()
	home := ""
	if rt != nil {
		rt.mu.Lock()
		home = rt.home
		rt.mu.Unlock()
	}
	if s.cfg != nil && !s.cfg.Drift.IntentEnabled {
		setState(e, exclusiveOff, "drift.intent_enabled is off, so no check runs after turns; `overkill drift check` still runs one on demand")
		return
	}
	reason := "after each turn the session's goal, plan, enabled standing orders and the workspace's AGENTS.md / CLAUDE.md are read for technology and structure commitments (\"no SQLite\", \"Go + Postgres only\", \"don't edit website/\") and compared with the repository's manifests, file types and new or changed files"
	if home == "" {
		reason += ". Without the Overkill home there is no baseline and divergences are not written to Alerts"
	} else {
		reason += "; new divergences are written to Alerts with their evidence"
	}
	if rt == nil {
		setState(e, exclusiveOn, reason+". No session has finished a turn yet")
		return
	}
	checks, last, lastErr, alerted := rt.intent.snapshot()
	reason += fmt.Sprintf(". %d checks so far, %d alerts", checks, alerted)
	switch {
	case lastErr != "":
		reason += "; the last check failed: " + lastErr
	case last != nil:
		reason += fmt.Sprintf("; last check of %s: %d commitments, %d divergences", last.Workspace, len(last.Commitments), len(last.Divergences))
		if last.Note != "" {
			reason += " (" + last.Note + ")"
		}
		for i, d := range last.Divergences {
			if i == 3 {
				reason += fmt.Sprintf("; and %d more", len(last.Divergences)-3)
				break
			}
			reason += "; " + d.Message
		}
	}
	setState(e, exclusiveOn, reason)
}

func checkFeatureFlags(s *Server, e *Exclusive) {
	if s.featureMgr == nil {
		setState(e, exclusiveUnwired, "no feature manager on this server")
		return
	}
	setState(e, exclusiveOn, fmt.Sprintf("each turn appends the \"prompt\" tag text of every flag enabled for the session (rollout percentages split sessions for A/B tests); %d flags carry a prompt section", countPromptFlags(s.featureMgr)))
}
