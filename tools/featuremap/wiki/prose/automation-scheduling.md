Scheduled and event-driven work lives in the daemon. [[go:cmd/overkill.runDaemonStart]] owns these pieces: the cron scheduler ([[file:internal/cron]]), the alarm clock, the SOP procedure engine, the routine engine and the task ledger ([[file:internal/automation]]). It exposes them over its local RPC socket. The CLI and the agent tools reach that socket, and the desktop reaches it by running the CLI. When the daemon is down, most of them fall back to writing the Postgres stores directly, and the daemon picks the changes up on its next start.

## Daemon wiring

At startup the daemon does the following ([[file:cmd/overkill/daemon.go#L150-L301]]):

1. It turns on file persistence for the shared task ledger [[go:internal/automation.NewLedger]] (task-ledger.json in the home folder), so another process can list what ran.
2. It applies [[cfg:cron.idle_window_sec]] and starts the channel gateways.
3. It creates the cron scheduler on [[go:internal/cron.NewPostgresJobStore]], with [[go:cmd/overkill.gatewayOnFire]] as its fire callback and a run log written back to the store.
4. It creates the SOP engine, an [[go:internal/automation.AlarmClock]] that fires through [[go:cmd/overkill.alarmDispatchFire]], and the routine engine, each on its own Postgres store.

A sweeper marks ledger tasks that stopped heart-beating as lost ([[file:cmd/overkill/daemon.go#L337-L347]]). When the socket comes up, alarm.*, routine.*, sop.* and cron.* handlers are registered only for the engines that started ([[file:cmd/overkill/daemon.go#L427-L442]]).

## Cron

[[go:internal/cron.Scheduler]] ticks once a second by default and fires due jobs. [[go:internal/cron.Scheduler.fireJob]] counts the run. On failure it backs off exponentially (60 s base and a 300 s cap by default) until the job's retry limit marks it failed. On success it computes the next run, then writes the run log and saves the job ([[file:internal/cron/scheduler.go#L229-L308]]).

The fire callback runs every job as a shell command:

- With no gateway dispatcher it is [[go:cmd/overkill.shellOnFire]].
- Otherwise [[go:cmd/overkill.gatewayOnFire]] checks the command with [[go:cmd/overkill.validateShellCommand]], runs it with a 5-minute timeout, records it in the ledger, and wraps any output as an inbound gateway message. That message is dispatched right away when the user has been idle for the idle window, and buffered otherwise ([[file:cmd/overkill/cron_gateway.go#L60-L117]]).

[[cli:overkill cron]] and its subcommands go through [[go:cmd/overkill.withCronBackend]]. It calls the daemon. When the daemon is down, or does not serve cron, it writes to the database and prints a note that the daemon applies the change on restart ([[file:cmd/overkill/cron_cmd.go#L221-L246]]). The desktop "Scheduled" tab drives the same CLI ([[file:desktop/src/main.cjs#L402-L407]]). See [[feature:cron-jobs]].

## Alarms

The agent sets alarms with [[tool:alarm_set]], [[tool:alarm_list]] and [[tool:alarm_cancel]]. The runtime gives those tools a daemon-backed gateway whenever the socket path resolves ([[file:cmd/overkill/runtime_setup.go#L168]], [[go:cmd/overkill.daemonAlarmGateway]], [[file:cmd/overkill/alarm_rpc.go#L87-L93]]). It does not check that the daemon is running and has no database fallback, so the alarm tools fail while the daemon is down. The daemon serves alarm.set, alarm.list and alarm.cancel ([[file:cmd/overkill/alarm_rpc.go#L23-L27]]).

When an alarm fires, [[go:cmd/overkill.alarmDispatchFire]] handles it in one of three ways ([[file:cmd/overkill/alarm_dispatch.go#L68-L131]]):

- A flow-resume prompt rebuilds the paused agent through [[go:cmd/overkill.runFlowResume]]. [[go:cmd/overkill.scheduleResumeAlarm]] creates those alarms.
- A legacy alarm with only an action runs it as a shell command.
- Any other prompt goes to [[go:cmd/overkill.runAlarmSubAgent]]: one Complete call of at most 300 tokens on the cheapest configured model (or the model named by `OVERKILL_ALARM_MODEL`), with a 60-second timeout. The first line of the answer is stored as the alarm's result and in the ledger.

See [[feature:alarms]].

## Routines and procedures

Routines are event-to-action rules. Inside an agent process, [[go:cmd/overkill.routineEventForwarder]] sends each lifecycle event to the daemon's routine.fire. It is fire-and-forget: each call has a 250 ms timeout, and the forwarder goes quiet for 30 seconds after the daemon is found down ([[file:cmd/overkill/routine_forwarder.go#L31-L60]]). [[cli:overkill routine]] adds and lists routines directly in Postgres. Enable and disable also notify the running daemon, but adding or removing a routine needs a daemon restart ([[file:cmd/overkill/routine_cmd.go#L48-L57]]). The desktop's routine panel calls the same CLI and marks additions with restartDaemon ([[file:desktop/src/team-extras.cjs#L285-L302]]). See [[feature:routines]].

SOP procedures are named step lists run by [[go:internal/automation.NewSOPEngine]] with the daemon's shell executor. [[cli:overkill procedure]] calls sop.list, sop.create and sop.act on the daemon when it answers within a second, and otherwise opens the Postgres store ([[file:cmd/overkill/procedure_cmd.go#L57-L140]]). The desktop creates and acts on procedures through that command too. See [[feature:sop-procedures]].

## Desktop

[[js:desktop/src/team-extras.cjs#createTeamExtras]] is the desktop's bundle of CLI-backed calls for the Team panels. Its calls run the overkill executable, mostly with a 30-second timeout, and parse JSON when the command prints it. Routine, procedure, worktree and config calls all go through it.

## Standing orders and auto-commit

Standing orders live in one file, standing-orders.jsonl in the Overkill home. [[go:internal/automation.OrdersFile]] reloads it when it changes, so the CLI ([[cli:overkill orders]]), the desktop panel and running agents share it. [[go:cmd/overkill.wireStandingOrders]] adds the enabled orders to every prompt as a verbatim section, after compression, when [[cfg:standing_orders.inject]] is on (the default), capped by [[cfg:standing_orders.max_chars]]. It also registers `/orders` to list, add, toggle or remove them in chat ([[file:cmd/overkill/context_engines.go#L258-L281]]). The desktop Standing orders list calls [[preload:overkillTeam.ordersList]], [[preload:overkillTeam.ordersAdd]], [[preload:overkillTeam.ordersSet]] and [[preload:overkillTeam.ordersRemove]], which run the orders command. See [[feature:standing-orders]].

Each session builds [[go:internal/automation.NewAutoCommitter]] with the stages enabled in [[cfg:autocommit]] and a timeout from [[cfg:autocommit.timeout_seconds]] ([[file:cmd/overkill/runtime_setup.go#L312-L313]]). [[tool:autocommit_stage]] commits only for an enabled stage. The commit runner stages everything, treats an empty index as nothing to commit, and runs a plain git commit ([[file:internal/automation/autocommit.go#L36-L60]]). config.update applies stage changes to new chats and to every live chat at once ([[file:internal/api/session_tools.go#L325-L360]]). The desktop shows the stages as switches in the Exclusives Session Tools section. See [[feature:autocommit-stages]].

## Known gaps

- **Cron replies go nowhere.** The reply object used for dispatched cron output does nothing, so the agent's answer to a cron message is dropped ([[go:cmd/overkill.cronReply]], [[file:cmd/overkill/cron_gateway.go#L27-L47]]). Output held while the user is busy is never delivered: the buffer's flush callback only prints the output's length to the daemon's stderr ([[file:cmd/overkill/daemon.go#L215-L221]]).
- **Cron has no agent job type.** Every job is a shell command, and the gateway path runs it through `sh -c` ([[file:cmd/overkill/cron_gateway.go#L80]]).
- **Alarms do not wake the session.** The tool says an alarm runs its prompt "in this session" ([[file:internal/tools/alarm.go#L72-L74]]), but a fired prompt is a one-shot cheap-model call.
- **A stale comment.** The comment on [[go:internal/automation.OrdersFile.PromptSnippet]] still says it has no caller, but the standing-orders prompt section calls it ([[file:internal/automation/standing_orders.go#L214-L216]]).
- **No Kanban board.** Oven actions fire on any terminal daemon ledger task through [[go:internal/automation.WrapTerminalSinkWithOven]]. They are read from the user.yaml under [[go:internal/config.UserOverridesPath]] ([[file:cmd/overkill/daemon.go#L358-L364]]), and no UI exposes them ([[feature:kanban-board]], [[feature:background-task-ledger]]).
