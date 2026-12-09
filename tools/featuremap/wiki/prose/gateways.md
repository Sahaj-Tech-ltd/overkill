## What this subsystem is

Gateways let a person drive an Overkill session from a chat app instead of the terminal. Every platform bot implements the same small contract and hands each message to one shared engine, the dispatcher. The dispatcher picks a session, runs a turn, and streams the reply back by editing a message in place. The parts are:

- [[file:internal/gateway/types.go]]: the contract;
- [[file:internal/gateway/dispatch.go]]: the dispatcher;
- [[file:internal/gateway/router.go]]: session bindings;
- [[file:internal/gateway/hub.go]]: a restart supervisor;
- [[file:internal/gateway/relay.go]]: hands turns to the desktop app;
- about twenty platform packages, from Telegram and Discord to email, Teams, Twilio and WeCom;
- the HTTP bridge for sidecars;
- the older standalone Slack bot in `internal/slack`.

## The contract

A platform bot is a [[go:internal/gateway.Channel]] that turns each incoming message into an [[go:internal/gateway.Inbound]]: channel, chat key, optional thread, sender, text, images and a direct-message flag. It renders the answer through a [[go:internal/gateway.Reply]]: post an initial message, update it, finalize it, report an error, and show a typing indicator ([[file:internal/gateway/types.go#L90-L155]]). The dispatcher talks to the agent only through [[go:internal/gateway.AgentSender]] ([[file:internal/gateway/types.go#L17-L75]]). That interface is a narrow slice of the agent: stream a turn, interrupt, undo and retry, steer, fork, checkpoints, goals, compaction and mode. An agent that also implements [[go:internal/gateway.SessionAgentProvider]] gets one agent per session instead of a shared agent whose session id is swapped before each turn.

## What happens to a message

[[go:internal/gateway.Dispatcher.Handle]] ([[file:internal/gateway/dispatch.go#L212-L499]]) works in these steps:

1. **Cron messages.** Messages on the cron channel are delivered as-is, with no agent turn.
2. **Limits.** Each sender is rate-limited ([[go:internal/gateway.Dispatcher.checkRateLimit]], 10 per minute by default). Text is truncated at 100,000 characters, and messages whose images total more than 20 MB are dropped. [[cfg:gateways.rate_limit_per_min]], [[cfg:gateways.max_text_len]], [[cfg:gateways.max_image_bytes]] and [[cfg:gateways.update_every_ms]] override these through [[go:internal/gateway.Dispatcher.ApplyGatewayLimits]].
3. **Denied senders.** A sender the owner denied is dropped without a reply. Pairing, blocking and the rate limit all key on [[go:internal/gateway.Inbound.PairingSender]]: the platform's stable account id when the adapter supplies one, never a display name anyone can copy ([[file:internal/gateway/types.go#L100-L121]]). Messages the process makes itself, such as cron output, are marked internal and skip pairing.
4. **Pairing gate.** Only [[slash:gateway:/help]] answers before pairing. Any other message from an unknown sender gets a challenge code, and the challenge tells the sender to have the owner run [[cli:overkill pairing approve]]. A message with no sender id is refused where pairing applies ([[file:internal/gateway/dispatch.go#L258-L307]]).
5. **Shell shortcut.** A message starting with a dollar sign followed by a space, or with the word shell after it, runs straight through sh with a 15-minute timeout ([[go:internal/gateway.Dispatcher.handleShellShortcut]], [[file:internal/gateway/dispatch.go#L884-L941]]). It runs in the gateway process's own working folder and environment, not a session workspace, and the output is captured up to 1 MiB per stream.
6. **Slash commands.** Other slash commands go to [[go:internal/gateway.Dispatcher.handleCommand]].
7. **Prompt building.** [[go:internal/gateway.Dispatcher.buildPrompt]] adds a caption for each image when a vision describer is set ([[file:internal/gateway/dispatch.go#L546-L600]]).
8. **Session choice.** [[go:internal/gateway.Dispatcher.resolveSession]] asks the [[go:internal/gateway.SessionRouter]] for the chat's binding. If there is none, it creates a new session id and stores the binding ([[file:internal/gateway/dispatch.go#L625-L646]]).
9. **Busy sessions.** If the session is already mid-turn, the message is queued and the sender told their place in line. Once the turn ends, queued messages run one after another.
10. **The turn.** [[go:internal/gateway.Dispatcher.runTurn]] posts a thinking placeholder, refreshes the binding, gets the agent for the session and starts the stream ([[file:internal/gateway/dispatch.go#L700-L762]]). [[go:internal/gateway.Dispatcher.streamInto]] batches tokens into message edits and finishes with Final.

The router keeps bindings and follow targets in a JSON file in the home folder ([[go:internal/gateway.NewSessionRouter]], [[file:cmd/overkill/daemon_gateways.go#L87-L93]]).

## Pairing and photos

Every command that builds a dispatcher (gateway and daemon, telegram, discord, signal, matrix, mattermost and bridge) calls [[go:cmd/overkill.wireGatewaySafety]]. It sets the pairing gate and the photo describer ([[file:cmd/overkill/gateway_safety.go#L18-L40]]). The gate, [[go:internal/gateway.StorePairingGate]], wraps the same pairing store that [[cli:overkill pairing]] and the desktop Gateways panel manage. [[cfg:gateways.pairing]] turns it on (the default) and sets the code lifetime, the number of pending codes and a per-channel mode: pairing or open. Without a channel entry, pairing is required for every chat gateway and the token-authenticated HTTP bridge is open ([[file:internal/gateway/pairing.go#L28-L37]]). The desktop relay path sets the same gate in [[file:internal/api/bridge_adapter.go#L55-L57]].

Photos are captioned by the vision describer described on [[page:browser-media]]. When none can be built, the prompt says why the image could not be read. [[cfg:vision.timeout_sec]] and [[cfg:vision.max_concurrent]] bound the caption calls. Gateway agents also record their permission decisions in a shared ledger, which [[slash:gateway:/permissions]] reads in chat ([[go:cmd/overkill.attachGatewayLedger]]).

## Chat commands

[[go:internal/gateway.helpText]] lists the remote command set ([[file:internal/gateway/dispatch.go#L1578-L1609]]):
- **Session control:** [[slash:gateway:/sessions]], [[slash:gateway:/attach]], [[slash:gateway:/follow]], [[slash:gateway:/unfollow]], [[slash:gateway:/new]] and [[slash:gateway:/end]];
- **Turn control:** [[slash:gateway:/stop]], [[slash:gateway:/estop]], [[slash:gateway:/undo]], [[slash:gateway:/retry]] and [[slash:gateway:/steer]];
- **Branching and checkpoints:** [[slash:gateway:/fork]], [[slash:gateway:/snapshot]], [[slash:gateway:/snapshots]] and [[slash:gateway:/rollback]];
- **Other:** [[slash:gateway:/goal]], [[slash:gateway:/bm]], [[slash:gateway:/usage]], [[slash:gateway:/permissions]] and [[slash:gateway:/help]].

Anything else goes to the agent. See [[feature:gateway-chat-commands]] and [[feature:cross-channel-continuity]].

## Who runs the bots

There are three entry points:
- **Daemon.** The daemon calls [[go:cmd/overkill.startDaemonGateways]] ([[file:cmd/overkill/daemon.go#L213]]).
- **Gateway command.** [[cli:overkill gateway]] runs the gateways in the foreground. It refuses to start while a daemon answers, unless forced ([[file:cmd/overkill/gateway_cmd.go#L150-L166]]).
- **Serve.** [[cli:overkill serve]] builds a [[go:internal/gateway.Hub]] through [[go:cmd/overkill.newGatewayHub]] ([[file:cmd/overkill/serve_cmd.go#L76-L84]]). The hub restarts a channel that exits, with backoff from 1 to 30 seconds ([[file:internal/gateway/hub.go#L55-L125]]).

The first two share [[go:cmd/overkill.startGatewaysWithAgent]] ([[file:cmd/overkill/daemon_gateways.go#L65-L114]]). It builds a minimal Overkill agent with [[go:cmd/overkill.buildGatewayAgent]] or uses a relay, creates the router and the dispatcher, and adds checkpoint and fork recovery for its own agent. It then starts each configured bot in a goroutine that recovers from panics.

With the relay flag, every turn goes to a [[go:internal/gateway.RelayAgent]]. It accepts only loopback addresses and posts each turn to an HTTP endpoint, which streams the answer back as NDJSON ([[file:internal/gateway/relay.go#L18-L56]], [[file:internal/gateway/relay.go#L148-L198]]). The desktop app runs that endpoint. [[js:desktop/src/gateways.cjs#Gateways.start]] writes a gateway config from the channels set in the Gateways panel and starts the gateway command with the relay flag and a random token ([[file:desktop/src/gateways.cjs#L380-L397]]). [[js:desktop/src/gateways.cjs#Gateways.handle]] checks the token in constant time. It answers each chat from a Claude Code or Codex session on the chosen account and workspace, through the agent hub ([[file:desktop/src/gateways.cjs#L313-L374]]). The panel's pairing actions (approve, deny, remove and unblock) shell out to the pairing commands with the same home as the relay, so the dispatcher's gate sees them ([[file:desktop/src/gateways.cjs#L468-L485]]).

The API server's HTTP bridge ([[feature:gateway-http-bridge]]) uses the same dispatcher. [[go:internal/api.Server.newAPIBridge]] gives it a session-bound agent per chat, the shared router file, a cost tracker and the configured limits, and listens on 127.0.0.1:7799 unless another address is set ([[file:internal/api/bridge_adapter.go#L21-L68]]). [[cfg:gateways.bridge.enabled]] and [[cfg:gateways.bridge.token]] control it.

## Known gaps

- **Serve's bots drop messages.** [[cli:overkill serve]] calls [[go:cmd/overkill.newGatewayHub]] with a nil dispatcher ([[file:cmd/overkill/serve_cmd.go#L76]]), and the bots call Handle on it. The first field access, the rate-limit check, panics, and Handle's own recover swallows it. Inbound messages there are dropped, and the bots are useful only for completion notices.
- **The shell shortcut skips the shell tool's checks.** Pairing now gates it, but an approved sender's shortcut still runs through sh on the host, without the command scanner, the bash validators or the Docker sandbox that the agent's shell tool uses ([[file:internal/gateway/dispatch.go#L884-L904]]). For Telegram, an empty [[cfg:gateways.telegram.allowed_chats]] still means any chat may try to pair ([[file:internal/gateway/telegram/bot.go#L198-L201]]).
- **Message auto-retry never runs.** [[go:internal/gateway.NewMessageDelivery]] has no caller, so the retry path for undelivered messages is dead. Even if it were wired, its goroutines give up while the session is active, and Handle marks the session active first.
- **A queued message can be lost.** The queued-message loop starts before Handle's deferred cleanup clears the session's active flag. If it runs first, it sees the flag still set and returns, and the message it already took off the queue is lost.
- **Daemon and gateway-command bots are not restarted.** [[go:cmd/overkill.startGatewaysWithAgent]] starts each bot in a plain goroutine without the hub, so a bot whose Run returns stays down until the process restarts ([[file:cmd/overkill/daemon_gateways.go#L117-L134]]). That path also starts Telegram only when the bot token is in the config file, while serve also accepts the TELEGRAM_BOT_TOKEN variable ([[file:cmd/overkill/gateway_wiring.go#L36-L41]]).
- **No phone approvals.** "/follow tui" follows the gateway process's own agent, not a separate TUI, and chat gateways have no approval command.
