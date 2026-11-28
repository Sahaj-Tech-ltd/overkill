# Slash Commands

Type `/help` in-session for the live list. All commands below are available from the TUI prompt.

## Session

| Command | Description |
|---|---|
| `/new` | Fresh session |
| `/clear` | Clear chat history |
| `/compact` | Compress chat history |
| `/fork` | Fork from a past message |
| `/retry` | Resend last message |
| `/undo` | Remove last exchange |

## Navigation

| Command | Description |
|---|---|
| `/model` | Open model picker |
| `/sessions` | Switch session |
| `/theme` | Open theme picker |
| `/config` | Reconfigure provider |
| `/status` | Show provider, model, session |

## Tools

| Command | Description |
|---|---|
| `/mcp` | MCP server status |
| `/plugins` | Installed plugins |
| `/skills` | Manage skills |
| `/worktree` | Git worktrees |
| `/diff [path]` | Unified diff of uncommitted changes (staged, unstaged and untracked) against `HEAD`; a path narrows it. The desktop chat adds a Side by side toggle. Output is capped by `commands.diff_max_bytes`. |

## Planning

| Command | Description |
|---|---|
| `/plan` | Read-only plan mode: the agent writes a plan before any code |
| `/plan view` | List rendered plan HTML files |
| `/deepplan [folder]` (or `/plan deep`) | Map the workspace (or a folder in it) without a model call and write `<project>-deep-plan.md`, `<project>-architecture.mmd` and `<project>-deep-plan.html` to `<overkill home>/plans`; the reply lists the paths. `/build <plan.md>` executes the plan. Bounded by `commands.deep_plan_timeout_sec`. Desktop: chat palette or typed command (runs the `plan.deep` RPC, with buttons to open the files). TUI: Ctrl+K → Deep Plan. |
| `/build [plan.md]` | Auto mode executing a plan file |

## Utility

| Command | Description |
|---|---|
| `/stash <text>` | Save a draft to the stash (desktop: Ctrl+S or the Stash button saves the chat box; TUI: Ctrl+S) |
| `/stash list` | List stashed drafts |
| `/stash pop [n]` | Put draft n (default: newest) back in the chat box and remove it from the stash |
| `/btw <question>` | Ask a read-only side question with the chat's full context; the answer is not added to the history |
| `/btw promote` | Add the last side question and answer to the chat history |
| `/btw drop` | Discard the last side answer |
| `/snapshot [name]` | Save a git snapshot of the working tree (hidden ref, never your branch) |
| `/snapshots` | List this chat's git snapshots |
| `/rollback [N or hash]` | Restore snapshot N (0 = latest) or by hash; the previous state is snapshotted first |
| `/share` | Share session as public URL |
| `/sync` | Push/pull session sync |
| `/acp` | ACP server status |
| `/variant <models…> -- <prompt>` | Run one prompt on several models of the current provider in parallel; answers side by side with tokens, time and cost. Not added to the conversation. At most `commands.variant_max_models` models. |
| `/quit` | Exit |
