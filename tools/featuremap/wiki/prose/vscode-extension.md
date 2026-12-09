The VS Code extension connects an editor (VS Code or a fork such as Cursor or Windsurf) to a running Overkill desktop app. It is plain JavaScript with no build step and no dependencies ([[file:ide/vscode/extension.js#L1-L14]]). The editor shares what you are looking at (selection, open files, problems); the desktop can open files in the editor and show proposed changes as diffs there. The extension never talks to the Go backend: its only peer is the desktop's main process.

No catalogued feature has its home here, which is why the generated sections below list no features. The desktop side is on [[page:desktop-main]], and the line blame and history code that ships in the same extension is on [[page:git-features]].

## Activation

The manifest activates on startup and points at the extension entry file ([[file:ide/vscode/package.json#L15-L24]]). [[js:ide/vscode/extension.js#activate]] creates one [[js:ide/vscode/extension.js#OverkillClient]], starts it, and registers the git blame features from the same folder ([[file:ide/vscode/extension.js#L386-L400]]). [[js:ide/vscode/extension.js#deactivate]] disposes the client.

[[js:ide/vscode/extension.js#OverkillClient.start]] ([[file:ide/vscode/extension.js#L87-L121]]):

- creates a status bar item whose click runs the connect command;
- registers a content provider for the virtual `overkill-diff` scheme, which serves the "original" and "proposed" sides of a diff from memory;
- registers three commands, [[ui:ide#command:overkill.sendSelection]], [[ui:ide#command:overkill.askAboutFile]] and [[ui:ide#command:overkill.connect]] (also listed in the manifest and on the editor context menu, [[file:ide/vscode/package.json#L26-L45]]);
- subscribes to selection, active editor, visible editor, tab, window focus, diagnostics, workspace folder and configuration changes. Selection, editor, tab and diagnostics changes are debounced with [[js:ide/vscode/extension.js#OverkillClient.later]]: 300 ms for the selection, 500 ms for open files and diagnostics. Focus and folder changes are sent at once, and a configuration change reconnects;
- watches the lock folder and connects.

## Finding the desktop

The desktop writes a lock file named after its process id into a lock folder, holding its loopback port, a random token, its pid and its workspace folders ([[file:desktop/src/ide-bridge.cjs#L1-L6]], written by [[js:desktop/src/ide-bridge.cjs#IdeBridge.writeLock]]). The extension finds the folder with [[js:ide/vscode/extension.js#OverkillClient.lockDir]]: the `OVERKILL_IDE_LOCK_DIR` environment variable, then the extension's lock folder setting ([[file:ide/vscode/package.json#L114-L121]]), then a fixed ide folder under .overkill in the user's home directory ([[file:ide/vscode/extension.js#L81-L84]]). The desktop writes to the same fixed folder unless that environment variable is set ([[file:desktop/src/ide-bridge.cjs#L67]], [[file:desktop/src/main.cjs#L572]]), so neither side follows a custom Overkill home.

[[js:ide/vscode/extension.js#findLock]] reads every lock file there whose name is a number, skips files with a bad port or token and files whose pid is no longer alive ([[js:ide/vscode/extension.js#pidAlive]]), and prefers a desktop that has one of this window's folders open, then the newest file ([[file:ide/vscode/extension.js#L43-L60]]). Folder comparison is case-insensitive on Windows and treats a parent and its subfolder as related ([[js:ide/vscode/extension.js#related]]).

## Connecting

[[js:ide/vscode/extension.js#OverkillClient.connect]] opens `ws://127.0.0.1:<port>/` and offers two subprotocols: the protocol name `overkill-ide.v1` and `overkill-token.` followed by the token. That is how it authenticates, because the standard WebSocket API cannot set headers ([[file:ide/vscode/extension.js#L153-L185]]). The desktop compares the token in constant time and only accepts loopback connections ([[file:desktop/src/ide-bridge.cjs#L18-L27]]).

The extension uses the WebSocket class built into the extension host when there is one. Otherwise, or when `OVERKILL_IDE_FORCE_MINI_WS` is set, it uses [[js:ide/vscode/ws-client.js#MiniWebSocket]], a small RFC 6455 client for extension hosts older than Node 22 ([[file:ide/vscode/ws-client.js#L1-L11]]). That client:

- does the HTTP upgrade itself and checks `Sec-WebSocket-Accept` and the chosen subprotocol ([[file:ide/vscode/ws-client.js#L26-L66]]);
- maps a 401 handshake refusal to close code 4001 ([[file:ide/vscode/ws-client.js#L43]]);
- masks outgoing frames ([[file:ide/vscode/ws-client.js#L13-L24]]);
- answers pings, reassembles fragmented text frames, closes the socket on a frame that declares more than 256 MB, and closes on any unexpected frame ([[js:ide/vscode/ws-client.js#MiniWebSocket.parse]], [[file:ide/vscode/ws-client.js#L74-L103]]).

When the socket opens, the client sends `hello` with the editor name, version and workspace folders, then the current selection, the open files and all diagnostics. When it closes, unanswered diffs are dropped and [[js:ide/vscode/extension.js#OverkillClient.scheduleRetry]] retries with a delay that doubles from 1 second up to 15 seconds ([[file:ide/vscode/extension.js#L187-L193]]). A change in the watched lock folder triggers a connect after 200 ms instead of waiting for the retry timer ([[js:ide/vscode/extension.js#OverkillClient.watch]]). Changing any `overkill` setting reconnects.

## Messages

One JSON object per text frame. The full protocol is documented at the top of the desktop bridge ([[file:desktop/src/ide-bridge.cjs#L29-L43]]).

Editor to desktop:

- `selection`: file, 0-based range, text capped at 64K characters with a `truncated` flag, and language ([[js:ide/vscode/extension.js#OverkillClient.selectionPayload]]).
- `openFiles`: every file tab (or the visible editors when tab groups are unavailable) plus the active file ([[js:ide/vscode/extension.js#OverkillClient.sendOpenFiles]]).
- `diagnostics`: per file, at most 500 items and 200 files, messages cut to 2000 characters ([[file:ide/vscode/extension.js#L238-L255]]).
- `focus` when the window gains focus; `hello` again when workspace folders change.
- `ask`: sent by the two commands. "Send selection" sends the selection, then an `ask` of kind `selection` ([[js:ide/vscode/extension.js#OverkillClient.sendSelectionCommand]]). "Ask about this file" prompts for a question and sends kind `file` ([[js:ide/vscode/extension.js#OverkillClient.askAboutFile]]). Both warn and offer to connect when the desktop is not connected.
- `diffResult`: the answer to a diff.

Desktop to editor, handled in [[js:ide/vscode/extension.js#OverkillClient.onMessage]] ([[file:ide/vscode/extension.js#L257-L267]]):

- `openFile` opens a file, optionally at a 1-based line ([[js:ide/vscode/extension.js#OverkillClient.openFile]]).
- `showDiff` keeps the original (when sent) under a read-only virtual URI and puts the proposed text in a small writable in-memory file system ([[js:ide/vscode/extension.js#proposedFileSystem]]), opens the editor's diff view, and asks Accept or Reject in a notification. The proposed side can be edited in the diff view. Accept sends back the proposed side as it is in the editor, unsaved edits included ([[js:ide/vscode/extension.js#OverkillClient.proposedText]]); Reject sends `accepted: false`. Either way an edited side is saved to memory and the diff tabs close, so no save prompt appears ([[js:ide/vscode/extension.js#OverkillClient.showDiff]], [[file:ide/vscode/extension.js#L318-L345]], [[file:ide/vscode/extension.js#L376-L382]]).
- `closeDiffs` marks the given diffs (or all of them) answered and closes their tabs ([[js:ide/vscode/extension.js#OverkillClient.closeDiffs]]).

## How the desktop uses it

The desktop main process creates the bridge at startup, keeps its folder list in step with the open sessions, and forwards `connected`, `disconnected` and `ask` events to the renderer ([[file:desktop/src/main.cjs#L569-L575]]). It exposes five calls to the renderer as [[ipc:desktop:ide:clients]], [[ipc:desktop:ide:context]], [[ipc:desktop:ide:openFile]], [[ipc:desktop:ide:review]] and [[ipc:desktop:ide:closeDiffs]] ([[file:desktop/src/main.cjs#L576-L591]]).

In the team window:

- an `ask` event fills the composer of the selected session, with an `@selection` block for a selection or "About" for a file ([[file:desktop/src/team.js#L2019-L2035]]);
- [[js:desktop/src/team.js#insertIdeSelection]] inserts the latest editor selection, if it is under 10 minutes old, into the composer ([[file:desktop/src/team.js#L2009-L2018]]);
- each file a turn changed gets "Review in editor", which sends the file's before and after to the editor's diff view through [[js:desktop/src/ide-bridge.cjs#IdeBridge.showDiff]]. Accept keeps the change; Reject (or dismissing the notification) undoes the file ([[file:desktop/src/team.js#L1150-L1159]], [[file:desktop/src/main.cjs#L582-L588]]). When the text the editor returns differs from the file, the main process writes it and the team window says the change was kept with your edits from the editor ([[file:ide/vscode/extension.js#L342]], [[file:desktop/src/team.js#L1155]]). The desktop gives up on an unanswered diff after 30 minutes and closes it ([[file:desktop/src/ide-bridge.cjs#L59]], [[file:desktop/src/ide-bridge.cjs#L460-L481]]).

## Tests and gaps

The extension's connection logic is tested from the desktop side. The tests load the extension with both the built-in WebSocket and the fallback client, and check lock selection with [[js:ide/vscode/extension.js#findLock]] ([[file:desktop/test/ide-bridge.test.cjs#L470-L500]], [[file:desktop/test/ide-bridge.test.cjs#L578-L596]]). The extension folder's own test file covers only git blame.

The generated dead-code list names [[js:ide/vscode/extension.js#activate]], [[js:ide/vscode/extension.js#deactivate]] and [[js:ide/vscode/ws-client.js#MiniWebSocket.send]]. These are reached by VS Code through the manifest and by the extension through a dynamically chosen class, which the graph cannot follow; they are not dead. The `focus` message only updates the window's last-active time, which the bridge uses to choose which editor window gets a diff or an opened file when several are connected ([[file:desktop/src/ide-bridge.cjs#L375-L376]], [[file:desktop/src/ide-bridge.cjs#L438-L448]]). Nothing in the extension reports the `welcome` or `error` messages the desktop can send: [[js:ide/vscode/extension.js#OverkillClient.onMessage]] ignores them.
