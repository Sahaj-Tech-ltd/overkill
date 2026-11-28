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
| `/diff <path>` | Unified diff (append `s` for side-by-side) |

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
| `/variant` | Compare prompt across models |
| `/quit` | Exit |
