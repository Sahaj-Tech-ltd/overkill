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

Provider env vars (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, etc.) are auto-detected and substituted into `${...}` placeholders.

## Validation

```sh
overkill doctor    # self-check all subsystems
overkill doctor --fix   # auto-fix common issues
```
