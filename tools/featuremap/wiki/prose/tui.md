## What this subsystem is

[[cli:overkill tui]] is a terminal UI written in TypeScript with Ink and React. It is not part of the Go binary. The Go command starts the same JSON-RPC API server the desktop app uses, on a random port with a fresh token. It then starts the Ink program as a child process and passes it the address and token through environment variables. Everything the TUI shows comes from that API. This page covers the Go launcher, the Ink entry point and app shell, the backend client, hooks, commands, keybindings, themes and the main panels. See [[feature:ink-react-tui]].

## Launch

1. [[go:cmd/overkill.runInkTUI]] ([[file:cmd/overkill/tui.go#L31-L78]]):
   - probes the terminal background and sets OVERKILL_THEME to dark or light;
   - finds the frontend;
   - opens the database. The TUI requires PostgreSQL, so it passes required to [[go:cmd/overkill.openCommandDatabase]] ([[page:database]]);
   - creates the PostgreSQL session store and the runtime services;
   - builds an [[go:internal/api.NewServer]] from them.
2. [[go:cmd/overkill.frontendCommand]] prefers a built bundle, run with a node binary found beside the frontend folder, beside the executable, or on PATH. Without a bundle it falls back to tsx from the frontend's node modules for development. The workspace stays the child's working folder ([[file:cmd/overkill/tui_launch.go#L67-L109]]).
3. [[go:cmd/overkill.launchFrontend]] starts the API server and waits up to 10 seconds for it to be ready. It replaces any inherited OVERKILL_API_URL, OVERKILL_API_PORT and OVERKILL_API_TOKEN, then runs the frontend attached to the terminal ([[file:cmd/overkill/tui_launch.go#L140-L190]]). If the API stops, the frontend is killed. On a signal, it gets an interrupt and five seconds to exit.

On the Ink side, [[file:tui/src/entry.tsx#L8-L40]] renders a boot animation and then the app. The tree is wrapped in a mouse provider and an [[js:tui/src/components/error-boundary.tsx#ErrorBoundary]]. A render error is logged and replaced by [[ui:tui#ErrorScreen]], which restarts the UI on any key ([[file:tui/src/components/error-boundary.tsx#L15-L103]], [[feature:tui-error-screen]]).

## Talking to the backend

[[js:tui/src/backend/client.ts#BackendClient]] reads the address and token from the environment and sends the token as a bearer header ([[file:tui/src/backend/client.ts#L12-L36]]). It has two transports:
- [[js:tui/src/backend/client.ts#BackendClient.call]] posts JSON-RPC to [[http:POST /rpc]], with a 10-second default timeout ([[file:tui/src/backend/client.ts#L45-L72]]);
- [[js:tui/src/backend/client.ts#BackendClient.streamCall]] reads server-sent events from [[http:GET /stream]] as an async generator, and can be cancelled through an abort controller ([[file:tui/src/backend/client.ts#L122-L205]]).

Helpers wrap [[rpc:agent.undo]], [[rpc:agent.steer]], [[rpc:agent.fork]], [[rpc:estop]] and the memo phrase calls. [[js:tui/src/hooks/use-backend.ts#useBackend]] probes health every 5 seconds while connected. While disconnected it backs off from 3 seconds to a minute, and the status bar shows the result ([[file:tui/src/hooks/use-backend.ts#L12-L43]]).

## The app shell

[[js:tui/src/app.tsx#App]] ([[file:tui/src/app.tsx#L122-L505]]) first calls [[rpc:config.exists]]. If no config exists, it shows the onboarding [[ui:tui#Wizard]]; if the check fails, it assumes a config exists. Otherwise it lays out:
- a [[ui:tui#ChatView]] on the left;
- a [[ui:tui#Sidebar]] on the right, with tabs for todos, skills, sessions, agents (coordination), self-eval, tests, wizard and queue;
- a [[ui:tui#StatusBar]] at the bottom with the folder, git branch and connection state.

Dialogs are overlays: command palette, [[ui:tui#ModelSwitcher]], [[ui:tui#SessionManager]], [[ui:tui#HelpDialog]], [[ui:tui#SteerDialog]], [[ui:tui#SettingsPanel]], [[ui:tui#DashboardCard]] and the clarify dialog.

The handlers call the API directly:
- picking a model sends [[rpc:models.select]];
- picking a session sends [[rpc:session.load]] and switches the chat hook to it;
- Tab cycles the thinking level through [[rpc:thinking.set_level]];
- Shift+Tab flips plan and build mode through [[rpc:mode.set]].

**Sending a message.** [[js:tui/src/hooks/use-chat.ts#useChat]] streams [[rpc:agent.send]] with the message and session id. It appends text deltas to a placeholder message, tracks reasoning time and status phases, and lists files touched by file-writing tool calls ([[file:tui/src/hooks/use-chat.ts#L393-L498]]). Cancel sends [[rpc:agent.abort]].

**Agent questions.** [[js:tui/src/hooks/use-clarify-poll.ts#useClarifyPoll]] polls [[rpc:clarify.poll]]. When the agent asks the user something, it opens the clarify dialog and answers through [[rpc:agent.answer]], with a cancel flag when dismissed ([[file:tui/src/hooks/use-clarify-poll.ts#L34-L60]]).

## Commands and keys

[[js:tui/src/commands/builtin.ts#allCommands]] builds the palette entries from the app's current state ([[file:tui/src/commands/builtin.ts#L1-L213]]):
- [[slash:tui:/dashboard]], [[slash:tui:/switch-model]], [[slash:tui:/new-session]], [[slash:tui:/switch-session]], [[slash:tui:/settings]] and [[slash:tui:/help]] open dialogs;
- [[slash:tui:/estop]], [[slash:tui:/steer]], [[slash:tui:/fork]], [[slash:tui:/undo]], [[slash:tui:/retry]] and [[slash:tui:/quit]] act directly;
- [[slash:tui:/standing-orders]], [[slash:tui:/harness-notes]], [[slash:tui:/introspection-status]], [[slash:tui:/introspection-regenerate]], [[slash:tui:/deep-plan]], [[slash:tui:/btw]], [[slash:tui:/btw-promote]], [[slash:tui:/btw-drop]], [[slash:tui:/snapshot]], [[slash:tui:/snapshots]] and [[slash:tui:/rollback]] send the matching chat command;
- [[slash:tui:/variant]] and [[slash:tui:/diff]] first open [[js:tui/src/components/dialogs/slash-input-dialog.tsx#SlashInputDialog]] to ask for the models and prompt, or the path, then send the command;
- [[slash:tui:/stash-list]] and [[slash:tui:/stash-pop]] use the draft stash, which Ctrl+S and a typed /stash also reach without going to the agent ([[js:tui/src/lib/stash-command.ts#runStashCommand]]);
- there is one entry per theme.

See [[feature:tui-command-palette]] and [[feature:history-undo-retry]].

Keys go through [[js:tui/src/context/KeybindingContext.tsx#KeybindingProvider]]. It installs one Ink input handler and walks a module-level registry of active binding sets from the newest down. The first active set with a matching binding handles the key, and the key goes no further ([[file:tui/src/context/KeybindingContext.tsx#L158-L195]]). The defaults are:
- Ctrl+C to quit and Ctrl+K for the palette;
- Ctrl+B for the sidebar and Ctrl+G for the dashboard;
- Ctrl+, for settings;
- Tab and Shift+Tab for thinking level and mode ([[file:tui/src/context/KeybindingContext.tsx#L105-L130]]).

[[js:tui/src/context/KeybindingContext.tsx#useKeybindings]] registers a set on mount and removes it on unmount.

## Themes, dashboard and settings

[[js:tui/src/hooks/use-theme.ts#useTheme]] reads a shared theme store. The store starts from OVERKILL_THEME, which the Go launcher set from the terminal probe. It then loads the saved theme through the config.theme RPC, but applies it only when OVERKILL_THEME was not set. Choosing a theme saves it through the same RPC ([[file:tui/src/themes/store.ts#L1-L42]]).

[[ui:tui#DashboardCard]] fetches the goal and plan from [[http:GET /api/goal]] and [[http:GET /api/plan]] through [[js:tui/src/backend/client.ts#BackendClient.get]] ([[file:tui/src/components/dashboard/api.ts#L32-L39]], [[feature:tui-dashboard]]). [[ui:tui#SettingsPanel]] has six tabs and opens on Config ([[file:tui/src/components/settings/SettingsPanel.tsx#L238-L258]]):

- **Status** asks [[rpc:health.check]] and falls back to [[rpc:status.health]] on an older backend ([[file:tui/src/components/settings/SettingsPanel.tsx#L46-L47]]).
- **Config** edits keys through [[rpc:config.get]] and [[rpc:config.update]] ([[feature:tui-settings-panel]]). Its rows are switches, pick lists, typed values and read-only text ([[file:tui/src/components/settings/ConfigTab.tsx#L17-L49]]). The Docker sandbox row is a switch only where Docker can run it, and otherwise shows why. The deploy-hours wall and loop detection have switches too ([[file:tui/src/components/settings/ConfigTab.tsx#L559-L590]]).
- **System** and **Usage** show the system prompt and usage.
- **Features** and **Extensions** are lists of switches loaded from [[rpc:features.list]] and [[rpc:extensions.list]], toggled with Space ([[ui:tui#ToggleListTab]], [[ui:tui#FeaturesTab]], [[ui:tui#ExtensionsTab]]).

The app shows the binary's version from [[rpc:health.check]] ([[file:tui/src/app.tsx#L98-L109]]).

## Known gaps

- **Edits through fs are not listed.** The chat hook recognizes file edits only for a fixed list of tool names, such as patch, write_file and edit_file ([[file:tui/src/hooks/use-chat.ts#L52-L63]]). Overkill's own [[tool:fs]] tool is not on the list, so files it writes never appear in the chat view's file change list.
- **The subagent panel is never shown.** [[js:tui/src/components/sidebar/subagent-panel.tsx#SubagentPanel]] exists but is not among the sidebar panels the app renders, so [[rpc:agent.subagents]] has no visible caller.
- **Unused client and registry code.** [[js:tui/src/backend/client.ts#BackendClient.stream]] uses [[http:GET /sse]] and has no caller. The registration functions in [[file:tui/src/commands/registry.ts]] have no callers, and only its command context type is imported, because the palette takes its list from [[js:tui/src/commands/builtin.ts#allCommands]].
- **A saved theme loses to the terminal probe.** The launcher sets OVERKILL_THEME whenever the background probe succeeds ([[file:cmd/overkill/tui.go#L33-L39]]), and the store then ignores the theme loaded from the config, so a saved theme applies at startup only when the probe fails.
- **A failed config check skips onboarding.** When [[rpc:config.exists]] fails, the app assumes a config exists and skips onboarding.
- **No TUI without PostgreSQL.** The TUI cannot start at all unless PostgreSQL is reachable or the managed local cluster is enabled.
