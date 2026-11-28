# Plugins

Plugins extend Overkill with custom tools, slash commands, and lifecycle hooks. They run as subprocesses communicating over JSON-RPC 2.0 on stdio.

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
- **Hooks**: subscribed plugins receive `chat_message` (user and assistant), `tool_call`, `compact`, `error`, and `session_switch` (when an agent for a different session starts). Context providers add text to each turn, capped by `plugins.context_max_chars`.
- **Crashes**: a plugin that exits is restarted with backoff, up to `plugins.max_restarts` times. After that it stays stopped and shows as crashed; switching it off and on again gives it a fresh budget.
- **Config reads** (`host.config_get`) only return keys the manifest declares, only plain values, and never anything that can hold a credential (providers, the database URL, env and header maps, or keys naming a key, token, secret, password or credential).

The desktop Extensions dialog, Plugins tab, shows each plugin's state (running, starting, failed, crashed, disabled), tools, commands, hooks, restarts, last error and recent messages, with an on/off switch that applies at once and saves `plugins.disabled`. A newly installed plugin loads when the backend restarts. `plugins.enabled = false` turns plugin loading off everywhere.

## Reference plugins

- `examples/plugins/notes/` — adds a `notes` tool backed by a local file
- `examples/plugins/git-stats/` — adds a `git_stats` tool
