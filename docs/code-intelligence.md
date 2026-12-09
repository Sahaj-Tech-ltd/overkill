# Code intelligence and docs context

Overkill's own agent and the Claude Code and Codex sessions it drives can get codebase and library context without grep loops. There are two retrieval planes, both local:

| Plane | Package | What it is like | What it gives |
|---|---|---|---|
| Code | `internal/codeintel` | Sourcegraph (Zoekt + SCIP) | indexed search with ranked definitions, go-to-definition, references, cross-repo callers, file slices |
| Docs | `internal/docsctx` | Context7 | library docs as TITLE / DESCRIPTION / CODE snippets, ranked and cut to a token budget |

Everything runs on this machine. Nothing is uploaded, and nothing is downloaded unless you install a SCIP indexer or configure a model endpoint yourself.

## Code plane

### Index

`overkill index` builds a trigram index of the current git repository. Index another repository by passing its path.

- **Content.** Every text file is stored with positional trigrams: for each case-folded 3-byte sequence, the list of (file, offset) pairs where it occurs, varint delta-encoded. This follows Zoekt's design. A literal search intersects the rarest trigrams *at the right distances*, so files that merely contain the letters somewhere are dropped before any regex runs. Regexps are planned into AND/OR trees of required literals (as in Google codesearch) and checked only on candidate files.
- **Symbols.** Go is parsed with `go/parser`, which gives exact ranges and receivers (`Server.Serve`). JS/TS, Python, Rust and Java use the repo map's line rules (`internal/repomap`), and ranges come from indentation. Matches on a definition rank far above plain mentions; this is the equivalent of Zoekt's ctags boost. Test files and generated files (`Code generated … DO NOT EDIT`, `*.pb.go`, `@generated`) rank lower.
- **Ignore.** `.overkill/codeintel-ignore` and `.sourcegraph/ignore` use gitignore syntax. `vendor/`, `node_modules/`, `third_party/`, lock files, minified bundles, binaries and files over 1 MiB are always left out. In a git repository, `.gitignore` applies too, because the file list comes from `git ls-files`.
- **Branches.** `overkill index --branch main --branch release-1.2` adds branches, tags or commits to the same index. A file that is identical across branches (same path and git blob) is stored once, with one bit per branch (Zoekt's branch bitmask). Plain searches cover the files on disk; `branch:main` searches an indexed branch.
- **Unindexed fallback.** `rev:<commit|branch>` searches a revision that is not indexed by streaming its blobs through `git cat-file --batch`. If the revision resolves to an indexed branch, the index is used instead.
- **Incremental.** A rebuild reuses every file whose size and modification time (or git blob) are unchanged, and reads and parses only the rest. Searches through the tools and CLI check for staleness (one `git ls-files` plus a stat per file, at most every 20 s) and update the index before answering.
- **Background job.** `overkill index watch [--all]` watches the repositories with fsnotify and reindexes a moment after changes, including branch switches. A periodic staleness poll catches missed events.
- **Storage.** Indexes are stored in `<Overkill config dir>/cache/codeintel/<repo>-<hash>/shard.gob`, and registered repositories are listed in `repos.json` in the same folder. On Windows that is `%LOCALAPPDATA%\overkill\cache\codeintel`. Set `OVERKILL_CODEINTEL_DIR` to put it elsewhere.

### Query syntax (a subset of Sourcegraph's)

```
NewRegistry                         literal, smart case (case-sensitive when it has upper case)
/func \w+Handler\(/                 regular expression (or patterntype:regexp)
file:internal/api -file:_test       path filters (regexp)
lang:go                             language
repo:billing                        other registered repositories
branch:main                         an indexed branch
rev:3f2a91c                         an unindexed commit (scanned)
case:yes | case:no                  force case sensitivity
type:symbol Engine                  definitions only
type:file server                    paths only
"file:literal text"                 quoted literal
```

### Navigation

| Question | SCIP index present | No SCIP index (fallback) |
|---|---|---|
| Definition | precise, with docs | the index's symbol table, exact case first, then kind |
| References | precise, every registered repository | whole-word matches of the name, minus definitions and comment lines |
| Callers (blast radius) | references grouped by the innermost definition whose enclosing range covers them, or by the file's symbols | the same grouping over the word matches, code files only |

A symbol can be given as `Serve`, `Server.Serve`, `Server#Serve`, a full SCIP symbol, or a position `path:line[:col]` (the identifier under it).

**SCIP.** SCIP files are decoded directly from the Protobuf wire format with `google.golang.org/protobuf/encoding/protowire`, which is already a dependency. The decoder follows `scip.proto` from `github.com/scip-code/scip` (Apache-2.0) and does not need the generated bindings. Overkill ingests:

- `index.scip` at the repository root, and `.overkill/scip/*.scip`, automatically on every `overkill index`;
- any file passed to `overkill index scip <file.scip…> [--repo <path>]`;
- the output of installed indexers, through `overkill index scip` with no files (or `overkill index --run-scip`). This runs `scip-go`, `scip-typescript`, `scip-python`, `rust-analyzer scip` or `scip-java`, depending on the marker files present. Indexers that are not installed are listed, never fetched.

Cross-repo callers work because SCIP symbols name their package and version. A caller in another registered repository that was compiled against an older release still matches: the lookup also ignores the version field.

Locals (`local N`) are numbered per document in SCIP, so the decoder scopes them to their file (`local N path/to/file.go`). A position query on a local variable then returns that variable's uses only, not every `local N` in the repository.

### Precise navigation without external indexers

This repository generates its own SCIP indexes from the same type information the feature map uses (`tools/featuremap`, see `docs/featuremap/README.md`). `node tools/featuremap/run.mjs` writes them by default (`--no-scip` skips them), and the next `overkill index` ingests them:

| File | Written by | What it holds |
|---|---|---|
| `.overkill/scip/overkill-go.scip` | `tools/featuremap/goextract -scip <path>` (`scip.go`) | one document per `.go` file, `_test.go` files included |
| `.overkill/scip/overkill-js.scip` | `tools/featuremap/jsextract.mjs --scip <path>` (`emitScip`) | one document per lexed file in `desktop/src`, `tui/src`, `internal/web/static` and `ide/vscode` |

`.overkill/scip/` is gitignored.

**Go (an in-house scip-go).** The emitter loads the module with `go/packages` for GOOS windows and linux, with `Tests: true`, so references from test files count. A file is indexed from the first GOOS that builds it. It writes:

- an occurrence for every identifier definition and reference in `types.Info.Defs` and `Uses`, with exact ranges in UTF-8 bytes;
  - definitions carry the `Definition` role;
  - assignment targets carry `WriteAccess`, import paths carry `Import`, and every occurrence in a `_test.go` file carries `Test`;
  - type switch guards (`switch v := x.(type)`) are one local shared by all clauses;
- an `enclosing_range` on the definitions of funcs, methods, types, struct fields, interface methods and package-level vars and consts. Callers grouping uses it;
- `SymbolInformation` with kind, display name, the signature and the doc comment;
- `is_implementation` relationships from concrete types and methods to the interfaces and interface methods they satisfy. These come from the same `implementations` function (`goextract/impl.go`) as the feature graph's `implements`/`dispatch` edges. Types declared in test files (mocks, fakes) are matched against the interfaces their test package can see.

Symbols use scip-go's format, so a repository indexed with the real scip-go matches cross-repo:

```
scip-go gomod github.com/Sahaj-Tech-ltd/overkill . `github.com/Sahaj-Tech-ltd/overkill/internal/rewriter`/LLMRewriter#Rewrite().
scip-go gomod github.com/Sahaj-Tech-ltd/overkill . `github.com/Sahaj-Tech-ltd/overkill/internal/rewriter`/Rewriter#Rewrite.
scip-go gomod github.com/Sahaj-Tech-ltd/overkill . `github.com/Sahaj-Tech-ltd/overkill/internal/rewriter`/RewriteResult#Confidence.
scip-go gomod github.com/golang/go/src go1.26.0 context/Context#
local 12
```

The forms above are, in order, a concrete method, an interface method (scip-go writes these as terms, without `()`), a struct field, a standard-library type (the version is go.mod's `go` line) and a file-local symbol.

- The main module's version is `.`.
- Other modules use their path and version from `go.mod`.
- Fields of anonymous structs nested in a named type are `Type#Outer.Inner.`.
- Anything that is not package-level is a per-document `local N`. That covers parameters, local variables and types, type parameters, labels and fields of anonymous structs.

**JS/TS (definitions plus resolved references).** jsextract has no type checker, so its index is precise where it speaks, not complete:

- definitions sit at the name token of every named function, arrow, method, class and object literal it records, with an enclosing range over the body;
- references sit at every identifier that its resolver follows to one of those definitions: bare names through scope bindings and relative imports, and member chains such as `this.x`, `obj.y` and `mod.z`;
- import bindings carry the `Import` role.

Plain variables, parameters, external packages and dynamic receivers get no occurrence. Positions are exact token offsets in UTF-16 code units. Symbols look like ``scip-typescript npm overkill-desktop . src/`main.cjs`/createWindow().``.

**Checked on this repository** (2026-11-28, 1,539 Go documents, 607,655 occurrences; 152 JS/TS documents, 17,867 occurrences):

- `overkill search callers LLMRewriter.Rewrite` used to return 14 search-based caller groups (46 locations). They included the regex strings `"[Rewrite guard: …"` in `anti_patterns.go`, `t.Errorf("Rewrite() …")` lines in tests, prose in `specdriver_test.go` and `git-graph.js`, and two `rewriter_runtime_test.go` files.
- With the generated index it answers `precise (SCIP)` with 15 locations in 9 callers. They are `LLMRewriter.RewritePrompt` at `internal/rewriter/llm_rewriter.go:33`, which is the graph's only `uses` edge into `LLMRewriter.Rewrite`, plus the test functions in `options_test.go` and `rewriter_test.go`.
- `Rewriter.Rewrite` (the interface method) has 0 precise callers, matching the graph, where only `contains` and `implements` edges point at it.

### Blast-radius hooks (optional)

Turn them on with the `blast_radius` feature flag. In the desktop, that's the team view's feature flags. On the command line, add this to `features.toml`:

```toml
[blast_radius]
default = true
```

Or set `OVERKILL_BLAST_RADIUS=1`. Once on, `overkill hook`, which the desktop already installs for Claude Code sessions, adds context:

- **Before a plan** (PreToolUse on `ExitPlanMode`): the workspace symbols the plan names, backticked names first, and their call sites across registered repositories.
- **After an edit** (PostToolUse on Write/Edit/MultiEdit): definitions in the edited file whose signature changed or that disappeared, compared with the index, and their references in files the session has not edited. Each change is reported once per session.

The hooks only read an existing index; they never build one. For other Claude Code setups, `overkill index hook pre-plan|post-edit` is the same check as a standalone hook command. `overkill search blast` gives the same answers on demand: pass symbols, `--plan plan.md`, or `--edited file --exclude other-edited-file`.

## Docs plane

`internal/docsctx` indexes documentation and never source code:

- **Formats.** Markdown, MDX (imports and JSX stripped), reStructuredText, Jupyter notebooks (markdown and code cells), OpenAPI/Swagger (one snippet per operation, with an example request), and `llms.txt` / `llms-full.txt`.
- **Sources.** The workspace itself (`/local/<folder>`), plus the docs its installed dependencies ship:
  - Go modules from `go.mod` in the module cache (`/go/<module>`),
  - `node_modules` packages from `package.json` (`/npm/<name>`),
  - Python packages in `.venv` / `venv` (`/python/<name>`).

  Missing dependencies are skipped, never fetched.
- **Enrichment.** Each heading section becomes a snippet with a TITLE (heading chain), a DESCRIPTION (first prose paragraph) and its CODE blocks. If an LLM is configured, it rewrites titles and descriptions and keeps the code. On any error it falls back to the heuristic.
- **Retrieval.** BM25 over title (×3), description and code identifiers (camelCase and snake_case split). If an embeddings endpoint is configured, cosine similarity is blended with BM25, and the answer reports `embeddings+bm25`.
- **Rerank.** 0.8 × question relevance + 0.2 × code quality. Code quality rewards snippets that contain code that looks runnable (imports, calls, more than one line, not just a shell prompt) and is in the library's main language. Near-duplicate snippets are dropped.
- **Budget and cache.** Answers fill snippets in score order up to the token budget (≈4 characters per token, default 5000) and never go over. Each library's index is cached per version under the code-index cache (`…/codeintel/docs/`) and rebuilt when its files change.
- **Manifest.** `context7.json` at the library root (or `.overkill/docs.json`):

  ```json
  {
    "projectTitle": "Overkill",
    "description": "Local-first agent runtime",
    "folders": ["docs", "README.md"],
    "excludeFolders": ["docs/archive"],
    "excludeFiles": ["CHANGELOG.md"],
    "rules": ["Use overkill tools-mcp to give Claude Code the tools."],
    "previousVersions": [{"tag": "v0.10.0"}]
  }
  ```

  `rules` are printed at the top of every answer for that library. Each `previousVersions` tag can be queried with `version`; it is read from git at that tag.

**Optional model endpoints** (OpenAI-compatible: OpenAI, OpenRouter, Ollama, LM Studio, vLLM). They are set through environment variables only:

```
OVERKILL_DOCS_LLM_URL / OVERKILL_DOCS_LLM_MODEL / OVERKILL_DOCS_LLM_API_KEY
OVERKILL_DOCS_EMBED_URL / OVERKILL_DOCS_EMBED_MODEL / OVERKILL_DOCS_EMBED_API_KEY
```

## MCP tools

All eight are registered in `tools.NewDefaultRegistry` whenever there is a workspace. That means Overkill's native agent has them, and so do Claude Code and Codex sessions through `overkill tools-mcp` (none of them are in its skip list). All are read-only and safe to run concurrently.

| Tool | Input | Output |
|---|---|---|
| `code_search` | `query`, `max`, `context_lines`, `all_repos` | ranked `path:line [def kind name] text` lines |
| `symbol_lookup` | `symbol`, `kind`, `max`, `all_repos` | definitions with signature (and docs with SCIP) |
| `find_references` | `symbol`, `max` | uses across every registered repository |
| `find_callers` | `symbol`, `max` | call sites grouped by containing function: the blast radius |
| `read_file_slice` | `path`, `start`, `end`, `rev`, `repo`, or `symbol` | numbered lines (≤600) and the definitions in them |
| `resolve_library_id` | `name`, `limit` | library IDs with versions and snippet counts |
| `query_docs` | `library_id`, `query`, `tokens`, `version` | budgeted TITLE/DESCRIPTION/SOURCE/CODE snippets |
| `feature_lookup` | `query`: a symbol, `file:line`, feature-map node id or feature id | the features that own it (most specific first), each with `ui_status` and its best chain to a UI element with `file:line` per step, or where the chain search stopped (`??`) |

`feature_lookup` reads `docs/featuremap/chains.json` and `members.json` (and `coverage.json` for shared/orphan status) from the workspace's repository, through `internal/featuremap`. A `file:line` is resolved to its enclosing definition through the code index. In a repository without a feature map it returns a short message saying so.

`repo_map`, from `internal/repomap`, remains the ranked overview of a repository. The code index reuses its extractors.

## CLI

```
overkill index [path] [--branch b]… [--name n] [--force] [--run-scip] [--json]
overkill index status [--stale] [--json]
overkill index add <path> | rm <name|path>
overkill index scip [file.scip…] [--repo path]
overkill index watch [path…] [--all]
overkill index hook pre-plan|post-edit         (Claude Code hook, blast_radius flag)

overkill search <query…> [--max n] [--context n] [--all] [--json]
overkill search symbol|refs|callers <symbol|path:line[:col]> [--json]
overkill search slice <path|symbol> [start] [end] [--rev r]
overkill search blast [symbols…] [--plan file|-] [--edited file --exclude f]…
overkill search feature <symbol|file:line|node-id|feature-id> [--json]

overkill docs list | resolve <name> | query <library-id> <question…> [--tokens n] [--version v] | reindex <id>
```

## Desktop

The team view has a **Code search & docs** sidebar entry and a palette entry (Ctrl+K). It opens a panel with:

- a search box with all-repos search, and results with `file:line` and definition badges;
- a source preview with the matched line highlighted, and Definition / References / Callers buttons;
- index status (files, symbols, build time, whether SCIP is ingested) and a Reindex button;
- a Docs tab: pick a library, ask a question, copy the answer.

The main-process side is `desktop/src/codeintel-panel.cjs` (IPC `desktop:codeintel:*`, which runs the CLI with `--json`). The renderer side is `desktop/src/codeintel-panel.js`.

## Limits

- **Not Zoekt itself.** Zoekt's `index` package builds only on Unix: its mmap reader and builder import `golang.org/x/sys/unix`. Embedding it would also pull a large module graph (go-git, OpenTelemetry, Prometheus, GitLab and Gitea clients) that is not in the module cache. So the engine is a pure-Go implementation of the same ideas: positional trigrams, symbol boosting, branch bitmasks.
  - One shard per repository, kept in memory while in use, at most 50,000 files of up to 1 MiB each.
  - Trigrams are case-folded for ASCII only, so case-insensitive matches of non-ASCII letters rely on the regex pass over candidate files.
- **Fallback precision.** Search-based references and callers match names, not bindings: two different `Open` functions look the same. Ingest a SCIP index for precise answers. Symbol extraction outside Go uses line rules, so nested or unusual definitions can be missed.
- **No SCIP indexers bundled.** No external indexer is installed on this machine, and installing one needs a download.
  - This repository's own Go and JS/TS indexes come from `tools/featuremap` (see *Precise navigation without external indexers*). Other repositories need an installed `scip-*` indexer for precise answers.
  - The generated JS/TS index covers only what jsextract resolves (named functions, classes, objects and their references), not every identifier.
  - The Go index covers windows and linux builds. Files for other GOOS values or build tags are not indexed.
  - Calls through an interface reference the interface method, not its implementations. Use the implementation relationships (or `find_callers` on the interface method) for dynamic dispatch, as gopls does.
- **Branches.** At most 63 extra branches per repository.
- **Docs.**
  - Only dependencies already installed locally are covered; there is no hosted catalogue.
  - Without an LLM, descriptions are the first paragraph of each section.
  - Without embeddings, ranking is lexical (BM25).
- **Blast-radius hooks.**
  - Pre-plan context relies on Claude Code's `ExitPlanMode` tool; the desktop's hook matcher now includes it.
  - Codex has no plan tool, and its patch events carry no `file_path`, so Codex sessions get neither hook automatically. They can call `find_callers` themselves.
  - Overkill's native agent gets `find_callers` as a tool, but has no automatic plan hook.
