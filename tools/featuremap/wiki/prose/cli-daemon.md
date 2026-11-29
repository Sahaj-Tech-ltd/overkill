## What this subsystem is

`overkill` is one Cobra binary, built from `cmd/overkill`. Most user-facing surfaces are subcommands of it:

- the Ink TUI (the default command);
- the API server ([[cli:overkill serve]]);
- the private backend that the Electron app launches ([[cli:overkill desktop-server]]);
- the long-running background process ([[cli:overkill daemon start]]);
- maintenance commands such as [[cli:overkill config]], [[cli:overkill check]], [[cli:overkill audit]] and [[cli:overkill update]].

Four small packages support it:

- `internal/daemon` holds the socket RPC that CLI processes use to talk to a running daemon.
- `internal/processrunner` runs child processes so that cancelling kills the whole process tree.
- `internal/term` asks the terminal whether its background is dark.
- `internal/childruntime` builds the restricted runtime for delegated sub-agents.

## Boot: what every command does first

[[go:cmd/overkill.rootCmd]] has a persistent pre-run hook that runs before any subcommand ([[file:cmd/overkill/root.go#L56-L182]]). `setup` skips config loading and only bootstraps the home folder. Every other command:

1. resolves the config path (the `--config` flag, or the default), loads it, and resolves secrets;
2. bootstraps the Overkill home folder through [[go:cmd/overkill.BootstrapOverkillHome]], which never overwrites files the user edited;
3. logs validation and database warnings, then applies config migrations in memory;
4. loads feature flags from features.toml, builds the skill registry (bundled skills plus the user's skills folder) and the extensions manager. A skill that fails to load or register stops the command ([[file:cmd/overkill/root.go#L157-L165]], see [[page:skills]]);
5. loads settings defaults and starts hot reload. A hot-reload startup failure also stops the command ([[file:cmd/overkill/root.go#L178-L180]]).

With no subcommand, the root command opens the setup wizard if no provider is configured, and otherwise starts the TUI through [[go:cmd/overkill.runInkTUI]] ([[file:cmd/overkill/root.go#L184-L197]]). The TUI's light or dark theme comes from [[go:internal/term.QueryBackground]], which sends an OSC 11 query and waits 200 ms for the reply ([[file:cmd/overkill/tui.go#L80-L82]]).

## Three ways to host the API

All three build the same runtime with [[go:cmd/overkill.newRuntimeServices]] and an [[go:internal/api.Server]]. What differs is around it.

- **[[cli:overkill serve]]** ([[go:cmd/overkill.runServe]]) opens the configured Postgres, listens on the `--addr` address (default 127.0.0.1:7777, although the flag help calls it the ACP server address, [[file:cmd/overkill/serve_cmd.go#L98]]), starts any enabled gateway bots, and starts the completion-notify poller that delivers finished-task alerts to chat channels ([[file:cmd/overkill/serve_cmd.go#L36-L94]]). Its `--workers` flag is declared but never read ([[file:cmd/overkill/serve_cmd.go#L97]]).
- **[[cli:overkill desktop-server]]** ([[go:cmd/overkill.runDesktopServer]]) is hidden and is run by the Electron app. [[js:desktop/src/backend.cjs#Backend.start]] spawns it with absolute `--postgres-bin` and `--data-dir` paths ([[file:desktop/src/backend.cjs#L86]]). The server:
  - removes the provider key variable from its environment so child processes cannot inherit it;
  - turns off gateways and sync auto-push;
  - starts a private PostgreSQL cluster through the local database manager and runs migrations;
  - listens on a random loopback port.

  [[go:cmd/overkill.serveDesktopAPI]] then prints exactly one JSON "ready" line with the address and bearer token on stdout ([[file:cmd/overkill/desktop_cmd.go#L156-L177]]), and [[js:desktop/src/backend.cjs#validateReady]] checks it. When the parent closes stdin, the server shuts down ([[go:cmd/overkill.ownDesktopInput]]).
- **The TUI** builds its own in-process API server and launches the Ink frontend against it ([[file:cmd/overkill/tui.go#L70-L77]]).

The desktop also reaches many CLI subcommands directly. The preload `cli` family ([[preload:overkill.cli.updateCheck]] and its siblings) is handled in the Electron main process, which runs the bundled binary. For example, it runs `update --check` with a 60-second timeout ([[file:desktop/src/main.cjs#L400]]).

## The daemon

[[go:cmd/overkill.runDaemonStart]] ([[file:cmd/overkill/daemon.go#L121-L479]]) is the background host for scheduled work:

1. It refuses to start if the pidfile names a live process, and writes its own pidfile otherwise.
2. It opens Postgres, persists the task ledger, builds shared runtime services, and starts a background API server that owns durable flow resumption.
3. A health sweep runs once, in the background, through [[go:internal/doctor/health.RunDoctor]] (see [[page:diagnostics]]).
4. It starts the cron scheduler (output goes through gateways, and is held while the user is active), the alarm clock, the routine engine and the flow store. If neither cron nor automation starts, the daemon exits.
5. It arms a daily session snapshot, the ledger sweeper that marks stuck tasks as lost, a terminal-task sink that files alerts, the SSE dashboard, an opt-in SOP webhook, the behaviour-monitor ticker and the opt-in impossible-task probe.
6. Last, it opens the RPC socket and registers `ping`, alarm, flow, routine, procedure, cron and `estop` handlers.

The socket is [[go:internal/daemon.Server]]. [[go:internal/daemon.SocketPath]] puts it in the Overkill home folder, falling back to a path in the user's home folder when the first path would be too long ([[file:internal/daemon/socket.go#L35-L56]]). [[go:internal/daemon.Server.Start]] removes a stale socket, listens on a Unix socket and sets mode 0600, which is the only access control ([[file:internal/daemon/socket.go#L111-L150]]). On Windows, Go's chmod only sets or clears the read-only attribute, so the mode does not limit who can connect. Each connection carries one newline-terminated JSON [[go:internal/daemon.Request]], handled with a 25-second deadline ([[file:internal/daemon/socket.go#L193-L227]]).

Other processes reach the daemon through [[go:internal/daemon.Client]]:

- [[cli:overkill daemon status]] pings it and reports the pid, uptime and version ([[go:cmd/overkill.runDaemonStatus]]);
- `overkill cron`, `overkill estop`, the routine and procedure commands, and every agent's routine forwarder call their own ops on it.

See [[feature:daemon-lifecycle]].

## Process control

[[go:internal/processrunner.Run]] is shared by the agent's shell tool, hooks, the LSP and MCP clients, the local PostgreSQL manager, the CLI's `!` shell escape, gateway shell commands, the completion auditor and the child audit tools ([[file:internal/tools/shell.go]], [[file:internal/hooks/process_windows.go]], [[file:internal/lsp/client.go]], [[file:internal/mcp/client.go]], [[file:internal/localdb/lifecycle.go]]).

- On Windows it starts the child suspended, assigns it to a Job Object that kills its members when closed, then resumes it. Cancelling terminates the whole job ([[file:internal/processrunner/process_windows.go#L19-L71]]).
- On Unix it puts the child in its own process group and kills the group ([[file:internal/processrunner/process_unix.go#L17-L40]]).

[[go:internal/processrunner.OutputCapture]] caps how much output is kept in memory.

## Delegated children

[[go:internal/childruntime.Factory.Build]] turns a sub-agent worker config into a runner. [[go:internal/childruntime.runner.Run]] uses a fixed task prompt styled by the personality level ([[file:internal/childruntime/runtime.go#L159]]), wraps the provider to meter usage, and records every tool call. Two factories exist in `cmd/overkill`. The normal one, [[go:cmd/overkill.childFactory]], passes the skill registry, the instructions and the personality, and configures each child agent with the same safety walls as its parent: the deploy-hours wall, the loop detector and alerts ([[file:cmd/overkill/orchestration_setup.go#L27-L39]]). LATS branches and contract drivers use it too. The read-only audit setup passes none of this ([[file:cmd/overkill/audit_setup.go#L22]]).

## Maintenance commands

- [[cli:overkill config]] shows, gets and sets values by dot path using reflection, and also validates, initializes and migrates the config ([[feature:config-editor]]).
- [[cli:overkill check]] runs a secret scan, gofmt, go vet, govulncheck, tsc and npm audit, plus golangci-lint and gosec with `--full` ([[file:cmd/overkill/check.go#L39-L79]]).
- [[cli:overkill audit]] has two steps: [[cli:overkill audit start]] saves a workspace baseline, and [[cli:overkill audit run]] checks an agent's claims against it.
- [[cli:overkill tools-mcp]] builds a normal session runtime for a workspace and serves its tools over MCP on stdio ([[go:cmd/overkill.runToolsMCP]]).
- [[cli:overkill update]] fetches the latest release ([[go:cmd/overkill.runUpdate]]). [[go:cmd/overkill.installUpdateRelease]] checks the asset URL, downloads the binary and compares its SHA-256 with the published checksum. It then either replaces the binary atomically and keeps a backup for `--rollback`, or, on Windows, saves the verified file next to the running binary for a manual swap ([[file:cmd/overkill/update_integrity.go#L320-L370]]). Binaries bundled inside a macOS app are refused ([[go:cmd/overkill.rejectDesktopSelfUpdate]]). See [[feature:self-update]].

## Known gaps

- **The daemon job queue serves only ACP.** [[cli:overkill acp serve]] builds a [[go:internal/daemon.JobStore]] and a [[go:internal/daemon.Worker]] with [[cfg:acp.job_workers]] workers (default 1), so the ACP server registers its job routes ([[file:cmd/overkill/acp_cmd.go#L82-L101]], [[file:internal/acp/server.go#L231-L233]]). [[go:cmd/overkill.acpJobRunner]] runs each job as one turn in a fresh session. The daemon itself does not use the queue, and no app has a jobs view.
- **No frontend runs some commands.** [[feature:pre-push-check]] and [[feature:session-snapshots-export]] are reached only from the CLI. [[cli:overkill check]] runs no tests, and push never calls it, so nothing gates a push.
- **Fewer alert producers than claimed.** Only behaviour-monitor findings and finished tasks write alerts ([[feature:alerts]] is claim-partial).
