# Overkill as an ACP agent (Zed, JetBrains, T3 Code)

`overkill acp stdio` runs Overkill's own agent behind Zed's
**Agent Client Protocol** (ACP): JSON-RPC 2.0, one JSON object per line, on the
process's stdin and stdout. Any ACP client can launch it as a custom agent:
Zed, JetBrains IDEs (AI Assistant) and T3 Code.

> Two different "ACP"s live under `overkill acp`:
>
> | Command | Protocol | Transport |
> |---|---|---|
> | `overkill acp stdio` | Zed's **Agent Client Protocol** (editor ↔ agent) | stdio |
> | `overkill acp serve` / `token` / `ping` | IBM's **Agent Communication Protocol** (agent ↔ agent) | HTTP + SSE |
>
> They share a name only. `acp serve` is unchanged by the stdio agent.

## What the editor gets

The stdio agent uses the same runtime as the desktop app, the TUI and
`overkill run`: the configured providers and models, the default tool set for
the session's workspace, safety profile (`user.yaml`), autonomy modes,
checkpoints, plans and session persistence. Nothing about the agent is
specific to ACP.

- **Workspace.** The `cwd` the editor sends with `session/new` becomes the
  session's workspace root (file tools, shell working directory, `CLAUDE.md` /
  instructions lookup, git chips).
- **Model provider.** Comes from Overkill's `config.toml`, as for every other
  Overkill run. If none is configured, `initialize` and `session/new` still
  work and `session/prompt` fails with an error that names the config file and
  shows a provider block to add (or run `overkill setup`).
- **Sessions.** Stored in PostgreSQL when `DATABASE_URL` / `database_url` (or
  the managed local database) is configured, otherwise as JSON files in
  `<overkill home>/acp-sessions/`. Either way the editor can list and reload
  past sessions after restarting the agent.
- **Logs.** stdout carries protocol frames only. Logs and config warnings go to
  stderr (`-v` for debug logs, `-q` for errors only).

## Setup

Make sure Overkill works on its own first: `overkill config` should show a
provider and `overkill run "hello"` should answer. Then point the editor at the
binary with the arguments `acp stdio`. Use the full path to the executable
(`overkill.exe` on Windows); these clients start the agent without a shell.

### T3 Code

Add a custom local ACP agent. In the provider settings choose
**ACP Registry → ACP source: Local command** and set the executable to the
Overkill binary. The arguments field is not shown in the form; set it in the
T3 Code settings JSON:

```json
{
  "providerInstances": {
    "acpRegistry_overkill": {
      "driver": "acpRegistry",
      "displayName": "Overkill",
      "config": {
        "source": "local",
        "commandPath": "C:\\Users\\you\\AppData\\Local\\Programs\\overkill\\overkill.exe",
        "commandArgs": ["acp", "stdio"]
      }
    }
  }
}
```

T3 Code offers ACP protocol version 2; Overkill answers with version 1, which
T3 Code accepts and drives through its v1 code path.

### Zed

In `settings.json`:

```json
{
  "agent_servers": {
    "Overkill": {
      "type": "custom",
      "command": "/usr/local/bin/overkill",
      "args": ["acp", "stdio"],
      "env": {}
    }
  }
}
```

Older Zed builds do not know `"type"`; drop that line there. Open the agent
panel and start a new **Overkill** thread.

### JetBrains IDEs

AI Assistant reads custom agents from `~/.jetbrains/acp.json`
(`%USERPROFILE%\.jetbrains\acp.json` on Windows):

```json
{
  "agent_servers": {
    "Overkill": {
      "command": "/usr/local/bin/overkill",
      "args": ["acp", "stdio"],
      "env": {}
    }
  }
}
```

### Environment

Pass anything Overkill normally reads from the environment through the
client's `env` block, for example `OVERKILL_HOME` (alternate config directory),
`DATABASE_URL`, or provider keys referenced as `env:NAME` in `config.toml`.

## Modes and models

`session/new` and `session/load` return the modes both as `modes`
(`session/set_mode`) and as a `mode` config option (`session/set_config_option`),
and the models as `models` (`session/set_model`) and a `model` config option.
Clients use whichever they support.

| Mode | Overkill level | Behaviour |
|---|---|---|
| `supervised` (Ask) | supervised | asks before edits, commands and other medium/high-risk tools |
| `safe` | safe | asks before every tool call, reads included |
| `plan` | plan | read-only: write-like tools are refused |
| `yolo` | yolo | asks only for dangerous shell commands (`rm -rf`, `git push`, `curl … \| sh`, …) |
| `auto` | auto | never asks; self-evaluates the result |

A session starts in `security.autonomy_level` from the config (default
`supervised`). A configured `readonly` (or `full`) level is shown as an extra
mode and cannot be lifted from the editor. Typing `/safe`, `/plan`, `/yolo`,
`/auto` or `/build` in a prompt switches mode too, and the agent reports the
change with `current_mode_update`.

Model IDs are `<provider name>/<model id>` for every model of every configured
provider. Switching applies to the next turn and is saved on the session.

## Permissions

Whenever Overkill's approval policy asks (see the modes above, plus anything
the `user.yaml` safety profile requires), the agent sends
`session/request_permission` with the tool call (title, kind, raw input, file
location and, for file writes and edits, a diff) and waits for the answer:

| Option | Effect |
|---|---|
| `allow_once` | run this call |
| `allow_always` | run it and stop asking for this tool in this session (dangerous shell commands still ask) |
| `reject_once` | refuse this call; the model sees the refusal and continues |
| `reject_always` | refuse this tool for the rest of the session without asking again |

A cancelled request (or `session/cancel`) counts as a refusal. Agent questions
from the `ask_user` tool are shown the same way, one option per choice.

## Protocol coverage

| Method / update | Status |
|---|---|
| `initialize` | done: protocol version 1 (v2 offers negotiate to 1), `loadSession`, image + embedded-context prompts, `authMethods: []` |
| `authenticate` | accepted as a no-op (no auth methods are advertised) |
| `session/new` | done: `cwd` is the workspace; returns modes, models, config options |
| `session/load` | done: replays history (user and agent messages, tool calls with results) before responding |
| `session/resume` | done: like load without replay |
| `session/list` | done: filtered by `cwd`, paged by cursor |
| `session/close` | done: releases the session's agent and workspace runtime |
| `session/prompt` | done: text, images, embedded text resources, resource links (`@path`); stop reasons `end_turn`, `cancelled`, `refusal`, `max_turn_requests` |
| `session/cancel` | done: cancels the running turn and pending permission requests |
| `session/set_mode`, `session/set_model`, `session/set_config_option` | done |
| `session/request_permission` (agent → client) | done |
| `agent_message_chunk`, `tool_call`, `tool_call_update` (status, content, diff, locations, raw input/output), `plan`, `available_commands_update`, `current_mode_update`, `config_option_update` | done |
| `agent_thought_chunk` | wired; no current Overkill provider streams reasoning, so it is rarely sent |
| MCP servers in `session/new` | stdio servers start per session and their tools join that session's tool registry; HTTP/SSE servers are skipped (`mcpCapabilities` advertises neither) |
| `fs/*`, `terminal/*` (client-side tools) | not used: Overkill runs its own file and shell tools in the workspace |
| `max_tokens` stop reason | not reported: providers do not surface a length stop to the agent loop |
| Audio prompts, `session/fork`, `session/delete`, ACP v2 methods (`state_update`, providers, elicitation) | not supported |
| Free-text `ask_user` questions | answered as dismissed (ACP has no free-text prompt) |

## Troubleshooting

- **The editor shows a JSON parse error at startup.** Something wrote to
  stdout before the agent started. Run the command by hand:
  `echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}' | overkill acp stdio`
  should print exactly one JSON line.
- **"no model provider is configured".** Add a provider to the `config.toml`
  named in the message (the client's `env` may set a different
  `OVERKILL_HOME`), or run `overkill setup`.
- **Turns never ask for permission.** The session is in `auto` or `yolo` mode,
  or `security.autonomy_level` is set to one of them.
