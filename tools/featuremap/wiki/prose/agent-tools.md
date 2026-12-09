## What this subsystem is

This page covers the tools the model can call: the registry, the factory that fills it, and the roughly 130 tool implementations in `internal/tools`. It also covers two other ways the same tools are served: the stdio MCP server that offers them to Claude Code and Codex (`internal/toolsmcp`), and the CLI's terminal question tool. Tool-specific subsystems (browser, LSP, memory, plans, journal) have their own pages; here the focus is how a tool gets registered, guarded and executed.

## The registry

A tool is anything with a name and an Execute method that takes and returns raw JSON ([[go:internal/tools.Tool]], [[file:internal/tools/tool.go#L12-L15]]). Optional interfaces add behaviour:
- [[go:internal/tools.AvailableTool]] hides a tool from listing and lookup while it is unavailable;
- [[go:internal/tools.ConcurrencySafeTool]] lets a call run in parallel, judged per input;
- [[go:internal/tools.InterruptibleTool]] says whether a new user message cancels the tool or waits for it. Tools that do not say are allowed to finish.

Descriptions and schemas are optional methods, which the agent reads when it builds the tool list.

[[go:internal/tools.Registry]] is a name map that refuses duplicate names ([[go:internal/tools.Registry.Register]]) and lists names in sorted order. A session can install an execution guard with [[go:internal/tools.Registry.SetExecutionGuard]]. After that, every [[go:internal/tools.Registry.Get]] and [[go:internal/tools.Registry.GetConcurrency]] returns a wrapper whose Execute goes through the guard first. [[go:internal/tools.guardedInvocation]] keeps the original's description, schema, concurrency and interrupt answers, so wrapping never changes what the model sees ([[file:internal/tools/execution_guard.go#L56-L75]]). The CLI runtime installs [[go:internal/tools.NewCoordinationExecutionGuard]] when the session belongs to a coordination peer ([[file:cmd/overkill/runtime_setup.go#L298-L300]]).

## How a session gets its tools

[[go:internal/tools.NewDefaultRegistry]] builds a registry from [[go:internal/tools.FactoryDeps]] ([[file:internal/tools/factory.go#L163-L448]]). Some tools are always registered: shell, fs, git, grep, web, patch, pty_shell, slice_decompose, the ACP tools, diagnose_next_tier and the diagram tool. With a workspace folder, the factory also registers repo_map, the code-intelligence tools ([[page:code-intelligence]]), worktrees and git history. Most other groups are registered only when their dependency is present, among them browser, dev browser, vision, LSP, memory, plans, checkpoints, subagents, goals, tasks, segments, standing orders, journal, bookmarks, playbooks, automation, learnings, walls, regression bank, alarms, tags and ask_user. Caller-supplied extras come last. A duplicate name is logged and skipped rather than failing the build.

Several kinds of caller use the factory:
- the API and desktop sessions, through [[go:cmd/overkill.runtimeServices.BuildSession]] ([[file:cmd/overkill/runtime_setup.go#L206]]);
- the CLI, which also registers its own ask_user ([[file:cmd/overkill/run.go#L216-L217]]);
- each chat gateway command, the daemon's gateways, [[cli:overkill web]] and the bridge command, each with a much smaller dependency set ([[file:cmd/overkill/web.go#L107]], [[file:cmd/overkill/bridge_cmd.go#L94]]).

The shared dependencies are built once ([[file:cmd/overkill/runtime_setup.go#L95-L117]]). They include file-backed playbooks, learnings, failed hypotheses, tags and standing orders under the Overkill home. They also include the browser host policy from [[cfg:browser.allowed_hosts]] and [[cfg:browser.blocked_hosts]]. Per session, [[go:cmd/overkill.runtimeServices.bindSession]] adds the rest:
- a per-session tasks store and segment store;
- a plan store;
- a journal recorder for the journal tools;
- a checkpoint manager;
- an LSP manager, plus an adapter for the LSP query tools ([[file:cmd/overkill/runtime_setup.go#L305-L362]]);
- browser managers;
- text-to-speech, send-message ([[go:internal/tools/messaging.SendMessageTool]]), image, video and music tools as extras ([[file:cmd/overkill/runtime_setup.go#L373]]).

## How a call runs

The agent's [[go:internal/agent.Agent.executeTool]] checks, in order: the goal budget, policy blocks, read-only modes for write-like tools, and the privilege gate. Only then does it fetch the tool and call it ([[file:internal/agent/react.go#L451-L495]]). The streaming loop asks [[go:internal/tools.Registry.GetConcurrency]] to decide which calls in one model response may run together ([[file:internal/agent/stream.go#L585]]).

## Shell and files

[[tool:shell]] ([[go:internal/tools.ShellTool.Execute]], [[file:internal/tools/shell.go#L242-L407]]) works in these steps:
1. It rejects risky shell syntax. Unless [[cfg:security.bash_validators]] is false, it runs the bash validator chain and refuses every deny verdict except the dangerous-command one (recursive force deletes, raw disk writes, downloads piped into a shell), which is left to the approval flow ([[go:internal/tools/bash.Result.Refuses]], [[file:internal/tools/shell.go#L255-L264]]). Then it runs the default command scanner from [[go:internal/tools.NewShellTool]]. A scanner error counts as a block.
2. It picks a timeout estimated from the command, or the caller's own, capped at 900 seconds.
3. It runs the command through sh with a completion marker appended, on the host or, when the session has a Docker sandbox, in a throwaway container ([[file:internal/tools/shell.go#L314-L324]]). The marker carries a random nonce and prints the exit code and final folder even when the command fails ([[go:internal/tools.appendMarkerWithID]]). Only the last marker with this run's nonce counts, so a command cannot pre-print a fake completion marker, and a shell that exits with an error overrides whatever marker was printed.
4. It drops caller environment entries that would change the loader, PATH or shell startup files, and caps captured output at 1 MiB.
5. It reports exit code, final folder, timing, truncation, and whether the command completed or timed out. On a timeout it returns the output gathered so far.

See [[feature:shell-execution]], [[feature:shell-wrapper-exit-cwd]] and [[feature:timeouts-partial-output]]. [[tool:pty_shell]] covers interactive programs. The factory gives both tools the same sandbox and validator settings, from [[go:internal/tools.FactoryDeps.Sandbox]] and [[go:internal/tools.FactoryDeps.DisableBashValidators]] ([[file:internal/tools/factory.go#L175]], [[file:internal/tools/factory.go#L185]]). The sandbox and the validators are described on [[page:security-sandbox]].

[[tool:fs]] and [[tool:patch]] open the workspace as a Go os.Root through [[go:internal/tools.openWorkspace]]. The operating system then enforces containment during path traversal, even if a parent folder is swapped for a symlink ([[file:internal/tools/workspacefs.go#L11-L35]]). See [[feature:workspace-file-tools]] and [[feature:path-traversal-guards]]. [[tool:grep]] does not use it: it walks the workspace with a plain directory walk and reads each file by path ([[file:internal/tools/grep.go#L77-L120]]). [[tool:git]] and the git history tools run git in the workspace ([[feature:git-tools]]).

## Serving the tools to other agents

[[cli:overkill tools-mcp]] builds a normal session runtime named after the session flag, then serves its registry with [[go:internal/toolsmcp.Server.Serve]] over stdio ([[file:cmd/overkill/tools_mcp_cmd.go#L48-L112]]). It leaves out tools the calling agent already has, such as shell, fs, patch, git, grep and ask_user, so their own approval prompts are not bypassed ([[file:cmd/overkill/tools_mcp_cmd.go#L21-L29]]). It takes the same local database flags as run and serve ([[file:cmd/overkill/tools_mcp_cmd.go#L138]]) and opens the database named by the DATABASE_URL variable, `database_url` or the managed local database setting, but does not require one ([[file:cmd/overkill/database_runtime.go#L18-L47]]), so the database-backed tools appear only when a database is reachable. The desktop runs one long-lived tools-mcp process per workspace through [[js:desktop/src/backend-tools.cjs#ToolsClient]] ([[file:desktop/src/backend-tools.cjs#L1-L40]]). Its memory, playbook, journal and task panels call the same tools the agents get. See [[feature:overkill-tools-mcp]].

## Asking the terminal user

In [[cli:overkill run]], [[tool:ask_user]] is the CLI's own [[go:cmd/overkill.cliAskTool]]. It prints the question and numbered choices, then reads one line from the console the REPL shares ([[file:cmd/overkill/cli_ask.go#L61-L118]]). It refuses to run in JSONL or non-interactive mode. On non-unix builds, including Windows, it always refuses, because no cancellable console read exists there ([[file:cmd/overkill/cli_ask_other.go#L1-L20]]).

## Tags

[[go:internal/tags.Manager]] stores path annotations as an appended JSONL file ([[file:internal/tags/tags.go#L1-L40]]). [[tool:tag_add]], [[tool:tag_list]], [[tool:tag_remove]] and the bookmark tools ([[feature:bookmarks]], [[feature:file-tags]]) use it.

## Known gaps

- **The architecture wall is on by default.** The runtime builds it from [[cfg:architecture_wall.enabled]] and its sibling keys through [[go:cmd/overkill.architectureWall]] ([[file:cmd/overkill/runtime_setup.go#L100]]), so [[tool:wall_architecture]] checks the files it is given against the built-in rules plus any from the rules file. [[feature:architecture-wall]] stays claim-partial because no OVERKILL_ARCH.md generator runs.
- **The regression bank forgets.** It is built on an in-memory store ([[file:cmd/overkill/runtime_setup.go#L101]]), so [[tool:regression_record]] entries are lost when the process exits.
- **Two test tools are never registered.** [[tool:test_generate]] and [[tool:test_validate]] exist ([[go:internal/tools.NewSpiderTestTool]], [[go:internal/tools.NewSpiderValidateTool]]), but the factory notes they were removed, so they are dead code.
- **The shell needs sh on Windows.** Outside the sandbox, the shell tool always runs sh, including on Windows, where it depends on a POSIX shell being on PATH.
- **No ask_user on Windows.** In the CLI on Windows, the model has an ask_user tool that always fails.
- **grep can follow symlinks out of the workspace.** The directory walk does not descend into symlinked folders, but a symlinked file is read by path, so its target is searched even when it lies outside the workspace ([[file:internal/tools/grep.go#L77-L120]]).
- **Other dead code.** [[go:internal/tools.WithoutCommandScan]], [[go:internal/tools.ClassifyBrowserURLRisk]] and the WithCurrentModel helpers on the learnings and failed-hypothesis tools have no callers.
