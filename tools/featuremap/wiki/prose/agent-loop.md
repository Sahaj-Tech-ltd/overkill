## What this subsystem is

Every chat turn in Overkill, from the CLI, the TUI, the desktop app or a gateway, ends up inside one struct: [[go:internal/agent.Agent]]. It owns the conversation history, the tool registry, the provider and a long list of optional collaborators (scanners, hooks, receipts, steering queue, compactor, reflector). The loop itself is a classic ReAct cycle: ask the model, run the tool calls it returns, append the results, ask again, until the model answers without tools or a limit is hit.

There are two entry points that share most of their helpers:

- [[go:internal/agent.Agent.Run]] is the blocking path. `overkill run` (the CLI) calls it ([[file:cmd/overkill/run.go#L676-L691]]), and so does [[go:internal/api.Server.handleAgentSend]] when [[rpc:agent.send]] arrives as a plain RPC. Sequential sub-items skip `Run` and re-enter [[go:internal/agent.Agent.runAdmitted]] under the same admission ([[file:internal/agent/agent.go#L3209]]).
- [[go:internal/agent.Agent.Stream]] is the streaming path. The API server's stream handler [[go:internal/api.Server.handleStream]] calls it ([[file:internal/api/server.go#L828]]). The desktop and TUI send their chat turns to that handler as [[rpc:agent.send]] ([[file:desktop/src/backend.cjs#L159-L161]]), so they use this path, as do chat gateways ([[file:internal/gateway/dispatch.go#L739]]).

## The blocking path, step by step

1. [[go:internal/agent.Agent.Run]] refuses a second concurrent turn (the `running` flag), wraps the context so an e-stop cancels it, fires session-start hooks and calls [[go:internal/agent.Agent.runAdmitted]] ([[file:internal/agent/agent.go#L1340-L1354]]).
2. [[go:internal/agent.Agent.runAdmitted]] first gives slash commands a chance, in three tiers ([[file:internal/agent/agent.go#L1379-L1393]]). Commands a host registered with [[go:internal/agent.Agent.RegisterSlashCommand]] (`/orders`, `/introspect` and `/harness` from the context engines) go to [[go:internal/agent.Agent.handleHostSlash]]. Built-in commands are parsed by [[go:internal/agent.ParseSlashCommand]] and run by [[go:internal/agent.Agent.handleSlashCommandContext]]: the mode commands [[slash:core:/safe]], [[slash:core:/yolo]], [[slash:core:/auto]], [[slash:core:/plan]], [[slash:core:/build]], [[slash:core:/think]] and [[slash:core:/compact]], the inline commands `/deepplan`, `/variant` and `/diff` ([[file:internal/agent/slash_inline.go#L72-L86]]), and the session tools [[slash:core:/btw]], [[slash:core:/snapshot]], [[slash:core:/snapshots]] and [[slash:core:/rollback]]. Any other `/name` goes to the external handler through [[go:internal/agent.Agent.handleExternalSlash]]; the plugin host installs that handler for plugin commands (see [[page:plugins-mcp-hooks]]). Each returns its reply without entering the step loop. The one exception is [[slash:core:/build]] when it has just loaded a plan, which goes on into the loop.
3. It arms a per-turn wall-clock timeout from the input size and history length and emits [[event:task_timeout_armed]] ([[file:internal/agent/agent.go#L1419-L1426]]), then runs a pre-compaction check, an optional per-turn model router (emitting [[event:model_routed]]; see the gaps below) and the input security scanners. A blocked scan returns a blocked result instead of an error ([[file:internal/agent/agent.go#L1462-L1474]]).
4. If `/think` turned on sequential mode and the input holds two or more work items, the turn is handed to [[go:internal/agent.Agent.runSequential]] instead ([[file:internal/agent/agent.go#L1495-L1497]]).
5. Otherwise the user message is appended, `@path` mentions are loaded as a system message by [[go:internal/agent.Agent.loadInputMentions]], the spec prompt is added when the spec driver is on, and past learning corrections are injected ([[file:internal/agent/agent.go#L1534-L1543]]).
6. The loop runs up to `maxSteps` iterations ([[file:internal/agent/agent.go#L1550-L1640]]). Each iteration calls [[go:internal/agent.Agent.checkBudget]], then [[go:internal/agent.Agent.step]]. When a step reports `Done`, the turn goes through completion evaluation and confidence assessment, records learning and recovery stats, emits a completion event and returns. Running out of steps checkpoints the flow and returns an "exceeded max steps" error.

## One step

[[go:internal/agent.Agent.step]] ([[file:internal/agent/react.go#L38-L332]]) does the actual ReAct work:

- It builds the request with [[go:internal/agent.Agent.buildRequest]] and calls the provider under a retry wrapper that only retries retryable HTTP errors.
- The reply goes through the response filter. With no tool calls, post-write verification runs and the reply becomes the final answer.
- With tool calls, each call in turn fires the before-tool hook, passes [[go:internal/agent.Agent.checkToolApproval]], emits [[event:tool_impact]], runs the pre-execution security scan (a block emits [[event:tool_call_blocked]]), runs the red-team trigger, takes any required checkpoint ([[event:checkpoint_taken]] / [[event:checkpoint_failed]]), emits [[event:tool_call]] and finally runs [[go:internal/agent.Agent.executeTool]].
- After each call the result is appended to the receipt chain and to history, and queued steering messages are drained, after a short 30 ms wait for one in flight ([[file:internal/agent/react.go#L262-L270]]). This is the [[feature:mid-run-steering]] feature.
- After the batch, [[go:internal/agent.Agent.handleLoops]] runs the loop detector. A steer appends a system note for the next model call. A stop ends the turn with the detector's note as the answer ([[file:internal/agent/react.go#L323-L329]]). The streaming loop calls it too. The rules are on [[page:walls-safety]].

[[go:internal/agent.Agent.executeTool]] ([[file:internal/agent/react.go#L451-L500]]) is the last gate. The goal budget and the safety-profile policy can refuse any call, and configured read-only mode, plan read-only mode and the privilege gate refuse write-like calls, all before the registry lookup. The safety policy also asks the deploy-hours wall, which can block a deploy-like call or force an approval at every autonomy level ([[file:internal/agent/safety_policy.go#L127-L201]]).

Approval starts from [[go:internal/agent.classifyToolRisk]]: shell tools and browser_eval are high risk, file writes, git and browser clicks are medium, reads are low ([[file:internal/agent/react.go#L402-L449]]). Low-risk calls skip the prompt unless safe mode or the safety policy says otherwise ([[file:internal/agent/react.go#L337-L398]]). The autonomy levels themselves are listed in [[go:internal/agent.AutonomyLevel]], and [[go:internal/agent.AutonomyLevel.NeedsApproval]] says which level asks for what ([[file:internal/agent/auto_mode.go#L41-L54]]).

## Side questions

[[slash:core:/btw]] asks a question without adding to the chat. [[go:internal/agent.Agent.SideQuestion]] copies the current history, offers only read-only tools, and answers in a side loop capped by [[cfg:btw.max_tool_rounds]] and [[cfg:btw.max_answer_tokens]]. The main history is not changed, and the chat's permission mode still applies to the tools it calls ([[file:internal/agent/btw.go#L15-L21]]). Side answers start with a marker the clients look for. /btw promote appends the last question and answer to the main history through [[go:internal/agent.Agent.PromoteBtw]], and /btw drop forgets them ([[go:internal/agent.Agent.DropBtw]]).

## The streaming path

[[go:internal/agent.Agent.streamWithAttachments]] repeats the same gates but sends [[go:internal/agent.StreamEvent]] values on a channel. Its step loop also listens on the e-stop channel and checkpoints the turn as halted by e-stop ([[file:internal/agent/stream.go#L299-L322]]). Unlike the blocking path, it runs a batch of tool calls in goroutines. Tools the registry marks as concurrent-safe share a read lock, other tools take the lock exclusively, and a failing bash call cancels its siblings ([[file:internal/agent/stream.go#L566-L597]]).

## How the system prompt is assembled

[[go:internal/agent.Agent.buildRequest]] ([[file:internal/agent/agent.go#L1936-L2089]]) rebuilds the system prompt on every request. It starts from [[go:internal/agent.BuildSystemPrompt]], then adds skills, the modality hint, extensions, auto-memory, recalled memory, soul.md and the personality block, the boot notice, plugin context (capped at 4000 characters and passed through the injection scanners), the active goal, host reference sections such as the introspection notes, and the caveman directive. Then [[go:internal/agent.Agent.applyPromptCompressionCtx]] may compress the whole prompt. Scoped instructions, evolution guidance, verbatim host sections (the standing orders) and the harness digest are added after compression, so they reach the model as written ([[file:internal/agent/agent.go#L2054-L2075]]). The hosts add these sections through [[go:cmd/overkill.wireContextEngines]]; see [[page:context-memory]].

## Budget and caveman mode

[[go:internal/agent.BudgetEstimator]] estimates system, history, tool-call argument, tool-definition and reserved response tokens ([[file:internal/agent/budget.go#L91-L136]]). Its soft and hard thresholds default to 50% and 95%. API sessions read them from [[cfg:compaction.soft_trigger_percent]] and [[cfg:compaction.hard_trigger_percent]] through [[go:internal/agent.Agent.SetCompactionTriggers]] ([[file:internal/api/handlers.go#L1571]]). [[go:internal/agent.Agent.checkBudget]] returns early unless utilization reaches the 80% warning level. From there it emits [[event:budget_warning]], auto-compacts when allowed ([[event:auto_compacted]] / [[event:auto_compact_failed]]), and fails the turn only past the hard threshold ([[file:internal/agent/agent.go#L1693-L1747]]). So in this check the soft threshold only matters once the warning level is reached.

[[go:internal/agent.Agent.applyCaveman]] appends a terser directive at 50%, 65% and 80% utilization ([[go:internal/agent.LevelFromUtilization]], [[go:internal/agent.CavemanLevel.Directive]]). That is the [[feature:caveman-mode]] feature.

## Events and wiring

[[go:internal/agent.Agent.emit]] sends each lifecycle event to an optional callback and to the in-process [[go:internal/agent.EventBus]]. In `cmd/overkill`, [[go:cmd/overkill.sessionAgentConfigurator]] is installed as the session runtime's agent hook ([[file:cmd/overkill/runtime_setup.go#L381]]). For every agent it attaches [[go:cmd/overkill.attachRoutineForwarder]], which forwards every bus event except [[event:thinking]] to the daemon's routine engine. It also attaches idle-time speculation behind a feature flag and the recalibration probe.

Completion records use [[go:internal/events.Emitter]]. [[go:internal/events.Emitter.Emit]] fans a [[go:internal/events.CompletionEvent]] out to every sink in parallel with a 10-second timeout each, and succeeds if any one sink succeeds ([[file:internal/events/completion.go#L71-L110]]). The API and the CLI each install a single sink, a log sink ([[file:internal/api/handlers.go#L1648-L1651]], [[file:cmd/overkill/run.go#L555-L556]]). Only the blocking path emits completion records.

## Known gaps

- **Two paths behave differently.** Pre-compaction, the per-turn wall-clock timeout, the model router, the spec prompt, learning corrections, recovery counting and completion records exist only in [[go:internal/agent.Agent.runAdmitted]]. Streamed chats (desktop, TUI, gateways) do not get them ([[feature:context-budgeting]]).
- **The model router is never installed.** [[go:internal/agent.Agent.SetModelRouter]] has no production caller, so [[event:model_routed]] is never emitted.
- [[slash:core:/plan]] on its own only switches to safe planning mode and enables the spec driver ([[file:internal/agent/slash_commands.go#L188-L203]]). The deep planner runs only from `/deepplan`, `/plan deep` or [[rpc:plan.deep]]; see [[page:planning-subagents]].
