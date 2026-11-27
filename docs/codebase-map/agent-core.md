# Agent core: map of internal/ agent-side packages

This page covers the Go packages that make up the agent loop and the logic around it: the loop itself (`internal/agent`), model providers and routing, prompt assembly, compaction, self-evaluation and verification, cost, personality, and multimodal input. For each package it says what it does, which features it contains (with file:line), what controls it, and which surface reaches it. The surfaces are the desktop main window (`desktop/src/renderer.js`, which talks to `overkill desktop-server` over JSON-RPC and SSE), the desktop team window (`team.js`), the TypeScript TUI (`tui/`), the chat gateways (`internal/gateway/dispatch.go`), and the CLI (`overkill run` and other subcommands).

All findings come from reading the code and grepping for callers. Nothing was built or run. "No callers" means no non-test caller turned up in `cmd/` or `internal/`. Where a conclusion depends on runtime behaviour that was not observed, it is marked **(uncertain)**.

## Two facts about the desktop that most rows below depend on

1. **The desktop main window can only use a small set of RPC methods.** `desktop/src/main.cjs:772-858` calls only `session.list`, `session.create`, `session.messages`, `flow.list`, `evolution.*`, `canvas.state`, `clarify.poll`, `agent.answer`, `agent.abort`, streaming `agent.send`, and `coordination.*`. It also calls `tests.results` and `self.eval.status` for the Checks tab (`coordination.cjs:99`, `workspace.js:172`). The backend supports many more methods that the desktop never calls: `mode.set`, `thinking.set_level`, `models.select`, `agent.steer`, `agent.undo`, `agent.fork`, `session.usage`, `sequential.queue`, `todo.*`, `memo.*`, `features.*`, `config.*` (`internal/api/server.go:466-604`). The TUI does call most of them.
2. **The desktop backend has its own config, rewritten on every start.** `backend.cjs:62` writes `config.toml` from the template in `settings.cjs:99`. That template sets only the provider and model, `max_turns = 40`, `agent.instructions.enabled`, `security.autonomy_level` and `sandbox_enabled = false`. The backend runs with `OVERKILL_HOME=<userData>/backend` (`main.cjs:119`, `backend.cjs:72`). The team window's Configuration editor, Feature-flags toggles and soul.md editor write to a different directory, `overkillHome()` (`%LOCALAPPDATA%\overkill` or `~/.overkill`; `main.cjs:370,396,452-475`). So **any config key not in that template (thinking level, personality, rewriter, auto_memory, compaction, cost limits, fallback models, feature flags) cannot reach the main-window agent from the UI.** Defaults apply: `config/load.go` sets personality to `subtle`, autonomy to `supervised`, and `UseLCM=true`.

## Overview table

| Package | Purpose | Reached from | Status |
|---|---|---|---|
| agent | Agent loop, slash commands, autonomy modes, plan/build, goals, self-eval, flows | Desktop main (chat, Mode dropdown, Checks tab, clarifications, flows, project skills), TUI, gateways, CLI | Wired-in-desktop-UI (partial; many features have no surface) |
| providers | LLM adapters (19 types), failover, retry, error classifier, models.dev catalog | Desktop settings (openai/anthropic/custom only), TUI, CLI, gateways | Wired-in-desktop-UI (subset) |
| routing | Complexity classifier + SmartRouter | `overkill route`, subagent task routing | CLI-or-config-only (per-turn routing unused) |
| models | TOML model catalog `~/.overkill/models` | `overkill route`, routing | CLI-or-config-only |
| modelusage | Context-carried usage/budget callbacks | agent, compaction, automemory | Internal |
| prompt | Context chips (dir, git branch, git diff) | API-built agents (desktop/TUI) | Internal (active) |
| compaction | LCM / Seahorse history compaction, prompt compressor, importance scoring | Auto in all runtimes; `/compact` | Internal + slash-command-only; parts unused |
| lats | Multi-branch "race" exploration | `overkill run --lats` | CLI-or-config-only (looks flawed) |
| reflect | Reflexion-style failure notes | nothing | Looks unused |
| speculation | Idle-time next-request prediction | feature flag `speculation` | Internal, output never shown |
| speculative | Read cache + prefetcher | attached to agents, never read | Looks unused |
| plan | Per-session todo plan + learnings store | `plan_*`, `record_learning`, `learnings_search` tools; `/api/plan` (TUI dashboard) | Internal / TUI |
| pipeline | spec→test→code→refactor executor, vertical slicer, HTML plan renderer | `pipeline_run` tool (broken), `slice_decompose` tool | Tool-only, partly broken |
| verify | Post-write verifiers + reward-hack detector | every runtime session; shown in desktop Checks tab | Wired-in-desktop-UI (read-only) |
| halluscan | Annotates unverified backtick identifiers | `overkill run` only | CLI-or-config-only |
| rewriter | Prompt rewriter middleware + sycophancy reducer | config `rewriter.*` | CLI-or-config-only (reducer unused) |
| tokenizer | Char-ratio token estimator | everywhere | Internal |
| cost | Postgres cost tracker, budgets, usage reports | `session.usage` (TUI), gateway `/usage`, `overkill usage`, team window usage | CLI/TUI only; chats appear unrecorded |
| credit | Action→outcome lift analysis | written, never read | Looks unused (write-only) |
| input | Shell vs natural-language classifier | `overkill run` `$` routing | CLI-or-config-only |
| instructions | Loads authorized AGENTS.md guidance | Desktop settings checkbox, config | Wired-in-desktop-UI |
| personality | Prompt style, memos, relationship/style/frustration engines, soul | style everywhere; memos in TUI; rich engine only in `overkill run` | Mixed (soul.md not loaded) |
| multimodal | `understand_anything` file extractors | tool in every runtime | Tool-only |
| vision | Anthropic image describer | gateways, `vision_describe` tool | Gateway/tool-only |

---

### internal/agent

- **Purpose.** The agent loop: builds each provider request, streams turns, runs tools behind approval, read-only and scanner gates, and layers on modes (safe/yolo/auto/plan/build), goals, durable "flows", self-evaluation, verification, compaction and many heuristics. Entry points are `Run` (`agent.go:1259`) and `Stream` (`stream.go`). The desktop, TUI and gateways all use `Stream` (`internal/api/server.go:649,748`).

#### Slash commands (agent-level; parsed in both `Run` and `Stream`)
Parser: `slash_commands.go:36-82`. It is called at `agent.go:1300` and `stream.go:144`. These commands work from **any** client that sends chat text, including the desktop main window.

| Command | Effect | file:line | Desktop main window |
|---|---|---|---|
| `/safe` | Approval required on every tool call; self-eval off | `slash_commands.go:99-105` | Mode dropdown "Safe" (`index.html:800`, `renderer.js:163-172`) or typed |
| `/yolo` | Only "high"-risk tools need approval; self-eval off | `:107-113` | Mode dropdown "Yolo" |
| `/auto` | No approvals; installs SelfEvaluateLoop | `:115-125` | Mode dropdown "Auto" |
| `/plan` | Safe + planning read-only (`planReadonly`), spec driver on | `:127-142` | Mode dropdown "Plan" |
| `/plan view` | Lists rendered plan HTML in `~/.overkill/plans` | `:129-131, 208-237` | Typed only |
| `/build [path]` | Auto mode, loads a plan file, then runs phases | `:144-176` | Typed only (in placeholder text, **not in the dropdown**) |
| `/think` | Toggles tool-call "preambles" and sequential multi-item mode | `:178-190` | Typed only; preambles are not visible anywhere (see below) |
| `/compact` | Compacts history immediately | `:192-201` | Typed only |

If `security.autonomy_level=readonly`, `/build`, `/auto` and `/yolo` are refused (`:94-96`).

Gateway-only commands, handled in `internal/gateway/dispatch.go` and not by the agent: `/goal [set|pause|resume|clear]` (`:1131`), `/undo` (`:1067`), `/retry` (`:1078`), `/steer` (`:1099`), `/fork` (`:1113`), `/snapshot`, `/snapshots`, `/rollback` (`:1216-1256`), `/usage` (`:1318`), `/stop`, `/estop`, plus session routing commands (`helpText`, `:1476-1503`). Typed in the desktop main window, these go to the model as plain text.

#### Autonomy levels (`auto_mode.go`)
- Levels: `readonly`, `supervised`, `full`, `safe`, `yolo`, `auto` (`auto_mode.go:27-36`). The approval rule is `NeedsApproval` (`:39-52`).
- Config: `security.autonomy_level`, applied with `SetAutoMode` (`agent.go:619`). Desktop Settings has an "Approvals" select with supervised/safe/yolo/auto (`index.html:832`, `settings.cjs:10,99`). The CLI and gateways call it at `run.go:292` and `daemon_gateways.go:486`; the API at `handlers.go:1263`.
- Plan files: `LoadPlan` (`:199`) parses markdown with one phase per `##`. `FindPlanFiles` (`:484-508`) looks for `*plan*.md` and `*master*.md` in `~/.overkill/plans`, `~/.overkill` and `.`, where `.` is the process cwd. **(uncertain)** In the desktop, cwd is the backend home (`backend.cjs:73`), not the workspace, so `/build` without a path probably finds nothing.
- **Approval prompts are never wired.** `SetApprovalFunc` (`agent.go:2551`) has no callers, and neither does `SuspendedApprover` (`suspend.go:33`). With no approval callback, `approvalCheck` returns `!requiresApproval` (`agent.go:2609-2621`). The effect in every API/desktop/TUI session:
  - **Supervised**: never asks and allows everything (`autoMode` is nil). The desktop label says "asks for risky tools".
  - **Safe**: denies every non-read tool with "denied by user" (`stream.go:602-619`). The `/safe` reply admits this ("Tools stay blocked if this client cannot request approval").
  - **Yolo**: denies every tool `classifyToolRisk` labels "high" (`react.go:345-370`). That includes **all** `shell`, `bash` and `pty_shell` calls, not just the dangerous ones. The `dangerousOps` list and `IsDangerousTool` (`auto_mode.go:55-94`) have no callers.
  - **Auto**: no approvals; self-evaluation is on.

#### Plan / build flow
- `/plan` sets `planReadonly` (`agent.go:628-633`). `executeTool` then blocks write-like tools (`react.go:401-407`), and `PrivilegeMode` reports reader (`agent.go:2576`). The spec driver injects a "Problem / … plan" scaffold for complex inputs (`specdriver.go:12-43`, `agent.go:1446-1450`). The spec driver is **always on** by default (`specdriver.go:14`). The config key `agent.spec_driven` (TUI ConfigTab) is stored at `handlers.go:350,444` but **never applied**.
- `/build` → `beginLoadedPlan` (`autonomous_plan_runtime.go:63-82`) runs phase 1 with a phase prompt, and the runtime schedules later phases after an acceptance check (`evaluateCompletion`, `:105+`; `flow_plan_continuation.go`). Plan progress is persisted as runtime status and **shown in the desktop Checks tab** (`workspace.js:186-193`).
- `DeepPlanner` (`plan_agent.go:26-104`) silently analyses the codebase and writes plan.md, a Mermaid diagram and rendered HTML. It has **no callers**. The gateway comment at `dispatch.go:1300` claims `/plan` runs it; it does not.
- `mode.set` RPC ("plan"/"build", `handlers.go:1484-1503`), used by the TUI toggle (`tui/src/app.tsx:244-250`), only stores a label (`agent.go:665-679`). Nothing enforces it except the bridge's `Mode()` report (`bridge_adapter.go:316`). **The TUI "plan" toggle does not make the agent read-only.**

#### Goals ("goal turns")
- `GoalStore` (Postgres, `goal.go:31-208`) holds text, token/time budgets and status. The active goal is injected into the system prompt every turn (`agent.go:1944`). `beginGoalTurn` (`goal_accounting.go:277-298`) wraps each turn with budget checks and usage accounting through `modelusage`.
- Setters: gateway `/goal …`, the bridge (`bridge_adapter.go:272-287`), and the model's own tools `create_goal`, `get_goal`, `update_goal` (`internal/tools/goal.go:100-169`). Reader: `GET /api/goal` (TUI dashboard).
- `GoalSteeringProvider` ("budget_limited → wrap up", `goal_steering.go:18`) has **no callers**.
- Desktop main window: **no surface.** The model can create a goal through the tool, but the user cannot see or change it.

#### Think levels vs `/think`
- **Thinking level** (`off|minimal|low|medium|high|x-high`, `agent.go:647-662`) is passed to providers: an Anthropic thinking budget (`providers/anthropic.go:200`) or OpenAI `reasoning_effort` (`providers/openai.go:258-265`). Controls: config `thinking.level`, the `thinking.set_level` RPC (`handlers.go:1455-1481`, TUI key "cycleThinking" in `app.tsx:232-243`), and the bridge. The SSE stream emits a `reasoning` event type (`server.go:880`), but `renderer.js` ignores it (it handles only text/tool_call/status/done/error, `:180-198`). The desktop has no control and no reasoning display.
- **`/think`** is a different feature: it toggles `thinkConfig` preambles plus sequential mode (`slash_commands.go:178-190`, `think.go:7-72`). Preambles go through `a.emit("thinking")` (`stream.go:690-696`). `SetEventFn` has no callers and the routine forwarder skips "thinking" (`cmd/overkill/agent_wiring.go:59`), so **the preambles reach no client**.
- The gateway `/think` instead calls `SetThinkingLevel("on")` (`dispatch.go:1290-1297`). "on" is not a valid level; providers treat any non-"off" value as on. The two `/think` meanings conflict.

#### Self-evaluation
- `SelfEvaluateLoop` (`self_evaluate.go:83-330`) scores confidence (`confidence.go:41`) and asks for revisions until accepted or deferred. It runs only when `ShouldSelfEvaluate` holds: level is auto, or a plan requires phase evaluation (`auto_mode.go:342`). Single-turn use is in `evaluateSingleCompletion` (`evaluation_runtime.go:53-114`). A deferred evaluation blocks the result with "Self-evaluation deferred: …".
- Its status goes out through the `self.eval.status` RPC and is **shown in the desktop Checks tab** ("Heuristic confidence", iterative evaluation; `workspace.js:189-197`). The TUI also shows it.
- The red-team generator hook `SetRedTeam` (`self_evaluate.go:157`) is never called, and nothing constructs `RedTeamTestGen` (`red_team.go`). The config section `[red_team]` (`config.go:107,160-170`) is never read.

#### Other agent features (all internal unless noted)
| Feature | file:line | Reached / status |
|---|---|---|
| Sequential multi-item processing (decompose 2+ items, per-item context and self-check) | `sequential.go:186-449`, `agent.go:1402-1409`, `stream.go:166-179` | Only after `/think`; queue via `sequential.queue` RPC (TUI `queue-panel.tsx:74`). No desktop surface |
| Durable task flows (checkpoint when step limit hit, resume via alarm/queue) | `flow.go:31-318`, `flow_queue.go:24-569`, `flow_resume.go:57` | Desktop `flow.list` (`flows.js`, `#flow-status`) |
| Clarifying questions (`ask_user` tool → `AskQuestion`) | `question.go:28-44`, `handlers.go:1276-1290` | Desktop `clarify.poll`/`agent.answer` (`clarification.js`) |
| Steering mid-run | `agent.go:821`, `steering.go` | `agent.steer` (TUI), gateway `/steer`. Not in desktop |
| Undo / Retry / Fork | `agent.go:1792,1814,2080` | `agent.undo` and `agent.fork` (TUI), gateway. `SetForker` has no callers, so `Fork` errors "no session store configured" on gateway agents |
| Git snapshots / rollback | `checkpoint.go:21`, `agent.go:2097-2129` | Gateway only, and **always fails**: `SetCheckpointManager` has no callers; the bridge returns "unsupported" (`bridge_adapter.go:266-268`) |
| Auto-snapshot before destructive tool | `checkpoint_guard.go:9-176` | Wired in API and CLI (`handlers.go:1244`) |
| Pre-exec command scanner, protected paths | `tool_scan.go:22-278` | Always on |
| Tool-output injection annotation | `tool_output_security.go` | Always on |
| Provenance tags | `provenance.go:12-82` | Internal |
| `@path` mention preload | `mentions.go:31-85`, `agent.go:1433` | Desktop chats (workspace set) |
| Caveman tiers (terser prompt as budget fills) | `caveman.go:36-127` | Always on |
| Prompt compression (LLMLingua-style) | `caveman.go:81-108` | `SetPromptCompressor` has no callers, so `compaction.prompt_compress` is a dead key |
| Pre-compaction before large tasks | `precompact.go:37-133` | Internal |
| Budget estimator / soft-hard triggers | `budget.go`, `agent.go:1597,2131` | Internal |
| Per-turn wall-clock budget by complexity | `task_timeout.go:24-104`, `agent.go:1332` | Internal |
| Pre-action reflection / content classifier / modality hint | `reflect_before.go:190`, `content_classifier.go:118`, `agent.go:1888` | Always on |
| Forethought impact assessment | `forethought.go:33`, `agent.go:1566` | Internal (events only) |
| Diagnostic escalation suggestions | `diagnostic_escalation.go`, `agent.go:1736` | Event only; no subscriber shows it |
| Red-team "recommended" advisory | `red_team_trigger.go:84-95` | Event only |
| Reflexion notes after failed tools | `reflector.go`, `react.go:300-315` | `SetReflector` has no callers, so inactive |
| Response filter (sycophancy) | `response_filter.go` | `SetResponseFilter` has no callers |
| Hallucination scanner | `hallucination.go:34-60` | `overkill run` only (`run.go:306`) |
| Post-write verifier | `verifier.go:29-188` | All runtimes; results in desktop Checks tab |
| Confidence on results | `agent.go:1524`, `stream.go:481` | Desktop Checks tab |
| Tool receipts hash chain | `receipts.go:60-183`, `agent.go:1048` | Kept in memory; `Receipts()` (`agent.go:870`) has no callers |
| Learning corrections / evolution capture | `agent.go:2840-2890`, `evolution_capture.go:16` | Desktop "Project skills" (`evolution.js`) |
| Auto-memory extraction | `automemory.go:22` | Config `auto_memory.enabled` (not in desktop template) |
| Memory retrieval into prompt | `memory_prompt.go` | `overkill run` only |
| Cold memory archive | `memory_archive.go` | `SetMemoryArchiver` has no callers |
| Relationship beats | `beats.go` | `overkill run` only |
| Skills prompt section | `skills_prompt.go:33` | API and CLI |
| Scoped instructions | `scoped_instructions.go:7` | Through `agent.Config.InstructionSource` (desktop checkbox) |
| Multi-model variants with cost | `variants.go:55-149` | **No callers** |
| Contract step driver | `contractdriver.go:29-152` | **No callers** |
| LLM session titles | `title.go:18` | **No callers** (`server.go:1023` comment is stale; titles come from the first message, `persistence.go:31`) |
| Per-turn model router hook | `agent.go:694-720` | `SetModelRouter` has no callers |
| Runtime settings registry (`max_tool_output_chars`) | `settings.go:8-18` | `~/.overkill/settings.toml` |
| Agent event bus | `eventbus.go`, `agent.go:2493` | Only subscriber: routine forwarder to daemon (`agent_wiring.go:62-100`) |

---

### internal/providers
- **Purpose.** A common `Provider` interface (Complete/Stream) with adapters, plus failover, retry, error classification, token limits and the models.dev catalog.
- **Features.** Factory types: openai, anthropic, gemini, deepseek, ollama, openrouter, groq, xai, mistral, togetherai, perplexity, deepinfra, cerebras, fireworks, bedrock, vertex, azure, copilot, custom, plus local aliases (`factory.go:68-300`). Failover chain/provider (`failover.go:20,259`). Jittered retry (`retry.go:33-147`). HTTP/error classifier (`classifier.go:104-182`). models.dev catalog with disk cache (`modelsdev.go`, `catalog.go`, `fetcher.go`). Thinking pass-through (`anthropic.go:200`, `openai.go:258`). Token-limit resolver (`token_limits.go`).
- **Controls.** `[[providers]]` (name, type, api_key, base_url, models, headers), `agent.default_provider`, `agent.default_model`, `agent.fallback_models` (`config.go:611-655`). RPC `providers.list`, `models.list`, `models.select` (TUI).
- **Reached from.** Desktop settings offer only `openai | anthropic | custom` (`settings.cjs:7`). TUI model switcher, CLI, gateways. `agent.fallback_models` is applied only in `overkill run` and the daemon gateways (`run.go:113`, `daemon_gateways.go:415`), **not** in API/desktop sessions.
- **Status.** Wired-in-desktop-UI (3 of 19 provider types; no per-chat model switch; no failover).

### internal/routing
- **Purpose.** A heuristic complexity classifier (`classifier.go:26-117`) plus `SmartRouter` (`router_impl.go:26-240`), which picks a model by complexity, cost or capability, with catalog family and failover helpers (`catalog_adapter.go:33-254`).
- **Controls.** None in config. CLI `overkill route preview <input>` and `overkill route family <name>` (`cmd/overkill/route_cmd.go:19-66`).
- **Reached from.** The subagent manager's task routing (`cmd/overkill/subagent_setup.go:37-74`), which serves delegated subagents in every runtime. `NewAgentAdapter` (`agent_adapter.go:20`) and `newTaskRouterAdapter` (`cmd/overkill/routing.go:106`) have no callers, so the **main agent never routes per turn**.
- **Status.** CLI-or-config-only, plus internal subagent use.

### internal/models
- **Purpose.** A TOML-as-data catalog of `<provider>/<model>.toml` under `~/.overkill/models` (`model.go:198`), with capability and family queries (`:105-196`).
- **Reached from.** `overkill route` and `buildSmartRouter` (`cmd/overkill/routing.go:28-40`).
- **Status.** CLI-or-config-only.

### internal/modelusage
- **Purpose.** Carries "before call / record usage" callbacks and accounting samples in a `context` (`context.go:17-73`), so goal budgets and coordination usage can meter provider calls.
- **Reached from.** Internal only (agent goal accounting, compaction, automemory, `api/coordination_usage.go`).
- **Status.** Internal.

### internal/prompt
- **Purpose.** Context "chips" rendered into each turn (`chip.go`, `manager.go:24-152`).
- **Reached from.** `createAgent` registers directory, git-branch and git-diff chips (`internal/api/handlers.go:1266-1271`), so desktop and TUI chats get them. `overkill run` does not.
- **Status.** Internal (active). No UI to see or toggle chips.

### internal/compaction
- **Purpose.** History compaction strategies: legacy, LCM (three-level escalation, `lcm.go:37-293`, `agent_adapter.go:33`) and durable Seahorse DAG (`seahorse/`), chosen by `NewHistoryFactory` (`runtime.go:25-86`). Also an LLMLingua-style prompt compressor (`prompt_compress.go:29-136`) and importance-scored hierarchical compaction (`importance.go:141-340`).
- **Controls.** `compaction.strategy` (auto|seahorse|lcm|legacy), `soft_trigger_percent`, `hard_trigger_percent`, `preserve_messages`, `max_summary_tokens`, `model`, `use_lcm`, `prompt_compress` (`config.go:690-715`, `compaction_strategy.go`). Slash command `/compact`.
- **Reached from.** Every API and CLI session (`internal/api/compaction_runtime.go`, `runtime_setup.go:85,383`). `/compact` can be typed in the desktop. `prompt_compress` is never applied (`SetPromptCompressor` has no callers). `importance.go` has no external callers.
- **Status.** Internal + slash-command-only. The prompt compressor and importance compaction look unused.

### internal/lats
- **Purpose.** Runs several "branches" of a task concurrently, scores them and picks a winner (`lats.go:187-404`).
- **Controls.** `overkill run --lats` (`run.go:1062`).
- **Reached from.** `run.go:617-640` only. Both branches call `a.Run(ctx, input)` on the **same agent with the same input**; the "approach" text is never passed to the model. **(uncertain)** How the agent's turn admission treats concurrent calls was not traced, so this may also fail.
- **Status.** CLI-or-config-only; looks flawed.

### internal/reflect
- **Purpose.** Reflexion-style structured notes after a tool fails ("tried X, failed because Y, try Z"), in `reflect.go:98-215`.
- **Reached from.** Only `cmd/overkill/reflector_adapter.go`, whose constructor `newReflectorAdapter` has no callers, and `Agent.SetReflector` has none either.
- **Status.** Looks unused.

### internal/speculation
- **Purpose.** An idle-time engine that predicts the user's next request after each turn (`engine.go:86-276`).
- **Controls.** Feature flag `speculation`, default off (`internal/features/builtin.go:18,28`). Installed on every session by `attachSpeculation` (`cmd/overkill/agent_wiring.go:108-150`) and started after each turn (`agent.go:3046-3056`).
- **Reached from.** The prediction is published only as bus event `speculation_ready`, which goes only to the daemon routine forwarder. No client displays it. The team window's Feature-flags toggle writes `features.toml` under a different home than the desktop backend (`main.cjs:452`).
- **Status.** Internal; its output is never shown.

### internal/speculative
- **Purpose.** A file read cache and heuristics-driven prefetcher (`cache.go:67-365`, `heuristics.go`).
- **Reached from.** `SetReadCache` in API and CLI (`handlers.go:1315`, `run.go:515`), and the prefetcher is started in `run.go:516-518`. Nothing reads the cache: `Agent.ReadCache()` has no callers and the prefetcher never gets an `Enqueue`.
- **Status.** Looks unused (wired but inert).

### internal/plan
- **Purpose.** A per-session "active plan" checklist (`plan.go:67-260`) and a durable learnings stream (`learnings.go`).
- **Reached from.** Tools `plan_set`, `plan_check`, `plan_status`, `plan_clear` (`internal/tools/plan.go:38-142`) and `record_learning`, `learnings_search` (`internal/tools/learnings.go:54,116`) in every runtime. `GET /api/plan` serves the TUI dashboard (`server.go:354`, `runtime_setup.go:416`). The `todo.*` RPCs use `tasks.Store`, not this package (`api/todo_handlers.go:30`).
- **Status.** Internal / TUI. The desktop main window does not show the agent's plan checklist.

### internal/pipeline
- **Purpose.** A four-stage spec→test→code→refactor executor with Go verification (`executor.go:36-457`), a vertical slicer (`slicer.go`), and a DeepWiki-style HTML plan renderer (`render.go:31-60`).
- **Reached from.** Tool `pipeline_run` (`internal/tools/pipeline.go:35`), built with `pipeline.NewExecutor(pipeline.Config{})` (`cmd/overkill/runtime_setup.go:310`). That config has **no provider**, so every run returns "pipeline: provider is nil" (`executor.go:56-58`). Tool `slice_decompose` (`internal/tools/slice.go:28`). The renderer is used only by `DeepPlanner`, which is unused. The header comment at `pipeline.go:1` says "orphan… needs /slice slash command".
- **Status.** Tool-only; `pipeline_run` is broken.

### internal/verify
- **Purpose.** Post-write verifiers: Go build and TOML/JSON/YAML syntax (`go_verifier.go`, `syntax_verifier.go`, `default.go:25`). Also a reward-hacking detector that flags edits to test files (`reward_hack.go:41-196`).
- **Reached from.** Every runtime session through `newVerifierAdapter` (`runtime_setup.go:233`, `verifier_adapter.go:31-182`), and hooks (`cmd/overkill/hook.go`). Results surface through `tests.results` in the **desktop Checks tab** (`workspace.js:172-185`) and the TUI.
- **Status.** Wired-in-desktop-UI (read-only display).

### internal/halluscan
- **Purpose.** Conservatively annotates backtick-quoted identifiers in answers that never appeared in the session's evidence (`scanner.go:87-193`).
- **Reached from.** `overkill run` only (`run.go:306`, `halluscan_adapter.go`). API, desktop and TUI agents never get it.
- **Status.** CLI-or-config-only.

### internal/rewriter
- **Purpose.** Prompt middleware that strips filler, guards against anti-patterns, injects specificity hints and can optionally rewrite with an LLM (`middleware.go:31-233`, `llm_rewriter.go`, `options.go:19`). Also a sycophancy reducer for responses (`sycophancy.go:22-152`).
- **Controls.** `rewriter.enabled`, `strip_sycophancy`, `anti_pattern_guard`, `llm_rewrite`, `model` (`config.go:238-244`).
- **Reached from.** `handlers.go:1386` and `run.go:472` when enabled. Not in the desktop config template. `sycophancyFilterAdapter` (`cmd/overkill/sycophancy_adapter.go:12`) is never constructed, so the reducer is unused.
- **Status.** CLI-or-config-only.

### internal/tokenizer
- **Purpose.** A per-model-family chars-per-token estimator (`tokenizer.go:19-62`, `model_ratios.go`).
- **Status.** Internal (agent budget, compaction, CLI).

### internal/cost
- **Purpose.** A Postgres cost tracker with daily, per-task and rolling budgets and usage reports (`postgres.go:26-405`), plus pricing and formatting (`pricing.go`, `format.go`).
- **Controls.** `cost.daily_limit_usd`, `per_task_limit_usd`, `rolling_window_hrs`, `rolling_limit_usd`, `warn_at_percent` (`config.go:671-688`). RPC `session.usage` (`handlers.go:922`), gateway `/usage`, CLI `overkill usage` (team window "usage" through `cli.usage`).
- **Findings.**
  - The only non-test caller of `Tracker.Record` is the evolution path (`internal/api/evolution_runtime.go:57`). Normal chat turns do not appear to record cost: `SetUsageObserver` has no callers, and `SetCompletionEmitter(emit, nil)` passes a nil tracker (`handlers.go`, `run.go:506`).
  - `CheckBudget` is enforced only for evolution generation (`evolution_runtime.go:47-51`). The configured USD limits do not stop chats. **(uncertain)** Some other path may write `cost_records`; none turned up in grep.
- **Status.** CLI/TUI only; chat cost and limits look unwired.

### internal/credit
- **Purpose.** Retrospective credit assignment: lift and confidence of action categories against session outcomes (`credit.go:105-369`).
- **Reached from.** Records are folded in the API (`server.go:1033-1060`) and saved to `~/.overkill/credit` by `overkill run` (`run.go:776-805`). `Compute`, `TopByCategory`, `LoadAll` and `FormatTopFindings` have no callers.
- **Status.** Looks unused (write-only).

### internal/input
- **Purpose.** A heuristic classifier: shell command vs natural language vs ambiguous (`classifier.go:29-211`).
- **Reached from.** `overkill run` uses it directly to route `$`-style shell input (`run.go:559`). The API installs it (`handlers.go:1300`), but `Agent.ClassifyInput` (`agent.go:731`) has no callers.
- **Status.** CLI-or-config-only.

### internal/instructions
- **Purpose.** Loads explicitly authorized AGENTS.md-style guidance from the workspace (and an optional global file), re-read on every prompt (`source.go:32-186`).
- **Controls.** `agent.instructions.enabled`, `global_file`, `directory`.
- **Reached from.** The desktop Settings checkbox "Use workspace AGENTS.md" (`index.html:832`, `settings.cjs:99`), the API, the CLI and the child runtime.
- **Status.** Wired-in-desktop-UI.

### internal/personality
- **Purpose.** Communication-style prompt (`prompt.go`, `WithPromptStyle`). Learning memos and hypotheses (`memo.go`). Also relationship beats, a two-layer style model, frustration detector, blind spots, transparency warnings, cold-start profile, model fingerprint, easter eggs, fun facts, identity and SOUL.md (`personality.go:39-337`, 21 files).
- **Controls.** `personality.level` (off|subtle|witty|full; default subtle), `personality.language`. `overkill run --no-personality`. RPC `memo.phrase` and `memo.learn` (TUI memo banner).
- **Reached from.**
  - The style prompt is in every runtime (`handlers.go:1149`, `run.go:1045`).
  - The memo engine is reached from the TUI.
  - Frustration, style inference, blind spots, transparency, cold start and relationship tracking run only in `overkill run` (`run.go:296,345-430`).
  - The orchestrator `personality.New` (greetings, easter eggs, fun facts, soul loading) has **no external callers**.
  - The team window has a soul.md editor (`team.js:3144-3146`, `main.cjs:383-392`), and bootstrap writes a default (`cmd/overkill/bootstrap.go:158`). But `LoadSoul` is reached only through the unused `LoadSoulFile`, and `run.go:1001-1006` only checks that the file exists. **soul.md content is not put into any prompt.**
- **Status.** Mixed: style is Internal; memos are TUI-only; the rich engine is CLI-only; the orchestrator and soul look unused.

### internal/multimodal
- **Purpose.** "Understand anything" extraction: PDF (pdftotext), office docs (pandoc), audio (whisper), images (vision describer), text, and a binary fallback (`default.go:21-30`, `extractor.go`).
- **Reached from.** Tool `understand_anything` (`internal/tools/understand.go:35`) in every runtime. The registry is built with `DefaultRegistry(nil)` (`runtime_setup.go:95`), so images get no caption even when a vision describer exists.
- **Status.** Tool-only.

### internal/vision
- **Purpose.** An Anthropic-backed image describer (`describer.go:56-208`).
- **Controls.** `vision.enabled`, `provider`, `api_key`, `model`, or the `ANTHROPIC_API_KEY` environment variable (`runtime_setup.go:167-178`).
- **Reached from.** Gateways that inline-describe photos (`dispatch.go:43`, telegram, discord, email, whatsapp, bridge) and the `vision_describe` tool (`internal/tools/factory.go:210`). The desktop backend gets a minimal environment (`backend.cjs:66-72`) and a template without `[vision]`, so it gets no describer.
- **Status.** Gateway/tool-only.

---

## Agent-core features with no desktop surface (ranked)

Ranked by user impact. "Desktop place" is a suggestion for the main window unless stated otherwise.

1. **Tool approval prompts.** `SetApprovalFunc` is never wired, so Supervised never asks, Safe blocks every tool, and Yolo blocks every shell call (`agent.go:2609-2621`, `react.go:345`). *Desktop place:* an inline approval card in the transcript, reusing the `clarification.js` poll/answer pattern (new `approval.poll`/`approval.answer` RPCs backed by `SuspendedApprover`, `suspend.go:33`). After that, fix the Settings labels and use `IsDangerousTool` for Yolo.
2. **Goals** (`/goal set|pause|resume|clear`, token/time budgets, goal injection; `goal.go`, `goal_accounting.go`). The model can already create goals with `create_goal` without the user seeing them. *Desktop place:* a goal bar above the composer, plus a "Goal" card in the Checks tab showing budget usage and status.
3. **Thinking level and reasoning stream** (`agent.go:647`, `thinking.set_level`; SSE `reasoning` is ignored by `renderer.js`). *Desktop place:* a "Thinking" select next to Mode in the composer, a collapsible reasoning block per answer, and `[thinking]` in the `settings.cjs` template.
4. **Build mode / loaded-plan execution** (`/build`, `autonomous_plan_runtime.go`). It is missing from the Mode dropdown, and plan discovery does not look at the workspace. *Desktop place:* add "Build" to the Mode dropdown with a "Choose plan file…" picker that sends `/build <path>`; the Checks tab already shows phase progress.
5. **Chat cost, usage and USD limits** (`internal/cost`). Chat turns appear unrecorded and limits are not enforced on turns. *Desktop place:* a per-chat token/cost line in the status area (from `session.usage`) and budget fields in Settings. This first needs a usage observer that writes `cost.Record` for turns.
6. **Steer / undo / retry / fork** (`agent.steer`, `agent.undo`, `agent.fork` exist; `agent.go:821,1792,1814,2080`). *Desktop place:* "Steer" input while a response runs, and Undo/Retry/Fork in each message's hover menu.
7. **Per-chat model switch and fallback models** (`models.select`, `agent.fallback_models`, which the API never applies). *Desktop place:* a model picker in the composer and a "Fallback models" list in Settings.
8. **`/compact` and context usage** (`agent.go:2131,2266`). *Desktop place:* a context meter (from `BudgetReport`) with a "Compact now" button in the chat header.
9. **Sequential multi-item mode and preambles** (`/think`, `sequential.go`, `sequential.queue`). The preambles reach no client. *Desktop place:* a "Work through items one by one" composer toggle and a queue list in the Agents sidebar; send preambles as `status` SSE events.
10. **Backend behaviour settings that cannot be reached** (personality level/language, `rewriter.*`, `auto_memory.enabled`, `compaction.*`, feature flags). The desktop template overwrites them, and the team window edits a different home. *Desktop place:* a Settings › "Agent behaviour" section that adds these keys to `configTOML` (`settings.cjs:99`), or point the team window's config and feature editors at `<userData>/backend`.
11. **soul.md personality.** It is editable in the team window but never loaded. *Desktop place:* keep the editor, but load soul.md into the system prompt (`personality.LoadSoul`) and say on the editor whether it is active.
12. **Advisory events**: red-team recommended, reflexion, diagnostic suggestions, speculation predictions, self-evaluation events. They go only to the bus. *Desktop place:* an "Advisories" list in the Checks tab, and a dismissible "next step?" chip under the composer for `speculation_ready`.
13. **CLI-only safety and quality layers in desktop sessions**: hallucination scanner, memory retrieval, privilege gate, rich personality engine. *Desktop place:* none needed beyond enabling them in `createAgent` (`handlers.go:1193-1393`), plus a Checks-tab note when halluscan annotates.
14. **Tool receipts hash chain** (`receipts.go`). *Desktop place:* a "Tool receipts" disclosure with export in the Checks tab.
15. **Built but uncalled.** DeepPlanner (could back a "Deep plan" mode option), `RunVariants` (a "Compare models" action on a message), `GenerateTitle` (auto-rename chats in history), `ContractDriver` (team contracts), plus the read cache, credit, reflect, sycophancy filter, prompt compressor, importance compaction and per-turn routing (internal; wire or delete). Fix `pipeline_run` before giving it any surface, since it always fails today.

### Related inconsistencies outside the desktop
- The TUI plan/build toggle (`mode.set`) does not enforce read-only (`handlers.go:1484-1503`).
- The gateway `/think` sets thinking level "on" instead of toggling preambles (`dispatch.go:1290-1297`).
- Gateway `/snapshot`, `/rollback` and `/snapshots` always fail, and `/fork` fails on non-bridge gateway agents (`SetCheckpointManager` and `SetForker` have no callers; `bridge_adapter.go:263-268`).
- `/plan view` and `FindPlanFiles` use `os.UserHomeDir()/.overkill` and ignore `OVERKILL_HOME` (`slash_commands.go:209-213`, `auto_mode.go:485-492`).
