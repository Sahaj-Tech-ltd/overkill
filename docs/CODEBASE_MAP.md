# Overkill codebase map

Date: 2026-11-26. Branch `feat/claude-accounts` (after f7268f6). Built by reading the code (about 180k lines); nothing was run to produce it. Line numbers drift as the code changes.

The detail is in six files under [`codebase-map/`](codebase-map/):

| File | Covers |
|---|---|
| [cli-commands.md](codebase-map/cli-commands.md) | all 55 `overkill` commands and 90 subcommands: what each does, flags, file:line, where it is reached from |
| [agent-core.md](codebase-map/agent-core.md) | the Go agent: modes (safe/yolo/auto), slash commands, plan/build, goals, thinking, providers, routing, compaction, cost, personality (24 packages) |
| [tools-and-safety.md](codebase-map/tools-and-safety.md) | every agent tool (~130) and whether Claude Code/Codex get it through `tools-mcp`; sub-agents, worktrees, checkpoints, walls, audit, hooks, browser, skills, plugins (22 packages) |
| [services-and-data.md](codebase-map/services-and-data.md) | gateways, daemon, cron, automation, memory, learning, coordination, ACP, sync, sessions, config (all sections and keys), web UI (38 packages) |
| [desktop-main-process.md](codebase-map/desktop-main-process.md) | how the Electron app is put together, every main-process module, and all 277 IPC methods with their caller (11 never called) |
| [ui-surfaces.md](codebase-map/ui-surfaces.md) | every control in the chat window and the team view, every palette entry and slash command, the TUI, the VS Code extension, website, Python bridge |

## How it fits together

```
overkill (Go CLI)  ── cmd/overkill: 55 commands (run, chat, tui, daemon, gateway, delegate, checkpoint, routine, claude, tools-mcp, hook, desktop-server, …)
   └─ internal/agent: the agent loop, autonomy levels (safe / yolo / auto), slash commands, plan/build, goals
      internal/tools: ~130 tools · internal/providers + routing: models · internal/gateway: 17+ chat channels
      internal/daemon, cron, automation: background jobs · internal/memory, learning, journal: what it remembers
      internal/api: JSON-RPC + SSE server used by the desktop chat and the TUI

desktop/ (Electron, one window, two views)
   ├─ chat view (renderer.js): Overkill's own agent, via `overkill desktop-server` (bundled Postgres, its own config)
   └─ team view (team.js, "AI accounts & team"): Claude Code and Codex CLI sessions (agent-hub.cjs),
        orchestrated teams (team-orchestrator.cjs), ~40 panels; agents get Overkill tools via `tools-mcp`
        and safety checks via `overkill hook`

tui/ (TypeScript, Ink): terminal UI on the same JSON-RPC API; has features the desktop chat lacks
ide/vscode: VS Code extension talking to the desktop over a loopback WebSocket
bridge/: Python gRPC sidecar (embeddings, reranking, compaction, memory)
```

Two facts explain most of the gaps below:
1. **The desktop chat uses only a few backend methods.** It never calls `mode.set`, `thinking.set_level`, `models.select`, `agent.steer`, `agent.undo`, `agent.fork`, `session.usage`, `todo.*` or `config.*`. The TUI calls most of them.
2. **The desktop chat has its own config, rewritten on every start** (`settings.cjs` template → `<userData>/backend/config.toml`). The team view's config editor, feature flags and soul.md editor write to `%LOCALAPPDATA%\overkill` instead. That means any key outside the template (thinking, personality, compaction, cost limits, fallback models, feature flags, profiles) cannot reach the chat agent from the UI.

## Broken, not just hidden

| What | Evidence | Checked |
|---|---|---|
| **Yolo / safe / supervised approvals.** Nothing installs the approval callback, so `approvalCheck` refuses whatever needs approval: yolo silently refuses every high-risk tool (shell), safe refuses every tool, supervised allows everything. The dangerous-command list (`IsDangerousTool`) is never called. | `internal/agent/agent.go:2609-2621`; `SetApprovalFunc` has no caller | verified by me |
| `pipeline_run` tool always fails (built without a provider) | agent-core.md | reported |
| Gateway `/snapshot`, `/rollback`, `/snapshots` always fail; `/fork` fails on non-bridge gateways | agent-core.md | reported |
| TUI "Autonomy level" offers plan/default/acceptEdits, which the Go config rejects | `tui/src/components/settings/ConfigTab.tsx:409` vs `internal/config/validate.go:32-39` | reported |
| TUI config edits for `agent.max_output_tokens`, `cost.daily_limit`, compaction triggers are silently dropped | `internal/api/handlers.go:426-503` | reported |
| `overkill task list/get` always empty (ledger is in memory only) | cli-commands.md | reported |
| `overkill run` ignores positional args, so the Scheduled tab's suggested `overkill run "…"` job likely does nothing | cli-commands.md | reported |
| `overkill settings` is a stub that prints "ok" | cli-commands.md | reported |
| "Save canvas PNG" likely fails: `canvas-snapshot.html` is missing | desktop-main-process.md | reported |
| `window.overkill.focusWindow` is called but never exposed, so "Ask Overkill" from VS Code does not raise the window | `team.js` vs `preload.cjs` | reported |
| soul.md is editable but never loaded into any prompt | agent-core.md | reported |
| Chat turns appear not to be recorded in cost; USD limits only apply to skill generation | agent-core.md | reported |
| Plugins install but never run; `memory_*` tools never registered; dev-browser tools always refuse | tools-and-safety.md | reported |
| `overkill thread` and the alerts store use `~/.overkill` while the runtime writes `%LOCALAPPDATA%\overkill` on Windows | services-and-data.md | reported |

"Reported" means a mapping agent traced it in the code; it has not been reproduced.

## Built, but missing from the desktop UI (ranked)

| # | Feature | Where it lives | Reached today | Suggested place |
|---|---|---|---|---|
| 1 | Tool approval cards for the chat agent (makes yolo/safe/supervised work) | `agent.go` `SetApprovalFunc`, `suspend.go` `SuspendedApprover` | nowhere | inline card in the chat transcript, like clarification questions |
| 2 | Real mode readback and Build mode | `slash_commands.go`, `mode.set`, `autonomous_plan_runtime.go` | `/safe /yolo /auto /plan /build` typed in chat; Mode menu (f7268f6) has no Build and does not read the real mode | mode chip from the backend; "Build" with a plan-file picker |
| 3 | Safety profiles (yolo / default / paranoid / enterprise / remote) | `internal/config/profiles.go`, `user.yaml` | no writer anywhere | Settings → Safety profile |
| 4 | Checkpoint restore (undo the agent's file changes) | `internal/checkpoint`, `checkpoint_guard.go` emits `checkpoint_created` | `overkill checkpoint restore` | per-turn "Restore" in the chat, Checks tab list |
| 5 | Steer, undo, retry, fork, per-chat model, thinking level, reasoning stream | `agent.steer/undo/fork`, `models.select`, `thinking.set_level`; SSE `reasoning` ignored | TUI only | composer pickers and a per-message menu |
| 6 | Goals with budgets | `goal.go`, `/goal` | chat gateways only | goal bar above the composer |
| 7 | Overkill sub-agents in isolated worktrees (`delegate --isolate --merge`), their cost and branches | `internal/subagent`, `internal/worktree` | CLI, TUI | Agents sidebar in the chat; worktree cleanup |
| 8 | Chat cost and usage, USD limits | `internal/cost`, `session.usage`, `cli.usage` IPC (never called) | nowhere for chat | status line + budget settings |
| 9 | Alerts: behaviour monitor, probes, drift, task completions, safety-hook verdicts | `~/.overkill/alerts`, daemon | gateways, SSE dashboard, log | alerts list with a badge |
| 10 | Completion audit and auto audit-and-retry | `session.audit` RPC | CLI | "Audit this chat" action |
| 11 | Procedures (SOPs): create, approve, pause, resume | `internal/automation` | tests only; Procedures tab can only list | full actions in Automation → Procedures |
| 12 | Routines | `overkill routine` | CLI; the palette promises routines but there is no tab | Automation → Routines tab |
| 13 | Agent behaviour config: personality, rewriter, auto-memory, compaction, fallback models, feature flags | `internal/config` | overwritten by the desktop template | Settings → Agent behaviour, written into the backend config |
| 14 | 14–20 panels reachable only from Ctrl+K in the team view (Workflows, PR agent, Remote runs, Security scan, Best of N, Fan out, Debate, Telemetry, Plugins…) | team.js | palette | grouped, collapsible sidebar sections; a palette in the chat view too |
| 15 | WhatsApp pairing and the HTTP bridge | `internal/gateway` | CLI | Gateways panel |
| 16 | Sync, share-as-link, ACP server, coordination webhooks, doctor backup/restore | various | CLI | Settings / Extensions & health |
| 17 | Auto-memory facts | `internal/automemory` | nowhere | Memory panel tab |

The per-area files list more (with file:line), plus code that looks dead or duplicated (`internal/flows`, the daemon job queue, session stash/retention/export, legacy `internal/slack`, DeepPlanner, `RunVariants`, `GenerateTitle`, `ContractDriver`).
