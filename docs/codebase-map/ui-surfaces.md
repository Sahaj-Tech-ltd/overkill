# UI surfaces map

Snapshot taken 2026-11-26 at about 19:45 PT, at commit `f7268f6` ("Show the yolo mode: a Mode menu in the chat composer"). That commit landed while this map was being written. It added `#chat-mode` and changed `renderer.js` line numbers, which are re-checked below. `team.js` and `index.html` line numbers match `f7268f6`.

Paths are relative to the repo root. `index.html`, `renderer.js`, `team.js` and similar names mean `desktop/src/<file>`. "Uncertain" marks anything inferred and not traced end to end.

The desktop app is one window with two views:

- **Main chat window** ("Chats"). `<aside>` + `<main>` + `#agents-panel` (index.html:22-31, 792-821). It talks to the Go agent (`overkill desktop-server`) through `renderer.js` and needs an API-key provider.
- **Team view** ("AI accounts & team"). `#team-view` (index.html:32-137) plus about 40 `<dialog>`s (index.html:138-791). It drives the Claude Code and Codex CLIs on your own accounts through `team.js` and `agent-hub.cjs`. It does **not** use the Go agent's chat loop. It reaches Go features through the `overkill` CLI, the daemon, and the `overkill tools-mcp` MCP server (see `docs/hidden-features.md` §4).

The app menu holds only Overkill (About, Quit), Edit and Window (main.cjs:859). No feature is reachable from the menu bar.

---

## 1. Main chat window

### 1.1 What happens at launch

- The window always opens on the main chat view. Nothing opens the team view at startup. `openView()` runs only from `#team-button`, from "Use AI accounts instead", from Ctrl+K, or from a `focus_session` event (team.js:1492-1497, 2771).
- If no provider is configured, the **Provider settings** modal opens by itself (renderer.js:205-209, `initialize` → `showSettings`). It does not open when the team view is already showing.
- To start chatting: **Choose workspace** (1 click + OS folder dialog) → **+ New chat** (1 click) → type. That is 2 clicks plus the folder picker, and it only works once a provider is connected.

### 1.2 Left sidebar (`<aside>`, index.html:22-31)

| Element id | Label | What it does | Clicks from launch |
|---|---|---|---|
| `workspace` | Choose workspace | OS folder picker; sets the Go backend's workspace (renderer.js:134) | 1 |
| `workspace-path` | (text) | Shows the current folder | – |
| `new-session` | + New chat | `api.createSession()` then selects the new chat (renderer.js:137) | 1 |
| `sessions` | Workspace chats | One button per Go chat. Click to load its history (renderer.js:59-68) | 1 |
| `team-button` | AI accounts & team | Toggles the team view (team.js:1495) | 1 |
| `settings-button` | Provider settings | Opens `#settings` (renderer.js:124) | 1 |

### 1.3 Header (index.html:793)

| id | Label | What it does |
|---|---|---|
| `chat-title` | (chat title) | Shows the chat name |
| `connection` | (status) | `provider · model · Local database` (renderer.js `applyState`). It does **not** show the autonomy mode |
| `canvas-toggle` | Canvas | Shows or hides `#canvas-panel` (canvas-panel.js) |
| `agents-toggle` | Agents | Shows or hides `#agents-panel`. **Open by default** (`aria-expanded="true"`) (renderer.js:340) |
| `refresh` | Refresh chats | Reloads the chat list and the current history (renderer.js:141) |
| `emergency-stop` | Stop all agents | Emergency stop. After it, you must reconnect in Provider settings (renderer.js:388) |

### 1.4 Body panels

| id | Label | Notes |
|---|---|---|
| `error`, `emergency-stop-status` | – | Alert and status lines |
| `flow-status` | (auto) | Durable "saved work" continuation status, with a **Pause continuation** button while a flow is queued or running (flows.js:22-34). Hidden unless a flow exists |
| `project-skills` | Project skills (collapsed `<details>`) | Skill evolution: **Refresh proposals** (`skill-refresh`), **Generate drafts** (`skill-generate`). Per draft: Approve proposal, Reject proposal, Apply reviewed skill, Roll back skill, Finish reviewed apply, Finish rollback (evolution.js:37-42). Collapsed by default, and `reset()` collapses it again on every chat switch (evolution.js:7) |
| `transcript` | Conversation | User and assistant messages go in plain `<pre>` blocks, **without Markdown rendering** (renderer.js:56). `markdown.js` is used only by team.js (team.js:1075). Tool calls show as `<details>` with "Raw result". Coordination envelopes get an **Inspect current task** button (history.js:29) |
| Clarification card | Clarification needed | Choices, a "Your answer" box, **Send answer** and **Cancel clarification** (clarification.js:5-11). Polled every 500 ms (renderer.js:387) |
| `canvas-panel` | Canvas | `canvas-surface` select, **Refresh canvas**, **Save PNG**. Read-only (index.html:799) |

### 1.5 Composer (`#composer`, index.html:800)

| id | Label | Notes |
|---|---|---|
| `message` | placeholder "What would you like to build?   Modes: /safe /yolo /auto /plan /build" | **Enter adds a new line. Ctrl/Cmd+Enter sends** (renderer.js:173). Nothing in the window says so. The team view does the opposite (Enter sends) |
| `activity` | "Ready when you are." | Status text |
| `chat-mode` (new in f7268f6) | Mode: Settings default / Safe / Yolo / Auto / Plan | On change it **sends `/<mode>` as a chat message** (renderer.js:163-172). Its state lives only in a renderer `Map` (renderer.js:30-37). It does not read the backend's real mode, typing `/yolo` does not update it, it resets after a restart, and it has no `build` option |
| `stop` | Stop response | `api.stop(session)` (renderer.js:142) |
| `send` | Send | Submits |

There is no slash-command menu, no `@file` mention, no attachments, no model picker and no thinking-level control in this composer.

### 1.6 Agents panel (`#agents-panel`, index.html:802-821, renderer.js + workspace.js)

Tabs: `team-tab-tasks` **Tasks**, `team-tab-contracts` **Contracts**, `team-tab-checks` **Checks** (index.html:805).

- **Tasks** (index.html:807-818)
  - `agent-registration` form: `agent-name`, `agent-role`, `agent-repository-scope`, **Register this chat** (`agent-register`).
  - `agent-identity` and `agent-peers`: peer cards with presence.
  - `peer-composer`: `peer-recipient`, `peer-message`. Inside "Task name, token limit and prerequisites" (`<details>`) are `peer-task-name`, `peer-token-limit`, `peer-dependencies`, `peer-contract-pins`, and **Choose agreements** (opens `#request-agreements`). Then **Send request**.
  - **CORRESPONDENCE** (`peer-messages`): each message has **Inspect task**, **Review and resend** and **Cancel request** (renderer.js `renderCorrespondence`). **Load older messages** (`peer-older`).
  - **RECORDED BLOCKERS** (`recorded-reviews`, `reviews-more`).
- **Contracts**: **New contract** (`contract-new`) opens the contract editor (contract-editor.js: Contract name, Endpoint or interface, Schema version, artifacts, pinned dependencies, **Publish contract** / **Publish next revision**). Per contract: **Edit contract**, **Refresh agreements**, and acknowledge (workspace.js:86, 157, 160).
- **Checks**: recorded verification checks, heuristic confidence, the loaded plan's phases, and the iterative evaluation (workspace.js:170-200).

### 1.7 Main-window dialogs

| id | Title | Opened from |
|---|---|---|
| `settings` | Connect your provider | `settings-button`; also opens by itself when no provider is set. Fields: `provider` (OpenAI / Anthropic / OpenAI compatible), `model`, `base-url`, `api-key`, `workspace-instructions` ("Use workspace AGENTS.md"), `autonomy-level` (**Approvals**: Supervised / Safe / Yolo / Auto), and `settings-use-accounts` ("Use AI accounts instead", which opens the team view). Help text: "You can also type /safe, /yolo or /auto in a chat." (index.html:824-836) |
| `task-inspector` | Peer request / TASK DETAILS | **Inspect task** buttons. Has **Refresh task**, Prerequisite graph, Reported usage, **Review budget and replay** (`task-review` → request-review.js "Save budget and requeue"), **Inspect usage evidence** (`task-reconcile` → usage-reconciliation.js "Reconcile uncertain usage", "Record reconciliation"), and **Load more activity** (index.html:822) |
| `request-agreements` | Required agreements | **Choose agreements** (index.html:823) |

### 1.8 Slash commands the Go agent handles

All of these are parsed in `internal/agent/slash_commands.go` (`knownCommands` at :36-44) and run at the top of the agent loop (agent.go:1301, stream.go:145). Any of them typed in the main chat composer reaches the agent.

| Command | Effect (file:line) | Hinted in desktop main window? |
|---|---|---|
| `/safe` | Approval before every tool, self-eval off (:99-105) | Yes: placeholder, Mode menu, settings help text |
| `/yolo` | Only dangerous ops need approval (:107-113) | Yes: placeholder, Mode menu, settings help text |
| `/auto` | No approvals, self-evaluate loop on (:115-125) | Yes: placeholder, Mode menu, settings help text |
| `/plan` | Read-only + spec driver, writes a plan (:127-142) | Yes: placeholder, Mode menu |
| `/plan view` | Lists rendered plan HTML files in `~/.overkill/plans` (:129-131, 208-236) | **No** |
| `/build [path]` | Auto mode, loads a plan file and starts executing it (:144-176) | Placeholder only. Not in the Mode menu, and the optional path is not hinted |
| `/think` | Toggles preamble streaming before tool calls (:178-190) | **No** (the TUI queue panel mentions it, queue-panel.tsx:178) |
| `/compact` | Compacts the context now and reports the token savings (:192-201) | **No** |

In read-only configuration, `/build`, `/auto` and `/yolo` are refused (:94-96).

Messaging gateways have a larger set (internal/gateway/dispatch.go:910-1318): `/help /sessions /attach /follow /unfollow /new /end /bm /usage /estop /stop /undo /retry /steer /fork /goal /snapshot /rollback /snapshots /compact /think /plan /build`. The desktop main chat has no buttons for undo, retry, steer, fork, goal, snapshot or rollback on Go chats.

---

## 2. Team view ("AI accounts & team")

You reach it with 1 click on `team-button` (bottom of the main sidebar), or with Ctrl+K / Ctrl+Shift+P from anywhere. In the main window, Ctrl+K is ignored while the cursor is in a text field, but Ctrl+Shift+P still works (team.js:2851-2855). `team-close` (×) goes back to chats.

### 2.1 Sidebar (index.html:34-88). Everything here is visible

| id | Label | Opens / does |
|---|---|---|
| `team-pick-workspace` | (folder name) / Choose workspace | Folder picker |
| `team-palette-open` | All tools `Ctrl K` | Command palette (team.js:1507) |
| `team-orch-open` | Orchestrate a team (+ "on" dot) | `#team-orch` (team.js:1832) |
| `team-browser-toggle` | Browser | Side browser pane `#team-browser` |
| `team-terminal-toggle` | Terminal (Ctrl+`) | Terminal drawer `#team-terminal` |
| `team-compare-open` | Ask and compare | `#team-compare` |
| `team-git-open` | Source control (+ count) | `#team-git` |
| `team-memory-open` | Memory | `#team-memory` |
| `team-ext-open` | Extensions & health | `#team-ext` |
| `team-phone-open` | Phone & push (+ dot) | `#team-phone` |
| `team-voice-open` | Voice (+ "listening") | `#team-voice` |
| `team-auto-open` | Automation (+ dot) | `#team-auto` |
| `team-runtimes-open` | Runtimes | `#team-runtimes` |
| `team-bots-open` | Bots | `#team-bots` |
| `team-gateways-open` | Gateways (+ "on") | `#team-gateways` |
| `team-schedules-open` | Schedules (+ count) | `#team-schedules` |
| `team-prompts-open` | Prompts | `#team-prompts` |
| `team-rules-open` | Rules | `#team-rules` |
| `team-tabs` | **Sessions** | One tab per live session: dot, name, role, and a count of approvals waiting (team.js:995-1015) |
| `team-history`, `team-history-search`, `team-history-archived`, `team-history-refresh` | **History** | Resume past sessions. Forks are indented. Each row's **⋯** opens **Rename** and **Archive/Unarchive** (team.js:168-171) |
| `team-account-list`, `team-add-open` (+) | **Accounts** | Per account: avatar, **Sign in** / **Start** / **Open** / **Finish** primary button. **⋯** reveals status, a **Standing job** select, **New in worktree**, **Sign out** and **Remove** (team.js:292-357) |
| `team-mode-claude`, `team-mode-codex` | New sessions start in: Claude Code / Codex | Default permission mode. Full access asks for confirmation (team.js:1873-1884) |
| `team-auto-review` | Auto-review with Codex | Switch |
| `team-safety-hooks` | Safety checks | Switch. Turning it off asks for confirmation (team.js:1502) |

Empty state (`team-empty`, `team-steps`): 4 setup steps with buttons Choose workspace / Add account / Sign in / Orchestrate (team.js:253-261).

Terminal drawer (index.html:98-117): `team-terminal-tabs`, **New command**, **Open in browser**, **Send to session**, **Stop**, **Remove this command**, **Hide terminal**, a command input and **Run**.
Browser pane (index.html:119-136): Back, Forward, Reload, address bar, **Ask for changes** (sends a screenshot and the URL to the selected session), Close.

### 2.2 Per-session panel (team.js `buildPanel`, :562-700+)

**Header actions** (team.js:564-590)
- **Check with Codex** and **Red-team with Codex**: lead or role-less sessions only.
- **Send findings to lead**: reviewer and Codex sessions.
- **Fork**, **Export** (Markdown), **Side by side** / **Single view**, **Stop**, **End**.

**Composer** (team.js:601-680)
- Textarea. Enter sends. Shift+Enter adds a new line. While the session is busy, Enter queues the message, and Ctrl+Enter steers a running Codex turn.
- **Attach** (paperclip; you can also paste or drop files), **Dictate** (mic).
- **Permission mode** `team-mode-<id>`, **Model** `team-model-<id>`, **Reasoning effort** `team-effort-<id>` (team.js:604-606). All three are filled from what the CLI reports and stay **hidden** until the CLI reports choices (team.js:780-791).
- **Send** (labelled "Queue message" while busy).
- Hint line: "/ for commands · @ for files · Enter to send" (team.js:928-932).
- Slash/file menu `team-commands-<id>`. Queued-message list with remove and "Steer now" per item (team.js:939-945).

**Chips** (team.js:683-694)
- Usage meter.
- **Context meter**: clicking it asks to compact.
- Stats chip: opens Usage and cost, and appears only after a turn.
- **Rules chip**: lists the session's auto-allow rules (`team-info`).
- **MCP chip**.
- Provider chip.
- Folder or **worktree** chip: the worktree chip opens `#team-worktree`.

**Transcript entries**
- Each answer has **Copy**, **Send to…** (`#team-handoff`) and **Save as skill** (`#team-skill`) (team.js:1269-1271).
- Each message you sent has **Restore files to here** (team.js:1334).
- File-change cards have **Undo** (all files), a per-file **Undo**, **Review in editor** (needs the VS Code extension) and **Open**. The diff has **Comment** per line (team.js:1124-1135, 1219).
- Approval cards: **Allow**, **Deny**, **Always allow …** (team.js:1420-1422).
- Question card: **Answer**, **Dismiss** (team.js:1637-1644).
- Plan card: **Approve, ask before edits**, **Approve, accept edits**, **Keep planning** (team.js:1670-1673).
- Resume-after-limit bar with **Cancel** (team.js:1692). **Stop loop** (team.js:1706).
- Orchestrator team strip with worker chips and **End team** (team.js:1854-1858).

**Find bar**: Ctrl+F, with ↑ ↓ × (team.js:2830-2834).

### 2.3 Slash commands (team.js:823-837, `APP_COMMANDS`)

These run locally (team.js:648-651). The `/` menu merges four sources in this order (team.js:842-850): app commands, then saved prompts, then extension slash commands, then the CLI's own commands.

| Command | Description (verbatim, shortened) | Restrictions |
|---|---|---|
| `/fork` | Start a new session from a copy of this conversation | – |
| `/export` | Save this conversation as Markdown | override (beats a CLI command of the same name) |
| `/export-html` | Save this conversation as a web page | – |
| `/compact` | Summarise the conversation so far | a CLI `/compact` wins |
| `/new` | Start a fresh session with this account | override |
| `/check` | Ask a Codex reviewer to check the changes | lead only |
| `/redteam` | Ask a Codex reviewer to try to break the changes | lead only |
| `/browser` | Open the built-in browser | – |
| `/worktree` | Start a parallel session in its own Git worktree | not for reviewers |
| `/terminal` | Open the terminal drawer | – |
| `/loop` | Keep working over several turns until done (`#team-loop`) | override |
| `/goal` | Work toward a goal; a judge checks each answer (`#team-loop`, judge mode) | override |
| `/limits` | Budget and tool-call limit for this session (`#team-limits`) | – |

Saved prompts run as `/name`, and `$ARGUMENTS` is replaced with the words you type after the command (`#team-prompts`). Extension slash commands come from `extensions.slash()` (team.js:816-819).

### 2.4 Command palette entries (team.js:2660-2744, `add(group, label)`)

Legend for **Where else**:
- **S** = also in the sidebar.
- **C** = also a slash command.
- **B** = also a button inside another dialog or panel.
- **P** = palette only.

| Group | Label | Where else |
|---|---|---|
| Sessions | Go to <account> · <title> (one per open session) | S (Sessions tabs) |
| Start | New session as <account> | S (account Start) |
| Start | New session as <account> in a worktree | B (account ⋯ → New in worktree), C `/worktree` |
| This session | Fork this conversation | B (Fork), C |
| This session | Export transcript | B (Export), C |
| This session | Export as a web page (HTML) | C `/export-html` only |
| This session | Compact conversation | B (context meter), C |
| This session | Find in transcript (Ctrl+F) | key |
| This session | Stop the answer | B (Stop) |
| This session | Check with Codex / Red-team with Codex | B, C |
| This session | Permission mode: <mode> (one per mode) | B (mode picker, when the CLI reports modes) |
| This session | Worktree actions | B (worktree chip) |
| Side by side | Show <account> beside this session / Back to a single session | B (Side by side) |
| Panels | Open/Hide browser; Open/Hide terminal (Ctrl+`) | S |
| Panels | Source control; Scheduled prompts; Gateways…; Bots…; Automation…; Runtimes…; Phone remote control and push notifications; Voice…; Memory…; Extensions, skill store, plugins, health check; Workspace rules; Saved prompts; Ask several agents and compare | S |
| App | Import from Hermes, OpenClaw, Claude Code, Codex, Cursor | B (Memory → "Import from other agents…", team.js:3747) |
| This session | Save this work as a skill… | B (Save as skill on each answer; auto-suggest after long tasks, team.js:3729) |
| Panels | **Usage and cost** | B (stats chip, only after a turn) |
| Panels | **Debate: two agents argue a question** | **P** |
| Panels | **Best of N: one task on several accounts, keep the best** | **P** |
| Panels | **Fan out: run one prompt over a list of items** | **P** |
| Data | **Export conversations for training (OpenAI chat format, JSONL)** / **(ShareGPT format, JSONL)** | **P** |
| Panels | **PR agent: fix CI, answer reviews, review new PRs** | **P** |
| Panels | **Dev server check: console errors and failed requests after changes** | **P** |
| Panels | **Security scan: secrets, rules and dependency audits, plus a security red-team** | **P** |
| Panels | **Remote runs: keep an agent going on SSH or a cloud sandbox while this PC is off** | **P** |
| Panels | **Desktop extensions: commands, slash commands and panels** | **P** (different from the sidebar's "Extensions & health") |
| Panels | **Workflows and webhook triggers** | **P** |
| This session | **Insert the selection from VS Code** | **P** |
| This session | **Insert a ranked map of this repository** | **P** |
| Panels | **Telemetry export (OpenTelemetry)** | **P** |
| Panels | **Claude Code plugins: marketplaces and plugins per account** | **P** (different from Extensions & health → Plugins, which manages Overkill's own plugins) |
| Panels | Group chat: bots and accounts in one room | B (Bots → "Group chat…", team.js:3075) |
| App | Keyboard shortcuts (Ctrl+/) | key only |
| This session | Loop until done… (/loop) | C |
| This session | Work toward a goal (a judge checks each answer)… (/goal) | C |
| This session | Limits for this session (budget, tool calls)… (/limits) | C |
| This session | Send the last answer to another session | B (Send to… on answers) |
| Panels | Save the message box as a prompt | B (Prompts → "Use the message box text") |
| Saved prompts | /<name> (one per saved prompt) | C |
| Panels | Search history | S |
| App | Choose workspace folder; Add an account | S |
| App | Turn on/off auto-review with Codex | S |
| Team | Orchestrate a team (one account leads, the others work for it) | S |
| App | New Claude Code sessions: full access (yolo); New Codex sessions: full access (no checks at all); New sessions: ask before tools | S (default-mode selects) |
| Slash commands | /<cli command> (one per CLI command) | C |

### 2.5 Dialogs (index.html), and how you reach each one

| id | Title | Reached from | Visibility |
|---|---|---|---|
| `team-add` | Add an account | Accounts +, setup step, palette | sidebar |
| `team-login` | Sign in | account Sign in | sidebar |
| `team-confirm` | (varies) | confirmations | – |
| `team-rules` | Workspace rules | Rules | sidebar |
| `team-prompts` | Saved prompts | Prompts | sidebar |
| `team-compare` | Ask several agents and compare | Ask and compare | sidebar |
| `team-orch` | Orchestrate a team | Orchestrate a team | sidebar |
| `team-git` | Source control (Pull, Push, Create pull request, Write message, Commit all) | Source control | sidebar |
| `team-memory` | Memory. Tabs: Soul, Standing orders, Learnings, Playbooks, Notes, Tags, Tasks, Journal, Failed ideas (team.js:3143-3206); "Import from other agents…" | Memory | sidebar, but the tabs are inside |
| `team-auto` | Automation. Tabs: Setup (database + daemon), Alarms, Scheduled (cron), Procedures (team.js:3254-3309) | Automation | sidebar. No Routines tab, although the palette label says "routines" |
| `team-ext` | Extensions & health. Tabs: Installed, Skill store, Plugins, Health (doctor), Backend settings (config editor, feature flags, sync), Updates (team.js:3367-3436) | Extensions & health | sidebar, but config, flags and sync sit **3 levels deep** |
| `team-phone` | Phone & push | Phone & push | sidebar |
| `team-voice` | Voice | Voice | sidebar |
| `team-runtimes` | Runtimes | Runtimes | sidebar |
| `team-bots` | Bots | Bots | sidebar |
| `team-gateways` | Gateways (17 channels in gateways.cjs:17+: Telegram, Discord, Slack, Signal, Matrix, Email, Teams, Google Chat, LINE, Feishu, DingTalk, IRC, iMessage, WeCom, QQ, Twilio, Mattermost) | Gateways | sidebar. Help text names only 6 (index.html:704) |
| `team-schedules` | Scheduled prompts | Schedules | sidebar |
| `team-palette` | Command palette | All tools / Ctrl+K | sidebar |
| `team-room` | Group chat | palette; Bots → Group chat… | buried |
| `team-import` | Import from other agents | palette; Memory → Import | buried |
| `team-skill` | Save as a skill (+ "Suggest a skill after long tasks" toggle) | answer button; palette | buried |
| `team-handoff` | Send this answer to… | answer button; palette | buried |
| `team-worktree` | Worktree (Remove, Open folder, Copy branch name, Merge) | worktree chip; palette | buried |
| `team-info` | (rules / MCP list) | rules chip, MCP chip | buried |
| `team-usage` | Usage and cost; **Limits and failover** (daily caps, failover account, auto-resume switch) | palette; stats chip after first turn | buried |
| `team-loop` | Loop until done / Work toward a goal | /loop, /goal, palette | slash/palette |
| `team-limits` | Limits for this session | /limits, palette | slash/palette |
| `team-keys` | Keyboard shortcuts | Ctrl+/, palette | palette/key |
| `team-debate` | Debate | palette | **palette only** |
| `team-bestof` | Best of N | palette | **palette only** |
| `team-fanout` | Fan out | palette | **palette only** |
| `team-workflows` | Workflows (+ `team-triggers` "Webhook triggers" `<details>`) | palette | **palette only**; triggers buried further |
| `team-extensions` | Desktop extensions | palette | **palette only** |
| `team-telemetry` | Telemetry export (OpenTelemetry) | palette | **palette only** |
| `team-remoteruns` | Remote runs (+ "Cloud sandboxes (Daytona, E2B)" `<details>`) | palette | **palette only** |
| `team-security` | Security scan | palette | **palette only** |
| `team-plugins` | Claude Code plugins | palette | **palette only** |
| `team-devcheck` | Dev server check | palette | **palette only** |
| `team-prwatch` | PR agent | palette | **palette only** |

### 2.6 Keyboard shortcuts in the team view

These are listed in `#team-keys` (index.html:236-250) and wired at team.js:1579-1587, 2851-2858 and 4075-4086.

- Ctrl+K or Ctrl+Shift+P: palette.
- Ctrl+F: find.
- Ctrl+`: terminal.
- Ctrl+/: shortcut list.
- Ctrl+= / Ctrl+- / Ctrl+0: zoom.
- Enter / Shift+Enter / Ctrl+Enter in the composer.
- `/` and `@` menus.
- Ctrl+C stops the running terminal command.
- Esc closes the open dialog, menu or bar.

Ctrl+/, Ctrl+F and Ctrl+` work only while the team view is showing.

---

## 3. TUI (`tui/src`, Ink/React)

- **Startup**: shows "Checking configuration...". If there is no config, it runs the onboarding wizard, whose steps are Welcome, Provider, Model, TTS, Vision and Gateway (onboarding/wizard.tsx:5-10). Then the chat view, the sidebar and the status bar (app.tsx:256-341).
- **Chat** (components/chat/*): message list, thinking blocks, multiline input, Ctrl+L clears the chat (chat-view.tsx:60). The help dialog says Ctrl+Enter sends (help-dialog.tsx). There is no slash-command menu. Text such as `/plan` goes straight to the Go agent.
- **Sidebar tabs** (sidebar.tsx:38-46): Sessions, Todo, Skills, Agents (coordination), Eval (self-eval), Tests, Wizard, Queue. Tab moves to the next panel and Ctrl+B switches focus between chat and sidebar (sidebar.tsx:133).
- **Dialogs** (app.tsx:347-402):
  - Command palette.
  - Model switcher (`models.select`).
  - Session manager (`session.load`).
  - Help.
  - Steer (`backend.steer`).
  - Settings, with tabs Status, Config, System (system prompt) and Usage (SettingsPanel.tsx:193-202).
  - Dashboard (goal, plan, budget; `/api/plan`).
  - Clarify.
- **Palette commands** (commands/builtin.ts:12-96): Dashboard (Ctrl+G), Switch model, New session, Switch session, Settings (Ctrl+,), Help (Ctrl+?), Quit (Ctrl+C), Emergency stop, Steer, Fork, Undo, Retry, Theme: <name> for each theme.
- **Keybindings** (KeybindingContext.tsx:107-129; app.tsx:216-254):

  | Key | Action |
  |---|---|
  | Ctrl+K | palette |
  | Ctrl+B | sidebar |
  | Ctrl+G | dashboard |
  | Ctrl+, | settings |
  | Ctrl+C | quit |
  | **Tab** | cycle thinking level off → minimal → low → medium → high → x-high (`thinking.set_level`) |
  | **Shift+Tab** | toggle plan/build mode (`mode.set`) |
  | `/` | search in lists |
  | ← → ↓ | tabs |
  | Esc | close |

  Uncertain: Tab is bound both to "cycle thinking" (App context) and to "next sidebar panel" (sidebar). Which one wins depends on focus.
- **ConfigTab settings** (ConfigTab.tsx:299-511): Default provider, Default model, Max output tokens, Spec driven, Thinking level, Thinking budget, Animations, **Autonomy level**, Execution sandbox (read-only "Unavailable"), Auto title sessions, Daily cost limit, Compaction soft trigger, Compaction hard trigger.
  - **Likely bug**: the Autonomy level options are `["plan", "default", "acceptEdits"]` (ConfigTab.tsx:409). The Go config accepts only `readonly, supervised, full, safe, yolo, auto` (internal/config/validate.go:32-39). The desktop uses supervised/safe/yolo/auto (index.html:832). Not traced whether saving validates.
- **Status bar** shows the path, branch, LSP count and MCP count, plus a `/status` hint (status-bar.tsx:113). Uncertain: no `/status` handler was found in the Go agent (`knownCommands`) or in the TUI, so the hint may lead nowhere.
- **Features the TUI has and the desktop main chat lacks** (all on the Go agent):
  - Model switcher. The desktop changes the model only in Provider settings.
  - Thinking level (Tab) and thinking budget.
  - Plan/build toggle shortcut.
  - Steer, Fork, Undo, Retry.
  - Dashboard (goal, plan, budget).
  - Todo, Self-eval, Tests, Queue (/think) and Skills toggles in the sidebar. The desktop has only the Checks tab.
  - Session manager.
  - Themes.
  - Onboarding wizard: TTS, vision and gateway steps.
  - Config editor: spec driven, compaction triggers, daily cost limit, max output tokens, auto title.
  - System prompt editor.
  - Usage tab.

  The team view has its own versions of several of these (model and effort pickers, fork, a config editor under Extensions & health → Backend settings), but only for CLI sessions. They do not act on Go-agent chats.

---

## 4. Other surfaces

### 4.1 `ide/vscode`
A plain-JS VS Code, Cursor and Windsurf extension. It connects to the desktop over a loopback WebSocket that it finds through `~/.overkill/ide/<pid>.json` (ide/vscode/README.md).
- Commands: **Overkill: Send selection to session**, **Ask about this file** (also in the context menus) and **Connect** (package.json:26-37), plus a status-bar item.
- **The desktop uses it.** `IdeBridge` starts in main.cjs:599-604. The team view has "Insert the selection from VS Code" (palette only, team.js:1992, 2712) and "Review in editor" on changed files (team.js:1135).
- The desktop shows no connection indicator, and the main chat window does not use the extension at all.

### 4.2 `website/`
A static marketing site: `index.html` ("the frontier AI harness with a personality"), `exclusives.html` ("32 things nobody else has"), `*.live.html` variants and `assets/styles.css`. Nothing in the desktop links to or loads it (no references found).

### 4.3 `bridge/`
A Python gRPC sidecar on `127.0.0.1:50051`: embeddings, reranking and pgvector memory (bridge/README.md). The Go side uses it (cmd/overkill/bridge_cmd.go, internal/memory/bridge_adapter.go, internal/api/bridge_adapter.go, doctor check internal/doctor/checks/system.go). **The desktop does not use it directly.** backend.cjs:67 deliberately keeps bridge settings out of the app's environment. Its effect reaches users only indirectly, through Go memory features and the Health tab's doctor run (uncertain whether doctor reports it there).

### 4.4 `skills/`
Thirteen bundled skills: bug-hunt, code-review, debugging, docx, frontend-design, git-workflow, humanizer, mutation-test, overkill, red-team, self-modify, testing-pipeline, understand-anything. They are embedded into the Go binary (`bundled_skills.go:8-9`, `//go:embed skills`).
- Desktop exposure: team view → Extensions & health → **Installed** / **Skill store** tabs (`cli.skillList`, `cli.skillSearch`, `cli.skillInstall`).
- The main chat's "Project skills" panel is a different feature: per-workspace skill *evolution* drafts.

### 4.5 `examples/`
- `examples/plugins/{git-stats,notes,sdk-go}`: Go plugins with `plugin.toml` for `overkill plugin`. Desktop exposure: Extensions & health → **Plugins** tab (`cli.pluginList`, `pluginInstall`, `pluginDoctor`).
- `examples/themes/dracula.toml`: a TUI theme. Its header says "Drop in ~/.overkill/themes/ and pick it via /theme", but the TUI exposes themes as palette entries, and no `/theme` handler was found (uncertain). The desktop has no theme support.
- The desktop *extension* example is a separate folder, `desktop/examples/extensions` (standup), used by the palette-only "Desktop extensions" dialog.

---

## Discoverability problems (ranked)

1. **The team view, home of most features, sits behind one small button at the bottom of the chat sidebar, and launch always lands on the chat view.** Without an API key, launch opens a modal asking for one (renderer.js:205-209). The way out, "Use AI accounts instead", is a secondary button inside that modal (index.html:827).
   - *Fix:* remember the last view and open it at launch. With no API key, open the team view instead of the settings modal. Make "Chats | AI accounts & team" a top-level segmented switch at the top of the window.

2. **Fourteen features are palette-only.** They exist only as Ctrl+K entries, with no sidebar item, menu entry or button: Debate, Best of N, Fan out, PR agent, Dev server check, Security scan, Remote runs, Workflows + webhook triggers, Desktop extensions, Telemetry export, Claude Code plugins, Insert VS Code selection, Insert repo map, Export for training (team.js:2699-2727). The sidebar is already 18 flat items, so adding more rows won't help.
   - *Fix:* group the sidebar into collapsible sections that show every panel:
     - Run: Orchestrate, Compare, Debate, Best of N, Fan out, Workflows.
     - Watch: PR agent, Dev check, Security, Schedules, Automation.
     - Connect: Gateways, Phone, Voice, Runtimes, Remote runs, Bots.
     - Configure: Memory, Rules, Prompts, Extensions & health, Desktop extensions, Claude Code plugins, Telemetry.

     Also add a "Run" menu button next to each session's Send.

3. **The main chat's power features are invisible or half-shown.**
   - Ctrl+Enter sends and Enter adds a new line, with no hint, the opposite of the team view (renderer.js:173 vs team.js:636-641).
   - `/think`, `/compact`, `/plan view` and `/build <path>` are not hinted anywhere (slash_commands.go:129-201).
   - The new Mode menu does not show the real mode. It keeps its own renderer map, ignores typed `/yolo`, resets on restart (renderer.js:30-37, 163-172), and has no Build option. The header's `connection` line omits the mode.
   - *Fix:* add a hint line under the composer ("Ctrl+Enter to send · / for commands"). Add a `/` autocomplete listing all 8 Go commands. Read the mode back from the backend and show it as a coloured chip in the header, next to provider · model.

4. **Settings are split across three places that don't point to each other.**
   - Provider settings: main chat, with the Approvals level.
   - Team sidebar default modes and Safety checks.
   - Extensions & health → Backend settings: config editor, feature flags, sync, three levels deep.

   Usage caps and failover live inside the "Usage and cost" dialog, which you reach only from the palette or from a chip that appears after the first turn. TUI-only settings (thinking budget, compaction triggers, daily cost limit, spec driven) have no desktop UI at all, and the TUI's autonomy options don't match the backend's valid values (ConfigTab.tsx:409 vs validate.go:32-39).
   - *Fix:* one "Settings" entry, in both views, with tabs: Provider, Approvals & safety, Defaults for new sessions, Limits & failover, Backend config, Telemetry. Fix the TUI autonomy options to `supervised/safe/yolo/auto`.

5. **Go-agent chat features the TUI and the gateways have, but the desktop main chat lacks**: steer, fork, undo, retry, model switch, thinking level, dashboard (goal, plan, budget), todos, queue. The main transcript also shows raw text with no Markdown (renderer.js:56).
   - *Fix:* give each main-chat message a hover toolbar (Retry, Undo, Fork) and a Steer button while running. Put a model + thinking picker next to the Mode menu. Add a Plan/Todo tab to `#agents-panel`. Render answers with `markdown.js`.

6. **Panels hidden inside dialogs.**
   - Group chat: Bots → "Group chat…".
   - Import: Memory → "Import from other agents…".
   - Webhook triggers: collapsed `<details>` inside the palette-only Workflows dialog.
   - Cloud sandboxes: `<details>` inside Remote runs.
   - Journal, replay and behaviour scan: Memory → Journal tab.
   - Doctor: Extensions & health → Health.
   - Routines: the palette label promises them, but no tab exists.
   - *Fix:* list these sub-features in the palette by name (e.g. "Webhook triggers", "Journal / replay", "Doctor"). Add a Routines tab or drop the word from the label.

7. **Per-session controls appear only conditionally.** The mode, model and effort pickers stay hidden until the CLI reports choices (team.js:780-791). The stats chip appears only after a turn. Account actions (New in worktree, Sign out, Standing job) hide behind each account's **⋯** (team.js:296-357). History rename and archive hide behind **⋯** (team.js:168-171).
   - *Fix:* show disabled placeholders ("Model: loading…") so users learn where the pickers live. Put "New in worktree" next to Start as a split button.

8. **Two features both called "Extensions" and two both called "Plugins".**
   - Extensions: the sidebar's "Extensions & health" (Overkill plugins, skills, doctor) versus the palette's "Desktop extensions" (sandboxed UI extensions).
   - Plugins: "Claude Code plugins" (per-account marketplaces) versus the Extensions & health → Plugins tab (Overkill plugins).
   - *Fix:* merge them into one "Add-ons" dialog with tabs: Skills, Overkill plugins, Claude Code plugins, Desktop extensions, Health.

9. **Gateways under-sells itself.** The help text lists 6 channels (index.html:704), but 17 are wired, including Email, Teams, Google Chat, iMessage, Twilio and IRC (gateways.cjs:17+). The palette entry says "Telegram, Discord, Slack, email…".
   - *Fix:* list the channels as icons or a grid in the dialog header and in the sidebar tooltip.

10. **IDE integration has no visible state.** The VS Code bridge runs (main.cjs:599-604), but the app never says whether an editor is connected. "Insert the selection from VS Code" is palette-only.
    - *Fix:* add an editor-connected chip in the session chips row. Clicking it inserts the selection, and when disconnected it shows install steps from `ide/vscode/README.md`.

11. **Keyboard shortcuts are team-view-only and discoverable only through themselves.** Ctrl+/ shows the list, but only inside the team view (team.js:1579). In the main window, Ctrl+K is ignored while typing (team.js:2853), and nothing in the main window mentions Ctrl+K at all.
    - *Fix:* add a "Ctrl+K: all tools" hint to the main chat sidebar, let Ctrl+K work from the main composer, and add a Help menu with "Keyboard shortcuts" to the Electron app menu (main.cjs:859).
