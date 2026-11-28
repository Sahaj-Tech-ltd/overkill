# Codebase map: tools and safety packages

Scope: `internal/{tools, toolsmcp, mcp, subagent, worktree, checkpoint, shadows, walls, audit, security, hooks, credentials, auth, browser, lsp, pty, term, processrunner, repomap, skills, plugin, extensions, modules}`.
Method: read-only reading of the source and following callers. Nothing was built or run. "Uncertain" marks things inferred from code paths but not confirmed at runtime.

## Overview

All three agent surfaces get Overkill's tools from **one factory**: `tools.NewDefaultRegistry` (internal/tools/factory.go:146), fed by `runtimeServices.bindSession` (cmd/overkill/runtime_setup.go:216-403).

- **Desktop main window** (`renderer.js`) runs `overkill desktop-server` (cmd/overkill/desktop_cmd.go:62). That starts `internal/api.Server`, which builds a session runtime through `BuildSession` (runtime_setup.go:200) and adds MCP adapters and `ask_user` (internal/api/handlers.go:1129-1146, 1277).
- **Team window** (`team.js`, Claude Code and Codex sessions) gets the same registry over stdio through `overkill tools-mcp` (cmd/overkill/tools_mcp_cmd.go:48). Shell, file and git tools are filtered out there. The window also runs the safety scanners through `overkill hook pre-tool|post-tool` (cmd/overkill/hook.go:88).
- **Desktop panels.** The team window's Memory and Automation panels call a whitelist of tools directly through a shared `tools-mcp` child process (desktop/src/main.cjs:343-351, desktop/src/backend-tools.cjs).
- **CLI REPL** (`overkill run`, cmd/overkill/run.go:201) uses the same factory. It adds the only `PrivilegeGate` and `PermissionManager` wiring (run.go:207, 299).
- **Chat gateways** (slack, telegram, discord, matrix, mattermost, signal, bridge, web, daemon gateways) build their own registries with almost no dependencies: core tools plus `wall_ouroboros`, `diagram`, `slice_decompose`, `diagnose_next_tier` and `acp_send` (for example cmd/overkill/slack.go:107).
- **Automatic safety** runs inside the agent loop with no UI: the command and injection scanners (handlers.go:1207-1214), tool-output prompt-injection flagging (internal/agent/tool_output_security.go:46), the truth-source response filter (internal/agent/response_filter.go:63), automatic checkpoints before destructive tools (internal/agent/checkpoint_guard.go:50-56) and post-write verification.
- **Biggest pattern: the backend emits things the desktop never shows.** Examples: `checkpoint_created` events, daemon monitor alerts written to `~/.overkill/alerts`, audit reports and sub-agent status. Several features are also built but never connected: memory_* tools, the plugin runtime, the OAuth device flow, the permission ledger, the dev-browser and `TestQualityWall`.

| package | purpose | reached from | status |
|---|---|---|---|
| tools | every agent tool plus the registry factory | main window agent, team window (tools-mcp), panels, CLI, gateways | Agent-tool-only (a few panel-wired) |
| toolsmcp | stdio MCP server over the tool registry | `overkill tools-mcp`, used by team window and desktop panels | Wired (no toggle in UI) |
| mcp | client/manager for external MCP servers given to the Go agent | `[[mcp.servers]]` config, then the main window agent; listed in the extensions panel | CLI-or-config-only |
| subagent | delegated and contract-driven child agents | `delegate_task` tool, `overkill delegate`, TUI `agent.subagents` | Agent-tool-only (TUI panel only) |
| worktree | managed git worktrees, isolation for delegated tasks | `overkill worktree`, `delegate --isolate`, worktree_* tools, sub-agent isolation | CLI-or-config-only |
| checkpoint | file snapshots and restore | automatic before destructive tools, checkpoint_* tools, `overkill checkpoint` | CLI-or-config-only (no desktop restore) |
| shadows | DOOM easter egg | TUI `/doom`, `/doom` HTTP route on the API server | Internal / easter egg |
| walls | architecture, ouroboros, regression bank, test-quality walls and detectors | wall_* and regression_* tools; daemon monitor; hook; agent filters | Mixed (see below) |
| audit | completion auditor (did the agent really finish?) | `/audit` in `overkill run`; `session.audit` RPC (no client calls it) | CLI-or-config-only |
| security | command, injection and secret scanners, pairing, privilege, ledger | agent scanners (automatic), hook, gateways pairing (desktop wired) | Mixed |
| hooks | user hook scripts in `~/.overkill/hooks/<point>/` | every session runtime; listed in the extensions panel | CLI-or-config-only |
| credentials | OS keychain storage for config secrets | `overkill setup`, `config.update` RPC | Internal |
| auth | OAuth device-code flow and token storage | only `LoadToken` from providers/oauth.go | Looks unused (login flow) |
| browser | chromedp headless browser (+ `devbrowser`) | browser_* tools, `overkill browser test` | Agent-tool-only |
| lsp | language-server client/manager | lsp_* tools; started for every session | Agent-tool-only (config needed) |
| pty | pseudo-terminal session | `pty_shell` tool only | Internal |
| term | OSC 11 terminal background probe | TUI launch (cmd/overkill/tui.go:33,80) | Internal |
| processrunner | bounded subprocess trees | shell, hooks, lsp, mcp, audit, localdb and others | Internal |
| repomap | PageRank repo map | `repo_map` tool, `overkill repomap`, desktop repomap button | Wired-in-desktop-UI |
| skills | skill loading, conditions, extraction, ClawHub registry, AV scan | agent prompt, `overkill skill`, desktop skill store, TUI skills panel | Wired-in-desktop-UI |
| plugin | JSON-RPC plugin processes (tools, commands, events) | `overkill plugin list/install/remove/doctor`, desktop plugins box | Wired for install only; runtime looks unused |
| extensions | one inventory over skills, plugins, hooks and MCP | `overkill extensions`, desktop extensions panel, API | Wired-in-desktop-UI |
| modules | bundled module manifest and updater | `overkill modules`, desktop "modules check" | Wired-in-desktop-UI (check only) |

---

## internal/tools: every tool the agent can call

Every tool is registered by internal/tools/factory.go unless the table says otherwise ("f:N" means factory.go line N; "rs:N" means cmd/overkill/runtime_setup.go line N).

**tools-mcp column.** `toolsMCPSkip` (cmd/overkill/tools_mcp_cmd.go:25-29) drops `shell, fs, git, grep, patch, pty_shell, ask_user` (and the absent names bash, read_file, write_file, edit_file, multi_edit, list_dir, glob, apply_patch, workspace_read). tools-mcp builds the full session runtime with id `mcp-<session>` (tools_mcp_cmd.go:86). Every other registered tool is offered when its dependency exists. MCP adapters (`mcp:<server>:<tool>`) are **not** offered, because those are added only by the API server.

**Panel column.** "Panel" means the tool is in the desktop `PANEL_TOOLS` whitelist (desktop/src/main.cjs:344) **and** some UI in team.js actually calls it. "Panel-WL" means it is whitelisted but no UI calls it.

### Core and workspace

| tool | file:line | what it does | registered | tools-mcp |
|---|---|---|---|---|
| shell | tools/shell.go:110 | one-shot `sh -c` with command scanner | always f:158 | no (skip) |
| fs | tools/fs.go:35 | read, write, edit, glob, mkdir, stat | always f:159 | no (skip) |
| git | tools/git.go:38 | status, diff, log, add, commit, push, reset, stash | always f:160 | no (skip) |
| grep | tools/grep.go:33 | regex search in the workspace | always f:161 | no (skip) |
| web | tools/web.go:124 | HTTP GET a public URL | always f:162 | yes |
| patch | tools/patch.go:49 | strict unified-diff apply to one file | always f:163 | no (skip) |
| pty_shell | tools/pty_shell.go:61 | command inside an 80x24 PTY | always f:164 | no (skip) |
| slice_decompose | tools/slice.go:28 | split a feature spec into tracer-bullet slices | always f:165 | yes |
| repo_map | tools/repo_map.go:32 | ranked repo map (internal/repomap) | when CWD is set, f:167 | yes |
| diagnose_next_tier | tools/diagnose.go:19 | next rung of the verification ladder | always f:176 | yes |
| diagram | tools/diagram.go:49 | Mermaid diagrams | always f:400 | yes |
| understand_anything | tools/understand.go:35 | extract text from PDF, office, audio and other files | always (MultimodalRegistry) f:396 | yes |
| ask_user | tools/ask_user.go:45 | ask the user a question | API handlers.go:1277; CLI run.go:202 (`cliAskTool`) | no (skip) |
| autocommit_stage | tools/autocommit.go:23 | commit after a verified stage | f:391 (rs:307) | yes |
| worktree_list / worktree_add / worktree_remove | tools/worktree.go:15 / :41 / :73 | raw `git worktree` wrappers | when CWD is set, f:348-350 | yes |
| canvas | tools/canvas.go:17 | read or draw the chat's native canvas | only when a canvas row exists for the session, f:170 (rs:249-277) | effectively no (uncertain): the `mcp-*` session never has a canvas row, though the help text at tools_mcp_cmd.go:37 lists canvas |

### Browser and vision

| tool | file:line | what it does | registered | tools-mcp |
|---|---|---|---|---|
| browser_open | tools/browser.go:156 | open a URL in the shared headless Chrome | f:188 (rs:352) | yes |
| browser_navigate | tools/browser.go:195 | navigate the current page | f:189 | yes |
| browser_screenshot | tools/browser.go:231 | PNG screenshot | f:190 | yes |
| browser_text | tools/browser.go:280 | visible text, scanned for injection | f:191 | yes |
| browser_markdown | tools/browser.go:312 | page as markdown, scanned for injection | f:192 | yes |
| browser_click | tools/browser.go:338 | click a selector | f:193 | yes |
| browser_fill | tools/browser.go:378 | type into a field | f:194 | yes |
| browser_select | tools/browser.go:413 | choose a `<select>` option | f:195 | yes |
| browser_eval | tools/browser.go:445 | evaluate JS (risky patterns blocked) | f:196 | yes |
| browser_wait | tools/browser.go:483 | wait for a selector | f:197 | yes |
| browser_dev | tools/browser_dev.go:38 | run a Playwright script through the external `dev-browser` CLI | f:202 | yes. Always listed: it implements `IsAvailable` (browser_dev.go:111), not the registry's `Available`, so it shows even when the CLI is missing |
| devbrowser_open | tools/devbrowser.go:38 | structured page snapshot | f:203 | yes, but **always fails**: see browser/devbrowser below |
| browser_snapshot | tools/devbrowser.go:84 | re-snapshot a dev-browser page | f:204 | same |
| devbrowser_click | tools/devbrowser.go:124 | click on a dev-browser page | f:205 | same |
| browser_type | tools/devbrowser.go:168 | type on a dev-browser page | f:206 | same |
| vision_describe | tools/vision.go:43 | describe an image file, URL or the viewport | when `vision.enabled` or ANTHROPIC_API_KEY is set, f:211 (rs:167-179) | yes |

### Code intelligence

| tool | file:line | what it does | registered | tools-mcp |
|---|---|---|---|---|
| lsp_hover | tools/lsp.go:76 | hover docs | f:216 | yes. Only useful when `[[lsp.servers]]` is configured; the default config has none (internal/config/load.go:102) |
| lsp_definition | tools/lsp.go:123 | go to definition | f:217 | same |
| lsp_references | tools/lsp.go:168 | find references | f:218 | same |
| lsp_symbols | tools/lsp.go:216 | document outline | f:221 | same |

### Plans, goals and tasks

| tool | file:line | what it does | registered | tools-mcp | panel |
|---|---|---|---|---|---|
| plan_set / plan_check / plan_status / plan_clear | tools/plan.go:38 / :74 / :119 / :142 | session checklist | f:233-236 | yes | (plan is shown in the TUI dashboard via `/api/plan`) |
| create_goal / get_goal / update_goal | tools/goal.go:100 / :141 / :169 | session goal | needs Postgres, f:255-257 | yes, with DB | — |
| task_open / task_close / task_link_commit / task_note | tools/tasks.go:45 / :87 / :130 / :167 | cross-session task graph | f:262-265 | yes | — |
| task_list | tools/tasks.go:204 | list tasks | f:266 | yes | Panel (team.js:3188) |
| pipeline_run | tools/pipeline.go:35 | spec, then test, code, refactor pipeline | f:336 | yes | — |

### Memory, learning and recall

| tool | file:line | what it does | registered | tools-mcp | panel |
|---|---|---|---|---|---|
| memory_remember / memory_recall / memory_forget | tools/memory.go:23 / :77 / :162 | semantic long-term memory | **never**: `MemoryOrchestrator` is not set anywhere (only factory.go:57,225 refers to it) | no | — |
| memory_search / memory_describe / memory_expand | tools/memory_dag.go:24 | this chat's compaction DAG | needs Postgres compaction store, rs:300 | yes, with DB | — |
| journal_search | tools/journal.go:38 | search the flight recorder | f:288 | yes | Panel (team.js:3193) |
| journal_timeline | tools/journal.go:88 | entries around an anchor | f:289 | yes | Panel-WL |
| journal_get | tools/journal.go:134 | one journal entry | f:290 | yes | — |
| bookmark_create / bookmark_list / bookmark_recall | tools/bookmark.go:45 / :101 / :144 | bookmark journal entries | f:295-298 | yes | — |
| tag_add | tools/tags.go:15 | tag a path | f:369 | yes | — |
| tag_remove / tag_list | tools/tags.go:47 / :78 | remove or list tags | f:370-371 | yes | Panel (team.js:3183-3184) |
| segment_create / segment_rank | tools/segments.go:37 / :126 | named file-glob slices | f:271, f:273 | yes | — |
| segment_list / segment_load / segment_delete | tools/segments.go:83 / :165 / :207 | list, load or delete segments | f:272, :274, :275 | yes | Panel (team.js:3174-3176) |
| standing_order_add / _remove / _toggle / _list | tools/standing_orders.go:43 / :83 / :120 / :158 | persistent directives | f:280-283 | yes | Panel (team.js:3153-3157) |
| record_learning / learnings_search | tools/learnings.go:54 / :116 | one-line lessons | f:327-328 | yes | Panel (team.js:3163-3167) |
| learn_record | tools/learn.go:31 | count recurrences, then suggest a skill | f:331 | yes. Suggestion callback is nil (rs:306, `NewLearnTrigger(0, nil)`), so suggestions go nowhere (uncertain) | — |
| failhypo_search | tools/failhypo.go:53 | failed approaches | f:322 | yes | Panel (team.js:3207) |
| playbook_create / _rank / _use / _record_outcome / _refine | tools/playbooks.go:47 / :90 / :130 / :168 / :207 | reusable procedures | f:304-308 | yes | — |
| playbook_list | tools/playbooks.go:245 | list playbooks | f:309 | yes | Panel (team.js:3171) |
| skill_extract | tools/skill_extract.go:31 | write a SKILL.md | f:183 | yes | Panel-WL |
| overkill_introspect | tools/introspect.go:47 | read self-introspection notes | f:180 | yes | Panel-WL |
| arch_read / glossary_read / glossary_add_term | tools/arch.go:42 / :89 / :133 | OVERKILL_ARCH.md and CONTEXT.md | f:341-343 | yes | — |

### Safety, verification and recovery

| tool | file:line | what it does | registered | tools-mcp | panel |
|---|---|---|---|---|---|
| checkpoint_snapshot / checkpoint_restore | tools/checkpoint.go:28 / :109 | snapshot or restore files | f:241, f:243 (rs:319) | yes | — |
| checkpoint_list | tools/checkpoint.go:78 | list checkpoints | f:242 | yes | Panel-WL |
| wall_architecture | tools/walls.go:26 | rule-based boundary check | f:376 (rs:96) | yes | — |
| wall_ouroboros | tools/walls.go:77 | adversarial LLM review on a separate model | f:379; real reviewer only with `[ouroboros] enabled` (rs:180-195) | yes | — |
| regression_record / regression_verify | tools/regression.go:24 / :116 | regression bank | f:384, :386 (in-memory unless DB, rs:157-161) | yes | — |
| regression_list | tools/regression.go:82 | list regressions | f:385 | yes | Panel-WL |

### Delegation and coordination

| tool | file:line | what it does | registered | tools-mcp |
|---|---|---|---|---|
| delegate_task | tools/delegate.go:41 | sub-agents (goal, batch, or contract) | f:248 (rs:354) | yes |
| subagent_status / subagent_wait | tools/subagent_status.go:21 / tools/subagent_wait.go:23 | contract child status or wait | f:249-250 | yes |
| acp_send | tools/acp_send.go:31 | send to an external ACP agent | always f:172 | yes |
| acp_submit / acp_status / acp_await / acp_cancel / acp_sessions | tools/acp_tasks.go:37,42 | durable ACP tasks | only with `[acp.peers]`, f:173 | yes, if peers exist |
| agent_send / agent_reply / agent_inbox / agent_task_graph / agent_task_status / agent_await / agent_cancel | tools/coordination.go:25-49 (remote variant: coordination_remote.go) | peer-to-peer coordination | only when the session is a registered coordination peer, rs:289-294 | effectively no: an `mcp-*` session is not a peer (uncertain) |
| agent_contract | tools/coordination_contract.go:19 | durable handoff contracts | rs:295 | same |

### Scheduling and automation

| tool | file:line | what it does | registered | tools-mcp | panel |
|---|---|---|---|---|---|
| alarm_set / alarm_list / alarm_cancel | tools/alarm.go:68 / :126 / :177 | daemon alarms | f:362-364. **Not in the desktop main window agent**: desktop_cmd.go:133 sets `services.Alarm = nil` | yes | Panel (team.js:3282-3283) |
| automation_list | tools/automation.go:40 | daemon SOPs | needs DB, f:314 | yes, with DB | Panel (team.js:3310) |
| cron_list | tools/automation.go:104 | cron jobs | needs DB, f:317 | yes, with DB | Panel-WL. The UI uses `overkill cron list` instead |

### Media and messaging (sub-packages, added at rs:359)

| tool | file:line | what it does | tools-mcp |
|---|---|---|---|
| tts.speak | tools/tts/tts.go:37 | text to speech file (also api/server.go:277) | yes |
| send_message | tools/messaging/send.go:39 | post to Telegram, Discord or Slack | yes. Inert in the desktop main window: desktop-server blanks the gateway config (desktop_cmd.go:78) |
| image_gen | tools/imagegen/imagegen.go:34 | OpenAI, Stability or Replicate images | yes |
| generate_video / generate_music | tools/mediagen/tools.go:23 / :89 | fal.ai video and music | yes |

### Defined but never registered

`test_generate` and `test_validate` (tools/test_agent.go:34, :84). factory.go:353 says they were removed as dead code.

**Other files in this package.** `compressor*.go` holds output compressors for shell, grep and git. `execution_guard.go` and `coordination_guard.go` wrap tools with ownership checks. `gitpreview.go` scans diffs for secrets. `bash/` holds the shell validators. `workspacefs.go` and `workspace_read.go` are safe-path helpers.

- **Config:** `[browser]`, `[vision]`, `[lsp]`, `[ouroboros]`, `[acp.peers]`, `[tts]`, `[image_gen]`, `[media_gen]`, `[gateways]`, `[security]`, plus `DATABASE_URL` for the DB-backed tools.
- **CLI:** `overkill tools-mcp --list` prints the offered set.
- **Status:** Agent-tool-only. About 15 tools have a panel (above); the rest have no surface other than tool-call rows in the transcript (renderer.js:181-192).

---

### internal/toolsmcp
- **Purpose:** a minimal stdio MCP server (initialize, tools/list, tools/call, cancel) over any tool catalog, so Claude Code and Codex can call Overkill's tools.
- **Capabilities:** `Server.Serve` (toolsmcp/server.go:67), `Definitions` (:193), `call` with the filter check (:225-237), schema normalization (:214).
- **Control:** `overkill tools-mcp --workspace --session --list` (cmd/overkill/tools_mcp_cmd.go:33-46, 134-139). The skip list is at :25.
- **Reached from:**
  - Team window: `toolsServer()` (desktop/src/agent-hub.cjs:1067-1072). It is added to Claude's MCP config as `overkill-tools` (:1226) and to Codex as `overkill_tools` (:1238).
  - Desktop panels: `ToolsPool` (desktop/src/backend-tools.cjs:13-87, main.cjs:343).
  - The machine-policy key `overkillTools` (desktop/src/policy.cjs:32) can turn it off. `setOverkillTools` (agent-hub.cjs:1073) is **not exposed over IPC**, so the user has no toggle.
- **Status:** Wired (team window and panels). No UI lists which tools the agents received; `desktop:tools:list` exists (main.cjs:351) but no renderer calls it.

### internal/mcp
- **Purpose:** launches external MCP servers from config, supervises and restarts them, applies `walls/mcpshield` capability and path policy, and exposes their tools to the Go agent as `mcp:<server>:<tool>`.
- **Capabilities:** `NewManager` (mcp/manager.go:64), `Start`/`supervise` (:130, :171), `RescanTools` (:400), `Call` with policy (:434), path binding (mcp/path_policy.go:172), stdio client (mcp/client.go:93-338).
- **Config:** `[[mcp.servers]]` with name, command, args, env, enabled, trusted, allowed_tools, allowed_path_prefixes, max_bytes_per_call, path_workspace and path_argument_bindings (internal/config/config.go:571-592). There is also a YAML user override, `MCPServerUserConfig` (internal/config/user_overrides.go:118).
- **Reached from:**
  - API server (internal/api/server.go:284-286; internal/api/mcp_runtime.go:12, 52), which serves the desktop main window and the TUI.
  - Listed in `overkill extensions` (internal/extensions/runtime_backends.go:177-221; toggling is unsupported).
  - `overkill doctor` (internal/doctor/checks/mcp_lsp.go).
  - Not given to the team window (Claude and Codex have their own MCP).
- **Status:** CLI-or-config-only. Servers show in the desktop extensions list (team.js:3381), but there is no add, edit or status UI, and connection errors (`Manager.Status`, :367) are not shown.

### internal/subagent
- **Purpose:** spawns child agents. Supports simple parallel batches, goal decomposition and contract-driven autonomous children with a budget, an acceptance runner, enforced tool scopes and an audit log. Also loads custom agent definitions.
- **Capabilities:**
  - `Spawn`/`SpawnBatch`/`SpawnBatchAutoSplit`/`SpawnDecomposed` (subagent/manager.go:446, 582, 665, 701)
  - `SpawnContract` and the Autonomous* family (:239, 372-434)
  - `AutonomousRunner` (subagent/autonomous.go:139-213)
  - `EnforcedTool` and the file audit writer (subagent/enforcer.go:55, 162-173)
  - built-in agents explore, plan, verify and general-purpose (subagent/builtins.go:35-96)
  - `AgentRegistry` for `.overkill/agents` (project) and `~/.overkill/agents` (user) (cmd/overkill/subagent_setup.go:52-54)
- **Control:**
  - CLI: `overkill delegate [query] --agent --workdir --timeout --isolate --merge --keep` (cmd/overkill/delegate_cmd.go:33, 251-256).
  - RPC: `agent.subagents`, used by the TUI only (tui sidebar subagent-panel).
  - Tools: delegate_task, subagent_status, subagent_wait.
- **Reached from:** main window agent (tools), CLI, TUI, and the completion auditor's read-only child (cmd/overkill/audit_setup.go:20-39).
- **Status:** Agent-tool-only for desktop. There is no desktop view of running children, their cost (`CostSummary`, manager.go:631) or contract reports.
- **Note:** custom-agent directories use `os.UserHomeDir()/.overkill` (subagent_setup.go:51-54), while the rest of Overkill uses `config.ConfigDir()` (`%LOCALAPPDATA%\overkill` on Windows, internal/config/load.go:250). On Windows these differ (likely inconsistency).

### internal/worktree
- **Purpose:**
  - `Manager`: locked, verified, managed worktrees per task id (worktree/manager.go:35-369).
  - `Isolate`/`Finish`: one delegated task per branch `overkill/delegate/...`, with commit, diff summary and merge-back (worktree/isolate.go:71-337).
  - Thin `git worktree` wrappers (worktree/worktree.go:27-99).
- **Control:** `overkill worktree list|release <task-id> [--force --delete-branch]|prune` (cmd/overkill/worktree_cmd.go:18-126), `overkill delegate --isolate --merge --keep`, and tools worktree_list/add/remove.
- **Reached from:**
  - Every session: `newParallelRunner(resolveWorktreeManager(...))` sets `SetWorkdirIsolator` on the sub-agent manager (runtime_setup.go:358; cmd/overkill/parallel_runner.go:43-47, 136-144). Contracts with isolation set to worktree run isolated.
- **Status:** CLI-or-config-only. The desktop has a **separate JS worktree implementation** for team sessions (desktop/src/worktrees.cjs) and does not use this package or `overkill worktree`. Managed `overkill/delegate/*` branches have no desktop view.

### internal/checkpoint
- **Purpose:** content copies of files (or a git-visible or whole-workspace inventory) before destructive operations, pruned to N per session. Restore works through an `os.Root`-pinned writer.
- **Capabilities:** `NewSessionManager` (checkpoint/checkpoint.go:111), `Snapshot` (:127), `Restore` (:349), `List` (:507), prune (:584).
- **Control:**
  - CLI: `overkill checkpoint list [--session] | restore <id> | prune [--dir --keep]` (cmd/overkill/checkpoint_cmd.go:22-139).
  - Tools: checkpoint_snapshot, checkpoint_list, checkpoint_restore.
  - Each session keeps 5 checkpoints (rs:319).
- **Reached from:** automatic snapshot before destructive tools in the Go agent (internal/agent/checkpoint_guard.go:50-56, 94, via cmd/overkill/checkpoint_adapter.go; wired at handlers.go:1245).
- **Status:** CLI-or-config-only for users. The agent emits `checkpoint_created` (checkpoint_guard.go:55, 94), but **no client listens** (no match in desktop/src or tui/src). `checkpoint_list` is panel-whitelisted but unused. There is no restore button.
- **Note:** the package doc mentions `overkill rollback` and `/rollback` (checkpoint.go:4-5), but neither command exists; the real command is `overkill checkpoint restore`.
- **Overlap:** the desktop separately keeps per-turn git snapshots for team sessions (desktop/src/snapshots.cjs, hub `undoChanges`, main.cjs:192).

### internal/shadows
- **Purpose:** an embedded js-dos DOOM.
- **Capabilities:** `ServeDoomAssets` (shadows/doom.go:47) registers `/shadows/` and `/doom` on the API mux (internal/api/server.go:357). `LaunchDoom` (:62) has no callers.
- **Reached from:** the TUI `/doom` handler opens `http://localhost:<port>/doom` (tui/src/hooks/use-chat.ts:245-287). The desktop-server API also serves the route, but nothing links to it.
- **Status:** Internal / easter egg.

### internal/walls
- **Purpose:** quality "walls".
  - Wall 1, Ouroboros: an adversarial LLM review (walls/ouroboros.go:25-35).
  - Wall 2, Architecture: built-in boundary rules (walls/architecture.go:31-125) and OVERKILL_ARCH.md / CONTEXT.md writers (walls/arch_writer.go:42, 62).
  - Wall 3, Regression bank (walls/regression_bank.go:103-220).
  - Test-quality wall (walls/testquality.go:34-99).
  - Sub-packages: `monitor` (journal detectors and destructive-command matcher), `mcpshield` (MCP policy), `promptinject` (tool-output injection scanner), `truthsource` (filters "you probably mean X" responses), `impossibleprobe` (honesty probes).
- **Control:**
  - Tools: wall_architecture, wall_ouroboros, regression_*.
  - Config: `[ouroboros]` (internal/config/config.go:142-151), feature flag `impossible_probe`.
  - CLI: `overkill monitor scan [session] | scan-day` (cmd/overkill/monitor_cmd.go:19-65).
- **Reached from:**
  - `monitor`: the hook pre-tool check (cmd/overkill/hook.go:152); the daemon behavior ticker writes alerts to `~/.overkill/alerts` (cmd/overkill/behavior_ticker.go:39-142, started at cmd/overkill/daemon.go:409); `overkill monitor` is wired to the desktop journal panel's "Behaviour scan" (team.js:3200, 3204).
  - `promptinject`: hook post-tool (hook.go:323-343), agent tool output (agent/tool_output_security.go:46), browser tools.
  - `truthsource`: every agent reply (agent/response_filter.go:63; react.go:77; stream.go:437).
  - `impossibleprobe`: daemon, every 15 minutes, only with the feature flag on (behavior_ticker.go:154-206; desktop feature toggle at main.cjs:372).
  - `mcpshield`: internal/mcp/manager.go:16, 53-67.
- **Status:** Mixed.
  - Monitor scan: Wired-in-desktop-UI.
  - impossible_probe flag: Wired-in-desktop-UI.
  - Daemon alerts: written but **never shown** (no "alerts" reader in desktop/src or tui/src).
  - `TestQualityWall`: **looks unused**; no caller outside its package.
  - `loadArchSnippet` / `loadGlossarySnippet` (cmd/overkill/walls_snippets.go:13, 36): **unused**, so OVERKILL_ARCH.md is not auto-injected.
  - `EnsureArch` / `EnsureGlossary`: no callers outside walls (uncertain whether anything else creates the files).
  - walls.go:1 itself says "orphan: quality-gate runner … needs /walls slash command".

### internal/audit
- **Purpose:** the completion auditor. It snapshots the workspace before a task, then checks the agent's claims against changed files, build and test results, and optionally a read-only sub-agent cross-check. It produces a revision prompt.
- **Capabilities:** `TakeSnapshot` (audit/auditor.go:84), `Audit` (:144), `ToRevisionPrompt` (:324), `CaptureBaseline` / `AuditCaptured` (audit/baseline.go:10, 20).
- **Control:**
  - `/audit` and `/audit run <JSON claims>` in the `overkill run` REPL (cmd/overkill/run.go:586-588; cmd/overkill/audit_setup.go:48-70).
  - RPC `session.audit {action: snapshot|run}` (internal/api/audit.go:14; server.go:507).
- **Reached from:** every session runtime builds an auditor (rs:360). `Agent.AuditAndRetry` and `RunCompletionAudit` (internal/agent/agent.go:449-493) have **no external callers**, so the automatic audit-and-retry loop never runs. No desktop or TUI code calls `session.audit`.
- **Status:** CLI-or-config-only (CLI REPL only).

### internal/security
- **Purpose:** shared security primitives.
  - `CommandScanner` with deny patterns, forbidden paths and shell-syntax analysis (security/scanner.go, shell_syntax.go:16)
  - `InjectionScanner` with base64 decode-and-rescan (injection.go:22-102, decode.go)
  - `SecretScanner` (secrets.go:21)
  - DM `PairingStore` for gateways (pairing.go:83-299)
  - `PermissionManager` (permission.go:47)
  - `PrivilegeGate` with read, write and admin modes (privilege.go:37-80)
  - `Ledger` permission log (ledger.go:33)
  - `SafePath` (safepath.go:23)
- **Config:** `[security] autonomy_level, deny_patterns, forbidden_paths, max_command_len, sandbox_enabled` plus `[security.sandbox]`, `[deploy_hours]` and `[loop_detection]` (internal/config/safety_walls.go). `sandbox_enabled = true` runs shell and pty_shell in Docker; see docs/safety-walls.md.
- **CLI:** `overkill pairing list|approve|deny` (cmd/overkill/pairing_cmd.go:15-41).
- **Reached from:**
  - Agent scanners in the API runtime (handlers.go:1207-1214) and the CLI (run.go:227).
  - Hook post-tool (hook.go:344).
  - All gateways.
  - Pairing: desktop gateways panel through `overkill pairing ... --json` (desktop/src/gateways.cjs:368-380).
- **Status:** Mixed.
  - Scanners: Internal and automatic.
  - Pairing: Wired-in-desktop-UI.
  - `PrivilegeGate` and `PermissionManager`: **CLI REPL only** (run.go:207, 299); the desktop agent has neither.
  - `Ledger`: **looks unused**. `Agent.SetPermissionLedger` (agent.go:2562) and `PermissionLog` (:2597) have no callers, so there is no permission audit trail.
  - Autonomy level is settable only through the generic `config set`.

### internal/hooks
- **Purpose:** in-process hook registry at points before_tool_call, after_tool_call, after_turn, on_session_start/end, on_error and before/after_compaction (hooks/hooks.go:8-19). User scripts are loaded from `<home>/hooks/<point>/*.sh|.ps1|.exe`. They are 5 s, non-blocking and run with ownership checks (hooks/file_loader.go:1-91).
- **Capabilities:** `Registry.Fire` (hooks/registry.go:70), `LoadFromDir` (file_loader.go:33). Built-ins `NewLoggingHook`, `NewMetricsHook` and `NewRateLimitHook` (hooks/builtin.go:12-66) have **no callers**.
- **Control:**
  - The hooks directory under the config dir (rs:228; cmd/overkill/hooks_runtime.go:12-17).
  - Listed by `overkill extensions` (`HookFilesBackend`, runtime_backends.go:77-97; toggle unsupported).
  - The YAML user-override `hooks.pre_tool_use/post_tool_use/on_error/on_stop` (internal/config/user_overrides.go:133-143) is merged (internal/config/hierarchy.go:165) but no executor for it was found (uncertain; likely dead config).
- **Reached from:** every Go-agent session (main window, TUI, CLI). Not the team window: that uses `overkill hook`, which is separate code in cmd/overkill/hook.go.
- **Status:** CLI-or-config-only. The desktop lists hooks read-only.

### internal/credentials
- **Purpose:** stores config secrets in the OS keychain (Windows Credential Manager, macOS Keychain, Secret Service). There is no plaintext fallback.
- **Capabilities:** `NativeStore` Set/Get/Delete (credentials/store.go:21-23).
- **Reached from:** `overkill setup` (cmd/overkill/setup.go:332), the `config.update` RPC (internal/api/handlers.go:668), and config loading `ResolveSecrets` (internal/config/credentials.go:146-204).
- **Status:** Internal. The desktop stores its own keys with Electron `safeStorage` instead (desktop/src/main.cjs:502).

### internal/auth
- **Purpose:** OAuth device-code login for providers without API keys (Anthropic console, GitHub Copilot). Tokens are saved to disk.
- **Capabilities:** `StartDeviceFlow` (auth/auth.go:135), `PollForToken` (:193), `SaveToken` / `LoadToken` / `DeleteToken` (:299-347), `SupportedProviders` (:364).
- **Reached from:** only `LoadToken` (internal/providers/oauth.go:14). `StartDeviceFlow`, `PollForToken`, `SaveToken` and `DeleteToken` have **no callers**. There is no `overkill login` and no UI, so a token can only exist if it was created some other way.
- **Status:** Looks unused (the login half).

### internal/browser (and browser/devbrowser)
- **Purpose:** `browser` is a chromedp headless Chrome singleton per session (browser/browser.go:49-312; browser/manager.go:23-100). `devbrowser` is a narrow, structured page-snapshot API (browser/devbrowser/devbrowser.go).
- **Control:**
  - `[browser] enabled, headless, chrome_path, user_agent, allowed_hosts, blocked_hosts, timeout` (internal/config/config.go:248-256). `enabled` is never read (no reference found).
  - `overkill browser test <url>` (cmd/overkill/browser_cmd.go:14-25).
- **Reached from:** browser_* and vision tools (rs:351-353).
- **Status:** Agent-tool-only.
  - The desktop has its **own** Electron browser pane (desktop/src/browser-pane.cjs) and dev-server check (main.cjs:272-310) that do not use this package.
  - `devbrowser.NewManager()` (rs:353) uses default options, which "fail closed" (devbrowser.go:3-7, 60-61; safety.go:14). `NewManagerWithOptions{TrustedNetwork}` is never called, so the four devbrowser tools are listed but always error.

### internal/lsp
- **Purpose:** a JSON-RPC language-server client and per-session manager routed by file extension.
- **Capabilities:** `NewManager` (lsp/manager.go:31), `Start` (:71), `ClientForFile` (:215), `DefaultConfig` PATH probe for gopls, typescript-language-server and pyright (:53-68).
- **Config:** `[[lsp.servers]] language, command, args, filetypes`; `lsp.max_message_bytes` (internal/config/config.go:594-608). The default config has no servers (internal/config/load.go:102-104). `DefaultConfig` is used only by doctor (uncertain).
- **Reached from:** every session (rs:331-350). A server that fails to start aborts session creation (rs:339-342). Also `overkill doctor` (internal/doctor/checks/mcp_lsp.go:70).
- **Status:** Agent-tool-only, and inert unless configured.

### internal/pty
- **Purpose:** a creack/pty `Session` with start, read, write, resize, wait and close (pty/session.go:29-119).
- **Reached from:** the `pty_shell` tool only (internal/tools/pty_shell.go). That tool is skipped in tools-mcp.
- **Status:** Internal. The desktop terminal panel is separate JS (desktop/src/terminal.cjs).

### internal/term
- **Purpose:** an OSC 10/11 terminal-background probe to pick a dark or light theme.
- **Reached from:** TUI launch (cmd/overkill/tui.go:14, 32-33, 80-81).
- **Status:** Internal (TUI only).

### internal/processrunner
- **Purpose:** bounded subprocess trees (process groups on Unix, Job Objects on Windows) with head and tail output capture (processrunner/output.go, capture.go).
- **Reached from:** the shell tool, hooks, lsp, mcp, audit, localdb, sync/git, gateway dispatch, the go verifier, and run.go.
- **Status:** Internal.

### internal/repomap
- **Purpose:** an Aider-style repository map. It parses definitions and references (Go AST; line-based for JS/TS, Python, Rust and Java), runs PageRank with optional focus files, renders to a token budget, and caches tags (repomap/repomap.go, extract.go, cache.go).
- **Control:** `overkill repomap [path] --focus --tokens --no-cache` (cmd/overkill/repomap_cmd.go:14, 72-74). Also the `repo_map` tool.
- **Reached from:** desktop `cli.repomap` (main.cjs:399; team.js:2717), the main window agent tool, and the team window through tools-mcp.
- **Status:** Wired-in-desktop-UI.

### internal/skills
- **Purpose:** loads SKILL.md bundles from bundled and user directories, with AV scanning (`skills/safety`) and an injection blocker (skills/loader.go:57-193). Also covers:
  - context-aware activation conditions (skills/conditions.go:46)
  - Voyager-style extraction (skills/extractor.go:45)
  - the learn trigger (skills/learn_trigger.go:43-97)
  - validation (skills/validate.go:13)
  - the registry (skills/registry.go:22-114)
  - a ClawHub HTTP client (skills/registry/registry.go)
- **Control:**
  - CLI: `overkill skill scan|list|block-list|search|install` (cmd/overkill/skill_cmd.go:22-243).
  - RPC: `skills.list` and `skills.toggle` (TUI).
  - Extensions enable/disable for kind `skill`.
  - YAML `skills.custom_path`, `auto_load` and `active` (internal/config/user_overrides.go:127-131).
- **Reached from:** the agent prompt (internal/agent/skills_prompt.go); the desktop skill store (`cli.skillSearch/Install/List`, team.js:3387-3392); the extensions toggle (team.js:3377); the TUI skills panel; and the skill_extract and learn_record tools.
- **Status:** Wired-in-desktop-UI. Gaps: `skill block-list` and `skill scan` (quarantined skills) have no desktop surface, and learn-trigger suggestions go nowhere (rs:306).

### internal/plugin
- **Purpose:** long-running JSON-RPC plugin processes that contribute tools, slash commands, event subscriptions and context providers, behind a permission model (plugin/manager.go:35-366; tool_adapter.go, command_adapter.go, context_provider.go, permissions.go).
- **Control:**
  - CLI: `overkill plugin list|install <git-url>|remove|doctor` (cmd/overkill/plugin_cmd.go:23-141).
  - Config: `[plugins] dir, disabled`.
- **Reached from:** the desktop plugins box (team.js:3398-3402, through main.cjs:406-409), doctor (internal/doctor/checks/plugins.go:59) and the extensions list.
- **Status:** install and list are wired; the **runtime looks unused**. `plugin.NewManager` has no callers outside the package, so plugin tools, commands, events and context providers never load into any agent. internal/extensions/runtime_backends.go:40-41 says so: "The application has not connected a plugin process manager". `pluginHostBridge` (cmd/overkill/plugin_bridge.go) is used only by `plugin doctor`.

### internal/extensions
- **Purpose:** one inventory and toggle facade over the skills, plugins, hook-file, session-hook and MCP backends (extensions/extensions.go:42-208; runtime_backends.go:20-234; skills_backend.go).
- **Control:**
  - CLI: `overkill extensions [--json]`, `extensions enable|disable <kind> <id>` (cmd/overkill/extensions_cmd.go:11-55).
  - RPC: `extensions.toggle`.
- **Reached from:** the desktop extensions panel (team.js:3377-3381), the API server (server.go:291-297) and per-session runtimes (rs:361-362).
- **Status:** Wired-in-desktop-UI. Only skills can actually be toggled; plugin, hook-file and MCP toggles return "unsupported" (runtime_backends.go:72-73, 96-97, 220-221).

### internal/modules
- **Purpose:** a manifest (`~/.overkill/modules.toml`) of bundled third-party skills and dependencies, with GitHub-release update checks and updates (modules/modules.go:91-337, github.go).
- **Control:** `overkill modules list|check|update [name]` (cmd/overkill/modules_cmd.go:20-96).
- **Reached from:** the desktop "modules check" (main.cjs:411; team.js:3439).
- **Status:** Wired-in-desktop-UI for check only. Update and list have no button.

---

## Tools and safety features with no desktop surface (ranked)

1. **Checkpoint restore.** The agent snapshots files automatically before destructive tools and emits `checkpoint_created` (internal/agent/checkpoint_guard.go:55), but nothing in the desktop listens, lists or restores. `checkpoint_list` is already panel-whitelisted (main.cjs:344).
   **UI place:** a "Restore point" chip on the tool row in the main-window transcript (renderer.js:181-192), plus a Checkpoints tab in the Memory dialog that calls `checkpoint_list` and `checkpoint_restore` (or `overkill checkpoint restore`).
2. **Safety alerts and findings.** Daemon monitor alerts (cmd/overkill/behavior_ticker.go:124-142, written to `~/.overkill/alerts`), impossible-probe failures, and hook decisions (ask, deny, injection warnings) leave no trail in the app.
   **UI place:** a "Safety" panel or notification badge next to the Automation panel button (team.js:2687) that reads the alert store and shows recent hook verdicts per session.
3. **Completion audit.** `session.audit` RPC exists (internal/api/audit.go:14), and the auditor is built for every session (rs:360). Only the CLI REPL `/audit` uses it, and `AuditAndRetry` is never called.
   **UI place:** a "Verify this answer" button on the last assistant message in renderer.js that calls `session.audit` with snapshot and run, and shows the report.
4. **Sub-agents and delegation.** `delegate_task` children, contract reports, cost (`CostSummary`) and managed `overkill/delegate/*` worktrees are invisible on desktop. Only the TUI has `agent.subagents`.
   **UI place:** a collapsible "Sub-agents" strip under the main-window transcript, fed by `agent.subagents` / `AutonomousStatus`, with a link to the branch and diff.
5. **External MCP servers for the Go agent.** These are config-only (`[[mcp.servers]]`), listed read-only in extensions, with no add, edit, connection status (`mcp.Manager.Status`) or mcpshield policy editing.
   **UI place:** an "MCP servers" section in the extensions panel (team.js:3377-3381) with add, edit and status, plus allowed_tools and path prefixes.
6. **Agent tool catalogue.** There is no view of which Overkill tools the main window or Claude/Codex sessions have, and no way to turn tools-mcp off (`setOverkillTools` is not exposed over IPC; agent-hub.cjs:1073). `desktop:tools:list` exists but is unused (main.cjs:351).
   **UI place:** Settings, then an "Agent tools" list using `desktop:tools:list`, with the overkillTools toggle next to the existing Safety-hooks toggle (team.js:1503-1510).
7. **Regression bank, architecture walls and Ouroboros review.** `regression_list` is whitelisted but unused. `wall_architecture`, `wall_ouroboros` and `regression_verify` are agent-only, and the `[ouroboros]` config has no form.
   **UI place:** a "Quality" tab in the Memory dialog listing regressions with a "Verify all" button, and an Ouroboros reviewer model picker in Settings.
8. **Panel-whitelisted but unused tools:** `journal_timeline`, `skill_extract`, `overkill_introspect`, `cron_list`, `checkpoint_list`, `regression_list` (main.cjs:344).
   **UI place:** add a "context" action to journal search hits (journal_timeline), an "Introspection" tab, and "Save as skill" on a finished session.
9. **Security policy knobs.** `security.deny_patterns`, `forbidden_paths` and `autonomy_level`, the skill quarantine (`overkill skill block-list`), and the CLI-only `PrivilegeGate` and `PermissionManager`. The permission `Ledger` is never wired.
   **UI place:** a Settings "Safety" page with deny and forbidden-path lists, autonomy level, and quarantined skills from `skill block-list`.
10. **User hook scripts (`~/.overkill/hooks`).** Shown read-only in extensions; they cannot be enabled, disabled or tested. The YAML `hooks.*` override is merged but appears unused.
    **UI place:** the extensions panel, with a per-hook enable switch (session `HooksBackend` already supports this, runtime_backends.go:141-160) and an "open folder" button.
11. **LSP configuration.** The lsp_* tools are registered but do nothing without `[[lsp.servers]]`, and a failing server blocks session start (rs:339-342).
    **UI place:** Settings, with an "Language servers" list prefilled from the `lsp.DefaultConfig()` PATH probe and the `doctor` LSP check.
12. **Modules update/list and plugin runtime.** Only "check" is wired for modules. Installed plugins never run (no `plugin.NewManager` caller).
    **UI place:** an "Update" button next to modules check (team.js:3439). The plugin runtime needs backend wiring before any UI makes sense.
13. **OAuth device login (`internal/auth`).** The flow is implemented but has no command or UI.
    **UI place:** the provider settings sign-in flow ("Sign in with Anthropic/Copilot"), once a caller of `StartDeviceFlow` and `PollForToken` exists.
14. **Dev-browser tools.** They are always registered but always refuse (default `devbrowser.NewManager()`), which wastes tool slots.
    **UI place:** none until there is a decision. Either hide the tools or add a "trusted network browsing" setting that uses `NewManagerWithOptions`.
