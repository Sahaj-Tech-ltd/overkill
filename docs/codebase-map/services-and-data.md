# Services and data packages: where each one surfaces

Scope: the `internal/` packages for gateways, background services, memory/learning, persistence, configuration and the HTTP/RPC servers. Paths are relative to the repo root. Line numbers come from the tree as read on 2026-11-26. "Uncertain" marks claims that were inferred and not traced end to end.

## Overview

Overkill runs these packages through several host processes. Each one reaches a different subset of them:

- **Desktop main window** (`desktop/src/renderer.js`). It talks JSON-RPC to `overkill desktop-server` (`cmd/overkill/desktop_cmd.go:33`), which serves `internal/api` on 127.0.0.1 and owns a private bundled PostgreSQL through `internal/localdb` (`desktop_cmd.go:87`). Desktop-server clears all gateways and sync auto-push (`desktop_cmd.go:78-79`) and drops alarms and the sync manager (`desktop_cmd.go:136,139`). Its `config.toml` is regenerated from Provider settings on every start (`desktop/src/backend.cjs:62`, `desktop/src/settings.cjs:99`), under `userData/backend` (`desktop/src/main.cjs:119`).
- **Desktop team window** (`desktop/src/team.js`). It reaches Go code in three ways:
  - `overkill tools-mcp` panel tools, limited by the allowlist `PANEL_TOOLS` (`main.cjs:344`).
  - CLI calls through `desktop:cli:*` (`main.cjs:398-479`): `cron`, `journal`, `monitor`, `sync`, `config`, `doctor`, `features`, and others.
  - Desktop-only JS services: its own scheduler, triggers, workflows, Docker database and daemon wrapper.

  The CLI and tools-mcp calls run against the user's normal `OVERKILL_HOME` (`%LOCALAPPDATA%\overkill` on Windows, `internal/config/load.go:237-257`), not the main window's backend home.
- **TUI** (`tui/src`). It talks to the same `internal/api` JSON-RPC through `overkill tui` / `overkill serve`.
- **Web UI** (`overkill web`, `internal/web`). An embedded SPA at 127.0.0.1:8420.
- **Daemon** (`overkill daemon start`, `cmd/overkill/daemon.go:132`). It runs cron, alarms, routines, SOPs, gateways, the ledger sweeper, the SSE dashboard, behaviour and impossible-probe tickers, and a Unix-socket RPC server.
- **Gateways** (`overkill gateway`, per-channel commands, `overkill bridge`, legacy `overkill slack`).

Overall picture: the agent-facing stores (playbooks, tags, tasks, segments, standing orders, journal, failed hypotheses, alarms, SOP list) do surface in the team window's Memory and Automation dialogs. Most of them are read-only or list-only there. Configuration and the service plumbing are mostly CLI- or file-only: the `user.yaml` profiles, sync setup, share, ACP, routines, SOP authoring, alerts, legacy Slack and the web flow/pairing APIs. Some packages are built but have no live caller: `flows`, the daemon job queue, session stash/retention/export, the memory tools and parts of `journal`.

## Summary table

| package | purpose | reached from | status |
|---|---|---|---|
| gateway (+23 subpkgs) | Chat channels → shared dispatcher → agent | `overkill gateway`/per-channel cmds, daemon, desktop Gateways dialog (relay mode), api bridge adapter | Wired-in-desktop-UI (17 channels, not WhatsApp) |
| slack | Legacy standalone Slack Socket-Mode bot | `overkill slack` only | CLI-or-config-only; duplicates `gateway/slack` |
| daemon | Unix-socket RPC server + PG job queue | daemon, `overkill cron/estop/...` clients, desktop Automation → Setup | Socket: wired (start/stop). Job queue: looks unused |
| cron | Cron parser/scheduler, PG job store, idle-flush buffer | daemon, `overkill cron`, `cron_list` tool, desktop Automation → Scheduled | Wired-in-desktop-UI |
| automation | Alarms, SOPs, routines, standing orders, ledger, autocommit, oven | daemon, CLI `orders`/`routine`/`task`, tools, desktop Memory/Automation | Partly wired; routines/SOP authoring/ledger CLI-only or none |
| automemory | Opt-in extraction of durable user facts | api agents, `overkill run` | Config-only (`auto_memory.enabled`); no desktop surface |
| memory | Episodic/semantic memory orchestrator + segment notes | `overkill run` (retrieval), segment tools, desktop Memory → Notes | Segments wired; orchestrator CLI-run only; memory_* tools never registered |
| learning | Correction learning store + project-skill evolution | api agents, desktop main window (evolution panel) | Evolution wired; corrections internal |
| journal | Flight recorder, replay, narrate, failed hypotheses, alerts, SSE dashboard | tools, CLI `journal`/`failhypo`/`monitor`, daemon, desktop Memory → Journal/Failed ideas | Wired; alerts/dashboard/observations have no UI |
| playbooks | ACE-style evolving playbooks | tools, desktop Memory → Playbooks | Wired (list only) |
| tags | File/path tags | tools, desktop Memory → Tags | Wired (list/remove) |
| tasks | Cross-session task graph | tools, `overkill thread`, api TasksStore, desktop Memory → Tasks | Wired (list only) |
| events | Completion-event emitter | api + `run` (log sink only) | Internal; webhook/gateway sinks unused |
| coordination | Durable agent-to-agent correspondence, contracts, usage | api RPC, ACP, tools, desktop main window peers panel, TUI sidebar | Wired-in-desktop-UI (callbacks/transport not) |
| acp | Agent Communication Protocol HTTP/SSE server + client | `overkill acp serve/token/ping`, `agent-peers`, acp_* tools | CLI-or-config-only |
| sync | Session sync to file/git/S3 | `overkill sync`, desktop Backend settings buttons, `run` auto-push | Wired (buttons only; setup is CLI) |
| share | Render session HTML, upload to gist/transfer.sh | `overkill share` | CLI-or-config-only |
| db | Open + central migrations | every DB command, desktop-server | Internal |
| dbschema | Shared DDL | db, agent, automation, gateway | Internal |
| localdb | Private bundled PostgreSQL cluster | desktop-server, runtimedb | Internal (desktop main window depends on it) |
| runtimedb | Resolve DB config / optional local PG | `database_runtime.go` | Internal / config (`local_database.*`) |
| session | Postgres session store, branch, stash, retention, export | everything | Store wired; stash/retention/export look unused |
| settings | Reflection settings registry (`settings.toml`) | root boot, `overkill settings` | CLI-or-config-only; barely used |
| config | `config.toml` model, profiles, `user.yaml` overrides | everything | Partly editable (see config section) |
| features | Runtime feature flags (`features.toml`) | root, api `features.*`, desktop Backend settings | Wired-in-desktop-UI (via file write) |
| flows | Flow contribution type system + PG store | nothing | Looks unused |
| hotreload | Watch `user.yaml`/skills/plugins, apply model live | root, api agents, `run` | Internal |
| diagnostic | 10-tier verification ladder | agent escalation, `diagnose_next_tier` tool | Internal |
| doctor | `overkill doctor` checks, backup/restore | CLI, desktop Extensions → Health | Wired (checks); backup/restore CLI-only |
| drift | Intent drift (plan vs codebase) and behavioural drift baseline | api per-turn hook, `overkill drift check`, `overkill run` (behaviour only) | Wired-in-desktop-UI (Alerts → Check plan drift, Exclusives) |
| introspection | CODEBASE.md/PRP generator, project scanner | `overkill introspect`, walls, `overkill_introspect` tool | CLI-only (tool allowlisted in desktop but no UI) |
| atomicfile | Temp-then-rename writes | ~19 packages | Internal |
| api | JSON-RPC/SSE server for desktop & TUI, secure key store | desktop-server, `tui`, `serve`, `acp serve`, daemon | Wired (it is the desktop backend) |
| web | Browser SPA + canvas + flows/pairing APIs | `overkill web`; canvas store used by api | Web-UI-only (flows/pairing APIs have no UI) |
| childruntime | Isolated child agents (delegate/audit) | `child_runtime_setup.go`, `audit_setup.go` | Internal |
| claudecode | Multi-account Claude Code/Codex runner + MCP delegate | `overkill claude ...`; desktop uses `overkill claude mcp` | MCP wired in team window; account CLI separate |
| testpg | Isolated PG schemas for tests | 87 test files | Test-only |
| testsocket | Short socket paths for tests | 4 test files | Test-only |

---

## internal/config

`Config` root struct: `internal/config/config.go:77-117`. It is loaded from `config.toml` (`load.go`). A second YAML layer, `user.yaml` (`UserOverrides`, `user_overrides.go:43`), stacks system → user → workspace → admin-enforced (`user_overrides.go:13-18`, `hierarchy.go:78`). Feature flags live in a separate `features.toml` (internal/features). Reflection settings live in `settings.toml` (internal/settings).

### Top-level `config.toml` sections

| section | struct (file:line) | notable keys |
|---|---|---|
| `auto_memory` | `AutoMemoryConfig` config.go:72 | `enabled`, `min_new_messages` |
| `version` | config.go:82 | schema version (`CurrentVersion=1`, :711) |
| `agent` | `AgentConfig` config.go:610 | `name`, `default_provider`, `default_model`, `max_turns`, `max_output_tokens`, `spec_driven`, `system_prompt`, `system_prompt_overrides`, `fallback_models` (:628), `instructions.*` |
| `thinking` | `ThinkingConfig` config.go:131 | `level` (off…x-high), `budget_tokens` (0 = the level's budget, else >= 1024; sent as the Anthropic thinking budget; TUI Settings "Thinking budget") |
| `[[providers]]` | `ProviderConfig` config.go:631 / `ModelConfig` :641 | `name`, `type`, `api_key`, `auth_type`, `base_url`, `headers`, models with `context_window`, `max_output_tokens`, `cost_*` |
| `tts` | config.go:228 | `provider`, `voice`, keys |
| `personality` | config.go:653 | `level`, `language` |
| **`security`** | `SecurityConfig` config.go:658 | **`autonomy_level`** (valid: readonly, supervised, full, safe, yolo, auto; `validate.go:30-39`; default supervised `load.go:58`), `deny_patterns`, `forbidden_paths`, `max_command_len`, `sandbox_enabled` (Docker sandbox for shell/pty_shell, `[security.sandbox]`; docs/safety-walls.md) |
| `session` | config.go:667 | `auto_title`, `max_sessions` (no consumer, see session), `data_dir` |
| `cost` | config.go:673 | `daily_limit_usd`, `per_task_limit_usd`, `rolling_window_hrs`, `rolling_limit_usd`, `warn_at_percent` |
| `compaction` | config.go:689 | `strategy`, `soft_trigger_percent`, `hard_trigger_percent`, `preserve_messages`, `max_summary_tokens`, `model`, `use_lcm`, `prompt_compress` |
| `mcp` / `lsp` | config.go:571 / :594 | servers, mcpshield caps (`allowed_tools`, `trusted`, …) |
| `skills` / `plugins` | config.go:567 / :492 | `enabled`; `disabled`, `dir` |
| `ui` | config.go:562 | `animations`, `theme` |
| `sync` | config.go:508 | `backend` (file/git/s3), `auto_push`, `s3.*`, `git.*`, `file.path`, `push_timeout_sec` |
| `share` | config.go:540 | `backend` (gist/transfer-sh), `github_token` |
| `acp` | config.go:552 | `enabled` (no consumer found; uncertain), `listen`, `token`, `allowed_origins`, `peers[]` (consumed `runtime_setup.go:102`) |
| `slack` (legacy) | config.go:263 | used only by `overkill slack` (`cmd/overkill/slack.go:50`) |
| `gateways` | `GatewayConfig` config.go:434 | telegram, discord, slack, whatsapp, bridge, signal, matrix, mattermost, email, teams, googlechat, line, feishu, dingtalk, irc, imessage, wecom, qq, twilio; `webhook_listen` (default 127.0.0.1:8789), rate/size limits, backoff |
| `cron` | config.go:499 | `idle_window_sec` |
| `vision`, `browser`, `rewriter`, `ouroboros`, `red_team`, `image_gen`, `media_gen`, `delegate` | config.go:483, 248, 238, 142, 160, 176, 198, 217 | feature-specific providers/keys; `delegate.isolate/merge/keep` |
| `database_url`, `local_database` | config.go:115-125 | `enabled`, `bin_dir`, `data_dir` |

### `user.yaml` layer (profiles, scanners, permissions)

- `profile`: yolo | default | paranoid | enterprise | remote (`user_overrides.go:45`, `profiles.go:32-150`).
- `basic`: model, context_budget, tools, theme, vim_mode, cost_cap_monthly, auto_compact_percent, confirm_writes (`user_overrides.go:51-59`).
- `advanced`: system_prompt patch/replace, tools, scanners (command/injection/prompt_inject_browser), compaction, mcp_servers, skills, hooks, memory (enabled/max_entries/ttl_days), providers, persona, telemetry, permissions, board (`user_overrides.go:63-150`).

Readers: hotreload, which applies only `basic.model` live (`internal/hotreload/agent_wiring.go:1-12`); automemory (`automemory/configured.go:29`); and the daemon board oven (`daemon.go:364`). **No code path or UI writes `user.yaml`.** No Go writer of `SaveUserOverrides` was found, and neither desktop/src nor tui/src mentions it. The profile presets are reachable only by editing the file by hand.

### Feature flags (`features.toml`)

Built-ins are `speculation` and `impossible_probe` (`internal/features/builtin.go:17-22`). They are loaded at boot (`cmd/overkill/root.go:141-143`).

### Which UI edits what

| UI | file:line | keys it can change | notes |
|---|---|---|---|
| Desktop **Provider settings** (main window) | `desktop/src/settings.cjs:10-27,99` | provider type, model, base URL, API key (keychain), `agent.instructions.enabled`, `security.autonomy_level` ∈ {supervised, safe, yolo, auto} | Writes a fresh backend `config.toml` each start. `max_turns=40` and `sandbox_enabled=false` are fixed. `readonly`/`full` are not offered. No other key survives a restart. |
| Desktop **Backend settings** tab (team window → Extensions) | `desktop/src/team.js:3415-3435`, `main.cjs:452-476` | Any dotted key through `overkill config set` (reflection, `cmd/overkill/config_cmd.go:38-77`); feature flags by direct `features.toml` write; `config show` | Edits the user's normal `OVERKILL_HOME/config.toml`, **not** the main window's backend config. Affects CLI, daemon, tools-mcp and Claude Code/Codex tool sessions. |
| TUI **ConfigTab** | `tui/src/components/settings/ConfigTab.tsx:298-535` → RPC `config.update` | Accepted by the server (`internal/api/handlers.go:426-503`): `agent.default_provider`, `agent.default_model`, `agent.max_turns`, `agent.spec_driven`, `ui.animations`, `ui.theme`, `security.autonomy_level`, `security.sandbox_enabled`, `session.auto_title`, `thinking.level`, `system_prompt` | **Silently dropped:** the TUI sends `agent.max_output_tokens` (:338), `cost.daily_limit` (:453; real key is `daily_limit_usd`), and `compaction.soft_trigger` / `hard_trigger` (:490, :531; real keys are `*_percent`). `handleConfigUpdate` has no branch for them, so they are not persisted. |
| TUI onboarding | `tui/src/components/onboarding/*` → `config.create`, `gateway.test` | provider, gateway, vision first-run values | via `internal/api/secure_store.go:40` |

Not editable from any UI: everything in `user.yaml` (profiles, scanners, permissions, hooks, memory TTL), `auto_memory.*`, `acp.*`, `share.*`, `sync.*` (only `config set` free text), `cron.idle_window_sec`, `cost.*` (only `config set`), `mcp.servers` (only via the extensions toggle), `delegate.*`, `red_team`/`ouroboros`, the legacy `[slack]` section.

Status: **partly Wired-in-desktop-UI** through a free-text `config set` box. There is no structured settings screen for most sections.

---

## internal/gateway

- **Purpose.** The shared engine behind every remote chat channel. A `Channel` (`types.go:130`) delivers messages to the `Dispatcher` (`dispatch.go:38`, `NewDispatcher` :139). The dispatcher routes `(channel, chat, thread)` to a session through `SessionRouter` (`router.go:26`), runs the agent and streams replies back.
- **Capabilities:**
  - Hub with crash restarts and backoff (`hub.go:15`).
  - Relay mode that hands turns to an external program over HTTP (`RelayAgent`, `relay.go:32`). The desktop uses this to answer with Claude Code/Codex.
  - Pairing gate (`pairing.go:10`).
  - Per-chat input history (`input_history.go:19`).
  - Delivery tracking (`message_delivery.go:16`).
  - Shared webhook listener on 127.0.0.1:8789 for Teams, Google Chat, LINE and Feishu (`webhook_listener.go:20`).
  - PG session bookmarks (`bookmark_store.go:23`).
  - Chat slash commands (`dispatch.go:910-1318`): `/help /sessions /attach /follow /unfollow /new /end /bm /usage /estop /stop /undo /retry /steer /fork /goal /snapshot /rollback /snapshots /compact /think /plan /build`.
- **Subpackages (non-test lines):** bridge 598, dingtalk 601, discord 629, email 1636, feishu 620, googlechat 682, imessage 518, irc 947, line 552, matrix 635, mattermost 467, qq 685, signal 393, slack 300, teams 586, telegram 812, twilio 779, wecom 661, whatsapp 1246, jwtauth 486 (token verification for webhook channels), webhookhttp 72, plus the test helpers chattest and gatewaytest.
- **Controls:**
  - Config: `[gateways.*]` (config.go:434).
  - CLI: `overkill gateway [--list] [--relay URL]` (`cmd/overkill/gateway_cmd.go:24`); `telegram`, `discord`, `signal`, `matrix`, `mattermost`, `whatsapp` (+ `whatsapp pair`), `bridge` (`bridge_cmd.go:26`); `pairing approve|list|deny` (`pairing_cmd.go:15-41`).
  - Daemon: starts gateways (`daemon.go:218`).
  - api: `gateway.test` RPC (`internal/api/server.go:542`); the bridge adapter (`internal/api/bridge_adapter.go:24-49`).
- **Reached from:**
  - Desktop team window Gateways dialog (`desktop/src/gateways.cjs:17-60`, `:329` spawns `overkill gateway --relay`; `main.cjs:329-341`), with pairing list/approve/deny (`gateways.cjs:368-379`).
  - TUI onboarding (`gateway.test`).
  - The daemon.
  - Desktop-server explicitly disables gateways (`desktop_cmd.go:78`).
- **Status: Wired-in-desktop-UI.** The desktop lists 17 channels but **not WhatsApp**, even though its header comment names WhatsApp (`gateways.cjs:2-3`). It has no `whatsapp pair` flow and no HTTP bridge. The chat slash commands are discoverable only inside a chat (`/help`). The desktop gateway runs in relay mode, so Overkill's own agent features (goal, plan, snapshots) answer through relay rather than the Overkill agent. That is uncertain; it depends on what the relay implements.

## internal/slack

- **Purpose.** A minimal stdlib Socket-Mode Slack bot (`internal/slack/bot.go:35`, `New` :56, `Run` :74) with its own WebSocket client (`client.go:31`) and session map.
- **Controls.** The top-level legacy `[slack]` section (config.go:263) and `SLACK_APP_TOKEN` / `SLACK_BOT_TOKEN`. CLI: `overkill slack` (`cmd/overkill/slack.go:29`).
- **Reached from:** `cmd/overkill/slack.go` only.
- **Status: CLI-or-config-only, and a duplicate** of `internal/gateway/slack` (300 lines, `[gateways.slack]`), which the desktop and daemon use. It is a candidate for retirement or merge.

## internal/daemon

- **Purpose.** Two things live here. First, a Unix-socket JSON RPC server and client for talking to a running daemon (`socket.go:72`, `NewServer` :86, `Client` :238). Second, a PostgreSQL job queue with workers and a stuck-job watcher (`jobs.go:60-373`).
- **Socket ops registered by the daemon:** `ping`, `estop` (`cmd/overkill/daemon.go:434-449`), `alarm.set/list/cancel` (`alarm_rpc.go:24-26`), `routine.fire/list/toggle` (`routine_rpc.go:23-25`), `flow.checkpoint` (`flow_rpc.go:28`), and the cron handlers (`cron_rpc.go`).
- **CLI:** `overkill daemon start|stop|status|install` (`daemon.go:45-670`, the systemd unit at :647).
- **Reached from:** desktop Automation → Setup (`desktop/src/daemon.cjs:18,34`; `team.js:3255-3276`), plus the `overkill cron`, `estop` and `gateway` clients.
- **Status.** The socket and daemon lifecycle are **Wired-in-desktop-UI**. The **job queue looks unused**: `daemon.NewJobStore`/`NewWorker` are never constructed outside tests, and `acp serve` passes no `JobStore`/`JobWorker` (`cmd/overkill/acp_cmd.go:81-91`). As a result `/v1/jobs` (`internal/acp/server.go:231-234`) is never registered.

## internal/cron

- **Purpose.** Cron expression parser (`parser.go:30`) and scheduler with retries and backoff (`scheduler.go:31-373`). Also a PG job store, an activity tracker, and an output buffer that holds cron output until the user is idle (`output_buffer.go:19`, `activity.go:31`).
- **Job fields** include `execution_style` main/isolated/current/session and a session ID (`cron.go:10-40`).
- **Controls:**
  - Config: `cron.idle_window_sec` (`daemon.go:210-213`).
  - CLI: `overkill cron list|add|rm|pause|resume|runs` (`cmd/overkill/cron_cmd.go:25-533`).
  - Tool: `cron_list` (`internal/tools/automation.go`).
  - Cron output can be dispatched through gateways (`cmd/overkill/cron_gateway.go`).
- **Reached from:** desktop Automation → Scheduled tab (`team.js:3287-3308` via `main.cjs:413-431`), the daemon and tools.
- **Status: Wired-in-desktop-UI.** The desktop adds shell commands only. Execution styles, session-bound jobs, retries/backoff and gateway delivery are not exposed. The desktop also has a separate JS scheduler for prompts (`main.cjs:214-239`, `schedules.json`), which overlaps with cron conceptually.

## internal/automation

- **Purpose.** The automation layer:
  - Alarms (`alarm.go:38-102`, PG store `alarm_store.go`).
  - SOP engine with approval steps (`sop.go:20-403`, PG store `store.go`).
  - SOP webhook trigger (`sop_webhook.go:34`).
  - Routines, meaning event → action with cooldown (`routines.go:9-46`).
  - Standing orders file (`standing_orders.go:31-49`).
  - Background task ledger and sweeper (`ledger.go:55-103`, `sweeper.go`).
  - Per-stage auto-commit (`autocommit.go:55-65`).
  - Board "oven" actions (`oven.go:31`).
- **Controls:**
  - CLI: `overkill orders list|add|rm|toggle` (`orders.go:18-84`); `overkill routine list|add|rm|enable|disable` (`routine_cmd.go:24-174`); `overkill task list|get` (ledger, `task.go:14-40`).
  - Daemon socket: `alarm.*`, `routine.*`.
  - Env: `OVERKILL_SOP_WEBHOOK_TOKEN` / `_LISTEN` (default 127.0.0.1:7801; `daemon.go:395-403`, `config.go:719`).
  - Tools: `alarm_set/list/cancel`, `standing_order_*`, `automation_list`, `autocommit_stage`.
- **Reached from (desktop team window):** Memory → Standing orders (`team.js:3149-3160`); Automation → Alarms (`team.js:3277-3286`); Automation → Procedures, list only (`team.js:3309-3311`).
- **Status: partly Wired-in-desktop-UI.** Gaps:
  - **SOP authoring and approval have no surface at all.** `SOPEngine.Create`, `ApproveStep`, `Pause`, `Resume` and `Cancel` (`sop.go:100-358`) have no callers outside tests, so the Procedures tab can only list SOPs that already exist in the DB.
  - **Routines** are CLI-only.
  - The **ledger** is CLI-only, and `overkill task list` reads the in-process `daemonLedger` (`task.go:23`), so in a fresh CLI process it is always empty. This looks broken unless run inside the daemon.
  - **Oven actions** are file-only (`user.yaml` board).
  - The desktop's own Triggers (`main.cjs:565-598`) and Workflows (`main.cjs:547-590`) duplicate SOP webhooks and SOPs in JS.

## internal/automemory

- **Purpose.** An opt-in extractor that pulls up to 12 durable facts per pass from transcripts. Facts are stored per workspace under `<home>/memory/<sha>` (`configured.go:22-50`, `extract.go:29-45`). Limits come from `user.yaml advanced.memory` (`settings.go:9-40`).
- **Controls.** `auto_memory.enabled`, `auto_memory.min_new_messages` (config.go:72), and `user.yaml advanced.memory.enabled/max_entries/ttl_days`.
- **Reached from:** api session agents (`internal/api/handlers.go:1366-1368`) and `overkill run` (`cmd/overkill/run.go:461`).
- **Status: config-only.** The desktop main-window backend config never sets `auto_memory`, so it is off there (`settings.cjs:99`). There is no UI to turn it on or to view and delete the extracted facts.

## internal/memory

- **Purpose.** A Postgres episodic/semantic memory `Orchestrator` (`orchestrator.go:12-22`, `postgres.go:21-31`), with optional embeddings through the Python bridge (`bridge_adapter.go`). It also holds the workspace-scoped "segment" notes store (`segments.go:46-227`).
- **Controls.** Env `OVERKILL_BRIDGE_ADDR` (`run.go:444`). Tools: `segment_create/list/load/delete/rank`.
- **Reached from:**
  - Orchestrator retrieval is wired only in `overkill run` (`run.go:439-452`).
  - Segments are per-session in the runtime (`runtime_setup.go:309`).
  - Desktop Memory → Notes tab (`team.js:3172-3181`, list/open/delete).
- **Status.** Segments are **Wired-in-desktop-UI**. The orchestrator is **CLI (`run`) only**. The **`memory_remember/recall/forget` tools are never registered**: `factory.go:225-228` needs `deps.MemoryOrchestrator`, which no caller sets.

## internal/learning

- **Purpose.** Two features:
  - A PG store of user corrections that agents learn from (`store.go:22-198`, `correction.go:21-150`), injected into every agent (`internal/api/handlers.go:1292`, `run.go:435`).
  - A project-skill **evolution** engine that drafts, reviews, applies and rolls back workspace skills from task records (`evolution.go:182-199`, `internal/api/evolution_runtime.go:21-68`).
- **Controls.** RPC `evolution.list|generate|review|apply|rollback` (`internal/api/server.go:602`).
- **Reached from:** desktop main window evolution panel (`desktop/src/evolution.js`, `main.cjs:782-797`).
- **Status.** Evolution is **Wired-in-desktop-UI**. Corrections are **Internal**: they are learned automatically and nothing can list or delete them. The desktop "Learnings" tab shows `internal/plan` learnings (`internal/tools/learnings.go:18`), not this store.

## internal/journal

- **Purpose.** Several pieces:
  - Per-session JSONL flight recorder (`recorder.go:17-23`) and its query protocol (`query_flight.go`).
  - Replay (`replay.go:172`) and LLM narration (`summarizer.go:21`).
  - Failed-hypothesis store (`failhypo.go:128-133`).
  - Alert store (`alerts.go:16-26`).
  - SSE dashboard (`sse.go:40-60`).
  - CLAIM-CONFIRM compression queue, observation store and vector index (`claim_confirm.go:88`, `observation.go:93`, `vector.go:115`).
- **Controls:**
  - CLI: `overkill journal narrate|replay` (`journal_narrate.go:46-51`, `journal_replay.go:18`); `failhypo extract|list|search` (`failhypo_cmd.go:18-97`); `monitor scan|scan-day` (`monitor_cmd.go:19-65`).
  - Tools: `journal_get/search/timeline`, `failhypo_search`, `bookmark_*`.
  - Env: `OVERKILL_DASHBOARD_LISTEN/TOKEN` (`daemon.go:376-393`, default 127.0.0.1:7802).
- **Reached from (desktop team window):** Memory → Journal (`team.js:3189-3205`: search, session list read straight from `journal/raw/*.jsonl` (`main.cjs:433-448`), replay, narrate, behaviour scan); Memory → Failed ideas (`team.js:3206-3208`).
- **Status: Wired-in-desktop-UI** for the recorder and failed hypotheses. Gaps:
  - **Alerts.** Behaviour-monitor findings and task completions land in `~/.overkill/alerts` (`behavior_ticker.go:129-133`, `task_completion.go:31-35`) and go out only through the gateway notify poller (`notify_poller.go:68`) and the SSE dashboard. No desktop or TUI view exists, although the comment at `daemon.go:405-408` says TUI boot surfaces them. Those paths use `os.UserHomeDir()/.overkill`, not `ConfigDir()`, which differs on Windows.
  - **SSE dashboard** has no client in the repo.
  - **Compression queue, observation store and vectors** have no callers outside the package (looks unused).

## internal/playbooks

- **Purpose.** ACE-style evolving playbooks that agents create, use, refine and score (`playbooks.go:44-311`, `NewStore` :92).
- **Tools:** `playbook_create/list/rank/record_outcome/refine/use`.
- **Reached from:** runtime (`runtime_setup.go:92`), tools, desktop Memory → Playbooks (`team.js:3171`).
- **Status: Wired-in-desktop-UI, read-only list.** There is no detail view, edit, outcome history or delete.

## internal/tags

- **Purpose.** Tags on file paths (`tags.go:19-36`), stored in `<home>/tags/tags.jsonl` (`runtime_setup.go:518-523`).
- **Tools:** `tag_add/list/remove`.
- **Reached from:** desktop Memory → Tags (`team.js:3182-3187`, list/remove).
- **Status: Wired-in-desktop-UI.** You cannot add a tag from the UI.

## internal/tasks

- **Purpose.** A cross-session task graph with notes, linked commits and status (`tasks.go:59-414`).
- **Controls:**
  - Tools: `task_open/close/list/note/link_commit`.
  - CLI: `overkill thread list|show|close` (`task_graph_cmd.go:19-126`).
  - api `TasksStoreAdapter` (`runtime_setup.go:418`).
- **Reached from:** desktop Memory → Tasks (`team.js:3188`, list only).
- **Status: Wired-in-desktop-UI (read-only).** Possible bug: `overkill thread` opens `os.UserHomeDir()/.overkill/tasks` (`task_graph_cmd.go:25-30`), while the runtime writes `ConfigDir()/tasks` (`runtime_setup.go:83`). On Windows that is `%LOCALAPPDATA%\overkill`, so the CLI would see a different, likely empty, store.

## internal/events

- **Purpose.** Emits one `CompletionEvent` per agent run to concurrent sinks (`completion.go:18-71`). The sinks are log, webhook and gateway (`internal/events/sinks/*.go`).
- **Reached from:** api (`handlers.go:1305`) and `run.go:505`, both with **only `NewLogSink`**.
- **Status: Internal.** `NewWebhookSink` and `NewGatewaySink` exist but nothing configures them, so "notify me when the agent finishes" is built but unreachable.

## internal/coordination

- **Purpose.** Durable, project-scoped messaging between agents (33 files): peers and presence, messages, contracts and readiness, request review, dependencies, budgets, usage and reconciliation, callbacks and webhooks, peer transport (`store.go:23-26`).
- **RPC:** `coordination.review/graph/register/peers/messages/send/cancel/events/contract/escalations/usage/message`, `coordination.callback.*`, `coordination.transport.*`, `coordination.reconciliation*` (`internal/api/server.go:467-477`).
- **CLI:** `overkill agent-peers configure|call|revoke` (`agent_peers_cmd.go:70-110`, `agent_peers_revoke_cmd.go:15`).
- **Tools:** `agent_contract` and the coordination tools.
- **Reached from:**
  - Desktop main window peers/contracts/usage panels (`desktop/src/coordination.cjs:99`, `main.cjs:809-812`, `renderer.js:248-383`).
  - TUI sidebar coordination panel (`tui/src/components/sidebar/coordination-panel.tsx`).
- **Status: Wired-in-desktop-UI.** Not surfaced anywhere: `coordination.callback.*` (webhook subscriptions and deliveries), `coordination.transport.*` and `coordination.events`. Peer credential setup (`agent-peers configure`) is CLI-only.

## internal/acp

- **Purpose.** Agent Communication Protocol server: HTTP/SSE for messages, sessions, durable tasks and coordination ingress (`server.go:148`, routes `server.go:219-234`). Also a client (`client.go`), a durable task store (`task_store.go:18`) and peer credentials.
- **Controls:**
  - Config: `acp.listen` (default 127.0.0.1:7777, config.go:721), `acp.allowed_origins`, `acp.peers[]`.
  - CLI: `overkill acp serve|token|ping` (`cmd/overkill/acp_cmd.go:22-127`).
  - Tools: `acp_send`, `acp_submit/status/await/cancel/sessions`.
- **Reached from:** CLI and tools only. The desktop and TUI do not start or show ACP.
- **Status: CLI-or-config-only.** `acp.enabled` appears to have no consumer (uncertain). `/v1/jobs` is dead (see daemon).

## internal/sync

- **Purpose.** Ships sessions to a file, git or S3 backend and merges them back (`backend.go:52`, `manager.go:36-248`, `file.go`, `git.go`, `s3.go`). Supports auto-push after turns (`autopush.go:33`).
- **Controls.**
  - Config: `sync.*` (config.go:508).
  - CLI: `overkill sync push|pull|status|setup` (`cmd/overkill/sync_cmd.go:20-83`).
  - Auto-push in `run` and the api runtime (`run.go:166`, `runtime_setup.go:407`).
- **Reached from:** desktop Backend settings Sync buttons (`team.js:3431-3432`, `main.cjs:467-469`).
- **Status: Wired-in-desktop-UI (buttons only).** Backend choice and credentials need `config set` or `sync setup`. Desktop-server disables auto-push and the sync manager (`desktop_cmd.go:79,139`). Main-window chats live in the bundled backend Postgres, so the team-window sync buttons most likely do not include them (uncertain).

## internal/share

- **Purpose.** Renders a session to self-contained HTML (`render.go:18`) and uploads it to a GitHub gist or transfer.sh (`upload.go:25`).
- **Controls.** `share.backend`, `share.github_token`. CLI: `overkill share <sessionID>` (`share_cmd.go:19-52`).
- **Reached from:** CLI only. The desktop has a local "Export transcript" save (`main.cjs:729-736`) that does not use this package.
- **Status: CLI-or-config-only.**

## internal/db

- **Purpose.** Opens shared PG pools and runs central bootstrap migrations (`db.go:21-48`).
- **Reached from:** desktop-server (`desktop_cmd.go:116-121`), `acp serve`, `web`, `slack`, `snapshot`, `agent-peers` and runtimedb.
- **Status: Internal.**

## internal/dbschema

- **Purpose.** DDL shared by bootstrap and stores, so that `CREATE IF NOT EXISTS` cannot hide schema drift.
- **Reached from:** db, agent, automation, gateway.
- **Status: Internal.**

## internal/localdb

- **Purpose.** Owns a private bundled PostgreSQL cluster per application session and never touches a system Postgres (`manager.go:30-113`, `lifecycle.go`).
- **Controls.** `desktop-server --postgres-bin --data-dir` (`desktop_cmd.go:42-43`) and `local_database.*` through runtimedb.
- **Reached from:** desktop main window backend.
- **Status: Internal** (no UI; the main window depends on it). The team window's Automation → Setup uses a different database: a Docker Postgres or an external URL (`desktop/src/database.cjs`). The two databases are easy to confuse.

## internal/runtimedb

- **Purpose.** Resolves explicit DB configuration and optionally starts localdb (`database.go:37`).
- **Reached from:** `cmd/overkill/database_runtime.go`.
- **Status: Internal / config-only** (`database_url`, `local_database.*`).

## internal/session

- **Purpose.** Postgres session store with tree branching, router rows and runtime-status storage (`postgres.go:21-35`, `store.go`, `runtime_status.go`). Also auto-titles (`session.go`), a prompt stash (`stash.go:36-151`), max-session retention (`retention.go:33`) and an export ritual (`export.go:18`).
- **Controls.**
  - RPC `session.list/create/delete/messages/load/audit/usage`, `agent.fork` (branch at `internal/api/handlers.go:329`).
  - CLI `overkill session list|show|delete` (`session_cmd.go:16-35`) and `snapshot list|export`.
- **Reached from:** the desktop main window (session list, create, messages; `main.cjs:772-780`), TUI and web.
- **Status.** The store is **Wired**. **`StashStore`, `EnforceMax` (`session.max_sessions`) and `ExportRitual` have no callers outside the package**, so they look unused. `session.audit` and `session.delete` are not called by the desktop.

## internal/settings

- **Purpose.** A reflection- and tag-based settings registry backed by `settings.toml` (`settings.go:43-281`), including `UISchema` (:184) meant to drive a settings UI.
- **Reached from:** `root.go:174` (`LoadAll`) and `overkill settings`, which only validates (`settings_cmd.go:14-48`).
- **Registered groups:** only `agent.max_tool_output_chars` (`internal/agent/settings.go:8-17`).
- **Status: CLI-or-config-only, barely used.** `UISchema` has no caller. Whether the registered value actually feeds `agent.Config.MaxToolOutputChars` (`agent.go:986`) is uncertain; no read was found.

## internal/features

- **Purpose.** Runtime flags with per-context evaluation and rollout percentages (`flags.go:24-108`), loaded from TOML (`load.go:26`). Built-ins are `speculation` and `impossible_probe` (`builtin.go:17-29`).
- **Controls.**
  - RPC `features.list|set` (`internal/api/features_handlers.go:10-53`).
  - Desktop writes `features.toml` directly (`main.cjs:373-381,452-466`).
- **Reached from:** desktop Backend settings → Feature flags (`team.js:3416-3420`).
- **Status: Wired-in-desktop-UI.** The desktop bypasses the RPC and writes the user home file, so the main-window backend (separate `OVERKILL_HOME`) does not see these flags (uncertain).

## internal/flows

- **Purpose.** The "unified flow type system" for interactive setup surfaces (`types.go:48-83`), with a PG contribution registry (`store.go:15-20`).
- **Reached from:** nothing. No Go file, including tests, imports `internal/flows`.
- **Status: Looks unused.** The desktop and TUI "flows" panels use agent suspended flows (`flow.list`) and the web `FlowStore`, not this package.

## internal/hotreload

- **Purpose.** An fsnotify bus over skills/agents/plugins and `user.yaml` (`bus.go:63-81`). `WireAgent` applies **only** `basic.model` live and reports other changes as needing a restart (`agent_wiring.go:1-12,49`).
- **Reached from:** root (`cmd/overkill/hotreload_runtime.go:19-37`), api agents (`internal/api/handlers.go:1335-1336`) and `run.go:489`.
- **Status: Internal.** Restart-required notices go to the log only (`log_reporter.go:17`). No UI shows them.

## internal/diagnostic

- **Purpose.** A 10-tier verification ladder (compile → lint → unit → curl → … → HITL; `ladder.go:173-178`) plus error analyzers.
- **Reached from:** agent escalation (`internal/agent/diagnostic_escalation.go:22-137`) and the `diagnose_next_tier` tool (`internal/tools/diagnose.go:49`).
- **Status: Internal.** `diagnostic.go:1` is still marked "orphan", but the agent now uses the package.

## internal/doctor

- **Purpose.** The comprehensive `overkill doctor` runner (`runner.go:42-79`) with check catalogues: config, db, providers, gateways, MCP/LSP, plugins, sync/acp, system (`internal/doctor/checks/*`). The `health/` subpackage adds a detect→repair→validate registry, which the daemon uses (`daemon.go:30`).
- **CLI flags:** `--json --fail-on --verbose --backup --restore` (`cmd/overkill/doctor.go:93-98`).
- **Reached from:** desktop Extensions → Health (`team.js:3404-3414`, `main.cjs:402`).
- **Status: Wired-in-desktop-UI** for checks. **`--backup`/`--restore` are CLI-only.** The legacy `NewDoctor` and the `fixes.go` auto-fixes (`checks.go:27`, `fixes.go:14-147`) have no callers outside the package (looks unused), so no "Fix" button is possible today.

## internal/drift

- **Purpose.** Two detectors. Intent drift (`commitments.go`, `inventory.go`, `intent.go`) extracts technology and structure commitments from the session goal, plan, standing orders and AGENTS.md/CLAUDE.md and compares them with manifest dependencies, file types and git new/changed files; divergences become `intent_drift` alerts once (`alerts.go`). Behavioural drift (`drift.go`) keeps a per-user baseline (tool calls per turn, error rate, session length) and flags z-score drift.
- **Reached from:** the api server's per-turn hook (`internal/api/fun_rpc.go` attachExclusives, `intent_drift.go`), `overkill drift check`, and `overkill run` for the behaviour baseline. Tunables in `[drift]`.
- **Status: Wired-in-desktop-UI.** Alerts → Check plan drift runs the CLI on the open workspace; Exclusives shows both rows with live counts.

## internal/introspection

- **Purpose.** Generates self-knowledge files with the cheapest model: CODEBASE.md, MODEL_CARD.md and others in `~/.overkill/introspection/` (`introspection.go:32-151`). Also a PRP generator (`prp.go:39-117`) and a deterministic project scanner (`scanner.go`).
- **Controls.** CLI `overkill introspect [--all] [--dry-run]` (`introspect.go:24-159`). Tool `overkill_introspect` (`internal/tools/introspect.go`). Walls use `WalkAndSummarize` (`internal/walls/arch_writer.go:85`).
- **Reached from:** CLI and tools. `overkill_introspect` is in the desktop `PANEL_TOOLS` allowlist (`main.cjs:344`), but no panel calls it.
- **Status: CLI-only.** `WritePRP`, `LoadPRPSnippet` and `LoadCodebaseSnippet` have no external callers.

## internal/atomicfile

- **Purpose.** Crash-safe temp-then-rename writes (`atomicfile.go:34`).
- **Reached from:** about 19 packages.
- **Status: Internal.**

## internal/api

- **Purpose.** The JSON-RPC/SSE server behind the desktop main window and the TUI.
  - HTTP routes `/rpc`, `/sse`, `/stream`, `/health`, `/api/goal`, `/api/plan` (`server.go:349-354`).
  - About 70 RPC methods (`server.go:466-613`).
  - Also: encrypted API key store (`secure_store.go:40`), session admission, persistence, coordination plumbing, canvas, evolution, features, extensions, skills, todo, usage reconciliation handlers.
- **Reached from:** `desktop-server` (`desktop_cmd.go:137-142`), `overkill tui` / `tui_launch.go`, `serve` (`serve_cmd.go:24`), `acp serve`, daemon.
- **RPC methods with no desktop caller:**
  - TUI-only: `todo.*`, `memo.*`, `thinking.set_level`, `mode.set`, `agent.steer/fork/undo/subagents`, `models.list/select`, `providers.list`, `session.usage/load/delete`, `sequential.queue`, `skills.list/toggle`, `config.get/update/theme/exists/create`, `gateway.test`, `wizard.catalog`, `/api/goal`, `/api/plan`.
  - Called by nobody: `session.audit`, `canvas.apply/reset`, `features.*` (desktop writes the file instead), `extensions.*` (desktop uses the CLI), `coordination.callback.*`, `coordination.transport.*`, `coordination.events`.
- **Status: Wired-in-desktop-UI** (it is the main-window backend). Many capabilities are TUI-only.

## internal/web

- **Purpose.** The browser UI: an embedded SPA (`static/`) served by `overkill web`.
  - Session, send, cancel, models and WebSocket events routes (`server.go:99-113`).
  - Canvas state, push, snapshot and reset (`canvas.go:28-31`). The canvas store is reused by api (`runtime_setup.go:126`).
  - Managed workflow records `/api/flows` (`flows.go:301-311`, `flow_store.go`).
  - DM pairing `/api/pairing/pending|approve|deny|known` (`pairing.go:14-17`).
- **CLI:** `overkill web [--listen]`, default 127.0.0.1:8420 (`cmd/overkill/web.go:36-206`).
- **Reached from:** a browser. The SPA's `app.js` only calls `/api/auth|info|sessions|send|cancel|models|events|canvas/*`.
- **Status: Web-UI-only.** **`/api/flows` and `/api/pairing/*` have no UI client.** The desktop's own phone remote (`desktop/src/remote.cjs`) is a separate implementation.

## internal/childruntime

- **Purpose.** Builds isolated child agents (delegation, audit children) above agent/tools/subagent to avoid import cycles (`runtime.go:34-47`, `audit_tools.go`).
- **Reached from:** `cmd/overkill/child_runtime_setup.go`, `audit_setup.go`; `delegate` (`delegate_cmd.go:33`).
- **Status: Internal** (reachable indirectly through `overkill delegate` and agent delegation).

## internal/claudecode

- **Purpose.** Runs the official Claude Code (and Codex) CLI under isolated account profiles (`CLAUDE_CONFIG_DIR`). It provides an account store (`accounts.go:49-87`, env `OVERKILL_AGENT_ACCOUNTS_DIR` :45), a runner and pool (`runner.go:26-272`), and an MCP server named `overkill-accounts` with `list_accounts` and `delegate` tools (`mcp.go:43,164-169`).
- **CLI:** `overkill claude add|remove|login|status|start|delegate|mcp` (`claude_accounts_cmd.go:23-269`).
- **Reached from:** the desktop team window starts `overkill claude mcp` for each session with the desktop's own account dir (`desktop/src/agent-hub.cjs:1600`).
- **Status.** The MCP delegate is **Wired-in-desktop-UI (team window, implicit)**. Account management through `overkill claude add/login` is CLI-only and separate from the desktop's own account list (agent-hub.cjs).

## internal/testpg / internal/testsocket

- **Purpose.** Isolated PG schemas for integration tests (`OVERKILL_REQUIRE_TEST_DB=1`), and short Unix-socket paths for tests.
- **Reached from:** 87 and 4 `_test.go` files respectively. No non-test importers.
- **Status: Test-only.**

---

## Service features with no desktop surface (ranked)

Ranked by how much built, working functionality is hidden and how often a user would want it.

1. **Safety profiles and scanners (`user.yaml`: profile yolo/default/paranoid/enterprise/remote, scanners, permissions, hooks).** `internal/config/profiles.go:32-150`, `user_overrides.go:43-150`. Nothing writes the file. *Suggested place:* team window → Extensions → Backend settings, a new "Safety profile" section with a profile picker and scanner toggles. The main window's Provider settings autonomy picker would link to it.
2. **Structured config editing that actually reaches the main-window backend.** Provider settings regenerate the backend `config.toml` and can set only 5 values (`settings.cjs:99`). The Backend settings `config set` box edits a different file. The TUI ConfigTab's cost and compaction fields are dropped by `config.update` (`internal/api/handlers.go:426-503`). *Suggested place:* main window → Provider settings → "Advanced" (fallback models, max turns, cost limits, compaction), backed by `config.update` with the missing keys added.
3. **Alerts inbox (behaviour monitor findings, task-completion alerts, drift findings).** `cmd/overkill/behavior_ticker.go:129-133`, `task_completion.go:31-35`, `journal/alerts.go:16`, `drift/drift.go:143`. *Suggested place:* team window header bell, plus Memory → Journal "Alerts" sub-tab.
4. **SOP (procedure) authoring, run, approve, pause and resume.** `automation/sop.go:100-358`; the Procedures tab is list-only (`team.js:3309-3311`). *Suggested place:* team window → Automation → Procedures, with New/Run/Approve step/Pause/Resume/Cancel buttons and a webhook URL/token display (SOP webhook, `daemon.go:395-403`).
5. **Routines (event → action with cooldown).** `overkill routine` (`routine_cmd.go:24-174`) and daemon `routine.*`. *Suggested place:* team window → Automation, a new "Routines" tab beside Alarms and Scheduled.
6. **Automatic memory (`auto_memory`) on/off and a fact viewer.** `automemory/configured.go:22-50`. *Suggested place:* team window → Memory, a new "Remembered facts" tab with an enable toggle, entry limit and TTL, and a per-fact delete.
7. **Completion notifications (webhook/gateway sinks).** `events/sinks/webhook.go:25`, `gateway.go:25`; only the log sink is wired (`internal/api/handlers.go:1305`). *Suggested place:* team window → Gateways dialog, "Notify me when a run finishes" (choose a channel or webhook URL).
8. **WhatsApp gateway and pairing; HTTP bridge (SMS/iMessage sidecars).** `cmd/overkill/whatsapp_cmd.go:96-101`, `bridge_cmd.go:26`; missing from `gateways.cjs:17-60`. *Suggested place:* team window → Gateways, a WhatsApp channel card with a QR pairing view, and a "Bridge" card.
9. **Sync setup (backend, git/S3/file credentials) and auto-push.** `sync_cmd.go:83` (`setup`), config.go:508. *Suggested place:* Backend settings → Sync, a backend form instead of only Status/Push/Pull.
10. **Share a session as a link.** `share/render.go:18`, `upload.go:25`. *Suggested place:* main window chat header, next to Export transcript.
11. **ACP server (let other agents talk to Overkill) and peer setup.** `overkill acp serve|token|ping`, `agent-peers configure|revoke`. *Suggested place:* main window peers panel, an "External access" section (start/stop, token copy, peer credentials).
12. **Coordination callbacks/webhooks and transport.** RPC `coordination.callback.*`, `coordination.transport.*` (`internal/api/server.go:467-474`). *Suggested place:* main window peers panel → peer detail → "Webhooks".
13. **Database backup/restore.** `overkill doctor --backup/--restore` (`doctor.go:97-98`). *Suggested place:* team window → Extensions → Health, Backup/Restore buttons.
14. **Playbook, task, tag editing and detail views.** The tabs are list-only (`team.js:3171,3182-3188`). *Suggested place:* the existing Memory tabs: open/edit/delete for playbooks, close/note for tasks, add tag.
15. **Introspection files.** `overkill introspect`; the tool is already allowlisted (`main.cjs:344`). *Suggested place:* Extensions → Health, "Regenerate self-knowledge files".
16. **Background task ledger.** `automation/ledger.go:85`; `overkill task list` is effectively broken outside the daemon (`task.go:23`). *Suggested place:* team window → Automation, an "Activity" tab fed by a daemon socket op.
17. **Allowlisted but unused panel tools.** `journal_timeline`, `cron_list`, `regression_list`, `checkpoint_list`, `skill_extract`, `overkill_introspect` (`main.cjs:344`; no caller in team.js). *Suggested place:* `checkpoint_list` and `regression_list` in a session's detail drawer; `skill_extract` in the main window evolution panel.

### Dead or duplicate code worth a decision (not UI gaps)

- `internal/flows`: no importers.
- `daemon.JobStore` / ACP `/v1/jobs`: never constructed.
- `session` stash, retention and export: no callers.
- The `memory_*` tools: never registered.
- `journal` compression queue, observations and vectors: no external callers.
- The legacy `internal/slack` next to `gateway/slack`.
- The legacy doctor `NewDoctor`/`fixes.go`.
- `settings.UISchema`.
- The `overkill thread` and alerts path mismatches against `ConfigDir()` on Windows.
