# Configuration

Config lives at `~/.overkill/config.toml` (or `%LOCALAPPDATA%\overkill\config.toml` on Windows).

## Example

```toml
[agent]
default_model = "anthropic/claude-sonnet-4-5"
max_tokens    = 8192
temperature   = 0.2

[providers.anthropic]
type    = "anthropic"
api_key = "${ANTHROPIC_API_KEY}"

[providers.openai]
type    = "openai"
api_key = "${OPENAI_API_KEY}"

[providers.ollama]
type     = "ollama"
base_url = "http://localhost:11434"

[sync]
backend = "s3"
bucket  = "my-overkill-sessions"
region  = "us-east-1"

[acp]
enabled = true
addr    = "127.0.0.1:7777"

[mcp.servers.fs]
command = "npx"
args    = ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]

[ui]
theme = "catppuccin-mocha"
```

## Config sections

| Section | Keys |
|---|---|
| `agent` | `default_model`, `max_tokens`, `temperature` |
| `providers.<name>` | `type`, `api_key`, `base_url` |
| `sync` | `backend` (`s3`, `git`, `file`), `bucket`, `region` |
| `acp` | `enabled`, `addr` |
| `mcp.servers.<name>` | `command`, `args` |
| `ui` | `theme` |
| `session` | `auto_title` (default `true`: after the first exchange a model writes a 3-7 word title; off or on failure the first message, truncated, stays the title; a title given at creation or on fork is never replaced), `title_model` (default empty: the provider's cheapest priced model, then the session model), `title_timeout_sec` (default `20`) |
| `commands` | `deep_plan_timeout_sec` (default `900`), `variant_max_models` (default `4`; each model is one paid completion), `diff_max_bytes` (default `200000`) |
| `compaction` | `prompt_compress` and `prompt_compress_*` (see [context engines](../context-engines.md)) |
| `reflexion` | `enabled`, `max_notes_per_turn` |
| `harness_digest` | `enabled`, `max_items`, `max_chars`, `dedupe_window_sec`, `kinds`, `journal_alerts` |
| `standing_orders` | `inject`, `max_chars` |
| `introspection` | `inject`, `prompt_max_chars`, `max_input_chars`, `max_files`, `max_todo_matches`, `timeout_sec`, `model` |
| `git_snapshots` | `enabled` (default `true`): automatic snapshot before file-changing tools; `keep` (default `50`): snapshots kept per chat |
| `autocommit` | `test_pass`, `build_green`, `lint_clean`, `patch_applied` (all default `false`); `timeout_seconds` (default `30`) |
| `btw` | `max_tool_rounds` (default `8`); `max_answer_tokens` (default `0` = the chat's own limit) |
| `stash` | `max_entries` (default `100`); `max_entry_characters` (default `64000`) |

Provider env vars (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, etc.) are auto-detected and substituted into `${...}` placeholders.

## Validation

```sh
overkill doctor    # self-check all subsystems
overkill doctor --fix   # auto-fix common issues
```

## Session tools

```toml
[git_snapshots]
enabled = true   # snapshot the working tree before tools that can change files
keep = 50        # snapshots kept per chat; older refs are deleted

[autocommit]     # autocommit_stage tool: commit on the CURRENT BRANCH per stage
test_pass = false
build_green = false
lint_clean = false
patch_applied = false
timeout_seconds = 30

[btw]
max_tool_rounds = 8     # read-only tool rounds a /btw side question may use
max_answer_tokens = 0   # 0 = the chat's own max tokens

[stash]
max_entries = 100
max_entry_characters = 64000
```

**Git snapshots** are commit objects stored under the hidden ref namespace
`refs/overkill/snapshots/<chat>/` in the workspace's own repository. They are
built in a private index (`<git-dir>/overkill/`), so HEAD, the branch, the
index and `git stash` are never touched and nothing shows up in `git log` of a
branch. Ignored files are neither captured nor changed. `/snapshot [name]`,
`/snapshots` and `/rollback N|hash` work in any chat whose folder is a git
repository; `enabled` only controls the automatic snapshots. Every rollback
first snapshots the current state, so it can be undone with another
`/rollback`. When the chat's folder is a subdirectory of a repository, only
that folder is captured and restored; a rollback never changes files elsewhere
in the repository. Outside a git repository no snapshots are taken (the file
checkpoints still are). The desktop Checkpoints dialog lists and restores
them.

**Autocommit stages** make real commits (`git add -A && git commit`) on the
chat's current branch when the agent reports the stage with the
`autocommit_stage` tool, so they are off until you switch them on. The desktop
Exclusives panel (Session Tools section) and the TUI Settings → Config tab
switch each stage; the change applies to open chats immediately.
