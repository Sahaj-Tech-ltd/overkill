## What this subsystem is

Every chat turn in Overkill, from the CLI, the TUI, the desktop app or a gateway, ends up inside one struct: [[go:internal/agent.Agent]]. It owns the conversation history, the tool registry, the provider and a long list of optional collaborators (scanners, hooks, receipts, steering queue, compactor, reflector). The loop itself is a classic ReAct cycle: ask the model, run the tool calls it returns, append the results, ask again, until the model answers without tools or a limit is hit.

There are two entry points that share most of their helpers:

- [[go:internal/agent.Agent.Run]] is the blocking path. `overkill run` (the CLI) calls it ([[file:cmd/overkill/run.go#L676-L691]]), and so does [[go:internal/api.Server.handleAgentSend]] when [[rpc:agent.send]] arrives as a plain RPC. Sequential sub-items skip `Run` and re-enter [[go:internal/agent.Agent.runAdmitted]] under the same admission ([[file:internal/agent/agent.go#L3092]]).
- [[go:internal/agent.Agent.Stream]] is the streaming path. The API server's stream handler [[go:internal/api.Server.handleStream]] calls it ([[file:internal/api/server.go#L775]]). The desktop and TUI send their chat turns to that handler as [[rpc:agent.send]] ([[file:desktop/src/backend.cjs#L149-L151]]), so they use this path, as do chat gateways ([[file:internal/gateway/dispatch.go#L704]]).

## The blocking path, step by step

1. [[go:internal/agent.Agent.Run]] refuses a second concurrent turn (the `running` flag), wraps the context so an e-stop cancels it, fires session-start hooks and calls [[go:internal/agent.Agent.runAdmitted]] ([[file:internal/agent/agent.go#L1292-L1306]]).
2. [[go:internal/agent.Agent.runAdmitted]] first gives slash commands a chance: [[go:internal/agent.ParseSlashCommand]] and [[go:internal/agent.Agent.handleSlashCommand]] handle [[slash:core:/safe]], [[slash:core:/yolo]], [[slash:core:/auto]], [[slash:core:/plan]], [[slash:core:/build]], [[slash:core:/think]] and [[slash:core:/compact]] and return their reply without entering the step loop. The one exception is [[slash:core:/build]] when it has just loaded a plan, which goes on into the loop ([[file:internal/agent/agent.go#L1333-L1339]]).
3. It arms a per-turn wall-clock timeout from the input size and history length and emits [[event:task_timeout_armed]] ([[file:internal/agent/agent.go#L1365-L1372]]), then runs a pre-compaction check, an optional per-turn model router (emitting [[event:model_routed]]; see the gaps below) and the input security scanners. A blocked scan returns a blocked result instead of an error ([[file:internal/agent/agent.go#L1408-L1420]]).
4. If `/think` turned on sequential mode and the input holds two or more work items, the turn is handed to [[go:internal/agent.Agent.runSequential]] instead ([[file:internal/agent/agent.go#L1441-L1443]]).
5. Otherwise the user message is appended, `@path` mentions are loaded as a system message by [[go:internal/agent.Agent.loadInputMentions]], the spec prompt is added when the spec driver is on, and past learning corrections are injected ([[file:internal/agent/agent.go#L1479-L1488]]).
6. The loop runs up to `maxSteps` iterations ([[file:internal/agent/agent.go#L1494-L1577]]). Each iteration calls [[go:internal/agent.Agent.checkBudget]], then [[go:internal/agent.Agent.step]]. When a step reports `Done`, the turn goes through completion evaluation and confidence assessment, records learning and recovery stats, emits a completion event and returns. Running out of steps checkpoints the flow and returns an "exceeded max steps" error.

## One step

[[go:internal/agent.Agent.step]] ([[file:internal/agent/react.go#L36-L320]]) does the actual ReAct work:

- It builds the request with [[go:internal/agent.Agent.buildRequest]] and calls the provider under a retry wrapper that only retries retryable HTTP errors.
- The reply goes through the response filter. With no tool calls, post-write verification runs and the reply becomes the final answer.
- With tool calls, each call in turn fires the before-tool hook, passes [[go:internal/agent.Agent.checkToolApproval]], emits [[event:tool_impact]], runs the pre-execution security scan (a block emits [[event:tool_call_blocked]]), runs the red-team trigger, takes any required checkpoint ([[event:checkpoint_taken]] / [[event:checkpoint_failed]]), emits [[event:tool_call]] and finally runs [[go:internal/agent.Agent.executeTool]].
- After each call the result is appended to the receipt chain and to history, and queued steering messages are drained, after a short 30 ms wait for one in flight ([[file:internal/agent/react.go#L258-L266]]). This is the [[feature:mid-run-steering]] feature.

[[go:internal/agent.Agent.executeTool]] ([[file:internal/agent/react.go#L400-L442]]) is the last gate. The goal budget and the safety-profile policy can refuse any call, and configured read-only mode, plan read-only mode and the privilege gate refuse write-like calls, all before the registry lookup.

Approval starts from [[go:internal/agent.classifyToolRisk]]: shell tools and browser_eval are high risk, file writes, git and browser clicks are medium, reads are low ([[file:internal/agent/react.go#L351-L398]]). Low-risk calls skip the prompt unless safe mode or the safety policy says otherwise ([[file:internal/agent/react.go#L325-L347]]). The autonomy levels themselves are listed in [[go:internal/agent.AutonomyLevel]], and [[go:internal/agent.AutonomyLevel.NeedsApproval]] says which level asks for what ([[file:internal/agent/auto_mode.go#L41-L54]]).

## The streaming path

[[go:internal/agent.Agent.streamWithAttachments]] repeats the same gates but sends [[go:internal/agent.StreamEvent]] values on a channel. Its step loop also listens on the e-stop channel and checkpoints the turn as halted by e-stop ([[file:internal/agent/stream.go#L271-L294]]). Unlike the blocking path, it runs a batch of tool calls in goroutines. Tools the registry marks as concurrent-safe share a read lock, other tools take the lock exclusively, and a failing bash call cancels its siblings ([[file:internal/agent/stream.go#L535-L566]]).

## How the system prompt is assembled

[[go:internal/agent.Agent.buildRequest]] ([[file:internal/agent/agent.go#L1873-L2012]]) rebuilds the system prompt on every request. It starts from [[go:internal/agent.BuildSystemPrompt]], then adds skills, the modality hint, extensions, auto-memory, recalled memory, soul.md and the personality block, the boot notice, plugin context (capped at 4000 characters and passed through the injection scanners), the active goal, and the caveman directive. Prompt compression, scoped instructions and evolution guidance come last.

## Budget and caveman mode

[[go:internal/agent.BudgetEstimator]] estimates system, history, tool-call argument, tool-definition and reserved response tokens ([[file:internal/agent/budget.go#L91-L136]]). Its soft and hard thresholds default to 50% and 95%. API sessions read them from [[cfg:compaction.soft_trigger_percent]] and [[cfg:compaction.hard_trigger_percent]] through [[go:internal/agent.Agent.SetCompactionTriggers]] ([[file:internal/api/handlers.go#L1463]]). [[go:internal/agent.Agent.checkBudget]] returns early unless utilization reaches the 80% warning level. From there it emits [[event:budget_warning]], auto-compacts when allowed ([[event:auto_compacted]] / [[event:auto_compact_failed]]), and fails the turn only past the hard threshold ([[file:internal/agent/agent.go#L1630-L1684]]). So in this check the soft threshold only matters once the warning level is reached.

[[go:internal/agent.Agent.applyCaveman]] appends a terser directive at 50%, 65% and 80% utilization ([[go:internal/agent.LevelFromUtilization]], [[go:internal/agent.CavemanLevel.Directive]]). That is the [[feature:caveman-mode]] feature.

## Events and wiring

[[go:internal/agent.Agent.emit]] sends each lifecycle event to an optional callback and to the in-process [[go:internal/agent.EventBus]]. In `cmd/overkill`, [[go:cmd/overkill.sessionAgentConfigurator]] is installed as the session runtime's agent hook ([[file:cmd/overkill/runtime_setup.go#L381]]). For every agent it attaches [[go:cmd/overkill.attachRoutineForwarder]], which forwards every bus event except [[event:thinking]] to the daemon's routine engine. It also attaches idle-time speculation behind a feature flag and the recalibration probe.

Completion records use [[go:internal/events.Emitter]]. [[go:internal/events.Emitter.Emit]] fans a [[go:internal/events.CompletionEvent]] out to every sink in parallel with a 10-second timeout each, and succeeds if any one sink succeeds ([[file:internal/events/completion.go#L71-L110]]). The API and the CLI each install a single sink, a log sink ([[file:internal/api/handlers.go#L1526-L1529]], [[file:cmd/overkill/run.go#L538-L539]]). Only the blocking path emits completion records.

## Known gaps

- **Reflexion is never on.** Both loops would append a reflexion note after a failed tool ([[file:internal/agent/react.go#L276-L317]]), and [[go:cmd/overkill.reflectorAdapter]] would back them with [[go:internal/reflect.HeuristicReflector]]. But nothing in production calls [[go:internal/agent.Agent.SetReflector]] or [[go:cmd/overkill.newReflectorAdapter]], so the reflector stays nil. See [[feature:reflexion-notes]].
- **Prompt compression never runs.** [[go:internal/agent.Agent.applyPromptCompression]] returns the prompt unchanged without a compressor, and [[go:internal/agent.Agent.SetPromptCompressor]] has no production caller. [[cfg:compaction.prompt_compress]] is declared but not read. See [[feature:prompt-compression]].
- **Two paths behave differently.** Pre-compaction, the per-turn wall-clock timeout, the model router, the spec prompt, learning corrections, recovery counting and completion records exist only in [[go:internal/agent.Agent.runAdmitted]]. Streamed chats (desktop, TUI, gateways) do not get them ([[feature:context-budgeting]]).
- **The model router is never installed.** [[go:internal/agent.Agent.SetModelRouter]] has no production caller, so [[event:model_routed]] is never emitted.
- [[feature:deep-planner]] has no caller. [[slash:core:/plan]] only switches to safe planning mode and enables the spec driver ([[file:internal/agent/slash_commands.go#L127-L142]]).
