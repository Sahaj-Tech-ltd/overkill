# Overkill for VS Code

Connects VS Code, and forks such as Cursor or Windsurf, to the Overkill desktop app.

- Your current selection, diagnostics and open files go to the desktop. The desktop can add the selection to a prompt as an `@selection` block.
- The desktop can open a file at a line, or show a proposed change as a diff editor. You accept or reject the change from a notification, and the desktop then writes the file.
- **Overkill: Send selection to session** sends the selected code to the active session.
- **Overkill: Ask about this file** asks a question about the current file. It is also in the editor and Explorer context menus.
- **Overkill: Connect** connects now, or shows which desktop you are connected to.
- A status-bar item shows `Overkill` with a plug icon when connected. Click it to connect.

It reconnects by itself when the desktop restarts.

## Line blame and history

These work without the desktop. They run your local `git` and send nothing anywhere.

- **Line blame:** the end of the current line shows who last changed it, when, and the commit subject, for example `You, 3 days ago · Fix parser (#42)`. The status bar shows the same text. Click it to open the commit. Lines you have not committed yet show `You · Uncommitted changes`, and unsaved edits are taken into account.
- **Hover** over that line for the full commit: hash, author, date and message. For a `github.com` remote it also links the pull request (from `(#123)` or `Merge pull request #123` in the subject) and the commit page. Links at the bottom run the commands below.
- **Overkill: File history** lists the commits that changed the current file, following renames. Pick one to see its change as a diff against its parent. It is also in the editor and Explorer context menus.
- **Overkill: Line history** does the same for the selected lines (`git log -L`). It uses the saved file's line numbers.
- **Overkill: Show commit** opens the full commit (`git show --stat --patch`) as a read-only diff. **Overkill: Copy commit hash** copies the hash of the current line's commit.
- **Overkill: Toggle line blame** turns the end-of-line text and status bar item on or off. It sets `overkill.lineBlame.enabled` (default `true`).

Blame skips files outside a git repository, untracked files, files over 1 MB, and non-file editors. It is off in Restricted Mode.

Tests: `npm test` in this folder, or `node --test "ide/vscode/test/*.test.js"` from the repository root. They need `git` on the PATH but not VS Code.

## Install

The extension is plain JavaScript with no build step and no dependencies. Install it from this folder. Packaging a `.vsix` would need `vsce`.

- **Recent VS Code:** run **Developer: Install Extension from Location…** from the Command Palette and pick this `ide/vscode` folder. Forks built on a recent VS Code should have the same command; if yours does not, use the next option.
- **Any version:** copy or link this folder into the extensions folder as `overkill.overkill-ide-0.1.0`, then reload the window:
  - VS Code: `~/.vscode/extensions/`
  - Cursor: `~/.cursor/extensions/`
  - Windsurf: `~/.windsurf/extensions/`

  On Windows you can link instead of copying, from PowerShell:
  `New-Item -ItemType Junction -Path "$HOME\.vscode\extensions\overkill.overkill-ide-0.1.0" -Target "<repo>\ide\vscode"`

## How it connects

When the Overkill desktop is running, it listens on a random port on `127.0.0.1` only. It writes `~/.overkill/ide/<pid>.json`, which holds `{port, token, pid, workspaceFolders}` and is readable only by you. The extension picks the newest lock file whose process is still running, and prefers a desktop that has one of this window's folders open. It then opens a WebSocket and sends the token as the subprotocol `overkill-token.<token>`.

Recent extension hosts (Node 22 or later) use the built-in `WebSocket`. Older forks use the small client in `ws-client.js`.

The `overkill.lockDir` setting, or the `OVERKILL_IDE_LOCK_DIR` environment variable, points at a different lock folder.

In remote windows (SSH, WSL, containers), the extension runs on your local machine so it can reach the desktop. Only local files (`file:` URIs) are shared from those windows.
