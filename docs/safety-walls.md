# Safety walls: deploy hours, loop detection, Docker sandbox

Three guards that act on what the agent does, not on what it says. All three
are config keys with defaults; nothing here is hard-coded. They apply to
sessions created after a change.

Where to see and switch them:

- **Desktop:** Exclusives page, rows *Time-based deploy blocking (deploy-hours
  wall)*, *Execution sandbox (Docker)* and *Loop detection*. Each row shows its
  live state and configuration and has a switch (`deploy_hours.enabled`,
  `security.sandbox_enabled`, `loop_detection.enabled`). Loop and deploy-hours
  alerts appear in the team window's **Alerts** panel (they are read from the
  chat backend's home as well as the CLI home). A loop detection also shows as a
  chip above the chat.
- **TUI:** Settings > Config tab rows *Execution sandbox*, *Deploy-hours wall*
  and *Loop detection*.
- **API:** `config.get` / `config.update` (`security.sandbox_*`,
  `deploy_hours`, `loop_detection`), `exclusives.status`.
- **CLI:** `overkill alerts list` shows `loop_detected` and `deploy_hours`
  alerts.

## Deploy-hours wall (`[deploy_hours]`)

During a risky window, risky tool calls go through the normal approval flow at
**every** autonomy level, including `auto`. "Allow for the rest of this chat"
never covers them. With no client to ask (headless), they are refused. With
`action = "block"` they are refused before they run, and the model gets the
reason. A refused call's tool result names the wall and its reason, so the model
can wait or ask instead of retrying. Delegated child agents (the `delegate`
tool) get the same wall and loop detector; they have no approval client, so a
child's risky write during a window is refused.

The approval question starts with the reason, for example:
`Deploy-hours wall: git push to main needs your explicit approval during late
night (every day, 22:00-06:00 local time) (deploy_hours in config.toml)`.

Risky means:

- a shell command matching `deploy_commands` (kubectl apply, helm upgrade,
  terraform apply, docker push, npm publish, `make deploy`, migration runners
  and more; Go regular expressions);
- `git push` (shell or the git tool) to a `protected_branches` branch, a push
  that names no branch while the current branch is protected or unknown, any
  force push, `--all`, `--mirror` or `--delete`;
- a file write (fs, write_file, edit_file, patch, or a shell redirection) whose
  path matches `risky_paths` (auth, migrations, CI workflows, deploy configs).

| Key | Default | Meaning |
| --- | --- | --- |
| `enabled` | `true` | Switch. |
| `action` | `"confirm"` | `confirm` asks; `block` refuses. |
| `timezone` | `""` | IANA zone such as `Europe/Berlin`; empty = this computer's local time. |
| `windows` | late night 22:00-06:00 every day; Friday evening 16:00-24:00 | `[[deploy_hours.windows]]` with `name`, `days` (`mon`..`sun`, empty = every day), `start`, `end` (`HH:MM`; an end before the start runs past midnight). |
| `protected_branches` | `main`, `master`, `production`, `prod`, `release`, `release/*` | Globs. |
| `risky_paths` | auth, authn, authz, oauth, migrations, migrate, `.github/workflows`, deploy, k8s, helm, terraform, `*.tf` | `**` globs, matched case-insensitively. |
| `deploy_commands` | see `config.DefaultDeployHours` | Regular expressions. |

Setting `windows`, `protected_branches`, `risky_paths` or `deploy_commands`
replaces the default list. The desktop regenerates the backend's config.toml on
each start but keeps the `[deploy_hours]`, `[[deploy_hours.windows]]`,
`[loop_detection]` and `[security.sandbox]` tables from the previous file, so
windows, time zone, branches, thresholds and the sandbox image tuned there (by
hand or saved by `config.update`) survive a restart; the Exclusives switch sets
each table's `enabled`.

Each decision also emits a `deploy_hours` agent event and a `deploy_hours` alert.

## Loop detection (`[loop_detection]`)

After each tool batch the detector looks at the turn's most recent calls. When
the same call (same tool, same arguments) returns the same result (digits
ignored, so timings do not count) `repeat_threshold` times, or
the same failure (same tool and normalised error: the error text, an `error`
field, or a non-zero shell exit with its last output line) appears
`failure_threshold` times, it:

1. **steers**: adds a system note telling the model to stop repeating and change
   approach or report the blocker, and clears those calls from the window; or
2. **stops** the turn (blocked, with the reason as the reply) when
   `action = "stop"`, or on the detection after `stop_after_steers` notes.

Every detection emits a `loop_detected` event, a `loop_detected` stream status
(the desktop chip) and an alert. A new user message starts a clean window.

| Key | Default | Meaning |
| --- | --- | --- |
| `enabled` | `true` | Switch. |
| `repeat_threshold` | `3` | Identical calls; `0` turns this check off. |
| `failure_threshold` | `3` | Same failure; `0` turns this check off. |
| `window` | `20` | Most recent tool calls of the turn considered; `0` = the whole turn. |
| `action` | `"steer"` | `steer` or `stop`. |
| `stop_after_steers` | `2` | With `steer`: notes before the next detection stops the turn; `0` = never stop. |

## Docker execution sandbox (`security.sandbox_enabled`, `[security.sandbox]`)

With `security.sandbox_enabled = true`, the **shell** and **pty_shell** tools
run each command in a throwaway container:

```
docker run --rm -i --name overkill-sandbox-<id> --network none --pull missing \
  -v <workspace>:/workspace -w /workspace/<dir> [--user uid:gid] <image> sh -c '<command>'
```

- The session workspace is bind-mounted; changes there land on the host.
- Networking is off by default (`network = "none"`).
- Only environment variables the tool call names (`env`) are passed. The host
  environment, including API keys, stays outside.
- On a timeout or cancellation the container is force-removed.

What it is not: a VM (containers share the host kernel), and not a boundary for
the other tools. File edits (fs, patch), the git tool, MCP servers, LSP and the
browser still run on the host. Because the git tool runs on the host, pushes
still work with networking off; the deploy-hours wall still applies to them.

Docker must be installed and running. Nothing is downloaded at startup:

- Turning it on with `config.update` (desktop switch, TUI row) checks Docker
  first and refuses with the reason when it is missing or stopped.
- Every new session checks again (cached for 30 seconds) and refuses to start
  rather than run commands on the host. A server whose shell tools were built
  without the sandbox refuses sandboxed sessions. Gateway commands (Slack,
  Telegram, ...) fail their shell calls with the reason instead.
- With `pull = "missing"` (default) Docker downloads the image the first time a
  command runs; with `pull = "never"` a missing image is reported and the
  sandbox stays unavailable.

| Key | Default | Meaning |
| --- | --- | --- |
| `docker` | `"docker"` | Docker CLI. |
| `image` | `"debian:bookworm-slim"` | Must have `sh`; use an image with your toolchain. |
| `network` | `"none"` | `none`, `bridge`, `host` or a Docker network name. |
| `workspace_mount` | `"/workspace"` | Container path of the workspace. |
| `read_only_workspace` | `false` | Mount the workspace read-only. |
| `pull` | `"missing"` | `missing` or `never`. |
| `memory` | `""` | Docker `--memory`, e.g. `2g`; empty = no limit. |
| `cpus` | `""` | Docker `--cpus`, e.g. `2`; empty = no limit. |

Code: `internal/sandbox`, `internal/tools/shell.go`, `internal/tools/pty_shell.go`,
`cmd/overkill/sandbox_setup.go`, `internal/api/safety_walls.go`;
`internal/walls/deployhours`, `internal/agent/deploy_hours.go`,
`internal/agent/loop_detect.go`; config in `internal/config/safety_walls.go`.
