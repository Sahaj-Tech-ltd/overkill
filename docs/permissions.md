# Permission ledger and escalation

Every runtime that approves tools records its decisions in a per-session
ledger, `<overkill home>/sessions/<session id>/permissions.jsonl`:

| Runtime | Ledger |
|---|---|
| Desktop chat and TUI (`overkill desktop-server`, `overkill serve`) | per chat session |
| `overkill run` | per run session |
| Chat gateways with Overkill's own agent | `sessions/gateways/` |

Each entry has the time, tool, (truncated) arguments, decision
(`allow_once`, `allow_session`, `deny`), risk, kind and reason. Kinds:

- `approval`: the user answered a tool approval prompt;
- `unattended`: refused because the autonomy level or safety profile needed
  approval and nobody could be asked (headless runs, gateways);
- `blocked_command`: the command scanner blocked the call and the user was
  asked whether to run it anyway;
- `reader_mode`: the chat was read-only and the user was asked about a write.

Where to read it: the desktop chat's **Permissions** button (also `/permissions`
and the Ctrl+K palette), the `/permissions` command in any chat gateway, the
`session.permissions` RPC, and `overkill permissions --session <id>`
(`--session gateways` for the gateways).

## Escalation in the desktop chat and TUI

When the command scanner blocks a tool call only on deny patterns a grant can
lift (built-in patterns such as `rm -rf /`, `curl | sh`, or your own
`security.deny_patterns` / `forbidden_paths`), the chat asks through the normal
approval dialog: **Allow once**, **Allow for the rest of this chat** or
**Deny**. Hazards that cannot be overridden (encoded payloads, commands over
`security.max_command_len`) are never offered. The `auto` level never asks, so
a block stays a block there. Unanswered prompts are refused after 30 minutes,
like tool approvals.

Each chat also has a privilege gate. In **reader** mode, write-like tools ask
first (Allow once, or Allow for the rest of this chat, which switches the
chat to writer mode). Switch it with the "Read-only" checkbox in the
Permissions dialog or the `session.privilege` RPC.

```toml
[security]
ask_to_override_blocks = true   # default; false keeps scanner blocks final
privilege_mode = "writer"       # starting mode for chats: "writer" or "reader"
```

`overkill run` and the gateways have no one to ask, so their blocks stay final
and their refusals are logged as `unattended`.
