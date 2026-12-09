## What this subsystem is

This page groups several pieces the graph clusters together.

- **The browser UI.** `overkill web` serves a small single-page app from `internal/web` and `internal/web/static`.
- **Its stores.** The durable canvas and the managed-workflow records live with it.
- **Shell and approval code.** The PTY shell tool, the per-tool security scan, and the post-write verifier.
- **The safety hook.** [[cli:overkill hook]] lets Claude Code and Codex reuse Overkill's scanners.
- **Pairing.** The pairing endpoints and the [[cli:overkill pairing]] commands. They manage the same [[go:internal/security.PairingStore]] folder that the chat gateways check before they answer an unknown sender ([[file:cmd/overkill/web.go#L217]], [[go:cmd/overkill.wireGatewaySafety]]). [[page:gateways]] describes that check.

## Starting the web UI

[[go:cmd/overkill.runWeb]] ([[file:cmd/overkill/web.go#L47-L245]]) is self-contained. It does not use the shared session runtime that serve, desktop and the TUI build. Instead it:

1. opens the Postgres named by the config's database URL or the DATABASE_URL variable, with no local-database option, and migrates it ([[file:cmd/overkill/web.go#L53-L69]]);
2. builds one provider from the configured default and one default tool registry for the current folder;
3. builds a single [[go:internal/agent.Agent]] with the system prompt, a 30-step limit, and the command and injection scanners;
4. fetches the model catalog for the picker;
5. resolves a bearer token from `--token`, the OVERKILL_WEB_TOKEN variable or the web-token file in the Overkill home;
6. migrates the flow and canvas stores, builds a pairing store, and starts [[go:internal/web.Server]] on `--listen` (default 127.0.0.1:8420).

## Routes and authentication

[[go:internal/web.Server.Handler]] ([[file:internal/web/server.go#L88-L118]]) registers:

- the embedded SPA under [[http:ANY /static/]] and [[http:ANY /]];
- [[http:ANY /api/info]], [[http:ANY /api/sessions]], [[http:ANY /api/send]], [[http:ANY /api/cancel]], [[http:ANY /api/models]] and the [[http:ANY /api/events]] WebSocket;
- the flow, pairing and canvas route groups.

Each API route goes through [[go:internal/web.Server.auth]], which compares the token in constant time. The token comes from an Authorization bearer header or from the HttpOnly cookie, and query-string tokens are deliberately refused ([[file:internal/web/server.go#L190-L203]]). [[go:internal/web.Server.handleBrowserAuth]] turns a valid bearer into that cookie, scoped to the API path and SameSite Strict. It accepts the request only from the same origin ([[go:internal/web.browserSameOrigin]]), and DELETE logs out. [[go:internal/web.Server.Start]] refuses an empty token on a non-loopback address unless `--no-auth` is set ([[file:internal/web/server.go#L128-L130]]).

## A chat turn in the browser

1. The SPA's [[js:internal/web/static/app.js#API.send]] posts to [[http:ANY /api/send]].
2. [[go:internal/web.Server.handleSend]] picks the session id, calls `SetSessionID` on the one shared agent, cancels any stream already running for that session, and starts [[go:internal/web.Server.runStream]] in a goroutine. It answers 202 at once ([[file:internal/web/server.go#L413-L457]]).
3. [[go:internal/web.Server.runStream]] calls [[go:internal/agent.Agent.Stream]] and translates [[go:internal/agent.StreamEvent]] values into text_delta, tool_start, tool_output, done and error frames ([[file:internal/web/server.go#L476-L517]]).
4. The frames go on an in-process bus. Every WebSocket subscriber receives every frame and filters by session id in the browser ([[file:internal/web/events.go#L41-L54]]). Frames for a slow subscriber are dropped.
5. [[js:internal/web/static/app.js#WSStream.connect]] reconnects with backoff, and [[js:internal/web/static/app.js#handleEvent]] renders each frame.

[[feature:web-ui]] is the user-facing feature.

## Canvas and workflow records

The canvas has two front doors on one Postgres store:

- the web routes [[http:ANY /api/canvas/state]], [[http:ANY /api/canvas/push]], [[http:ANY /api/canvas/reset]] and [[http:ANY /api/canvas/snapshot]], where a snapshot renders a PNG with the configured Chrome;
- the main API's [[rpc:canvas.state]], [[rpc:canvas.apply]] and [[rpc:canvas.reset]], handled by [[go:internal/api.Server.handleCanvas]]. Mutations there take the same session admission as model turns ([[file:internal/api/canvas_handlers.go#L70-L87]]).

The agent writes to the canvas with the [[tool:canvas]] tool. See [[feature:canvas]].

[[http:ANY /api/flows]] stores browser-workflow records that a caller reports, and publishes flow_updated frames ([[file:internal/web/flows.go#L296-L312]]). No frontend calls it ([[feature:web-flows]] is `??`).

## Shell, scanning and verification

- [[tool:pty_shell]] ([[go:internal/tools.PTYShellTool.Execute]]) runs the bash validator chain and then the command scanner before it starts the command in a pseudo-terminal. A scanner error blocks the call ([[file:internal/tools/pty_shell.go#L95-L135]]). The terminal itself is [[go:internal/pty.Session]], a thin wrapper over the creack pty library ([[file:internal/pty/session.go#L36-L68]]).
- Before every tool call, the agent loop runs [[go:internal/agent.Agent.preToolScan]] ([[file:internal/agent/tool_scan.go#L22-L68]]). It checks the protected-path gate first, using [[go:internal/agent.checkProtectedPaths]], which stops generic writes into Overkill's memories and journals. Then it checks the session safety policy, and last it runs each scanner on the command or path pulled out of the call by [[go:internal/agent.extractScanPayload]].
- After writes, [[go:cmd/overkill.newVerifierAdapter]] builds the per-session post-write verifier ([[file:cmd/overkill/runtime_setup.go#L226-L231]]). Setting OVERKILL_NO_VERIFY to 1 turns it off. [[go:cmd/overkill.verifierAdapter.VerifyToolCall]] runs the verifier registered for each written file, confined to the session folder.

## Safety hooks for other agents

[[cli:overkill hook]] reads one Claude Code hook event from stdin ([[go:cmd/overkill.runHook]]). It skips config loading, has a timeout, and on any internal error prints nothing ([[file:cmd/overkill/hook.go#L40-L66]]). [[go:cmd/overkill.hookPreTool]] does three things ([[file:cmd/overkill/hook.go#L148-L174]]):

- it asks before destructive shell commands and before reads of credential files;
- it denies writes that [[go:internal/agent.ProtectedWriteReason]] protects;
- it can add blast-radius context.

[[go:cmd/overkill.hookPostTool]] warns about prompt-injection text in tool output and reports files broken by a write. The desktop toggle [[preload:overkill.hub.setSafetyHooks]] writes these hooks into the agent hub's settings ([[file:desktop/src/agent-hub.cjs#L1658]]). See [[feature:safety-hooks-claude-code]].

## Known gaps

- **One agent for every session.** The web UI uses one agent and only renames it per request, so two browser sessions cannot run at the same time: the agent refuses a second concurrent turn. [[go:internal/agent.Agent.SetSessionID]] only changes the id, so every browser session also shares one conversation history ([[file:internal/agent/agent.go#L2181-L2185]]).
- **No approvals.** [[go:cmd/overkill.runWeb]] sets neither an autonomy level nor an approval callback. With both missing, [[go:internal/agent.Agent.approvalCheck]] lets every medium- and high-risk call run, shell included ([[file:internal/agent/agent.go#L2845-L2850]]). The exceptions are calls the safety profile or the deploy-hours wall must ask about: with nobody to ask, those are refused ([[file:internal/agent/agent.go#L2838-L2844]]).
- **No token means no auth on loopback.** When `--token`, OVERKILL_WEB_TOKEN and the web-token file are all empty, the configured token is empty. [[go:internal/web.Server.auth]] then compares an empty request token with it, and the two match ([[file:cmd/overkill/web.go#L179-L191]], [[file:internal/web/server.go#L182]]). [[go:internal/web.Server.Start]] refuses that only on non-loopback addresses.
- **The model picker does nothing.** Its change handler is empty ([[file:internal/web/static/app.js#L462-L464]]).
- **The browser opens only on Linux.** `--open` runs xdg-open, so it does nothing on Windows or macOS ([[go:cmd/overkill.openURL]]).
- **`--no-auth` is not limited to localhost.** The flag help says "localhost only", but [[go:internal/web.Server.Start]] does not check the address when it is set.
- **Dead code.** [[go:internal/agent.SuspendedApprover]] (persisted approvals that can be resumed) is never constructed, and [[go:internal/agent.ListPendingSuspensions]] has no caller. [[go:internal/tools.GeneratePushPreview]] in gitpreview.go also has no caller.
