# Overkill desktop

The desktop window uses the shared Go API/runtime and a private native PostgreSQL cluster. It does not require a manually started database, terminal UI, system Node, or Go at application runtime. Development builds currently target macOS arm64.

From the repository root, with Node 24 and Go 1.26 available:

```sh
npm ci --prefix desktop
node desktop/node_modules/electron/install.js
node scripts/prepare-desktop.mjs
npm start --prefix desktop
```

`prepare-desktop.mjs` verifies a pinned SHA-256 for the PostgreSQL 17.11 vendor artifact, checks the extracted executable version, and builds the current Go backend. It records a resource manifest under ignored `.cache/desktop-resources`. Electron is pinned in the npm lockfile and its installer verifies the vendor checksums. The PostgreSQL bundle is sourced from Zonky's Maven artifact; its complete redistribution notices/source obligations remain a distribution gate.

```sh
npm test --prefix desktop
OVERKILL_REQUIRE_DESKTOP_TEST=1 npm test --prefix desktop
OVERKILL_POSTGRES_BIN_DIR="$PWD/.cache/desktop-resources/postgres/bin" \
  OVERKILL_REQUIRE_LOCALDB_TEST=1 go test -race ./internal/localdb
```

The mandatory native test launches the real Electron window, encrypted provider setup, Go backend and private database. A controlled local provider drives actual tool execution, workspace file creation and durable history. It verifies cancellation of a real provider stream, clean database shutdown, relaunch with restored chat, and reconnect with preserved history after an owned-database crash. The database suite also tests exclusive ownership, paths with spaces, persistent data, crash recovery, cancellation and preservation of unmanaged/corrupt clusters.

Development accepts `OVERKILL_DESKTOP_DATA_DIR` for isolated application data and `OVERKILL_DESKTOP_RESOURCES` for an alternate resource directory. Installed applications ignore these overrides. Provider credentials remain encrypted on disk and outside renderer IPC; the child removes its credential environment variable after resolving the in-memory configuration and before launching subprocesses.

Both development and installed applications accept an explicit absolute profile directory, for example `"/path/to/Overkill Development.app/Contents/MacOS/Overkill" --overkill-profile="/absolute/path/App Data"`. Each profile keeps separate settings, chats, database and instance lock. Omitting the flag uses the normal application data directory; an invalid or duplicate profile flag fails startup.

Local development packaging uses the settled dependency inventory and notices:

```sh
node scripts/package-desktop-dev.mjs
node scripts/test-installed-desktop.mjs /absolute/path/to/Overkill-0.1.0-development-arm64.dmg
```

The packager copies the pinned Electron runtime, application source, native backend/database and notices into a real app bundle, signs local copies ad hoc, checks native loader dependencies/signatures and creates a compressed DMG under `.cache/distribution`. It does not publish artifacts. The installed test mounts the image read-only, copies the app into a temporary installation path containing spaces and drives the packaged window with isolated profile data. Same-version replacement tests data preservation; it does not establish cross-version database migration or minimum-OS compatibility. These development artifacts remain `distributionReady: false`, without Developer ID signing or notarization.

Release readiness is tracked in [DELIVERY_PLAN.md](../DELIVERY_PLAN.md). A current development DMG has passed bounded installed smoke testing; real Keychain acceptance for that exact new image remains pending. Remaining runtime/coordination acceptance, dependency/source obligations, broader installations and release signing still prevent a finished public distribution.

The Agents button opens workspace coordination. Register two chats in the same workspace with distinct names (for example `frontend` and `backend`) and roles. Select a peer and send a request; the existing background worker executes accepted requests when the recipient is available. Correspondence shows persisted accepted/started/completed/failed states and replies. `accepted` means queued, not completed. Registration is immutable for that chat; use a new chat for a different identity. API credentials remain outside the renderer. These local controls do not implement signed external webhook delivery.

Native resource checks and current packaging limits are recorded in [RESOURCE_INVENTORY.md](RESOURCE_INVENTORY.md).

Actual image/install results and the current Keychain authorization boundary are recorded in [INSTALLED_ACCEPTANCE.md](INSTALLED_ACCEPTANCE.md). Source acceptance now includes a responsive startup window while Keychain waits, bounded secret operations and replacement-key recovery.

## AI accounts & team

**AI accounts & team** (sidebar, or **Use AI accounts instead** in Provider settings) runs your own Claude Code and Codex subscriptions without an API key or the backend database. Each account is an isolated official CLI profile (`CLAUDE_CONFIG_DIR` or `CODEX_HOME` under `~/.overkill/agent-accounts/profiles/`), or the login already on this computer. Sign-in runs each CLI's own flow from the app: Claude Code shows its page and accepts the pasted code; Codex opens the ChatGPT page (or a device code) and completes on its own. Overkill never reads or stores the credentials.

Roles: the **lead builder** (Claude Code) gets an `overkill-accounts` MCP server whose `delegate` tool runs tasks on **helper** Claude Code accounts; a **reviewer** (Codex preferred) checks the uncommitted changes with Codex's native review or red-teams them, in a read-only sandbox, and its findings can be sent back to the lead, automatically for up to two rounds; an **operator** (Codex) uses Codex's own plugins, such as its browser and computer use, when they are installed for that login. Sessions are live (Claude Code stream-json and the Codex app-server), so tool approvals appear in the app. A reviewer that hits its usage limit fails over to another reviewer account.

```sh
npm test --prefix desktop   # includes test/agent-hub.test.cjs with fake CLIs
```

The CLI equivalent is `overkill claude add|login|status|start|delegate`.

### Sessions across restarts

Sessions, their turns, approvals and questions, team links (lead and workers), worker reports and usage-limit state are kept in `agent-hub/agent-hub.sqlite` in the app's data folder: an append-only event log plus tables built from it, written in one SQLite transaction (`src/hub-store.cjs`). Quitting keeps open sessions; a crash loses nothing that was committed.

When the app starts again it first stops CLIs an earlier run left behind (only a process whose pid and OS start time both still match its record, with its whole tree; a reused pid is never touched), then brings every open session back with the same tab. A turn that was running is marked interrupted with a note. Whether a session carries on by itself is the **When the app starts again** setting in the Usage dialog (`restartResume` in `policies.json`):

- `auto` (default): sessions that run unattended carry on (team sessions, Claude Code in Auto or Full access, Codex in Full access). Claude Code resumes with `--resume <session id>`, Codex with `thread/resume`; an interrupted turn gets a "continue where you left off" message. Others come back as **Resumable** and start their CLI, resuming the conversation, when you send a message.
- `always`: every open session carries on.
- `never`: every session waits for you.

A turn that was waiting for your approval is not continued automatically, nor is one that was already continued three times within five minutes. A usage-limit resume that was waiting for the reset still fires after a restart. While the app's stop latch is set nothing carries on by itself.

Team workers' reports and decisions go to a durable mailbox and reach the lead by themselves: through `wait_for_reports` if one is open, as a message when the lead is idle and the team runs on autopilot, or else at the start of the lead's next turn.

Each CLI binary is asked for `--version` the first time it is used; the ranges are in `src/cli-compat.cjs` and can be replaced per CLI with `cli-compat.json` in the accounts folder. A version known not to work is refused with a clear error; one outside the tested range starts with a warning. Every Claude Code stream-json line and Codex JSON-RPC message is checked before use; a malformed or over-long line is logged and shown as a warning in the session.

**Start on the account with the most usage left** (and `start_worker` with `account: "auto:claude"` or `"auto:codex"`) picks among your accounts of that CLI using the usage-limit windows the CLIs themselves report, skipping accounts that are inside a limit window.

## Workspace task inspection

Current source adds Tasks, Contracts and Checks tabs to the workspace rail. Peer messages show backend states (queued, working, blocked, completed, failed or cancelled), with an inspector for participant-filtered activity replay and shared task usage. Optional task names/token limits create real root-request budgets. Pending, missing or unconfirmed usage never appears as a complete zero-cost estimate. Limits gate subsequent calls and can be exceeded by requests already running.

Review/resend prefills a draft; it does not execute work automatically. It preserves the original conversation scope for unnamed requests and both token/cost limits for existing tasks. The reused scope remains visible and bound until the user explicitly starts a new request or changes the task name. A blocked recipient waits for review/cancellation; resending does not silently cancel or resume previous work. Task details use fresh server state and bounded cursor pages, with session/task generation guards against stale asynchronous results.

Contract inspection shows schema revisions, acceptance criteria, owned paths, artifact references, pinned dependencies and actual agreement blockers. Agreement readiness is not a passing integration test. Checks show recorded observations for the selected chat, including skipped/cancelled/unconfirmed outcomes and persistence errors. Heuristic confidence is labeled separately; full iterative self-evaluation remains unavailable.

The `workspace-native.test.cjs` scenario runs the production Electron renderer/preload/main IPC, current Go backend, private PostgreSQL and controlled provider. It verifies actual JSON write/check output, asynchronous peer work, budget stops, contract readiness, task replay, draft-edit races, preserved unnamed/cost budgets on resend, and wide/narrow layouts. Its disposable credential fixture avoids Keychain interaction and makes no encryption claim. The separate original native test still verifies actual encrypted setup, cancellation, relaunch and database recovery. The sequential combined source desktop suite passes **26 tests with zero skips** in `.cache/desktop-workspace-full-native-serial.log`.

These source panels are newer than the accepted XvnHeb development DMG. No installed-app acceptance transfers to a new package automatically. The original COORD-07 remains partial: terminal UI parity, complete presence/assignment, task graph/worktree integration, native notifications and review/resolve controls are not all implemented.

The desktop test command serializes test files because the native scenarios launch and close real macOS applications. A preceding parallel run lost its blocked-Keychain window early (25 passed, one failed; `.cache/desktop-workspace-full-native-final.log`); the isolated startup recheck passed (`.cache/desktop-startup-recheck.log`). The exact cause of that early closure is unconfirmed. Serialization changes scheduling, without skipping tests or relaxing assertions.
