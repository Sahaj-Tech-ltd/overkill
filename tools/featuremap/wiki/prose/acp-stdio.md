## What this subsystem is

[[cli:overkill acp stdio]] runs Overkill's own agent behind Zed's Agent Client Protocol: JSON-RPC 2.0, one message per line, on the process's stdin and stdout. Editors that speak the protocol (Zed, JetBrains IDEs, T3 Code) can start it as a custom agent ([[file:docs/acp-agent.md]]). It is a different protocol from the agent-to-agent ACP that [[cli:overkill acp serve]] serves over HTTP; the two share only the name ([[file:cmd/overkill/acp_stdio_cmd.go#L45-L58]]). That one is on [[page:coordination]].

The code has two halves. [[file:internal/acp/stdio]] speaks the protocol and knows nothing about Overkill's runtime: it imports only the agent and provider types. [[go:internal/api.StdioBackend]] in [[file:internal/api/acp_stdio.go]] implements its [[go:internal/acp/stdio.Backend]] interface on top of the same API server the desktop and the TUI use.

## Starting up

[[go:cmd/overkill.claimProtocolStdio]] runs before anything else can print. It keeps the real stdin and stdout for protocol frames, points the process's stdout at stderr, gives it an empty stdin, and sends all logs to stderr, so config warnings or tool children cannot corrupt the stream ([[file:cmd/overkill/acp_stdio_cmd.go#L29-L43]]).

[[go:cmd/overkill.runACPStdio]] then picks a session store. With a reachable database it uses PostgreSQL. Without one it falls back to [[go:internal/session.FileStore]], one JSON file per session under acp-sessions in the Overkill home. It builds the normal runtime services and an [[go:internal/api.Server]], starts the server's background work, and serves the protocol through [[go:internal/acp/stdio.NewAgent]] and [[go:internal/acp/stdio.Agent.Serve]] ([[file:cmd/overkill/acp_stdio_cmd.go#L75-L138]]).

## Requests

[[go:internal/acp/stdio.Agent.HandleRequest]] answers initialize, authenticate, and the session methods new, load, resume, list, close, prompt, set_mode, set_model and set_config_option ([[file:internal/acp/stdio/agent.go#L224-L255]]). The only notification it acts on is the session cancel notification, which cancels the running turn ([[file:internal/acp/stdio/agent.go#L204-L221]]).

- **initialize** reports protocol version 1, session loading, image and embedded-context prompts, and session list, resume and close. It offers no auth methods ([[go:internal/acp/stdio.Agent.initialize]]).
- **Sessions.** The cwd the editor sends becomes the session's workspace. Loading a session replays the stored history to the editor as updates ([[go:internal/acp/stdio.replayHistory]]); resuming one does not. Client-supplied MCP servers that use stdio are started for the life of the session, and their tools join only that session's registry ([[go:internal/api.StdioBackend.AttachMCP]]).
- **Modes and models.** The editor's mode menu lists Overkill's own interactive modes (Ask, Safe, Plan, YOLO and Auto) and applies them through the API server ([[file:internal/acp/stdio/agent.go#L98-L106]], [[go:internal/api.StdioBackend.SetMode]], [[go:internal/api.StdioBackend.SetModel]]).

## A prompt turn

[[go:internal/acp/stdio.Agent.prompt]] calls [[go:internal/api.StdioBackend.StartTurn]]. That checks a provider is configured, and if not, fails with a message that names the config file and shows a provider block to add. It takes the session's operation lock, so a second turn gets a busy error, and starts [[go:internal/agent.Agent.StreamWithAttachments]] on the session's cached agent ([[file:internal/api/acp_stdio.go#L364-L422]]). Stream events become session updates: text and reasoning chunks, tool calls and their results. A slash command or a blocked prompt, which streams no tokens, is sent as one reply ([[file:internal/acp/stdio/prompt.go#L298-L305]]). When the turn ends, the session is saved the same way as a desktop turn.

Tool approvals go to the editor. [[go:internal/acp/stdio.turnState.approve]] turns each one into a permission request to the editor with four options: allow once, allow the tool for this session, reject once, and reject the tool for this session ([[file:internal/acp/stdio/prompt.go#L66-L124]]). Agent questions use the same request, with the question's choices as options. Free-text questions cannot be asked over the protocol ([[go:internal/acp/stdio.turnState.ask]]). The session's plan items and open tasks are sent as a plan update ([[go:internal/api.StdioBackend.Plan]]).

## Known gaps

- The agent does not use the editor's file-system or terminal capabilities. Tools read and write the workspace directly, as in every other Overkill session.
- Client MCP servers over HTTP or SSE are skipped with a log line; only stdio servers start.
