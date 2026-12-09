Overkill is one Go binary plus three JavaScript front ends: an Ink terminal UI in [[file:tui]], an Electron desktop app in [[file:desktop]], and a VS Code extension in [[file:ide/vscode]]. The binary is the agent runtime and the server, and every front end talks to it or launches it. This page follows each entry point to where real work starts. The tables below list the generated entry points, Make targets and commands.

## The Go binary

[[go:cmd/overkill.main]] is short. [[go:cmd/overkill.setupLogging]] sends zerolog output to stderr at info level, and main then runs the root command under a context that is cancelled on Ctrl+C or SIGTERM. A non-nil error exits with code 1 ([[file:cmd/overkill/main.go#L14-L32]]). [[go:cmd/overkill.executeRootCommand]] runs [[go:cmd/overkill.rootCmd]] with that context and stops hot reload when it returns ([[file:cmd/overkill/hotreload_runtime.go#L71-L74]]).

Before any subcommand runs, the root command's PersistentPreRunE ([[file:cmd/overkill/root.go#L55-L182]]) does the following:

1. It sets the log level from the verbose and quiet flags.
2. For the setup commands only ([[cli:overkill setup]] and the setup subcommand of [[cli:overkill config]]), it skips loading config: it starts from a default config and bootstraps the Overkill home so a fresh install can create its first config file.
3. Otherwise it resolves the config path (the config flag or the default), loads the config, resolves secrets, and bootstraps the home folder. Bootstrapping writes soul.md, CLAUDE.md and bundled skills only when they do not exist yet, so it does not overwrite files you have edited ([[file:cmd/overkill/bootstrap.go#L152-L170]]).
4. It logs validation warnings and database warnings, applies config migrations, loads feature flags, extensions, skills and settings defaults, and starts hot reload.

The global flags for config path, verbose and quiet are defined at [[file:cmd/overkill/root.go#L201-L205]].

With no subcommand, the root's RunE opens the setup wizard ([[go:cmd/overkill.runSetup]]) when no provider is configured. Otherwise it starts the terminal UI ([[file:cmd/overkill/root.go#L185-L198]]).

## Terminal UI

[[go:cmd/overkill.runInkTUI]] is behind both the bare command and [[cli:overkill tui]] ([[file:cmd/overkill/tui.go#L31-L76]]). In order, it:

1. probes the terminal background and sets a dark or light theme;
2. finds the frontend with [[go:cmd/overkill.frontendCommand]];
3. opens the database with [[go:cmd/overkill.openCommandDatabase]] and builds the Postgres session store;
4. builds the shared runtime with [[go:cmd/overkill.newRuntimeServices]] and an API server;
5. hands both to [[go:cmd/overkill.launchFrontend]], which starts the API server and waits up to ten seconds for it to be ready before starting the TUI ([[file:cmd/overkill/tui_launch.go#L140-L153]]).

frontendCommand runs the built TUI with Node when a built entry exists. Otherwise it falls back to tsx on the TypeScript source, and asks you to run npm ci there when the dev dependencies are missing ([[file:cmd/overkill/tui_launch.go#L67-L108]]). launchFrontend passes the API URL, port and token to the child through environment variables ([[file:cmd/overkill/tui_launch.go#L155-L162]]). The TUI's own scripts (dev, start, build, typecheck and the build tests) are in [[file:tui/package.json#L9-L16]].

## Other ways to run the agent

- [[cli:overkill run]] runs the agent loop in the terminal, or one prompt and exits. It is also where the LATS flag and the privilege gate live (see [[page:planning-subagents]] and [[page:security-sandbox]]).
- [[cli:overkill web]] serves the browser UI from the embedded static files.
- [[cli:overkill serve]] starts the API server with the Postgres backend.
- [[cli:overkill daemon]] manages the background daemon for cron and automation.
- [[cli:overkill doctor]] runs a self-test across the subsystems.
- [[cli:overkill config]] and [[cli:overkill setup]] manage configuration.
- From the code-intelligence merge: [[cli:overkill index]] builds the trigram index, [[cli:overkill search]] queries it, and [[cli:overkill docs]] returns library docs as ranked snippets. See [[page:code-intelligence]].
- [[cli:overkill gitx]] gives read-only git history, blame and a PR inbox. See [[page:git-features]].

## Desktop app

The main entry of [[file:desktop/package.json#L6]] is the main-process script, and npm start launches Electron on it ([[file:desktop/package.json#L7-L11]]). The app does not compile Go itself. It starts a prebuilt binary from its resources folder, and when you run from source that folder is the OVERKILL_DESKTOP_RESOURCES path or a cache folder next to the repo ([[file:desktop/src/main.cjs#L119-L120]]). The binary runs as the hidden [[cli:overkill desktop-server]] command. The window, IPC, backend and agent hub are described on [[page:desktop-main]].

## VS Code extension

[[file:ide/vscode/package.json#L15]] points at the extension script. [[js:ide/vscode/extension.js#activate]] creates the client that connects to a running desktop app through the IDE bridge lock file, then registers git line blame ([[file:ide/vscode/extension.js#L388-L393]]). When no desktop app is running, the client shows a warning and connects once one starts ([[file:ide/vscode/extension.js#L370]]). Blame and history do not need the desktop app: they run local git directly ([[file:ide/vscode/git-blame.js#L191]]). See [[page:vscode-extension]].

## Building and testing

The Makefile sets version and ldflags. [[file:Makefile#L10-L11]] builds the binary into the bin folder, [[file:Makefile#L13-L14]] runs all Go tests, and [[file:Makefile#L62]] chains lint, test and build. The feature-map targets run offline ([[file:Makefile#L80-L94]]): featuremap-go runs the Go extractor with the proxy and workspace turned off, featuremap-js runs the JS extractor, and featuremap runs [[file:tools/featuremap/run.mjs]], the whole pipeline that produces this wiki. The desktop and the extension each have node test scripts in their package files ([[file:desktop/package.json#L9-L10]], [[file:ide/vscode/package.json#L16-L18]]).
