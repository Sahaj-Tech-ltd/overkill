# Testing everything together

Date: 2026-11-24. Branch `feat/claude-accounts`.

This is a walk-through for trying every feature on this branch in the desktop app, in one sitting. Each section says where the feature is, how to try it, and what it needs from outside (an account, a key, a second machine). `docs/hidden-features.md` has the longer description of each feature and what has been verified.

## 1. Start the app

Prerequisites on the machine:
- Node 22 or newer and the desktop dependencies (`npm install` in `desktop/`, already done on this machine).
- Go 1.27 for the backend binary.
- Claude Code (`claude`) and/or Codex (`codex`) installed.
- Optional tools the security scan uses: gitleaks (installed here), semgrep, govulncheck.

Build the backend binary the dev app uses, then start the app (PowerShell, from the repository root):

```powershell
go build -o .cache/desktop-resources/bin/overkill.exe ./cmd/overkill
```

```powershell
cd desktop; npm start
```

Then, in the app:
1. Open **AI accounts & team**.
2. **Add an account** (the + next to Accounts). Use "Use my existing sign-in" for the Claude Code or Codex login you already have, or sign in fresh. No role is needed: every account does whatever it is asked ("Standing job" under the account's options is optional).
3. **Choose workspace** (top of the sidebar): use a throwaway git repository, not a real project, for the first run.
4. Press **Ctrl+K** for the command palette. Almost everything below starts there.

Known blocker: on this machine the default Claude Code login had a billing problem, so live model turns failed. Use an account with working billing for anything that sends a message to an agent.

## 2. Checklist

Tick these off in order; later ones build on earlier ones. "No model" means it works without spending model usage.

### Autopilot and orchestration

| Try | How | Needs |
|---|---|---|
| Yolo for new sessions | Sidebar bottom → **New sessions start in**: Claude Code "Full access (yolo)", Codex "Full access (yolo)" (or palette → "New Claude Code sessions: full access (yolo)") | none |
| Yolo for one session | The **Permission mode** menu in the session's message box, or palette → "Permission mode: Full access (yolo)" | a session |
| Safety checks | Sidebar bottom → **Safety checks** switch. On, they still stop `rm -rf`, force pushes and protected-path writes even in full access | none |
| Orchestrate a team | Sidebar → **Orchestrate a team**: pick the Codex account as orchestrator, tick the Claude accounts, choose "The orchestrator (autopilot)", give a goal. The orchestrator starts workers (each in its own tab, chips above its transcript), answers their approvals, questions and plans, and gets each finished turn as a report | 2+ signed-in accounts |
| Main-window approvals | Provider settings → **Approvals**: Supervised, Safe, Yolo (asks only for dangerous commands), Auto. `/safe`, `/yolo`, `/auto` also work in a chat | provider key |

### Sessions and conversation

| Try | How | Needs |
|---|---|---|
| Send a message, see tools, approve one | Start a session on the Lead account, ask it to create a file | working account |
| Question and plan cards | Ask it to "ask me which option I prefer before doing X", and to make a plan before editing (set the session's mode to Plan) | working account |
| Sub-agent steps | Ask for something that makes it use the Task tool ("use a sub-agent to find …"); its steps nest under the Task call | Claude Code account |
| File changes card, View/Undo | After an edit turn: View changes, Undo one file, Undo all | working account |
| Fork and session tree | Palette → Fork this conversation; History shows the fork under its parent | working account |
| Limits, loop, goal | `/limits`, `/loop`, `/goal` | working account; goal uses a Haiku judge |
| Best of N | Palette → Best of N (2–4 builder accounts, worktrees) | 2+ accounts, git workspace |
| Fan out | Palette → Fan out; one prompt with `{{item}}` over a list | working account |
| Resume after a usage limit | Usage → Limits → auto-resume on; happens by itself when an account hits its limit | an account that hits a limit |
| Voice | Palette → Voice; dictation, read aloud, hands-free with wake word, **Conversation mode** (answers read aloud, mic reopens; say "goodbye" to end) | microphone (Windows speech) |

### Safety and review

| Try | How | Needs |
|---|---|---|
| Safety hooks (Claude Code) | Ask the agent to `rm -rf` a folder or read `~/.ssh/id_rsa`: you get an approval card; a write to a protected path is refused | working Claude Code account |
| Codex safety checks | Same requests on a Codex session: refused automatically, or a highlighted card with the reason | working Codex account |
| Check / Red-team with Codex | Palette → Check with Codex, Red-team with Codex | reviewer account |
| Security scan | Palette → Security scan → Scan. Put a fake key (`AWS_KEY = "AKIA…"`) in a file first to see gitleaks catch it. Tick dependency audits for npm audit / govulncheck (they go online). Tick the red-team box to have the reviewer do a security review | gitleaks (no model); reviewer for the red-team |
| Dev server check | Start any dev server in the workspace, palette → Dev server check, enter its address, Check now; turn on "Check automatically" and let an agent edit files | a dev server (no model for the manual check) |
| Machine policy | Create `%ProgramData%\Overkill\policy.json` (admin), e.g. `{"disableGateways": true, "maxSessionUsd": 5, "lockedSettings": {"safetyHooks": true}}`, restart the app: the Desktop extensions panel shows the restrictions, gateways refuse to start, the safety-hooks switch is locked | admin rights (no model). Delete the file afterwards |

### Panels

| Try | How | Needs |
|---|---|---|
| Claude Code plugins | Palette → Claude Code plugins: pick an account, add a marketplace (`anthropics/claude-plugins-official`), install a plugin, turn it off, uninstall | Claude Code account (no model) |
| Desktop extensions | Copy `desktop/examples/extensions/standup` into the extensions folder (panel → Open extensions folder), Reload; run "turns finished today", see its panel; type `/standup` in a session | none for the panel; a session for `/standup` |
| Workflows | Palette → Workflows: run a built-in (`propose-and-pick` needs 2 accounts), or paste a workflow in the editor and save it; watch the step tree | accounts named in the workflow; shell steps need the opt-in |
| Webhook triggers | Same panel → Webhook triggers: add one for a workflow, Copy URL, then from PowerShell: `Invoke-RestMethod -Method Post -Uri <url> -ContentType application/json -Body '{"sender":{"login":"me"}}'` | none locally; a tunnel for GitHub |
| Remote runs | Palette → Remote runs: pick an SSH runtime (Runtimes panel) or save a Daytona/E2B sandbox, start a task, close the app, reopen it later and see the result | an SSH host signed in to the CLI, or a Daytona/E2B key and an image with the CLI signed in |
| PR agent | Palette → PR agent: watch a PR with red CI, or a whole repository for new PRs | signed-in `gh`, a GitHub repo |
| Training data export | Palette → Export conversations for training (OpenAI or ShareGPT JSONL) | some saved conversations |
| Telemetry export | Palette → Telemetry export: endpoint of an OTLP/HTTP collector (e.g. a local OpenTelemetry Collector or Grafana Alloy on :4318) | a collector |
| Repo map | Palette → Insert a ranked map of this repository (into the message box); agents also get a `repo_map` tool | none |
| Phone remote | Palette → Phone remote control | phone on the same network |
| Automation, memory, schedules | Palette → Automation / Memory / Scheduled prompts | backend binary |

### IDE

1. In VS Code (or Cursor or Windsurf): Command Palette → **Developer: Install Extension from Location…** → choose `ide/vscode` (see `ide/vscode/README.md` for older forks).
2. With the app running, the status bar shows a plug icon next to "Overkill" when connected (Command Palette → "Overkill: Connect" otherwise).
3. Select code → Command Palette → **Overkill: Send selection to session**, or **Overkill: Ask about this file**: the app's composer fills in.
4. In the app: palette → **Insert the selection from VS Code**.
5. After an agent edits files: **Review in editor** on a changed file opens VS Code's diff view; Accept keeps it (with your edits), Reject undoes that file. **Open** opens it there.

### Chat gateways

Palette → Gateways. Pick the account that answers and the workspace, fill a channel, turn it on, Save, Start. Every channel has an allowlist field; fill it.

| Channel | Needs | Public URL |
|---|---|---|
| Telegram, Discord, Slack | bot tokens | no |
| Email | a mailbox (IMAP + SMTP, app password) | no |
| Signal, Matrix, Mattermost | their servers / tokens | no |
| IRC | a network and nick (SASL for allowlists) | no |
| iMessage | a Mac running BlueBubbles | no |
| QQ, DingTalk | bot app credentials | no (connect out) |
| Teams, Google Chat, LINE, Feishu/Lark | bot app credentials | yes: tunnel to `127.0.0.1:8789` + `/teams`, `/googlechat`, `/line`, `/feishu` |
| WeCom | app credentials | yes: tunnel to `127.0.0.1:8791/wecom/callback` |
| Twilio | account, number | yes: tunnel to `127.0.0.1:8792`, give its address in the form |

A tunnel for testing: `cloudflared tunnel --url http://127.0.0.1:8789` prints an https address to paste into the provider's console.

## 3. Automated tests

These run without any account or key. From `desktop/`:

```powershell
npm test
```

```powershell
npm run test:e2e
```

`npm test` is the unit suite with fake Claude Code / Codex CLIs. `test:e2e` drives the real Electron app (panels need no model; `agent.e2e.cjs` runs real turns only with `$env:OVERKILL_E2E_AGENT = '1'`; `docker.e2e.cjs` needs Docker).

Go, from the repository root:

```powershell
go test ./...
```

## 4. What has not been tried for real

Everything above is tested against fakes or local servers. These have never touched the real service:
- live model turns on this machine (billing problem on the default Claude Code login);
- every chat provider: no real Telegram, Teams or other bot has been connected from this branch;
- Daytona and E2B sandboxes, and a real SSH host for remote runs;
- the VS Code extension in a real editor;
- fal.ai video/music generation (needs `FAL_KEY`);
- an OpenTelemetry collector;
- voice conversation mode with a microphone;
- Modal is not supported (no REST API).
