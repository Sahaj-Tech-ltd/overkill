# Git in Overkill: graph, history, blame, PR inbox and more

Overkill's git tools are for you and for the agents it runs. They work in three places:

- **Desktop app**: the *Git graph & history* window. Open it from the team view's sidebar (under Source control), from the **Graph & history** button in Source control, or from **Blame** / **History** above a file's diff.
- **VS Code** (and Cursor or Windsurf): blame for the current line, a hover, and file and line history. All of it comes with the Overkill extension.
- **Agents and the terminal**: `overkill gitx …` on the command line. Claude Code and Codex sessions get the same read-only tools through `overkill tools-mcp`.

Everything runs `git` or the GitHub CLI (`gh`) on your computer. Nothing is ever pushed. Nothing is posted to GitHub unless you confirm it, and the only thing that can be posted is sharing a patch as a secret gist.

## Desktop: Git graph & history

The window works on the workspace. If the repository has other worktrees, a picker in the header lets you open any of them instead. Agent sessions that run in a worktree show up there too.

### Graph
- Every branch, remote branch and tag is drawn in coloured lanes. Badges mark stashes (on the commit they were made from), other worktrees (⧉) and the current branch (filled). Untick **All branches** to see only the current branch's history. **Show more** loads up to 2,000 commits. Use the arrow keys to move between commits.
- Select a commit to see its message, the files it changed (with a diff per file), and the pull request it came from. The PR is looked up through `gh`, or read from a subject like `Fix parser (#42)`.
- Commit actions:
  - **Explain**: a signed-in Claude account describes the change.
  - **Cherry-pick** and **Revert**: these run on a clean checkout. On a conflict they abort and nothing changes.
  - **New branch here** and **Tag**.
  - **Reset branch here**: only *keep*, *soft* or *mixed*. None of these can lose uncommitted work.
  - **Make patch** and **Copy hash**.
- **Explain this branch** sums up what the current branch does compared with its upstream (or `main`).

### Undo
The **Undo** button in the header names the last thing git did here, such as *Undo commit*, *Undo rebase* or *Undo checkout*. Before anything runs, it shows what will happen and which commits are affected.
- Undoing a commit or an amend keeps the changes staged.
- A merge, cherry-pick, rebase, reset, pull or revert is undone with `reset --keep`, which refuses to touch uncommitted work.
- A checkout goes back to the previous branch.
- Undo is itself recorded, so pressing Undo again redoes.

### File history and blame
- Pick a file (or click **Blame** / **History** next to a file anywhere in the window or in Source control).
- **Blame** shows who last changed each line, when, and the PR number. Lines you have not committed yet are marked. Click a name to see that commit.
- **History** lists every commit that touched the file, following renames.
- **Line history** narrows that to a range of lines (`git log -L`).

### Branches & worktrees
- **Worktrees:** every worktree of the repository, with:
  - its branch
  - how many uncommitted changes it has
  - how far it is ahead of or behind the base
  - which agent sessions are working in it
  
  If two worktrees change the same file, you get a warning, because that is a likely conflict later. **Start session here** opens a Claude Code or Codex session inside that worktree. You can also add a worktree on a new branch, open a worktree's graph, remove a worktree (it refuses while a session is open or there are uncommitted changes, unless you confirm), and prune worktrees whose folders are gone.
- **Branches and tags:** switch branches, check out remote branches, create branches, and delete branches. Deleting asks first if the branch has unmerged commits. Deleting a tag only removes it on this computer.

### Stashes
Stash your changes, with or without new files. **Write label** has an AI account name the stash for you. Then show, apply, pop or drop any stash. Dropping tells you the command that brings it back.

### Rebase
**Load commits** lists the commits since the base, oldest first. The base is your upstream or `main` unless you name another. For each commit you can move it up or down and pick **pick**, **reword**, **squash**, **fixup** or **drop**. Reword and squash take a new message.
- The rebase refuses merge commits and needs a clean checkout.
- It warns if commits are already pushed. Rewriting those means a force push, so you have to tick a box.
- On a conflict it aborts and nothing changes.
- **Undo** puts the branch back afterwards, and so does the backup ref `refs/overkill/rebase-backup`.

### PR inbox
One list of your open pull requests on GitHub, across every repository, fetched through `gh`:
- **Needs your review**
- **CI failing**
- **Changes requested**
- **Has conflicts**
- **Ready to merge**
- **Waiting on reviewers**
- **Drafts**
- **Assigned to you**

For each PR you can:
- open it on GitHub
- **Review with agent**, which starts a session that reads it with `gh` and reports back here without posting
- **Fix with agent** (your own PRs), which reads the failing checks and review comments, fixes them, and commits without pushing
- **Watch with PR agent**, which hands the PR to the existing PR agent so it keeps fixing red CI and answering reviews
- **Pin** it, or **Snooze** it for a day

Pins and snoozes are kept on this computer. Agent actions work for PRs in the workspace's own repository.

### Patches
Share work without pushing a branch.
- **Create a patch** from your uncommitted changes (new files included) or from a range of commits. It is saved in Overkill's data folder as a `.patch` file.
- **Check** tells you whether a patch applies here, without changing anything. **Apply** applies it, using a three-way merge where it can. You can also paste a patch someone sent you.
- **Share as secret gist** uploads the patch to a secret gist on your own GitHub account. It runs only after you confirm, and copies the link for you. Anyone with the link can read it.

### AI writing
These use the Claude Code account you already have signed in (Haiku, one prompt each):
- commit messages (already in Source control)
- PR titles and descriptions: **Write with AI** in Source control's pull-request form. It follows the repository's PR template if there is one.
- **Explain** a commit, **Explain this branch**
- stash labels

## VS Code

Once the Overkill extension is installed:
- The current line shows who changed it and when, at the end of the line, for example `You, 3 days ago · Fix parser (#42)`. The status bar shows the same.
- Hovering the line shows the full commit, a link to its PR on GitHub, and links to **Show commit**, **File history** and **Line history**.
- These commands are in the Command Palette (category *Overkill*) and in the editor's right-click menu:
  - **File history**: pick a commit to see its diff
  - **Line history**: for the selected lines
  - **Show commit**
  - **Copy commit hash**
  - **Toggle line blame**
- The setting `overkill.lineBlame.enabled` turns the line blame off and on.

It runs `git` locally and works without the desktop app. Blame is off in Restricted Mode.

## For agents and the terminal

`overkill gitx` gives the same answers as plain text, or as JSON with `--json`:

```
overkill gitx history [path] [--line 10,20] [--author name] [--grep text] [--since date] [--ref r] [--follow] [-n 30]
overkill gitx blame <path> [--line 10,20] [--rev r]
overkill gitx show [rev] [--max-patch bytes]
overkill gitx branch [--base main] [--max-diff bytes]
overkill gitx inbox
```

Every subcommand also takes `-C <dir>` (the repository; the default is the current folder) and `--json`.

Claude Code and Codex sessions started by Overkill get these read-only MCP tools through `overkill tools-mcp`:

| Tool | Answers |
|---|---|
| `git_history` | Commits for the repo, a file or a line range, with author, date and PR number |
| `git_blame` | Who last changed each line of a file (or a range), with PR numbers |
| `git_show_commit` | One commit: message, changed files with line counts, and the diff (truncated) |
| `git_branch_summary` | What the current branch adds over its base: commits, changed files and the diff. Useful for explaining a branch or writing a PR |
| `pr_inbox` | The same PR inbox groups as the desktop, through `gh` |

None of them change the repository.

## Safety notes

- Branch names, refs and paths are checked before they reach git, so nothing can be read as an option.
- History-rewriting actions (rebase, reset, undo) refuse to run on uncommitted work, or keep it safe, and every one of them can be undone.
- Nothing pushes. Creating PRs and pushing stay in Source control, as before.
- Only GitHub links open from the window.
