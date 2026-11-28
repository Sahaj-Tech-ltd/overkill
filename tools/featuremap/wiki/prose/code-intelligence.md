This page covers how Overkill finds its way around source code and library documentation without external services: a trigram code index with symbol-aware ranking, precise navigation from SCIP files, a local documentation index, a ranked repository map, and a lookup from code to the feature map. The packages are pure Go plus the git CLI ([[file:internal/codeintel/engine.go#L1-L11]]). Agents reach all of it through tools; people reach it through the CLI and the desktop's repo map action; the desktop code search panel is built but never loads (see Known gaps).

## The code index

[[go:internal/codeintel.Engine]] owns the indexes on disk and caches loaded ones. They live under [[go:internal/codeintel.DefaultDir]] (a codeintel folder under the config directory's cache, or `OVERKILL_CODEINTEL_DIR`), one folder per repository plus a list of registered repositories. Agents share one process-wide engine from [[go:internal/codeintel.Shared]] ([[file:internal/codeintel/engine.go#L101-L135]]).

### Building

[[go:internal/codeintel.Engine.Index]] normalises the root to the git work tree, registers the repository, takes a per-repository lock, loads the previous shard unless forced, builds a new one, saves it and finally ingests any SCIP files ([[file:internal/codeintel/engine.go#L291-L328]]). [[go:internal/codeintel.buildShard]] does the work ([[file:internal/codeintel/index.go#L75-L110]]):

1. It loads ignore rules with [[go:internal/codeintel.LoadIgnore]] and allows at most 63 branches.
2. Files are keyed by path and blob hash. A file identical across branches is stored once with a bit per branch, as in Zoekt ([[go:internal/codeintel.FileEntry]], [[file:internal/codeintel/index.go#L23-L37]]). Unchanged files from the previous shard are reused, which makes reindexing incremental.
3. Each file's definitions come from [[go:internal/codeintel.extractSymbols]]: the Go parser for Go files, and the repository map's tag extractor for other languages.
4. [[go:internal/codeintel.buildPostings]] records, for every trigram of the lower-cased content, the positions where it occurs, delta-encoded as varints ([[go:internal/codeintel.Shard]], [[file:internal/codeintel/index.go#L39-L60]]).

### Searching

Queries use a small subset of Sourcegraph syntax: literals with smart case, regular expressions between slashes, and `file:`, `lang:`, `repo:`, `branch:`, `rev:`, `case:` and `type:` filters ([[file:internal/codeintel/query.go#L11-L36]], parsed by [[go:internal/codeintel.ParseQuery]]). [[go:internal/codeintel.Engine.Search]] picks the repositories, builds or refreshes a missing or stale workspace index, gives the workspace a ranking bonus, and searches each shard ([[file:internal/codeintel/engine.go#L487-L546]]):

- `branch:` restricts to one indexed branch bit; an unindexed branch is an error that suggests `rev:`.
- `rev:` uses the index when the revision resolves to an indexed branch's commit; otherwise [[go:internal/codeintel.scanRevision]] scans that commit through git and the result is marked as not indexed.
- [[go:internal/codeintel.rankHits]] merges and ranks hits across repositories, with definitions above plain matches.

### Precise navigation

SCIP files are read without generated bindings: [[go:internal/codeintel.ParseSCIP]] walks the Protobuf fields with `protowire` and keeps only what navigation needs ([[file:internal/codeintel/scip.go#L73-L101]]). Each index run also ingests an index.scip file at the root or the files in the `.overkill/scip` folder when one is newer than the stored navigation data ([[file:internal/codeintel/nav.go#L159-L192]]). [[go:internal/codeintel.Engine.RunSCIPIndexers]] runs whichever scip indexers are already installed, and [[cli:overkill index scip]] exposes it. Nothing is downloaded ([[file:cmd/overkill/codeintel_cmd.go#L214-L222]]). For this repository the featuremap run writes its own Go and JS indexes there ([[feature:scip-inhouse-emitter]]).

[[go:internal/codeintel.Engine.Definitions]], [[go:internal/codeintel.Engine.References]] and [[go:internal/codeintel.Engine.Callers]] answer in mode `scip` when the symbol resolves in SCIP data, `search` when only the text index can answer, and `scip+search` when both contribute ([[file:internal/codeintel/nav.go#L486-L522]], [[file:internal/codeintel/nav.go#L587-L651]]). Callers are references grouped by their enclosing definition. [[go:internal/codeintel.Engine.DefinitionsAt]] maps a file and line to the definitions that contain it ([[file:internal/codeintel/defat.go#L9-L20]]), and [[go:internal/codeintel.Engine.ReadSlice]] returns numbered lines of one file.

[[go:internal/codeintel.Engine.Watch]] reindexes changed repositories after a 1.5 second quiet period, with a one-minute staleness poll for branch moves ([[file:internal/codeintel/watch.go#L22-L33]]). Only [[cli:overkill index watch]] starts it ([[file:cmd/overkill/codeintel_cmd.go#L272-L282]]).

## Documentation index

[[go:internal/docsctx.Open]] opens a per-workspace store ([[file:internal/docsctx/docsctx.go#L133]]). [[go:internal/docsctx.Store.discover]] finds libraries locally: the workspace itself, Go modules from the module cache, packages in node_modules and Python virtual environments. Nothing is fetched. [[go:internal/docsctx.Store.Resolve]] matches a name to library ids. [[go:internal/docsctx.Store.Query]] resolves the version, loads or builds that version's index, ranks snippets with [[go:internal/docsctx.Store.rank]], and renders them inside a token budget clamped between fixed bounds ([[file:internal/docsctx/docsctx.go#L312-L336]]).

[[go:internal/docsllm.FromEnv]] optionally adds an LLM enricher and an embedder, each only when its environment variables (prefixes `OVERKILL_DOCS_LLM` and `OVERKILL_DOCS_EMBED`) are set ([[file:internal/docsllm/docsllm.go#L30-L42]]). There is no settings field or UI for them ([[feature:docs-llm-enrichment]]).

## Repository map and feature lookup

[[go:internal/repomap.Build]] extracts definitions and references, ranks files with [[go:internal/repomap.pagerank]] over identifier references, and [[go:internal/repomap.render]] fits the map to a token budget. It is the [[tool:repo_map]] tool, the [[cli:overkill repomap]] command, and the team window's "insert a ranked map" action ([[js:desktop/src/team.js#insertRepoMap]]). See [[feature:repo-map]].

[[go:internal/featuremap.Load]] reads the committed feature map outputs, and [[go:internal/featuremap.Map.Lookup]] answers which features and UI chains own a symbol, a feature id or a file and line (a position goes through `DefinitionsAt`) ([[file:internal/featuremap/lookup.go#L96]], [[file:internal/featuremap/lookup.go#L290]]). It backs [[tool:feature_lookup]] and [[cli:overkill search feature]] ([[feature:feature-lookup]]).

[[go:internal/atomicfile.WriteFile]] is the shared crash-safe write used by the code index, the repository map cache and about 30 other packages: write to a temp file in the same folder, set permissions, fsync, then rename ([[file:internal/atomicfile/atomicfile.go#L1-L34]]).

## How it reaches people and agents

**Agent tools.** [[go:internal/tools.NewCodeIntelTools]] returns eight read-only, cancellable tools: [[tool:code_search]], [[tool:symbol_lookup]], [[tool:find_references]], [[tool:find_callers]], [[tool:read_file_slice]], [[tool:resolve_library_id]], [[tool:query_docs]] and [[tool:feature_lookup]]. They share the engine and open the docs store lazily with the docsllm options ([[file:internal/tools/codeintel.go#L16-L60]]). The tool factory registers them, with `repo_map`, for every session that has a working folder ([[file:internal/tools/factory.go#L166-L171]]).

**CLI.** [[cli:overkill index]] (with `add`, `rm`, `status`, `watch`, `scip` and `hook`), [[cli:overkill search]] (with `symbol`, `refs`, `callers`, `slice`, `blast` and `feature`) and [[cli:overkill docs]] (with `list`, `resolve`, `query` and `reindex`). The docs commands open the same store as the tools through [[go:cmd/overkill.openDocs]] ([[file:cmd/overkill/docs_cmd.go#L32-L44]]).

**Claude Code hooks.** [[go:cmd/overkill.blastHookContext]] adds blast-radius context in `overkill hook`: before ExitPlanMode, the call sites of symbols a plan names ([[go:internal/codeintel.Engine.PlanBlastRadius]]); after an edit, references to changed or removed definitions in files the session has not edited ([[go:internal/codeintel.Engine.EditBlastRadius]]). It is called from [[go:cmd/overkill.hookPreTool]] and [[go:cmd/overkill.hookPostTool]] ([[file:cmd/overkill/hook.go#L170-L173]]). It is off unless `OVERKILL_BLAST_RADIUS` is set or the blast_radius flag is on in features.toml ([[go:cmd/overkill.blastRadiusEnabled]], [[file:cmd/overkill/codeintel_hook.go#L22-L53]]), and it only reads an existing index.

**Desktop.** [[js:desktop/src/codeintel-panel.cjs#CodeIntelPanel]] runs the CLI with `--json` for the workspace ([[file:desktop/src/codeintel-panel.cjs#L80-L103]]), and the main process registers its handlers as `desktop:codeintel:*` IPC channels ([[file:desktop/src/main.cjs#L354-L356]]). The renderer half, [[js:desktop/src/codeintel-panel.js#build]], draws a dialog with search, a source preview with definition, references and callers buttons, index status with reindex, and a docs tab ([[js:desktop/src/codeintel-panel.js#findLibs]], [[js:desktop/src/codeintel-panel.js#askDocs]]).

## Known gaps

- [[feature:desktop-code-search-panel]]: the panel never loads. index.html includes the renderer script ([[file:desktop/src/index.html#L21]]), but the main window cancels every request not on its bundled-file allowlist ([[file:desktop/src/main.cjs#L88-L93]]), and that list names the git graph script but not the code search panel script ([[file:desktop/src/main.cjs#L60]]). So the panel's global open function is never defined: the sidebar button [[ui:desktop#team-codeintel-open]] gets no handler from [[js:desktop/src/codeintel-panel.js#wire]] ([[file:desktop/src/codeintel-panel.js#L248-L251]]), and the palette entry is a silent no-op ([[file:desktop/src/team.js#L2755]]). The IPC handlers behind it are registered but unused, which is why they appear as dead code.
- [[feature:blast-radius-hooks]]: the desktop's flag checkboxes come from team-extras, whose feature list does not include blast_radius, so the switch is not shown until features.toml already has the section.
- [[feature:docs-context-index]]: the Go module cache is found only from the GOMODCACHE environment variable, then GOPATH, then the home default ([[file:internal/docsctx/discover.go#L455-L469]]). A cache configured with `go env -w` is missed.
- [[feature:code-index-watch]] and [[feature:docs-cli]] have no UI by design; they are command-line only.
- [[go:internal/codeintel.Query.Matcher]] has no caller.
