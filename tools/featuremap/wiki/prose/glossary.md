This wiki is generated from the feature map: a graph of the code built by [[file:tools/featuremap/run.mjs]], plus a hand-written catalog of product features. The words below have exact meanings in that pipeline. Each entry says where the term is computed, so you can check it instead of trusting the label. The tables further down list every node kind, subsystem page and feature.

## Inputs: catalog, mapping, seeds

- **Feature catalog.** [[file:tools/featuremap/features.json]] lists each feature's claim, sources and rough seeds. Curated corrections live in [[file:tools/featuremap/mapping]]. [[file:tools/featuremap/build.mjs#L398-L477]] applies them in a fixed order: the catalog, then the new-features file, then every part file sorted by name. A later file wins for the fields it sets ([[file:docs/featuremap/README.md#L216-L242]]).
- **Seed.** A graph node where a feature starts, such as [[tool:git_blame]] for [[feature:git-insight-agent-tools]]. UI ids put in the seeds list are moved to ui_expected, because a UI element is evidence, not a starting point: catalog seeds when the catalog is read, overlay seeds after the mapping files are applied ([[file:tools/featuremap/build.mjs#L434]], [[file:tools/featuremap/build.mjs#L484-L486]]).
- **ui_expected.** The UI elements the catalog says should expose the feature, for example [[ui:desktop#gitx-undo]] for [[feature:desktop-git-undo]].

## Graph vocabulary

- **Node.** One declaration or surface. The id prefixes are listed in [[file:docs/featuremap/README.md#L174-L195]]. Every prefix except gopkg can be cited on wiki pages: a Go symbol ([[go:internal/gitinsight.Blame]]), a JS function ([[js:desktop/src/git-graph.cjs#GitGraph.undo]]), an RPC method ([[rpc:agent.abort]]), a CLI command ([[cli:overkill gitx]]), an agent tool ([[tool:pr_inbox]]), a config key ([[cfg:browser.headless]]), an event ([[event:error]]), an IPC channel ([[ipc:desktop:gitx:graph]]), a preload API ([[preload:overkill.send]]), a slash command ([[slash:desktop:/goal]]), an HTTP route ([[http:ANY /api/send]]) or a UI element.
- **Edge.** A relation such as uses, registers, handles, binds, invokes, emits or listens. The meaning of each kind is in [[file:docs/featuremap/README.md#L198-L214]]. "launches" (a frontend starting the binary as a long-lived child) is recorded, but chains do not follow it.
- **Unit.** What the wiki clusters into pages: a Go package, or one file of a package with more than 600 symbols, or one frontend file ([[file:tools/featuremap/wiki.mjs#L42]]).
- **In-degree.** The number of distinct callers of a symbol over uses, dispatch, registers, handles, binds, invokes and matches edges. Key types and functions are ranked by it ([[file:tools/featuremap/wiki.mjs#L125]]).

## Chains and ui_status

- **Chain.** A path from a seed to a UI node. There are three types ([[file:tools/featuremap/build.mjs#L872]]). An *entry* chain walks callers back to the UI. A *config* chain goes from the seed to a Go field, then to the config key that fills it, then to the frontend code that writes that key. An *output* chain goes from the seed to an event, then to a listener that renders UI. Each type has a direction pattern that every written chain must match ([[file:docs/featuremap/README.md#L244-L262]]). The *best chain* is the one with the fewest weak links, then the lowest cost, then entry before config before output ([[file:tools/featuremap/build.mjs#L1010]]).
- **Weak link.** A hop the map trusts less. Examples: a whole package as seed, an RPC registered in several packages, an event matched by name only, or a step through agent tool dispatch.
- **ui_status.** Each feature gets one value, chosen in this order ([[file:tools/featuremap/build.mjs#L1014-L1018]]):
  - *confirmed*: a chain ends at a ui_expected element. Example: [[feature:desktop-git-graph]].
  - *derived*: a chain that does not go through tool dispatch reaches some other specific UI. Example: [[feature:machine-policy]].
  - *generic*: chains only reach UI that more than 8 percent of features also reach through shared runtime ([[file:tools/featuremap/build.mjs#L897]], [[file:tools/featuremap/build.mjs#L635]]). This only proves the code runs somewhere behind a common screen. Example: [[feature:command-scanner]].
  - *via_chat*: the only chains go through agent tool dispatch, so the UI reaches the code only when the model calls a tool. Example: [[feature:git-insight-agent-tools]].
  - *claimed_only*, shown as `??claimed`: a UI is expected but no chain reaches it. Today the one example is [[feature:blast-radius-hooks]].
  - `??`: nothing reaches any UI. That is expected for terminal-only features such as [[feature:gitx-cli]], and a gap for features that should have a screen.

## Ownership and dead code

- **Owned, shared, orphan.** Coverage walks forward from each feature's seeds and UI elements. A symbol reached by at most a quarter of all features is owned by them, one reached by more is shared, and one reached by none is an orphan, shown as `??` ([[file:tools/featuremap/build.mjs#L1103-L1116]]). The coverage section of the README still gives the threshold as "68 of 273" features ([[file:docs/featuremap/README.md#L350]]). The catalog has grown since (301 features in the current chains.json, so the limit is 75), and the code computes the threshold from the current count ([[file:tools/featuremap/build.mjs#L1103]]).
- **Dead-code candidate.** An orphan type, function, method or JS function with in-degree 0. Interface implementations, main, init, functions named Test, Benchmark, Example or Fuzz, and JS handler names are left out ([[file:tools/featuremap/wiki.mjs#L869-L876]]). It is only a candidate. The JS extractor does not resolve calls through a shared base class, so many desktop methods are listed although they run (see [[page:desktop-main]]). Go methods called only by the standard library, such as an io.Writer implementation, can show up the same way (see [[page:git-features]]).

## Claims

- **claim_check.** A curated verdict on whether the code does what the catalog and website say: *matches*, *partial* or *contradicts*. Each verdict comes with a claim note that cites file and line. For example, [[feature:permission-ledger]] contradicts its claim because nothing ever attaches the ledger, and [[feature:injection-scanner]] is partial (11 patterns, not 35).
- **implementation.** A curated label: real, partial, stub or missing.
- **Website claim.** A node of kind claim, with the site prefix, stands for one feature slug on one page of the marketing website ([[file:docs/featuremap/README.md#L193]]). The report also has one row for each feature whose tier is exclusive ([[file:tools/featuremap/report.mjs#L134-L135]]).

## Citation markers

Wiki prose may refer to code only through markers. [[file:tools/featuremap/wiki.mjs#L519-L545]] resolves each one: the node must exist, and for Go and JS its declaration line must contain the name. Line ranges must be inside the file. Backticked identifiers and paths in the prose must also resolve. The gate checks only that citations exist, not that the sentences around them are true. A page with any failure is shown with an "Unverified" banner, and the check mode exits with an error.
