Overkill is a coding agent harness with several front ends over one Go runtime. This wiki is generated from the feature map: every page's file lists, symbol tables, feature chains and surface tables come from the graph, and this prose only explains them. Every code reference in the prose is checked by the citation gate, so a name you see here exists at the line it links to.

## How the pieces fit

- **The Go binary.** [[go:cmd/overkill.main]] runs the Cobra command tree rooted at [[go:cmd/overkill.rootCmd]] ([[file:cmd/overkill/main.go#L14]], [[file:cmd/overkill/root.go#L52]]). Its commands include the terminal REPL [[cli:overkill run]], the JSON-RPC server [[cli:overkill serve]], the browser UI [[cli:overkill web]], the TUI launcher [[cli:overkill tui]], the background [[cli:overkill daemon]], the agent-to-agent ACP server [[cli:overkill acp serve]] and the editor agent [[cli:overkill acp stdio]].
- **The agent.** [[go:internal/agent.New]] builds an agent, and [[go:internal/agent.Agent.Run]] runs a turn of the ReAct loop with tools, compaction, memory and safety checks. See [[page:agent-loop]] and [[page:agent-tools]].
- **The API.** [[go:internal/api.NewServer]] serves JSON-RPC. [[go:internal/api.Server.handleRPC]] dispatches methods such as [[rpc:agent.send]] ([[file:internal/api/server.go#L530-L532]]). The desktop app, the TUI and other clients talk to it. See [[page:rpc-api]].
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
- [[page:acp-stdio]]: Overkill as an Agent Client Protocol agent for editors such as Zed.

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

The extractors turn source into a graph. Go declarations come from a type-checked load for both Windows and Linux. The desktop, TUI, web, VS Code and website files are read by a tokenizer written for this tool. The unit of clustering is a Go package, or a single file for packages over 600 symbols, or a frontend file. The units are clustered by how strongly they call each other, and a rule matching each group's files and feature categories names it. Groups that match the same rule share a page. A small subsystem that sits inside a bigger group still gets its own page when its rule matches enough code, which is how Browser, media & vision and Diagnostics & health appear. So a page can hold some code that its title does not suggest.

The Subsystems table below counts each page's files, lines, symbols and features, and The graph section counts nodes and edges by kind. Most edges are calls and uses; the rest record containment, interface dispatch, registrations, handlers, UI bindings, config reads and writes, and events.

## Feature status

Each catalogued feature gets a UI status from the cheapest chain found from its seeds to a UI element. The table at the end of this page counts them.

- **confirmed:** a chain ends at a UI element the catalog expects.
- **generic:** chains reach only UI shared by many features, such as the chat send path.
- **via_chat:** reachable only by the agent calling a tool from chat.
- **derived:** a chain reaches a specific UI element the catalog did not name.
- **claimed_only:** a UI is named, but no chain reaches it. Its badge reads "??claimed" in the feature list.
- **??:** nothing reaches any UI.

Each feature also has a claim check: it matches its claim, is partial, or contradicts it. Feature pages give each verdict and the line evidence, and docs/featuremap/REPORT.md lists the contradictions. The `??` and contradicting features are the best list of what to fix or stop advertising; each subsystem page lists its own under "Known gaps".

## Regenerating

Run the pipeline and then the citation gate:

```sh
node tools/featuremap/run.mjs
node tools/featuremap/wiki.mjs --check
```

The pipeline runs offline. The gate fails a prose page that names a symbol, path or line the graph and the files on disk do not have.
