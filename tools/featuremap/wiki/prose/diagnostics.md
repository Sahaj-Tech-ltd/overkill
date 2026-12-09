## What this subsystem is

The code here does two jobs.

- **Checking the installation.** `internal/doctor` and its `checks` folder hold the subsystem self-test that [[cli:overkill doctor]] runs, and `internal/doctor/health` adds a separate detect, repair and re-check registry that the daemon runs at boot.
- **Helping the agent after a failure.** `internal/diagnostic` defines a ten-rung verification ladder. [[go:internal/agent.diagnosticEscalator]] climbs it automatically when an agent step returns an error, and the [[tool:diagnose_next_tier]] tool lets the model ask for the next rung itself.

`internal/diagnostic` also contains an LLM-based root-cause analyzer, which nothing in production uses (see Known gaps).

## The doctor command

[[go:cmd/overkill.doctorCmd]] ([[file:cmd/overkill/doctor.go#L29-L90]]):

1. With `--backup` or `--restore` it only dumps or restores the database.
2. Otherwise it builds a [[go:internal/doctor.Runner]] and registers every check with [[go:internal/doctor/checks.RegisterAll]] ([[file:internal/doctor/checks/checks.go#L42-L64]]). The checks cover config, providers and the model catalog, MCP, LSP, plugins, sync, ACP, gateway environment, the database, tokenizer, tools, hooks, skills, filesystem, disk, bridge, memory, the terminal cell renderer, animations and the version.
3. [[go:internal/doctor.Runner.Run]] runs the checks marked parallel first, up to 8 at a time, and then the serial ones (such as filesystem and database). Each check gets 5 seconds by default and the whole run gets 30 seconds ([[file:internal/doctor/runner.go#L79-L86]]). [[go:internal/doctor.safeInvoke]] turns a panic in one check into a fail result instead of ending the sweep.
4. The [[go:internal/doctor.Summary]] is printed with [[go:internal/doctor.PrettyPrint]] or as JSON (`--json`). `--fail-on` decides whether warnings or only failures make the exit code non-zero.

Some checks reach outside the machine. The provider check sends an HTTP GET to each provider's endpoint, does not follow redirects, and removes the key from any text it reports ([[go:internal/doctor/checks.RegisterProviders]], [[go:internal/doctor/checks.redactProbeText]]).

The desktop shows the same report in its Health tab. The tab's render function ([[file:desktop/src/team.js#L3607-L3609]]) calls [[preload:overkill.cli.doctor]], and the Electron main process runs `doctor --json` on the bundled binary with a 180-second timeout ([[file:desktop/src/main.cjs#L392]]). The tab sorts checks by status, failures first ([[file:desktop/src/team.js#L3607-L3611]]).

## The health registry

[[go:internal/doctor/health.HealthCheck]] is a richer interface. A check can repair what it finds, and [[go:internal/doctor/health.Registry.RunDoctor]] then runs detect again to confirm the repair, with up to 8 checks in parallel ([[file:internal/doctor/health/health.go#L129-L227]]). Plugin-owned checks are skipped unless asked for. The daemon runs [[go:internal/doctor/health.RunDoctor]] once at start, in the background with a 30-second limit, and prints a count of findings when there are any ([[file:cmd/overkill/daemon.go#L173-L189]]).

## The diagnostic ladder

[[go:internal/diagnostic.Tier]] lists ten rungs in order: compile, unit test, broader test, lint, CLI, curl, headless browser, property test, bisect and human-in-the-loop bash ([[file:internal/diagnostic/ladder.go#L33-L46]]). Each rung has a name, a description, and [[go:internal/diagnostic.Tier.SuggestedCommand]], which gives a command for Go, Rust, TypeScript or Python. A [[go:internal/diagnostic.Ladder]] holds a current rung, and [[go:internal/diagnostic.Ladder.Climb]] moves it up one.

### Automatic escalation inside the agent

When a step fails, [[go:internal/agent.Agent.runAdmitted]] calls [[go:internal/agent.Agent.emitRecovery]] ([[file:internal/agent/agent.go#L1577]]). The streaming loop calls it too ([[file:internal/agent/stream.go#L350]]). A step returns an error only when the provider is missing, the budget check fails, the provider call fails or the context is cancelled. A failing tool does not count: its error goes back to the model as a tool result ([[file:internal/agent/react.go#L244-L251]]). So compile or test output from a tool never reaches the escalator. After the recovery report and the [[event:recovery]] event, emitRecovery asks the agent's escalator for a suggestion ([[file:internal/agent/agent.go#L1815-L1840]]):

1. [[go:internal/agent.classifyForLadder]] sorts the error text into one of six classes by keyword: test, runtime, compile, lint, network or unknown ([[file:internal/agent/diagnostic_escalation.go#L87-L110]]).
2. [[go:internal/agent.diagnosticEscalator.suggest]] keeps one ladder per class. On the first sighting, the ladder starts at the class's natural rung from [[go:internal/agent.initialTierFor]]; each later sighting climbs one rung. After 64 classes, new classes share an overflow ladder ([[file:internal/agent/diagnostic_escalation.go#L50-L82]]).
3. The agent records the class so the next successful turn can count a recovery (only the blocking path counts it, and no learning recorder is installed; see [[page:agent-loop]] and [[page:skills]]), and emits [[event:diagnostic_suggestion]] with the rung, its description, the suggested command and whether the ladder is exhausted.

The suggestion is advice only. Nothing runs the command, although the harness digest passes it back to the model (see below). See [[feature:diagnostic-escalator]].

### The diagnose tool

[[tool:diagnose_next_tier]] ([[go:internal/tools.DiagnoseNextTierTool.Execute]]) is always registered by the tool factory ([[file:internal/tools/factory.go#L200]]). Given the rung the model just tried and an optional language, it returns the next rung, its description and a suggested command for that language. It reports exhausted when the current rung is the last one ([[file:internal/tools/diagnose.go#L43-L76]]). Dead-end avoidance is a separate tool, [[tool:failhypo_search]], which searches the store of failed hypotheses.

## How it reaches the UI

- The desktop Health tab is the only direct UI for the doctor.
- The escalator appears to users only as a line in the Exclusives list. [[go:internal/api.checkEscalator]] reports it as on and says whether [[tool:failhypo_search]] is registered ([[file:internal/api/exclusives.go#L452-L460]]). The list is fetched through [[rpc:exclusives.status]].
- [[event:diagnostic_suggestion]] goes to the agent's event bus and the routine forwarder (see [[page:agent-loop]]). It is also one of the default harness digest kinds, so while [[cfg:harness_digest.enabled]] is on the model sees the suggestion as a short note in its next request ([[file:internal/agent/harness_digest.go#L46-L60]]). No desktop or TUI code shows the event itself.

## Known gaps

- **The health registry is empty.** No production code calls [[go:internal/doctor/health.Register]], so the daemon's boot sweep always finds nothing.
- **The older doctor is unused.** [[go:internal/doctor.NewDoctor]] (with [[go:internal/doctor.Doctor.RunAndFix]] and the config and folder fixes in fixes.go) has no production caller. Only the [[go:internal/doctor.Runner]] path is live.
- **The analyzer is dead.** [[go:internal/diagnostic.NewAnalyzer]] has no production caller, so [[go:internal/diagnostic.Analyzer.Analyze]] never runs.
- **Suggestions always use Go commands.** The automatic escalator asks for commands with the language fixed to "go" ([[file:internal/agent/diagnostic_escalation.go#L79]]), whatever the project's language.
- **The ladder does not match the claim.** The feature description promises a ladder from retry to structural fix. The real rungs are verification checks, and they are only suggested ([[feature:diagnostic-escalator]] is claim-partial).
