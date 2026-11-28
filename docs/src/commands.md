# Slash Commands

## In chat (desktop and terminal UI)

The agent itself handles these, so they work wherever you chat with Overkill's own agent (`internal/agent/slash_commands.go`). The desktop composer suggests them as you type `/`.

| Command | Description |
|---|---|
| `/safe` | Ask before every tool call |
| `/yolo` | Ask only for dangerous commands |
| `/auto` | Never ask; the agent checks its own work |
| `/plan` | Read-only mode: write a plan first (safe mode plus the spec driver) |
| `/plan view` | List rendered plans |
| `/build <plan file>` | Run a plan file in auto mode |
| `/think` | Toggle tool preambles and one-by-one mode |
| `/compact` | Compact this chat's history now |

The desktop adds `/goal set <objective>`, `/goal complete`, `/goal blocked`, `/goal pause`, `/goal resume`, `/goal clear` and `/doom`.

## Terminal UI command palette

The palette lists: Dashboard (Ctrl+G), Switch Model, New Session, Switch Session, Settings (Ctrl+,), Keyboard Shortcuts, Quit, Emergency Stop, Steer Agent, Fork Session, Undo Last Exchange, Retry Last Message and the four themes (`tui/src/commands/builtin.ts`).

## From the command line

Some things that used to be listed here as slash commands are CLI commands instead:

| Command | Description |
|---|---|
| `overkill share` | Render a session as HTML and upload it to a paste service |
| `overkill sync` | Push or pull session state to the configured remote backend |
| `overkill acp` | Agent Communication Protocol server |
| `overkill plugin list` | Installed plugins |
| `overkill skill list` | Installed skills |
| `overkill worktree` | Parallel-agent git worktrees |
| `overkill drift check` | Compare the plan, goal, standing orders and AGENTS.md with the repository |

There is no `/stash`, `/variant` or `/diff` command. A session stash store (`internal/session/stash.go`) and a multi-model runner (`Agent.RunVariants`) exist in the code but nothing calls them yet. For diffs, the desktop Git panel shows a unified diff per changed file.
