# Context engines

Five engines feed extra context into every model request. They run in every
runtime that builds an Overkill agent: `overkill run`, the TUI, `overkill
serve`, the desktop chat backend (`desktop-server`),
the daemon's gateways and the standalone gateways (`discord`, `telegram`,
`slack`, `matrix`, `mattermost`, `signal`, `bridge`, `web`). The wiring lives
in `cmd/overkill/context_engines.go`; the agent hooks in
`internal/agent/context_engines.go` and `internal/agent/harness_digest.go`.

Every switch is a config key with a default. In the desktop app they are the
checkboxes under **Settings → Agent behaviour** (written into the chat
backend's `config.toml` on every connect) and, for prompt compression, the
**Exclusives → Caveman mode + prompt compression** switch. `config.update`
accepts the boolean keys, which then apply to chats created afterwards.

## Prompt compression

When the context budget is nearly used up, the assembled system prompt is
sent to a cheap model to strip filler. Scoped instructions, standing orders
and harness notes are appended after compression and always reach the model
verbatim. The compressed prompt is cached per turn (one call per distinct
prompt). Streaming clients get a `prompt_compressed` status, shown as a chip.

Off by default: it costs a model call on those turns and rewrites tool and
safety guidance lossily. Caveman directives (curt/blunt/caveman at 50/65/80%)
are always on regardless.

| Key | Default | Meaning |
|---|---|---|
| `compaction.prompt_compress` | `false` | turn compression on |
| `compaction.prompt_compress_trigger` | `0.7` | budget utilization (0-1) that starts it |
| `compaction.prompt_compress_min_saving` | `0.3` | minimum fraction saved for the result to be used |
| `compaction.prompt_compress_min_tokens` | `500` | skip shorter prompts (estimated tokens) |
| `compaction.prompt_compress_max_tokens` | `4096` | cap on the compressor's output |
| `compaction.prompt_compress_timeout_sec` | `8` | deadline for one call |
| `compaction.prompt_compress_model` | `""` | compressor model; empty uses `compaction.model`, then the provider's cheapest |

## Reflexion notes

After a failed tool call the failure is classified (heuristic, no model
call) and a short system note ("what went wrong, what to try") is added
before the next model call. Streaming clients get a `reflexion` status chip.

| Key | Default | Meaning |
|---|---|---|
| `reflexion.enabled` | `true` | add reflexion notes |
| `reflexion.max_notes_per_turn` | `2` | cap per tool batch |

## Harness notes (harness-event digest)

Events the model would not otherwise see are collected, deduplicated,
bounded and put into the next request's system prompt as a `HARNESS NOTES`
block. A turn carries its notes for all of its steps; the next user turn
starts clean. Streaming clients get a `harness_digest` status chip ("2
harness notes added to context: …"). `/harness` shows what is waiting.

Default event kinds: `red_team_recommended`, `auto_compacted`, `compact`,
`pre_compact_done`, `auto_compact_failed`, `pre_compact_failed`,
`behavioral_flag` (truth-source check), `diagnostic_suggestion`, `recovery`,
`verification` (failed post-write checks only). Events that describe one
action (`compact` followed by `auto_compacted` or `pre_compact_done`) yield a
single note. Pending journal alerts
(task completions, pattern and frustration signals, delegation failures)
raised during the session are added too, as is the completion of a
`/introspect regenerate` run.

Ouroboros runs only as the model-invoked `wall_ouroboros` tool, so its
findings already arrive as that tool's result; the digest carries the
red-team recommendation that prompts the call. The red-team test generator
(`internal/agent/red_team.go`) has no production caller, so it produces no
events to forward.

| Key | Default | Meaning |
|---|---|---|
| `harness_digest.enabled` | `true` | collect and inject notes |
| `harness_digest.max_items` | `8` | notes per turn (oldest dropped first) |
| `harness_digest.max_chars` | `1500` | cap on the rendered block |
| `harness_digest.dedupe_window_sec` | `600` | suppress an identical note re-raised within this window |
| `harness_digest.kinds` | built-in list | override the event kinds |
| `harness_digest.journal_alerts` | `true` | include journal alerts |

## Standing orders

Enabled standing orders (`<home>/standing-orders.jsonl`) are added verbatim
to every system prompt. The file is shared between processes and re-read
when it changes, so orders edited in the desktop panel or the CLI reach
running sessions on their next request.

Manage them with `/orders` (`add <text>`, `on|off|rm <n>`) in any chat, the
TUI palette (**Standing Orders**), the desktop **Team → Memory → Standing
orders** tab (choose the chat agent's home or the CLI/daemon/tools home), or
`overkill orders list|add|set|toggle|rm`.

| Key | Default | Meaning |
|---|---|---|
| `standing_orders.inject` | `true` | add enabled orders to every prompt |
| `standing_orders.max_chars` | `4000` | cap on the injected block |

## Knowledge introspection

Per-workspace notes in `<home>/introspection/<workspace>-<hash>/`:

- `CODEBASE.md`: layout, key packages and entry points, written by the model
  from a bounded structural scan plus the README (no provider: the scan itself).
- `ARCHITECTURE.md`: components and decisions, from the README, the docs
  outline and the scan.
- `KNOWN_ISSUES.md`: open problems from TODO/FIXME/HACK/XXX/BUG markers
  (file:line kept).
- `MODEL_CARD.md`: the provider's listed models (context window, output
  limit, prices, capabilities), rendered from real metadata with no model call.

The agent reads them with the `overkill_introspect` tool (added to every
agent, gateways included, pointed at the same per-workspace folder), and a short prompt
section lists which notes exist (with the head of `CODEBASE.md`). Regenerate
with `/introspect regenerate [codebase|architecture|issues|model|all]` (runs
in the background; the agent gets a harness note when done), the TUI palette
(**Regenerate Introspection Notes**), or `overkill introspect [--all]
[--workspace DIR]`.

| Key | Default | Meaning |
|---|---|---|
| `introspection.inject` | `true` | add the notes section to the prompt |
| `introspection.prompt_max_chars` | `1500` | cap on that section |
| `introspection.max_input_chars` | `24000` | repository material sent for one note |
| `introspection.max_files` | `2000` | source files the scanner reads |
| `introspection.max_todo_matches` | `80` | TODO/FIXME lines collected |
| `introspection.timeout_sec` | `300` | deadline for one regeneration run |
| `introspection.model` | `""` | generation model; empty uses the provider's cheapest |
