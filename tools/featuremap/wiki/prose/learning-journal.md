## What this subsystem is

This page groups the parts of Overkill that watch what agents do and feed it back, each wired separately:

- **Project skill evolution** ([[feature:project-skill-evolution]]): records each turn and proposes workspace skills, which a person reviews.
- **Correction learning**: stores "no, do it this way" messages in PostgreSQL and replays the closest ones in later prompts.
- **The journal** ([[feature:journal-flight-recorder]]): a JSONL flight recorder with replay, search, an LLM-written diary and an SSE dashboard.
- **Drift** ([[feature:drift-detector]]): two detectors. One keeps a running baseline of per-session behaviour numbers. The other compares the plan, goal, standing orders and AGENTS.md with the repository.
- **Introspection** ([[feature:knowledge-introspection]]): notes about the workspace, built from its real content, that the agent can read back.
- **Turn cost** ([[feature:usage-cost-tracking]]): the per-session spending ledger and [[cli:overkill usage]].

## Project skill evolution

**Engine.** Each API session gets a [[go:internal/learning.Engine]] from [[go:internal/api.NewSessionEvolution]] ([[file:internal/api/evolution_runtime.go#L21-L69]]). Records and skills live under a per-workspace folder in the home's learning folder, keyed by [[go:internal/learning.WorkspaceScope]]. Configured secrets are passed in for redaction. The draft generator uses the session's provider and model with a 2,048-token cap and a 15-second timeout. It is admitted only when [[go:internal/cost.Tracker]] says the budget allows it, and it refuses to run when dollar limits are set but the model has no pricing. Its usage is recorded as task skill-evolution. [[go:internal/api.Server.createAgent]] attaches the engine with [[go:internal/agent.Agent.SetEvolutionEngine]] ([[file:internal/api/handlers.go#L1505-L1522]]). The CLI does the same through the runtime's factory ([[file:cmd/overkill/run.go#L311-L317]]).

**Hot path.** At the end of every turn, [[go:internal/agent.Agent.recordEvolutionTurn]] builds a [[go:internal/learning.LearningRecord]] from the history since the last user message ([[file:internal/agent/evolution_capture.go#L28-L71]]). The record holds:
- a SHA-256 hash of the task text, not the text;
- up to 32 tool names, with a generic error flag when a tool failed (no arguments or output are copied);
- the final reply.

[[go:internal/learning.Engine.RecordTurn]] adds it under a file lock, stamped with the workspace hash, and rewrites the file with the retained records ([[file:internal/learning/evolution_storage.go#L236-L290]]). Retention is capped at 30 days. A failure emits [[event:evolution_record_failed]].

**Cold path.** [[go:internal/learning.Engine.RunColdPath]] runs only on request ([[file:internal/learning/evolution.go#L229-L357]]):
1. it refuses apply mode outright;
2. it filters the records to the workspace scope;
3. it judges each record with [[go:internal/learning.HeuristicJudge]];
4. it clusters them with [[go:internal/learning.HeuristicClusterer]], which keeps one representative per tool signature seen at least three times ([[file:internal/learning/evolution.go#L437-L467]]);
5. it asks the generator for at most 8 drafts.

Each draft keeps only its content fields, is scanned for secrets and is validated (skill name, draft type, change kind). A failing draft is stored as quarantined with its body removed; the rest become candidates.

**Review and apply.** [[go:internal/learning.Engine.ReviewDraft]], [[go:internal/learning.Engine.ApplyReviewedDraft]] and [[go:internal/learning.Engine.RollbackDraft]] move a draft through accepted, applied and rolled back. Apply refuses when the target skill changed since review (base hash check), re-runs the secret scan, and backs up the old body first ([[file:internal/learning/evolution_drafts.go#L189-L267]]). Applied skills reach the prompt through [[go:internal/agent.Agent.withEvolutionGuidance]]. It appends them under a header saying they are subordinate to tool permissions and the user's request ([[file:internal/agent/evolution_capture.go#L87-L110]]). A load failure emits [[event:evolution_guidance_unavailable]].

**RPC and UI.** [[go:internal/api.Server.handleEvolution]] serves [[rpc:evolution.list]], [[rpc:evolution.generate]], [[rpc:evolution.review]], [[rpc:evolution.apply]] and [[rpc:evolution.rollback]]. It takes the session's operation lock, and generate needs a durable cost tracker and has a 20-second timeout ([[file:internal/api/evolution_runtime.go#L72-L128]]). They are deliberately not exposed as tools. On the desktop, the Project skills panel ([[ui:desktop#project-skills]], [[ui:desktop#skill-generate]], [[ui:desktop#skill-refresh]]) calls [[preload:overkill.evolution]]. The main process checks the operation name and the draft id format before forwarding it ([[file:desktop/src/main.cjs#L771-L786]]). The panel's list renders approve, reject, apply and roll-back buttons per draft status, and each button runs [[js:desktop/src/evolution.js#create.act]] ([[file:desktop/src/evolution.js#L23-L46]]).

## Correction learning

[[go:internal/learning.Store]] is a PostgreSQL table of corrections, opened with a cap of 1,000 rows ([[file:cmd/overkill/runtime_setup.go#L145]]). When [[go:internal/learning.IsCorrection]] matches a user message, [[go:internal/agent.Agent.recordCorrectionIfNeeded]] saves it. Before a turn, [[go:internal/agent.Agent.injectLearningCorrections]] fetches the top 3 matches from [[go:internal/learning.Store.FindCorrections]] and appends them as a system message ([[file:internal/agent/agent.go#L3077-L3126]]). The store is attached in the API ([[file:internal/api/handlers.go#L1636]]) and in the CLI ([[file:cmd/overkill/run.go#L476]]).

## Journal

[[go:internal/journal.FlightRecorder.Record]] appends an [[go:internal/journal.Entry]] to one JSONL file per UTC day in the journal's raw folder ([[file:internal/journal/recorder.go#L30-L60]]). Readers are:
- [[go:internal/journal.FlightRecorder.Replay]];
- [[go:internal/journal.FlightRecorder.SearchFlight]] and [[go:internal/journal.FlightRecorder.TimelineFlight]], behind the journal tools the session runtime wires in ([[file:cmd/overkill/runtime_setup.go#L320-L322]]);
- [[go:internal/journal.Summarizer.NarrateSession]], which writes the diary with the provider's cheapest model ([[file:cmd/overkill/run.go#L975-L1015]]).

The daemon starts [[go:internal/journal.DashboardServer]] on [[http:ANY /dashboard/events]]. It is loopback-only unless OVERKILL_DASHBOARD_LISTEN is set, and bearer-protected when OVERKILL_DASHBOARD_TOKEN is set ([[file:cmd/overkill/daemon.go#L371-L381]]). The only broadcaster is task completion, which sends [[event:alert]] ([[file:cmd/overkill/task_completion.go#L44-L50]]).

On the desktop, [[js:desktop/src/agent-hub.cjs#AgentHub.journalEvent]] writes Claude Code and Codex hub sessions into the same files ([[file:desktop/src/agent-hub.cjs#L2216-L2232]]). The Journal tab of the memory panel lists sessions and offers Replay, Behaviour scan and Diary, each running a CLI command ([[file:desktop/src/team.js#L3276-L3290]]).

## Drift

Both detectors live in [[file:internal/drift]].

**Behaviour baseline.** [[go:internal/drift.Baseline]] keeps Welford running stats per metric. [[go:internal/drift.Baseline.Compare]] reports metrics whose z-score passes the threshold, once enough sessions are folded in ([[file:internal/drift/drift.go#L191-L229]]). [[go:internal/api.Server.attachExclusives]] registers an after-turn hook that calls [[go:internal/api.funRuntime.checkDrift]]. That function samples tool calls per turn, errors and turn count, compares them with the baseline file, logs any findings and folds the sample in ([[file:internal/api/fun_rpc.go#L350-L385]]). The threshold is [[cfg:drift.behaviour_threshold]] (default 2.0) and the minimum session count is [[cfg:drift.behaviour_min_sessions]] (default 5) ([[file:internal/config/config.go#L330-L354]]). [[go:cmd/overkill.runAgent]] does the same from an after-tool-call hook, and [[go:cmd/overkill.finalizeSession]] does it again when the session ends. Both read the thresholds through [[go:cmd/overkill.driftCompareOptions]] ([[file:cmd/overkill/run.go#L350-L375]], [[file:cmd/overkill/run.go#L878-L897]]). The Exclusives row from [[go:internal/api.checkBehaviourDrift]] shows the check count and the last finding.

**Intent drift.** This detector compares what the session says it will build with the repository. [[go:internal/drift.GatherSources]] reads the goal, the plan, any plan files, the enabled standing orders and the workspace's instruction files ([[cfg:drift.instruction_files]], default AGENTS.md and CLAUDE.md) ([[file:internal/drift/commitments.go#L434-L455]]). [[go:internal/drift.ExtractCommitments]] finds two kinds of commitment with fixed grammar rules: forbid ("no SQLite", "don't edit website/") and exclusive ("Go + Postgres only") ([[file:internal/drift/commitments.go#L37-L46]]). There is no built-in list of technologies. The terms are the plan's own words. [[go:internal/drift.ScanRepository]] lists manifests, dependencies, file types and new or changed files, up to [[cfg:drift.intent_max_files]]. [[go:internal/drift.CheckIntent]] then reports a forbidden term that appears as a direct dependency, a file type, a new file or a changed path, and stack items outside an exclusive commitment ([[file:internal/drift/intent.go#L96-L163]]). The first check of a workspace stores a baseline. A rebaseline stores an accepted one, and from then on only that baseline decides what counts as new.

In the API, the same after-turn hook calls [[go:internal/api.intentState.checkIntentAsync]]. It runs [[go:internal/api.runIntentCheck]] in the background with a two-minute limit, one check per session at a time ([[file:internal/api/intent_drift.go#L55-L102]]). New divergences go to the alert store through [[go:internal/drift.AlertNewDivergences]], which records them so they are not alerted twice. [[cfg:drift.intent_enabled]] (default on) gates the check. A change through config.update also calls [[go:internal/api.intentState.setEnabled]], so running sessions follow the switch at once ([[file:internal/api/exclusives_config.go#L106-L109]]). [[cli:overkill drift check]] runs one check on demand, with flags for a session's plan, a goal, plan files, alerts and a rebaseline ([[file:cmd/overkill/drift_cmd.go#L32-L100]]). On the desktop, Check plan drift in the Alerts tab runs [[js:desktop/src/team.js#runDrift]], which calls [[preload:overkillTeam.driftCheck]]. The main process runs that command with alerts on, in the chat backend's home, so it shares the per-turn check's baseline and alerted set ([[file:desktop/src/team-extras.cjs#L358-L368]]). [[js:desktop/src/team.js#paintDrift]] lists each divergence with its evidence and offers "Accept current state as baseline". The Exclusives row comes from [[go:internal/api.checkIntentDrift]].

## Introspection

[[cli:overkill introspect]] writes CODEBASE.md, ARCHITECTURE.md, KNOWN_ISSUES.md and MODEL_CARD.md into a per-workspace folder under the home, named by [[go:internal/introspection.WorkspaceDir]] ([[file:cmd/overkill/introspect.go#L21-L50]]). By default it writes only missing notes. [[go:internal/introspection.GatherRepo]] reads the repository once: a structural scan, the README head, a docs outline and TODO markers, each clipped to a share of [[cfg:introspection.max_input_chars]] ([[file:internal/introspection/sources.go#L221-L244]]). The three prose notes send that material to the model with a system prompt that says to use only what is given ([[file:internal/introspection/generators.go#L56-L103]]). Without a provider, CODEBASE.md is the scan itself and KNOWN_ISSUES.md is the marker list. MODEL_CARD.md never calls a model: [[go:internal/introspection.RenderModelCard]] builds it from the provider's model metadata.

[[tool:overkill_introspect]] reads the notes back ([[go:internal/tools.IntrospectTool.Execute]]). [[go:cmd/overkill.wireIntrospection]] runs for every agent through the context engines. It adds the tool when the registry lacks it (gateway registries did), adds a prompt section that lists the notes and the head of CODEBASE.md when [[cfg:introspection.inject]] is on, and registers /introspect, whose regenerate verb runs in the background and adds a harness note when done ([[file:cmd/overkill/context_engines.go#L386-L431]]).

## Cost

[[go:internal/api.turnCostLedger]] is installed on every API agent when the server has a cost tracker. Without one, a safety profile's monthly cap is only logged as unenforceable ([[file:internal/api/handlers.go#L1594-L1598]]). Before each model call, [[go:internal/api.turnCostLedger.Check]] enforces [[cfg:cost.daily_limit_usd]], [[cfg:cost.per_task_limit_usd]] and [[cfg:cost.rolling_limit_usd]], read live from the server config. It also enforces the safety profile's monthly cap, and refuses unpriced models when limits are set ([[file:internal/api/turn_cost.go#L62-L119]]). [[go:internal/api.turnCostLedger.Record]] writes each call under the task id chat. [[cli:overkill usage]] prints totals by model and provider from [[go:internal/cost.Tracker]] ([[file:cmd/overkill/usage_cmd.go#L26-L105]]). The desktop reads the same records through [[preload:overkill.chat.usage]], which calls [[rpc:session.usage]] ([[file:desktop/src/chat-controls.cjs#L135-L140]]).

## Known gaps

- **Overkill's own sessions are not journaled.** [[go:internal/agent.Agent.SetFlightRecorder]] has no caller, so the agent never writes to the journal. Only desktop hub sessions are recorded, yet the desktop Journal tab says Overkill sessions are recorded too. CLI diary narration reads the same files, so for Overkill sessions it finds nothing.
- **Most journal internals are unused.** Per-type recorder helpers, [[go:internal/journal.CompressionQueue]], [[go:internal/journal.JournalQuery]], [[go:internal/journal.VectorEnabledStore]] and [[go:internal/journal.DashboardServer.BroadcastObservation]] have no production callers. The dashboard never streams observations.
- **The behaviour baseline counts samples, not sessions.** The metric named error rate is fed a raw error count. The API folds the running session in after every turn, so one long session counts as many samples.
- **The scan-only helper is unused.** [[go:internal/introspection.WriteCodebaseFromScan]] has no production caller. The generators call the scanner through [[go:internal/introspection.GatherRepo]] instead.
- **Judging does not affect clustering.** In the cold path, the judge's decision is written to a loop copy, so it never changes which records are clustered ([[file:internal/learning/evolution.go#L265-L278]]).
- **Which clusters get drafts is random.** Clusters come out of a Go map, so with more than 8 qualifying tool signatures a different 8 may be drafted each run ([[file:internal/learning/evolution.go#L448-L457]], [[file:internal/learning/evolution.go#L293-L296]]).
- **Usage bypasses the managed database.** [[go:cmd/overkill.openCostTracker]] reads only DATABASE_URL or [[cfg:database_url]], so [[cli:overkill usage]] ignores the managed local database. It also prints its by-model and by-provider maps in random order.
