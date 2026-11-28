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
