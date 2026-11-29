## What this subsystem is

These are the ways outside code plugs into a session, plus the per-session runtime that carries them:

- **MCP servers.** Overkill acts as a client of configured MCP servers, guarded by a capability shield.
- **File hooks.** Executable scripts that run at fixed points in a session.
- **Plugins.** JSON-RPC subprocesses, with a Go SDK under examples.
- **The extensions registry.** One inventory over skills, plugins, hooks and MCP.
- **Language servers.** Started per session for the LSP tools.
- **Claude Code accounts.**
- **Modules updater.**

## The session runtime

[[go:internal/api.SessionRuntime]] holds everything one agent owns and no other session may share: its tool registry, its hook registry, its extensions manager, factories for evolution and history compaction, and a cleanup function. It also carries the session's orchestration service, git snapshots, auto-committer and side-question limits ([[file:internal/api/runtime.go#L22-L56]]). [[go:internal/api.CanonicalSession]] validates the session id and resolves the workspace to an absolute real folder. It returns a deep copy, so factories cannot change persisted state ([[file:internal/api/runtime.go#L61-L94]]). The server calls a runtime's cleanup through [[go:internal/api.Server.discardSessionRuntime]] or [[go:internal/api.Server.closeSessionRuntimes]].

When no runtime factory supplies a compactor, [[go:internal/api.Server.sessionHistoryCompactor]] builds one from [[cfg:compaction]]. If that compactor has a memory store, it clones the tool registry before binding the DAG memory tools, so one chat's identity cannot leak into another ([[file:internal/api/compaction_runtime.go#L12-L46]]).

## MCP client and shield

**Manager.** [[go:internal/mcp.NewManager]] copies [[cfg:mcp.servers]] and allows at most 64 servers. It normalizes each server's path policy and declares an [[go:internal/walls/mcpshield.Capability]] for it in a [[go:internal/walls/mcpshield.Policy]] ([[file:internal/mcp/manager.go#L64-L126]]). A server is trusted unless the trusted field ([[go:internal/config.MCPServer.Trusted]]) says otherwise. The API server creates the manager only when servers are configured ([[file:internal/api/server.go#L316-L319]]).

**Supervision.** [[go:internal/mcp.Manager.Start]] runs [[go:internal/mcp.Manager.supervise]] once per enabled server ([[file:internal/mcp/manager.go#L171-L252]]). Supervise:
- starts the server with [[go:internal/mcp.NewClient]], in the server's path workspace ([[go:internal/config.MCPServer.PathWorkspace]]) when that is set;
- refreshes its tool list every second;
- restarts it with backoff from 2 to 60 seconds when it exits or discovery fails.

**Tool registration.** [[go:internal/api.Server.startMCP]] adds a loop that runs [[go:internal/api.Server.reconcileMCP]] every 200 ms. The loop registers any new server tool as an [[go:internal/mcp.ToolAdapter]] in the shared registry and in every session's registry ([[file:internal/api/mcp_runtime.go#L12-L54]]). Adapters are named mcp, server and tool joined by colons ([[file:internal/mcp/tool.go#L20-L27]]). Adapters are never removed: one whose server is disconnected or no longer lists its tool reports itself unavailable, so the registry hides it until the tool returns ([[file:internal/mcp/tool.go#L44-L47]]).

**Call checks.** Every call goes through [[go:internal/mcp.Manager.Call]] ([[file:internal/mcp/manager.go#L434-L495]]). After checking that the server is connected:
1. it checks the JSON size and validity;
2. it enforces the per-call byte cap ([[go:internal/config.MCPServer.MaxBytesPerCall]]);
3. for a server with allowed path prefixes ([[go:internal/config.MCPServer.AllowedPathPrefixes]]), it binds paths only through operator-declared path bindings ([[go:internal/config.MCPServer.PathArgumentBindings]]) ([[go:internal/mcp.bindCallPaths]]);
4. it asks [[go:internal/walls/mcpshield.Policy.CheckCall]].

The shield enforces the tool allow-list ([[go:internal/config.MCPServer.AllowedTools]]) whenever the list is set or the server is untrusted. It refuses path-limited calls that have no bound paths, and it checks prefixes in a filepath-aware way ([[file:internal/walls/mcpshield/mcpshield.go#L137-L175]]). [[go:internal/mcp.Manager.exposesToolLocked]] hides tools the shield would refuse, so the model never sees them ([[file:internal/mcp/manager.go#L320-L340]]). See [[feature:mcp-servers]].

## File hooks

[[go:internal/hooks.HookPoint]] has eight points, from [[event:before_tool_call]] to [[event:after_compaction]] ([[file:internal/hooks/hooks.go#L8-L19]]). [[go:internal/hooks.NewRegistryFromDir]] loads only the hooks folder in the Overkill home, never a workspace. [[go:internal/hooks.LoadFromDir]] registers each executable in a folder named after a point. It refuses folders that are not trusted and user-owned ([[file:internal/hooks/file_loader.go#L33-L101]]).

Each script runs through [[go:internal/hooks.makeShellHook]]. Trust is checked again on every run. The event goes to the script as JSON on stdin with a 5-second timeout, and stderr is logged when the script fails ([[file:internal/hooks/file_loader.go#L107-L132]]). [[go:internal/hooks.Registry.Fire]] runs every hook for a point, recovers from panics and returns the first error ([[file:internal/hooks/registry.go#L70-L103]]).

The shared runtime services in `cmd/overkill` load the folder for every session they bind, and a hooks folder that fails the trust check stops the session from being built ([[file:cmd/overkill/runtime_setup.go#L222-L225]]). In-process hooks share the same registry; for example, the API registers its drift check at [[event:after_turn]]. See [[feature:file-hooks]].

## Extensions registry

[[go:internal/extensions.Manager]] merges backends behind one list, enable and disable interface. [[go:internal/extensions.NewConfiguredManager]] adds four backends: skills, plugins (from [[cfg:plugins.dir]], with [[cfg:plugins.disabled]]), the hook files and configured MCP servers ([[file:internal/extensions/runtime_backends.go#L20-L38]]). When a session runtime brings no manager of its own, the API clones the server's manager and adds a live [[go:internal/extensions.HooksBackend]] over the session's hook registry. It always adds an [[go:internal/extensions.MCPBackend]] with supervised state ([[file:internal/api/handlers.go#L1435-L1448]]). The live hooks backend can toggle a hook by removing it from, or adding it back to, the session registry ([[file:internal/extensions/runtime_backends.go#L143-L173]]). Plugin, hook-file and MCP entries report toggling as unsupported.

[[go:internal/api.Server.handleExtensions]] serves [[rpc:extensions.list]] and [[rpc:extensions.toggle]], using the session's manager when a session id is given ([[file:internal/api/extensions_handlers.go#L11-L72]]). [[cli:overkill extensions]] prints the same list ([[file:cmd/overkill/extensions_cmd.go#L11-L57]]). The desktop Extensions panel shells out to that command through [[preload:overkill.cli.extensions]] and [[preload:overkill.cli.toggleExtension]] ([[file:desktop/src/main.cjs#L390-L391]]). See [[feature:extensions-registry]].

## Plugins

[[go:internal/plugin.Discover]] finds plugins in three layouts: a folder with a plugin.toml, a folder holding an executable of the same name, or a single executable file ([[file:internal/plugin/discovery.go#L46-L51]]). [[go:internal/plugin.Client]] speaks JSON-RPC over stdio. Its host handlers ([[go:internal/plugin.Client.installHostHandlers]]) answer:
- [[rpc:host.register_tool]] and [[rpc:host.register_command]];
- [[rpc:host.subscribe]] and [[rpc:host.context_provider]];
- [[rpc:host.toast]], [[rpc:host.session_get]] and [[rpc:host.config_get]].

The commands:
- [[cli:overkill plugin install]] git-clones a URL into the plugins folder after a containment check ([[file:cmd/overkill/plugin_cmd.go#L54-L98]]);
- [[cli:overkill plugin doctor]] starts one client for a 10-second handshake and prints its manifest and tools ([[file:cmd/overkill/plugin_cmd.go#L119-L160]]);
- [[cli:overkill plugin list]] and [[cli:overkill plugin remove]] manage the folder.

The desktop reaches these through preload APIs such as [[preload:overkill.cli.pluginInstall]], which accepts only https URLs ([[file:desktop/src/main.cjs#L396-L399]]). The Go SDK's [[go:examples/plugins/sdk-go.Plugin.handle]] registers its tools, commands and subscriptions when it receives [[rpc:plugin.initialize]] ([[file:examples/plugins/sdk-go/sdk.go#L203-L215]]).

### Running plugins

[[go:internal/plugin/pluginhost.Host]] runs the installed plugins for one process and connects them to the runtime ([[file:internal/plugin/pluginhost/host.go#L1-L9]]). Plugin tools go into tool registries, plugin slash commands and context providers into agents, and agent events (tool calls, replies, compaction, errors, session switches) out to subscribed plugins. Events are queued and delivered off the agent's goroutine, so a plugin that stops reading cannot stall a turn; a full queue drops the event. [[go:internal/plugin/pluginhost.Host.AttachAgent]] installs the agent's external slash handler, which routes an unknown `/name` to a plugin command ([[file:internal/plugin/pluginhost/host.go#L281-L300]]).

The runtime services build one host with [[go:internal/plugin/pluginhost.New]] unless [[cfg:plugins.enabled]] is false ([[file:cmd/overkill/runtime_setup.go#L87]]). The API server starts it with its background work and stops it on close, and keeps every live session's registry in sync ([[file:internal/api/plugins_runtime.go#L18-L37]]). One-shot runs and gateway commands use [[go:cmd/overkill.startCommandPlugins]], which waits up to [[cfg:plugins.start_timeout_sec]] so plugin tools exist on the first turn. The daemon's gateways share the daemon's host through [[go:cmd/overkill.attachSharedPlugins]]. [[go:internal/plugin.Manager.Start]] supervises each plugin and restarts a crashing one up to [[cfg:plugins.max_restarts]] times. Plugin context in the prompt is capped by [[cfg:plugins.context_max_chars]].

[[rpc:plugins.status]] and [[rpc:plugins.toggle]] list the running plugins and turn one on or off. The desktop shows them under Extensions, Plugins, as "Running in Overkill", and plugin commands appear in the desktop slash hints and palette and in the TUI palette. See [[feature:plugins]] and [[feature:plugin-sdk-go]].

## Language servers

The same runtime services start [[go:internal/lsp.NewManager]] with [[cfg:lsp.servers]] for the session workspace, on a context owned by the session ([[file:cmd/overkill/runtime_setup.go#L338-L350]]). Its tools are on [[page:agent-tools]].

## Claude Code accounts

[[go:internal/claudecode.Store]] keeps a list of accounts, each with its own CLAUDE_CONFIG_DIR. Logging in is left to Claude Code itself, and the package never reads its credentials ([[file:internal/claudecode/accounts.go#L1-L3]]). [[go:internal/claudecode.Env]] strips inherited Anthropic and Claude Code variables and sets the account's config folder ([[file:internal/claudecode/runner.go#L48-L69]]).

[[cli:overkill claude start]] runs the main account with an MCP config that points back at [[cli:overkill claude mcp]]. It pre-approves the list_accounts and delegate tools, adds a delegation prompt, and raises the MCP tool timeout to 31 minutes ([[file:cmd/overkill/claude_accounts_cmd.go#L161-L232]]). [[go:internal/claudecode.MCPServer]] serves those two tools ([[file:internal/claudecode/mcp.go#L161-L184]]). With no account named, [[go:internal/claudecode.Pool.Delegate]] tries sub-accounts from least to most busy, ties in round-robin order. It fails over only on limit, overload or login errors from a task that had not taken a second turn. A named account gets no failover ([[file:internal/claudecode/runner.go#L244-L319]]). See [[feature:claude-accounts-cli]].

## Known gaps

- **Plugins cannot call host tools.** A plugin's [[rpc:host.call_tool]] request checks the manifest permissions and then returns "not yet wired to host tool registry" ([[file:internal/plugin/client.go#L296]]).
- **File hooks cannot veto.** [[go:internal/hooks.makeShellHook]] logs a failing script but returns no error. A before-tool-call script cannot stop a call, and Fire reports a file hook as failed only when the script is no longer trusted ([[file:internal/hooks/file_loader.go#L107-L132]]).
- **Some updates do nothing.** The modules updater reports no update for Go-module and git sources, and its Go-module update is a no-op ([[file:internal/modules/modules.go#L201-L217]], [[file:internal/modules/modules.go#L461-L467]]). This is why [[feature:modules-updater]] is claim-partial.
- **No default language servers.** [[go:internal/lsp.DefaultConfig]], which probes PATH for gopls, typescript-language-server and pyright, has no caller. Language servers start only when listed in [[cfg:lsp.servers]].
