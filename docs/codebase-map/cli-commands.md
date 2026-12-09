# `overkill` CLI commands

The `overkill` binary is a Cobra CLI in `cmd/overkill/`. Each command file registers itself in an `init()` with `rootCmd.AddCommand(...)`. Running `overkill` with no arguments opens the setup wizard when no provider is configured. Otherwise it launches the Ink TUI (`root.go:178-191`). There are 55 top-level commands and 90 subcommands. Five are machinery the desktop app spawns:

- `desktop-server` runs the main chat's agent backend.
- `tools-mcp` serves Overkill's tools to panels and agent sessions.
- `hook` provides safety hooks for Claude Code and Codex.
- `mcp-bridge` connects the team orchestrator.
- `claude mcp` provides delegation tools for the lead account.

About 30 user-facing subcommands are surfaced in the desktop, all in the team view's sidebar dialogs and its Ctrl+K palette:

- Memory > Journal
- Automation > Scheduled
- Extensions (all of its tabs)
- Gateways

The main chat UI (`renderer.js`) does not shell out to the CLI at all. It talks JSON-RPC to `desktop-server`, using `session.*`, `agent.*`, `flow.list`, `canvas.state`, `clarify.poll`, `evolution.*` and `coordination.*` (`desktop/src/main.cjs:772-858`). The TUI never spawns CLI subcommands either. `overkill tui` hosts the API server in-process and the TUI calls it over HTTP JSON-RPC (`cmd/overkill/tui.go:31-81`, `tui/src/backend/client.ts:10-27`).

**Correction to the brief.** The "team window" is not a separate window. `main.cjs:84` creates a single `BrowserWindow`, and `index.html:17-19` loads both `renderer.js` and `team.js`. The team UI is the `#team-view` section, toggled by the "AI accounts & team" button (`index.html:29-32`). Below, "team view" means that section.

**How desktop reaches the CLI:**

- `runOverkill(...)` for the `desktop:cli:*` IPC handlers: `main.cjs:396-472`, preload `preload.cjs:68`.
- `backend.cjs:73` runs `desktop-server`.
- `daemon.cjs:18,34` runs `daemon start` and `daemon stop`.
- `gateways.cjs:329,362-380` runs `gateway --relay` and `pairing ...`.
- `backend-tools.cjs:21` and `agent-hub.cjs:1069` run `tools-mcp`.
- `agent-hub.cjs:1567,1581` runs `hook`.
- `agent-hub.cjs:1600` runs `claude mcp`.
- `team-orchestrator.cjs:137` runs `mcp-bridge`.

**Database caveat (worth knowing, partly inferred).** CLI calls made from the desktop get `DATABASE_URL` from the Docker database started in Automation > Setup (`database.cjs:32`, `backend-tools.cjs:9-11`). The main chat's `desktop-server` instead owns a bundled Postgres under `<home>/postgres` (`backend.cjs:73`). Many CLI commands read `DATABASE_URL` directly: `session`, `share`, `snapshot export`, `sync`, `usage`, `routine`, `acp serve` and `web`. So they likely do **not** see the main chat's sessions unless the two are pointed at the same database. I did not verify this at runtime.

## Summary table

Status key:

- **Wired**: Wired-in-desktop-UI.
- **Palette/hidden**: Desktop-palette-or-hidden.
- **CLI-only**: no desktop surface.
- **Hidden/internal**: machinery, not meant to be typed.
- **Looks unused**: evidence given in the entry.

### User-facing

| Command | Purpose | Reached from | Status |
|---|---|---|---|
| `overkill` (root) | Setup wizard if no provider, else TUI | CLI | CLI-only |
| `tui` | Ink terminal UI plus an in-process API server | CLI, TUI | CLI-only |
| `run` | Interactive REPL agent loop on stdin | CLI (cron jobs, by suggestion) | CLI-only |
| `setup` | Interactive provider wizard | CLI | CLI-only |
| `config show/set` | Print config (masked) / set a key | team view: Extensions > Backend settings | Wired |
| `config get/init/validate/migrate` | Config utilities | CLI | CLI-only |
| `model list/set` | List catalog models / set default | CLI | CLI-only |
| `route preview/family` | Explain smart-router picks | CLI | CLI-only |
| `delegate` | Run a task on an Overkill sub-agent, optionally in an isolated worktree with merge | CLI | CLI-only |
| `claude add/remove/login/status/start/delegate` | Multi-account Claude Code driver | CLI. The team view reimplements it in JS. | CLI-only (feature duplicated) |
| `checkpoint list/restore/prune` | File snapshots taken before destructive tools | CLI | CLI-only |
| `worktree list/release/prune` | Clean up sub-agent worktrees | CLI | CLI-only |
| `thread list/show/close` | Cross-session task graph | CLI | CLI-only |
| `task list/get` | Background task ledger | CLI | Looks unused (in-process ledger is always empty) |
| `session list/show/delete` | Postgres sessions | CLI | CLI-only |
| `share` | Render a session to HTML and upload it to a paste service | CLI | CLI-only |
| `snapshot list/export` | Session JSON snapshots | CLI | CLI-only |
| `sync status/push/pull` | Session sync to a remote backend | team view: Extensions > Backend settings | Wired |
| `sync setup` | Sync wizard | CLI | CLI-only |
| `usage` | Token usage and cost from Postgres | IPC exists, no UI caller | Palette/hidden (dead IPC) |
| `journal replay/narrate` | Flight-recorder replay / diary entry | team view: Memory > Journal | Wired |
| `monitor scan/scan-day` | Behaviour detectors over the journal | team view: Memory > Journal | Wired |
| `failhypo extract/list/search` | Failed-hypothesis records | CLI. Search via the tools-mcp tool. | CLI-only |
| `orders list/add/rm/toggle` | Standing orders | CLI. The team view uses tools-mcp tools instead. | CLI-only (feature duplicated) |
| `cron list/add/rm/pause/resume/runs` | Daemon cron jobs | team view: Automation > Scheduled | Wired |
| `routine list/add/rm/enable/disable` | Event-to-action automations | CLI | CLI-only |
| `daemon start/stop` | Background daemon | team view: Automation (daemon toggle) | Wired |
| `daemon status/install` | PID and uptime / print systemd unit | CLI | CLI-only |
| `estop` | Kill the daemon and session owners | CLI. The desktop has its own e-stop. | CLI-only |
| `repomap` | PageRank repository map | team view palette: "Insert a ranked map of this repository" | Palette/hidden |
| `extensions` (+ `enable/disable`) | Extension inventory and toggles | team view: Extensions > Installed | Wired |
| `skill search/install/list` | ClawHub skills | team view: Extensions > Skill store | Wired |
| `skill scan/block-list` | Safety scan / refused skills | CLI | CLI-only |
| `plugin list/install/remove/doctor` | Plugins | team view: Extensions > Plugins | Wired |
| `modules check` | Bundled module updates | team view: Extensions > Updates | Wired |
| `modules list/update` | List / apply module updates | CLI | CLI-only |
| `update` | Self-update the binary | team view: Extensions > Updates (`--check` only) | Wired (check only) |
| `doctor` | Full self-test | team view: Extensions > Health (`--json`) | Wired (no backup/restore) |
| `gateway` | Run all chat gateways | team view: Gateways panel (`--relay`) | Wired |
| `pairing list/approve/deny` | DM sender pairing | team view: Gateways panel | Wired |
| `telegram`, `discord`, `slack`, `signal`, `matrix`, `mattermost` | Single-gateway foreground bots | CLI (superseded by `gateway`) | CLI-only |
| `whatsapp pair` | whatsmeow QR pairing | CLI | CLI-only (WhatsApp absent from desktop gateways) |
| `bridge` | HTTP bridge for SMS/iMessage sidecars | CLI | CLI-only |
| `web` | Browser UI over HTTP | CLI | CLI-only |
| `serve` | API server, Postgres-backed | CLI | CLI-only |
| `acp serve/token/ping` | Agent Communication Protocol server | CLI | CLI-only |
| `agent-peers configure/call/revoke/bind-acp/clear-acp` | Scoped peer credentials and ACP binding | CLI | CLI-only |
| `introspect` | Generate self-knowledge markdown files | CLI | CLI-only |
| `check` | Pre-push quality checks for a Go/TS repo | CLI | CLI-only |
| `push` | `git push` with an ASCII preview | CLI | CLI-only |
| `browser test` | Headless Chrome smoke test | CLI | CLI-only |
| `settings` | Validate settings.toml groups | CLI | Looks unused (prints `{"status":"ok"}`) |

### Hidden/internal

| Command | Purpose | Reached from | Status |
|---|---|---|---|
| `tools-mcp` | Overkill tools as an MCP stdio server | Desktop panels and team-view agent sessions | Hidden/internal (not Cobra-hidden) |
| `hook pre-tool/post-tool` | Safety scanners as Claude Code hooks | Team-view Claude Code and Codex sessions | Hidden/internal (not Cobra-hidden) |
| `desktop-server` | Main chat backend (JSON-RPC plus bundled Postgres) | Desktop main chat | Hidden/internal |
| `mcp-bridge` | Relay MCP to the desktop team bridge | Team-view orchestrator | Hidden/internal |
| `claude mcp` | Delegation tools for the lead account | Team-view lead sessions | Hidden/internal |

---

## User-facing commands

### `overkill` (root)

- **What it does:** Loads the config, resolves secrets, bootstraps `~/.overkill`, migrates the config, loads feature flags, the skill registry, extensions and settings, and starts hot-reload. All of this runs in `PersistentPreRunE` for every command. The root command itself then runs `runSetup` if no provider is configured, else `runInkTUI`.
- **Key flags (global):** `--config`, `-v/--verbose`, `-q/--quiet`.
- **Entry:** `cmd/overkill/root.go:52`. Flags are at `root.go:202-204`.
- **Reached from:** CLI only.
- **Status:** CLI-only.
- **Note:** `root.go:69` special-cases a `config setup` subcommand that does not exist. This is a dead branch.

### `overkill tui`

- **What it does:** Probes the terminal background colour. Then it opens the database (`openCommandDatabase`), builds runtime services, starts `api.NewServer` in-process, and spawns the Ink frontend (`tui/dist/entry.js` or `tsx src/entry.tsx`).
- **Key flags:** `--local-database`, `--local-database-bin`, `--local-database-dir` (`database_runtime.go:12-15,51`).
- **Entry:** `cmd/overkill/tui.go:19`. The launcher is in `tui_launch.go:67-194`.
- **Reached from:** CLI. The TUI itself is the frontend it starts.
- **Status:** CLI-only.

### `overkill run`

- **What it does:** A full agent REPL on stdin/stderr. It handles the provider, scanners, hallucination scanner and permission manager. Input classified as a shell command runs directly. It has its own slash commands: `/exit`, `/help`, `/clear`, `/audit`, `/history`, `/model` and more (`run.go:537-600`). **It ignores positional args:** `runAgent` never reads `args` (`run.go:67`).
- **Key flags:** `--model`, `--provider`, `--no-personality`, `--no-boot`, `--lats` (multi-branch tree search), `--output text|jsonl`, plus the local-database flags.
- **Entry:** `cmd/overkill/run.go:61`. Flags are at `run.go:1058-1063`.
- **Reached from:** CLI only. The team view's Scheduled tab suggests `overkill run "summarise yesterday's commits"` as a cron command (`team.js:3290`). Because `run` ignores args and reads stdin, such a job probably just hits EOF and exits. This is inferred from the code and not tested.
- **Status:** CLI-only.

### `overkill setup`

- **What it does:** An interactive arrow-key wizard covering 18 built-in providers plus OpenAI-compatible endpoints. It writes `config.toml` and skips normal config loading (`root.go:69-82`).
- **Key flags:** none.
- **Entry:** `cmd/overkill/setup.go:24`.
- **Reached from:** CLI only. The desktop has its own Provider settings (`settings.cjs:99` writes `[agent]` config).
- **Status:** CLI-only.

### `overkill config {show,set,get,init,validate,migrate}`

- **What it does:**
  - `show` prints the config with secrets masked.
  - `set` writes a dot-notation key.
  - `get` reads one key.
  - `init` writes a default config without overwriting an existing one.
  - `validate` runs `cfg.Validate()`.
  - `migrate` forces a migration and shows the changes.
- **Key flags:** none specific.
- **Entry:** `cmd/overkill/config_cmd.go:17`. Subcommands: show `:22`, set `:37`, get `:80`, init `:103`, validate `:152`, migrate `:186`.
- **Reached from:** `show` and `set` from the team view, Extensions > Backend settings (`main.cjs:458-464`, `team.js:3424-3428`). The other four are CLI only.
- **Status:** `show`/`set` Wired. `get`/`init`/`validate`/`migrate` CLI-only.

### `overkill model {list,set}`

- **What it does:** `list` lists models from all providers in the catalog. `set provider/model` writes `agent.default_provider` and `agent.default_model` to `config.toml`.
- **Key flags:** none.
- **Entry:** `cmd/overkill/model.go:12`. Subcommands: list `:17`, set `:41`.
- **Reached from:** CLI only. The desktop writes `default_model` through its own settings (`settings.cjs:99`).
- **Status:** CLI-only.

### `overkill route {preview,family}`

- **What it does:** `preview <input>` prints, as JSON, the model the smart router would pick for a prompt. `family <name>` resolves the cheapest non-deprecated model in a family and prints its failover chain.
- **Key flags:** none.
- **Entry:** `cmd/overkill/route_cmd.go:18`. Subcommands: preview `:23`, family `:53`.
- **Reached from:** CLI only.
- **Status:** CLI-only.

### `overkill delegate [query]`

- **What it does:** Runs a task on a named Overkill sub-agent: `explore`, `plan`, `verify`, or a custom agent from `~/.overkill/agents/`. With `--isolate` it runs in its own git worktree on an `overkill/delegate/...` branch, commits the result and prints a diff summary. `--merge` merges the branch back if the run succeeded and merges cleanly. Defaults come from `[delegate]` in the config.
- **Key flags:** `-a/--agent`, `-w/--workdir`, `-t/--timeout` (seconds), `--isolate`, `--merge`, `--keep`.
- **Entry:** `cmd/overkill/delegate_cmd.go:32`. Flags are at `:251-256`.
- **Reached from:** CLI only. The only `delegate` hit in `team.js` is the Claude-account delegation prompt, not this command.
- **Status:** CLI-only.

### `overkill claude {add,remove,login,status,start,delegate,mcp}`

- **What it does:** Manages several Claude Code accounts, each an isolated `CLAUDE_CONFIG_DIR` profile.
  - `add` and `remove` register and unregister an account.
  - `login` runs Claude Code's own login.
  - `status` shows sign-in state.
  - `start` launches Claude Code on the main account with an `overkill-accounts` MCP server (`list_accounts`, `delegate`) and a delegation system prompt.
  - `delegate` runs one headless task on the least-busy sub-account.
  - `mcp` (hidden) serves the delegation tools.
- **Key flags:**
  - `add`: `--role`, `--provider claude|codex`, `--config-dir`, `--model`, `--permission-mode`.
  - `start`: `-p/--print`, `--claude-arg` (repeatable).
  - `delegate`: `-a/--account`, `-w/--workdir`, `--timeout`.
- **Entry:** `cmd/overkill/claude_accounts_cmd.go:22`. Subcommands: add `:48`, remove `:71`, login `:89`, status `:111`, start `:161`, delegate `:241`, mcp `:268`. Flags are at `:324-333`.
- **Reached from:** `claude mcp` is spawned by the team view for lead sessions (`agent-hub.cjs:1600`). The other subcommands are CLI only. The team view reimplements account add, login and roles in JS, sharing the same `accounts.json` (`agent-hub.cjs:58`).
- **Status:** `mcp` Hidden/internal. The rest are CLI-only, with the feature duplicated in the desktop.

### `overkill checkpoint {list,restore,prune}`

- **What it does:** Manages file-content snapshots captured before the Overkill agent's destructive tool calls (`fs_write`, `fs_delete`, `git`, `rm`). `list` shows them, `restore <id>` rolls files back, and `prune` enforces retention.
- **Key flags:** `--dir`, `--keep` (default 50), and `list --session`.
- **Entry:** `cmd/overkill/checkpoint_cmd.go:21`. Subcommands: list `:31`, restore `:64`, prune `:89`. Flags are at `:137-139`.
- **Reached from:** CLI only. The desktop's `snapshots.cjs` is a separate git-based snapshot store for team sessions. The `checkpoint` hit at `team.js:1478` is a Claude Code event, not this command.
- **Status:** CLI-only.

### `overkill worktree {list,release,prune}` (alias `wt`)

- **What it does:** Manages git worktrees created for parallel sub-agents in the current repo. `list` reclaims and lists them, `release <task-id>` tears one down, and `prune` releases all of them, for use after a daemon crash.
- **Key flags:** `--force` and `--delete-branch` on `release` and `prune`.
- **Entry:** `cmd/overkill/worktree_cmd.go:17`. Subcommands: list `:34`, release `:65`, prune `:90`.
- **Reached from:** CLI only. The desktop has its own `worktrees.cjs` (raw git) for team sessions, a separate implementation.
- **Status:** CLI-only.

### `overkill thread {list,show,close}`

- **What it does:** Reads the cross-session task graph stored under `~/.overkill/tasks`. `list` takes `--open`, `show <id>` shows one task, and `close <id>` marks it shipped or, with `--abandoned`, abandoned.
- **Key flags:** `list --open`, `close --abandoned`.
- **Entry:** `cmd/overkill/task_graph_cmd.go:18`. Subcommands: list `:32`, show `:81`, close `:125`.
- **Reached from:** CLI only. Uncertain: the team view's Memory > Tasks tab calls the `task_list` tool through tools-mcp (`team.js:3189`), and I did not confirm whether that is the same store.
- **Status:** CLI-only.

### `overkill task {list,get}`

- **What it does:** Prints the background task ledger as JSON.
- **Key flags:** none.
- **Entry:** `cmd/overkill/task.go:15`. Subcommands: list `:20`, get `:36`.
- **Reached from:** CLI only.
- **Status:** **Looks unused or broken from the CLI.** It reads `daemonLedger`, an in-memory `automation.NewLedger(500)` (`daemon.go:42`). A fresh CLI process always sees it empty, and the command itself prints a hint to that effect (`task.go:24-28`).

### `overkill session {list,show,delete}`

- **What it does:** Lists, shows and deletes sessions in Postgres. It requires `DATABASE_URL` (`session_cmd.go:41-51`).
- **Key flags:** none.
- **Entry:** `cmd/overkill/session_cmd.go:15`. Subcommands: list `:20`, show `:27`, delete `:34`.
- **Reached from:** CLI only. The main chat lists sessions through `desktop-server` `session.list` (`main.cjs:772`). There is no session delete RPC call in `main.cjs`.
- **Status:** CLI-only.

### `overkill share <sessionID>`

- **What it does:** Loads a session from Postgres, renders it to HTML and uploads it to the configured paste service (`[share]`). Prints the URL.
- **Key flags:** none.
- **Entry:** `cmd/overkill/share_cmd.go:18`.
- **Reached from:** CLI only.
- **Status:** CLI-only.

### `overkill snapshot {list,export}`

- **What it does:** `list` shows JSON session snapshots in the profile's snapshots directory. `export <session-id>` writes a snapshot from Postgres. The daemon also writes snapshots daily (`daemon.go:315`, `snapshot.go:139`).
- **Key flags:** none.
- **Entry:** `cmd/overkill/snapshot.go:20`. Subcommands: list `:27`, export `:54`.
- **Reached from:** CLI only.
- **Status:** CLI-only.

### `overkill sync {status,push,pull,setup}`

- **What it does:** Pushes local sessions to a remote sync backend, pulls and merges remote ones, reports counts and last sync times, and offers an interactive backend wizard.
- **Key flags:** none.
- **Entry:** `cmd/overkill/sync_cmd.go:19`. Subcommands: push `:24`, pull `:42`, status `:60`, setup `:82`.
- **Reached from:** `status`, `push` and `pull` from the team view, Extensions > Backend settings (`main.cjs:455-457`, `team.js:3432`). `setup` is CLI only.
- **Status:** status/push/pull Wired. `setup` CLI-only.

### `overkill usage`

- **What it does:** Token usage and cost from Postgres, totalled over N days and optionally filtered by session.
- **Key flags:** `--json`, `--session`, `--days` (default 7).
- **Entry:** `cmd/overkill/usage_cmd.go:26`. Flags are at `:115-117`.
- **Reached from:** IPC `desktop:cli:usage` is registered (`main.cjs:466`) and exposed (`preload.cjs:68`), but **no renderer calls `cli.usage`**. The "Usage and cost" panel uses `hub.usageLedger`, which reports Claude/Codex usage (`main.cjs:185`, `agent-hub.cjs:2298`).
- **Status:** Palette/hidden. The IPC is dead and has no UI.

### `overkill journal {replay,narrate}`

- **What it does:** `replay <session>` streams flight-recorder entries with glyphs and time offsets. `narrate <session>` calls the model to write a diary entry to `~/.overkill/journal/entries/<date>.md`.
- **Key flags:** `replay --speed`, `--type` (repeatable), `--snapshot`.
- **Entry:** `cmd/overkill/journal_narrate.go:45` (group), narrate `:50`. Replay is at `journal_replay.go:17`, with flags at `:77-79`.
- **Reached from:** the team view, Memory > Journal, via the "Replay" and "Diary" buttons (`team.js:3199-3201`, `main.cjs:438-439`).
- **Status:** Wired.

### `overkill monitor {scan,scan-day}`

- **What it does:** Runs the behaviour detectors (circumvention, deception, concealed uncertainty, reward hacking, unauthorised data transfer) over one session's journal or over today's. Read-only. The daemon also runs these every 5 minutes (`daemon.go:405`).
- **Key flags:** none.
- **Entry:** `cmd/overkill/monitor_cmd.go:18`. Subcommands: scan `:23`, scan-day `:64`.
- **Reached from:** the team view, Memory > Journal, via "Behaviour scan" and "Scan today for risky behaviour" (`team.js:3200,3204`, `main.cjs:440`).
- **Status:** Wired.

### `overkill failhypo {extract,list,search}`

- **What it does:** Extracts "failed hypothesis" records from a session's agent replies into `~/.overkill/failed_hypotheses/`, then lists or searches them.
- **Key flags:** none.
- **Entry:** `cmd/overkill/failhypo_cmd.go:17`. Subcommands: extract `:31`, list `:72`, search `:96`.
- **Reached from:** CLI. The team view's Memory > Failed ideas tab uses the `failhypo_search` tool through tools-mcp rather than this command. `extract` is daemon-only in practice (`daemon.go:405`).
- **Status:** CLI-only, with search duplicated through tools-mcp.

### `overkill orders {list,add,rm,toggle}`

- **What it does:** Manages standing orders in `~/.overkill/standing-orders.jsonl`.
- **Key flags:** none.
- **Entry:** `cmd/overkill/orders.go:17`. Subcommands: list `:22`, add `:46`, rm `:65`, toggle `:83`.
- **Reached from:** CLI. The team view's Memory > Standing orders tab uses the `standing_order_*` tools through tools-mcp (`team.js`, `main.cjs:344`).
- **Status:** CLI-only, with the feature duplicated through tools-mcp.

### `overkill cron {list,add,rm,pause,resume,runs}`

- **What it does:** Manages Postgres-backed cron jobs that the daemon runs. Changes go to the live daemon over its RPC socket, falling back to a direct database write (`cron_cmd.go:223-234`).
- **Key flags:**
  - Persistent `--json`.
  - `add`: `--schedule` (required), `--command`/`--prompt`, `--name`, `--timezone`, `--max-retries`.
  - `runs`: `--limit`.
- **Entry:** `cmd/overkill/cron_cmd.go:24`. Subcommands: list `:289`, add `:328`, rm `:393`, pause/resume `:415` (`cronToggleCmd`), runs `:448`. Flags are at `:515-526`.
- **Reached from:** the team view, Automation > Scheduled: list, add, pause, resume, delete and runs (`team.js:3287-3305`, `main.cjs:410-428`).
- **Status:** Wired.

### `overkill routine {list,add,rm,enable,disable}`

- **What it does:** Event-to-action automations with a cooldown, for example `routine add tool_call_blocked "echo ..."`. They are stored in Postgres and run by the daemon's routine engine (`daemon.go:286`).
- **Key flags:** `add --cooldown` (default 5m), `--name`, `--id`.
- **Entry:** `cmd/overkill/routine_cmd.go:23`. Subcommands: list `:49`, add `:92`, rm `:147`, enable `:166`, disable `:173`. Flags are at `:220-222`.
- **Reached from:** CLI only. The palette label "Automation: alarms, schedules, routines, daemon" (`team.js:2687`) promises routines, but the Automation dialog has only the Setup, Alarms, Scheduled and Procedures tabs (`team.js:3254-3310`).
- **Status:** CLI-only. A UI gap that the UI itself advertises.

### `overkill daemon {start,stop,status,install}`

- **What it does:** `start` runs the daemon in the foreground. It hosts:
  - a doctor sweep on boot
  - the cron scheduler and the cron-to-gateway output buffer
  - gateways, the automation and routine engines, and the flow store
  - daily snapshots
  - the task-ledger sweeper and completion "oven actions"
  - the SSE memory dashboard, the SOP webhook, and the behaviour/failhypo tickers

  `stop` signals it, `status` reports PID and uptime, and `install` prints a systemd user unit.
- **Key flags:** `start` takes the local-database flags.
- **Entry:** `cmd/overkill/daemon.go:44`. Subcommands: start `:49` (`runDaemonStart` `:132`), stop `:55`, status `:61`, install `:669`.
- **Reached from:** `start` and `stop` from the team view's Automation dialog, via `daemon.cjs:18,34` and IPC `desktop:daemon:*`. `status` and `install` are CLI only. The desktop tracks state from its child process (`daemon.cjs:12`).
- **Status:** start/stop Wired. status/install CLI-only.

### `overkill estop`

- **What it does:** Tries a graceful RPC first, then sends SIGTERM to the daemon and to every PID in `~/.overkill/sessions/*/owner.pid`, escalating to SIGKILL after 3 s.
- **Key flags:** `--force`.
- **Entry:** `cmd/overkill/estop.go:33`.
- **Reached from:** CLI only. The desktop's Emergency stop (`renderer.js:388`, `main.cjs:841`) is a separate implementation that halts app-owned work.
- **Status:** CLI-only.

### `overkill repomap [path]`

- **What it does:** Parses symbol definitions and uses across Go, JS/TS, Python, Rust and Java files, ranks files with PageRank, and prints the top files with signatures within a token budget. Results are cached.
- **Key flags:** `--focus` (repeatable), `--tokens`, `--no-cache`.
- **Entry:** `cmd/overkill/repomap_cmd.go:13`. Flags are at `:72-74`.
- **Reached from:** the team view's Ctrl+K palette, "Insert a ranked map of this repository" (`team.js:2713-2717`, `main.cjs:399` with `--tokens 2048`). It is also available to agents as the `repo_map` tool through tools-mcp.
- **Status:** Palette/hidden.

### `overkill extensions [enable|disable <kind> <id>]`

- **What it does:** Inventories skills, plugins, MCP servers and hooks with their runtime state, and toggles them.
- **Key flags:** persistent `--json`.
- **Entry:** `cmd/overkill/extensions_cmd.go:11`. The enable/disable verbs are at `:45`.
- **Reached from:** the team view, Extensions > Installed (`team.js:3368-3381`, `main.cjs:400-401`).
- **Status:** Wired.

### `overkill skill {search,install,list,scan,block-list}`

- **What it does:**
  - `search` and `install` use the ClawHub registry. Every file is hashed and safety-scanned before the install lands.
  - `list` shows loaded skills.
  - `scan <path>` runs VirusTotal hash checks.
  - `block-list` shows skills the scanner refused to load.
- **Key flags:** `install --version`.
- **Entry:** `cmd/overkill/skill_cmd.go:21`. Subcommands: scan `:44`, list `:93`, block-list `:133`, search `:210`, install `:242`.
- **Reached from:** `search`, `install` and `list` from the team view, Extensions > Skill store (`team.js:3387-3392`, `main.cjs:403-405`). `scan` and `block-list` are CLI only.
- **Status:** search/install/list Wired. scan/block-list CLI-only.

### `overkill plugin {list,install,remove,doctor}`

- **What it does:** Discovers plugins in `~/.overkill/plugins/`, clones a plugin from a git URL, removes one, or runs one in isolation to report handshake errors.
- **Key flags:** none.
- **Entry:** `cmd/overkill/plugin_cmd.go:22`. Subcommands: list `:28`, install `:54`, remove `:101`, doctor `:119`.
- **Reached from:** the team view, Extensions > Plugins (`team.js:3396-3402`, `main.cjs:406-409`).
- **Status:** Wired.

### `overkill modules {list,check,update}`

- **What it does:** Tracks bundled third-party modules (skills, dependencies, TTS engines) and checks or applies updates from GitHub releases or Go module registries.
- **Key flags:** `update --all`, `--check`, `--dry-run`.
- **Entry:** `cmd/overkill/modules_cmd.go:19`. Subcommands: list `:30`, check `:62`, update `:95`.
- **Reached from:** `check` from the team view, Extensions > Updates, via "Check modules" (`team.js:3439`, `main.cjs:409`). `list` and `update` are CLI only.
- **Status:** check Wired. list/update CLI-only.

### `overkill update`

- **What it does:** Self-updates the `overkill` binary from GitHub releases. `--rollback` restores the `.bak` copy.
- **Key flags:** `--check`, `--repo`, `--rollback`, `-y/--yes`.
- **Entry:** `cmd/overkill/update_cmd.go:33`. Flags are at `:40-43`.
- **Reached from:** the team view, Extensions > Updates, via "Check backend" (`update --check` only, `main.cjs:408`).
- **Status:** Wired (check only). Install and rollback are CLI-only.

### `overkill doctor`

- **What it does:** Self-tests every subsystem (config, providers, storage, MCP, LSP, plugins, sync, ACP, tools, hooks, skills, disk, and more). `--backup` dumps the database and `--restore` restores it.
- **Key flags:** `--json`, `--fail-on`, `--no-color`, `--verbose`, `--backup`, `--restore <file>`.
- **Entry:** `cmd/overkill/doctor.go:30`. Flags are at `:93-98`.
- **Reached from:** the team view, Extensions > Health (`doctor --json`, `team.js:3406`, `main.cjs:402`).
- **Status:** Wired, except backup and restore.

### `overkill gateway`

- **What it does:** Runs every enabled messaging gateway in one foreground process with a shared agent and dispatcher: Telegram, Discord, Slack, Signal, Matrix, Mattermost, email, WhatsApp, IRC, iMessage, WeCom, QQ and Twilio. It refuses to start if a daemon is reachable, unless `--force`. `--relay` sends every turn to the desktop's loopback relay instead of Overkill's own agent.
- **Key flags:** `--list`, `--force`, `--relay`.
- **Entry:** `cmd/overkill/gateway_cmd.go:24`. Flags are at `:198-200`.
- **Reached from:** the team view's Gateways panel (`gateways.cjs:329`, `gateway --relay`).
- **Status:** Wired.

### `overkill pairing {list,approve,deny}`

- **What it does:** DM pairing. Unknown senders get one-time codes, which expire after 60 min. The owner approves or denies senders, and state is stored in `~/.overkill/pairing/`.
- **Key flags:** `list --json`.
- **Entry:** `cmd/overkill/pairing_cmd.go:14`. Subcommands: approve `:27`, list `:34`, deny `:40`.
- **Reached from:** the team view's Gateways panel (`gateways.cjs:368-380`).
- **Status:** Wired.

### `overkill telegram` / `discord` / `slack` / `signal` / `matrix` / `mattermost`

- **What it does:** Each runs a single gateway bot in the foreground with its own provider wiring, configured from `[gateways.<name>]` (or `[slack]`) or environment variables. `overkill gateway` and the daemon supersede them.
- **Key flags:** `slack --dry-run`, `--channels`. The others have none.
- **Entry:**
  - `telegram_cmd.go:30`
  - `discord_cmd.go:30`
  - `slack.go:29`
  - `signal_cmd.go:30`
  - `matrix_cmd.go:30`
  - `mattermost_cmd.go:30`
- **Reached from:** CLI only. The desktop runs these channels through `gateway --relay`.
- **Status:** CLI-only. Probably legacy now that `gateway` exists, though I did not check whether their code paths differ.

### `overkill whatsapp pair`

- **What it does:** Prints a QR code to link a phone with the whatsmeow backend and seeds `~/.overkill/whatsapp.db`.
- **Key flags:** none.
- **Entry:** `cmd/overkill/whatsapp_cmd.go:95`. `pair` is at `:100`.
- **Reached from:** CLI only. WhatsApp is **not** in the desktop's gateway channel list (`gateways.cjs:17-126` lists telegram through mattermost, but no whatsapp).
- **Status:** CLI-only.

### `overkill bridge`

- **What it does:** An HTTP bridge for chat sidecars such as Twilio SMS, BlueBubbles and Baileys. Sidecars POST to `/v1/in` and read replies over SSE from `/v1/out`. It listens on loopback and is configured in `[gateways.bridge]`.
- **Key flags:** none.
- **Entry:** `cmd/overkill/bridge_cmd.go:26`.
- **Reached from:** CLI only. The `bridge` hits in `main.cjs` refer to the team or IDE bridge, not this command.
- **Status:** CLI-only.

### `overkill web`

- **What it does:** Serves the Overkill browser UI over HTTP with the same agent backend, for phone or LAN access. It requires `DATABASE_URL`.
- **Key flags:** `--listen` (default `127.0.0.1:8420`), `--token`, `--no-auth`, `--open`.
- **Entry:** `cmd/overkill/web.go:35`. Flags are at `:242-245`.
- **Reached from:** CLI only. The desktop has its own phone remote (`remote.cjs`).
- **Status:** CLI-only.

### `overkill serve`

- **What it does:** Starts the API server, the same JSON-RPC interface the TUI uses, backed by Postgres with N job workers.
- **Key flags:** `--workers` (4), `--addr` (`127.0.0.1:7777`), plus the local-database flags.
- **Entry:** `cmd/overkill/serve_cmd.go:23`.
- **Reached from:** CLI only. The TUI's backend client defaults to `localhost:3000`, overridable with `OVERKILL_API_URL`, so a TUI could point at `serve`. This is not wired automatically.
- **Status:** CLI-only.

### `overkill acp {serve,token,ping}`

- **What it does:**
  - `serve` runs the ACP server, backed by Postgres, the session API and the coordination service.
  - `token` prints or creates the bearer token.
  - `ping <url>` checks that a remote ACP server is up.
- **Key flags:** none. The listen address comes from `[acp]`.
- **Entry:** `cmd/overkill/acp_cmd.go:21`. Subcommands: serve `:26`, token `:113`, ping `:126`.
- **Reached from:** CLI only.
- **Status:** CLI-only.

### `overkill agent-peers {configure,call,revoke,bind-acp,clear-acp}`

- **What it does:** Manages scoped peer credentials for project coordination ingress.
  - `configure` registers a target session under an anchor session and writes a credential file.
  - `call` invokes coordination operations on a peer: peers, send, reply, inbox, claim, status, await, cancel, transition, recover.
  - `revoke` retires one key.
  - `bind-acp` and `clear-acp` bind or clear a chat's same-hub ACP tools through the running app's RPC.
- **Key flags:**
  - `--anchor-session`, `--session`, `--endpoint`, `--capability`, `--ttl`, `--credential-out`
  - `--credential-file`, `--operation`, `--body-file`
  - `--app-endpoint`, `--app-token-file`
- **Entry:**
  - Group: `cmd/overkill/agent_peers_cmd.go:70`. configure `:74`, call `:110`.
  - revoke: `agent_peers_revoke_cmd.go:15`.
  - bind-acp/clear-acp: `agent_peers_transport_cmd.go:26`.
- **Reached from:** CLI only. The `agent-peers` hits in `renderer.js:256-267` are a DOM id for the coordination peer list fed by `coordination.*` RPC, not this command.
- **Status:** CLI-only.

### `overkill introspect`

- **What it does:** Uses the cheapest model to write `CODEBASE.md`, `MODEL_CARD.md`, `KNOWN_ISSUES.md` and `ARCHITECTURE.md` to `~/.overkill/introspection/`.
- **Key flags:** `--all`, `--dry-run`.
- **Entry:** `cmd/overkill/introspect.go:23`.
- **Reached from:** CLI. Agents also have an introspection tool through tools-mcp (`tools_mcp_cmd.go:39`).
- **Status:** CLI-only.

### `overkill check`

- **What it does:** Pre-push checks in the nearest `go.mod` root:
  - secret scan
  - `gofmt`, `go vet` and Go vulnerability checks
  - TypeScript and `npm audit`
  - with `--full`, `golangci-lint` and `gosec`

  It is aimed at Go/TS repos, effectively Overkill's own.
- **Key flags:** `--fix`, `--full`.
- **Entry:** `cmd/overkill/check.go:18`.
- **Reached from:** CLI only. The desktop has a separate "Security scan" panel (`security-scan.cjs`).
- **Status:** CLI-only.

### `overkill push`

- **What it does:** `git push` with an optional ASCII preview and confirmation. `--force` maps to `--force-with-lease`.
- **Key flags:** `--preview`, `--remote`, `--branch`, `--force`.
- **Entry:** `cmd/overkill/push.go:29`.
- **Reached from:** CLI only. The desktop's Source control panel pushes with git directly.
- **Status:** CLI-only.

### `overkill browser test <url>`

- **What it does:** Spawns headless Chrome, navigates to the URL, and saves a screenshot to a temp PNG.
- **Key flags:** none.
- **Entry:** `cmd/overkill/browser_cmd.go:13`. `test` is at `:18`.
- **Reached from:** CLI only.
- **Status:** CLI-only. It is a diagnostic.

### `overkill settings`

- **What it does:** Runs `settings.LoadAll` on `~/.overkill/settings.toml` and prints `{"status":"ok","path":...}`.
- **Key flags:** none.
- **Entry:** `cmd/overkill/settings_cmd.go:14`.
- **Reached from:** CLI only.
- **Status:** Looks unused. It is a validation stub with no user-facing output beyond "ok". The same load already happens in `PersistentPreRunE` (`root.go:172-176`).

---

## Hidden/internal commands

### `overkill tools-mcp`

- **What it does:** Serves Overkill's own agent tools over MCP stdio. These include memory, alarms, standing orders, playbooks, learnings, journal, tags, todos, canvas, TTS, image/video/music generation, `repo_map`, gateways, introspection and skill extraction. Shell and edit tools are left out. Without a database, only the file-backed tools are offered.
- **Key flags:** `--workspace`, `--session` (default `external`), `--list`, plus the local-database flags.
- **Entry:** `cmd/overkill/tools_mcp_cmd.go:33`. Flags are at `:135-138`.
- **Reached from:**
  - The desktop panels, through `ToolsPool` (`backend-tools.cjs:21`, `main.cjs:343`, team view `memCall`/`autoCall`).
  - Every team-view Claude Code and Codex session, as an MCP server (`agent-hub.cjs:1069`).
  - Can also be added by hand to external Claude Code or Codex configs.
- **Status:** Hidden/internal, though it is not Cobra-hidden. This is the main path by which Overkill features reach the desktop.

### `overkill hook <pre-tool|post-tool>`

- **What it does:** Reads a Claude Code hook event on stdin and replies with hook JSON.
  - `pre-tool` asks before destructive shell commands and credential-file reads, and denies writes to Overkill's state.
  - `post-tool` flags prompt injection in tool results and broken files after writes.

  It needs no config or database.
- **Key flags:** none.
- **Entry:** `cmd/overkill/hook.go:40`.
- **Reached from:** team-view sessions. Claude Code gets it through a generated `safety-hooks.json` (`agent-hub.cjs:1576-1586`). Codex sessions call it through `runHook` (`agent-hub.cjs:1561-1574`). The policy `safetyHooks` gates it.
- **Status:** Hidden/internal (not Cobra-hidden).

### `overkill desktop-server`

- **What it does:** Runs the main chat backend. It owns a bundled native Postgres cluster, starts the API server, and prints a ready JSON line (`type`, `protocol`, `address`, `token`) on stdout.
- **Key flags:** `--postgres-bin`, `--data-dir`.
- **Entry:** `cmd/overkill/desktop_cmd.go:31-47`. It is Cobra-hidden at `:33`.
- **Reached from:** the desktop main chat (`backend.cjs:73`).
- **Status:** Hidden/internal.

### `overkill mcp-bridge`

- **What it does:** Relays MCP JSON-RPC lines between an agent CLI and the desktop's loopback team bridge, using `OVERKILL_BRIDGE_URL` and `OVERKILL_BRIDGE_TOKEN`, loopback only. This gives the lead agent tools to start workers, wait for reports and answer approvals.
- **Key flags:** none.
- **Entry:** `cmd/overkill/mcp_bridge_cmd.go:24`. It is hidden at `:27`.
- **Reached from:** the team-view orchestrator (`team-orchestrator.cjs:137`).
- **Status:** Hidden/internal.

### `overkill claude mcp`

- **What it does:** Serves the `list_accounts` and `delegate` tools over stdio for a lead Claude Code session.
- **Key flags:** none.
- **Entry:** `cmd/overkill/claude_accounts_cmd.go:268`. It is hidden at `:271`.
- **Reached from:** team-view lead sessions (`agent-hub.cjs:1600`) and `overkill claude start`.
- **Status:** Hidden/internal.

---

## CLI features with no desktop surface (ranked)

The ranking is for someone driving AI coding agents.

1. **`delegate --isolate --merge`** (`delegate_cmd.go:32`). Runs Overkill's own sub-agents (`explore`, `plan`, `verify`, or custom ones from `~/.overkill/agents/`) in a throwaway worktree and branch, then auto-merges on success. The team view has a Claude/Codex orchestrator but cannot reach Overkill's sub-agents.
   - **Suggested place:** a "Delegate to Overkill sub-agent" entry in the main chat composer menu and in the team-view Ctrl+K palette ("This session"). Show the branch, the diff summary and Merge/Keep buttons.
2. **`checkpoint list/restore/prune`** (`checkpoint_cmd.go:21`). This is the undo for the Overkill agent's destructive file operations. The main chat has no rollback.
   - **Suggested place:** a per-turn "Restore files to before this step" action in the main chat transcript, plus a Checkpoints list in a session's details.
3. **`routine` event-to-action automations** (`routine_cmd.go:23`). The palette already promises "routines" (`team.js:2687`), but the Automation dialog has no Routines tab.
   - **Suggested place:** add a Routines tab next to Alarms, Scheduled and Procedures (`team.js:3254`). The pattern is the same list/add/enable/disable layout as Scheduled.
4. **`usage` (Overkill agent token cost)** (`usage_cmd.go:26`). The IPC `desktop:cli:usage` already exists (`main.cjs:466`, `preload.cjs:68`) with no caller, so this is nearly free to finish.
   - **Suggested place:** an "Overkill agent" section in the "Usage and cost" panel, next to the Claude/Codex ledger.
5. **`worktree list/release/prune`** (`worktree_cmd.go:17`). Cleans up sub-agent worktrees orphaned by crashes. Without it they accumulate silently.
   - **Suggested place:** the Source control panel, or "Worktree actions" in the team view. List the Overkill-created worktrees with Release and Prune all.
6. **`route preview/family` + `model list/set`** (`route_cmd.go:18`, `model.go:12`). Shows which model the smart router will pick and why, and the cheapest model in a family.
   - **Suggested place:** next to the model picker in the main chat's Provider settings. Add a "why this model?" popover that runs `route preview` on the draft prompt.
7. **`session delete`, `share`, `snapshot export`** (`session_cmd.go:34`, `share_cmd.go:18`, `snapshot.go:54`). Manage and export sessions.
   - **Suggested place:** a right-click menu on main chat sessions with Delete, Share as HTML link and Export JSON. This first needs the database caveat at the top of this file resolved.
8. **`doctor --backup/--restore`** (`doctor.go:97-98`). Database backup and restore.
   - **Suggested place:** Backup and Restore buttons in Extensions > Health.
9. **`thread list/show/close`** (`task_graph_cmd.go:18`). The cross-session task graph, with an open/shipped/abandoned lifecycle. If Memory > Tasks is backed by a different store, this graph is invisible in the desktop.
   - **Suggested place:** Memory > Tasks, with filters and a Close button.
10. **`skill scan` / `skill block-list`** (`skill_cmd.go:44,133`). Shows why a skill did not load.
    - **Suggested place:** a "Blocked skills" section in Extensions > Installed or Skill store.
11. **`whatsapp pair`** (`whatsapp_cmd.go:100`). WhatsApp is the one gateway the CLI supports that is missing from the desktop's Gateways panel (`gateways.cjs:17-126`).
    - **Suggested place:** a WhatsApp entry in the Gateways panel with an inline QR code.
12. Lower value, or covered differently by the desktop:
    - `introspect`, `check`, `push --preview`, `estop` (the desktop has its own)
    - `failhypo extract`, `orders` (covered through tools-mcp)
    - `config get/validate/migrate`, `modules list/update`, `update` install and rollback, `daemon status/install`, `sync setup`
    - `acp`, `agent-peers`, `serve`, `web`, `bridge`, the single-gateway bots

Commands that look broken or dead, independent of the desktop:

- `task list/get` (in-memory ledger, always empty from the CLI).
- `settings` (validation stub).
- The `config setup` branch at `root.go:69`.
- The team view's cron placeholder `overkill run "..."`. `run` ignores positional args (`run.go:67`).
