Overkill is a coding agent harness with several front ends over one Go runtime. This wiki is generated from the feature map: every page's file lists, symbol tables, feature chains and surface tables come from the graph, and this prose only explains them. Every code reference in the prose is checked by the citation gate, so a name you see here exists at the line it links to.

## How the pieces fit

- **The Go binary.** [[go:cmd/overkill.main]] runs the Cobra command tree rooted at [[go:cmd/overkill.rootCmd]] ([[file:cmd/overkill/main.go#L13]], [[file:cmd/overkill/root.go#L52]]). Its commands include the terminal REPL [[cli:overkill run]], the JSON-RPC server [[cli:overkill serve]], the browser UI [[cli:overkill web]], the TUI launcher [[cli:overkill tui]], the background [[cli:overkill daemon]] and the ACP server [[cli:overkill acp]].
- **The agent.** [[go:internal/agent.New]] builds an agent, and [[go:internal/agent.Agent.Run]] runs a turn of the ReAct loop with tools, compaction, memory and safety checks. See [[page:agent-loop]] and [[page:agent-tools]].
- **The API.** [[go:internal/api.NewServer]] serves JSON-RPC. [[go:internal/api.Server.handleRPC]] dispatches methods such as [[rpc:agent.send]] ([[file:internal/api/server.go#L494-L496]]). The desktop app, the TUI and other clients talk to it. See [[page:rpc-api]].
- **Front ends.** The Electron desktop app in the desktop folder starts from its main process file ([[file:desktop/package.json#L6]]); see [[page:desktop-main]] and [[page:desktop-renderer]]. There are also the Ink terminal UI ([[page:tui]]), the browser UI embedded in the binary ([[page:web-ui]]), chat gateways ([[page:gateways]]) and the VS Code extension ([[page:vscode-extension]]).
- **The website.** The marketing pages are not code, but their promises are parsed into claim nodes and checked against the code ([[page:website-claims]]).

## Subsystem pages

Agent core:

- [[page:agent-loop]]: the ReAct loop and agent runtime.
- [[page:agent-tools]]: the built-in tools.
- [[page:context-memory]]: compaction, long-term memory and project instructions.
- [[page:planning-subagents]]: planning, goals and subagents.
- [[page:coordination]]: agent-to-agent coordination.
- [[page:personality-prompting]]: personality and prompting.
- [[page:learning-journal]]: learning, journal and introspection.
- [[page:sessions-checkpoints]]: sessions, checkpoints and sync.
- [[page:browser-media]]: browser, media and vision.

Configuration and providers:

- [[page:configuration]]: configuration and settings.
- [[page:providers-routing]]: providers and routing.

Interfaces:

- [[page:cli-daemon]], [[page:tui]], [[page:desktop-renderer]], [[page:desktop-main]], [[page:rpc-api]], [[page:web-ui]], [[page:gateways]] and [[page:vscode-extension]].

Security:

- [[page:security-sandbox]]: security, sandbox and audit.
- [[page:walls-safety]]: walls and safety monitors.

Extensibility:

- [[page:skills]]: skills.
- [[page:plugins-mcp-hooks]]: plugins, MCP, LSP and hooks.

Code and git:

- [[page:code-intelligence]]: code search, navigation and library docs.
- [[page:git-features]]: git features.

Operations:

- [[page:automation-scheduling]], [[page:diagnostics]] and [[page:database]].

Reference:

- [[page:website-claims]], plus [[page:features]], [[page:getting-started]] and [[page:glossary]].

## How the pages are made

The extractors turn source into a graph. Go declarations come from a type-checked load for both Windows and Linux. The desktop, TUI, web, VS Code and website files are read by a tokenizer written for this tool. The unit of clustering is a Go package, or a single file for packages over 600 symbols, or a frontend file. The 582 units are clustered by how strongly they call each other into 29 groups, and each group is one page. A page's title comes from a rule matching its files and feature categories, so a page can hold some code that its title does not suggest.

The graph has 27,081 nodes and 112,271 edges. The largest node kinds are struct fields (7,806), JS functions (4,549), Go methods (4,309), Go functions (2,661) and Go types (2,038), followed by 1,565 UI elements, 391 IPC channels, 391 preload APIs, 376 config keys, 211 CLI commands, 208 events, 170 website claims, 142 agent tools, 122 RPC methods, 77 slash commands and 66 HTTP routes. Most edges are calls and uses (77,221); the rest record containment, interface dispatch, registrations, handlers, UI bindings, config reads and writes, and events.

## Feature status

There are 301 catalogued features. Each gets a UI status from the cheapest chain found from its seeds to a UI element:

- **confirmed (201):** a chain ends at a UI element the catalog expects.
- **generic (41):** chains reach only UI shared by many features, such as the chat send path.
- **via_chat (19):** reachable only by the agent calling a tool from chat.
- **derived (13):** a chain reaches a specific UI element the catalog did not name.
- **claimed_only (1):** a UI is named, but no chain reaches it. Its badge reads "??claimed" in the feature list.
- **?? (26):** nothing reaches any UI.

Each feature also has a claim check: 211 match their claim, 63 are partial and 27 contradict it. Feature pages give each verdict and the line evidence. The `??` and contradicting features are the best list of what to fix or stop advertising; each subsystem page lists its own under "Known gaps".

## Regenerating

Run the pipeline and then the citation gate:

```sh
node tools/featuremap/run.mjs
node tools/featuremap/wiki.mjs --check
```

The pipeline runs offline. The gate fails a prose page that names a symbol, path or line the graph and the files on disk do not have.
