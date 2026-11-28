#!/usr/bin/env node
// run.mjs: regenerate the whole feature map in order, offline.
//
//   node tools/featuremap/run.mjs            (same as `make featuremap`)
//   node tools/featuremap/run.mjs --hash     also print SHA-256 of every output (not _tmp/), the wiki, the wiki artifact and the .scip files
//                                            and of features.json and mapping/*.json
//   node tools/featuremap/run.mjs --no-scip  skip the SCIP indexes (--scip, the default, writes them)
//
// SCIP (on by default): steps 1 and 2 also write .overkill/scip/overkill-go.scip
// (every Go identifier, tests included) and .overkill/scip/overkill-js.scip
// (the JS/TS definitions and references jsextract resolves). internal/codeintel
// ingests .overkill/scip/*.scip on every `overkill index`, so symbol_lookup,
// find_references and find_callers become precise without an external
// indexer. See docs/code-intelligence.md.
//
// 1. Go extractor  -> docs/featuremap/raw/go.json
// 2. JS extractor  -> docs/featuremap/raw/{desktop,tui,web,ide,website}.json (+ frontend-stats.json)
// 3. build.mjs     -> docs/featuremap/{graph,bridges,chains,coverage,members}.json
//                     (reads features.json plus tools/featuremap/mapping/*.json)
// 4. report.mjs    -> docs/featuremap/REPORT.md (from the generated files only)
// 5. viewer.mjs    -> docs/featuremap/index.html (one self-contained page, no network)
// 6. viewer_check.mjs: parses index.html, checks its counts against REPORT.md and
//                     chains.json, and runs the page script in a stand-in DOM
// 7. wiki.mjs      -> docs/wiki/ (static HTML wiki, search index) and docs/wiki/md/ (the same pages as
//                     Markdown); curated prose in tools/featuremap/wiki/prose/ passes a citation gate
//                     (node tools/featuremap/wiki.mjs --check)
// 8. wiki.mjs --artifact -> docs/wiki-artifact/ (gitignored): the same pages as one hash-routed shell page plus page
//                     bundles and search.json, for publishing the wiki as a single claude.ai Artifact
// 9. wiki_artifact_check.mjs: checks the artifact page rules, resolves every link and runs the router and search in a
//                     stand-in DOM (no browser)
//
// No network: Go runs with GOPROXY=off GOWORK=off GOFLAGS=-mod=mod (the
// extractor's own module; it loads the main repo read-only). Node uses
// built-ins only.
import { spawnSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, '..', '..');
const OUT = path.join(ROOT, 'docs', 'featuremap');

function step(name, cmd, args, opts = {}) {
  process.stderr.write(`featuremap: ${name}: ${cmd} ${args.join(' ')}\n`);
  // child stdout goes to our stderr so that `--hash` output on stdout stays clean
  const r = spawnSync(cmd, args, { stdio: ['ignore', 2, 2], cwd: ROOT, ...opts });
  if (r.error) { process.stderr.write(`featuremap: ${name} failed: ${r.error.message}\n`); process.exit(1); }
  if (r.status !== 0) { process.stderr.write(`featuremap: ${name} exited ${r.status}\n`); process.exit(r.status || 1); }
}

const goEnv = { ...process.env, GOFLAGS: '-mod=mod', GOPROXY: 'off', GOWORK: 'off' };
const SCIP = !process.argv.includes('--no-scip');
const goScip = SCIP ? ['-scip', '../../../.overkill/scip/overkill-go.scip'] : [];
const jsScip = SCIP ? ['--scip', '.overkill/scip/overkill-js.scip'] : [];
step('go extractor', 'go', ['run', '.', '-repo', '../../..', '-out', '../../../docs/featuremap/raw/go.json', ...goScip], { cwd: path.join(HERE, 'goextract'), env: goEnv });
step('js selfcheck', process.execPath, [path.join(HERE, 'jsextract.mjs'), '--selfcheck']);
step('js extractor', process.execPath, [path.join(HERE, 'jsextract.mjs'), ...jsScip]);
step('build', process.execPath, [path.join(HERE, 'build.mjs')]);
step('report', process.execPath, [path.join(HERE, 'report.mjs')]);
step('viewer', process.execPath, [path.join(HERE, 'viewer.mjs')]);
step('viewer check', process.execPath, [path.join(HERE, 'viewer_check.mjs')]);
step('wiki', process.execPath, [path.join(HERE, 'wiki.mjs')]);
step('wiki artifact', process.execPath, [path.join(HERE, 'wiki.mjs'), '--artifact']);
step('wiki artifact check', process.execPath, [path.join(HERE, 'wiki_artifact_check.mjs')]);

if (process.argv.includes('--hash')) {
  const files = [];
  // _tmp/ holds checker builds (build.mjs --out docs/featuremap/_tmp/<label>), not outputs of this run
  const walk = d => { for (const e of fs.readdirSync(d, { withFileTypes: true }).sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))) { const p = path.join(d, e.name); if (e.isDirectory()) { if (e.name !== "_tmp") walk(p); } else files.push(p); } };
  walk(OUT);
  // the wiki (docs/wiki, including the gitignored md/ mirror)
  const WIKI = path.join(ROOT, 'docs', 'wiki');
  if (fs.existsSync(WIKI)) walk(WIKI);
  // the artifact bundle (docs/wiki-artifact, gitignored)
  const WIKI_ART = path.join(ROOT, 'docs', 'wiki-artifact');
  if (fs.existsSync(WIKI_ART)) walk(WIKI_ART);
  // the SCIP indexes (gitignored, machine-specific root URI, but deterministic for one checkout)
  if (SCIP) for (const f of ['overkill-go.scip', 'overkill-js.scip']) { const p = path.join(ROOT, '.overkill', 'scip', f); if (fs.existsSync(p)) files.push(p); }
  // the curated inputs too, so two runs can show they read the same mapping
  files.push(path.join(HERE, 'features.json'));
  const MAP = path.join(HERE, 'mapping');
  if (fs.existsSync(MAP)) for (const f of fs.readdirSync(MAP).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))) if (f.endsWith('.json')) files.push(path.join(MAP, f));
  for (const f of files) {
    const h = crypto.createHash('sha256').update(fs.readFileSync(f)).digest('hex');
    process.stdout.write(`${h}  ${path.relative(ROOT, f).split(path.sep).join('/')}\n`);
  }
}
