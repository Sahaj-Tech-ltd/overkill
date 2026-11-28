# Orchestration exclusives

Three multi-agent features run in every session runtime (desktop, and any
front end built on `runtimeServices.BuildSession`). Code:
`internal/orchestration`, `internal/childruntime/contract.go`,
`internal/subagent/filestate.go`, wiring in `cmd/overkill/orchestration_setup.go`.

## LATS multi-branch races

The same task is attempted by N independent child agents at once. Each branch:

- gets its own git worktree and branch (`overkill/delegate/lats-<race>-<branch>-…`),
- is a separate agent with the `fs` and `patch` tools rooted in that worktree,
- runs in parallel with the others (no shared agent, no shared files).

Each finished branch is scored: +1 for completing, +0.1 for a non-empty answer,
penalties for errors, and, when `check_command` is set, + `check_weight` when
that command passes in the branch's worktree. A branch whose check fails is
disqualified: its score drops by `check_weight` and is never above 0, so it can
neither win nor cancel the others. With
`cancel_losers_on_win` the first branch that completes with a positive score
cancels the rest. The winner's work is committed on its branch (or merged when
`merge_winner` is on); losing worktrees and branches are deleted unless
`keep_losers` is on.

LATS needs a git repository. In any other folder it reports itself unavailable
(exclusives.status, the Sub-agents tab and `/lats` all say why) instead of
running branches in a shared folder.

Where to use it:

- Desktop chat: `/lats [N] <task>` (listed in the slash menu and Ctrl+K). The
  Agents panel opens on **Sub-agents** with one row per branch: status, tool
  calls, last tool, score, check result, winner and where its commit lives.
  A running race has a **Cancel race** button.
- Agent tool `lats_race {task, branches?, approaches?, wait?, race_id?}`.
- CLI: `overkill run --lats` prints each branch's progress.
- RPC: `lats.start`, `lats.cancel`, `orchestration.status`.

## Contract-driven children

`delegate_task {contract}` and the contract editor's **Run autonomously** start
a fresh child agent bound to a frozen contract:

- every write-like `fs`/`patch` call goes through `subagent.EnforcedTool`;
  a write outside `scope` (or inside `out_of_scope`) is denied and ends the run
  as `violated`;
- after each turn, file outputs are checked on disk and non-file outputs by
  their acceptance check (the check named like the output, otherwise all
  checks);
- when every output is satisfied, all acceptance commands run; the run is
  `completed` only if they all pass;
- contracts without `budget.steps` get `default_steps` turns, so a child can
  never loop forever; `isolation: "worktree"` runs it in its own worktree.

Acceptance commands run with `sh -c`, or `cmd /C` on Windows machines without
`sh`. Commands with shell chaining metacharacters are refused.

The contract editor (Agents → Contracts → New/Edit contract) turns the draft
into a contract: owned paths become the scope (at least one is required, since
an empty scope would leave the child unrestricted), artifact paths the expected
files, the acceptance criteria go into the goal, and the commands you list
become acceptance checks. Progress appears in Agents → Sub-agents
(outputs done/pending, acceptance results, a **Stop run** button).

RPC: `contract.run`, `contract.cancel`, `orchestration.status`.

## File-state conflict detection

The session agent's `fs` and `patch` tools record every successful read and
write in the subagent manager's FileStateTracker (as `parent`); delegated
children record under their task ID and contract children under the contract
ID. Two situations raise a conflict:

- `child_wrote_parent_read`: a sub-agent wrote a file the main agent had read,
  so the main agent's view is stale (re-armed when the main agent reads again);
- `sibling_write`: two sub-agents wrote the same file.

Conflicts show in Agents → Sub-agents, are written to the alert store as
`file_conflict` alerts (the team view's Alerts list) and are counted in
exclusives.status.

## Configuration

All keys are optional; the value in brackets is the default.

```toml
[orchestration.lats]
default_branches = 2        # branches when /lats or lats_race gives no count
max_branches = 4            # cap per race (at least 2)
branch_timeout_seconds = 600
branch_max_steps = 30       # model calls per branch agent
cancel_losers_on_win = true
check_command = ""          # run in each finished branch's worktree, e.g. "go test ./..."
check_timeout_seconds = 300
check_weight = 1.0          # score added on pass, subtracted on fail (a failed check never wins)
merge_winner = false        # merge the winner into the checked-out branch when clean
keep_losers = false

[orchestration.contracts]
turn_max_steps = 25         # tool-loop steps per contract turn
default_steps = 20          # turn budget when a contract sets none

[orchestration.file_state]
alerts = true               # write conflicts to the alert store
history = 200               # conflicts kept per session for orchestration.status
```
