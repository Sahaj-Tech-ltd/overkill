# Desktop main process: codebase map

Scope: every main-process module in `desktop/src/*.cjs` of the Electron 45 desktop app (`desktop/package.json` `main: src/main.cjs`, version 0.11.0-beta.2).
Snapshot: git HEAD `49a570b`, plus uncommitted edits to `renderer.js`, `team.js`, `index.html`, `style.css` that were in progress while this was written (2026-11-26). `main.cjs`, `preload.cjs` and every `.cjs` file were unmodified, so their line numbers are stable. Renderer line numbers (`team.js`, `renderer.js`) can drift by a few lines.
Method: read `main.cjs` and `preload.cjs` in full, outlined every module, and generated the IPC table with a script that parses `preload.cjs`, finds each handler in `main.cjs`, and greps every renderer file for `window.overkill.<ns>.<name>`, the local aliases (`api.` in the chat modules; `hub.`, `flows.`, `trig.`, `gitApi.`, `cli.`/`cliApi.` and others in `team.js`), and direct calls. A method counts as "called" when a call site exists, even if that site is only reachable from the command palette.

## 1. How the desktop is put together

### Process model

```
Electron main process (main.cjs)
 ├─ one BrowserWindow (index.html, sandboxed, contextIsolation, preload.cjs)
 │    ├─ chat view: renderer.js + workspace.js, flows.js, evolution.js, canvas*.js, clarification.js, ...
 │    │      talks to the Go agent through desktop:* IPC → Backend (HTTP JSON-RPC + SSE on 127.0.0.1)
 │    └─ team view ("AI accounts & team"): team.js
 │           talks to AgentHub through desktop:hub:* and ~20 other namespaces
 ├─ child: overkill desktop-server --postgres-bin … --data-dir …   (backend.cjs; owns its bundled PostgreSQL)
 ├─ children: claude -p --input-format stream-json …  /  codex app-server        (agent-hub.cjs, one per session)
 ├─ children: overkill tools-mcp (desktop panels), overkill daemon start, overkill gateway --relay,
 │            overkill hook pre-tool|post-tool, overkill <cli subcommand> one-shots
 ├─ children: git, gh, docker, ssh, powershell.exe (voice), gitleaks/semgrep/npm/govulncheck, shell (terminal, workflow shell steps)
 ├─ forked Node children: extension-runtime.cjs (one per desktop extension with main.js)
 ├─ offscreen BrowserWindow (canvas PNG export) and a WebContentsView (browser pane)
 └─ loopback servers: TeamBridge MCP relay, gateway relay, webhook triggers (default :8790),
                      IDE bridge WebSocket, phone remote HTTP (loopback or LAN), all token-protected
```

- A single window. Only one window exists (`makeWindow`, `main.cjs:83`). The "AI accounts & team" surface is not a second window. It is the `<section id="team-view">` in the same `index.html` (`index.html:32`), opened by the sidebar button `#team-button` (`index.html:29`) and driven by `team.js`. The chat view and the team view share the same preload API.
- IPC security. `register(channel, fn)` (`main.cjs:64`) wraps `ipcMain.handle` with `trusted(event)` (`main.cjs:61`), so only the main frame of the bundled `index.html` may call. The window's session cancels every request that is not a bundled file or `overkill-ext://` (`main.cjs:90`), denies all permissions, and blocks navigation and pop-ups (`main.cjs:84-92`).
- Preload. `preload.cjs` exposes a frozen `window.overkill` (`preload.cjs:3-87`). Flat methods map to fixed channels. Namespaces are generated from name lists (`hub` at `preload.cjs:39`, `cli` at `preload.cjs:68`, and others). There are three push channels: `desktop:event` (Go chat stream and backend state), `desktop:hub-event` (everything hub-side, used by almost every subsystem), `desktop:browser-event`, and `desktop:terminal-event`.
- Startup (`main.cjs:112-866`). The sequence is: settings store → stop latch → `Backend` → `AgentHub` (with `Snapshots`, `Worktrees`) → handler groups registered in order → `makeWindow()` → `startBackend()` in the background. Shutdown (`main.cjs:869-879`) disposes every subsystem, then the backend.
- Data locations. The Electron `userData` directory can be overridden with `--overkill-profile=<abs dir>` (`profile.cjs:5`). It holds `settings.json`, `stop-latch.json`, `backend/` (config.toml, postgres, sessions), `attachments/`, `snapshots/`, `worktrees/`, `schedules.json`, `pr-watches.json`, `devcheck.json`, `cloud-targets.json`, `remote-runs.json`, `workflows/`, `triggers.json`, `triggers-port.json`, `telemetry.json`, `prompts.json`, `extensions/`, `extensions.json`, `remote.json`, `zoom.json`. AgentHub keeps its own store in `~/.overkill/agent-accounts` (`agent-hub.cjs:35`): per-account CLI profiles, `history.json`, `runtimes.json`, `bots.json`, `policies.json`, `usage-ledger.json`, and `mcp/*.json`. The Overkill home is `OVERKILL_HOME`, or `%LOCALAPPDATA%\overkill` / `~/.overkill` (`main.cjs:370`), and holds `features.toml`, `memories/soul.md`, and `journal/raw/*.jsonl`.

### The Go `desktop-server` backend (chat view)

- `Backend.start()` (`backend.cjs:59`) writes `backend/config.toml` from the provider settings (`settings.cjs:96 configTOML`). It then spawns the bundled `overkill desktop-server --postgres-bin <resources>/postgres/bin --data-dir <userData>/backend/postgres` (`backend.cjs:73`) with a minimal environment. The provider key travels only in `OVERKILL_DESKTOP_PROVIDER_KEY`.
- The child prints one JSON `ready` line `{protocol:1, address, token}` (validated at `backend.cjs:6`). After that, `call()` POSTs JSON-RPC to `/rpc` (`backend.cjs:119`), and `startStream()` reads SSE from `/stream?method=agent.send` (`backend.cjs:125`). Both responses are size-bounded and redacted.
- The Go RPC methods the desktop uses are `session.list`, `session.create`, `session.messages`, `flow.list`, `evolution.{list,generate,review,apply,rollback}`, `agent.send` (stream), `agent.abort`, `agent.answer`, `clarify.poll`, `canvas.state`, `coordination.{register,peers,messages,send,cancel,message,graph,review,usage,escalations,contract}`, `coordination.reconciliation[.candidates]`, `coordination.reconcile`, `tests.results`, and `self.eval.status` (`main.cjs:772-858`, `coordination.cjs:99`). They are dispatched in `internal/api/server.go:440-620`.
- "Stop all agents" (`desktop:estop`, `main.cjs:841`) stops `desktop-server` and its Postgres, and writes `stop-latch.json` (`stop-marker.cjs`). The latch survives restarts. Only "Provider settings → save" (`desktop:settings`, `main.cjs:742`) clears it. The stop applies only to the Go backend. Hub CLI sessions are not stopped (the UI text says "External agents are unaffected").

### The two agent worlds

There are two separate agent systems in one window:

| | Chat view (`renderer.js`) | Team view (`team.js`) |
|---|---|---|
| Agent | Overkill's own Go agent | Official Claude Code and Codex CLIs, many accounts |
| Main-process owner | `Backend` (`backend.cjs`) | `AgentHub` (`agent-hub.cjs`) + `team-orchestrator.cjs` |
| Transport | HTTP JSON-RPC/SSE to `overkill desktop-server` | stdio stream-json (Claude) / JSON-RPC (Codex app-server) |
| Features | chats, flows, canvas, project skills (evolution), peer coordination, contracts, usage reconciliation, clarifications | everything else: accounts, sessions, history, worktrees, teams, workflows, schedules, PR agent, gateways, phone, voice, browser, terminal, git, memory, automation, extensions, telemetry |

All the automation entry points (scheduler, PR agent, webhook triggers, gateways, phone remote, workflows, desktop extensions, voice, OTel) feed hub sessions only. None of them can reach a Go chat.

### How Claude Code and Codex sessions are spawned

- Binary discovery is `findBinary` (`agent-hub.cjs:156`). It checks `OVERKILL_CLAUDE_BIN` / `OVERKILL_CODEX_BIN`, then PATH, then `~/.local/bin/claude`, then the Codex app bundle (`%LOCALAPPDATA%\OpenAI\Codex\bin\*\codex.exe`, `/Applications/Codex.app/...`).
- Each account is an isolated CLI profile. `accountEnv` (`agent-hub.cjs:121`) sets `CLAUDE_CONFIG_DIR` or `CODEX_HOME` and strips inherited keys (`ISOLATED_ENV`, `agent-hub.cjs:24`). Sign-in uses the CLIs' own flows: `claude auth login` with a URL scrape and pasted code, or the Codex `app-server` `account/login/start` (browser or device code) (`AgentHub.login`, `agent-hub.cjs:1099`).
- `AgentHub.startSession` (`agent-hub.cjs:1198`) checks machine policy, can create a worktree, and attaches MCP servers:
  - `overkill-tools`: `overkill tools-mcp --workspace <ws> --session <account|bot-name>` (`toolsServer`, `agent-hub.cjs:1067`). It is on by default. `setOverkillTools` exists (`agent-hub.cjs:1073`) but has no IPC.
  - `overkill-accounts`: `overkill claude mcp` delegate tool for lead accounts that have helper accounts (`leadOptions`, `agent-hub.cjs:1595`).
  - `overkill-team`: `overkill mcp-bridge` with `OVERKILL_BRIDGE_URL/TOKEN`, used by orchestrated teams (`team-orchestrator.cjs:136`).
  - Safety hooks: a `--settings` file that runs `overkill hook pre-tool|post-tool` (`hookSettingsFile`, `agent-hub.cjs:1576`). Codex calls `runHook` (`agent-hub.cjs:1560`) itself.
- Claude: `ClaudeSession.start` (`agent-hub.cjs:452`) runs `claude -p --input-format stream-json --output-format stream-json --verbose --include-partial-messages --permission-prompt-tool stdio --permission-mode <m> [--allow-dangerously-skip-permissions] [--model] [--resume <id> [--fork-session]] [--mcp-config f] [--settings hooks] [--append-system-prompt …]`. Permission prompts arrive as `control_request` messages and are answered in-app (`decide`, `agent-hub.cjs:526`).
- Codex: `CodexSession.start` (`agent-hub.cjs:696`) runs `codex app-server [-c mcp_servers…]` (`codexMcpArgs`, `agent-hub.cjs:1023`). It then sends `initialize`, followed by `thread/start`, `thread/resume` or `thread/fork`, with `approvalPolicy:on-request` and a sandbox of `workspace-write` or `read-only`.
- Runtimes (`runtimeLaunch`, `agent-hub.cjs:190`) wrap the same CLI argv in `ssh -T -o BatchMode=yes host 'cd … && exec claude …'`, `docker exec -i`, or `docker run --rm -i -v ws -v account-profile`.
- One-shot helper: `oneShot` (`agent-hub.cjs:1442`) runs `claude -p <prompt> --output-format text --model haiku`. It is used for commit messages, skill drafts and goal judging.
- Remote runs (`remote-runs.cjs`) start the CLI headless and detached instead (`claude -p … --output-format stream-json` or `codex exec --json`, `cliArgv` at `remote-runs.cjs:118`) over `ssh … sh -s`, or on Daytona/E2B through their HTTP APIs.

## 2. Modules

Notation: "Spawns" lists external processes. "Go CLI" lists `overkill` subcommands (all verified to exist under `cmd/overkill/*.go`).

### desktop/src/main.cjs (880 lines)
- Purpose: the composition root. It creates every subsystem, registers all `desktop:*` IPC handlers, the window, notifications and the quit sequence.
- Key code: `profileDirectory` use (`:45`), `trusted`/`register` (`:61`/`:64`), `startBackend` (`:71`), `state` (`:79`), `makeWindow` (`:83`), `applyZoom` (`:100`), `whenReady` (`:112`). Handler groups: `hubCalls` (`:139-198`), browser (`:199`), terminal (`:207`), Scheduler wiring and `fire` → hub session (`:214-239`), PR watcher wiring and `trigger` → hub session (`:242-271`), dev-server check incl. auto-fix loop on `changes` events (max 3 rounds, `:275-310`), git (`:312-328`), gateways (`:329-341`), panel tools with `PANEL_TOOLS` allow-list (`:343-351`), database/daemon (`:353-369`), `readFeatures`/soul/import (`:370-394`), `cliCalls` (`:396-479`), phone remote (`:481-496`), remote runs + cloud target store (`:500-543`), workflows + triggers (`:547-598`), IDE bridge (`:602-622`), policy + extensions + `overkill-ext:` protocol (`:625-650`), telemetry (`:652-687`), voice (`:689-700`), prompts (`:701-704`), rules files (`:706-728`), saveText/copy/state/settings/workspace (`:729-771`), Go chat RPC bridge (`:772-858`), app menu with only About/Quit/Edit/Window (`:859`), quit cleanup (`:869-879`).
- Native notifications for approvals and finished turns while the window is unfocused (`:125-138`), and for schedules and PR events.
- Spawns: nothing directly. It goes through the modules below.
- Go CLI via `runOverkill`: `repomap --tokens 2048 <ws>`, `extensions [--json|enable|disable]`, `doctor --json`, `skill search|install|list`, `plugin list|install|remove|doctor`, `update --check`, `modules check`, `cron list|add|pause|resume|rm|runs --json`, `journal replay --snapshot --speed 0`, `journal narrate`, `monitor scan|scan-day`, `sync status|push|pull`, `config show|set`, `usage --json --days N` (`:396-479`).

### desktop/src/preload.cjs (87 lines)
- Purpose: the `contextBridge` API `window.overkill` (`:3`). It exposes 277 invoke methods plus 4 event subscriptions. It does not expose `focusWindow`, but `team.js:2013` checks for it (see gaps).

### desktop/src/agent-hub.cjs (2,635 lines)
- Purpose: the multi-account Claude Code / Codex hub. It owns accounts, sign-in, live sessions, approvals, history, forks, checkpoints/rewind, queues, loops, goals, best-of, fan-out, debates, group chats, review/red-team, caps and failover, auto-resume, bots, runtimes, skills, plugins, trajectory export, security scan, and the usage ledger.
- Main classes: `AccountStore` (`:59`), `Session` (`:316`), `ClaudeSession` (`:423`, start `:452`, handle `:536`), `CodexSession` (`:658`, start `:696`, handle `:819`), `AgentHub` (`:1044`). Notable `AgentHub` methods: `login` (`:1099`), `startSession` (`:1198`), `history` (`:1420`), `oneShot` (`:1442`), `searchHistory` (`:1456`), `forkSession` (`:1492`), `resumeSession` (`:1520`), `runHook` (`:1560`), `hookSettingsFile` (`:1576`), `send` (`:1607`), `previewRewind`/`rewindFiles` (`:1690`/`:1696`), `undoChanges` (`:1740`), runtimes (`:1784-1812`), bots (`:1813-1842`), skills (`:1843-1882`), auto-resume (`:1885-1935`), fan-out (`:1936-2030`), policies/caps/failover (`:2031-2163`), journal writer (`journalEvent` `:2121`, which appends desktop sessions to `journal/raw`), debate/room (`:2164-2270`), usage ledger (`:2271-2305`), worktrees (`:2306-2326`), review (`:2340-2378`), session limits (`:2379-2420`), goal (`:2421`), best-of (`:2462`), loop (`:2529`), `onSessionEvent` dispatcher (`:2573`).
- Spawns: `claude …` / `codex app-server` sessions, `claude auth login`, `claude -p … --model haiku` (oneShot), `claude plugin …` (`pluginCli`, `:1349`), `ssh` / `docker` (runtimes), `taskkill /T /F` on Windows, `overkill hook <event>` (`:1567`).
- Go CLI: `tools-mcp` (as MCP server), `claude mcp` (delegate MCP), `hook pre-tool|post-tool`, and `mcp-bridge` (via team-orchestrator).

### desktop/src/team-orchestrator.cjs (353 lines)
- Purpose: orchestrated teams. A lead session (usually Codex) gets MCP tools (`list_team`, `start_worker`, `message_worker`, `wait_for_reports`, `worker_status`, `answer_worker`, `stop_worker`; `TOOLS` at `:19`) and drives worker sessions. Worker approvals, questions and plans can route to the lead.
- Main parts: `TeamBridge` loopback HTTP MCP relay with per-team hashed tokens (`:74`), and methods mixed into `AgentHub` by `installTeams` (`:351`, called at `agent-hub.cjs:2633`): `startTeam` (`:117`), `stopTeam` (`:151`), `teamTool` (`:184`), `startWorker` (`:215`), `waitForReports` (`:239`), `onTeamEvent` (`:286`). Approval modes: `orchestrator | full | me` (`:16`). Max 8 workers (`:14`).
- Spawns: nothing directly. The lead's CLI runs `overkill mcp-bridge` with `OVERKILL_BRIDGE_URL`/`TOKEN` (`:136`).

### desktop/src/backend.cjs (190 lines)
- Purpose: owns the Go backend child and talks to it. `Backend.start` (`:59`), `call` JSON-RPC (`:119`), `startStream` SSE (`:125`), `stop`/`stopOwned` with 15 s graceful then SIGTERM/SIGKILL (`:169-188`), `validateReady` (`:6`), `parseSSE` (`:27`).
- Spawns: `overkill desktop-server --postgres-bin … --data-dir …` (`:73`).

### desktop/src/backend-tools.cjs (112 lines)
- Purpose: a small MCP client for `overkill tools-mcp` used by the desktop's own panels (Memory, Automation alarms). `ToolsClient` (`:13`), `ToolsPool` with one process per workspace (`:78`), `runOverkill` one-shot CLI runner (`:90`), `lastJSON` (`:102`), and the shared `overkillEnv` (DATABASE_URL for Overkill's own processes only, `:11`).
- Spawns: `overkill tools-mcp --workspace <ws> --session desktop` (`:21`) and `overkill <args>` (`:93`).

### desktop/src/daemon.cjs (45 lines)
- Purpose: runs the automation daemon (cron, alarms, routines) as a child. `Daemon.start` (`:14`) refuses without `DATABASE_URL`. `stop` (`:27`).
- Spawns / Go CLI: `overkill daemon start` (`:18`), `overkill daemon stop` (`:34`), `taskkill`.

### desktop/src/database.cjs (101 lines)
- Purpose: a private Postgres in Docker (`postgres:16`, container `overkill-postgres`, volume `overkill-pgdata`, loopback port, password sealed with safeStorage). It feeds `overkillEnv.DATABASE_URL`. `LocalDatabase` (`:16`): `state` (`:34`), `start` (`:45`, `docker run --pull never`), `stop` (`:72`), `pull` (`:80`), `useExternal` (`:85`), `forget` (`:92`).
- Spawns: `docker version|image inspect|inspect|start|run|exec pg_isready|exec psql|stop|rm|pull`.

### desktop/src/gateways.cjs (384 lines)
- Purpose: messaging gateways. The Go backend runs the platform connectors, and each incoming chat is answered by a hub session through a loopback relay served here. There are 17 channel specs (`CHANNELS`, `:17`): Telegram, Discord, Slack, Signal, Matrix, Email, Teams, Google Chat, LINE, Feishu, DingTalk, IRC, iMessage (BlueBubbles), WeCom, QQ, Twilio and Mattermost. `Gateways` (`:147`): `save` (`:199`, secrets sealed), `startRelay` (`:240`), `handle` (`:250`), `turn` (`:289`), `start` (`:317`), `stop` (`:345`), and pairing (`:368-383`).
- Spawns / Go CLI: `overkill gateway --relay <url>` (`:328`), `overkill pairing list --json | approve <ch> <code> | deny <ch> <id>` (`:359-383`).

### desktop/src/settings.cjs (101 lines)
- Purpose: provider settings (`openai | anthropic | custom`, model, base URL, autonomy `supervised|safe|yolo|auto`) with the API key sealed by `safeStorage` (`SettingsStore`, `:45`). `validateSettings` (`:11`), `atomicWrite` (`:33`), `configTOML` for the Go backend (`:96`, sets `security.autonomy_level`, `sandbox_enabled = false`). Nothing spawned.

### desktop/src/policy.cjs (219 lines)
- Purpose: a read-only machine policy at `%ProgramData%\Overkill\policy.json`, `/Library/Application Support/Overkill/policy.json` or `/etc/overkill/policy.json` (`policyPath`, `:41`). A malformed file fails closed into lockdown. Keys: provider/runtime/workspace/extension allow-lists, daily and session $ caps, disable gateways/extensions/auto-resume/telemetry, and locked settings (`LOCKABLE`: autoResume, safetyHooks, autoReview, autoSkills, overkillTools, telemetryIncludeContent, permissionMode, worktrees). `loadPolicy` (`:104`), `Policy` (`:149`), `summary` (`:202`). Nothing spawned.

### desktop/src/remote.cjs (500 lines)
- Purpose: phone remote control. An HTTP server (loopback, or LAN with `0.0.0.0`) serves `remote-page/` (`index.html`, `app.js`, `style.css`), lists hub sessions, long-polls events, and lets a paired phone send text and photos, stop a turn, or approve. Pairing uses a token in the URL fragment exchanged for an HttpOnly device cookie. ntfy push notifications. `RemoteControl` (`:97`): `setPush`/`testPush` (`:148`/`:164`), `onHubEvent` (`:188`), `rotateToken` (`:273`), `pairingUrls` (`:282`), `start` (`:332`), `api` routes `/api/sessions`, `/api/stream`, `/api/unpair`, `/api/sessions/<id>/{events,send,stop,approve}` (`:427-485`). Only hub sessions are reachable. Go chats are not. Nothing spawned.

### desktop/src/remote-runs.cjs (714 lines)
- Purpose: detached headless runs on an SSH host or a Daytona/E2B sandbox that keep going while the PC is off. The app polls `~/.overkill-runs/<id>/out.jsonl` by byte offset and turns the lines into hub-style events. Pieces: `checkTarget` (`:72`), `cliArgv` (`:118`), launch/poll/stop shell scripts (`:132-187`), `claudeParser`/`codexParser` (`:201`/`:212`), `SshBackend` (`:269`), `DaytonaBackend` (`:315`), `E2BBackend` (`:362`), and `RemoteRuns` (`:425`) with `start` (`:523`), `continue` (`:574`), `stop` (`:585`), `remove` (`:603`), `history` (`:621`) and a 5 s poll (`:704`).
- Spawns: `ssh -T -o BatchMode=yes -o ConnectTimeout=20 [-p] host 'sh -s'` (`:277`). On the remote host it runs `claude -p … --output-format stream-json` or `codex exec --json …`. HTTPS calls go to Daytona/E2B.

### desktop/src/extensions.cjs (614 lines) and desktop/src/extension-runtime.cjs (77 lines)
- Purpose: desktop extensions (different from the Go CLI extensions under `cli.extensions` and from Claude Code plugins). Each one is a folder with `extension.json` in `<userData>/extensions/<name>` or, once trusted, `<ws>/.overkill/extensions/<name>`. An extension contributes commands, slash commands and panels (sandboxed iframes served from `overkill-ext://`). Permissions: `sessions.read`, `sessions.send`, `notify`, `storage` (`PERMISSIONS`, `:21`). `ExtensionHost` (`:182`): `load` (`:215`), `startChild` (`:300`), RPC `call` (`:418`; methods sessions.list/subscribe/unsubscribe/send, ui.notify, storage.get/set, commands.register), `runCommand` (`:513`), `expandSlash`/`runSlash` (`:535`/`:541`), `handlePanelMessage` (`:551`), `createProtocolHandler` (`:595`). `extension-runtime.cjs` is the child-side shim that gives `main.js` an `overkill` object over process IPC.
- Spawns: `fork(extension-runtime.cjs)` with `ELECTRON_RUN_AS_NODE=1`, and Node `--permission --allow-fs-read=<ext dir>` when the runtime supports it (`:312`).

### desktop/src/workflows.cjs (713 lines)
- Purpose: saved multi-step workflows (JSON in `<ws>/.overkill/workflows` or user dir) with step types `prompt, fanout, parallel, judge, shell, if` (`:23`), `{{path}}` templating, and shell inputs passed only as `WF_INPUT_*` env. Builtins: `implement-test-fix`, `review-changed-files`, `propose-and-pick` (`BUILTINS`, `:272`). `validateWorkflow` (`:82`), `WorkflowStore` (`:313`), `WorkflowRunner` (`:386`; `run` `:425`, `execute` `:459`, `exec_*` `:579-712`). Run state is in memory only, and the last 20 runs are kept.
- Spawns: `spawn(step.command, {shell: true})` for shell steps, only with `allowShell` (`:698`), plus `taskkill`. Prompts run through hub sessions.

### desktop/src/triggers.cjs (227 lines)
- Purpose: a webhook trigger server. `POST http://127.0.0.1:<port>/hook/<id>/<token>`, optionally verified with an `X-Hub-Signature-256` HMAC, rate-limited, with a 1 MB cap. Each trigger starts a workflow or sends a prompt to an account's session (`validTarget` `:48`, `Triggers` `:79`, `handle` `:161`). The port defaults to 8790 and falls back to a random port saved in `triggers-port.json` (`main.cjs:565-579`). The server only starts once a trigger exists. Nothing spawned.

### desktop/src/ide-bridge.cjs (562 lines)
- Purpose: a loopback WebSocket for the VS Code-family extension in `ide/vscode`. It writes a lock file `~/.overkill/ide/<pid>.json` (`defaultLockDir`, `:67`). It receives selection, open files, diagnostics and "Ask Overkill" requests, and can open files and show diffs. A minimal RFC 6455 implementation (`Connection` `:106`). `IdeBridge` (`:216`): `start` (`:236`), `openFile` (`:450`), `showDiff` (`:460`), `closeDiffs` (`:484`), `contextBlock` (`:534`). Nothing spawned.

### desktop/src/otel.cjs (287 lines)
- Purpose: OpenTelemetry OTLP/HTTP JSON export of hub turn and tool spans and metrics. Content is excluded unless `includeContent` is set. `validateConfig` (`:24`), `OtelExporter` (`:71`; `attach(hub)` `:99`, `flush` `:224`, `post` with retry `:243`, `stats` `:284`). Nothing spawned (uses fetch).

### desktop/src/security-scan.cjs (148 lines)
- Purpose: runs whichever scanners are installed. gitleaks always runs. semgrep runs only if the workspace has a rules file. `npm audit` and `govulncheck` run only when audits are requested. `scan` (`:81`), `findingsMarkdown` (`:140`), `SECURITY_REVIEW_INSTRUCTIONS` for the optional reviewer pass. Called by `AgentHub.securityScan` (`agent-hub.cjs:1326`).
- Spawns: `gitleaks dir|detect`, `semgrep scan --metrics off`, `npm audit --json`, `govulncheck -format json ./...` (through `cmd.exe /c` on Windows, `:27`).

### desktop/src/snapshots.cjs (131 lines)
- Purpose: per-turn file checkpoints in a private bare Git dir per workspace under `<userData>/snapshots`. The workspace's own `.git` is never touched. `Snapshots` (`:17`): `snapshot` (`:56`), `files` (`:68`), `patch` (`:92`), `revert` (`:101`). This backs rewind, change diffs and undo.
- Spawns: `git --version`, `git init --bare`, and plumbing commands with `GIT_DIR` / `GIT_WORK_TREE`.

### desktop/src/worktrees.cjs (95 lines)
- Purpose: Git worktrees for parallel sessions, under `<userData>/worktrees`. `Worktrees` (`:29`): `create` (`:38`), `status` (`:49`), `commitAll` (`:60`), `merge` (`:66`, refuses a dirty tree and aborts on conflict), `remove` (`:82`). Nothing is ever pushed.
- Spawns: `git rev-parse`, `git worktree add|remove`, `git add/commit`, `git merge`, `git config` (`git()`, `:11`).

### desktop/src/git-panel.cjs (133 lines)
- Purpose: the Source control dialog: status, diff, discard, commit, pull, push, PR. `GitPanel` (`:22`), `createPr` (`:117`).
- Spawns: `git`, and `gh pr create` (`:15`).

### desktop/src/pr-watch.cjs (487 lines)
- Purpose: the PR agent. It polls through `gh` and turns red CI (with focused failing-job logs), new review comments, conflicts and new PRs into prompts for a hub session (`main.cjs:244`). `PrWatcher` (`:140`): `add` (`:179`), `poll` (`:259`), `pollPr` (`:307`), `checksEvent` (`:389`), `reviewEvent` (`:429`), `pollRepo` (`:454`). Errors back off.
- Spawns: `gh pr view|list`, `gh run view [--job N] --log-failed`, `gh api user` (`ghExec`, `:29`).

### desktop/src/scheduler.cjs (117 lines)
- Purpose: scheduled prompts for hub accounts (once, every N minutes, or daily at HH:MM). They only run while the app is open, and a missed slot fires once at the next start. This is different from Go `cron` (Automation dialog) and from webhook triggers. `Scheduler` (`:32`), `nextRun` (`:13`), `fire` (`:88`). Nothing spawned.

### desktop/src/terminal.cjs (100 lines)
- Purpose: the integrated terminal drawer. One shell command per run, through pipes with no PTY, streamed output, stdin, and tree kill. `shellFor` (`:16`), `Terminals` (`:22`).
- Spawns: the platform shell (`:36`) and `taskkill`.

### desktop/src/browser-pane.cjs (165 lines)
- Purpose: a built-in browser (`WebContentsView`) on its own partition, http/https only, with no preload and no permissions. `BrowserPane` (`:31`): `navigate` (`:75`), `go` (`:82`), `check` (`:103`, which loads a URL and collects console errors and failed requests for the dev-server check), `capture` (`:140`), `pruneCaptures` (`:155`). Nothing spawned.

### desktop/src/voice.cjs (252 lines) and desktop/src/voice-sapi.ps1
- Purpose: offline wake word, dictation and read-aloud. On Windows it uses a long-lived PowerShell System.Speech helper speaking NDJSON. On macOS `speak` falls back to `say`, and listening is unsupported off Windows (`:60`). `Voice` (`:42`): `start` (`:60`), `listen` (`:164`), `speak` (`:179`), `voices` (`:217`).
- Spawns: `powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File voice-sapi.ps1` (`:86`), and `say` (`:185`).

### desktop/src/importer.cjs (415 lines)
- Purpose: imports memories, persona, rules and skills from Hermes Agent (`~/.hermes`), OpenClaw (`~/.openclaw`, `.clawdbot`, `.moltbot`), Claude Code (`~/.claude`), Codex (`~/.codex`) and Cursor (`~/.cursor`) into OVERKILL_HOME. Sources are read-only and nothing is overwritten. `scan` (`:285`), `apply` (`:363`). Nothing spawned.

### desktop/src/trajectories.cjs (107 lines)
- Purpose: converts saved Claude/Codex transcripts into OpenAI-chat or ShareGPT JSONL with secret redaction. `redact` (`:23`), `claudeMessages` (`:32`), `codexMessages` (`:67`), `toRecord` (`:91`). Used by `AgentHub.exportTrajectories` (`agent-hub.cjs:1293`). Nothing spawned.

### desktop/src/coordination.cjs (100 lines)
- Purpose: strict input validation for the Go peer-coordination RPCs, plus the operation → Go method map (`methods`, `:99`). `validate` (`:31`), `contractSpec` (`:14`).

### desktop/src/prompts.cjs (62 lines)
- Purpose: the saved prompt library (`/name` in any hub session, `$ARGUMENTS` expansion). `PromptLibrary` (`:19`), `expand` (`:13`), reserved names (`:10`).

### desktop/src/attachments.cjs (38 lines)
- Purpose: saves pasted, dropped or phone images after checking the file signature (PNG/JPEG/GIF/WebP, at most 10 MB) under random names (`saveImage`, `:25`).

### desktop/src/file-search.cjs (65 lines)
- Purpose: the @-mention file list (`git ls-files` or a bounded walk) with a fuzzy score and a 15 s cache (`searchFiles`, `:59`).
- Spawns: `git ls-files -z --cached --others --exclude-standard` (`:16`).

### desktop/src/canvas.cjs (8), canvas-save.cjs (13), canvas-snapshot.cjs (37)
- Purpose: validate canvas requests (`validateCanvas`, `canvas.cjs:2`). `captureCanvasSnapshot` (`canvas-snapshot.cjs:7`) renders a surface in a hidden sandboxed `BrowserWindow` from `canvas-snapshot.html` and captures a PNG. `saveCanvasPNG` writes it atomically (`canvas-save.cjs:5`).
- Problem: `canvas-snapshot.html` is not in the working tree and not tracked by git (`git ls-files desktop/src | grep snapshot` lists only `.cjs/.css/.js`). `allowLocalFiles` realpaths each allow-listed file (`local-files.cjs:8`), so "Save canvas PNG" will most likely throw ENOENT. Not run; verify.

### Small helpers
- `local-files.cjs` (20): `allowLocalFiles`, an exact-file allow-list for `file:` URLs (`:6`).
- `profile.cjs` (15): parses `--overkill-profile=<abs dir>`, or `OVERKILL_DESKTOP_DATA_DIR` in dev builds (`:5`).
- `stop-marker.cjs` (16): `StopMarker` latch file and `haltOwnedWork` (`:3`, `:9`).
- `interaction-input.cjs` (11): validates clarification answers and the no-argument estop (`:2`, `:10`).
- `usage-reconciliation-input.cjs` (19): validates usage reconciliation reads and writes (`:5`).

## 3. IPC table

There are 277 invoke methods exposed by `preload.cjs`, every one with a handler registered in `main.cjs`. **11 are never called** from any renderer file. In addition there are 4 push channels: `desktop:event`, `desktop:hub-event`, `desktop:browser-event` and `desktop:terminal-event`. Nothing is registered that the preload fails to expose. The script's one extra hit, `desktop:usage:`, is the dynamic loop at `main.cjs:812`.

Never called: `overkillTools.list`, `hub.loopState`, `hub.fanOutState`, `hub.bestOfState`, `hub.teams`, `ide.closeDiffs`, `extensions.expandSlash`, `browser.state`, `cli.usage`, `voice.state`, `terminal.output`.

Columns: *API* is the `window.overkill` path. *Handler* is the registration line in `main.cjs`, plus the module method or Go RPC it delegates to. *Called from* lists renderer call sites. The chat modules call through `api.`, and `team.js` uses aliases such as `hub.`, `gitApi.` and `cli.`. Coordination handlers are registered in a loop at `main.cjs:809-811`.

| API | Channel | Handler | What it does | Called from |
|---|---|---|---|---|
| `usageReconciliation` | `desktop:usage:read` | main.cjs:812<br>Go RPC `coordination.reconciliation` | Read committed usage evidence for one coordination message | usage-reconciliation.js:27, usage-reconciliation.js:44 |
| `usageCandidates` | `desktop:usage:candidates` | main.cjs:812<br>Go RPC `coordination.reconciliation.candidates` | Page through reconciliation candidates (25 per page) | usage-reconciliation.js:29, usage-reconciliation.js:44 |
| `reconcileUsage` | `desktop:usage:write` | main.cjs:812<br>Go RPC `coordination.reconcile` | Write an explicit usage/cost reconciliation (attested) | usage-reconciliation.js:42 |
| `canvasState` | `desktop:canvas:state` | main.cjs:813<br>Go RPC `canvas.state` | Read the Go agent's canvas state for a chat | canvas-panel.js:15 |
| `saveCanvasSnapshot` | `desktop:canvas:saveSnapshot` | main.cjs:817<br>Go RPC `canvas.state` + canvas-snapshot.cjs:7 | Render a canvas surface offscreen and save it as PNG (save dialog) | canvas-panel.js:33 |
| `state` | `desktop:state` | main.cjs:741 | Backend readiness, public settings, workspace, stop latch, error | renderer.js:115, renderer.js:210, renderer.js:388 |
| `saveSettings` | `desktop:settings` | main.cjs:742 | Save provider settings (key sealed by OS keychain), restart desktop-server | renderer.js:130 |
| `pickWorkspace` | `desktop:workspace` | main.cjs:761 | Folder picker; checks machine policy; updates extensions + IDE folders | renderer.js:135, team.js:1498 |
| `listSessions` | `desktop:sessions` | main.cjs:772<br>Go RPC `session.list` | List Go agent chats | renderer.js:60 |
| `createSession` | `desktop:create` | main.cjs:773 | Create a Go agent chat in the workspace | renderer.js:139 |
| `messages` | `desktop:messages` | main.cjs:780<br>Go RPC `session.messages` | Load a Go chat's messages | renderer.js:12, renderer.js:91 |
| `flows` | `desktop:flows` | main.cjs:781<br>Go RPC `flow.list` | List the Go agent's flows for a chat | flows.js:15 |
| `evolution` | `desktop:evolution` | main.cjs:782 | Project skills: list/generate/review/apply/rollback drafts | evolution.js:15, evolution.js:24 |
| `send` | `desktop:send` | main.cjs:798 | Stream one Go agent turn (SSE /stream agent.send) to desktop:event | renderer.js:155 |
| `clarifyPoll` | `desktop:clarify:poll` | main.cjs:839<br>Go RPC `clarify.poll` | Poll pending clarification question | clarification.js:13 |
| `answerQuestion` | `desktop:clarify:answer` | main.cjs:840<br>Go RPC `agent.answer` | Answer / cancel a clarification | clarification.js:20 |
| `emergencyStop` | `desktop:estop` | main.cjs:841 | Stop all agents: stop desktop-server + Postgres, write stop latch | renderer.js:388 |
| `stop` | `desktop:stop` | main.cjs:858<br>Go RPC `agent.abort` | Abort the running Go agent turn | renderer.js:145, flows.js:33 |
| `registerAgent` | `desktop:coordination:register` | main.cjs:810<br>Go RPC `coordination.register` | Register this chat as a named coordination peer | renderer.js:346 |
| `peers` | `desktop:coordination:peers` | main.cjs:810<br>Go RPC `coordination.peers` | List coordination peers | renderer.js:324 |
| `correspondence` | `desktop:coordination:messages` | main.cjs:810<br>Go RPC `coordination.messages` | List coordination messages | renderer.js:328 |
| `sendPeer` | `desktop:coordination:send` | main.cjs:810<br>Go RPC `coordination.send` | Send a task/message to a peer (limits, contracts) | renderer.js:369 |
| `cancelPeer` | `desktop:coordination:cancel` | main.cjs:810<br>Go RPC `coordination.cancel` | Cancel a peer task | renderer.js:309 |
| `peerTask` | `desktop:coordination:message` | main.cjs:810<br>Go RPC `coordination.message` | Read one coordination message/task | workspace.js:265 |
| `taskGraph` | `desktop:coordination:graph` | main.cjs:810<br>Go RPC `coordination.graph` | Task dependency graph | workspace.js:280 |
| `reviewRequest` | `desktop:coordination:review` | main.cjs:810<br>Go RPC `coordination.review` | Review/requeue a request with explicit limits | request-review.js:34 |
| `taskUsage` | `desktop:coordination:usage` | main.cjs:810<br>Go RPC `coordination.usage` | Usage for one coordination task | renderer.js:291, workspace.js:280 |
| `escalations` | `desktop:coordination:escalations` | main.cjs:810<br>Go RPC `coordination.escalations` | List escalations | workspace.js:76 |
| `contracts` | `desktop:coordination:contracts` | main.cjs:810<br>Go RPC `coordination.contract` | List interface contracts | workspace.js:127, request-agreements.js:32 |
| `contractReadiness` | `desktop:coordination:readiness` | main.cjs:810<br>Go RPC `coordination.contract` | Readiness of one contract | workspace.js:95 |
| `acknowledgeContract` | `desktop:coordination:acknowledge` | main.cjs:810<br>Go RPC `coordination.contract` | Acknowledge a contract revision | workspace.js:115 |
| `createContract` | `desktop:coordination:createContract` | main.cjs:810<br>Go RPC `coordination.contract` | Create a contract | contract-editor.js:80 |
| `updateContract` | `desktop:coordination:updateContract` | main.cjs:810<br>Go RPC `coordination.contract` | Update a contract | contract-editor.js:80 |
| `verification` | `desktop:coordination:verification` | main.cjs:810<br>Go RPC `tests.results` | Test results (Go `tests.results`) | workspace.js:172 |
| `evaluation` | `desktop:coordination:evaluation` | main.cjs:810<br>Go RPC `self.eval.status` | Self-evaluation status (Go `self.eval.status`) | workspace.js:172 |
| `policy` | `desktop:policy` | main.cjs:650<br>policy.summary (policy.cjs:202) | Machine policy summary (policy.json) | team.js:2025 |
| `copyText` | `desktop:copy` | main.cjs:737 | Write text to clipboard | team.js:1076, team.js:3908 |
| `saveText` | `desktop:saveText` | main.cjs:729 | Save transcript as .md/.txt/.html (save dialog) | team.js:1305, team.js:1311 |
| `zoom` | `desktop:zoom` | main.cjs:715 | Page zoom in/out/reset, persisted in zoom.json | team.js:1586 |
| `readRules` | `desktop:rules:read` | main.cjs:716 | Read workspace CLAUDE.md / AGENTS.md | team.js:1522, team.js:1565 |
| `writeRules` | `desktop:rules:write` | main.cjs:723 | Write workspace CLAUDE.md / AGENTS.md | team.js:1556, team.js:1567 |
| `overkillTools.call` | `desktop:tools:call` | main.cjs:345<br>ToolsClient.call (backend-tools.cjs:67) | Call one allow-listed Overkill tool via `overkill tools-mcp` (25 tools allowed) | team.js:3135 |
| `overkillTools.list` | `desktop:tools:list` | main.cjs:351<br>ToolsClient.tools (backend-tools.cjs:61) | List all tools the tools-mcp server exposes | **never called** |
| `overkillTeam.soulRead` | `desktop:teamx:soulRead` | team-extras.cjs | Read memories/soul.md for the chosen config home (the old `overkillTools.readSoul` duplicate was removed) | team.js |
| `overkillTeam.soulWrite` | `desktop:teamx:soulWrite` | team-extras.cjs | Write soul.md (<64 KB) for the chosen config home (replaces `overkillTools.writeSoul`) | team.js |
| `importer.scan` | `desktop:import:scan` | main.cjs:386<br>importer.scan (importer.cjs:285) | Scan Hermes/OpenClaw/Claude Code/Codex/Cursor for memories, rules, skills | team.js:3736 |
| `importer.apply` | `desktop:import:apply` | main.cjs:387<br>importer.apply (importer.cjs:363) | Copy selected items into OVERKILL_HOME (never overwrites) | team.js:3754 |
| `hub.roles` | `desktop:hub:roles` | main.cjs:140<br>hub.roles (agent-hub.cjs:1075) | Providers, roles, role labels | team.js:87 |
| `hub.accounts` | `desktop:hub:accounts` | main.cjs:140<br>hub.accounts (agent-hub.cjs:1077) | List CLI accounts (isolated CLAUDE_CONFIG_DIR / CODEX_HOME profiles) | team.js:247, team.js:2254 |
| `hub.status` | `desktop:hub:status` | main.cjs:140<br>hub.status (agent-hub.cjs:1081) | Signed-in status of one account (runs the CLI) | team.js:366 |
| `hub.add` | `desktop:hub:add` | main.cjs:141<br>hub.addAccount (agent-hub.cjs:1086) | Add an account (optionally reuse existing ~/.claude or ~/.codex login) | team.js:391 |
| `hub.setRole` | `desktop:hub:setRole` | main.cjs:141<br>hub.setRole (agent-hub.cjs:1091) | Set an account's role | team.js:294 |
| `hub.remove` | `desktop:hub:remove` | main.cjs:141<br>hub.removeAccount (agent-hub.cjs:1092) | Remove an account | team.js:359 |
| `hub.login` | `desktop:hub:login` | main.cjs:142<br>hub.login (agent-hub.cjs:1099) | Start CLI sign-in (`claude auth login` or Codex app-server login) | team.js:440 |
| `hub.loginCode` | `desktop:hub:loginCode` | main.cjs:142<br>hub.submitLoginCode (agent-hub.cjs:1173) | Submit the pasted sign-in code to `claude auth login` | team.js:482 |
| `hub.loginCancel` | `desktop:hub:loginCancel` | main.cjs:142<br>hub.cancelLogin (agent-hub.cjs:1181) | Cancel a sign-in | team.js:461, team.js:472 |
| `hub.openSignIn` | `desktop:hub:openSignIn` | main.cjs:143<br>hub.openSignInPage (agent-hub.cjs:1182) | Open an allow-listed sign-in URL in the OS browser | team.js:468 |
| `hub.logout` | `desktop:hub:logout` | main.cjs:143<br>hub.logout (agent-hub.cjs:1183) | Sign an account out | team.js:380 |
| `hub.sessions` | `desktop:hub:sessions` | main.cjs:144<br>hub.listSessions (agent-hub.cjs:1190) | List live hub sessions | team.js:91, team.js:1057 |
| `hub.start` | `desktop:hub:start` | main.cjs:145<br>hub.startSession (agent-hub.cjs:1198) | Start a Claude Code / Codex session (optional worktree or runtime) | team.js:537, team.js:2417, team.js:2485, team.js:3633 |
| `hub.history` | `desktop:hub:history` | main.cjs:150<br>hub.history (agent-hub.cjs:1420) | Past Claude/Codex conversations for the workspace | team.js:121 |
| `hub.historySearch` | `desktop:hub:historySearch` | main.cjs:193<br>hub.searchHistory (agent-hub.cjs:1456) | Full-text search of Claude Code transcripts | team.js:229 |
| `hub.historyUpdate` | `desktop:hub:historyUpdate` | main.cjs:151<br>hub.updateHistory (agent-hub.cjs:1476) | Rename / archive a history entry | team.js:197, team.js:211 |
| `hub.resume` | `desktop:hub:resume` | main.cjs:152<br>hub.resumeSession (agent-hub.cjs:1520) | Resume a past conversation as a live session | team.js:181 |
| `hub.fork` | `desktop:hub:fork` | main.cjs:153<br>hub.forkSession (agent-hub.cjs:1492) | Fork a live session into a new one | team.js:576 |
| `hub.files` | `desktop:hub:files` | main.cjs:154 | Workspace file search for @-mentions (git ls-files or walk) | team.js:869 |
| `hub.compact` | `desktop:hub:compact` | main.cjs:185<br>hub.compact (agent-hub.cjs:1763) | Compact a session's context | team.js:685, team.js:827, team.js:2672 |
| `hub.usage` | `desktop:hub:usage` | main.cjs:185<br>hub.usageLedger (agent-hub.cjs:2298) | Per-account usage ledger (days) | team.js:2558, team.js:2571 |
| `hub.startLoop` | `desktop:hub:startLoop` | main.cjs:165<br>hub.startLoop (agent-hub.cjs:2529) | Repeat a prompt until a condition / max turns | team.js:1619 |
| `hub.stopLoop` | `desktop:hub:stopLoop` | main.cjs:165<br>hub.stopLoop (agent-hub.cjs:2560) | Stop a loop | team.js:1706 |
| `hub.loopState` | `desktop:hub:loopState` | main.cjs:165<br>hub.loopState (agent-hub.cjs:1779) | Read loop state | **never called** |
| `hub.startGoal` | `desktop:hub:startGoal` | main.cjs:166<br>hub.startGoal (agent-hub.cjs:2421) | Goal mode: a judge (oneShot haiku) checks each answer | team.js:1618 |
| `hub.sessionLimits` | `desktop:hub:sessionLimits` | main.cjs:167<br>hub.sessionLimits (agent-hub.cjs:2390) | Read a session's $/tool-call limits | team.js:1727 |
| `hub.setSessionLimits` | `desktop:hub:setSessionLimits` | main.cjs:167<br>hub.setSessionLimits (agent-hub.cjs:2379) | Set a session's $/tool-call limits | team.js:1741 |
| `hub.answer` | `desktop:hub:answer` | main.cjs:168<br>hub.answer (agent-hub.cjs:1777) | Answer a CLI question (AskUserQuestion / Codex request) | team.js:1658, team.js:1660 |
| `hub.reviewPlan` | `desktop:hub:reviewPlan` | main.cjs:169<br>hub.reviewPlan (agent-hub.cjs:1778) | Approve/reject a Claude Code plan (ExitPlanMode) | team.js:1675 |
| `hub.setAutoResume` | `desktop:hub:setAutoResume` | main.cjs:170<br>hub.setAutoResume (agent-hub.cjs:1885) | Toggle auto-resume after a usage limit resets | team.js:3713 |
| `hub.setSafetyHooks` | `desktop:hub:setSafetyHooks` | main.cjs:170<br>hub.setSafetyHooks (agent-hub.cjs:1538) | Toggle `overkill hook` pre/post tool safety hooks | team.js:1503 |
| `hub.cancelResume` | `desktop:hub:cancelResume` | main.cjs:170<br>hub.cancelResume (agent-hub.cjs:1920) | Cancel a pending auto-resume | team.js:1692 |
| `hub.startFanOut` | `desktop:hub:startFanOut` | main.cjs:171<br>hub.startFanOut (agent-hub.cjs:1936) | Run one prompt over a list of items across accounts | team.js:2384 |
| `hub.fanOutState` | `desktop:hub:fanOutState` | main.cjs:183<br>hub.fanOutState (agent-hub.cjs:1967) | Read fan-out state | **never called** |
| `hub.exportTrajectories` | `desktop:hub:exportTrajectories` | main.cjs:172 | Export conversations as JSONL (OpenAI/ShareGPT, secrets redacted) | team.js:2703 |
| `hub.securityScan` | `desktop:hub:securityScan` | main.cjs:180<br>hub.securityScan (agent-hub.cjs:1326) | gitleaks / semgrep / npm audit / govulncheck, optional red-team review | team.js:2198 |
| `hub.plugins` | `desktop:hub:plugins` | main.cjs:181<br>hub.plugins (agent-hub.cjs:1365) | List Claude Code plugins/marketplaces for an account (`claude plugin ...`) | team.js:2249 |
| `hub.pluginAction` | `desktop:hub:pluginAction` | main.cjs:182<br>hub.pluginAction (agent-hub.cjs:1379) | Install/remove/enable/marketplace actions via `claude plugin` | team.js:2219, team.js:2223 |
| `hub.stopFanOut` | `desktop:hub:stopFanOut` | main.cjs:183<br>hub.stopFanOut (agent-hub.cjs:2005) | Stop a fan-out | team.js:2377 |
| `hub.fanOutMarkdown` | `desktop:hub:fanOutMarkdown` | main.cjs:183<br>hub.fanOutMarkdown (agent-hub.cjs:2021) | Fan-out results as Markdown | team.js:2379 |
| `hub.startBestOf` | `desktop:hub:startBestOf` | main.cjs:184<br>hub.startBestOf (agent-hub.cjs:2462) | Same prompt on several accounts in worktrees | team.js:1791 |
| `hub.bestOfState` | `desktop:hub:bestOfState` | main.cjs:184<br>hub.bestOfState (agent-hub.cjs:2492) | Read best-of state | **never called** |
| `hub.pickBestOf` | `desktop:hub:pickBestOf` | main.cjs:184<br>hub.pickBestOf (agent-hub.cjs:2502) | Keep one best-of entry (merge its worktree) | team.js:1761 |
| `hub.discardBestOf` | `desktop:hub:discardBestOf` | main.cjs:184<br>hub.discardBestOf (agent-hub.cjs:2517) | Discard a best-of run | team.js:1786 |
| `hub.policies` | `desktop:hub:policies` | main.cjs:158<br>hub.policies (agent-hub.cjs:2040) | Per-account caps, failover, default modes, auto-resume (policies.json) | team.js:1872, team.js:2566, team.js:2570 |
| `hub.setPolicy` | `desktop:hub:setPolicy` | main.cjs:158<br>hub.setPolicy (agent-hub.cjs:2050) | Set daily $ cap / failover for an account | team.js:2574 |
| `hub.setDefaultModes` | `desktop:hub:setDefaultModes` | main.cjs:160<br>hub.setDefaultModes (agent-hub.cjs:2072) | Default permission modes for new Claude/Codex sessions | team.js:1885, team.js:2743 |
| `hub.modeChoices` | `desktop:hub:modeChoices` | main.cjs:160<br>hub.modeChoices (agent-hub.cjs:1076) | Available Claude/Codex permission modes | team.js:1871 |
| `hub.toggles` | `desktop:hub:toggles` | main.cjs:159<br>hub.toggles (agent-hub.cjs:1540) | autoReview / autoSkills / safetyHooks state | team.js:1508 |
| `hub.startTeam` | `desktop:hub:startTeam` | main.cjs:161<br>hub.startTeam (team-orchestrator.cjs:117) | Orchestrated team: lead session + `overkill mcp-bridge` team tools | team.js:1841 |
| `hub.stopTeam` | `desktop:hub:stopTeam` | main.cjs:162<br>hub.stopTeam (team-orchestrator.cjs:151) | Stop a team (optionally close workers) | team.js:1858 |
| `hub.teams` | `desktop:hub:teams` | main.cjs:162<br>hub.teams (team-orchestrator.cjs:115) | List teams | **never called** |
| `hub.startDebate` | `desktop:hub:startDebate` | main.cjs:164<br>hub.startDebate (agent-hub.cjs:2164) | Two sessions debate a topic for N rounds | team.js:3106 |
| `hub.stopDebate` | `desktop:hub:stopDebate` | main.cjs:164<br>hub.stopDebate (agent-hub.cjs:2242) | Stop a debate | team.js:3103 |
| `hub.startRoom` | `desktop:hub:startRoom` | main.cjs:163<br>hub.startRoom (agent-hub.cjs:2184) | Group chat of bots/accounts with @mentions | team.js:3080 |
| `hub.roomSay` | `desktop:hub:roomSay` | main.cjs:163<br>hub.roomSay (agent-hub.cjs:2209) | Post into a group chat | team.js:3085 |
| `hub.stopRoom` | `desktop:hub:stopRoom` | main.cjs:163<br>hub.stopRoom (agent-hub.cjs:2226) | End a group chat | team.js:3076 |
| `hub.bots` | `desktop:hub:bots` | main.cjs:156<br>hub.bots (agent-hub.cjs:1814) | List bots (named persona on an account) | team.js:3680 |
| `hub.saveBot` | `desktop:hub:saveBot` | main.cjs:156<br>hub.saveBot (agent-hub.cjs:1816) | Create/update a bot | team.js:3691 |
| `hub.removeBot` | `desktop:hub:removeBot` | main.cjs:156<br>hub.removeBot (agent-hub.cjs:1833) | Delete a bot | team.js:3674 |
| `hub.startBot` | `desktop:hub:startBot` | main.cjs:156<br>hub.startBot (agent-hub.cjs:1839) | Start a session as a bot | team.js:3672 |
| `hub.runtimes` | `desktop:hub:runtimes` | main.cjs:146<br>hub.runtimes (agent-hub.cjs:1785) | List SSH / docker-exec / docker-run runtimes | team.js:3642 |
| `hub.saveRuntime` | `desktop:hub:saveRuntime` | main.cjs:146<br>hub.saveRuntime (agent-hub.cjs:1787) | Save a runtime | team.js:3653 |
| `hub.removeRuntime` | `desktop:hub:removeRuntime` | main.cjs:146<br>hub.removeRuntime (agent-hub.cjs:1795) | Remove a runtime | team.js:3636 |
| `hub.testRuntime` | `desktop:hub:testRuntime` | main.cjs:146<br>hub.testRuntime (agent-hub.cjs:1801) | Test a runtime by launching the CLI there | team.js:3628 |
| `hub.draftSkill` | `desktop:hub:draftSkill` | main.cjs:157<br>hub.draftSkill (agent-hub.cjs:1843) | Draft a SKILL.md from a session (oneShot) | team.js:3705 |
| `hub.saveSkill` | `desktop:hub:saveSkill` | main.cjs:157<br>hub.saveSkill (agent-hub.cjs:1855) | Save a skill (project or user scope) | team.js:3717, team.js:3720 |
| `hub.setAutoSkills` | `desktop:hub:setAutoSkills` | main.cjs:157<br>hub.setAutoSkills (agent-hub.cjs:1881) | Toggle 'suggest a skill after 8+ tool calls' | team.js:3714 |
| `hub.rewindPreview` | `desktop:hub:rewindPreview` | main.cjs:155<br>hub.previewRewind (agent-hub.cjs:1690) | Preview restoring files to a checkpoint | team.js:2527 |
| `hub.rewind` | `desktop:hub:rewind` | main.cjs:155<br>hub.rewindFiles (agent-hub.cjs:1696) | Restore files to a checkpoint (snapshots.cjs) | team.js:2534, team.js:2539 |
| `hub.changeDiff` | `desktop:hub:changeDiff` | main.cjs:186<br>hub.changeDiff (agent-hub.cjs:1725) | Diff of a turn's file change | team.js:1157 |
| `hub.undoChanges` | `desktop:hub:undoChanges` | main.cjs:192<br>hub.undoChanges (agent-hub.cjs:1740) | Undo a turn's changes (all or one path) | team.js:1166, team.js:1170, team.js:1184, team.js:1188 |
| `hub.saveImage` | `desktop:hub:saveImage` | main.cjs:187 | Save a pasted image to attachments (signature-checked) | team.js:733 |
| `hub.worktreeStatus` | `desktop:hub:worktreeStatus` | main.cjs:147<br>hub.worktreeStatus (agent-hub.cjs:2307) | Worktree status for a session | team.js:3888, team.js:3921 |
| `hub.worktreeMerge` | `desktop:hub:worktreeMerge` | main.cjs:147<br>hub.mergeWorktree (agent-hub.cjs:2308) | Merge a session's worktree branch back | team.js:3914 |
| `hub.worktreeRemove` | `desktop:hub:worktreeRemove` | main.cjs:148<br>hub.removeWorktree (agent-hub.cjs:2315) | Remove a session's worktree | team.js:3927 |
| `hub.reveal` | `desktop:hub:reveal` | main.cjs:149<br>hub.session (agent-hub.cjs:1191) | Open the session folder in the OS file manager | team.js:3907 |
| `hub.send` | `desktop:hub:send` | main.cjs:194<br>hub.send (agent-hub.cjs:1607) | Send a message (queued or steered while busy) | team.js:674, team.js:2208, team.js:2490 |
| `hub.unqueue` | `desktop:hub:unqueue` | main.cjs:194<br>hub.unqueue (agent-hub.cjs:1637) | Remove or steer a queued message | team.js:939, team.js:943 |
| `hub.interrupt` | `desktop:hub:interrupt` | main.cjs:194<br>hub.interrupt (agent-hub.cjs:1760) | Interrupt the running turn | team.js:585, team.js:2674 |
| `hub.options` | `desktop:hub:options` | main.cjs:194<br>hub.sessionOptions (agent-hub.cjs:1761) | Session model/mode/effort choices | team.js:550 |
| `hub.configure` | `desktop:hub:configure` | main.cjs:194<br>hub.configure (agent-hub.cjs:1769) | Change model/mode/effort live | team.js:807 |
| `hub.decide` | `desktop:hub:decide` | main.cjs:194<br>hub.decide (agent-hub.cjs:1776) | Allow/deny a tool approval (optionally always) | team.js:1428 |
| `hub.removeRule` | `desktop:hub:removeRule` | main.cjs:194<br>hub.removeRule (agent-hub.cjs:1780) | Remove an 'always allow' rule | team.js:2509 |
| `hub.close` | `desktop:hub:close` | main.cjs:194<br>hub.closeSession (agent-hub.cjs:2327) | Close a session | team.js:587 |
| `hub.review` | `desktop:hub:review` | main.cjs:195<br>hub.review (agent-hub.cjs:2343) | Ask a Codex reviewer to check / red-team | team.js:1055 |
| `hub.findings` | `desktop:hub:findings` | main.cjs:195<br>hub.sendFindings (agent-hub.cjs:2370) | Send reviewer findings back to the lead | team.js:572 |
| `hub.autoReview` | `desktop:hub:autoReview` | main.cjs:195<br>hub.setAutoReview (agent-hub.cjs:2340) | Toggle automatic Codex review after lead turns | team.js:1499 |
| `hub.workspace` | `desktop:hub:workspace` | main.cjs:196 | Current workspace path | team.js:75 |
| `ide.clients` | `desktop:ide:clients` | main.cjs:608<br>ideBridge.clients (ide-bridge.cjs:433) | Connected VS Code-family clients | team.js:1991 |
| `ide.context` | `desktop:ide:context` | main.cjs:609<br>ideBridge.contextBlock (ide-bridge.cjs:534) | Selection/open files/diagnostics block from the IDE | team.js:1995 |
| `ide.openFile` | `desktop:ide:openFile` | main.cjs:610<br>ideBridge.openFile (ide-bridge.cjs:450) | Open a file (and line) in the IDE | team.js:1141 |
| `ide.review` | `desktop:ide:review` | main.cjs:613 | Show a turn's change in the IDE diff view; accept/edit | team.js:1137 |
| `ide.closeDiffs` | `desktop:ide:closeDiffs` | main.cjs:620<br>ideBridge.closeDiffs (ide-bridge.cjs:484) | Close all diff tabs opened in the IDE | **never called** |
| `workflows.list` | `desktop:workflows:list` | main.cjs:582<br>workflowStore.list (workflows.cjs:351) | List workflows (builtin, project, user) | team.js:1898 |
| `workflows.get` | `desktop:workflows:get` | main.cjs:583<br>workflowStore.get (workflows.cjs:352) | Read one workflow | team.js:1902 |
| `workflows.save` | `desktop:workflows:save` | main.cjs:584<br>workflowStore.save (workflows.cjs:359) | Save a workflow (project or user) | team.js:1947 |
| `workflows.remove` | `desktop:workflows:remove` | main.cjs:585<br>workflowStore.remove (workflows.cjs:368) | Delete a workflow | team.js:1907 |
| `workflows.run` | `desktop:workflows:run` | main.cjs:586 | Run a workflow (shell steps need allowShell) | team.js:1928 |
| `workflows.stop` | `desktop:workflows:stop` | main.cjs:587<br>workflowRunner.stop (workflows.cjs:487) | Stop a workflow run | team.js:1940 |
| `workflows.runs` | `desktop:workflows:runs` | main.cjs:588<br>workflowRunner.list (workflows.cjs:420) | List workflow runs (in memory, last 20) | team.js:1983 |
| `triggers.list` | `desktop:triggers:list` | main.cjs:592<br>triggers.list (triggers.cjs:107) | List webhook triggers + port | team.js:1951 |
| `triggers.add` | `desktop:triggers:add` | main.cjs:593<br>triggers.add (triggers.cjs:111) | Add a trigger (starts the loopback server) | team.js:1966 |
| `triggers.update` | `desktop:triggers:update` | main.cjs:594<br>triggers.update (triggers.cjs:118) | Edit/enable a trigger | team.js:1954 |
| `triggers.remove` | `desktop:triggers:remove` | main.cjs:595<br>triggers.remove (triggers.cjs:129) | Delete a trigger | team.js:1956 |
| `triggers.rotate` | `desktop:triggers:rotate` | main.cjs:596<br>triggers.rotateToken (triggers.cjs:130) | Rotate a trigger's URL token | team.js:1955 |
| `extensions.status` | `desktop:ext:status` | main.cjs:634<br>extensions.status (extensions.cjs:267) | Desktop extensions, trust, sandbox state | team.js:2024, team.js:2079 |
| `extensions.reload` | `desktop:ext:reload` | main.cjs:635<br>extensions.load (extensions.cjs:215) | Rescan extension folders | team.js:2076 |
| `extensions.enable` | `desktop:ext:enable` | main.cjs:636<br>extensions.enable (extensions.cjs:270) | Enable an extension | team.js:2032 |
| `extensions.disable` | `desktop:ext:disable` | main.cjs:637<br>extensions.disable (extensions.cjs:271) | Disable an extension | team.js:2032 |
| `extensions.trustWorkspace` | `desktop:ext:trustWorkspace` | main.cjs:638<br>extensions.trustWorkspace (extensions.cjs:284) | Trust workspace .overkill/extensions | team.js:2081 |
| `extensions.untrustWorkspace` | `desktop:ext:untrustWorkspace` | main.cjs:639<br>extensions.untrustWorkspace (extensions.cjs:292) | Untrust workspace extensions | team.js:2080 |
| `extensions.commands` | `desktop:ext:commands` | main.cjs:640<br>extensions.commands (extensions.cjs:507) | Extension commands | team.js:2035 |
| `extensions.run` | `desktop:ext:run` | main.cjs:641<br>extensions.runCommand (extensions.cjs:513) | Run an extension command | team.js:2037 |
| `extensions.slash` | `desktop:ext:slash` | main.cjs:642<br>extensions.slashCommands (extensions.cjs:531) | Extension slash commands (for composer) | team.js:817 |
| `extensions.runSlash` | `desktop:ext:runSlash` | main.cjs:643<br>extensions.runSlash (extensions.cjs:541) | Run an extension slash command | team.js:658 |
| `extensions.expandSlash` | `desktop:ext:expandSlash` | main.cjs:644<br>extensions.expandSlash (extensions.cjs:535) | Expand a slash template without sending | **never called** |
| `extensions.panels` | `desktop:ext:panels` | main.cjs:645<br>extensions.panels (extensions.cjs:546) | Extension panels (overkill-ext:// iframes) | team.js:2040 |
| `extensions.panelMessage` | `desktop:ext:panelMessage` | main.cjs:646<br>extensions.handlePanelMessage (extensions.cjs:551) | Message from a panel iframe to its extension | team.js:2056 |
| `extensions.openFolder` | `desktop:ext:openFolder` | main.cjs:647 | Open the user extensions folder | team.js:2077 |
| `telemetry.get` | `desktop:telemetry:get` | main.cjs:666<br>policy.disabled (policy.cjs:169) | OTLP export settings (header names only) | team.js:2088 |
| `telemetry.save` | `desktop:telemetry:save` | main.cjs:667 | Save OTLP endpoint/headers (sealed), restart exporter | team.js:2108 |
| `telemetry.stats` | `desktop:telemetry:stats` | main.cjs:685<br>otel.stats (otel.cjs:284) | Exporter queue/counters/last error | team.js:2094 |
| `remoteRuns.list` | `desktop:remoteruns:list` | main.cjs:515<br>remoteRuns.list (remote-runs.cjs:465) | List remote runs | team.js:2136, team.js:2150 |
| `remoteRuns.targets` | `desktop:remoteruns:targets` | main.cjs:516 | SSH runtimes + Daytona/E2B sandboxes | team.js:2138 |
| `remoteRuns.saveTarget` | `desktop:remoteruns:saveTarget` | main.cjs:520 | Save a cloud sandbox target (API key sealed) | team.js:2170 |
| `remoteRuns.removeTarget` | `desktop:remoteruns:removeTarget` | main.cjs:532 | Remove a cloud target | team.js:2143 |
| `remoteRuns.start` | `desktop:remoteruns:start` | main.cjs:537<br>remoteRuns.start (remote-runs.cjs:523) | Start a detached headless CLI run remotely | team.js:2162 |
| `remoteRuns.continue` | `desktop:remoteruns:continue` | main.cjs:538<br>remoteRuns.continue (remote-runs.cjs:574) | Send a follow-up (resume) to a remote run | team.js:2124 |
| `remoteRuns.stop` | `desktop:remoteruns:stop` | main.cjs:539<br>remoteRuns.stop (remote-runs.cjs:585) | Stop a remote run | team.js:2123 |
| `remoteRuns.remove` | `desktop:remoteruns:remove` | main.cjs:540<br>remoteRuns.remove (remote-runs.cjs:603) | Remove a remote run (and sandbox) | team.js:2131 |
| `remoteRuns.history` | `desktop:remoteruns:history` | main.cjs:541<br>remoteRuns.history (remote-runs.cjs:621) | Events of a remote run | team.js:2126 |
| `devCheck.get` | `desktop:devcheck:get` | main.cjs:298 | Dev-server check config for the workspace | team.js:2278 |
| `devCheck.set` | `desktop:devcheck:set` | main.cjs:299 | Set dev-server URL and auto mode | team.js:2287 |
| `devCheck.run` | `desktop:devcheck:run` | main.cjs:308 | Load the URL in the browser pane, collect console/network errors | team.js:2291 |
| `prWatch.list` | `desktop:prwatch:list` | main.cjs:265<br>prWatcher.list (pr-watch.cjs:176) | List PR / repo watches | team.js:2313, team.js:2314, team.js:2315, team.js:2325, team.js:2343 |
| `prWatch.add` | `desktop:prwatch:add` | main.cjs:266<br>prWatcher.add (pr-watch.cjs:179) | Watch a PR or a repo (via `gh`) | team.js:2341 |
| `prWatch.update` | `desktop:prwatch:update` | main.cjs:267<br>prWatcher.update (pr-watch.cjs:211) | Enable/disable, allowPush, account | team.js:2314 |
| `prWatch.remove` | `desktop:prwatch:remove` | main.cjs:268<br>prWatcher.remove (pr-watch.cjs:228) | Remove a watch | team.js:2315 |
| `prWatch.poll` | `desktop:prwatch:poll` | main.cjs:269<br>prWatcher.pollNow (pr-watch.cjs:231) | Poll a watch now | team.js:2313 |
| `browser.bounds` | `desktop:browser:bounds` | main.cjs:200<br>pane().setBounds (browser-pane.cjs:64) | Position the WebContentsView browser pane | team.js:4104 |
| `browser.navigate` | `desktop:browser:navigate` | main.cjs:200<br>pane().navigate (browser-pane.cjs:75) | Navigate the pane (http/https only) | team.js:4139, team.js:4145 |
| `browser.go` | `desktop:browser:go` | main.cjs:201<br>pane().go (browser-pane.cjs:82) | Back/forward/reload/stop | team.js:4149, team.js:4150, team.js:4151 |
| `browser.close` | `desktop:browser:close` | main.cjs:201<br>pane().close (browser-pane.cjs:91) | Hide/destroy the pane | team.js:4142 |
| `browser.capture` | `desktop:browser:capture` | main.cjs:201<br>pane().capture (browser-pane.cjs:140) | Screenshot the pane into attachments | team.js:4156 |
| `browser.state` | `desktop:browser:state` | main.cjs:201<br>pane().state (browser-pane.cjs:59) | Pane URL/title/loading state | **never called** |
| `prompts.list` | `desktop:prompts:list` | main.cjs:702<br>prompts.list (prompts.cjs:33) | Saved prompts (/name) | team.js:2603 |
| `prompts.save` | `desktop:prompts:save` | main.cjs:703<br>prompts.save (prompts.cjs:34) | Save a prompt | team.js:2649 |
| `prompts.remove` | `desktop:prompts:remove` | main.cjs:704<br>prompts.remove (prompts.cjs:52) | Delete a prompt | team.js:2623 |
| `git.status` | `desktop:git:status` | main.cjs:315<br>gitPanel.status (git-panel.cjs:29) | git status of workspace or session worktree | team.js:2872 |
| `git.diff` | `desktop:git:diff` | main.cjs:316<br>gitPanel.diff (git-panel.cjs:54) | Diff (whole or one file) | team.js:2914 |
| `git.discard` | `desktop:git:discard` | main.cjs:317<br>gitPanel.discard (git-panel.cjs:70) | Discard a file's changes | team.js:2903 |
| `git.commit` | `desktop:git:commit` | main.cjs:318<br>gitPanel.commit (git-panel.cjs:84) | Commit | team.js:2941 |
| `git.pull` | `desktop:git:pull` | main.cjs:319<br>gitPanel.pull (git-panel.cjs:98) | Pull | team.js:2946 |
| `git.push` | `desktop:git:push` | main.cjs:320<br>gitPanel.push (git-panel.cjs:104) | Push | team.js:2948 |
| `git.pr` | `desktop:git:pr` | main.cjs:321<br>gitPanel.createPr (git-panel.cjs:117) | Create a PR with `gh pr create` | team.js:2964 |
| `git.draftMessage` | `desktop:git:draftMessage` | main.cjs:322 | Draft a commit message with `claude -p` (haiku) | team.js:2934 |
| `cli.repomap` | `desktop:cli:repomap` | main.cjs:399<br>`overkill repomap --tokens 2048 workspace` | Ranked repo map (2048 tokens) | team.js:2717 |
| `cli.extensions` | `desktop:cli:extensions` | main.cjs:400<br>`overkill extensions --json` | List Overkill (Go) extensions | team.js:3381 |
| `cli.toggleExtension` | `desktop:cli:toggleExtension` | main.cjs:401<br>`overkill extensions input?.enabled ? enable : disable word(input?.kind kind /^[a-z` | Enable/disable a Go extension | team.js:3377 |
| `cli.doctor` | `desktop:cli:doctor` | main.cjs:402<br>`overkill doctor --json` | Health check | team.js:3406 |
| `cli.skillSearch` | `desktop:cli:skillSearch` | main.cjs:403<br>`overkill skill search word(query search /^[^\x00-\x1f-` | Search the skill store | team.js:3387 |
| `cli.skillInstall` | `desktop:cli:skillInstall` | main.cjs:404<br>`overkill skill install <arg>` | Install a skill | team.js:3390 |
| `cli.skillList` | `desktop:cli:skillList` | main.cjs:405<br>`overkill skill list` | List installed skills | team.js:3392 |
| `cli.pluginList` | `desktop:cli:pluginList` | main.cjs:406<br>`overkill plugin list` | List Overkill plugins | team.js:3402 |
| `cli.pluginInstall` | `desktop:cli:pluginInstall` | main.cjs:407<br>`overkill plugin install u` | Install a plugin from an https git URL | team.js:3398 |
| `cli.pluginRemove` | `desktop:cli:pluginRemove` | main.cjs:408<br>`overkill plugin remove <arg>` | Remove a plugin | team.js:3400 |
| `cli.pluginDoctor` | `desktop:cli:pluginDoctor` | main.cjs:409<br>`overkill plugin doctor <arg>` | Check a plugin | team.js:3400 |
| `cli.updateCheck` | `desktop:cli:updateCheck` | main.cjs:410<br>`overkill update --check` | Check for an Overkill update | team.js:3439 |
| `cli.modulesCheck` | `desktop:cli:modulesCheck` | main.cjs:411<br>`overkill modules check` | Check modules | team.js:3439 |
| `cli.usage` | `desktop:cli:usage` | main.cjs:477<br>`overkill usage --json --days <n>` | Go agent usage/cost (`overkill usage --json`) | **never called** |
| `overkillTeam.features` | `desktop:teamx:features` | team-extras.cjs | Feature flags from features.toml (built-ins incl. blast_radius); replaces `cli.features` | team.js |
| `overkillTeam.setFeature` | `desktop:teamx:setFeature` | team-extras.cjs | Write a feature flag to features.toml; replaces `cli.setFeature` | team.js |
| `overkillTeam.configShow` | `desktop:teamx:configShow` | team-extras.cjs<br>`overkill config show` | Show Overkill config; replaces `cli.configShow` | team.js |
| `overkillTeam.configSet` | `desktop:teamx:configSet` | team-extras.cjs | Set one config key; replaces `cli.configSet` | team.js |
| `cli.cronList` | `desktop:cli:cronList` | main.cjs:413<br>`overkill cron list --json` | List cron jobs (needs database) | team.js:3296 |
| `cli.cronAdd` | `desktop:cli:cronAdd` | main.cjs:414 | Add a cron job | team.js:3305 |
| `cli.cronAction` | `desktop:cli:cronAction` | main.cjs:425 | Pause/resume/remove a cron job | team.js:3300, team.js:3302 |
| `cli.cronRuns` | `desktop:cli:cronRuns` | main.cjs:431<br>`overkill cron runs word(id job id /^[A-Za-z0-9-` | Last 20 runs of a cron job | team.js:3301 |
| `cli.syncStatus` | `desktop:cli:syncStatus` | main.cjs:467<br>`overkill sync status` | Sync status | team.js:3432 |
| `cli.syncPush` | `desktop:cli:syncPush` | main.cjs:468<br>`overkill sync push` | Sync push | team.js:3432 |
| `cli.syncPull` | `desktop:cli:syncPull` | main.cjs:469<br>`overkill sync pull` | Sync pull | team.js:3432 |
| `cli.journalSessions` | `desktop:cli:journalSessions` | main.cjs:433 | Flight-recorder sessions (reads journal/raw/*.jsonl directly) | team.js:3195 |
| `cli.journalReplay` | `desktop:cli:journalReplay` | main.cjs:449<br>`overkill journal replay <arg> --snapshot --speed 0` | Replay a journal session | team.js:3199 |
| `cli.journalNarrate` | `desktop:cli:journalNarrate` | main.cjs:450<br>`overkill journal narrate <arg>` | Narrate a journal session | team.js:3201 |
| `cli.monitorScan` | `desktop:cli:monitorScan` | main.cjs:451 | Monitor scan of a session or the day | team.js:3200, team.js:3204 |
| `remote.state` | `desktop:remote:state` | main.cjs:486<br>remote.state (remote.cjs:323) | Phone remote server state | team.js:3469, team.js:3510 |
| `remote.start` | `desktop:remote:start` | main.cjs:487<br>remote.start (remote.cjs:332) | Start the phone remote server (loopback or LAN) | team.js:3496 |
| `remote.stop` | `desktop:remote:stop` | main.cjs:488<br>remote.stop (remote.cjs:348) | Stop it | team.js:3496 |
| `remote.links` | `desktop:remote:links` | main.cjs:489<br>remote.pairingUrls (remote.cjs:282) | Pairing URLs (token in fragment) | team.js:3476 |
| `remote.rotate` | `desktop:remote:rotate` | main.cjs:490<br>remote.rotateToken (remote.cjs:273) | Rotate token, revoke all devices | team.js:3501 |
| `remote.revoke` | `desktop:remote:revoke` | main.cjs:491<br>remote.revokeDevice (remote.cjs:281) | Revoke one device | team.js:3482 |
| `remote.push` | `desktop:remote:push` | main.cjs:492<br>remote.pushSettings (remote.cjs:163) | ntfy push settings | team.js:3488 |
| `remote.setPush` | `desktop:remote:setPush` | main.cjs:493<br>remote.setPush (remote.cjs:148) | Save ntfy topic/server | team.js:3505 |
| `remote.testPush` | `desktop:remote:testPush` | main.cjs:494<br>remote.testPush (remote.cjs:164) | Send a test push | team.js:3508 |
| `voice.state` | `desktop:voice:state` | main.cjs:692<br>voice.state (voice.cjs:58) | Voice helper state | **never called** |
| `voice.start` | `desktop:voice:start` | main.cjs:693<br>voice.start (voice.cjs:60) | Start the PowerShell SAPI helper | team.js:3531, team.js:3581, team.js:3599 |
| `voice.listen` | `desktop:voice:listen` | main.cjs:694<br>voice.listen (voice.cjs:164) | Wake-word or dictation | team.js:3518, team.js:3530, team.js:3534, team.js:3562, team.js:3600 |
| `voice.stop` | `desktop:voice:stop` | main.cjs:695<br>voice.stop (voice.cjs:174) | Stop listening | team.js:3530, team.js:3545, team.js:3572, team.js:3597 |
| `voice.speak` | `desktop:voice:speak` | main.cjs:696<br>voice.speak (voice.cjs:179) | Speak text (SAPI or macOS say) | team.js:3572 |
| `voice.stopSpeaking` | `desktop:voice:stopSpeaking` | main.cjs:697<br>voice.stopSpeaking (voice.cjs:206) | Stop speaking | team.js:3532 |
| `voice.voices` | `desktop:voice:voices` | main.cjs:698<br>voice.voices (voice.cjs:217) | Installed voices | team.js:3582 |
| `database.state` | `desktop:db:state` | main.cjs:360<br>database.state (database.cjs:34) | Docker Postgres state | team.js:3256 |
| `database.start` | `desktop:db:start` | main.cjs:361<br>database.start (database.cjs:45) | Start overkill-postgres (postgres:16, loopback) | team.js:3264 |
| `database.stop` | `desktop:db:stop` | main.cjs:362<br>daemon.stop (daemon.cjs:27) | Stop daemon then the container | team.js:3265 |
| `database.pull` | `desktop:db:pull` | main.cjs:363<br>database.pull (database.cjs:80) | docker pull postgres:16 | team.js:3263 |
| `database.useExternal` | `desktop:db:useExternal` | main.cjs:364<br>database.useExternal (database.cjs:85) | Use an external DATABASE_URL | team.js:3268 |
| `database.forget` | `desktop:db:forget` | main.cjs:365<br>database.forget (database.cjs:92) | Forget the database | team.js:3262 |
| `daemon.state` | `desktop:daemon:state` | main.cjs:368<br>daemon.state (daemon.cjs:12) | Automation daemon state + log | team.js:3256, team.js:3320 |
| `daemon.start` | `desktop:daemon:start` | main.cjs:368<br>daemon.start (daemon.cjs:14) | `overkill daemon start` (needs DATABASE_URL) | team.js:3270 |
| `daemon.stop` | `desktop:daemon:stop` | main.cjs:368<br>daemon.stop (daemon.cjs:27) | `overkill daemon stop`, then kill | team.js:3270 |
| `gateways.channels` | `desktop:gateway:channels` | main.cjs:332<br>gateways.channels (gateways.cjs:157) | Channel specs (17 channels) | team.js:3841 |
| `gateways.state` | `desktop:gateway:state` | main.cjs:333<br>gateways.state (gateways.cjs:187) | Gateway config/running/log | team.js:3842, team.js:3880, team.js:3882 |
| `gateways.save` | `desktop:gateway:save` | main.cjs:334<br>gateways.save (gateways.cjs:199) | Save account/workspace/channel secrets (sealed) | team.js:3859, team.js:3871 |
| `gateways.start` | `desktop:gateway:start` | main.cjs:335<br>gateways.start (gateways.cjs:317) | `overkill gateway --relay <url>` | team.js:3871 |
| `gateways.stop` | `desktop:gateway:stop` | main.cjs:336<br>gateways.stop (gateways.cjs:345) | Stop the gateway process | team.js:3870 |
| `gateways.pairing` | `desktop:gateway:pairing` | main.cjs:337<br>gateways.pairing (gateways.cjs:368) | `overkill pairing list --json` | team.js:3828 |
| `gateways.approve` | `desktop:gateway:approve` | main.cjs:338<br>gateways.approve (gateways.cjs:370) | `overkill pairing approve <channel> <code>` | team.js:3831, team.js:3864 |
| `gateways.deny` | `desktop:gateway:deny` | main.cjs:339<br>gateways.deny (gateways.cjs:376) | `overkill pairing deny <channel> <id>` | team.js:3833 |
| `schedules.list` | `desktop:schedule:list` | main.cjs:233<br>scheduler.list (scheduler.cjs:50) | Scheduled prompts | team.js:2986, team.js:3018, team.js:3037 |
| `schedules.add` | `desktop:schedule:add` | main.cjs:234<br>scheduler.add (scheduler.cjs:52) | Add (once / every N min / daily) | team.js:3030 |
| `schedules.remove` | `desktop:schedule:remove` | main.cjs:235<br>scheduler.remove (scheduler.cjs:78) | Delete | team.js:2990 |
| `schedules.enable` | `desktop:schedule:enable` | main.cjs:236<br>scheduler.setEnabled (scheduler.cjs:79) | Enable/disable | team.js:2986 |
| `schedules.run` | `desktop:schedule:run` | main.cjs:237<br>scheduler.runNow (scheduler.cjs:87) | Run now | team.js:2987 |
| `terminal.run` | `desktop:terminal:run` | main.cjs:208<br>terminals.run (terminal.cjs:27) | Run one shell command (pipes, no PTY) | team.js:4063 |
| `terminal.list` | `desktop:terminal:list` | main.cjs:208<br>terminals.list (terminal.cjs:63) | List terminal runs | team.js:4089 |
| `terminal.output` | `desktop:terminal:output` | main.cjs:209<br>terminals.output (terminal.cjs:64) | Full output of a run | **never called** |
| `terminal.input` | `desktop:terminal:input` | main.cjs:209<br>terminals.input (terminal.cjs:65) | Write stdin to a run | team.js:4059 |
| `terminal.kill` | `desktop:terminal:kill` | main.cjs:210<br>terminals.kill (terminal.cjs:72) | Kill the process tree | team.js:4036 |
| `terminal.remove` | `desktop:terminal:remove` | main.cjs:210<br>terminals.remove (terminal.cjs:79) | Remove a finished run | team.js:4039 |

### Where each namespace surfaces in the UI

Team-view sidebar buttons (`index.html:38-56`) are always visible once the team view is open. "Palette only" means the only entry point is the team view's command palette ("All tools", Ctrl+K, `paletteCommands` at `team.js:2659`), and sometimes a slash command or another dialog.

| Namespace | UI entry point |
|---|---|
| top-level chat methods, coordination, usage, canvas, evolution | Chat view (`renderer.js`, workspace panel, canvas panel, task inspector) |
| `hub.*` (accounts, sessions, history, worktrees, queues, approvals) | Team view: sidebar sessions/history/accounts, session panels |
| `hub.startTeam/stopTeam` | Sidebar "Orchestrate a team" |
| `hub.startLoop/startGoal/setSessionLimits` | Palette + composer `/loop`, `/goal`, `/limits` (`team.js:822-836`) |
| `hub.startBestOf…`, `hub.startFanOut…`, `hub.startDebate…` | Palette only ("Ask and compare" in the sidebar covers compare only) |
| `hub.startRoom…` | Palette, plus a button in the Bots dialog (`team.js:3075`) |
| `hub.securityScan` | Palette only |
| `hub.plugins/pluginAction` (Claude Code plugins) | Palette only |
| `hub.exportTrajectories` | Palette only (two "Data" entries) |
| `hub.draftSkill/saveSkill` | Palette, the session panel, and the auto-skill suggestion toast |
| `hub.runtimes…`, `hub.bots…` | Sidebar "Runtimes", "Bots" |
| `hub.policies/setPolicy/setAutoResume`, `hub.usage` | Usage dialog: palette, or the per-session stats chip (`team.js:688`) |
| `workflows.*`, `triggers.*` | Palette only |
| `extensions.*` (desktop extensions) | Palette only. Slash commands appear in the composer |
| `telemetry.*` | Palette only |
| `remoteRuns.*` | Palette only |
| `devCheck.*` | Palette only |
| `prWatch.*` | Palette only |
| `ide.*` | Palette "Insert the selection from VS Code", plus per-file buttons on change cards (`team.js:1137-1141`) |
| `git.*` | Sidebar "Source control" |
| `schedules.*` | Sidebar "Schedules" |
| `prompts.*` | Sidebar "Prompts" |
| `readRules/writeRules` | Sidebar "Rules" |
| `overkillTools.*`, `importer.*` | Sidebar "Memory" (Import button inside it) |
| `database.*`, `daemon.*`, `cli.cron*`, alarms | Sidebar "Automation" |
| `cli.*` (doctor, skills, plugins, features, config, sync, update, modules, Go extensions) | Sidebar "Extensions & health" |
| `cli.journal*`, `cli.monitorScan` | Memory dialog, Journal tab (`team.js:3189`) |
| `cli.repomap` | Palette only |
| `remote.*` | Sidebar "Phone & push" |
| `voice.*` | Sidebar "Voice" |
| `gateways.*` | Sidebar "Gateways" |
| `terminal.*`, `browser.*` | Sidebar "Terminal", "Browser" |
| `policy` | Shown only inside the Desktop extensions dialog (`team.js:2025`), which is palette only |

## 4. Main-process features never or barely reachable from the UI (ranked)

Ranking reflects how much built main-process capability sits behind how little UI. File sizes are given as a rough measure of how much was built.

1. **Workflows + webhook triggers** (`workflows.cjs` 713 lines, `triggers.cjs` 227, `main.cjs:547-598`). Saved multi-agent pipelines, three builtins (`implement-test-fix`, `review-changed-files`, `propose-and-pick`), and a loopback webhook server that can start them. The only entry point is the palette item "Workflows and webhook triggers" (`team.js:2711`). Runs exist only in memory.
   *Suggested place:* a sidebar item "Workflows" under "Orchestrate a team", with a running-workflow badge (the `workflow_run` event already exists, `main.cjs:549`). Also offer "Run workflow…" in each session panel's menu.
2. **PR agent** (`pr-watch.cjs` 487, `main.cjs:242-271`). Fixes red CI with focused job logs, answers reviews, resolves conflicts, reviews new PRs. Palette only (`team.js:2706`).
   *Suggested place:* inside the sidebar "Source control" dialog as a "Watch this PR / repo" section next to "Create PR" (`git.pr`). A watched-PR count could reuse `#team-git-count`.
3. **Remote runs on SSH / Daytona / E2B** (`remote-runs.cjs` 714, `main.cjs:500-543`). Palette only (`team.js:2709`), even though SSH targets are created in the sidebar "Runtimes" dialog.
   *Suggested place:* a "Remote runs" tab or section in the "Runtimes" dialog, plus a "Run remotely" choice next to "New session" on each account row.
4. **Security scan + security red team** (`security-scan.cjs` 148, `agent-hub.cjs:1326`). Palette only (`team.js:2708`). The `security_scan` hub event (`agent-hub.cjs:1336`) has no listener in `team.js`.
   *Suggested place:* the composer slash list (`/security`, next to `/check` and `/redteam` in `APP_COMMANDS`, `team.js:823`), and a button in "Source control" before commit.
5. **Go agent features the main process never forwards.** `internal/api/server.go:440-620` serves `session.delete`, `agent.fork`, `agent.undo`, `agent.steer`, `session.usage`, `todo.*`, `models.list/select`, `providers.list`, `thinking.set_level`, `mode.set`, `agent.subagents`, `skills.list/toggle`, `memo.*`, `canvas.apply/reset`, `coordination.events`, `coordination.callback.*`, `coordination.transport.*`, `session.audit/load` and `sequential.queue`. `main.cjs` has no handler for any of them, so the chat view cannot delete, fork, undo or steer a chat, pick a model, or show todos or usage. In the same vein, `desktop:cli:usage` (`overkill usage --json`) is registered but never called (see the table). Some of these may only be meant for the web UI (`internal/web`), which was not checked.
   *Suggested place:* a per-chat context menu in the chat sidebar (delete, fork, undo last turn), a model picker beside `#chat-mode`, and a "Go agent" tab in the team view's Usage dialog fed by `cli.usage`.
6. **Desktop extensions and the machine-policy banner** (`extensions.cjs` 614, `policy.cjs` 219). The Desktop extensions dialog is palette only (`team.js:2710`), and the sidebar "Extensions & health" dialog is a different system (Go CLI extensions, skills, Overkill plugins). Claude Code plugins (`hub.plugins`) are a third, also palette only (`team.js:2727`). The machine policy summary, including lockdown that blocks every session, is shown only inside the palette-only Desktop extensions dialog (`team.js:2025-2026`) and as a telemetry note.
   *Suggested place:* merge all three into tabs of "Extensions & health" ("Overkill extensions", "Desktop extensions", "Claude Code plugins"), and show `policy().banner` as a persistent strip at the top of the team view and the chat view.
7. **Dev-server check with auto-fix loop** (`main.cjs:275-310`, `browser-pane.cjs:103`). After a turn changes files, the app loads the dev server, collects console and network errors, and sends them back (up to 3 rounds). Configuration is palette only (`team.js:2707`).
   *Suggested place:* a "Check dev server" toggle and URL field in the Browser pane toolbar (`#team-browser`), since it uses that pane anyway.
8. **Telemetry export (OTLP)** (`otel.cjs` 287, `main.cjs:652-687`). Palette only (`team.js:2726`).
   *Suggested place:* a tab in "Extensions & health", or a future Settings page.
9. **Best-of-N, fan-out, debate, group chat, training-data export** (`agent-hub.cjs:1936-2030`, `:2164-2270`, `:2462-2528`, `:1293`). All are palette only, apart from the group-chat button in Bots. The sidebar "Ask and compare" dialog (`team-compare`) is the natural home for best-of, fan-out and debate, but it does not link to them. The fan-out dialog only re-opens itself (`team.js:2378`).
   *Suggested place:* mode tabs in "Ask and compare" (Compare / Best of N / Fan out / Debate), and the training export as a button in the History section header.
10. **Overkill tools on/off has no IPC** (`AgentHub.setOverkillTools`, `agent-hub.cjs:1073`). Every Claude/Codex session gets the `overkill-tools` MCP server (`toolsServer`, `agent-hub.cjs:1067`), and only a machine policy can turn that off. It is also not saved in `toggles()` (`agent-hub.cjs:1540`).
    *Suggested place:* a third switch in the team sidebar footer beside "Auto-review with Codex" and "Safety checks" (`index.html:84-86`), saved like the other toggles.
11. **Panel tools allowed but unused.** `PANEL_TOOLS` (`main.cjs:344`) allows `regression_list`, `checkpoint_list`, `skill_extract`, `overkill_introspect`, `journal_timeline` and `cron_list`, but `team.js` calls none of them. `overkillTools.list` (`desktop:tools:list`) is never called either.
    *Suggested place:* Memory dialog tabs "Regressions", "Checkpoints" and "Timeline", plus an "All tools" tab built from `overkillTools.list` to make the Overkill tools discoverable.
12. **State getters never called, so a re-opened dialog depends on events it may have missed:** `hub.teams`, `hub.loopState`, `hub.fanOutState`, `hub.bestOfState`, `browser.state`, `voice.state`, `terminal.output`, `ide.closeDiffs`, `extensions.expandSlash`. Example: after a renderer reload, a running orchestrated team is invisible in "Orchestrate a team" because `hub.teams` is never asked.
    *Suggested place:* call them when each dialog or panel opens. Add "Close diffs in editor" to the IDE review flow, "Copy full output" to terminal runs (`terminal.output`), and an inline slash-preview in the composer (`expandSlash`).
13. **Broken or dangling wiring:**
    - `window.overkill.focusWindow` is checked at `team.js:2013` but never exposed in `preload.cjs`, so the editor's "Ask Overkill" never brings the window forward.
    - Canvas PNG export needs `canvas-snapshot.html`, which is missing (see the canvas module section).
    - Hub events with no renderer listener: `history_changed` (`agent-hub.cjs:1517`, so the History list does not refresh after a fork is recorded), `bots` (`agent-hub.cjs:1830`), `security_scan`.
    *Suggested fix:* expose `focusWindow` (main: `window.show(); window.focus()`), restore `canvas-snapshot.html`, and refresh History and Bots on those events.
14. **Discoverability overall.** About 20 dialogs exist only behind Ctrl+K inside the team view. The chat view has no palette at all, the application menu has only About/Quit/Edit/Window (`main.cjs:859`), and the team view itself is reached only through the single sidebar button "AI accounts & team" (`index.html:29`). There are also three separate schedulers that look alike: hub "Schedules" (`scheduler.cjs`), Go cron in "Automation", and webhook triggers in the palette-only Workflows dialog.
    *Suggested place:* a native "Tools" menu generated from `paletteCommands()` groups, a Ctrl+K palette in the chat view, and one "Automation" hub that holds schedules, cron, alarms, triggers and workflows together.
