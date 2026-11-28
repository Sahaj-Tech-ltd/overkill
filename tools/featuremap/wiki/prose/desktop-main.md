The desktop app is an Electron program. Its main process lives in [[file:desktop/src/main.cjs]] and nearly fifty .cjs modules beside it. It runs two kinds of agents side by side. One is Overkill's own Go backend, started as a child process. The other is a hub of official Claude Code and Codex CLI sessions, each running under one of the signed-in accounts. The renderer reaches both only through IPC channels that the preload script exposes.

## Window and IPC boundary

[[js:desktop/src/main.cjs#makeWindow]] creates the single window with a sandboxed, context-isolated renderer and no Node access ([[file:desktop/src/main.cjs#L84-L99]]). It then locks the window down:

- new windows, in-page navigation and webviews are refused;
- every permission request is denied;
- the web request filter cancels any URL that is not one of the bundled files or the extension protocol.

Page zoom is saved to a small JSON file and applied again on load ([[file:desktop/src/main.cjs#L95]], [[file:desktop/src/main.cjs#L100-L109]]). The app holds a single-instance lock, so a second launch only focuses the existing window ([[file:desktop/src/main.cjs#L111-L112]]). Features: [[feature:desktop-window-hardening]], which shows `??` because it has no UI of its own, and [[feature:desktop-ui-zoom]].

Every channel is added with [[js:desktop/src/main.cjs#register]]. It wraps the handler and first calls [[js:desktop/src/main.cjs#trusted]], which rejects calls that do not come from the main frame of the app's own document ([[file:desktop/src/main.cjs#L62-L67]]). Channels are grouped by prefix, each from one table of calls: desktop:hub for agent sessions ([[file:desktop/src/main.cjs#L199]]), desktop:git and desktop:gitx for source control ([[file:desktop/src/main.cjs#L329-L330]]), desktop:chat for chat controls, desktop:ide, desktop:coordination, and others. [[file:desktop/src/preload.cjs]] mirrors them as two frozen objects on the window, overkill and overkillTeam ([[file:desktop/src/preload.cjs#L3]], [[file:desktop/src/preload.cjs#L96]]). An example pair is [[preload:overkill.hub.send]] and [[ipc:desktop:hub:send]].

## The Go backend

[[js:desktop/src/backend.cjs#Backend]] runs the bundled binary as [[cli:overkill desktop-server]] with a private PostgreSQL data folder ([[file:desktop/src/backend.cjs#L62-L116]]). Before it starts the binary, it writes a config file from the saved settings, plus a safety-profile file when the settings define one. The child gets only a short list of OS variables plus the provider key, so stray shell secrets do not leak in. The backend prints one JSON line with its loopback address and a token. Backend reads that line within 60 seconds, accepts only an http address on 127.0.0.1, and checks the health route. From then on [[js:desktop/src/backend.cjs#Backend.call]] sends JSON-RPC with a bearer token and redacts the key and token from anything it returns. On the Go side, the server stops when the app closes its stdin pipe ([[file:cmd/overkill/desktop_cmd.go#L51-L60]]), so it cannot outlive the app.

[[js:desktop/src/main.cjs#startBackend]] runs at startup and after a reconnect. The chat send handler for [[ipc:desktop:send]] checks the message, allows one stream at a time, and calls the backend's stream method ([[file:desktop/src/main.cjs#L803-L813]]).

**Stop all agents.** [[ipc:desktop:estop]] sets a stop latch, bumps a generation counter, stops the Go backend and confirms that the owned PostgreSQL has exited ([[file:desktop/src/main.cjs#L846-L861]], [[file:desktop/src/stop-marker.cjs#L9-L15]]). The latch is saved by [[js:desktop/src/stop-marker.cjs#StopMarker]], so it survives a restart. While it is set, [[js:desktop/src/main.cjs#requireWorkAdmission]] refuses the backend calls that would start work, such as chat send, session create and coordination writes. The stop does not reach the agent hub: Claude Code and Codex sessions keep running, and the hub calls, including session start, do not check the latch ([[file:desktop/src/main.cjs#L140-L146]]).

## The agent hub

[[js:desktop/src/agent-hub.cjs#AgentHub]] manages Claude Code and Codex accounts. Each account is an isolated CLI profile, and sign-in goes through the CLI's own login, so the module never handles credentials ([[file:desktop/src/agent-hub.cjs#L1-L7]]). [[js:desktop/src/agent-hub.cjs#AgentHub.startSession]] creates the right session class ([[file:desktop/src/agent-hub.cjs#L1236-L1241]]):

- [[js:desktop/src/agent-hub.cjs#ClaudeSession]] starts Claude Code in stream-json mode. Permission prompts go over stdio, and it adds resume, fork, MCP config, hook settings and an extra system prompt when they apply ([[file:desktop/src/agent-hub.cjs#L454-L466]]). Model, permission mode and effort changes are sent as control requests while the session runs.
- [[js:desktop/src/agent-hub.cjs#CodexSession]] speaks the Codex app-server JSON-RPC protocol.

[[js:desktop/src/agent-hub.cjs#runtimeLaunch]] can wrap either one to run over SSH or in Docker ([[feature:remote-runtimes]]). Hub events go to the renderer, and a second listener raises an OS notification when a background session finishes or needs approval ([[file:desktop/src/main.cjs#L124-L139]]). The hub also powers teams, rooms, debates, loops, fan-out, best-of-N and skills, all as entries in the hub call table. Features include [[feature:ai-accounts-team-view]], [[feature:orchestrated-teams]], [[feature:debate-mode]], [[feature:fan-out]], [[feature:best-of-n]] and [[feature:file-change-review]].

For orchestrated teams, the orchestrator CLI gets an MCP server that runs [[cli:overkill mcp-bridge]] ([[file:desktop/src/team-orchestrator.cjs#L137]]). [[go:cmd/overkill.runMCPBridge]] passes MCP lines between stdio and the app's team bridge. It accepts only a loopback URL ([[go:cmd/overkill.bridgeURLAllowed]]) and requires the token from the environment ([[file:cmd/overkill/mcp_bridge_cmd.go#L18-L53]]).

## Other main-process services

- **Phone remote.** [[js:desktop/src/remote.cjs#RemoteControl]] is a small HTTP server. A pairing token in the URL fragment is exchanged for a per-device cookie. The token is not single-use: it keeps pairing devices, and also works as a bearer token, until it is rotated ([[file:desktop/src/remote.cjs#L310-L319]]). Failed sign-ins are rate limited, cross-origin posts are refused, and the static page in [[file:desktop/src/remote-page]] runs under a strict CSP ([[file:desktop/src/remote.cjs#L1-L18]]).
- **Remote runs.** [[js:desktop/src/remote-runs.cjs#RemoteRuns]] starts detached CLI runs on SSH, Daytona or E2B and polls their output file ([[feature:remote-runs]]).
- **Automation.** [[js:desktop/src/workflows.cjs#WorkflowRunner]] runs saved JSON workflows made of prompt, fan-out, parallel, judge, shell and if steps through hub sessions ([[file:desktop/src/workflows.cjs#L23]]). [[js:desktop/src/triggers.cjs#Triggers]] starts workflows or prompts from a webhook that listens on 127.0.0.1 only. [[js:desktop/src/scheduler.cjs#Scheduler]] runs prompts on a timer while the app is open. Features: [[feature:workflows]], [[feature:webhook-triggers]] and [[feature:scheduled-prompts]].
- **IDE bridge.** [[js:desktop/src/ide-bridge.cjs#IdeBridge]] runs a loopback WebSocket server and writes a lock file with port and token that the VS Code extension finds ([[file:desktop/src/ide-bridge.cjs#L1-L5]]). See [[page:vscode-extension]] and [[feature:ide-integration]].
- **Browser pane.** [[js:desktop/src/browser-pane.cjs#BrowserPane]] is a view on its own session partition, with no preload, permissions or downloads, and only http and https pages ([[feature:browser-pane]]).
- **Extensions.** [[js:desktop/src/extensions.cjs#ExtensionHost]] loads extension folders and serves their panels through the extension protocol. Each extension's main.js runs in a forked Node process with a short list of OS variables. It runs under Node's permission flags only when the runtime supports them, and without them otherwise ([[file:desktop/src/extensions.cjs#L179]], [[file:desktop/src/extensions.cjs#L305-L311]]). That is why [[feature:desktop-extensions]] is claim "partial".
- **Machine policy.** [[js:desktop/src/policy.cjs#loadPolicy]] reads an administrator's read-only policy file. A malformed file locks the app down instead of being ignored ([[file:desktop/src/policy.cjs#L1-L8]]). The policy reaches the hub and the extension host ([[file:desktop/src/main.cjs#L630-L633]]). Feature: [[feature:machine-policy]].
- **Telemetry.** [[js:desktop/src/otel.cjs#OtelExporter]] sends spans and metrics only to an endpoint the person configures ([[feature:telemetry-export]]).

## Gaps and caveats

- [[feature:memory-import]] is claim "partial": the importer copies memory, persona, rules and skills, but no settings.
- The page's dead-code list of 114 JS symbols overstates. [[js:desktop/src/backend.cjs#Backend]] is constructed at [[file:desktop/src/main.cjs#L120]], and the session classes are constructed in startSession. Their send and interrupt methods are reached through the shared [[js:desktop/src/agent-hub.cjs#Session]] interface, which the extractor does not resolve.
