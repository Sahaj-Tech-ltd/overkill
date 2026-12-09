This page covers two separate ways Overkill agents talk to other agents.

- **Coordination** ([[file:internal/coordination]]) is a durable mailbox in PostgreSQL. Chats registered as named peers in one project send each other requests, answers, progress notes, blockers and completions. A background dispatcher delivers each request to the recipient chat's agent.
- **ACP** ([[file:internal/acp]]) is an HTTP and SSE protocol. Other agents use it to message an Overkill session over the network, and Overkill uses its client to submit durable tasks to configured remote peers.

The two meet at the ACP server's coordination route, which lets a peer on another process or machine use the same mailbox. A third protocol with a similar name, Zed's Agent Client Protocol over stdio, lets an editor drive Overkill as its agent. It shares nothing with the ACP here except the name and is covered on [[page:acp-stdio]].

## The coordination store

[[go:internal/coordination.NewStore]] runs every schema migration inside one transaction behind a Postgres advisory lock. It creates tables for peers, credentials, session bindings, leases, messages and an append-only event log, then the callback, presence, repository-scope, transport, contract, budget and dependency tables ([[file:internal/coordination/store.go#L26-L96]]). The runtime builds it in [[file:cmd/overkill/runtime_setup.go#L125]] when a database is configured.

A peer ([[go:internal/coordination.Peer]]) has a project, a name, a role and a workspace. Sender identity never comes from message content. It comes from a credential or a session binding. [[go:internal/coordination.Store.RegisterPeer]] stores only the SHA-256 of a random 32-byte token. [[go:internal/coordination.Store.Authenticate]] accepts a token only while it is not revoked, the peer is enabled and the token has not expired ([[file:internal/coordination/store.go#L135-L179]]).

## Sending a message

[[go:internal/coordination.Store.Send]] wraps [[go:internal/coordination.Store.sendTx]] in a transaction ([[file:internal/coordination/store.go#L218-L330]]):

1. The kind must be request, answer, progress, blocker, contract_changed or completion. The payload must be valid JSON of at most 64 KiB, and an idempotency key is required.
2. The shape of required contracts and dependencies is validated, and the submitted envelope is hashed.
3. The sender is locked, its scoped credential is checked, and the recipient is looked up by name within the sender's project. Only then is the idempotency key looked up: a retry with the same key and the same hash returns the original receipt, and the same key with a different body fails with [[go:internal/coordination.ErrIdempotency]]. A reply must answer a message that went from the recipient to the sender.
4. Admission ([[go:internal/coordination.checkAdmission]]) enforces the limits in [[file:internal/coordination/budgets.go#L12-L19]]: request depth 8, 32 requests per conversation, 128 open messages per peer and 512 per project. It also rejects request cycles. Correlated answers and completions to an open message skip these checks. The fifth limit, 3 execution attempts, is checked when a message is claimed: a fourth claim blocks the message instead ([[file:internal/coordination/lifecycle.go#L125-L133]]). A rejection is recorded as an escalation and still committed, so it can be reviewed ([[file:internal/coordination/budgets.go#L150-L203]]).

## Delivering work

[[go:internal/coordination.Dispatcher.Run]] polls [[go:internal/coordination.Store.DispatchBindings]] every 250 ms by default and runs up to 4 peers at once, one execution per peer ([[file:internal/coordination/dispatcher.go#L40-L128]]). For each peer, [[go:internal/coordination.Dispatcher.execute]] works in this order ([[file:internal/coordination/dispatcher.go#L130-L236]]):

1. It acquires a database lease ([[go:internal/coordination.Store.AcquireLease]]).
2. It reserves the session through the [[go:internal/coordination.Executor]]. A busy session leaves the message accepted for later.
3. It claims the next message.
4. While the agent runs, a heartbeat renews the lease every third of its lifetime and stops the run when the message has been cancelled. A local timer stops the run when the lease is lost.
5. Afterwards the message is completed with the agent's output, unless the agent already answered or the message was cancelled. A failure marks it failed, or blocked when the budget ran out or the process is stopping. A run that lost its lease is left in place for the recovery path.

The dispatcher is started by [[go:internal/api.Server.StartBackground]], next to the runtime presence loop and the callback worker ([[file:internal/api/coordination_dispatch.go#L21-L105]]). The executor is the API server itself, so a coordination request runs on the same session agent an interactive chat would use.

## Agent tools

[[go:internal/tools.NewCoordinationTools]] builds seven tools bound to one peer id: [[tool:agent_send]], [[tool:agent_reply]], [[tool:agent_inbox]], [[tool:agent_task_graph]], [[tool:agent_task_status]], [[tool:agent_await]] (a wait of at most 30 seconds) and [[tool:agent_cancel]] ([[file:internal/tools/coordination.go#L19-L62]]). [[go:cmd/overkill.runtimeServices.sessionCoordinationTools]] picks a variant per session. A session with no transport binding gets the local tools. A session bound to an ACP endpoint reads its credential file, checks that the remote side reports the same peer identity, and gets [[go:internal/tools.NewBoundRemoteCoordinationTools]], with the task graph kept local ([[file:cmd/overkill/coordination_transport_runtime.go#L13-L47]]).

## RPC and desktop wiring

[[go:internal/api.Server.handleRPC]] routes every coordination.* method to one of four handlers ([[file:internal/api/server.go#L508-L527]]). In [[go:internal/api.Server.handleCoordination]], [[rpc:coordination.register]] binds a chat session as a peer, optionally with repository scope, and discards the session's cached runtime so the next agent is built with the bound tools ([[file:internal/api/coordination_handlers.go#L46-L76]]). Every other method resolves the caller's peer from its session id. [[rpc:coordination.message]] reuses the [[tool:agent_task_status]] tool to answer ([[file:internal/api/coordination_handlers.go#L149-L158]]).

On the desktop, the main process registers one IPC channel per coordination operation. Write operations such as register, send and review first require work admission ([[file:desktop/src/main.cjs#L799-L801]]). The renderer's agent registration form ([[ui:desktop#agent-registration]]) calls [[preload:overkill.registerAgent]], and the refresh button ([[ui:desktop#agents-refresh]]) runs [[js:desktop/src/renderer.js#refreshAgents]], which paints presence through [[js:desktop/src/renderer.js#renderPeers]]. The contract editor, the request review dialog and the usage reconciliation form use [[preload:overkill.createContract]], the review IPC and [[preload:overkill.reconcileUsage]]. Usage reconciliation is served by [[go:internal/api.Server.handleUsageReconciliation]].

## ACP server and client

[[cli:overkill acp serve]] builds an [[go:internal/acp.Server]] with the session store, a durable task store, a job store with its worker and the coordination store, and starts the API server's background work beside it ([[file:cmd/overkill/acp_cmd.go#L78-L119]]). Each job runs as one turn in a fresh session ([[go:cmd/overkill.acpJobRunner]]). [[go:internal/acp.Server.Handler]] mounts the routes for info, tasks, messages, sessions and jobs behind bearer auth. The coordination route is mounted without that wrapper, because [[go:internal/acp.Server.handleCoordination]] authenticates scoped peer credentials itself ([[file:internal/acp/server.go#L207-L235]], [[file:internal/acp/coordination_server.go#L55-L68]]). Durable tasks run on [[go:internal/acp.Server.StartTasks]] workers, sized to leave two database connections free ([[file:internal/acp/task_server.go#L23-L76]]).

Outbound, [[go:cmd/overkill.configuredACPPeers]] validates the peer URL ([[go:internal/config.ACPPeerConfig.URL]]) and token file ([[go:internal/config.ACPPeerConfig.TokenFile]]) of each [[cfg:acp]] peer. Plain HTTP is allowed only to loopback, and the token file path must be absolute ([[file:cmd/overkill/acp_peers.go#L20-L40]]). The resulting peers feed [[tool:acp_submit]], [[tool:acp_status]], [[tool:acp_await]], [[tool:acp_cancel]] and [[tool:acp_sessions]]. [[tool:acp_send]] wraps acp_submit ([[file:internal/tools/acp_send.go#L15-L25]]). [[cli:overkill agent-peers configure]] writes a scoped credential with a default lifetime of 24 hours ([[go:internal/coordination.DefaultPeerCredentialTTL]], [[file:cmd/overkill/agent_peers_cmd.go#L69-L105]]).

## Known gaps

- **Callbacks have no UI and no config key.** The callback destinations come only from the `OVERKILL_COORDINATION_CALLBACK_DESTINATIONS` environment variable ([[file:internal/api/coordination_dispatch.go#L39-L47]]), and no frontend calls the coordination.callback.* methods, so [[feature:coordination-webhooks]] is `??`.
- **Peer ingress is CLI-only.** [[cli:overkill agent-peers call]] and the configure, bind and revoke commands have no desktop caller, so [[feature:coordination-peer-ingress]] is `??`.
- **ACP tasks are model-only.** The acp_* tools have no button. [[feature:acp-durable-tasks]] is reached only through a chat turn (via_chat).
- **Errors are hidden on purpose.** Dispatcher failures only set a delivery-error flag and log a fixed line, because peer payloads may contain secrets ([[file:internal/api/coordination_dispatch.go#L74-L81]]). Details have to be read from the message state.
