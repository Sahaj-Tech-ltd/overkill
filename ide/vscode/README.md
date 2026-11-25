# Overkill for VS Code

Connects VS Code, and forks such as Cursor or Windsurf, to the Overkill desktop app.

- Your current selection, diagnostics and open files go to the desktop. The desktop can add the selection to a prompt as an `@selection` block.
- The desktop can open a file at a line, or show a proposed change as a diff editor. You accept or reject the change from a notification, and the desktop then writes the file.
- **Overkill: Send selection to session** sends the selected code to the active session.
- **Overkill: Ask about this file** asks a question about the current file. It is also in the editor and Explorer context menus.
- **Overkill: Connect** connects now, or shows which desktop you are connected to.
- A status-bar item shows `Overkill` with a plug icon when connected. Click it to connect.

It reconnects by itself when the desktop restarts.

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
