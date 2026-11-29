This page covers how a conversation is kept: the session record and its PostgreSQL store, the file checkpoints taken before risky tool calls, syncing sessions to another machine, and sharing a session as a web page.

## Sessions

A [[go:internal/session.Session]] holds the id, title, workspace folder, model, provider, token and cost totals, status and the full message list, plus `ParentID`, `Children` and `BranchedAtTurn` for sessions that were forked from another ([[file:internal/session/session.go#L13-L41]]). [[go:internal/session.NewSession]] gives it a random UUID and the status `active`.

Storage goes through the [[go:internal/session.Store]] interface (create, load, save, delete, list, close) with two optional capabilities: [[go:internal/session.Brancher]] for forks and [[go:internal/session.HistoryReader]] for reading committed messages during a running turn ([[file:internal/session/store.go#L10-L43]]). The only implementation is [[go:internal/session.PostgresStore]], built by [[go:internal/session.NewPostgresStore]], which runs its own migration on open ([[file:internal/session/postgres.go#L35-L68]]).

### Saving a turn

The API server, the Zed ACP agent and the CLI REPL save each turn through one function, [[go:internal/api.PersistAgentSession]]; the gateway fork path uses it too. It loads the stored record, copies in the agent's current model and history, sets the turn count to the number of messages, fills an empty title from the first user message, and saves ([[file:internal/api/persistence.go#L11-L42]]). The API server calls it from [[go:internal/api.Server.saveSessionState]] ([[file:internal/api/server.go#L1116-L1130]]); the CLI REPL calls it after each turn with a 5 second deadline and then queues a sync push ([[file:cmd/overkill/run.go#L732-L743]]).

Titles come from [[go:internal/session.Session.AutoTitle]]: the first user message, trimmed to 72 runes and 75 bytes, cut at a word boundary when one exists past character 40, with an ellipsis ([[file:internal/session/session.go#L55-L87]]). This title is set without a model call, so it cannot use up the deadline for saving a cancelled turn. In the API server a model title replaces it in the background after the first exchange; [[page:providers-routing]] describes that step.

### Retention

[[cfg:session.max_sessions]] caps how many top-level sessions are kept; 0, the default, keeps all. After a session is created, [[go:internal/api.Server.afterSessionCreate]] prunes the oldest ones in the background. Each pruned session is first written as JSON to [[cfg:session.archive_dir]] by [[go:internal/session.ArchiveToDir]], and sessions open in the server or running a turn are kept. With no archive folder known, nothing is pruned ([[file:internal/api/session_retention.go#L30-L86]]). [[cli:overkill run]] applies the same cap after it creates its session ([[file:cmd/overkill/session_cap.go#L11-L32]]).

### Draft stash

The stash holds unsent drafts in stash.json in the Overkill home folder ([[go:internal/session.StashStore]]). The API server serves it through [[rpc:stash.save]], [[rpc:stash.list]], [[rpc:stash.pop]] and [[rpc:stash.drop]] ([[go:internal/api.Server.handleStash]]), with limits under [[cfg:stash]]. In the desktop, Ctrl+S or [[slash:desktop:/stash]] saves the chat box, and the command is handled by the desktop without reaching the agent ([[file:desktop/src/chat-tools.js#L118-L128]]). The TUI has [[slash:tui:/stash-list]] and [[slash:tui:/stash-pop]].

### Forks

The [[rpc:agent.fork]] handler, [[go:internal/api.Server.handleAgentFork]], checks that the store is a `Brancher` and calls [[go:internal/session.PostgresStore.Branch]] at the parent's current turn count ([[file:internal/api/handlers.go#L306-L334]]). Gateways get the same through [[go:cmd/overkill.gatewayForker]] when a database is available ([[file:cmd/overkill/gateway_recovery.go#L114-L143]]). The full fork feature is documented on [[page:desktop-renderer]] ([[feature:session-fork]]).

From the command line, [[cli:overkill session list]], [[cli:overkill session show]] and [[cli:overkill session delete]] work on the same store ([[file:cmd/overkill/session_cmd.go#L15-L40]]).

## File checkpoints

Checkpoints are plain file copies, not git commits. Git snapshots are a separate, git-based system covered on [[page:git-features]] ([[feature:git-snapshots-rollback]]). [[go:internal/checkpoint.Manager]] owns a root folder (the runtime uses the `checkpoints` folder in the Overkill home) and keeps a bounded number of checkpoints per session ([[file:internal/checkpoint/checkpoint.go#L56-L107]]). Each checkpoint is a folder holding a [[go:internal/checkpoint.Manifest]] and one file per captured entry, named by its SHA-256. An entry records whether the file existed, so a restore can delete files that were created afterwards ([[file:internal/checkpoint/checkpoint.go#L35-L54]]).

### Taking one automatically

1. When a session is bound, [[go:cmd/overkill.runtimeServices.bindSession]] creates a session-scoped manager with [[go:internal/checkpoint.NewSessionManager]], keeping 5 per session and limited to the workspace ([[file:cmd/overkill/runtime_setup.go#L328-L331]]), and wraps it in [[go:cmd/overkill.checkpointSnapshotterAdapter]] on the session runtime ([[file:cmd/overkill/runtime_setup.go#L378]]).
2. Both the API ([[file:internal/api/handlers.go#L1533]]) and the CLI ([[file:cmd/overkill/run.go#L307]]) install it with [[go:internal/agent.Agent.SetCheckpointSnapshotter]].
3. Before each tool call, the ReAct loop and the streaming loop call [[go:internal/agent.Agent.preToolCheckpoint]] ([[file:internal/agent/react.go#L178-L194]], [[file:internal/agent/stream.go#L709-L723]]). It does nothing in reader privilege mode. [[go:internal/agent.destructivePaths]] decides what to capture: the paths named by file-writing tools, or an empty list (meaning the whole workspace) for any shell call, any git call, or a write tool with no recognisable path. Read-only actions of the `fs` tool return nothing ([[file:internal/agent/checkpoint_guard.go#L117-L190]]).
4. [[go:internal/checkpoint.Manager.snapshotLocked]] resolves an empty list through [[go:internal/checkpoint.Manager.workspacePaths]], which asks `git ls-files` for tracked and untracked non-ignored files and, when that fails, walks the whole folder tree instead, skipping the git folder ([[file:internal/checkpoint/checkpoint.go#L298-L344]]). It refuses more than 4096 files and publishes the manifest only after every byte is captured; a partial snapshot is deleted ([[file:internal/checkpoint/checkpoint.go#L133-L170]], [[file:internal/checkpoint/checkpoint.go#L301-L312]]). Files over 1 MiB fail the snapshot.
5. On success the agent emits [[event:checkpoint_created]] with a receipt naming the scope ([[file:internal/agent/checkpoint_guard.go#L103-L110]]), and the adapter explains what that scope protects ([[file:cmd/overkill/checkpoint_adapter.go#L19-L37]]). On failure the tool is **not run**: the loop records "required checkpoint failed" as the tool result and emits [[event:checkpoint_failed]].

Old checkpoints are dropped by [[go:internal/checkpoint.Manager.pruneSessionLocked]] once a session has more than its limit ([[file:internal/checkpoint/checkpoint.go#L584-L596]]).

### Restoring

[[go:internal/checkpoint.Manager.Restore]] loads a manifest, refuses one that belongs to another session, and writes every entry back, deleting files that did not exist at snapshot time ([[file:internal/checkpoint/checkpoint.go#L349-L365]]). Before writing, it takes a "before restore" checkpoint of the files it is about to change, and keeps it even if the restore fails part way ([[file:internal/checkpoint/checkpoint.go#L435-L440]]). The surfaces are:

- the CLI: [[cli:overkill checkpoint list]], [[cli:overkill checkpoint restore]] and [[cli:overkill checkpoint prune]] ([[file:cmd/overkill/checkpoint_cmd.go#L23-L30]]);
- the desktop Checkpoints dialog ([[ui:desktop#checkpoints-dialog]]). [[js:desktop/src/renderer.js#loadCheckpoints]] lists the chat's checkpoints and asks for a second click before restoring ([[file:desktop/src/renderer.js#L839-L859]]). The main process does not call an RPC: it runs the `overkill checkpoint` CLI and first checks that the checkpoint belongs to this chat ([[js:desktop/src/chat-controls.cjs#createChatCalls.restoreCheckpoint]], [[file:desktop/src/chat-controls.cjs#L66-L72]], [[file:desktop/src/chat-controls.cjs#L172-L200]]);
- chat gateways: [[slash:gateway:/snapshot]], [[slash:gateway:/rollback]] and [[slash:gateway:/snapshots]] go to the dispatcher's [[go:internal/gateway.CheckpointBackend]] ([[file:internal/gateway/checkpoints.go#L5-L16]]). [[go:cmd/overkill.wireGatewayRecovery]] fills it with [[go:cmd/overkill.gatewayCheckpoints]], which uses the same checkpoint folder, keeps 20 snapshots per chat rather than 5, and rolls back to the Nth newest snapshot ([[file:cmd/overkill/gateway_recovery.go#L20-L60]], [[file:cmd/overkill/gateway_recovery.go#L145-L160]]).

## Sync

[[go:internal/sync.NewBackend]] picks a [[go:internal/sync.Backend]] from [[cfg:sync.backend]]: `file`, `s3`, `git`, or none when empty ([[file:internal/sync/backend.go#L50-L65]]). [[go:internal/sync.Manager.PushOne]] loads a session, gzips it with [[go:internal/sync.EncodeSession]] and uploads it with a small [[go:internal/sync.SessionMeta]] record ([[file:internal/sync/manager.go#L104-L131]]). [[go:internal/sync.Manager.PullOne]] creates the session locally when it is missing; otherwise [[go:internal/sync.Manager.Resolve]] does nothing when both sides have the same content, and otherwise keeps the newer `UpdatedAt` and stores the other side as a separate session titled "[conflict] ..." ([[file:internal/sync/manager.go#L151-L227]]).

With [[cfg:sync.auto_push]], [[go:internal/sync.AutoPushIfEnabled]] queues a push after every saved turn on one background worker per manager, with a timeout from [[cfg:sync.push_timeout_sec]] or 30 seconds ([[file:internal/sync/autopush.go#L15-L58]]). The API calls it from [[go:internal/api.Server.maybeAutoPush]] and keeps the last error per session ([[file:internal/api/server.go#L1167-L1176]]). Manual control is [[cli:overkill sync push]], [[cli:overkill sync pull]], [[cli:overkill sync status]] and [[cli:overkill sync setup]]. The sync feature's home page is [[page:cli-daemon]] ([[feature:session-sync]]).

## Sharing

[[cli:overkill share]] loads a session from PostgreSQL, renders it with [[go:internal/share.Render]], and uploads it with the uploader [[go:internal/share.NewUploader]] picks from [[cfg:share.backend]] (a GitHub gist or transfer.sh), then prints the URL ([[file:cmd/overkill/share_cmd.go#L18-L63]]). The desktop share form in the "Backup & services" tab ([[file:desktop/src/team.js#L3666-L3670]]) runs that same command through the main process with a two minute timeout ([[file:desktop/src/team-extras.cjs#L430-L432]]). This is [[feature:session-share]].

## Known gaps

- The chat-routing methods [[go:internal/session.PostgresStore.Bind]], [[go:internal/session.PostgresStore.Resolve]] and [[go:internal/session.PostgresStore.Follow]] are unreferenced.
- [[go:internal/sync.SetPushTimeout]] has no caller; the per-config timeout is used instead.
