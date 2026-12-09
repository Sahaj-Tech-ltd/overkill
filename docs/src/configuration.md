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
| `acp` | `enabled`, `listen`, `allowed_origins`, `job_workers` (how many `/v1/jobs` jobs run at once, default 1) |
| `session` | `data_dir`, `auto_title`, `max_sessions` (keep at most this many top-level sessions; when a new session goes over, the oldest idle ones are written to `archive_dir` as JSON and removed from the session list; 0, the default, keeps all), `archive_dir` (default `<data_dir>/session-archive`) |
| `security` | `autonomy_level`, `bash_validators` (default true: shell and pty_shell commands go through the bash validator chain; injection syntax such as process substitution, IFS tricks and control characters is refused; flagged syntax and dangerous commands such as `rm -rf` or `curl | sh` are left to the approval flow and ask for approval under safety profiles that confirm dangerous commands) |
| `compaction` | `strategy` (`auto`: Seahorse DAG summaries with PostgreSQL, otherwise LCM; `seahorse`, `lcm`, `legacy`), `soft_trigger_percent`, `hard_trigger_percent`, `preserve_messages`, `max_summary_tokens`, `seahorse_depth_warning` (default 2: once Seahorse summaries are condensed this deep, the compacted history tells the model to expand stored nodes with memory_expand before asserting details) |
| `test_quality` | `enabled` (default true: after the agent writes a Go `*_test.go` file, the test-quality wall checks it for test functions and edge/error cases and reports weak tests back; source only, it runs no tests), `min_coverage` (0-1; the post-write check has no coverage profile, so this only adds a note), `require_tests`, `strict_mode` |
| `architecture_wall` | `enabled` (default true: the `wall_architecture` tool checks the files the agent passes it against the built-in rules: no `sql.Open` outside repository files, no hard-coded secrets, no sync handlers, unwrapped `return err`), `strict_mode` (violations block instead of warn), `rules_file` (extra rules, one per line as `id | description | regex | info|warning|block`; relative to the Overkill home) |
| `plugins` | `enabled` (default true: every runtime loads installed plugins), `dir` (default `<config dir>/plugins`), `disabled` (plugin names not started; the desktop Plugins switches write it), `max_restarts` (default 3 restarts of a crashing plugin before it stays stopped), `start_timeout_sec` (default 10: how long `overkill run` and gateway commands wait for plugins before the first turn), `context_max_chars` (default 8000: cap on plugin context added each turn), `context_timeout_ms` (default 2000 per plugin) |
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
| `drift` | `intent_enabled` (default `true`), `intent_max_files` (default `20000`), `instruction_files` (default `["AGENTS.md", "CLAUDE.md"]`), `behaviour_threshold` (default `2.0`), `behaviour_min_sessions` (default `5`) |

### Drift detectors

Two detectors share the `[drift]` section.

- **Plan versus codebase (intent drift).** After each turn of a desktop or server session, and on demand with `overkill drift check`, Overkill reads the session goal and plan, the enabled standing orders and the workspace's instruction files, picks out technology and structure commitments with fixed grammar rules ("no SQLite", "Go + Postgres only", "don't edit website/") and compares them with the repository: manifest dependencies (`go.mod`, `package.json`, `Cargo.toml`, `requirements*.txt`), file types, and new or changed files from git. There is no built-in list of technologies; the words come from the plan and the manifests. A forbidden thing that is present, or something new outside an "only" stack that the plan never names, becomes an `intent_drift` alert with its evidence, once. The first check of a workspace records a baseline under `OVERKILL_HOME/drift/intent`; `overkill drift check --rebaseline` accepts the current state. An accepted baseline decides what counts as new from then on, including uncommitted additions it already holds. How literally the rules read prose: a multi-word phrase after "no" keeps the words before its last noun ("no PostgreSQL service" rules out `postgresql`), a Go module answers to its repository name rather than its sub-packages, and indirect requirements are never reported as forbidden. `drift.intent_enabled` switches running sessions too. In the desktop, Alerts → **Check plan drift** runs it for the open workspace in the chat backend's home (the same standing orders, baseline and alerts as the per-turn check), the Alerts list shows alerts from that home and the CLI home, and Exclusives shows the last result.
- **Behaviour baseline.** Tool calls per turn, error count and session length are compared with a z-score baseline in `OVERKILL_HOME/drift/baseline.json`. It watches how the agent works, not what it builds.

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
