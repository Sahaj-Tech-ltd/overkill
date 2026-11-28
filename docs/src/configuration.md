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
| `plugins` | `enabled` (default true: every runtime loads installed plugins), `dir` (default `<config dir>/plugins`), `disabled` (plugin names not started; the desktop Plugins switches write it), `max_restarts` (default 3 restarts of a crashing plugin before it stays stopped), `start_timeout_sec` (default 10: how long `overkill run` and gateway commands wait for plugins before the first turn), `context_max_chars` (default 8000: cap on plugin context added each turn), `context_timeout_ms` (default 2000 per plugin) |
| `mcp.servers.<name>` | `command`, `args` |
| `ui` | `theme` |

Provider env vars (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, etc.) are auto-detected and substituted into `${...}` placeholders.

## Validation

```sh
overkill doctor    # self-check all subsystems
overkill doctor --fix   # auto-fix common issues
```
