This page covers how a conversation is kept: the session record and its PostgreSQL store, the file checkpoints taken before risky tool calls, syncing sessions to another machine, and sharing a session as a web page.

## Sessions

A [[go:internal/session.Session]] holds the id, title, workspace folder, model, provider, token and cost totals, status and the full message list, plus `ParentID`, `Children` and `BranchedAtTurn` for sessions that were forked from another ([[file:internal/session/session.go#L13-L41]]). [[go:internal/session.NewSession]] gives it a random UUID and the status `active`.

Storage goes through the [[go:internal/session.Store]] interface (create, load, save, delete, list, close) with two optional capabilities: [[go:internal/session.Brancher]] for forks and [[go:internal/session.HistoryReader]] for reading committed messages during a running turn ([[file:internal/session/store.go#L10-L43]]). The only implementation is [[go:internal/session.PostgresStore]], built by [[go:internal/session.NewPostgresStore]], which runs its own migration on open ([[file:internal/session/postgres.go#L35-L68]]).

### Saving a turn

The API server and the CLI REPL save each turn through one function, [[go:internal/api.PersistAgentSession]]; the gateway fork path uses it too. It loads the stored record, copies in the agent's current model and history, sets the turn count to the number of messages, fills an empty title from the first user message, and saves ([[file:internal/api/persistence.go#L11-L40]]). The API server calls it from [[go:internal/api.Server.saveSessionState]] ([[file:internal/api/server.go#L1049-L1053]]); the CLI REPL calls it after each turn with a 5 second deadline and then queues a sync push ([[file:cmd/overkill/run.go#L720-L731]]).

Titles come from [[go:internal/session.Session.AutoTitle]]: the first user message, trimmed to 72 runes and 75 bytes, cut at a word boundary when one exists past character 40, with an ellipsis ([[file:internal/session/session.go#L55-L87]]). No model is involved.

### Forks

The [[rpc:agent.fork]] handler, [[go:internal/api.Server.handleAgentFork]], checks that the store is a `Brancher` and calls [[go:internal/session.PostgresStore.Branch]] at the parent's current turn count ([[file:internal/api/handlers.go#L303-L331]]). Gateways get the same through [[go:cmd/overkill.gatewayForker]] when a database is available ([[file:cmd/overkill/gateway_recovery.go#L114-L143]]). The full fork feature is documented on [[page:desktop-renderer]] ([[feature:session-fork]]).

From the command line, [[cli:overkill session list]], [[cli:overkill session show]] and [[cli:overkill session delete]] work on the same store ([[file:cmd/overkill/session_cmd.go#L15-L40]]).

## File checkpoints

Checkpoints are plain file copies, not git commits. [[go:internal/checkpoint.Manager]] owns a root folder (the runtime uses the `checkpoints` folder in the Overkill home) and keeps a bounded number of checkpoints per session ([[file:internal/checkpoint/checkpoint.go#L56-L107]]). Each checkpoint is a folder holding a [[go:internal/checkpoint.Manifest]] and one file per captured entry, named by its SHA-256. An entry records whether the file existed, so a restore can delete files that were created afterwards ([[file:internal/checkpoint/checkpoint.go#L35-L54]]).

### Taking one automatically

1. When a session is bound, [[go:cmd/overkill.runtimeServices.bindSession]] creates a session-scoped manager with [[go:internal/checkpoint.NewSessionManager]], keeping 5 per session and limited to the workspace ([[file:cmd/overkill/runtime_setup.go#L318-L321]]), and wraps it in [[go:cmd/overkill.checkpointSnapshotterAdapter]] on the session runtime ([[file:cmd/overkill/runtime_setup.go#L363]]).
2. Both the API ([[file:internal/api/handlers.go#L1426]]) and the CLI ([[file:cmd/overkill/run.go#L294]]) install it with [[go:internal/agent.Agent.SetCheckpointSnapshotter]].
3. Before each tool call, the ReAct loop and the streaming loop call [[go:internal/agent.Agent.preToolCheckpoint]] ([[file:internal/agent/react.go#L174-L190]], [[file:internal/agent/stream.go#L671-L685]]). It does nothing in reader privilege mode. [[go:internal/agent.destructivePaths]] decides what to capture: the paths named by file-writing tools, or an empty list (meaning the whole workspace) for any shell call, any git call, or a write tool with no recognisable path. Read-only actions of the `fs` tool return nothing ([[file:internal/agent/checkpoint_guard.go#L103-L176]]).
4. [[go:internal/checkpoint.Manager.snapshotLocked]] resolves an empty list through [[go:internal/checkpoint.Manager.workspacePaths]], which asks `git ls-files` for tracked and untracked non-ignored files and, when that fails, walks the whole folder tree instead, skipping the git folder ([[file:internal/checkpoint/checkpoint.go#L298-L344]]). It refuses more than 4096 files and publishes the manifest only after every byte is captured; a partial snapshot is deleted ([[file:internal/checkpoint/checkpoint.go#L133-L170]], [[file:internal/checkpoint/checkpoint.go#L301-L312]]). Files over 1 MiB fail the snapshot.
5. On success the agent emits [[event:checkpoint_created]] with a receipt naming the scope ([[file:internal/agent/checkpoint_guard.go#L89-L96]]), and the adapter explains what that scope protects ([[file:cmd/overkill/checkpoint_adapter.go#L19-L37]]). On failure the tool is **not run**: the loop records "required checkpoint failed" as the tool result and emits [[event:checkpoint_failed]].

Old checkpoints are dropped by [[go:internal/checkpoint.Manager.pruneSessionLocked]] once a session has more than its limit ([[file:internal/checkpoint/checkpoint.go#L584-L596]]).

### Restoring

[[go:internal/checkpoint.Manager.Restore]] loads a manifest, refuses one that belongs to another session, and writes every entry back, deleting files that did not exist at snapshot time ([[file:internal/checkpoint/checkpoint.go#L349-L365]]). Before writing, it takes a "before restore" checkpoint of the files it is about to change, and keeps it even if the restore fails part way ([[file:internal/checkpoint/checkpoint.go#L435-L440]]). The surfaces are:

- the CLI: [[cli:overkill checkpoint list]], [[cli:overkill checkpoint restore]] and [[cli:overkill checkpoint prune]] ([[file:cmd/overkill/checkpoint_cmd.go#L23-L30]]);
- the desktop Checkpoints dialog ([[ui:desktop#checkpoints-dialog]]). [[js:desktop/src/renderer.js#loadCheckpoints]] lists the chat's checkpoints and asks for a second click before restoring ([[file:desktop/src/renderer.js#L720-L740]]). The main process does not call an RPC: it runs the `overkill checkpoint` CLI and first checks that the checkpoint belongs to this chat ([[js:desktop/src/chat-controls.cjs#createChatCalls.restoreCheckpoint]], [[file:desktop/src/chat-controls.cjs#L51-L57]], [[file:desktop/src/chat-controls.cjs#L116-L124]]);
- chat gateways: [[slash:gateway:/snapshot]], [[slash:gateway:/rollback]] and [[slash:gateway:/snapshots]] go to the dispatcher's [[go:internal/gateway.CheckpointBackend]] ([[file:internal/gateway/checkpoints.go#L5-L16]]). [[go:cmd/overkill.wireGatewayRecovery]] fills it with [[go:cmd/overkill.gatewayCheckpoints]], which uses the same checkpoint folder, keeps 20 snapshots per chat rather than 5, and rolls back to the Nth newest snapshot ([[file:cmd/overkill/gateway_recovery.go#L20-L60]], [[file:cmd/overkill/gateway_recovery.go#L145-L160]]).

## Sync

[[go:internal/sync.NewBackend]] picks a [[go:internal/sync.Backend]] from [[cfg:sync.backend]]: `file`, `s3`, `git`, or none when empty ([[file:internal/sync/backend.go#L50-L65]]). [[go:internal/sync.Manager.PushOne]] loads a session, gzips it with [[go:internal/sync.EncodeSession]] and uploads it with a small [[go:internal/sync.SessionMeta]] record ([[file:internal/sync/manager.go#L104-L131]]). [[go:internal/sync.Manager.PullOne]] creates the session locally when it is missing; otherwise [[go:internal/sync.Manager.Resolve]] does nothing when both sides have the same content, and otherwise keeps the newer `UpdatedAt` and stores the other side as a separate session titled "[conflict] ..." ([[file:internal/sync/manager.go#L151-L227]]).

With [[cfg:sync.auto_push]], [[go:internal/sync.AutoPushIfEnabled]] queues a push after every saved turn on one background worker per manager, with a timeout from [[cfg:sync.push_timeout_sec]] or 30 seconds ([[file:internal/sync/autopush.go#L15-L58]]). The API calls it from [[go:internal/api.Server.maybeAutoPush]] and keeps the last error per session ([[file:internal/api/server.go#L1091-L1100]]). Manual control is [[cli:overkill sync push]], [[cli:overkill sync pull]], [[cli:overkill sync status]] and [[cli:overkill sync setup]]. The sync feature's home page is [[page:cli-daemon]] ([[feature:session-sync]]).

## Sharing

[[cli:overkill share]] loads a session from PostgreSQL, renders it with [[go:internal/share.Render]], and uploads it with the uploader [[go:internal/share.NewUploader]] picks from [[cfg:share.backend]] (a GitHub gist or transfer.sh), then prints the URL ([[file:cmd/overkill/share_cmd.go#L18-L63]]). The desktop share form in the "Backup & services" tab ([[file:desktop/src/team.js#L3588-L3592]]) runs that same command through the main process with a two minute timeout ([[file:desktop/src/team-extras.cjs#L364-L366]]). This is [[feature:session-share]].

## Known gaps

- [[feature:git-snapshots-rollback]]: the git-based [[go:internal/agent.CheckpointManager]] commits with `git add -A` ([[file:internal/agent/checkpoint.go#L44-L60]]), but nothing calls [[go:internal/agent.NewCheckpointManager]] or [[go:internal/agent.Agent.SetCheckpointManager]]. [[go:internal/agent.Agent.Snapshot]] and [[go:internal/agent.Agent.Rollback]] therefore always return "checkpoint manager not configured" ([[file:internal/agent/agent.go#L2134-L2158]]). The working rollback is the file checkpoint path above, by index rather than by commit hash.
- [[feature:session-titles]]: [[go:internal/agent.Agent.GenerateTitle]] has no caller, although the comment on `saveSessionState` still says it is used. [[cfg:session.auto_title]] is returned and updated by the config RPCs ([[file:internal/api/handlers.go#L382-L384]], [[file:internal/api/handlers.go#L494-L498]]) but does not change how titles are made.
- [[feature:draft-stash]]: [[go:internal/session.StashStore]] stores drafts in a JSON file ([[file:internal/session/stash.go#L29-L60]]), but [[go:internal/session.NewStashStore]] and [[go:internal/session.DefaultStashPath]] have no callers and no command exposes it.
- [[cfg:session.max_sessions]] is declared but never read; [[go:internal/session.EnforceMax]] has no production caller. The chat-routing methods [[go:internal/session.PostgresStore.Bind]], [[go:internal/session.PostgresStore.Resolve]] and [[go:internal/session.PostgresStore.Follow]] are also unreferenced.
- [[go:internal/sync.SetPushTimeout]] has no caller; the per-config timeout is used instead.
