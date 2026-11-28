# Overkill feature map

A graph of what Overkill is made of, built by code from the source. Every Go
declaration, struct field, RPC method, HTTP route, config key, CLI command,
agent tool, slash command, event, Electron IPC channel, preload API, JS
function and UI element is a node. Calls, registrations, config reads and
writes, events and UI bindings are edges. On top of the graph, each product
feature (`tools/featuremap/features.json`, refined by the curated files in
`tools/featuremap/mapping/`) is chained to the UI element that exposes it, and
gets a `ui_status`. A feature with no chain is flagged `"ui": "??"`, or
`"??claimed"` when a UI is claimed for it but no chain reaches one.

## Regenerate

```sh
make featuremap                      # or: node tools/featuremap/run.mjs
node tools/featuremap/run.mjs --hash # same, then print SHA-256 of every file in docs/featuremap (not _tmp/),
                                     # of features.json and of mapping/*.json

# build only (reuses raw/*.json), into a private folder, for some features:
node tools/featuremap/build.mjs --out docs/featuremap/_tmp/<label> --only <id>,<id>
```

`build.mjs` options:

- `--out <dir>`: write the outputs to that folder (relative to the repo root). Checkers use
  `docs/featuremap/_tmp/<label>/` (gitignored) so that concurrent builds do not overwrite each other.
  `graph.json` is written only when the folder is `docs/featuremap`, or with `--graph`.
- `--only <ids>`: find chains only for these feature ids (comma separated). `chains.json` then lists only
  them and `summary.only` names them. Coverage and `members.json` still use every feature, so they match a full build.
  Each feature is searched on its own, so its entry is the same as in a full build.
- `--mapping <dir>`: read the curated mapping files from another folder (default `tools/featuremap/mapping`).
- `--features <file>`, `--raw <dir>`, `--root <repo>`: other inputs.

`run.mjs` runs these steps in order, offline:

1. `tools/featuremap/goextract` (Go, `golang.org/x/tools/go/packages`) writes `raw/go.json`.
   It runs with `GOPROXY=off GOWORK=off`, loads the main module read-only for GOOS windows and linux, and skips tests.
2. `tools/featuremap/jsextract.mjs` (Node built-ins only, with its own tokenizer) writes
   `raw/desktop.json` (`desktop/src`, including the phone remote page), `raw/tui.json` (`tui/src`),
   `raw/web.json` (`internal/web/static`, the browser SPA `overkill web` embeds and serves),
   `raw/ide.json` (`ide/vscode`, the VS Code extension), `raw/website.json` and `raw/frontend-stats.json`.
3. `tools/featuremap/build.mjs` merges these, applies the curated mapping, and writes `graph.json`, `bridges.json`,
   `chains.json`, `coverage.json` and `members.json`. It takes about 9 seconds.
4. `tools/featuremap/report.mjs` writes `REPORT.md` from the generated files only (summary, ?? features, claim
   contradictions, stub/missing implementations, bridge breaks, orphan packages, one row per website exclusive).
5. `tools/featuremap/viewer.mjs` writes `index.html`, one self-contained page (inline CSS/JS, no network).
6. `tools/featuremap/viewer_check.mjs` parses the JSON embedded in `index.html`, checks its counts against `REPORT.md`
   and `chains.json`, and runs the page script in a small stand-in DOM (no browser). A failed check stops `run.mjs`.

`report.mjs`, `viewer.mjs` and `viewer_check.mjs` share their loader, `tools/featuremap/fmdata.mjs`.

A warm run takes about 30 seconds. The first Go run on a cold build cache takes about 6 minutes.

## Files

| File | Tracked | What it is |
|---|---|---|
| `graph.json` | no (about 26 MB, see `.gitignore`) | The merged graph: every node and edge from the raw files, plus derived `matches` edges. |
| `REPORT.md` | yes | The readable report: summary counts, every `??`/`??claimed` feature with where its search stopped, claim contradictions with file:line, stub/missing implementations, bridge breaks, top orphan packages and the 32 website exclusives. Go ids are written `go:~/...` (module path dropped). |
| `index.html` | yes (about 4 MB; `docs/featuremap/.gitignore` re-includes it over the root `*.html` rule) | The viewer. Features tab: search and filters (tier, category, ui_status, claim_check, implementation), claim and sources, seeds, every chain as a vertical step diagram with file:line per step (a missing UI end is a `??` box), ui_expected vs derived, evidence, history and members by kind (counts plus the top 50 member ids). Symbols tab: any graph node id or name, with the features that own it, `shared`, or orphan. Bridges tab: every bridge break list and the orphan packages. Light and dark follow the system. |
| `bridges.json` | yes | How well the Go side and the frontends join, for each bridge kind. Lists RPC methods a frontend calls that have no Go handler, Go handlers no frontend calls, config keys a frontend writes that no Go field reads, Go config keys the desktop never writes, events emitted but never listened to (and the reverse), IPC channels registered but never invoked (and the reverse), push channels, preload APIs with no renderer caller, CLI/HTTP/slash joins, and the detected dispatchers. |
| `chains.json` | yes | For each feature: up to 3 cheapest chains to a `ui:*` node for each chain type, `ui_status`, `chain_text` (the best chain on one line) and `best_chain`. Each feature also carries `ui`, `ui_expected`, `ui_evidence`, `ui_quality`, `seed_issues`, `seeds_missing` and the curated overlay fields. When a chain type finds nothing, `tried` records where it stopped and why. `summary` counts statuses and lists `input_errors` and `input_warnings` from the mapping files. `hubs` lists the nodes searches do not expand through. |
| `members.json` | yes | For each feature: every node it owns (reached forward from its seeds, owned rather than shared), grouped by node kind and then by Go package or JS file. Also the orphan Go/JS symbols, grouped by package with counts. This is the "every symbol mapped to a feature" view. |
| `_tmp/<label>/` | no | Private builds made with `build.mjs --out`. |
| `coverage.json` | yes | For each Go/JS symbol: the features that own it, `shared:<n>`, or `??` (orphan). Also counts by package and by feature. |
| `raw/*.json` | no (regenerated) | Output of each extractor, in the shared graph format. |
| `raw/surfaces.json` | yes | Input to the catalog scripts (`tools/featuremap/surfaces.py`, `build_features.py`). `run.mjs` does not regenerate it, and `build.mjs` skips it. |

## Shared graph format

Every raw file and `graph.json` uses this shape:

```json
{ "source": "<name>", "nodes": [ {"id","kind","name","file","line", ...props} ], "edges": [ {"from","to","kind","file","line"} ] }
```

- Paths are relative to the repo root, with forward slashes. Lines are 1-based.
- Nodes are sorted by id. Edges are sorted by `(from, to, kind, file, line)`. Neither list has duplicates.
- In `graph.json`, a node that came from more than one source keeps the location of the defining side (Go first, then desktop, then TUI, then web, then ide, then website). It has `sources` (sorted), `sites` (one `source:file:line` per sighting), and `by_source` for any property whose value differs between sources. List-valued props are unioned.

### Node ids

| Id | Kind |
|---|---|
| `gopkg:<importpath>` | gopkg |
| `go:<importpath>.<Name>` | func, type, var, const |
| `go:<importpath>.<Type>.<Method>` | method (interface methods carry `abstract`) |
| `go:<importpath>.<Type>.<Field>` (nested anonymous: `<Type>.<Outer>.<Inner>`) | field |
| `rpc:<method>` | rpc |
| `http:<METHOD> <path>` (`ANY` when the route has no method) | http |
| `cfg:<dotted toml key>` (slices are `key[]`, maps are `key.*`) | cfg |
| `cli:<command path>` | cli |
| `tool:<agent tool name>` | tool |
| `slash:<desktop\|tui\|gateway\|core>:/<name>` | slash |
| `event:<type>` | event |
| `ipc:<channel>` | ipc |
| `preload:<api path>` | preload |
| `js:<file>#<function>` (`js:?unresolved#…` marks calls that could not be resolved) | jsfunc |
| `ui:<desktop\|tui\|remote\|doom\|web\|ide>#<element id or stable selector>` (an element with no id, no `data-*` attribute and no handler is `[aria-label=<label>]`; a VS Code command is `ui:ide#command:<id>`) | ui |
| `site:<page>#<feature slug>` | claim |

The Go module path is `github.com/Sahaj-Tech-ltd/overkill`, so Go ids look like
`go:github.com/Sahaj-Tech-ltd/overkill/internal/api.Server.handleRPC`.

### Edge kinds

| Kind | Meaning |
|---|---|
| `contains` | package to declaration, type to field or method, cfg parent key to child key, CLI command to subcommand, JS function to an inner function |
| `uses` | code references a symbol (a call, a field read or write, a var, const or type use). Go keeps one location per `(from, to)` pair. |
| `implements` / `dispatch` | concrete method to the interface method it satisfies / interface method to the concrete method |
| `registers` | rpc, http, cli, tool or slash node to its handler code (an event to the constant that defines it) |
| `reads_cfg` | cfg key to the Go field that holds it |
| `writes_cfg` | frontend code to the cfg key it writes |
| `emits` / `listens` | code to an event it produces / handles. `event -emits-> event` maps a Go enum to its wire name (for example `agent.EventDone` to `done`). |
| `invokes` | code to an ipc channel, preload API, rpc, http route, agent tool, CLI command or slash command it calls (preload to ipc too). A CLI command run to completion (`execFile` and the runner functions built on it) is `invokes`. |
| `launches` | frontend code to a CLI command it starts as a long-lived child process: `spawn`/`fork` (also `spawnImpl`, `spawnProcess`) of the overkill executable, and `{command: <overkill executable>, args: [...]}` process specs (MCP server entries). Examples: `overkill desktop-server`, `tools-mcp`, `gateway --relay`, `daemon start`. Chains and coverage do not follow it, because such a child serves the whole backend (the frontend reaches its features through RPC); `bridges.json` counts it as a CLI caller. |
| `handles` | ipc channel to its main-process handler |
| `renders` | JS to a UI element it creates, updates or reads |
| `binds` | UI element to the handler wired to its click, input or key |
| `matches` | derived by `build.mjs`: a frontend `http:<METHOD> <path>` call to the Go `http:ANY <path>` route on exactly the same path |

## Curated inputs (`tools/featuremap/mapping/`)

`features.json` is the catalog: every feature's claim, cited sources and coarse
seeds. The curated part of a mapping round lives in `tools/featuremap/mapping/`,
one file per slice. `build.mjs` applies it in this order:

1. `features.json`. Its `ui:*` seeds become `ui_expected`.
2. `new-features.json`, if present: whole new feature objects (`id`, `name`, `category`, `claim`, `sources`, `tier`,
   plus any overlay field). A missing `name`/`category`/`claim`/`sources`/`tier` is a warning. An id that already exists is an error, and the entry is skipped.
3. Every `part-*.json`, sorted by filename. Each entry names an existing feature `id` and replaces these fields when it sets them:
   `seeds`, `ui_expected`, `implementation`, `claim_check`, `claim_note`, `evidence`, `history`. When two files set the same
   feature, the later file wins for the fields it sets, and a warning names both.

A file may hold `[entry, ...]`, `{"features": [...]}`, `{"entries": [...]}` or `{"<id>": {...}}`.
`seeds` and `ui_expected` must be lists of strings. The other fields are copied as given into the feature's `chains.json` entry.
Bad input never stops the build. Each problem is listed in `chains.json` `summary.input_errors` (the file, entry or field was
skipped) or `summary.input_warnings` (applied, but worth a look), sorted by file, id and message:

- a file that does not parse, or has another shape;
- an entry without a string `id`, or with an id that no feature has;
- a `seeds`/`ui_expected` value that is not a list of strings;
- fields that are not overlay fields (warning, ignored);
- `ui:*` ids in `seeds` (warning; they are moved to `ui_expected`, because a UI element is evidence, not a start node);
- unknown `--only` ids.

Each feature entry in `chains.json` records `overlays` (the files that touched it), `seeds_from` (when the seeds did not come
from `features.json`), `new_feature`, and `ui_expected_missing` for expected ids absent from the graph.

## Chain rules (`chains.json`)

Each chain runs from a seed to a `ui:*` node. Each step is
`{id, kind, file, line, edge_kind_to_next, dir, edge_at}`. `dir` is `->` when
the edge points toward the UI end and `<-` when it points back toward the seed.
`edge_at` is the source line of the edge. `text` gives the same chain on one
line.

- **entry**: walk callers from the seed. That means going backwards along `uses`, `dispatch`, `registers`, `handles`, `invokes`, `binds` and `matches` until a UI node is reached:
  `ui -binds-> js -invokes-> preload -invokes-> ipc -handles-> js -invokes-> rpc -registers-> handler -uses-> … -> seed`.
  There is one more allowed step: a TUI function that renders its own component (`App -renders-> ui:tui#App`). It is flagged as a weak link.
- **config**: start at the seed and follow `uses`, `registers` or `dispatch` forward, at most 3 hops, until reaching a Go field that a cfg key `reads_cfg`. Only nodes inside the seed's packages are expanded, but fields in any package may be entered. From the cfg key, go to a frontend writer (`writes_cfg`) or to Go code that names the key, then walk callers as in the entry chain until reaching a UI node.
- **output**: start at the seed (or code it calls, at most 3 hops) and follow `emits` to an event, then optionally to its wire-name event. Then go to a listener (`listens`), then at most 3 `uses`/`invokes` hops, then `renders` to a UI node.
- Search is a deterministic Dijkstra over (node, phase) states. Entering node X costs
  `1000 * (1 + log2(1 + deg(X)))`, rounded to an integer, where `deg(X)` counts X's edges of every kind except `contains` and
  `implements` (which mirrors `dispatch`). Integer costs keep sums exact. The heap key is `(cost, state)`, and states are
  numbered in node id order, so ties go to the smaller id and a state keeps the first parent that reached it at its final cost.
  A chain through a busy node, such as a root component or a big handler, therefore costs more than one through specific code.
  Every chain records its `cost` next to `length` (hops). A search stops at 24 hops.
- **Hubs**: searches never expand through a hub, unless the hub is a start node. A hub can still be entered, so it can end a
  dead branch, which `tried` then names. The rule is derived from the graph: a Go/JS symbol is a hub when its number of distinct
  `uses` callers is at or above the 98th percentile of that number over all Go/JS symbols that have a caller (and at least 8).
  That is 14 callers today, which makes 345 hubs: DOM helpers (`team.js#$`, `el`), loggers, JSON/error writers, `config.Config.Save`,
  mutex and state fields, and shared types. Abstract interface methods are exempt, because they are dispatch points such as
  `tools.Tool.Execute`. Entry points are exempt too: anything registered by an rpc/slash/http/cli/tool/ipc/event node, an ipc
  handler, or a function bound to a UI element. The threshold is in `rules.hub_threshold`, and the ids are in `hubs`.
- **Chat dispatch**: an abstract interface method that dispatches to a handler that some `tool:<name>` registers
  (`tools.Tool.Execute`, `subagent.Tool.Execute`, `toolsmcp.Tool.Execute`, listed in `rules.chat_dispatch`). A chain through one
  exists only because the model calls the tool during a chat turn. It is flagged `via_chat` and has an "agent tool" weak link.
- Up to 3 chains are kept for each chain type. Chains ending at a `ui_expected` id come first (cheapest first, flagged `ends_expected`).
  Then the cheapest chain, then chains from seeds not yet covered, then chains on surfaces not yet covered, then the rest.
- `gopkg:` seeds expand to every declaration in the package. `ui:` ids are curated evidence. They live in `ui_expected`, never in
  `seeds`, and are not start nodes, so they cannot hide whether the code is wired to a UI.
- **Dispatchers**: a Go function holding a method switch, such as `handleRPC`, is registered by every rpc it routes. A node counts as a dispatcher when a bridge node registers both it and a handler it calls. Chains and coverage skip `registers` edges into dispatchers and never step onto one while walking callers. The list is in `bridges.json` under `dispatchers`.
- `js:?unresolved` placeholders are never traversed.
- Flags on chains: `weak_links` lists reasons to doubt a chain:
  - the seed is a whole package;
  - the chain reaches an agent tool only through a chat dispatch method such as `tools.Tool.Execute` (the model calls tools at runtime, so the UI is the chat box);
  - a route or method is registered in several packages;
  - an event is joined by name only;
  - a TUI component renders itself.

  Output chains also carry `event_join`: `wire-mapped` or `name-only`.
- Per feature:
  - `ui_status`:
    - `confirmed`: a chain ends at a `ui_expected` id;
    - `derived`: a chain that does not go through chat dispatch reaches some UI, but no expected one (or none is expected);
    - `via_chat`: only chains through chat dispatch reach a UI, so the model calls it and the user cannot click it directly;
    - `claimed_only`: `ui_expected` is given but no chain reaches any UI (`ui` is `"??claimed"`);
    - `??`: nothing.
  - `best_chain` (for example `entry[0]`) and `chain_text` name the best chain. It is picked among the chains ending at an expected
    UI, else among non-chat chains, else among chat chains. Within that group, the chain with the fewest weak links wins, then the
    cheapest, then entry before config before output, then the smaller UI id.
  - `ui_expected_reached` / `ui_expected_unreached` split `ui_expected` when there are chains.
  - `ui` is the sorted list of derived UI ends, or `"??claimed"` / `"??"`.
  - `ui_evidence` is `derived`, `curated` (only `ui_expected`), `derived+curated` or `none`.
  - `ui_quality` is `direct` when at least one chain has no weak link.
  - `seed_issues` lists one-sided bridges on the seeds themselves (no handler, no caller, not read, not written).
  - `seeds_missing` lists seeds absent from the graph, with `did_you_mean` ids of the same name.

## Coverage rules (`coverage.json`)

For each feature, coverage starts from its seeds (after the mapping overlays), with `gopkg` seeds expanded and `ui_expected` elements included. It walks forward over `uses`, `dispatch`, `registers`, `binds`, `invokes` and `handles`, with no depth limit, skipping dispatcher `registers` edges. `binds`, `invokes` and `handles` are included so that frontend seeds reach the code they run. Each `go:` symbol (func, method, type, field, var, const) and each `js:` function then gets one of three values:

- the list of feature ids that reach it, when at most 25% of features do (68 of 273 today);
- `shared:<n>`, when more do;
- `??` (orphan), when none do.

`members.json` turns the same result around. For each feature, `by_kind.<kind>.<group>` lists the nodes it owns, meaning nodes it
reaches that at most 25% of features reach. Nodes of every kind except `gopkg` are listed. Go symbols are grouped by package
path relative to the module, with the name after `go:<pkg>.`, so `go:<module>/internal/api.Server.mu` is listed as
`by_kind.field["internal/api"]: "Server.mu"`. JS functions are grouped by file, with the name after `#`. Other nodes go under
`""` with their full id. `shared_reached` counts the shared nodes a feature reaches. `orphans.<package>` gives `count` and the
`names` of the Go/JS symbols that no feature reaches.

## What is deterministic and what is curated

Everything except the feature catalog and the mapping files is computed from the source. Nothing runs an LLM or reads the clock:

- Inputs are read in sorted order, and every list is sorted before it is written.
- No output depends on map iteration order.
- No output contains a timestamp.
- Search costs are integers, and every tie is broken by node id.
- Mapping files are read in filename order, and input errors and warnings are sorted.

The same commit gives byte-identical output, which `run.mjs --hash` lets you check.

The curated inputs are `tools/featuremap/features.json` and `tools/featuremap/mapping/*.json`,
especially each feature's `seeds` and `ui_expected`. Precise seeds go in the mapping part files.
The catalog, `features.json`, It is generated from `tools/featuremap/catalog.py` and
`catalog_parts/` by `build_features.py`, which also resolves every quoted
source to its line. Never edit the outputs. A feature without
good seeds gets `"??"` or weak chains, which is the signal to improve its seeds.

## Extraction rules worth knowing

These are general rules in the extractors (not special cases keyed on a file). Each one closes a class of gaps:

- **Loops.** `for (const x of X)`, `for (const [k, v] of Object.entries|keys|values(X))` and `X.map/forEach/flatMap(...)` bind
  their variables to X's items when X is a literal list or object (inline or a const), including lists of lists
  (`[[s.pickMode, 'mode'], ...]`) and lists of objects. A loop over a member of an enclosing loop's variable
  (`for (const f of spec.fields)`) is resolved per outer item. Element lookups, `addEventListener` receivers, builder `id`
  props, CLI words and TOML lines inside a loop are evaluated once per item, so `$(id)` over an id-to-handler map
  (`SIDE_ACTIONS`), `$(`team-tab-${name}`)` over a list and `el('button', {id: `mem-tab-${t.id}`})` over a table give one
  concrete UI node per item, bound to that item's handler. The wildcard node (`team-tab-*`) is kept as well.
- **Element receivers.** `els.cancelBtn` (an object of `$('#x')` lookups), `s.pickMode` (assigned from a builder call),
  getters built on `querySelector` as well as `getElementById`, and shorthand `{id}` props whose value is a template const.
  An alias only counts inside the function that declares it.
- **Builders** are found to any depth (`el` -> `button` -> `busyButton`). A builder that passes its parameter, or an inline
  function calling it, into another builder's handler slot binds that event too.
- **Tables of objects.** `TABS.find(t => t.id === V).render(pane)`, `const tab = TABS.find(...); tab.render(...)` and
  `TABS[i].render()` call the `render` of every element, or only the elements whose key equals V when V evaluates.
- **Prototype mixins.** `Object.assign(C.prototype, OBJ)`, also through an installer called with the class
  (`installTeams(AgentHub)`, `require('./x.cjs').installTeams(AgentHub)`), adds OBJ's functions to C.
- **Forwarders.** A function that passes its parameter on as an RPC method (`backend.call(method)`) or as the `name` of an
  agent-tools call (`otools.call({name, args})`) makes every caller's literal at that position an `invokes` of `rpc:<m>` /
  `tool:<name>` (`useSessionStatus(..., 'tests.results')`, `memCall('tag_list')`). Fetch wrappers work through method calls
  (`api.req('/api/x')`).
- **CLI.** Any function that launches the overkill executable (`spawn|execFile|fork(-Sync|-Impl|-Process)` with an
  `executable`/`overkillExecutable` first argument) passing its parameter as the argument list is a runner; wrappers are
  found through bare and method calls. Argument lists may hold ternaries (`['extensions', on ? 'enable' : 'disable']`), be a
  ternary of two lists, or be a const bound to a list literal. Cobra `Aliases` get their own `cli:` nodes (`alias_of`).
- **React.** `const X = useCallback(fn)` makes X the function; `const m = useMemo(() => new C())` makes m an instance of C;
  `const {a, b} = useHook()` resolves a and b in the object the hook returns; `const run = opts.run || ((a) => ...)` binds the
  fallback function.
- **Events.** Go `a.emit("name", ...)` / `bus.Emit(KindX, ...)` (a module function named `emit*` whose first parameter is an
  event-named string or event enum) emits `event:<name>`. JS `emitter.listeners('x')` emits `x`;
  `TYPES.includes(event.type)` over a string list listens to each.
- **Config.** `configSet({key: 'a.b'})`-style calls with a literal dotted key, and data-driven TOML writers that push
  `[section]` and `key = value` lines into an array inside loops (the desktop gateway relay config), write `cfg:` keys.
- **Servers.** Local HTTP routes matched by a regex literal (`/^\/api\/sessions\/([^/]+)\/(send|stop)$/.exec(p)`) become one
  route per alternative. A route a frontend local server registers is not joined to a Go route of the same path. The browser
  SPA's same-origin calls join the Go web server's method-less routes (`http:ANY`), a dynamic segment going to the subtree
  route (`/api/sessions/`).
- **Go RPC.** `Register("ping", fn)` counts when the same `Register` also registers dotted methods, and module `Call("ping", …)`
  client calls invoke registered methods. A cobra handler written as a function literal inside `init` registers the
  symbols that literal uses, not the whole `init` (which reaches `rootCmd` and so every command).
- Go test-support packages (a name ending in `test`, such as `gatewaytest`) that no loaded package imports are skipped.

## Known gaps

The extractor gaps are listed in their own headers and the `known_gaps` notes of each run. These matter most when reading chains:

- Calls through function values, callbacks or handler maps in Go become `uses` edges to the field or var, not to the function stored in it. Code inside function literals is credited to the enclosing declaration. One example: `cronHandlers` is the handler of every `cron.*` method. Another: `pipeline_run` gets its provider from a context value (`pipeline.WithProvider`, `internal/agent/react.go:435`), which has no edge.
- JS code inside callbacks that are not handlers (an `app.whenReady().then(...)` body, `desktop/src/main.cjs:119-120`) is credited to the enclosing function.
- Interface dispatch reaches every implementation, including ones nothing constructs (`memoryArchiverAdapter`, `sycophancyFilterAdapter`, `subagent.EnforcedTool`), and runtime nil guards (dependencies installed only by `overkill run`, `Dispatcher.Bookmark` never assigned) are not modelled.
- One `event:` namespace holds Overkill stream events, Electron and Node emitter events and third-party protocol events. Identical names merge, so name-only event joins are flagged. Examples: `fire` (desktop `Triggers` and `Scheduler`), `error` (agent events, `ChildProcess` errors, `browser.onEvent`).
- An HTTP path served by more than one Go server (for example `/health` in `internal/api` and `internal/automation`) is one node. Chains through it are flagged. The browser SPA's calls are assumed to go to method-less Go routes.
- Frontend config writes whose key comes from runtime data (the desktop exclusives `nestedPatch(key, value)`, `features.toml` flags written by `readFeatures`/`setFeature`, which have no `cfg:` nodes at all) are listed under `bridges.json` `cfg.dynamic_frontend_writes` when they go through `config.update`.
- `config.update` accepts hand-written aliases, such as `compaction.soft_trigger` for `soft_trigger_percent`. So some "frontend writes without Go field" entries are aliases, and `go_near_match` points at the likely field.
- When a desktop CLI call picks its subcommand from runtime data, as in `['cron', action, …]`, the call joins only the parent command (`cli:overkill cron`). The same holds for RPC names built at runtime (`backend.call('evolution.' + input.operation)`).
- A JS function that serves several IPC channels (for example `createChatCalls.goal*` for `goalPause`, `goalResume` and `goalClear`, or the one handler `register(`desktop:coordination:${operation}`, ...)` creates for every coordination channel) is one node, so a chain may name a sibling channel.
- Callbacks held in React state or passed in through dependency injection (`clarifyCallback` in `tui/src/app.tsx`, the contract editor injected into `desktop/src/workspace.js`) stay `js:?unresolved`. TS parameter types are not used, so calls on a typed parameter (`backend.streamCall(...)` in `use-chat.ts`) resolve only through the RPC rule, not to `BackendClient.streamCall` and `GET /stream`. Palette entries built by `[...].map(name => ({...}))` (the TUI theme commands) get no `slash:` nodes.
- Data links that go through files rather than code (the desktop `AccountStore` and Go `claudecode.Store` sharing `accounts.json`, the chat backend's `OVERKILL_HOME` versus the panels' default home) are not modelled.
- `launches` edges are not followed by chains, so a feature only reachable through a long-lived child process (a channel gateway started by the desktop `gateway --relay`) is not credited to the button that starts it.
- Display-only elements (render targets filled from responses, such as `exclusives-list`, form inputs read on submit) have no `binds` edge and cannot end an entry chain; `contains` edges between UI nodes are not followed.
- Installers, release scripts, Docker files and license files (`install.sh`, `install.ps1`, `scripts/*`, `Dockerfile`, `docker-compose.yml`, `LICENSE-*`) are not source the extractors read.
- Agent tools have no static caller. Their entry chains go through the agent loop and are flagged (`via_chat`).
- Which UI a chat-only chain ends at (for example `compact-now` rather than `composer`, since both call `submitMessage`) is decided
  by cost. Read `ui_status: via_chat` as "the chat box".
