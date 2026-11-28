# Overkill feature map

A graph of what Overkill is made of, built by code from the source. Every Go
declaration, struct field, RPC method, HTTP route, config key, CLI command,
agent tool, slash command, event, Electron IPC channel, preload API, JS
function and UI element is a node. Calls, registrations, config reads and
writes, events and UI bindings are edges. On top of the graph, each product
feature in `tools/featuremap/features.json` is chained to the UI element that
exposes it. A feature with no chain is flagged `"ui": "??"`.

## Regenerate

```sh
make featuremap                      # or: node tools/featuremap/run.mjs
node tools/featuremap/run.mjs --hash # same, then print SHA-256 of every file in docs/featuremap
```

`run.mjs` runs three steps in order, offline:

1. `tools/featuremap/goextract` (Go, `golang.org/x/tools/go/packages`) writes `raw/go.json`.
   It runs with `GOPROXY=off GOWORK=off`, loads the main module read-only for GOOS windows and linux, and skips tests.
2. `tools/featuremap/jsextract.mjs` (Node built-ins only, with its own tokenizer) writes
   `raw/desktop.json`, `raw/tui.json`, `raw/website.json` and `raw/frontend-stats.json`.
3. `tools/featuremap/build.mjs` merges these and writes `graph.json`, `bridges.json`, `chains.json` and `coverage.json`.

A warm run takes about 30 seconds. The first Go run on a cold build cache takes about 6 minutes.

## Files

| File | Tracked | What it is |
|---|---|---|
| `graph.json` | no (about 26 MB, see `.gitignore`) | The merged graph: every node and edge from the raw files, plus derived `matches` edges. |
| `bridges.json` | yes | How well the Go side and the frontends join, for each bridge kind. Lists RPC methods a frontend calls that have no Go handler, Go handlers no frontend calls, config keys a frontend writes that no Go field reads, Go config keys the desktop never writes, events emitted but never listened to (and the reverse), IPC channels registered but never invoked (and the reverse), push channels, preload APIs with no renderer caller, CLI/HTTP/slash joins, and the detected dispatchers. |
| `chains.json` | yes | For each feature: up to 3 shortest chains to a `ui:*` node for each chain type. Each feature also carries `ui`, `ui_evidence`, `ui_quality`, `seed_issues` and `seeds_missing`. When a chain type finds nothing, `tried` records where it stopped and why. |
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
- In `graph.json`, a node that came from more than one source keeps the location of the defining side (Go first, then desktop, then TUI, then website). It has `sources` (sorted), `sites` (one `source:file:line` per sighting), and `by_source` for any property whose value differs between sources. List-valued props are unioned.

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
| `ui:<desktop\|tui\|remote\|doom>#<element id or stable selector>` | ui |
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
| `invokes` | code to an ipc channel, preload API, rpc, http route, CLI command or slash command it calls (preload to ipc too) |
| `handles` | ipc channel to its main-process handler |
| `renders` | JS to a UI element it creates, updates or reads |
| `binds` | UI element to the handler wired to its click, input or key |
| `matches` | derived by `build.mjs`: a frontend `http:<METHOD> <path>` call to the Go `http:ANY <path>` route on exactly the same path |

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
- Search is level-order BFS. At every level, nodes are expanded in id order, and their neighbours in (node, edge kind, location) order. The first parent found is kept. So each chain is a shortest one, and ties go to the lexicographically smaller id. Every search stops at depth 24.
- Up to 3 chains are kept for each chain type. The shortest comes first, then chains from seeds not yet covered, then chains on surfaces not yet covered.
- `gopkg:` seeds expand to every declaration in the package. `ui:` seeds are curated evidence. They are reported in `ui_seeds` and are not used as start nodes, so they cannot hide whether the code is wired to a UI.
- **Dispatchers**: a Go function holding a method switch, such as `handleRPC`, is registered by every rpc it routes. A node counts as a dispatcher when a bridge node registers both it and a handler it calls. Chains and coverage skip `registers` edges into dispatchers and never step onto one while walking callers. The list is in `bridges.json` under `dispatchers`.
- `js:?unresolved` placeholders are never traversed.
- Flags on chains: `weak_links` lists reasons to doubt a chain:
  - the seed is a whole package;
  - the chain reaches an agent tool only through `tools.Tool.Execute` (the model calls tools at runtime, so the UI is the chat box);
  - a route or method is registered in several packages;
  - an event is joined by name only;
  - a TUI component renders itself.

  Output chains also carry `event_join`: `wire-mapped` or `name-only`.
- Per feature:
  - `ui` is the sorted list of UI ends, or `"??"`.
  - `ui_evidence` is `derived`, `curated`, `derived+curated` or `none`.
  - `ui_quality` is `direct` when at least one chain has no weak link.
  - `seed_issues` lists one-sided bridges on the seeds themselves (no handler, no caller, not read, not written).
  - `seeds_missing` lists seeds absent from the graph, with `did_you_mean` ids of the same name.

## Coverage rules (`coverage.json`)

For each feature, coverage starts from its seeds, with `gopkg` seeds expanded and `ui` seeds included. It walks forward over `uses`, `dispatch`, `registers`, `binds`, `invokes` and `handles`, with no depth limit, skipping dispatcher `registers` edges. `binds`, `invokes` and `handles` are included so that frontend seeds reach the code they run. Each `go:` symbol (func, method, type, field, var, const) and each `js:` function then gets one of three values:

- the list of feature ids that reach it, when at most 25% of features do (67 of 268 today);
- `shared:<n>`, when more do;
- `??` (orphan), when none do.

## What is deterministic and what is curated

Everything except the feature seeds is computed from the source. Nothing runs an LLM or reads the clock:

- Inputs are read in sorted order, and every list is sorted before it is written.
- No output depends on map iteration order.
- No output contains a timestamp.

The same commit gives byte-identical output, which `run.mjs --hash` lets you check.

The only curated input is `tools/featuremap/features.json`, especially each
feature's `seeds`. It is generated from `tools/featuremap/catalog.py` and
`catalog_parts/` by `build_features.py`, which also resolves every quoted
source to its line. Change seeds there, not in the outputs. A feature without
good seeds gets `"??"` or weak chains, which is the signal to improve its seeds.

## Known gaps

The extractor gaps are listed in their own headers and the `known_gaps` notes of each run. These matter most when reading chains:

- Calls through function values, callbacks or handler maps in Go become `uses` edges to the field or var, not to the function stored in it. Code inside function literals is credited to the enclosing declaration. One example: `cronHandlers` is the handler of every `cron.*` method.
- One `event:` namespace holds Overkill stream events, Electron and Node emitter events and third-party protocol events. Identical names merge, so name-only event joins are flagged.
- An HTTP path served by more than one Go server (for example `/health` in `internal/api` and `internal/automation`) is one node. Chains through it are flagged.
- Frontend config writes whose key comes from runtime data (the desktop exclusives `nestedPatch(key, value)`) are listed under `bridges.json` `cfg.dynamic_frontend_writes`.
- `config.update` accepts hand-written aliases, such as `compaction.soft_trigger` for `soft_trigger_percent`. So some "frontend writes without Go field" entries are aliases, and `go_near_match` points at the likely field.
- When a desktop CLI call picks its subcommand at runtime, as in `['cron', action, …]`, the call joins only the parent command (`cli:overkill cron`).
- A JS function that serves several IPC channels (for example `createChatCalls.goal*` for `goalPause`, `goalResume` and `goalClear`) is one node, so a chain may name a sibling channel.
- Agent tools have no static caller. Their entry chains go through the agent loop and are flagged.
