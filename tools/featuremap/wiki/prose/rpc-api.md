[[go:internal/api.Server]] is the local backend that every Overkill frontend talks to. The desktop's Go backend (the desktop-server command), the tui command and [[cli:overkill acp serve]] each start one inside their own process. It exposes JSON-RPC 2.0 on one HTTP endpoint, plus server-sent-event streams for chat turns. Chat agents are created lazily per session and cached until the session is deleted or its coordination binding changes ([[file:internal/api/runtime.go#L114-L119]], [[file:internal/api/server.go#L1077-L1090]]).

## Who starts it

- **Desktop.** The desktop's backend child process is the desktop-server command. It builds the runtime services, binds the API to 127.0.0.1 on a random port, and installs the exclusives host ([[file:cmd/overkill/desktop_cmd.go#L136-L144]]). [[go:cmd/overkill.serveDesktopAPI]] waits until the listener is live. It then writes one JSON line with the address and the bearer token to the parent's stdout pipe, so the credential never touches disk ([[file:cmd/overkill/desktop_cmd.go#L155-L175]]).
- **Terminal UI.** The tui command builds the same services ([[file:cmd/overkill/tui.go#L70-L77]]). [[go:cmd/overkill.launchFrontend]] starts the server, waits up to 10 seconds for it to be ready, then runs the Node frontend with `OVERKILL_API_URL`, `OVERKILL_API_PORT` and `OVERKILL_API_TOKEN` in its environment. When either side exits, the other is stopped ([[file:cmd/overkill/tui_launch.go#L140-L193]]). [[go:cmd/overkill.resolveFrontend]] finds the built frontend.
- **Other hosts.** The serve command, the daemon (for durable resumes) and the ACP serve command also construct one ([[file:cmd/overkill/serve_cmd.go#L70]], [[file:cmd/overkill/daemon.go#L164]], [[file:cmd/overkill/acp_cmd.go#L75]]).

## Construction and transport

[[go:internal/api.NewServer]] takes its token from `OVERKILL_API_TOKEN`, or generates 32 random bytes. It also registers the TTS tool and the MCP manager when they are configured ([[file:internal/api/server.go#L290-L318]]). [[go:internal/api.Server.Start]] mounts six routes: /rpc, /sse, /stream, /health, /api/goal and /api/plan. It also mounts the DOOM shadow assets, listens on the configured address (default localhost on a random port), starts background work (coordination dispatch, flow resumes, MCP) and the bridge gateway when it is enabled, and serves until the context ends ([[file:internal/api/server.go#L384-L469]]).

Every route goes through the same chain in [[go:internal/api.Server.withMiddleware]]: CORS, then bearer auth, then panic recovery, then a request log ([[file:internal/api/server.go#L1183-L1185]]).

- [[go:internal/api.withAPIAuth]] compares the bearer token in constant time and rejects an empty server token ([[file:internal/api/middleware.go#L112-L122]]).
- [[go:internal/api.withCORS]] allows any origin unless `OVERKILL_API_CORS_ORIGINS` lists the allowed ones ([[file:internal/api/middleware.go#L80-L109]]).

## RPC dispatch

[[go:internal/api.Server.handleRPC]] accepts only POST and caps the body at 1 MiB. It rejects a request whose jsonrpc field is not "2.0", then switches on the method name ([[file:internal/api/server.go#L477-L693]]). Families of methods go to one handler each: coordination, canvas, evolution, features, extensions, the fun and exclusives methods, orchestration ([[rpc:orchestration.status]], [[rpc:lats.start]], [[rpc:contract.run]] and their cancels), the draft stash, git snapshots ([[rpc:snapshots.list]] and the rest) and plugins ([[rpc:plugins.status]]). The rest go to one handler per method. An unknown name returns MethodNotFound. The featuremap counts this function as a dispatcher, so chains go from each rpc node straight to its handler.

[[rpc:agent.send]] runs a whole turn synchronously in [[go:internal/api.Server.handleAgentSend]]. It creates a session when none is given, admits the operation and binds a cancellation, gets or builds the session agent, and runs it with a 5-minute timeout. It saves the session afterwards ([[file:internal/api/handlers.go#L44-L85]]).

Admission is one operation per session. [[go:internal/api.Server.beginSessionOperation]] marks the session busy in memory. When a durable flow queue exists, it also takes a database lock, so a second process cannot run the same session ([[file:internal/api/session_admission.go#L12-L54]]).

## Streaming

[[go:internal/api.Server.handleSSE]] (GET /sse with session and message) admits the session, streams [[go:internal/agent.Agent.Stream]] events, drains the channel when the client disconnects, then persists the session, folds credit assignment and runs an optional auto-push ([[file:internal/api/server.go#L695-L764]]). [[go:internal/api.Server.handleStream]] is the same idea at /stream. It also accepts the terminal client's JSON-RPC-style query, and creates a session in the working folder when none is named ([[file:internal/api/server.go#L770-L862]]). [[go:internal/api.streamEventType]] maps agent events to wire names: text, tool_call, done, error, status, reasoning and advisory ([[file:internal/api/server.go#L946-L969]]). Advisories are agent bus events a client can show while a turn runs, each with a short description. Four kinds keep their own event name: red_team_recommended, reflexion, speculation_ready and self_evaluation ([[go:internal/api.streamedAdvisoryKinds]]). The rest go out as advisory with the kind in the data ([[file:internal/api/stream_advisories.go#L11-L23]]).

## Questions and approvals

The agent asks the user through [[go:internal/agent.Agent.AskQuestion]], which answers "cancel" when no callback is installed ([[file:internal/agent/question.go#L28-L44]]). The API installs two callbacks per session ([[file:internal/api/clarification.go#L18-L63]]):

- [[go:internal/api.Server.wireQuestionFunc]] routes questions to [[go:internal/api.Server.askQuestion]].
- [[go:internal/api.Server.wireApprovalFunc]] turns tool approvals into questions with three choices: allow once, allow for the rest of the chat, or deny. At the default autonomy level a tool runs without asking, unless the safety profile requires a decision. An unanswered approval is refused after 30 minutes.

[[go:internal/api.Server.askQuestion]] keeps at most one pending question per session, with a fresh question id ([[file:internal/api/clarification.go#L65-L116]]). Clients poll [[rpc:clarify.poll]] and reply with [[rpc:agent.answer]]. [[go:internal/api.Server.handleAgentAnswer]] rejects a stale question id, a choice out of range, or a cancel that also carries an answer ([[file:internal/api/clarification.go#L156-L210]]). The desktop main process exposes the two methods as IPC channels, and the answer channel requires work admission ([[file:desktop/src/main.cjs#L833-L834]]). The terminal UI polls through its use-clarify-poll hook. See [[feature:clarifying-questions]].

## Desktop chat controls

[[js:desktop/src/chat-controls.cjs#createChatCalls]] is the desktop main process's fixed set of chat calls. It validates every input, so the renderer never picks an RPC method or raw parameters ([[file:desktop/src/chat-controls.cjs#L1-L4]]). Examples are mode.get, [[rpc:config.get]], thinking, model selection, steering, undo, fork, goals and checkpoints. Checkpoints go through the overkill checkpoint command, not RPC. A method an older backend lacks is reported as needing a newer backend instead of failing ([[file:desktop/src/chat-controls.cjs#L22]]).

## Exclusives and fun

[[rpc:exclusives.status]] returns the rows of the website's exclusives page, then the Session Tools switches. Each row is judged against the live server by a check function as on, off, unavailable or unwired, and unwired is the default ([[file:internal/api/exclusives.go#L15-L21]], [[file:internal/api/exclusives.go#L62-L141]]). Host-only rows take the state the host reports. [[go:cmd/overkill.desktopExclusivesHost]] supplies the host-only parts for desktop-server. [[go:cmd/overkill.startDesktopImpossibleProbe]] runs the ImpossibleBench probes on a 15-minute ticker while their flag is on. See [[feature:desktop-exclusives-view]] and [[feature:impossiblebench-probe]].

## Known gaps

- **The stream routes bypass the CORS list.** [[go:internal/api.Server.handleSSE]] and [[go:internal/api.Server.handleStream]] always set the allow-origin header to the wildcard, which ignores `OVERKILL_API_CORS_ORIGINS` for those routes ([[file:internal/api/server.go#L733-L736]], [[file:internal/api/server.go#L837]]). The bearer token still guards it.
- **Health needs the token.** /health goes through the same auth middleware, so an unauthenticated liveness probe gets 401. The richer [[rpc:health.check]] (version, uptime, provider) is an RPC and needs it too ([[go:internal/api.Server.handleHealthCheck]]).
- **Dead ask bridge.** [[go:internal/api.Server.SetAskBridge]] and [[go:internal/api.Server.AskUser]] have no caller.
- **Beats split by entry point.** The CLI's [[go:cmd/overkill.beatRecorderAdapter]] is installed only by [[go:cmd/overkill.runAgent]] ([[file:cmd/overkill/run.go#L332]]). API sessions get the fun runtime's recorder through [[go:internal/api.Server.attachExclusives]] instead. See [[feature:beat-recorder]].
- **Packaging.** [[feature:terminal-ui-packaging]] is `??`. The tui command needs a built frontend. The Docker image includes one, but the install scripts and release script ship only the binary.
