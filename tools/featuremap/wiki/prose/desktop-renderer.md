The desktop app's renderer is one HTML page, [[file:desktop/src/index.html]], with plain browser scripts and no framework or build step. It shows two views in the same window: the **Overkill chat**, driven by renderer.js and talking to the Go backend, and the **team view**, driven by team.js, which runs Claude Code and Codex sessions (one isolated CLI profile per account) through the main process's agent hub ([[file:desktop/src/agent-hub.cjs#L1-L6]]). The main process, preload and backend client are on [[page:desktop-main]]; this page covers what runs in the page.

## Loading and security

The page's Content-Security-Policy allows scripts and styles only from the app itself, no network connections, images only as data URIs, and frames only from the extension scheme ([[file:desktop/src/index.html#L6]]). Scripts load deferred in a fixed order: small modules first, then chat-tools.js, the harness, renderer.js, markdown.js, the code search panel, team.js and the git graph ([[file:desktop/src/index.html#L9-L23]]). Most modules attach a `create` function to a global, and renderer.js or team.js wires them together.

The main process cancels requests for any file that is not on its bundled-file list ([[file:desktop/src/main.cjs#L60]], [[file:desktop/src/main.cjs#L88-L93]]). The code search panel script is not on that list, so the page asks for it and the request is cancelled. Model and CLI text is only ever set with `textContent`; [[js:desktop/src/markdown.js#render]] builds answer markup as DOM nodes rather than parsing HTML ([[file:desktop/src/markdown.js#L1-L5]]).

The renderer reaches the main process only through frozen objects from the preload script. These are the overkill global, with sub-objects such as `hub`, `chat`, `git`, `ide`, `terminal` and `gateways`, and the overkillTeam global for the team extras. Calls are IPC invokes on `desktop:` channels, and the few event subscriptions (the chat stream, hub, browser and terminal events) listen on pushed channels ([[file:desktop/src/preload.cjs#L1-L40]], [[file:desktop/src/preload.cjs#L84-L90]], [[file:desktop/src/preload.cjs#L92-L97]]).

## The Overkill chat (renderer.js)

At start, renderer.js builds its helper views: the evolution view, the canvas panel ([[js:desktop/src/canvas-panel.js#window.createCanvasPanel]]), the clarification dialog ([[js:desktop/src/clarification.js#create]]), the flow status ([[js:desktop/src/flows.js#create]]) and the harness ([[js:desktop/src/harness.js#create]]) ([[file:desktop/src/renderer.js#L1-L17]]). It then asks for the backend state and calls [[js:desktop/src/renderer.js#initialize]] ([[file:desktop/src/renderer.js#L227-L234]]).

Sending a message:

1. Submitting [[ui:desktop#composer]] calls [[js:desktop/src/renderer.js#submitMessage]] with the composer text ([[file:desktop/src/renderer.js#L154-L158]]).
2. `submitMessage` lets the harness take `/doom`, turns `/goal` commands into goal actions or goal-tool requests ([[js:desktop/src/chat-tools.js#goalMessage]]), and otherwise sends the text with a fresh request id through [[preload:overkill.send]] ([[file:desktop/src/renderer.js#L161-L188]]).
3. In the main process, [[js:desktop/src/main.cjs#ipc:desktop:send]] validates the input, refuses a second concurrent response, and starts [[js:desktop/src/backend.cjs#Backend.startStream]], which opens the backend's stream endpoint for [[rpc:agent.send]] ([[file:desktop/src/main.cjs#L803-L812]], [[file:desktop/src/backend.cjs#L139-L150]]).
4. The send resolves only on admission. Until then the draft stays in the composer; if admission is not confirmed the draft is kept and an error is shown. The user's message appears through [[js:desktop/src/renderer.js#admitSend]] ([[file:desktop/src/renderer.js#L20-L28]]).
5. Stream events arrive on [[preload:overkill.onEvent]]: reasoning, text, tool calls (each a collapsible block with its input, later its result), status lines, then done or error, which finishes the turn and refreshes the session list ([[file:desktop/src/renderer.js#L192-L226]]).

The rest of renderer.js covers the other chat controls: session list and selection ([[js:desktop/src/renderer.js#refresh]], [[js:desktop/src/renderer.js#select]]), the autonomy mode menu [[ui:desktop#chat-mode]] (which sends `/safe`, `/yolo`, `/auto` or `/plan`, or opens a plan picker for build), model choice, context and usage readouts, goals, steering ([[js:desktop/src/renderer.js#steer]]), undo and retry ([[js:desktop/src/renderer.js#undoLast]]), fork ([[js:desktop/src/renderer.js#forkChat]]), the checkpoints dialog (see [[page:sessions-checkpoints]]), provider settings ([[js:desktop/src/renderer.js#showSettings]]), slash completion from [[js:desktop/src/chat-tools.js#slashMatches]], and a palette ([[js:desktop/src/renderer.js#openPalette]]). The slash list mirrors the agent's own commands plus `/goal` and `/doom` ([[file:desktop/src/chat-tools.js#L5-L24]]).

The agents panel ([[ui:desktop#agents-panel]]) shows coordination peers and their correspondence. The contracts, request review and usage reconciliation views come from workspace.js, which opens the contract editor on demand ([[file:desktop/src/workspace.js#L36-L44]], [[file:desktop/src/renderer.js#L402]]).

[[js:desktop/src/harness.js#create]] owns Memo's thinking line, the welcome screen, the Fun page and the Exclusives page. Its personality logic without the DOM (levels, quote timing, the fallback exclusives list) is in harness-core.js ([[file:desktop/src/harness-core.js#L1-L4]], [[file:desktop/src/harness-core.js#L68]]). The Exclusives page asks the backend which website exclusives are on in this process; see [[page:website-claims]].

## The team view (team.js)

team.js is one closure over the preload's `hub` object ([[file:desktop/src/team.js#L1-L5]]); its accounts are Claude Code or Codex ([[file:desktop/src/team.js#L37]]). [[js:desktop/src/team.js#openView]] hides the chat and shows [[ui:desktop#team-view]], and the choice is remembered for the next launch ([[file:desktop/src/team.js#L58-L76]]). [[js:desktop/src/team.js#refreshAll]] loads roles, the workspace, accounts, live sessions and team strips ([[file:desktop/src/team.js#L89-L101]]).

Sessions:

- [[js:desktop/src/team.js#startSession]] asks the hub to start an agent, optionally in a git worktree ([[file:desktop/src/team.js#L536-L547]]).
- [[js:desktop/src/team.js#ensureSession]] builds a panel per session with [[js:desktop/src/team.js#buildPanel]] and loads its options and loop state.
- Everything after that is event-driven. One hub listener routes logins, new sessions, session events, notices, schedules and focus requests ([[file:desktop/src/team.js#L1493-L1500]]). [[js:desktop/src/team.js#onSessionEvent]] renders messages, attached files, tool calls and approvals into the panel ([[file:desktop/src/team.js#L1321-L1330]]).

The file is split into marked sections, one per feature. Each section uses its own preload sub-object and the shared `el` helper, which sets text only through `textContent`. Examples are accounts and sign-in, model, effort and mode, slash commands, changed files with undo and "Review in editor", the loop and judged goal mode, questions and plan review, session limits, best-of-N, ask-and-compare, hand-off, saved prompts, the command palette ([[js:desktop/src/team.js#openPalette]]), find in transcript, source control ([[js:desktop/src/team.js#refreshGit]]), schedules, the memory panel ([[js:desktop/src/team.js#showMemoryTab]]), automation, extensions and health ([[js:desktop/src/team.js#showExtTab]]), phone remote, voice, gateways, worktrees, MCP servers, the terminal drawer and the browser. Most of the 30 features on this page are one of these sections, and their chains end at the controls those sections create.

## Known gaps

- [[feature:unified-diff-command]] contradicts its claim: there is no diff slash command. The nearest code is the per-file diff in the source control section ([[file:desktop/src/team.js#L2963]]).
- [[feature:session-fork]] always forks at the end of the conversation; nothing lets you pick an earlier message.
- [[feature:phone-remote-push]] shows pairing links with a copy button, not a QR code. The only QR code in the app is for WhatsApp gateway pairing ([[file:desktop/src/team.js#L3999-L4003]]).
- The code search palette entry calls an optional global that never exists, because the panel script is blocked; see [[page:code-intelligence]] ([[file:desktop/src/team.js#L2755]]).
- [[feature:windows-acceptance-runner]] has its home here but is a CI helper in the scripts folder, not part of the renderer, so it has no UI by design.
- Many dead-code candidates are false positives of dynamic dispatch. Palette actions are run by index. The extension panel API is reached from a sandboxed frame over postMessage. Some harness-core helpers are only called through the exported object, and [[js:desktop/src/contract-editor.js#create]] is reached through a global from workspace.js.
