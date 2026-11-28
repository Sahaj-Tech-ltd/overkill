## What this subsystem is

This page groups the parts of Overkill that watch what agents do and feed it back, each wired separately:

- **Project skill evolution** ([[feature:project-skill-evolution]]): records each turn and proposes workspace skills, which a person reviews.
- **Correction learning**: stores "no, do it this way" messages in PostgreSQL and replays the closest ones in later prompts.
- **The journal** ([[feature:journal-flight-recorder]]): a JSONL flight recorder with replay, search, an LLM-written diary and an SSE dashboard.
- **Drift** ([[feature:drift-detector]]): a running baseline of per-session behaviour numbers.
- **Introspection** ([[feature:knowledge-introspection]]): LLM-generated notes the agent can read back.
- **Turn cost** ([[feature:usage-cost-tracking]]): the per-session spending ledger and [[cli:overkill usage]].

## Project skill evolution

**Engine.** Each API session gets a [[go:internal/learning.Engine]] from [[go:internal/api.NewSessionEvolution]] ([[file:internal/api/evolution_runtime.go#L21-L69]]). Records and skills live under a per-workspace folder in the home's learning folder, keyed by [[go:internal/learning.WorkspaceScope]]. Configured secrets are passed in for redaction. The draft generator uses the session's provider and model with a 2,048-token cap and a 15-second timeout. It is admitted only when [[go:internal/cost.Tracker]] says the budget allows it, and it refuses to run when dollar limits are set but the model has no pricing. Its usage is recorded as task skill-evolution. [[go:internal/api.Server.createAgent]] attaches the engine with [[go:internal/agent.Agent.SetEvolutionEngine]] ([[file:internal/api/handlers.go#L1398-L1415]]). The CLI does the same through the runtime's factory ([[file:cmd/overkill/run.go#L297-L303]]).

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

**RPC and UI.** [[go:internal/api.Server.handleEvolution]] serves [[rpc:evolution.list]], [[rpc:evolution.generate]], [[rpc:evolution.review]], [[rpc:evolution.apply]] and [[rpc:evolution.rollback]]. It takes the session's operation lock, and generate needs a durable cost tracker and has a 20-second timeout ([[file:internal/api/evolution_runtime.go#L72-L128]]). They are deliberately not exposed as tools. On the desktop, the Project skills panel ([[ui:desktop#project-skills]], [[ui:desktop#skill-generate]], [[ui:desktop#skill-refresh]]) calls [[preload:overkill.evolution]]. The main process checks the operation name and the draft id format before forwarding it ([[file:desktop/src/main.cjs#L787-L802]]). The panel's list renders approve, reject, apply and roll-back buttons per draft status, and each button runs [[js:desktop/src/evolution.js#create.act]] ([[file:desktop/src/evolution.js#L23-L46]]).

## Correction learning

[[go:internal/learning.Store]] is a PostgreSQL table of corrections, opened with a cap of 1,000 rows ([[file:cmd/overkill/runtime_setup.go#L140]]). When [[go:internal/learning.IsCorrection]] matches a user message, [[go:internal/agent.Agent.recordCorrectionIfNeeded]] saves it. Before a turn, [[go:internal/agent.Agent.injectLearningCorrections]] fetches the top 3 matches from [[go:internal/learning.Store.FindCorrections]] and appends them as a system message ([[file:internal/agent/agent.go#L2960-L3009]]). The store is attached in the API ([[file:internal/api/handlers.go#L1514]]) and in the CLI ([[file:cmd/overkill/run.go#L459]]).

## Journal

[[go:internal/journal.FlightRecorder.Record]] appends an [[go:internal/journal.Entry]] to one JSONL file per UTC day in the journal's raw folder ([[file:internal/journal/recorder.go#L30-L60]]). Readers are:
- [[go:internal/journal.FlightRecorder.Replay]];
- [[go:internal/journal.FlightRecorder.SearchFlight]] and [[go:internal/journal.FlightRecorder.TimelineFlight]], behind the journal tools the session runtime wires in ([[file:cmd/overkill/runtime_setup.go#L310-L312]]);
- [[go:internal/journal.Summarizer.NarrateSession]], which writes the diary with the provider's cheapest model ([[file:cmd/overkill/run.go#L954-L994]]).

The daemon starts [[go:internal/journal.DashboardServer]] on [[http:ANY /dashboard/events]]. It is loopback-only unless OVERKILL_DASHBOARD_LISTEN is set, and bearer-protected when OVERKILL_DASHBOARD_TOKEN is set ([[file:cmd/overkill/daemon.go#L370-L380]]). The only broadcaster is task completion, which sends [[event:alert]] ([[file:cmd/overkill/task_completion.go#L44-L50]]).

On the desktop, [[js:desktop/src/agent-hub.cjs#AgentHub.journalEvent]] writes Claude Code and Codex hub sessions into the same files ([[file:desktop/src/agent-hub.cjs#L2127-L2143]]). The Journal tab of the memory panel lists sessions and offers Replay, Behaviour scan and Diary, each running a CLI command ([[file:desktop/src/team.js#L3246-L3260]]).

## Drift

[[go:internal/drift.Baseline]] keeps Welford running stats per metric. [[go:internal/drift.Baseline.Compare]] reports metrics whose z-score passes the threshold, once enough sessions are folded in ([[file:internal/drift/drift.go#L182-L220]]). The API registers an after-turn hook that calls [[go:internal/api.funRuntime.checkDrift]]. That function samples tool calls per turn, errors and turn count, compares them with the baseline file at threshold 2.0, logs any findings and folds the sample in ([[file:internal/api/fun_rpc.go#L346-L381]], [[file:internal/api/fun_rpc.go#L397-L405]]). [[go:cmd/overkill.runAgent]] does the same from an after-tool-call hook, and [[go:cmd/overkill.finalizeSession]] does it again when the session ends ([[file:cmd/overkill/run.go#L333-L340]], [[file:cmd/overkill/run.go#L870-L885]]). The desktop sees it only as the status line from [[go:internal/api.checkDrift]] on [[rpc:exclusives.status]].

## Introspection

[[cli:overkill introspect]] writes CODEBASE.md, MODEL_CARD.md, KNOWN_ISSUES.md and ARCHITECTURE.md into the home's introspection folder ([[file:cmd/overkill/introspect.go#L44-L60]]). [[tool:overkill_introspect]] reads them back ([[go:internal/tools.IntrospectTool.Execute]]). The factory registers it only when an introspection folder is configured ([[file:internal/tools/factory.go#L182-L183]]).

## Cost

[[go:internal/api.turnCostLedger]] is installed on every API agent when the server has a cost tracker. Without one, a safety profile's monthly cap is only logged as unenforceable ([[file:internal/api/handlers.go#L1475-L1479]]). Before each model call, [[go:internal/api.turnCostLedger.Check]] enforces [[cfg:cost.daily_limit_usd]], [[cfg:cost.per_task_limit_usd]] and [[cfg:cost.rolling_limit_usd]], read live from the server config. It also enforces the safety profile's monthly cap, and refuses unpriced models when limits are set ([[file:internal/api/turn_cost.go#L62-L119]]). [[go:internal/api.turnCostLedger.Record]] writes each call under the task id chat. [[cli:overkill usage]] prints totals by model and provider from [[go:internal/cost.Tracker]] ([[file:cmd/overkill/usage_cmd.go#L26-L105]]). The desktop reads the same records through [[preload:overkill.chat.usage]], which calls [[rpc:session.usage]] ([[file:desktop/src/chat-controls.cjs#L103-L108]]).

## Known gaps

- **Overkill's own sessions are not journaled.** [[go:internal/agent.Agent.SetFlightRecorder]] has no caller, so the agent never writes to the journal. Only desktop hub sessions are recorded, yet the desktop Journal tab says Overkill sessions are recorded too. CLI diary narration reads the same files, so for Overkill sessions it finds nothing.
- **Most journal internals are unused.** Per-type recorder helpers, [[go:internal/journal.CompressionQueue]], [[go:internal/journal.JournalQuery]], [[go:internal/journal.VectorEnabledStore]] and [[go:internal/journal.DashboardServer.BroadcastObservation]] have no production callers. The dashboard never streams observations.
- **Drift measures behaviour, not plans.** It compares behaviour numbers, not plans with code, which is why [[feature:drift-detector]] is claim-contradicts. The metric named error rate is fed a raw error count. The API folds the running session in after every turn, so one long session counts as many samples.
- **Introspection does not read the repository.** [[go:internal/introspection.generateFile]] sends only the file name, with a generic system prompt ([[file:internal/introspection/generators.go#L37-L50]]). No repository content is read. Scanner-based helpers such as [[go:internal/introspection.WriteCodebaseFromScan]] are dead code.
- **Judging does not affect clustering.** In the cold path, the judge's decision is written to a loop copy, so it never changes which records are clustered ([[file:internal/learning/evolution.go#L265-L278]]).
- **Which clusters get drafts is random.** Clusters come out of a Go map, so with more than 8 qualifying tool signatures a different 8 may be drafted each run ([[file:internal/learning/evolution.go#L448-L457]], [[file:internal/learning/evolution.go#L293-L296]]).
- **Usage bypasses the managed database.** [[go:cmd/overkill.openCostTracker]] reads only DATABASE_URL or [[cfg:database_url]], so [[cli:overkill usage]] ignores the managed local database. It also prints its by-model and by-provider maps in random order.
