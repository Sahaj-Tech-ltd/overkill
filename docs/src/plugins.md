# Plugins

Plugins are meant to extend Overkill with custom tools, slash commands, and lifecycle hooks. They run as subprocesses communicating over JSON-RPC 2.0 on stdio.

> **Status.** `overkill plugin install`, `list`, `remove` and `doctor` work (`doctor` starts the plugin and checks its handshake). Plugins are **not yet loaded into agent sessions**: no session builds the plugin manager (`internal/plugin/manager.go`), so a plugin's tools, slash commands and hooks do not reach the agent. The desktop extensions inventory lists discovered plugins.

## Quick example

```go
p := sdk.New(sdk.Manifest{Name: "hello", Version: "0.1.0"})
p.OnTool("greet", func(ctx context.Context, args json.RawMessage) (any, error) {
    return map[string]string{"text": "hi!"}, nil
})
p.Run()
```

## Install

```sh
overkill plugin install https://github.com/you/your-overkill-plugin
```

Plugins live in `~/.overkill/plugins/<name>/`. A Go SDK is available at `examples/plugins/sdk-go/`.

## How plugins run

Every Overkill runtime that runs an agent loads the enabled plugins: the desktop and TUI backends, `overkill serve`, ACP, the daemon, `overkill run` and the gateway commands (Discord, Slack, Telegram, Matrix, Mattermost, Signal, bridge, web).

- **Tools** a plugin registers join each session's tool registry as `plugin:<plugin>:<tool>`, with the plugin's description, argument schema and risk level. A declared risk can raise the approval level, never lower it below Overkill's own classification. Tools of a stopped plugin drop out of the list.
- **Commands** work in the chat as `/<id>` (or `/<plugin>:<id>` when two plugins use the same id). The reply shows the command's text result and any toasts the plugin sent. The desktop lists them in the `/` hint and the Ctrl+K palette. Built-in commands always win.
- **Hooks**: subscribed plugins receive `chat_message` (user and assistant), `tool_call`, `compact` (every compaction, with token counts before and after), `error` (agent errors, recoveries, blocked tool calls and failed compactions), and `session_switch` (when an agent for a different session starts). Events are queued and delivered off the agent loop, so a slow plugin never holds up a turn; when the queue is full, events are dropped. Context providers add text to each turn, capped by `plugins.context_max_chars`.
- **Crashes**: a plugin that exits is restarted with backoff, up to `plugins.max_restarts` times. After that it stays stopped and shows as crashed; switching it off and on again gives it a fresh budget.
- **Config reads** (`host.config_get`) only return keys the manifest declares, only plain values, and never anything that can hold a credential (providers, the database URL, env and header maps, or keys naming a key, token, secret, password or credential).

The desktop Extensions dialog, Plugins tab, shows each plugin's state (running, starting, failed, crashed, disabled), tools, commands, hooks, restarts, last error and recent messages, with an on/off switch that applies at once and saves `plugins.disabled`. A plugin installed from that tab loads right away: installing, removing and the Refresh button rescan the plugins folder (`plugins.status` with `{"rescan": true}`). A plugin copied into the folder by hand loads on the next Refresh or backend start. Gateway commands and `overkill run` load what is installed when they start. `plugins.enabled = false` turns plugin loading off everywhere.

## Reference plugins

- `examples/plugins/notes/` — adds a `notes` tool backed by a local file
- `examples/plugins/git-stats/` — adds a `git_stats` tool
