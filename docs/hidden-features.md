# Overkill features that exist but are not in the desktop UI

Date: 2026-11-24. Branch `feat/claude-accounts`.

## How the desktop is split today

The desktop app has two views:

- **Chats view.** This is the original view and opens at launch. It talks to the Go backend (`overkill desktop-server`) and only works with an API-key provider set in Provider settings. It covers:
  - chats
  - flow status
  - project-skill drafts
  - clarifying questions
  - canvas (read-only)
  - the agent coordination, contracts and usage-reconciliation suite
  - the stop-all button
- **Team view** ("AI accounts & team"). This is the newer view. It drives the Claude Code and Codex CLIs on your own accounts. It uses **none** of the Go backend's features; its only link to it is the `overkill claude mcp` delegation helper.

The table in section 1 is everything the Go backend can do that appears in **neither** view. Everything listed in section 1 is real code with tests, and is reachable from the CLI, the API or the daemon. Items marked † are complete but never started (dead wiring).

## 1. Built in the backend, missing from the UI

| # | Feature | What it does | How it's reached today | Needs from you |
|---|---|---|---|---|
| 1 | **Messaging gateways** | Telegram, Discord, Slack, Signal, Matrix, Mattermost, WhatsApp (Cloud API and whatsmeow QR pairing), SMS/iMessage bridge | `overkill telegram` etc., `overkill daemon start`, `gateway.test` RPC | bot tokens |
| 2 | **DM pairing** | approve, deny or list unknown senders. The gate that would stop the bot answering an unknown sender is not wired (nothing sets `Dispatcher.Pairing`), so nothing writes to this store yet | `overkill pairing`, web `/api/pairing/*` | — |
| 3 | **Daemon** | always-on background process: gateways, cron, alarms, routines, sweeps | `overkill daemon start/stop/status/install` | — |
| 4 | **Cron jobs** | scheduled agent runs; results are sent to a chat gateway, held until you're idle | daemon (Postgres cron) | — |
| 5 | **Alarms** | timed wake-ups the agent can set for itself | daemon socket `alarm.*`, agent tool | — |
| 6 | **Routines** | event → action rules with cooldowns | `overkill routine`, socket `routine.*` (forwarding of agent events is †) | — |
| 7 | **Standing orders** | stored rules; not injected into the prompt, so the agent sees them only when it calls `standing_order_list`. The intent-drift check reads them as plan commitments | `overkill orders`, agent tool | — |
| 8 | **SOP procedures** | step-by-step procedures; webhook trigger `POST /sop/{id}` is † | daemon | — |
| 9 | **Completion actions** | when a task finishes: notify Slack/Matrix/Signal/Discord/Telegram, git push, open PR, deploy | daemon and `serve` | — |
| 10 | **Long-term memory** | semantic and episodic memory, memory DAG, auto-extracted facts, segments | agent tools, `memo.*` RPC | — |
| 11 | **Personality / SOUL** | soul.md identity, tone, memo phrases, frustration detection | `~/.overkill/soul.md`, `memo.*` | — |
| 12 | **Playbooks and learnings** | playbooks that improve from corrections; credit assignment (in memory, no report yet). Reflexion notes exist in code but no reflector is wired | agent runtime | — |
| 13 | **Skills manager** | list and toggle skills, search and install from ClawHub with a safety scan, block list | `overkill skill`, `skills.*` RPC | registry token (optional) |
| 14 | **Plugins and extensions** | install plugins from git, doctor, enable/disable plugins, MCP servers, hooks and skills in one place. Plugin tools, slash commands and hooks are not loaded into sessions yet | `overkill plugin`, `overkill extensions`, `extensions.*` RPC | — |
| 15 | **Modules updater** | update bundled skills, dependencies and plugins | `overkill modules` | — |
| 16 | **Model routing** | smart router picks a model per request; preview; cheapest model in a family | `overkill route`, `models.*` RPC | — |
| 17 | **Thinking level and modes** | reasoning effort, plan/auto mode for backend chats | `thinking.set_level`, `mode.set` RPC | — |
| 18 | **Session tools** | fork, undo, steer, delete, audit log, per-session usage | `agent.fork/undo/steer`, `session.*` RPC | — |
| 19 | **Snapshots, share, sync** | export sessions, share as an HTML link, sync sessions to file/S3/git | `overkill snapshot/share/sync` | S3 or git remote for sync |
| 20 | **Todos and task graph** | per-session todo list; task graph across sessions; background task ledger | `todo.*` RPC, `overkill thread`, `overkill task` | — |
| 21 | **Subagents** | named subagents (explore/plan/verify/custom). `run --lats` exists, but its branches share one agent and workspace, so the second branch fails with "agent: already running" and the race is one ordinary run | `overkill delegate`, `agent.subagents`, `run --lats` | — |
| 22 | **Journal** | flight recorder replay, LLM-written session diary, live SSE dashboard | `overkill journal replay/narrate`, `/dashboard/events` | — |
| 23 | **Behaviour monitor** | scans sessions for behaviour problems; extracts failed hypotheses | `overkill monitor`, `overkill failhypo`, daemon every 5 minutes | — |
| 24 | **Safety checks** | hallucination scan, claim audit, post-write syntax verify, prompt-injection and MCP shield, skill scanner | agent runtime, `overkill skill scan` | VirusTotal key (optional) |
| 25 | **Go checkpoints** | file snapshots before destructive operations; list, restore, prune | `overkill checkpoint` | — |
| 26 | **Doctor** | self-test of every subsystem; database backup and restore | `overkill doctor`, `status.health` | — |
| 27 | **Config editor and setup wizard** | view and edit config.toml, provider wizard, theme | `overkill config/setup`, `config.*`, `wizard.*` | — |
| 28 | **Self-update** | update from GitHub releases, with rollback | `overkill update` | — |
| 29 | **Introspect** | generate CODEBASE.md, MODEL_CARD.md, KNOWN_ISSUES.md and ARCHITECTURE.md from a generic prompt per file; no repository content is read | `overkill introspect` | — |
| 30 | **Voice in/out** | whisper.cpp transcription, TTS agent tool | `multimodal`, `tools/tts` | whisper model |
| 31 | **Image generation and vision** | image generation tool; describe images for text-only models | agent tools | image API key |
| 32 | **Agent browser and web tools** | headless Chrome the agent drives, web search and fetch | agent tools, `overkill browser test` | Chrome |
| 33 | **Canvas editing** | the UI can only read the canvas; push and reset exist | `canvas.apply/reset`, web `/api/canvas/*` | — |
| 34 | **Web UI** | browser version of Overkill with a token login (use it from your phone on your network) | `overkill web` | — |
| 35 | **ACP server and peers** | other agents message Overkill over HTTP; peer credentials; remote tasks | `overkill acp`, `overkill agent-peers` | — |
| 36 | **Coordination webhooks** | callback subscriptions, deliveries, retry | `coordination.callback.*` RPC | — |
| 37 | **Pre-push check** | lint and test gate, ASCII push preview | `overkill check`, `overkill push` | — |
| 38 | **Feature flags** | percentage rollout and overrides from features.toml | loaded, but nothing checks a flag (inert) | — |

Dead code, complete but never started: the `flows` registry package, `speculation` (idle next-action prediction), the SOP webhook server, the routine event forwarder, the parallel runner, the recalibration probe. `overkill gateway` claims to run all gateways but only prints them. `overkill daemon start` does run them.

## 2. Features other harnesses have that Overkill has nowhere

Taken from Hermes, OpenClaw, pi, Omnigent, Claude Code and Codex docs (late 2026).

| Feature | Who has it |
|---|---|
| Email, Teams, Google Chat, iMessage (BlueBubbles), IRC, LINE, WeChat/Feishu/QQ/DingTalk channels | Hermes, OpenClaw |
| Live voice conversation mode, wake word, phone-call channel | Hermes, OpenClaw, Codex |
| Agent writes and refines its own skills after hard tasks | Hermes |
| Named bots, each with its own model, memory and chats, working together in group chats | Hermes Bot Mode, OpenClaw routing |
| Remote execution backends: Docker, SSH, Modal, Daytona, E2B | Hermes, Omnigent |
| Device nodes: phone camera, screen, location, notifications, run on a paired machine | OpenClaw |
| Music and video generation | OpenClaw |
| Mobile app or remote control of a running session, push notifications | Claude Code, Codex, Omnigent |
| Live session sharing and co-driving | Omnigent, Claude Code |
| Spend budgets and tool-call caps per session or agent | Omnigent (Overkill has per-request coordination budgets only) |
| Model failover | OpenClaw, Claude Code |
| Import settings, memory and skills from other agents | Hermes |
| Debate mode: two vendors argue until they agree | Omnigent (Overkill has side-by-side compare) |
| Session tree view with branches | pi |
| Extension API with UI hooks (dialogs, hotkeys, custom tools) | pi, OpenClaw |
| Trajectory export and RL tooling | Hermes |

## 3. Suggested order for piping into the UI

1. **Bridge the two views.** Give Claude Code and Codex sessions the backend's powers as MCP tools from one local `overkill` MCP server: memory, alarms, cron, gateways send, canvas, todos, skills. Then account sessions get the backend features without an API key.
2. **Gateways panel.** Tokens stored with safeStorage; start/stop per gateway; pairing approvals; test button; incoming chats routed to a chosen account session (Claude Code or Codex) or to the backend agent.
3. **Daemon and automation panel.** Daemon on/off; cron jobs, alarms, routines, standing orders and SOPs in one list, alongside the schedules already in the team view.
4. **Memory and personality panel.** Browse, search, edit and delete memories; edit soul.md; playbooks and learnings.
5. **Skills, plugins and extensions manager.** Covers ClawHub search and install with the scan, toggles and plugin doctor. Merged with the existing project-skills drafts.
6. **Health and settings.** Doctor results, config editor, update, backup and restore, models and routing preview.
7. **Journal and monitor.** Session replay, diary, behaviour scan, failed hypotheses.
8. **Voice.** Mic button using the existing whisper transcription; TTS readout.
9. **Share, snapshot and sync** actions on any session; web UI toggle with a QR code for your phone.
10. **Gaps from section 2.** Remote backends, debate mode, failover, budgets, email channel.

## 4. What is wired now

Status on 2026-11-24, all in the team view. "Verified" means a real-app Playwright run (Haiku for agent turns, real Docker for runtimes and the database).

| Area | Where in the app | Status |
|---|---|---|
| Overkill tools in Claude Code and Codex sessions | every session gets the `overkill-tools` MCP server (`overkill tools-mcp`), about 100 tools | verified: a Haiku session read a standing order back |
| Gateways (Telegram, Discord, Slack, Signal, Matrix, Mattermost) | Gateways panel: sealed tokens, start/stop, traffic log, pairing; chats go to an account session | relay verified; real bot tokens not tested |
| `overkill gateway` | now really runs the gateways (`--relay` sends chats to the desktop) | fixed |
| Database | Automation → Setup: private Postgres in Docker on loopback, from a local image (`--pull never`), sealed password; or your own URL | verified |
| Daemon | Automation → Setup: start/stop with live output | verified: cron, routines, monitor, RPC socket start |
| Alarms | Automation → Alarms | verified: set, list, cancel through the daemon (alarm-table schema clash fixed) |
| Cron jobs | Automation → Scheduled; new `overkill cron list/add/rm/pause/resume/runs` (live through the daemon socket, else straight to the database) | verified: add, pause, delete. Jobs are shell commands run with `sh -c`, so on Windows they need Git Bash on PATH to fire |
| SOP procedures | Automation → Procedures (read-only list) | listed |
| Memory, soul.md, standing orders, learnings, playbooks, notes, tags, tasks, failed ideas | Memory panel | verified |
| Journal and behaviour monitor | Memory → Journal: desktop sessions are now written to the flight recorder; replay, diary, behaviour scan, scan today | replay verified; `journal`/`monitor` read the wrong folder on Windows (fixed) |
| Skills, plugins, extensions, doctor, updates | Extensions & health panel | verified |
| Feature flags and config editor | Extensions & health → Backend settings (`features.toml`, `config show/set`, e.g. `agent.fallback_models`) | built |
| Sync | Backend settings → Sync status / push / pull (`sync.backend` set in the config form) | built; needs a backend |
| Share and snapshot | session menu → "Export as a web page (HTML)" and Markdown; Overkill's own `share` and `snapshot` are for its native sessions | built |
| Voice | mic button for dictation, wake word, read replies aloud (Windows speech) | verified voices list |
| Phone and push | Phone & push panel: pairing QR, LAN toggle, ntfy push | verified pairing |
| Spending caps, failover | Usage → Limits and failover | verified |
| Debate | Debate panel | verified |
| Named bots | Bots panel: persona, model, effort, own Overkill memory | verified with Haiku |
| Group chat between bots | Bots → Group chat (or the palette): @mentions route messages, replies that mention another member are passed on, with a hop limit | verified with two Haiku bots |
| Agent-written skills | "Save as skill" on answers; optional suggestion after long tasks | verified |
| Import from other agents | Memory → Import (Hermes, OpenClaw, Claude Code, Codex, Cursor) | verified scan |
| Remote runtimes | Runtimes panel: SSH host, running container, fresh container per session | verified with real Docker |
| Goal mode | `/goal` or the palette: like a loop, but a Haiku judge reads each answer against the goal and sends back what is missing | unit-tested with the fake CLI; dialog verified in the real app; a real Haiku run is blocked while the default Claude Code login has a billing problem |
| Session limits | `/limits` or the palette: a dollar budget and a tool-call cap for one session; going over stops the turn and refuses new messages | unit-tested; dialog verified in the real app |
| Best of N | palette → "Best of N": one task on 2–4 builder accounts, each in its own worktree; "Use this one" merges that branch and removes the others | unit-tested with real git worktrees |
| Questions and plan approval | Claude Code's AskUserQuestion and Codex's request_user_input show as a question card (choices, multi-select, your own answer); Claude Code's ExitPlanMode shows the plan with "Approve, ask before edits", "Approve, accept edits" and "Keep planning" with feedback. Before this they appeared as "Allow AskUserQuestion?" | unit-tested against both fake CLIs (Codex message shapes checked against `codex app-server generate-json-schema`); cards verified in the real app |
| Resume after a usage limit | with no failover account, the session waits for the limit window to reset (or retries every 30 minutes when the reset time is unknown, up to 12 times), then tells the agent to carry on. A bar shows when, with Cancel; your own message cancels it; Usage → Limits has the switch | unit-tested; bar verified in the real app |
| Fan out | palette → "Fan out": one prompt with `{{item}}` run over up to 50 items, 1–6 at a time, shared out across the accounts you pick; answers in a table, "Copy as Markdown"; optional worktree per item (up to 12) | unit-tested |
| Safety hooks | every local Claude Code session runs `overkill hook pre-tool` and `post-tool` as Claude Code hooks, only on the tools they check (about 0.2 s a run). Before a tool: destructive commands (the monitor's detector) and reads of SSH keys, Codex/Claude/AWS credentials ask for approval; writes to protected paths are refused. After: prompt injections in web, MCP and shell output are flagged to the model (local file reads are not scanned; the scanner over-flags code), and written files are syntax-checked and audited for test-only edits. Fails open: a hook error never blocks the agent. Codex sessions get the same checks through the hub (below) | Go tests for every rule; hook commands checked through Git Bash with the rebuilt binary. Not yet run inside a live Claude Code turn (the default login's billing problem) |
| PR agent | palette → "PR agent", through your signed-in `gh`: watch one PR and its red CI (failing checks with the error lines from `gh run view --log-failed`), new review comments and merge conflicts go to the account you pick, which may push only if you allow it; or watch the repository and send each new PR to an account for review. Polls every minute while the app is open; stops when the PR is merged or closed | unit-tested with a fake `gh`; one real read-only poll of this repo's PR #30 produced the CI prompt with the right errors; dialog verified in the real app |
| Email gateway | Gateways panel → "Email (IMAP and SMTP)": watches a mailbox (IDLE, or polling), answers by reply email in the same thread. Only addresses or @domains you list are answered, and by default only mail your provider marked as passing DMARC, DKIM or SPF for the sender's domain (forged From lines are ignored, never answered). Auto-replies and bulk mail are skipped; first start only takes unread mail from the last 15 minutes. Uses `github.com/emersion/go-imap/v2` (beta.9) | Go tests against go-imap's in-memory IMAP server and a local SMTP server; desktop-written config parsed by `overkill gateway`; panel fields verified in the real app. Not yet tried against a real provider (Gmail, Fastmail, Outlook) |
| Codex safety checks | Codex has no hook for "ask", so the hub runs the same `overkill hook` checks itself: a command or file change the checks refuse is declined automatically ("Overkill refused: …"); one they flag shows a highlighted approval card with the reason; injection flags in finished command, MCP and file-change output are steered into the running turn, or sent with the next message | unit-tested against the fake Codex CLI |
| Sub-agent activity | a Claude Code sub-agent's (Task tool) tool calls and text are grouped inside the Task call that started it, instead of mixing into the main answer | unit-tested with the fake CLI |
| Training data export | palette → "Export conversations for training": every saved Claude Code and Codex conversation in the workspace, tool calls and results included, as JSONL in OpenAI chat format or ShareGPT; strings that look like keys or tokens become `[REDACTED]` | unit-tested on Claude Code transcripts and Codex threads |
| Voice conversation | Voice settings → "Conversation mode": answers are read aloud and the mic opens again when reading ends; "goodbye" or "stop listening" ends it; hands-free goes back to waiting for the wake word after a pause | code only; not tried with a real microphone |
| Session tree | forks remember their parent; History shows forks indented under the session they came from | unit-tested |
| Dev server check | palette → "Dev server check": loads your dev server in the browser pane and lists console errors, failed loads and 4xx/5xx responses; with the automatic check on, it runs after every turn that changes files and sends the problems, with a screenshot, back to that session (at most 3 rounds in a row) | verified in the real app against a local server with a console error and a 404 |
| Security scan | palette → "Security scan": gitleaks over the workspace (secrets redacted), semgrep only with the workspace's own `.semgrep.yml` (nothing downloaded), and npm audit / govulncheck only when you turn on dependency audits (they contact the npm registry and the Go vulnerability database). Optionally a reviewer account red-teams the workspace for security with the findings as a start; "Send findings to the current session" asks the builder to fix them | parsers unit-tested; a real gitleaks scan verified in the real app |
| Claude Code plugins | palette → "Claude Code plugins": per account, add and remove marketplaces, install, update, enable, disable and uninstall plugins, for that account or for this workspace. A plugin that installs by running a command from its marketplace shows the command first and installs only that exact command | unit-tested with the fake CLI; the panel listed the real account's catalog in the real app (nothing installed) |
| Teams, Google Chat, LINE, Feishu/Lark, DingTalk | Gateways panel. Teams, Google Chat, LINE and Feishu are webhook channels on one shared loopback listener (`[gateways] webhook_listen`, default 127.0.0.1:8789, paths /teams, /googlechat, /line, /feishu) that you publish with a tunnel; every request is verified (Bot Framework JWT, Google OIDC/chat@system JWT, LINE and Lark signatures) before it reaches an agent. DingTalk connects out over Stream mode. Group chats need an @mention by default; allowed users per channel | Go tests per channel against fake servers and signed requests; desktop-written config parsed by `overkill gateway --list`. Not tried against the real services |
| Remote runs | palette → "Remote runs": Claude Code or Codex started detached on an SSH runtime or in a Daytona or E2B sandbox, so it keeps going while this PC is off; the app picks up the output when it is back; continue, stop, transcript, remove. Cloud API keys are encrypted with the OS keychain. Modal is not supported (no REST API) | unit-tested against a fake SSH host and fake Daytona/E2B servers; panel, encrypted key storage and an unreachable-host error verified in the real app. No real SSH host or sandbox run yet |
| Desktop extensions | palette → "Desktop extensions": folders with `extension.json` in the app's extensions folder (or a trusted workspace's `.overkill/extensions`) add commands, slash commands (in the composer's / menu) and panels (sandboxed iframes on `overkill-ext:`). Code runs in its own process, each call checked against the permissions it lists, under Node's permission model where the runtime supports it (the dialog says "Sandbox active" or "Sandbox not active"); example in `desktop/examples/extensions/standup` | unit-tested; the example extension ran sandboxed, its command answered and its panel reached the app through the bridge in the real app |
| Machine policy | an administrator's `policy.json` (`%ProgramData%\Overkill`, `/Library/Application Support/Overkill`, `/etc/overkill`): allowed providers, runtimes, workspaces and extensions, per-account and per-session spend caps, gateways/extensions/auto-resume/telemetry off, locked settings (safety hooks, auto-resume, permission mode, worktrees…). A broken file locks everything down instead of failing open | unit-tested (policy and hub enforcement); banner and the gateways block verified in the real app |
| Telemetry export | palette → "Telemetry export": OpenTelemetry spans per turn and tool call, plus turn, cost and token metrics, over OTLP/HTTP to your own collector; header values encrypted; prompts and answers only if you include them | exporter unit-tested against a local HTTP collector; settings verified in the real app. Not tried with a real collector |
| Workflows | palette → "Workflows and webhook triggers": saved JSON workflows of prompt, fan-out, parallel, judge (sends work back until it passes), shell and if steps across accounts; built-ins to copy; inputs form, live step tree with links to each step's session. Shell steps need an explicit opt-in and never see templated text (inputs arrive as `WF_INPUT_*` variables) | unit-tested with a fake CLI; a shell workflow ran from the panel in the real app |
| Webhook triggers | same panel: a secret loopback URL per trigger starts a workflow (inputs from payload paths) or sends a prompt with `{{payload.path}}`; optional GitHub `X-Hub-Signature-256` secret; rate limit, size cap, rotate URL | unit-tested; a real POST to the trigger URL ran a workflow in the real app (wrong token → 404) |
| IRC, iMessage, WeCom, QQ, Twilio | Gateways panel. IRC (TLS, SASL), iMessage through a BlueBubbles server, and the QQ bot connect out; WeCom (127.0.0.1:8791/wecom/callback) and Twilio SMS and voice calls (127.0.0.1:8792/twilio/...) are webhook channels behind a tunnel, with signatures checked. iMessage and Twilio refuse to start without an allowlist | Go tests against fake servers and the published signature vectors; desktop-written config parsed by `overkill gateway --list`. Not tried against the real services |
| IDE integration | the VS Code extension in `ide/vscode` (also Cursor and Windsurf) finds the app through `~/.overkill/ide/<pid>.json` and connects over a loopback WebSocket with a token. It shares the selection, open files and problems, and has "Ask Overkill about this" commands that fill the composer. In the app: "Insert the selection from VS Code", and "Review in editor" / "Open" on each changed file (the editor's diff view; accept keeps your edits, reject undoes the file) | bridge unit-tested, extension tested against a stub `vscode` module; a WebSocket client verified the token check, selection and openFile in the real app. Not yet run in a real VS Code |
| Repo map | `overkill repomap`, the `repo_map` tool every Claude Code and Codex session gets through Overkill's tools, and palette → "Insert a ranked map of this repository": files ranked by PageRank over symbol references (Go parsed properly; JS/TS, Python, Rust, Java by patterns), top files with signatures within a token budget | Go tests; command run on this repo |
| Video and music generation | `generate_video` and `generate_music` tools over fal.ai's queue API (Kling video, Stable Audio by default; models and output folder are `[media_gen]` settings) | Go tests against a fake queue. Needs a FAL_KEY; no real generation run |
| Worktree isolation for delegated agents | `overkill delegate --isolate [--merge] [--keep]` and contract `isolation: "worktree"`: each sub-agent works on its own `overkill/delegate/...` branch; the branch and a diff summary come back, and `--merge` merges only when clean | Go tests with real git worktrees |
| Orchestrated teams | sidebar → "Orchestrate a team": one account (usually Codex) leads with `overkill-team` MCP tools (`start_worker`, `wait_for_reports`, `message_worker`, `answer_worker`, `worker_status`, `stop_worker`, `list_team`) relayed by `overkill mcp-bridge` to a loopback server with a per-team token. Workers are live sessions on any account (own tab, chips on the orchestrator's panel); each finished turn is a report; in autopilot their approvals, questions and plans go to the orchestrator, in yolo they run with full access | unit-tested with fake CLIs (approve, deny with reason, report delivery, full access, read-only Codex worker) and the real `mcp-bridge` binary; Go tests for the relay. No live model run yet |
| Default modes and yolo | sidebar → "New sessions start in" (Claude Code / Codex, incl. Full access), palette mode entries per session, "Safety checks" switch; auto-review, auto-skills and safety checks now survive restarts; main window "Approvals" offers supervised, safe, yolo and auto | unit-tested; e2e test written |
| Roles optional | accounts default to "Any job"; reviews pick any free account (reviewer role first, Codex next); role-less Claude accounts delegate to each other (never to themselves) | unit and Go tests |
| Dead code from section 1 | speculation, SOP webhook, routine forwarder, parallel runner, recalibration probe now started (flags default off where they cost model calls); `flows` is a setup-wizard registry, not dead | wired |

Still open: Modal sandboxes (Modal has no REST API, only SDKs). Fixed on 2026-11-24: cron run logs now keep each job's output (last 64 KB), `failure_count` resets after a success, and `monitor scan` has a destructive-action detector and reads desktop sessions (it used to see no commands in them at all).
