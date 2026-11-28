# Git features plan (inspired by GitKraken and GitLens)

Date: 2026-11-26. Branch `feat/git-features`.

We read GitKraken's public product pages and docs (gitkraken.com home, AI, CLI, Launchpad, Cloud Patches and pricing pages, the GitKraken Desktop and GitLens help, the MCP tools reference, and the GitLens changelog for Sep–Nov 2026). Nothing was downloaded. These are ideas only: no names, art, branding or code are copied, and every feature below is our own design built on `git` and `gh`.

## What they offer

- **GitKraken Desktop:** a commit graph that also shows commits made by agents. Interactive rebase, cherry-pick, stash, file history, blame, and undo/redo. Worktrees, including one WIP row per worktree in the graph. An Agent Sessions view (2026) that starts a coding agent in a fresh worktree. Stacked PRs. Conflict prevention. AI writes commit messages, PR titles and descriptions, and stash messages. It also explains a commit or a branch, composes or recomposes commits, and resolves conflicts automatically.
- **GitLens:** current-line and whole-file blame, hovers, CodeLens, heatmap, revision navigation, the commit graph (with compare, compose and natural-language search), Launchpad, Start Work and Start Review, Code Suggest, Cloud Patches, Visual History, worktree scoping, and AI Auto-Rebase.
- **CLI (`gk`):** work items that run start → AI commit → push → AI PR → end across the repos in a workspace.
- **MCP server:** git tools (commit, blame, branch, worktree, stash) and Launchpad, start-work and start-review for agents.
- **Launchpad:** one inbox of PRs across repos, with pin/snooze and CI and review state. **Cloud Patches:** share changes through a link, with no branch or PR.

## Ranked list for Overkill

"Have it?" was checked against `desktop/src/git-panel.cjs`, the Source control dialog in `team.js`, `pr-watch.cjs`, `worktrees.cjs`, `snapshots.cjs`, `ide/vscode` and `docs/CODEBASE_MAP.md`.

| # | Feature | What it does for the user (human or agent) | Have it? | Call |
|---|---|---|---|---|
| 1 | Commit graph with branches, tags, remotes, stashes and worktrees | See where every branch, agent worktree and tag sits, and click a commit to see its files and diff | No. Source control lists only the last 5 commits | **Build** (desktop) |
| 2 | Blame and file/line history (who, when, which PR) | Answer "why is this line like this?" without leaving the app or the editor | No | **Build** (desktop + VS Code + agent tool) |
| 3 | PR inbox across repos | One list: PRs waiting for your review, your PRs with failing CI, changes requested, ready to merge, drafts. Hand any of them to the PR agent | Partial. The PR agent watches one PR or repo at a time and has no inbox | **Build** (desktop + CLI + agent tool) |
| 4 | Undo the last git action | Undo a commit, amend, merge, reset, cherry-pick, rebase or checkout in one click, with a preview of what will happen | No. `snapshots.cjs` undoes agent file edits, not git operations | **Build** |
| 5 | Cherry-pick, revert, branch, tag and stash actions | Do the common history operations from the graph instead of a terminal | No (stash exists only inside the Go `git` tool) | **Build** |
| 6 | Visual interactive rebase | Reorder, reword, squash, fixup or drop commits before a PR; refuses pushed or merge commits and aborts cleanly on conflict | No | **Build** |
| 7 | AI PR title and description, explain commit, explain branch, stash message | The writing is done for you by the Claude account you already have signed in | Partial. Only commit messages (`git.draftMessage`) | **Build** |
| 8 | Worktree manager tied to agent sessions | Every worktree of the repo, which session owns it, whether it is dirty or ahead; add, remove, prune | Partial. Per-session status, merge and remove only | **Build** |
| 9 | Git tools for agents (`git_history`, `git_blame`, `git_show_commit`, `git_branch_summary`, `pr_inbox`) | Claude Code and Codex sessions can ask history questions through `overkill tools-mcp` instead of parsing `git log` output | No. tools-mcp drops the `git` tool, and it has no blame or history tool | **Build** (Go) |
| 10 | Share a patch without pushing | Export the working changes or a commit range as a `.patch`, apply one with a dry-run check, or upload it as a secret gist only after an explicit confirmation | No | **Build** (local first; gist only with consent) |
| 11 | Commit composer (AI splits working changes into several commits) | Clean history from a messy working tree | No | Skip for now: it needs hunk-level staging and a review UI; the next candidate after this round |
| 12 | AI conflict resolution / auto-rebase | Resolve conflicts the model is sure about | Partial: the PR agent already hands conflicts to an agent session | Skip: agents already do this in a session, where the person can watch it |
| 13 | Conflict prevention across worktrees | Warn when two agent worktrees edit the same files | No | Later. The worktree list shows each worktree's changed files, which is a first step |
| 14 | Multi-repo workspaces, Start Work from an issue | Group repos and start a branch from an issue | Partial (hub sessions start from a prompt) | Skip: the PR inbox covers the cross-repo view |
| 15 | Code Suggest, cloud-hosted patches, Visual History heatmap | Server-side review suggestions, links, timeline charts | No | Skip: these need a hosted service, or have low value next to blame and history |
| 16 | Agent sessions in worktrees | A coding agent in its own worktree with live status | **Yes.** Hub sessions with `worktree: true`, best-of and fan-out | Keep. The worktree manager (8) links to it |

## Where it lives

- Desktop main process: `desktop/src/git-graph.cjs` (graph, history, blame, actions, rebase, undo, patches, AI) and `desktop/src/pr-inbox.cjs` (the inbox, through `gh api graphql`). These are new modules. The shared files only get appended lines: registration in `main.cjs`, one `gitx` line in `preload.cjs`, and a script and a stylesheet in `index.html`.
- Desktop UI: `desktop/src/git-graph.js` and `git-graph.css`, a new "Git graph & history" dialog. It opens from the sidebar, from Source control and from a file's diff.
- Go: `internal/gitinsight` (history, blame, show, branch summary, PR inbox), the agent tools in `internal/tools/git_insight.go`, and the CLI `overkill gitx` in `cmd/overkill/gitx_cmd.go`.
- VS Code: `ide/vscode/git-blame.js`: current-line blame, a hover with the commit and its PR, and file and line history.

User guide: [git-features.md](git-features.md).
