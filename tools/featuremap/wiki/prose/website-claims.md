This page is about the marketing site's promises, not code. The pages of the overkill.my site live in the website folder. [[file:website/README.md]] says the live site is hosted elsewhere: index.html and exclusives.html are the files to deploy, and the two files ending in live.html are untouched snapshots of what is live now, kept for diffing. All four are parsed, so the graph holds 170 claim nodes. Claims have no code edges. They matter because the feature catalog points at them, and that is how the feature map checks what the site says against what the code does.

## How claims are extracted

The JS extractor walks every HTML file in the website folder and runs its claim extractor on each ([[file:tools/featuremap/jsextract.mjs#L3130]], [[file:tools/featuremap/jsextract.mjs#L3243]]). The extractor lives in the tools module, which the graph does not cover, so it is cited by line. It recognises three shapes ([[file:tools/featuremap/jsextract.mjs#L2899-L2937]]):

- `table-row`: a table row with at least two cells. A leading numeric cell is skipped, the next cell is the name and the rest is the text. This captures the rows of the exclusives tables.
- `pair:gw`, `pair:prov`, `pair:strip-item` and `pair:oss-fact`: a container with a name element and a text element, used for the gateway grid, the provider list, the headline number strips and the open-source facts.
- `heading+p`: a block with exactly one h2 to h4 heading and at least one paragraph, used for the feature cards and the section intros. After the claim, the extractor still descends into the block, so an h2 or h3 card heading becomes the section for the claims that follow.

Each claim's id is `site:<page>#<section slug>/<name slug>`. The section is the last h1 to h3 seen, cut to 40 characters, with parenthetical counts removed so ids survive count changes. Repeated names get a numeric suffix.

Because the section is simply the previous heading, some ids are misleading. The installer heading becomes [[site:index#32-features-no-other-coding-harness-has/one-line-then-it-asks-you-the-questions]], filed under the previous section. The open-source heading becomes [[site:index#start-a-task-in-the-terminal-get-the-res/the-only-frontier-coding-harness-that-s-fully-open-source]].

Counts by page and rule, from the graph: exclusives.html has 32 table rows and 5 strip items; exclusives.live.html has 48 table rows and 5 strip items; index.html and index.live.html each have 14 heading blocks, 8 providers, 10 gateways, 4 strip items and 4 open-source facts.

## From claim to feature

The curated catalog [[file:tools/featuremap/features.json]] gives every feature a list of sources, each a file, line and quote. The mapping files add seeds, a claim check verdict and a note explaining it. A feature can be seeded with a claim id: [[feature:btw-side-branch]] is seeded only with its row in the live exclusives snapshot ([[file:tools/featuremap/mapping/part-4.json#L447-L461]]). A claim has no callers, so the chain search stops at once and the feature is flagged `??` with the stop reason "no caller". That is the honest result for a promise with nothing behind it.

The 32 features with tier `exclusive` are the rows of the current exclusives page. The report lists them with implementation, claim check, UI status and best chain ([[file:tools/featuremap/report.mjs#L134-L136]]). Across those 32, the chains file gives:

- claim check: 10 match, 17 are partial, 5 contradict;
- UI status: 20 confirmed, 8 generic, 1 derived, 1 via chat, 2 with no UI;
- implementation: 22 real, 8 partial, 1 stub, 1 missing.

The five that contradict the page are [[feature:contract-driven-autonomy]], [[feature:drift-detector]], [[feature:file-state-tracker]], [[feature:lats-parallel-branches]] and [[feature:time-based-deploy-blocking]]. The two without UI are `file-state-tracker` and `lats-parallel-branches`.

## The same list inside the app

The backend keeps its own copy of the 32 rows. [[go:internal/api.exclusiveCatalogue]] lists them in page order, each with a check function that inspects the running server ([[file:internal/api/exclusives.go#L20-L55]]). [[go:internal/api.Server.exclusivesStatus]] runs every check and reports each row as `on`, `off`, `unwired` or `unavailable`, with a reason ([[file:internal/api/exclusives.go#L98-L118]]). It is served as [[rpc:exclusives.status]].

The desktop Exclusives view ([[ui:desktop#exclusives-view]]) fetches it through [[js:desktop/src/chat-controls.cjs#createChatCalls.exclusives]] in [[js:desktop/src/harness.js#create.refreshExclusives]]. Without a ready provider it falls back to a static catalog in the renderer ([[file:desktop/src/harness.js#L225-L238]], [[file:desktop/src/harness-core.js#L68]]).

Some reasons in that table agree with the feature map's findings. For example, the credit row says the analyzer is in memory only and that no RPC exposes the lift report ([[file:internal/api/exclusives.go#L411-L417]]).

## Pages in this unit

[[feature:one-line-installer]] and [[feature:open-source-dual-license]] have their home here because their only graph node is a website claim. The installer scripts and the license files are not graph nodes. The installer claim is checked against `install.sh` and `install.ps1` at the repo root. Its feature page notes that the site's "clones repo + sets up TUI" wording is wrong: neither script clones the repository or sets up the TUI. The license claim matches the two license files at the repo root, with one exception: [[file:internal/shadows]] embeds a third-party js-dos bundle for DOOM, which carries its own GPL-2.0 license file ([[file:internal/shadows/LICENSE-js-dos-GPL-2.0.txt]]).

## Differences between the snapshots

The deployable index.html says "32 exclusives" in its meta tags, eyebrow, number strip and features heading. The live snapshot still says 43 in some places and 25 in others, and has a "Cross-Channel Continuity" card where the deployable page has "Paranoid by Default". Compare the hero strips at [[file:website/index.html#L78-L83]] and [[file:website/index.live.html#L78-L83]].

The deployable exclusives page moves retired rows into a disclaimer. One of them is "/btw side branch you can promote", listed as no longer exclusive because other harnesses have it ([[file:website/exclusives.html#L52-L56]]). The live snapshot still has it as a table row ([[file:website/exclusives.live.html#L125]]).

## Claims worth reading against the code

- The dual-state memory card ([[site:index#32-features-no-other-coding-harness-has/dual-state-memory]]) promises hot and cold paging and GPU-accelerated embeddings. The cold archive is unwired, and embeddings only attach in `overkill run` with a database and the bridge address set; see [[page:context-memory]].
- The gateway grid names 10 gateways ([[file:website/index.html#L258-L271]]). The gateway packages under [[file:internal/gateway]] cover these and more; see [[page:gateways]].
- The parallel-branches card ([[site:index#32-features-no-other-coding-harness-has/parallel-branches-first-wins]]) corresponds to [[feature:lats-parallel-branches]], which contradicts its claim and has no UI.
