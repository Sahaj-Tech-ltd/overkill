#!/usr/bin/env node
// wiki.mjs: a graph-grounded wiki for Overkill, generated from the feature map.
//
//   node tools/featuremap/wiki.mjs            write docs/wiki/ (HTML site) and docs/wiki/md/ (the same pages as Markdown)
//   node tools/featuremap/wiki.mjs --check    run the citation gate on tools/featuremap/wiki/prose/*.md only; exit 1 on any failure
//   node tools/featuremap/wiki.mjs --pages    print the subsystem pages (slug, title, scope) in reading order, as JSON
//   node tools/featuremap/wiki.mjs --artifact write docs/wiki-artifact/ only: the same pages as one hash-routed shell page
//                                             (index.html) plus page bundles (pages/*.json) and search.json, for publishing
//                                             as a single claude.ai Artifact (see wiki_artifact.mjs; checked by wiki_artifact_check.mjs)
//   --out <dir>                               write the static wiki (or, with --artifact, the bundle) to <dir> instead
//
// Inputs are generated files only: docs/featuremap/{graph,chains,members,coverage,bridges}.json, the catalog text
// (tools/featuremap/features.json, mapping/new-features.json), the source files the graph points at (for line counts
// and declaration checks) and the curated prose in tools/featuremap/wiki/prose/<slug>.md.
//
// Nothing here is written by hand about the code. Subsystem pages are clusters of the code graph: Go packages
// (large ones split by file) and frontend files are units, units are joined by their uses edges and by the RPC, IPC,
// CLI, tool, event and config bridges between them, and a deterministic Louvain pass groups them. A title table
// (TITLE_RULES) only names a cluster: each cluster takes the rule whose file patterns and feature categories match the
// most of it, clusters naming the same rule share a page, and a cluster no rule matches is titled after its biggest units.
// A narrow rule (one that fully matches at most SPECIFIC_UNITS units) pulls those units onto its page, and gets a page
// of its own when no cluster names it but its units hold at least MIN_CLUSTER symbols.
//
// Prose is optional and gated. It may cite code only through markers ([[go:..]], [[js:..]], [[file:path#L1-L9]],
// [[feature:..]], [[rpc:..]], ...), and every marker, backticked identifier, backticked path and path:line in the text
// must resolve against the graph and the files on disk. A page whose prose fails is rendered with a red "unverified"
// banner that lists each failure; --check exits non-zero. A built-in self-test feeds the gate invented citations
// (a page in the style of a public wiki that cited files and functions that do not exist) and fails if any get through.
//
// Deterministic: inputs are read in sorted order, every list is sorted with code-unit comparison, ties break by id,
// and nothing reads the clock, so the same commit gives byte-identical output.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { load, cmp, MODULE, farthest } from './fmdata.mjs';
import { writeArtifact } from './wiki_artifact.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, '..', '..');
const ARGS = new Set(process.argv.slice(2));
const CHECK = ARGS.has('--check');
const PAGES_ONLY = ARGS.has('--pages');
const ARTIFACT = ARGS.has('--artifact');
const OUT_ARG = (() => { const i = process.argv.indexOf('--out'); return i > 1 ? process.argv[i + 1] : null; })();
if (OUT_ARG !== null) {
  const o = OUT_ARG ? path.resolve(ROOT, OUT_ARG) : '';
  // the output folder is emptied before writing: refuse the repo root, its ancestors and drive roots
  const r = o ? path.relative(o, ROOT) : '';
  const rootOrParent = r === '' || (!r.startsWith('..') && !path.isAbsolute(r));
  if (!o || o === path.parse(o).root || rootOrParent) {
    process.stderr.write(`wiki: refusing --out ${OUT_ARG || '(missing)'}: it must name a folder that is not the repo root or one of its parents\n`); process.exit(2);
  }
}
const OUT = OUT_ARG && !ARTIFACT ? path.resolve(ROOT, OUT_ARG) : path.join(ROOT, 'docs', 'wiki');
const ART_OUT = OUT_ARG && ARTIFACT ? path.resolve(ROOT, OUT_ARG) : path.join(ROOT, 'docs', 'wiki-artifact');
const MD_OUT = path.join(OUT, 'md');
const PROSE_DIR = path.join(HERE, 'wiki', 'prose');

// ---------------------------------------------------------------------------------------------------------------
// Tunables (all derived structure depends only on these and the graph)
const SPLIT_PACKAGE_AT = 600;   // a Go package with more symbols than this is split into one unit per file
const RESOLUTION = 3;           // Louvain resolution: higher gives more, smaller clusters
const MIN_CLUSTER = 80;         // clusters with fewer symbols merge into their most-coupled neighbour
const TITLE_MIN_SCORE = 0.2;    // a cluster below this score against every rule gets a title from its own units
const SPLIT_SCORE = 0.12;       // a second rule scoring this much on a cluster takes the units that match it better
const SPECIFIC_UNITS = 12;      // a rule matching at most this many units in full pulls them onto its page
const LIST_CAP = 200;           // rows per surface table on a subsystem page (the reference pages list all)
const KEY_SYMBOLS = 30;
const MEMBER_CAP = 30;

// Title table: names only. Scope always comes from the clustering. `files` are matched against node files,
// `cats` against the feature categories that own the cluster's symbols.
const SECTIONS = [
  ['start', 'Start here'],
  ['config', 'Configuration & storage'],
  ['core', 'Agent core'],
  ['providers', 'Providers & routing'],
  ['interfaces', 'Interfaces'],
  ['security', 'Security & safety'],
  ['ext', 'Extensibility'],
  ['codeintel', 'Code intelligence & docs'],
  ['git', 'Git features'],
  ['ops', 'Operations'],
  ['other', 'Other subsystems'],
  ['ref', 'Reference'],
];
const TITLE_RULES = [
  { slug: 'configuration', title: 'Configuration & settings', section: 'config', files: [/^internal\/config\//, /^internal\/(settings|credentials|hotreload)\//], cats: [] },
  { slug: 'agent-loop', title: 'ReAct loop & agent runtime', section: 'core', files: [/^internal\/agent\//, /^internal\/(events|reflect)\//], cats: ['execution', 'architecture'] },
  { slug: 'agent-tools', title: 'Agent tools', section: 'core', files: [/^internal\/tools\//, /^internal\/toolsmcp\//], cats: ['tools'] },
  { slug: 'context-memory', title: 'Context, compaction & memory', section: 'core', files: [/^internal\/(compaction|memory|automemory|tokenizer|instructions|input)\//, /^bridge\//], cats: ['context', 'memory'] },
  { slug: 'planning-subagents', title: 'Planning, goals & subagents', section: 'core', files: [/^internal\/(plan|pipeline|tasks|subagent|worktree|lats|speculative|speculation|flows)\//], cats: ['orchestration', 'speculative'] },
  { slug: 'coordination', title: 'Coordination & agent-to-agent', section: 'core', files: [/^internal\/(coordination|acp)\//, /coordination|acp/], cats: ['coordination'] },
  { slug: 'personality-prompting', title: 'Personality & prompting', section: 'core', files: [/^internal\/(personality|prompt)\//], cats: ['personality'] },
  { slug: 'learning-journal', title: 'Learning, journal & introspection', section: 'core', files: [/^internal\/(learning|journal|introspection|drift)\//], cats: ['learning'] },
  { slug: 'sessions-checkpoints', title: 'Sessions, checkpoints & sync', section: 'core', files: [/^internal\/(session|checkpoint|sync|share)\//], cats: ['sessions'] },
  { slug: 'browser-media', title: 'Browser, media & vision', section: 'core', files: [/^internal\/(browser|multimodal|vision)\//, /^internal\/tools\/(mediagen|imagegen|tts)\//], cats: ['media'] },
  { slug: 'providers-routing', title: 'Providers & routing', section: 'providers', files: [/^internal\/(providers|routing|models|cost|credit|modelusage|rewriter)\//], cats: ['providers'] },
  { slug: 'cli-daemon', title: 'CLI & daemon', section: 'interfaces', files: [/^cmd\/overkill\//, /^internal\/(daemon|term|pty|processrunner|childruntime)\//], cats: [] },
  { slug: 'tui', title: 'Terminal UI (TUI)', section: 'interfaces', files: [/^tui\//], cats: ['tui'] },
  { slug: 'desktop-renderer', title: 'Desktop app: renderer', section: 'interfaces', files: [/^desktop\/src\/[^/]+\.(js|html|css)$/], cats: ['desktop-team', 'desktop-chat'] },
  { slug: 'desktop-main', title: 'Desktop app: main process', section: 'interfaces', files: [/^desktop\/src\/[^/]+\.cjs$/, /^desktop\/src\/remote-page\//], cats: ['desktop-team', 'accounts'] },
  { slug: 'rpc-api', title: 'RPC API server', section: 'interfaces', files: [/^internal\/api\//], cats: [] },
  { slug: 'web-ui', title: 'Web UI', section: 'interfaces', files: [/^internal\/web\//], cats: ['web'] },
  { slug: 'gateways', title: 'Chat gateways', section: 'interfaces', files: [/^internal\/(gateway|slack)\//, /gateway/], cats: ['gateways'] },
  { slug: 'vscode-extension', title: 'VS Code extension', section: 'interfaces', files: [/^ide\//], cats: ['ide'] },
  { slug: 'acp-stdio', title: 'Editor agent (ACP over stdio)', section: 'interfaces', files: [/^internal\/acp\/stdio\//, /acp_stdio/], cats: [] },
  { slug: 'security-sandbox', title: 'Security, sandbox & audit', section: 'security', files: [/^internal\/(security|auth|audit|verify|halluscan)\//, /^internal\/tools\/bash\//], cats: ['security'] },
  { slug: 'walls-safety', title: 'Walls & safety monitors', section: 'security', files: [/^internal\/walls\//], cats: ['safety'] },
  { slug: 'skills', title: 'Skills', section: 'ext', files: [/^internal\/skills\//, /skill/], cats: [] },
  { slug: 'plugins-mcp-hooks', title: 'Plugins, MCP, LSP & hooks', section: 'ext', files: [/^internal\/(plugin|mcp|hooks|extensions|modules|lsp|claudecode)\//, /^examples\//], cats: ['extensions'] },
  { slug: 'code-intelligence', title: 'Code intelligence & docs', section: 'codeintel', files: [/^internal\/(codeintel|docsctx|docsllm|repomap|featuremap)\//, /codeintel|docs_cmd/], cats: [] },
  { slug: 'git-features', title: 'Git features', section: 'git', files: [/^internal\/gitinsight\//, /git[-_]/, /gitx/], cats: [] },
  { slug: 'automation-scheduling', title: 'Scheduling & automation', section: 'ops', files: [/^internal\/(automation|cron|playbooks)\//, /cron|routine|procedure|alarm|trigger|scheduler/], cats: ['automation'] },
  { slug: 'diagnostics', title: 'Diagnostics & health', section: 'ops', files: [/^internal\/(doctor|diagnostic)\//], cats: ['diagnostics'] },
  { slug: 'database', title: 'Database & persistence', section: 'ops', files: [/^internal\/(localdb|runtimedb|dbschema|db|testpg)\//, /database/], cats: [] },
  { slug: 'build-release', title: 'Build & release', section: 'ops', files: [/^scripts\//, /update_|release/], cats: [] },
  { slug: 'website-claims', title: 'Website claims', section: 'ref', files: [/^website\//], cats: [] },
];

// ---------------------------------------------------------------------------------------------------------------
// Data
const D = load({ graph: true });
if (!D.graph) { process.stderr.write('wiki: docs/featuremap/graph.json is missing; run node tools/featuremap/run.mjs first\n'); process.exit(1); }
const G = D.graph;
const byId = new Map(G.nodes.map(n => [n.id, n]));
const outE = new Map(), inE = new Map();
for (const e of G.edges) {
  (outE.get(e.from) || outE.set(e.from, []).get(e.from)).push(e);
  (inE.get(e.to) || inE.set(e.to, []).get(e.to)).push(e);
}
const outs = id => outE.get(id) || [];
const ins = id => inE.get(id) || [];
const FEAT = new Map(D.features.map(f => [f.id, f]));
const COV = D.coverage.nodes;
const MEMBERS = D.members.features;

const CALLER_KINDS = new Set(['uses', 'dispatch', 'registers', 'handles', 'binds', 'invokes', 'matches']);
const SURFACE_KINDS = ['rpc', 'cli', 'tool', 'cfg', 'event', 'ipc', 'preload', 'ui', 'slash', 'http'];
const BRIDGE_KINDS = new Set(['rpc', 'cfg', 'cli', 'tool', 'slash', 'event', 'ipc', 'preload', 'http']);
const SYMBOL_KINDS = new Set(['type', 'func', 'method', 'jsfunc']);
const isCode = n => n && (n.id.startsWith('go:') || (n.id.startsWith('js:') && !n.unresolved));

const indegCache = new Map();
function indeg(id) {
  let v = indegCache.get(id);
  if (v === undefined) { const s = new Set(); for (const e of ins(id)) if (CALLER_KINDS.has(e.kind)) s.add(e.from); v = s.size; indegCache.set(id, v); }
  return v;
}

// Source files: line text for counts and declaration checks (read once, CR stripped)
const fileCache = new Map();
function fileLines(rel) {
  if (fileCache.has(rel)) return fileCache.get(rel);
  let v = null;
  try { const p = path.join(ROOT, rel); if (fs.statSync(p).isFile()) { const t = fs.readFileSync(p, 'utf8'); const a = t.split('\n').map(s => s.replace(/\r$/, '')); if (a.length && a[a.length - 1] === '') a.pop(); v = a; } } catch { v = null; }
  fileCache.set(rel, v);
  return v;
}
const lineCount = rel => { const l = fileLines(rel); return l ? l.length : 0; };
const isDir = rel => { try { return fs.statSync(path.join(ROOT, rel)).isDirectory(); } catch { return false; } };

// ---------------------------------------------------------------------------------------------------------------
// Names
const short = id => id.split(MODULE + '/').join('').split(MODULE + '.').join('(root).');
function label(id) {
  const n = byId.get(id);
  if (id.startsWith('go:')) return short(id).slice(3);
  if (id.startsWith('js:')) { const [f, fn] = id.slice(3).split('#'); return `${f.split('/').pop()}#${fn}`; }
  return n && n.kind === 'claim' ? `site:${n.page}#${n.name}` : id;
}
const anchor = s => s.replace(/[^A-Za-z0-9_.-]/g, c => '_' + c.charCodeAt(0).toString(16));
const declName = n => {
  // the identifier a declaration line must contain
  let s = n.name || '';
  s = s.replace(/@L\d+$/, '');
  const parts = s.split('.');
  const last = parts[parts.length - 1];
  return /^[A-Za-z_$][\w$]*$/.test(last) ? last : null;
};

// ---------------------------------------------------------------------------------------------------------------
// Units and clustering
const dirOf = f => (f.includes('/') ? f.slice(0, f.lastIndexOf('/')) : '.');
function pkgOf(file) {
  let d = dirOf(file);
  const p = d.split('/');
  if (p[0] === 'internal' && p.length > 2) d = p.slice(0, 2).join('/');
  if (p[0] === 'bridge') d = 'bridge';
  if (p[0] === 'examples') d = 'examples/plugins';
  if (p[0] === 'scripts') d = 'scripts';
  return d;
}
const pkgSyms = new Map();
for (const n of G.nodes) if (n.id.startsWith('go:') && n.file) pkgSyms.set(pkgOf(n.file), (pkgSyms.get(pkgOf(n.file)) || 0) + 1);
function unitOfFile(f, kind) {
  if (!f) return null;
  if (kind === 'claim' || f.startsWith('website/')) return 'website';
  if (f.endsWith('.go')) { const p = pkgOf(f); return pkgSyms.get(p) > SPLIT_PACKAGE_AT ? f : p; }
  if (f.startsWith('desktop/src/remote-page')) return 'desktop/src/remote-page';
  if (f.startsWith('desktop/src/') || f.startsWith('ide/vscode/')) return f.replace(/\.(cjs|js|css|html)$/, '').replace(/\.(cjs|js)$/, '');
  if (f.startsWith('internal/web/static')) return 'internal/web/static';
  if (f.startsWith('tui/src/components/')) { const p = f.split('/'); return p.length > 4 ? p.slice(0, 4).join('/') : 'tui/src/components'; }
  if (f.startsWith('tui/src/')) { const p = f.split('/'); return p.length > 3 ? p.slice(0, 3).join('/') : 'tui/src'; }
  return pkgOf(f);
}
const unitOfNode = new Map();
for (const n of G.nodes) {
  if (BRIDGE_KINDS.has(n.kind) || n.kind === 'gopkg' || n.unresolved) continue;
  const u = unitOfFile(n.file, n.kind);
  if (u) unitOfNode.set(n.id, u);
}
const unitSize = new Map();
const unitFiles = new Map();
for (const [id, u] of unitOfNode) {
  unitSize.set(u, (unitSize.get(u) || 0) + 1);
  const f = byId.get(id).file;
  const m = unitFiles.get(u) || unitFiles.set(u, new Map()).get(u);
  m.set(f, (m.get(f) || 0) + 1);
}
const UNITS = [...unitSize.keys()].sort(cmp);
const UIDX = new Map(UNITS.map((u, i) => [u, i]));

// unit coupling: direct code edges plus joins across bridge nodes (caller unit <-> handler unit)
const pairW = new Map();
const dirW = new Map(); // directed "a calls into b" counts, for page dependencies
const addPair = (a, b, w) => { if (a === b) return; const k = a < b ? a + '\t' + b : b + '\t' + a; pairW.set(k, (pairW.get(k) || 0) + w); };
const addDir = (a, b, w) => { if (a === b) return; const k = a + '\t' + b; dirW.set(k, (dirW.get(k) || 0) + w); };
{
  const bIn = new Map(), bOut = new Map();
  const put = (m, k, u) => (m.get(k) || m.set(k, new Set()).get(k)).add(u);
  for (const e of G.edges) {
    if (e.kind === 'contains' || e.kind === 'implements') continue;
    const fu = unitOfNode.get(e.from), tu = unitOfNode.get(e.to);
    if (fu && tu) {
      addPair(fu, tu, 1);
      // direction of a call: binds/handles/registers point from the caller side to the handler
      if (e.kind === 'uses' || e.kind === 'invokes' || e.kind === 'renders') addDir(fu, tu, 1); else if (e.kind === 'dispatch') addDir(fu, tu, 1); else addDir(fu, tu, 1);
      continue;
    }
    const fb = byId.get(e.from), tb = byId.get(e.to);
    if (tb && BRIDGE_KINDS.has(tb.kind) && fu) put(bIn, e.to, fu);
    if (fb && BRIDGE_KINDS.has(fb.kind) && tu) put(bOut, e.from, tu);
  }
  for (const b of [...bIn.keys()].sort(cmp)) {
    const o = bOut.get(b); if (!o) continue;
    for (const a of [...bIn.get(b)].sort(cmp)) for (const c of [...o].sort(cmp)) { addPair(a, c, 2); addDir(a, c, 2); }
  }
}

function louvainLevel(adj, res) {
  const n = adj.length;
  const comm = [...Array(n).keys()];
  const deg = adj.map(m => { let s = 0; for (const w of m.values()) s += w; return s; });
  const m2 = deg.reduce((s, x) => s + x, 0) || 1;
  const tot = [...deg];
  let moved = true, iter = 0;
  while (moved && iter++ < 100) {
    moved = false;
    for (let i = 0; i < n; i++) {
      const ci = comm[i];
      const kin = new Map();
      for (const [j, w] of adj[i]) if (j !== i) kin.set(comm[j], (kin.get(comm[j]) || 0) + w);
      tot[ci] -= deg[i];
      let best = ci, bestGain = (kin.get(ci) || 0) - res * tot[ci] * deg[i] / m2;
      for (const [c, k] of [...kin.entries()].sort((a, b) => a[0] - b[0])) {
        const gain = k - res * tot[c] * deg[i] / m2;
        if (gain > bestGain + 1e-9) { bestGain = gain; best = c; }
      }
      tot[best] += deg[i];
      if (best !== ci) { comm[i] = best; moved = true; }
    }
  }
  return comm;
}
function cluster() {
  let adj = UNITS.map(() => new Map());
  for (const k of [...pairW.keys()].sort(cmp)) {
    const [a, b] = k.split('\t'); const w = Math.log2(1 + pairW.get(k));
    adj[UIDX.get(a)].set(UIDX.get(b), w); adj[UIDX.get(b)].set(UIDX.get(a), w);
  }
  let members = UNITS.map((_, i) => [i]);
  for (let lv = 0; lv < 10; lv++) {
    const comm = louvainLevel(adj, RESOLUTION);
    const ids = [...new Set(comm)].sort((a, b) => a - b);
    if (ids.length === adj.length) break;
    const rid = new Map(ids.map((c, i) => [c, i]));
    const nm = ids.map(() => []);
    comm.forEach((c, i) => nm[rid.get(c)].push(...members[i]));
    const na = ids.map(() => new Map());
    adj.forEach((m, i) => { for (const [j, w] of m) { const a = rid.get(comm[i]), b = rid.get(comm[j]); na[a].set(b, (na[a].get(b) || 0) + w); } });
    members = nm; adj = na;
  }
  let clusters = members.map(ms => ms.map(i => UNITS[i]).sort(cmp));
  // merge small clusters into the neighbour they are most coupled to; with no neighbour, into the cluster
  // that shares the longest directory prefix (ties: bigger cluster, then first unit)
  const size = c => c.reduce((s, u) => s + unitSize.get(u), 0);
  for (;;) {
    clusters.sort((a, b) => size(a) - size(b) || cmp(a[0], b[0]));
    const small = clusters.findIndex(c => size(c) < MIN_CLUSTER);
    if (small < 0 || clusters.length < 2) break;
    const c = clusters[small];
    const cs = new Set(c);
    let best = -1, bestW = 0;
    clusters.forEach((o, j) => {
      if (j === small) return;
      let w = 0;
      for (const a of c) for (const b of o) { const k = a < b ? a + '\t' + b : b + '\t' + a; w += pairW.get(k) || 0; }
      if (w > bestW || (w === bestW && w > 0 && best >= 0 && cmp(o[0], clusters[best][0]) < 0)) { bestW = w; best = j; }
    });
    if (best < 0) {
      const pre = (a, b) => { const x = a.split('/'), y = b.split('/'); let i = 0; while (i < x.length && i < y.length && x[i] === y[i]) i++; return i; };
      let bestP = -1;
      clusters.forEach((o, j) => {
        if (j === small) return;
        let p = 0; for (const a of c) for (const b of o) p = Math.max(p, pre(a, b));
        if (p > bestP || (p === bestP && (size(o) > size(clusters[best]) || (size(o) === size(clusters[best]) && cmp(o[0], clusters[best][0]) < 0)))) { bestP = p; best = j; }
      });
    }
    void cs;
    clusters[best] = [...clusters[best], ...c].sort(cmp);
    clusters.splice(small, 1);
  }
  return clusters.sort((a, b) => size(b) - size(a) || cmp(a[0], b[0]));
}
const CLUSTERS = cluster();

// feature categories over a set of units: symbols owned by at most 3 features, weighted 1/owners
const catCache = new Map();
function catProfile(units) {
  const key = units.join("|");
  if (catCache.has(key)) return catCache.get(key);
  const us = new Set(units), m = new Map();
  let total = 0;
  for (const [id, u] of unitOfNode) {
    if (!us.has(u)) continue;
    const o = COV[id];
    if (!Array.isArray(o) || !o.length || o.length > 3) continue;
    for (const f of o) { const c = (FEAT.get(f) || {}).category; if (!c) continue; m.set(c, (m.get(c) || 0) + 1 / o.length); total += 1 / o.length; }
  }
  const r = { m, total };
  catCache.set(key, r);
  return r;
}
function titleScore(units, rule) {
  let fileHit = 0, all = 0;
  for (const u of units) for (const [f, k] of unitFiles.get(u)) { all += k; if (rule.files.some(r => r.test(f))) fileHit += k; }
  const { m, total } = catProfile(units);
  let catHit = 0; for (const c of rule.cats) catHit += m.get(c) || 0;
  const ff = all ? fileHit / all : 0, cf = total ? catHit / total : 0;
  return rule.cats.length ? 0.7 * ff + 0.3 * cf : ff;
}
const unitLabel = u => {
  if (u.endsWith('.go')) return u.split('/').pop().replace(/\.go$/, '').replace(/_/g, ' ');
  return u.split('/').pop();
};
const titleCase = s => s.replace(/(^|[\s-])([a-z])/g, (m, a, b) => a + b.toUpperCase());

// pages for the clusters. A cluster takes its best rule; a second rule that scores at least SPLIT_SCORE on the same
// cluster takes the units whose files match it better (the directory signal), so a cluster that holds two named
// subsystems becomes two pages. Units that match no rule stay with the best one.
const PAGES = []; // subsystem pages, in reading order
{
  const unitMatch = (u, r) => { let hit = 0, all = 0; for (const [f, k] of unitFiles.get(u)) { all += k; if (r.files.some(x => x.test(f))) hit += k; } return all ? hit / all : 0; };
  const byRule = new Map();
  const untitled = [];
  const take = (r, units, ci, score) => { const e = byRule.get(r.slug) || byRule.set(r.slug, { rule: r, units: [], clusters: [], scores: [] }).get(r.slug); e.units.push(...units); if (!e.clusters.includes(ci)) { e.clusters.push(ci); e.scores.push(+score.toFixed(3)); } };
  CLUSTERS.forEach((c, ci) => {
    const sc = TITLE_RULES.map((r, i) => ({ r, i, s: titleScore(c, r) })).sort((x, y) => y.s - x.s || x.i - y.i);
    if (ARGS.has('--diag')) process.stderr.write(`cluster ${ci} [${c.reduce((t, u) => t + unitSize.get(u), 0)}] ${sc.slice(0, 4).map(x => x.r.slug + '=' + x.s.toFixed(2)).join(' ')} :: ${[...c].sort((x, y) => unitSize.get(y) - unitSize.get(x)).slice(0, 10).join(' ')}
`);
    if (sc[0].s < TITLE_MIN_SCORE) { untitled.push(ci); return; }
    const cands = sc.filter(x => x === sc[0] || x.s >= SPLIT_SCORE);
    const parts = new Map(cands.map(x => [x.r.slug, []]));
    for (const u of c) {
      let best = cands[0], bm = unitMatch(u, cands[0].r);
      for (const x of cands.slice(1)) { const m = unitMatch(u, x.r); if (m > bm + 1e-12) { bm = m; best = x; } }
      parts.get(best.r.slug).push(u);
    }
    for (const x of cands) if (parts.get(x.r.slug).length) take(x.r, parts.get(x.r.slug), ci, x.s);
  });
  // a specific rule (one whose patterns fully match at most SPECIFIC_UNITS units in the repo) pulls in every unit it
  // fully matches, from whichever page holds it: the desktop panel and CLI command of a backend feature join that
  // feature's page (git-graph.js -> Git features, codeintel-panel.js -> Code intelligence)
  // A specific rule that no cluster named still gets its own page when the units it fully matches hold at least
  // MIN_CLUSTER symbols: a small subsystem whose package is coupled into a bigger cluster (internal/browser into the
  // tools cluster, internal/doctor into the config cluster) keeps a page instead of vanishing into its neighbour.
  const clusterOfUnit = new Map(); CLUSTERS.forEach((c, ci) => { for (const u of c) clusterOfUnit.set(u, ci); });
  for (const r of TITLE_RULES) {
    const full = UNITS.filter(u => unitMatch(u, r) === 1);
    const fullSyms = full.reduce((t, u) => t + unitSize.get(u), 0);
    if (ARGS.has('--diag')) process.stderr.write(`rule ${r.slug} page=${byRule.has(r.slug)} full=${full.length} syms=${fullSyms} :: ${full.slice(0, 14).map(u => u + '[' + unitSize.get(u) + ']').join(' ')}\n`);
    if (!full.length || full.length > SPECIFIC_UNITS) continue;
    if (!byRule.has(r.slug)) {
      if (fullSyms < MIN_CLUSTER) continue;
      const cis = [...new Set(full.map(u => clusterOfUnit.get(u)))].sort((a, b) => a - b);
      byRule.set(r.slug, { rule: r, units: [], clusters: cis, scores: cis.map(ci => +titleScore(CLUSTERS[ci], r).toFixed(3)) });
    }
    const fs_ = new Set(full);
    for (const [slug, e] of byRule) { if (slug === r.slug) continue; const keep = e.units.filter(u => !fs_.has(u)); if (keep.length !== e.units.length) { e.pulled = (e.pulled || 0) + e.units.length - keep.length; e.units = keep; } }
    const e = byRule.get(r.slug);
    e.units = [...new Set([...e.units, ...full])];
    e.specific = full.length;
  }
  for (const r of TITLE_RULES) {
    const e = byRule.get(r.slug); if (!e || !e.units.length) continue;
    PAGES.push({ slug: r.slug, title: r.title, section: r.section, units: [...e.units].sort(cmp), clusters: e.clusters, score: e.scores, titled: 'rule' });
  }
  const used = new Set(PAGES.map(p => p.slug));
  for (const ci of untitled) {
    const c = CLUSTERS[ci];
    const top = [...c].sort((a, b) => unitSize.get(b) - unitSize.get(a) || cmp(a, b)).slice(0, 2).map(unitLabel);
    const title = titleCase(top.length > 1 ? `${top[0]} & ${top[1]}` : top[0]);
    let slug = title.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '');
    while (used.has(slug)) slug += '-x';
    used.add(slug);
    PAGES.push({ slug, title, section: null, units: [...c], clusters: [ci], score: [0], titled: 'units' });
  }
}
const pageOfUnit = new Map();
for (const p of PAGES) for (const u of p.units) pageOfUnit.set(u, p);
const pageOfNode = id => { const u = unitOfNode.get(id); return u ? pageOfUnit.get(u) : null; };
// directed page coupling
const pageDir = new Map();
for (const [k, w] of dirW) { const [a, b] = k.split('\t'); const pa = pageOfUnit.get(a), pb = pageOfUnit.get(b); if (!pa || !pb || pa === pb) continue; const kk = pa.slug + '\t' + pb.slug; pageDir.set(kk, (pageDir.get(kk) || 0) + w); }
// an untitled page goes in the section of the titled page it is most coupled to
for (const p of PAGES) if (!p.section) {
  let best = null, bw = 0;
  for (const q of PAGES) { if (!q.section || q === p) continue; const w = (pageDir.get(p.slug + '\t' + q.slug) || 0) + (pageDir.get(q.slug + '\t' + p.slug) || 0); if (w > bw || (w === bw && w > 0 && cmp(q.slug, best.slug) < 0)) { bw = w; best = q; } }
  p.section = best ? best.section : 'other';
  p.coupledTo = best ? best.slug : null;
}
const SECTION_ORDER = new Map(SECTIONS.map(([k], i) => [k, i]));
const RULE_ORDER = new Map(TITLE_RULES.map((r, i) => [r.slug, i]));
PAGES.sort((a, b) => SECTION_ORDER.get(a.section) - SECTION_ORDER.get(b.section) || (a.titled === b.titled ? 0 : a.titled === 'rule' ? -1 : 1) || (RULE_ORDER.get(a.slug) ?? 999) - (RULE_ORDER.get(b.slug) ?? 999) || cmp(a.slug, b.slug));
const PAGE_BY_SLUG = new Map(PAGES.map(p => [p.slug, p]));

// ---------------------------------------------------------------------------------------------------------------
// Scope per page
function surfacePage(id) {
  // the page whose code handles a bridge node (else calls it, else declares it)
  const votes = new Map();
  const vote = (nid, w) => { const p = pageOfNode(nid); if (p) votes.set(p.slug, (votes.get(p.slug) || 0) + w); };
  const n = byId.get(id);
  for (const e of outs(id)) if (['registers', 'handles', 'reads_cfg', 'binds'].includes(e.kind)) vote(e.to, 4);
  if (n && n.kind === 'cfg') for (const e of outs(id)) if (e.kind === 'reads_cfg') for (const u of ins(e.to)) if (u.kind === 'uses') vote(u.from, 1);
  for (const e of ins(id)) if (['invokes', 'writes_cfg', 'emits', 'listens', 'renders'].includes(e.kind)) vote(e.from, 2);
  if (!votes.size && n && n.file) { const u = unitOfFile(n.file, n.kind); const p = u && pageOfUnit.get(u); if (p) votes.set(p.slug, 1); }
  let best = null, bw = 0;
  for (const [s, w] of [...votes.entries()].sort((a, b) => cmp(a[0], b[0]))) if (w > bw) { bw = w; best = s; }
  return best ? PAGE_BY_SLUG.get(best) : null;
}
function surfaceInScope(id, units) {
  const n = byId.get(id);
  const inU = nid => units.has(unitOfNode.get(nid));
  for (const e of outs(id)) if (['registers', 'handles', 'binds'].includes(e.kind) && inU(e.to)) return true;
  if (n.kind === 'cfg') for (const e of outs(id)) if (e.kind === 'reads_cfg') { if (inU(e.to)) return true; for (const u of ins(e.to)) if (u.kind === 'uses' && inU(u.from)) return true; }
  for (const e of ins(id)) if (['invokes', 'writes_cfg', 'emits', 'listens', 'renders'].includes(e.kind) && inU(e.from)) return true;
  if (n.kind === 'ui') { const hasCode = outs(id).some(e => e.kind === 'binds') || ins(id).some(e => e.kind === 'renders'); if (!hasCode && units.has(unitOfFile(n.file, n.kind))) return true; }
  return false;
}
// features: home page by where their seeds live
const featureHome = new Map();
const featurePages = new Map(); // feature -> Map(slug -> seed count)
for (const f of D.features) {
  const votes = new Map();
  const vote = (p, w) => { if (p) votes.set(p.slug, (votes.get(p.slug) || 0) + w); };
  for (const s of f.seeds || []) {
    if (s.startsWith('gopkg:')) { const rel = s.slice(6).split(MODULE + '/').join(''); const u = unitOfFile(rel + '/x.go', 'func'); vote(pageOfUnit.get(u) || pageOfUnit.get(pkgOf(rel + '/x.go')), 1); continue; }
    if (unitOfNode.has(s)) vote(pageOfNode(s), 1); else if (byId.has(s)) vote(surfacePage(s), 1);
  }
  for (const u of f.ui_expected || []) if (byId.has(u)) vote(surfacePage(u) || pageOfNode(u), 0.25);
  featurePages.set(f.id, votes);
  let best = null, bw = 0;
  for (const [s, w] of [...votes.entries()].sort((a, b) => cmp(a[0], b[0]))) if (w > bw) { bw = w; best = s; }
  featureHome.set(f.id, best ? PAGE_BY_SLUG.get(best) : PAGES[0]);
}

function scopeOf(p) {
  const units = new Set(p.units);
  const files = new Map(); // file -> symbols
  for (const u of p.units) for (const [f, k] of unitFiles.get(u)) files.set(f, (files.get(f) || 0) + k);
  const nodes = [];
  for (const [id, u] of unitOfNode) if (units.has(u)) nodes.push(id);
  nodes.sort(cmp);
  const surfaces = {};
  for (const k of SURFACE_KINDS) surfaces[k] = [];
  for (const n of G.nodes) if (SURFACE_KINDS.includes(n.kind) && surfaceInScope(n.id, units)) surfaces[n.kind].push(n.id);
  const home = D.features.filter(f => featureHome.get(f.id) === p).map(f => f.id);
  const related = D.features.filter(f => featureHome.get(f.id) !== p && (featurePages.get(f.id).get(p.slug) || 0) >= 1).map(f => f.id);
  return { units, files, nodes, surfaces, home, related };
}
const SCOPES = new Map(PAGES.map(p => [p.slug, scopeOf(p)]));

// ---------------------------------------------------------------------------------------------------------------
// Links (all hrefs are relative; site paths are relative to docs/wiki/)
const SRC_FROM_SITE = '../../'; // docs/wiki/ -> repo root
function relHref(fromPath, toPath) {
  const fromDir = path.posix.dirname(fromPath);
  let r = path.posix.relative(fromDir, toPath);
  return r || path.posix.basename(toPath);
}
const pagePath = slug => (slug === 'index' ? 'index.html' : `${slug}.html`);
const featurePath = id => `feature/${id}.html`;
const refPath = kind => `ref/${kind}.html`;
const SURFACE_TITLES = { rpc: 'RPC methods', cli: 'CLI commands', tool: 'Agent tools', cfg: 'Config keys', event: 'Events', ipc: 'IPC channels', preload: 'Preload APIs', ui: 'UI elements', slash: 'Slash commands', http: 'HTTP routes' };

// inline content: string | {code} | {href, text, code?, kind?} | {badge, cls}
const L = (href, text, code = false) => ({ href, text, code });
const C = code => ({ code });
const B = (badge, cls) => ({ badge, cls });

// ---------------------------------------------------------------------------------------------------------------
// Prose: a small Markdown subset and the citation gate
const MARKER_RE = /\[\[([a-z]+):([^\]\n]+?)\]\]/g;
const MARKER_TYPES = new Set(['go', 'js', 'file', 'feature', 'page', 'site', ...SURFACE_KINDS]);
// name index for identifiers and suffixes of node ids
const nameIndex = new Set();
for (const n of G.nodes) {
  if (n.unresolved) continue;
  if (n.name) nameIndex.add(n.name);
  const id = n.id.replace(/^[a-z]+:/, '');
  for (let i = 0; i < id.length; i++) if (id[i] === '/' || id[i] === '.' || id[i] === '#') nameIndex.add(id.slice(i + 1));
  nameIndex.add(id);
}
function normGoId(rest) {
  if (rest.startsWith('github.com/')) return 'go:' + rest;
  if (rest.startsWith('~/')) return 'go:' + MODULE + '/' + rest.slice(2);
  if (rest.startsWith('~.')) return 'go:' + MODULE + rest.slice(1);
  return 'go:' + MODULE + '/' + rest;
}
function parseFileRef(s) {
  const m = /^([^#:]+?)(?:(?:#L|:)(\d+)(?:-L?(\d+))?)?$/.exec(s.trim());
  if (!m) return null;
  return { file: m[1].replace(/\/$/, ''), start: m[2] ? +m[2] : null, end: m[3] ? +m[3] : (m[2] ? +m[2] : null) };
}
function checkFileRef(ref, where, fails) {
  if (!ref) { fails.push(`${where}: cannot parse file reference`); return false; }
  if (ref.file.startsWith('/') || ref.file.includes('..') || /^[A-Za-z]:/.test(ref.file)) { fails.push(`${where}: path must be relative to the repo root: ${ref.file}`); return false; }
  const lines = fileLines(ref.file);
  if (!lines) {
    if (isDir(ref.file) && ref.start === null) return true;
    fails.push(`${where}: no such file: ${ref.file}`); return false;
  }
  if (ref.start !== null) {
    if (!(ref.start >= 1 && ref.end >= ref.start && ref.end <= lines.length)) { fails.push(`${where}: lines ${ref.start}-${ref.end} are outside ${ref.file} (${lines.length} lines)`); return false; }
  }
  return true;
}
function resolveMarker(type, rest) {
  // returns {id, node?, file?, start?, end?, feature?, page?} or {error}
  rest = rest.trim();
  if (!MARKER_TYPES.has(type)) return { error: `unknown marker type "${type}"` };
  if (type === 'feature') return FEAT.has(rest) ? { feature: rest } : { error: `no feature "${rest}"` };
  if (type === 'page') return (PAGE_BY_SLUG.has(rest) || ['index', 'getting-started', 'glossary', 'features'].includes(rest)) ? { page: rest } : { error: `no page "${rest}"` };
  if (type === 'file') { const r = parseFileRef(rest); const f = []; if (!checkFileRef(r, 'file', f)) return { error: f[0].replace(/^file: /, '') }; return { file: r.file, start: r.start, end: r.end }; }
  let id = type === 'go' ? normGoId(rest) : `${type}:${rest}`;
  const n = byId.get(id);
  if (!n || n.unresolved) return { error: `no graph node ${short(id)}` };
  if (type === 'go' || type === 'js') {
    if (!n.file || !n.line) return { error: `${short(id)} has no source location` };
    const lines = fileLines(n.file);
    if (!lines) return { error: `${short(id)}: file ${n.file} does not exist` };
    if (n.line > lines.length) return { error: `${short(id)}: line ${n.line} is outside ${n.file} (${lines.length} lines)` };
    const nm = declName(n);
    if (nm && !lines[n.line - 1].includes(nm)) return { error: `${short(id)}: ${n.file}:${n.line} does not contain the declaration of ${nm}` };
  }
  return { id, node: n };
}
const GO_JS_FENCE = /^(go|golang|js|javascript|ts|typescript|tsx|jsx|json|py|python|proto|cjs|mjs)$/i;
const OK_FENCE = /^(|sh|shell|bash|console|text|txt)$/i;
const PATHISH = /\.(go|js|cjs|mjs|ts|tsx|jsx|json|md|html|css|toml|ya?ml|proto|py|ps1|sh|txt)(:\d+(-\d+)?)?$/;
const SYMISH = /^[A-Za-z_$][\w$]*(\.[A-Za-z_$][\w$]*)*(\(\))?$/;
let corpusText = null;
function inCorpus(s) {
  if (corpusText === null) {
    const files = [...new Set(G.nodes.map(n => n.file).filter(Boolean))].sort(cmp);
    corpusText = files.map(f => (fileLines(f) || []).join('\n')).join('\n');
  }
  return corpusText.includes(s);
}
function cliPrefixExists(words) {
  for (let k = words.length; k >= 2; k--) if (byId.has('cli:' + words.slice(0, k).join(' '))) return true;
  return false;
}
// checks one code span or token; returns a failure string or null
function checkCodeSpan(tok) {
  const t = tok.trim();
  if (!t) return null;
  if (/\s/.test(t)) {
    const w = t.replace(/^\$\s+/, '').split(/\s+/);
    if (w[0] === 'overkill' && w.length >= 2 && !w[1].startsWith('-') && !cliPrefixExists(w)) return `\`${t}\`: no CLI command "${w.slice(0, 2).join(' ')}" in the graph`;
    return null;
  }
  if (t.includes('://')) return null;
  if (t.startsWith('~/') || t.startsWith('/') || t.startsWith('$')) return inCorpus(t) ? null : `\`${t}\`: this path does not appear in any source file`;
  if (t.includes('/') || PATHISH.test(t)) {
    if (t.startsWith('-')) return null;
    const r = parseFileRef(t.replace(/:(\d+)(-(\d+))?$/, (m, a, b, c) => `#L${a}${c ? '-L' + c : ''}`));
    const f = [];
    if (r && /^[\w./@-]+$/.test(r.file) && !checkFileRef(r, `\`${t}\``, f)) return f[0];
    if (!r || !/^[\w./@-]+$/.test(r.file)) return null;
    return null;
  }
  if (SYMISH.test(t)) {
    const s = t.replace(/\(\)$/, '');
    const symbolLike = s.includes('.') || s.includes('_') || /[A-Z]/.test(s);
    if (!symbolLike) return null;
    if (nameIndex.has(s)) return null;
    // an environment-style constant (FOO_BAR) is fine when the literal appears in the source
    if (/^[A-Z][A-Z0-9]*(_[A-Z0-9]+)+$/.test(s) && inCorpus(s)) return null;
    return `\`${t}\`: no Go/JS symbol, surface or config key with this name in the graph (cite it with a marker or drop it)`;
  }
  return null;
}
function gateProse(text) {
  const fails = [];
  const markers = [];
  const lines = text.replace(/\r/g, '').split('\n');
  let fence = null;
  lines.forEach((raw, i) => {
    const ln = i + 1;
    const fm = /^\s*```\s*([\w-]*)\s*$/.exec(raw);
    if (fm) {
      if (fence === null) {
        fence = fm[1];
        if (GO_JS_FENCE.test(fence) || !OK_FENCE.test(fence)) fails.push(`line ${ln}: \`\`\`${fence} code blocks are not allowed; cite the source with [[file:path#Lstart-Lend]]`);
      } else fence = null;
      return;
    }
    if (fence !== null) {
      for (const m of raw.matchAll(MARKER_RE)) markers.push({ ln, type: m[1], rest: m[2] });
      const cmd = raw.replace(/^\s*\$\s*/, '').trim();
      if (/^overkill\s/.test(cmd)) { const e = checkCodeSpan(cmd); if (e) fails.push(`line ${ln}: ${e}`); }
      return;
    }
    for (const m of raw.matchAll(MARKER_RE)) markers.push({ ln, type: m[1], rest: m[2] });
    const noMarkers = raw.replace(MARKER_RE, ' ');
    if (/\[\[/.test(noMarkers)) fails.push(`line ${ln}: malformed marker (expected [[type:value]])`);
    for (const m of noMarkers.matchAll(/`([^`]+)`/g)) { const e = checkCodeSpan(m[1]); if (e) fails.push(`line ${ln}: ${e}`); }
    const plain = noMarkers.replace(/`[^`]*`/g, ' ');
    for (const m of plain.matchAll(/\[([^\]]*)\]\(([^)\s]+)\)/g)) {
      const href = m[2];
      if (/^[a-z]+:/i.test(href)) fails.push(`line ${ln}: external link ${href} (prose may only link into the repo or the wiki)`);
      else if (!href.startsWith('#')) { const f = []; checkFileRef(parseFileRef(href.replace(/:(\d+)(-(\d+))?$/, (x, a, b, c) => `#L${a}${c ? '-L' + c : ''}`)), `link ${href}`, f); if (f.length) fails.push(`line ${ln}: ${f[0]}`); }
    }
    for (const m of plain.matchAll(/[\w.-]+:(NaN|undefined|null)\b/g)) fails.push(`line ${ln}: invalid line reference ${m[0]}`);
    const plainNoLinks = plain.replace(/\[([^\]]*)\]\(([^)\s]+)\)/g, '$1');
    for (const m of plainNoLinks.matchAll(/(?<![\w./-])((?:[\w.-]+\/)+[\w.-]+|[\w.-]+\.(?:go|js|cjs|mjs|ts|tsx|json|md|html|css|toml|proto|py))(?::(\d+)(?:-(\d+))?)?(?![\w/-])/g)) {
      const p = m[1];
      if (!p.includes('/') && !m[2]) continue; // a bare file name without a line is ordinary text
      if (/^\d/.test(p) || p.split('/').some(s => s === '')) continue;
      const f = [];
      checkFileRef({ file: p.replace(/\.$/, ''), start: m[2] ? +m[2] : null, end: m[3] ? +m[3] : (m[2] ? +m[2] : null) }, `${m[0]}`, f);
      if (f.length) fails.push(`line ${ln}: ${f[0]}`);
    }
  });
  if (fence !== null) fails.push('unclosed ``` code block');
  for (const mk of markers) { const r = resolveMarker(mk.type, mk.rest); if (r.error) fails.push(`line ${mk.ln}: [[${mk.type}:${mk.rest}]]: ${r.error}`); }
  return { fails, markers };
}
// self-test: invented citations must fail, real ones must pass
function selfTest() {
  const fake = [
    'The prompt is assembled by `prompt.Builder` in `internal/prompt/builder.go`.',
    'Chips come from `ChipRegistry` and `LoadActiveChips` (internal/prompt/chips.go).',
    'Responses go through `FilterResponse` in `internal/personality/filter.go` and `ApplyTone` in internal/personality/humanizer.go:12-40.',
    'Each turn runs in `RunTurn`; see README.md:NaN for details. Also [[go:internal/prompt.Builder]] and [[file:README.md#L999999]].',
    '```go\nfunc RunTurn() {}\n```',
  ].join('\n');
  const fr = gateProse(fake);
  const must = ['README.md:NaN', 'prompt.Builder', 'internal/prompt/builder.go', 'ChipRegistry', 'LoadActiveChips', 'FilterResponse', 'internal/personality/filter.go', 'ApplyTone', 'internal/personality/humanizer.go', 'RunTurn', 'internal/prompt.Builder', 'README.md#L999999', '```go'];
  const missed = must.filter(s => !fr.fails.some(x => x.includes(s)));
  // a real citation: the first Go function with a declaration line, and its file
  const real = G.nodes.find(n => n.kind === 'func' && n.file && n.line && declName(n) && (fileLines(n.file) || [])[n.line - 1]?.includes(declName(n)));
  const ok = gateProse(`Real: [[go:${short(real.id).slice(3)}]] in \`${real.file}\` at [[file:${real.file}#L${real.line}]], \`${real.name}\`.`);
  return { missed, realFails: ok.fails, caught: fr.fails.length };
}

// Markdown subset -> blocks (prose only). Inline: `code`, **bold**, *em*, [text](href), [[markers]].
function proseInline(s, ctx) {
  const out = [];
  let i = 0;
  const re = /(\[\[([a-z]+):([^\]\n]+?)\]\])|(`([^`]+)`)|(\*\*([^*]+)\*\*)|(\*([^*\s][^*]*)\*)|(\[([^\]]+)\]\(([^)\s]+)\))/g;
  let m;
  while ((m = re.exec(s))) {
    if (m.index > i) out.push(s.slice(i, m.index));
    if (m[1]) out.push(markerInline(m[2], m[3], ctx));
    else if (m[4]) out.push(checkCodeSpan(m[5]) ? { bad: m[5] } : C(m[5]));
    else if (m[6]) out.push({ strong: m[7] });
    else if (m[8]) out.push({ em: m[9] });
    else if (m[10]) { const href = m[12]; out.push(href.startsWith('#') ? L(href, m[11]) : srcLinkRaw(href, m[11], ctx)); }
    i = re.lastIndex;
  }
  if (i < s.length) out.push(s.slice(i));
  return out;
}
function srcLinkRaw(href, text, ctx) {
  const r = parseFileRef(href.replace(/:(\d+)(-(\d+))?$/, (x, a, b, c) => `#L${a}${c ? '-L' + c : ''}`));
  if (!r) return text;
  return L({ src: r.file, line: r.start }, text);
}
function markerInline(type, rest, ctx) {
  const r = resolveMarker(type, rest);
  if (r.error) return { bad: `[[${type}:${rest}]]` };
  if (r.feature) return L({ feature: r.feature }, FEAT.get(r.feature).name);
  if (r.page) return L({ page: r.page }, r.page === 'index' ? 'Overview' : (PAGE_BY_SLUG.get(r.page) || { title: titleCase(r.page.replace(/-/g, ' ')) }).title);
  if (r.file) return L({ src: r.file, line: r.start }, r.start ? `${r.file}:${r.start}${r.end && r.end !== r.start ? '-' + r.end : ''}` : r.file, true);
  return symInline(r.id);
}
function proseBlocks(text, ctx) {
  const blocks = [];
  const lines = text.replace(/\r/g, '').split('\n');
  let para = [], list = null, fence = null, fenceLines = [];
  const flush = () => {
    if (para.length) { blocks.push({ t: 'p', inl: proseInline(para.join(' '), ctx) }); para = []; }
    if (list) { blocks.push({ t: list.ordered ? 'ol' : 'ul', items: list.items.map(x => proseInline(x, ctx)) }); list = null; }
  };
  for (const raw of lines) {
    const fm = /^\s*```\s*([\w-]*)\s*$/.exec(raw);
    if (fm) { if (fence === null) { flush(); fence = fm[1]; fenceLines = []; } else { blocks.push({ t: 'pre', text: fenceLines.join('\n') }); fence = null; } continue; }
    if (fence !== null) { fenceLines.push(raw); continue; }
    const h = /^(#{1,4})\s+(.*)$/.exec(raw);
    if (h) { flush(); blocks.push({ t: 'h', level: Math.min(4, h[1].length + 2), inl: proseInline(h[2], ctx) }); continue; }
    const li = /^\s*([-*]|\d+\.)\s+(.*)$/.exec(raw);
    if (li) { if (para.length) { blocks.push({ t: 'p', inl: proseInline(para.join(' '), ctx) }); para = []; } const ordered = /\d/.test(li[1]); if (!list || list.ordered !== ordered) { if (list) flush(); list = { ordered, items: [] }; } list.items.push(li[2]); continue; }
    if (!raw.trim()) { flush(); continue; }
    if (list && /^\s+/.test(raw)) { list.items[list.items.length - 1] += ' ' + raw.trim(); continue; }
    if (list) flush();
    para.push(raw.trim());
  }
  if (fence !== null) blocks.push({ t: 'pre', text: fenceLines.join('\n') });
  flush();
  return blocks;
}
const PROSE = new Map();
if (fs.existsSync(PROSE_DIR)) for (const f of fs.readdirSync(PROSE_DIR).sort(cmp)) if (f.endsWith('.md')) PROSE.set(f.slice(0, -3), fs.readFileSync(path.join(PROSE_DIR, f), 'utf8'));
const PROSE_SLUGS = new Set(['index', 'getting-started', 'glossary', ...PAGES.map(p => p.slug)]);
const GATE = new Map();
for (const [slug, text] of PROSE) {
  const r = gateProse(text);
  if (!PROSE_SLUGS.has(slug)) r.fails.unshift(`tools/featuremap/wiki/prose/${slug}.md does not match any page (pages: ${[...PROSE_SLUGS].sort(cmp).join(', ')})`);
  GATE.set(slug, r);
}

// ---------------------------------------------------------------------------------------------------------------
// Inline helpers that need the page model
function symInline(id) {
  const n = byId.get(id);
  if (!n) return C(id);
  if (n.kind === 'claim') return L({ src: n.file, line: n.line }, label(id), true);
  if (SURFACE_KINDS.includes(n.kind)) return L({ ref: n.kind, anchor: anchor(id) }, id, true);
  const own = COV[id];
  const feats = Array.isArray(own) && own.length <= 3 ? own : [];
  return { href: n.file ? { src: n.file, line: n.line } : null, text: label(id), code: true, feats };
}
const ownerInline = (id, page) => {
  const o = COV[id];
  if (Array.isArray(o)) {
    if (o.length <= 3) return join(o.map(f => L({ feature: f }, f)));
    // many owners: name the ones whose home is this page
    const local = page ? o.filter(f => featureHome.get(f) === page).slice(0, 2) : [];
    return [`${o.length} features`, ...(local.length ? [' (incl. ', ...join(local.map(f => L({ feature: f }, f))), ')'] : [])];
  }
  if (typeof o === 'string' && o.startsWith('shared:')) return [`shared (${o.slice(7)} features)`];
  if (o === '??') return [B('orphan', 'warn')];
  return ['–'];
};
const srcInline = (file, line) => (file ? L({ src: file, line }, line ? `${file}:${line}` : file, true) : '–');
const STATUS_CLS = { confirmed: 'ok', derived: 'info', generic: 'muted', via_chat: 'chat', claimed_only: 'bad', '??': 'bad' };
function statusBadge(f) {
  if (f.ui === '??') return B('?? no UI', 'bad');
  if (f.ui === '??claimed') return B('??claimed', 'bad');
  return B(f.ui_status, STATUS_CLS[f.ui_status] || 'muted');
}
const CC_CLS = { matches: 'ok', partial: 'warn', contradicts: 'bad' };
const IMPL_CLS = { real: 'ok', partial: 'warn', stub: 'bad', missing: 'bad' };

// ---------------------------------------------------------------------------------------------------------------
// Chains -> steps for diagrams
function bestChain(f) {
  if (f.best_chain) { const m = /^(\w+)\[(\d+)\]$/.exec(f.best_chain); if (m && f.chains && f.chains[m[1]] && f.chains[m[1]][+m[2]]) return { type: m[1], chain: f.chains[m[1]][+m[2]] }; }
  return null;
}
function triedSteps(f) {
  const t = farthest(f);
  if (!t) return null;
  const toks = (t.path || '').split(/ (<-[a-z_]+-|-[a-z_]+->) /);
  const steps = [];
  for (let i = 0; i < toks.length; i += 2) {
    const id = toks[i]; const n = byId.get(id) || {};
    const ek = toks[i + 1];
    steps.push({ id, kind: n.kind || '?', file: n.file, line: n.line, edge_kind_to_next: ek ? ek.replace(/^<?-|->?$/g, '').replace(/-$/, '') : null, dir: ek ? (ek.startsWith('<') ? '<-' : '->') : null });
  }
  if (t.stopped_at && steps.length && steps[steps.length - 1].id !== t.stopped_at.id) steps.push({ id: t.stopped_at.id, kind: t.stopped_at.kind, file: t.stopped_at.file, line: t.stopped_at.line, edge_kind_to_next: null });
  return { type: t.type, steps, reason: t.reason || t.category || 'no UI reached', category: t.category };
}

// ---------------------------------------------------------------------------------------------------------------
// Page builders. A page is {path, title, section, crumbs, blocks, md}. Blocks:
//   {t:'h', level, inl, id?} {t:'p', inl} {t:'ul'|'ol', items:[inl]} {t:'table', head:[..], rows:[[inl..]..], cls?}
//   {t:'chain', type, steps, end:'ui'|'q', reason?, caption} {t:'banner', items} {t:'pre', text} {t:'details', summary, blocks}
//   {t:'note', inl}
const ALL = [];
const H = (level, text, id) => ({ t: 'h', level, inl: [text], id: id || anchor(text.toLowerCase().replace(/\s+/g, '-')) });
const P = (...inl) => ({ t: 'p', inl });
const T = (head, rows, cls) => ({ t: 'table', head, rows, cls });
const join = (arr, sep = ', ') => { const o = []; arr.forEach((x, i) => { if (i) o.push(sep); o.push(...(Array.isArray(x) ? x : [x])); }); return o; };
const cap = (arr, n) => (arr.length > n ? arr.slice(0, n) : arr);
const fmt = n => String(n).replace(/\B(?=(\d{3})+(?!\d))/g, ',');

function chainBlockFor(f, caption) {
  const bc = bestChain(f);
  if (bc) return { t: 'chain', type: bc.type, steps: bc.chain.steps, end: 'ui', caption: caption || `${bc.type} chain, ${bc.chain.length} hops, cost ${bc.chain.cost}${bc.chain.generic ? ' (generic UI end)' : ''}` };
  const tr = triedSteps(f);
  if (tr) return { t: 'chain', type: tr.type, steps: tr.steps, end: 'q', reason: tr.reason, caption: caption || `no chain reaches a UI element; ${tr.type} search stopped (${tr.category || 'stop'})` };
  return { t: 'chain', type: '-', steps: (f.seeds || []).slice(0, 1).map(id => ({ id, kind: (byId.get(id) || {}).kind || '?', file: (byId.get(id) || {}).file, line: (byId.get(id) || {}).line })), end: 'q', reason: 'no search result', caption: 'no chain' };
}
function banner(slug) {
  const g = GATE.get(slug);
  if (!g || !g.fails.length) return [];
  return [{ t: 'banner', items: g.fails }];
}
function proseSection(slug) {
  const text = PROSE.get(slug);
  if (!text) return [{ t: 'note', inl: ['No curated prose yet. Everything on this page is generated from the graph. Prose goes in ', C(`tools/featuremap/wiki/prose/${slug}.md`), ' and must pass ', C('node tools/featuremap/wiki.mjs --check'), '.'] }];
  return [...banner(slug), { t: 'prose', blocks: proseBlocks(text, { slug }) }];
}

function subsystemPage(p) {
  const S = SCOPES.get(p.slug);
  const blocks = [];
  const totalLines = [...S.files.keys()].reduce((s, f) => s + lineCount(f), 0);
  const featIds = S.home;
  const q = featIds.filter(id => FEAT.get(id).flag).length;
  blocks.push(P(`${fmt(S.files.size)} files, ${fmt(totalLines)} lines, ${fmt(S.nodes.length)} graph symbols in ${p.units.length} units; ${featIds.length} features live here`, q ? [', ', B(`${q} without UI (??)`, 'bad')] : '', '. ', p.titled === 'units' ? `No title rule matched this cluster, so it is named after its biggest units${p.coupledTo ? ` and filed next to the page it is most coupled to (${PAGE_BY_SLUG.get(p.coupledTo).title})` : ''}.` : `Title rule score ${p.score.join(', ')} over ${p.clusters.length} graph cluster${p.clusters.length > 1 ? 's' : ''}.`));
  // relevant source files
  const relCount = new Map();
  const bump = (f, w) => { if (f && fileLines(f)) relCount.set(f, (relCount.get(f) || 0) + w); };
  const g = GATE.get(p.slug);
  if (g) for (const mk of g.markers) { const r = resolveMarker(mk.type, mk.rest); if (r.file) bump(r.file, 5); if (r.node && r.node.file) bump(r.node.file, 5); }
  const keySyms = S.nodes.filter(id => SYMBOL_KINDS.has(byId.get(id).kind) && !byId.get(id).unresolved).map(id => [id, indeg(id)]).sort((a, b) => b[1] - a[1] || cmp(a[0], b[0]));
  for (const [id] of keySyms.slice(0, 15)) bump(byId.get(id).file, 2);
  for (const fid of featIds) { const f = FEAT.get(fid); for (const e of f.evidence || []) bump(e.file, 1); }
  const rel = [...relCount.entries()].sort((a, b) => b[1] - a[1] || cmp(a[0], b[0])).slice(0, 40).map(([f]) => f).sort(cmp);
  blocks.push({ t: 'details', summary: `Relevant source files (${rel.length})`, open: true, blocks: [{ t: 'ul', items: rel.map(f => [srcInline(f, null), ` (${fmt(lineCount(f))} lines)`]) }] });
  blocks.push(H(2, 'Overview', 'overview'));
  blocks.push(...proseSection(p.slug));
  // packages and files
  blocks.push(H(2, 'Packages and files', 'packages'));
  const unitRows = p.units.map(u => { const fs_ = [...unitFiles.get(u).keys()].sort(cmp); return { u, fs_, lines: fs_.reduce((s, f) => s + lineCount(f), 0), syms: unitSize.get(u) }; }).sort((a, b) => b.lines - a.lines || cmp(a.u, b.u));
  blocks.push(T(['Unit', 'Files', 'Lines', 'Symbols'], unitRows.map(r => [[C(r.u)], [String(r.fs_.length)], [fmt(r.lines)], [fmt(r.syms)]]), 'num'));
  const fileRows = [...S.files.keys()].sort(cmp).map(f => [[srcInline(f, null)], [fmt(lineCount(f))], [fmt(S.files.get(f))]]);
  blocks.push({ t: 'details', summary: `All ${S.files.size} files`, blocks: [T(['File', 'Lines', 'Symbols'], fileRows, 'num')] });
  // key symbols
  blocks.push(H(2, 'Key types and functions', 'key-symbols'));
  blocks.push(P('Ranked by in-degree: distinct callers over uses, dispatch, registers, handles, binds, invokes and matches edges, from anywhere in the graph.'));
  const keyTypes = keySyms.filter(([id]) => byId.get(id).kind === 'type').slice(0, KEY_SYMBOLS / 2);
  const keyFns = keySyms.filter(([id]) => byId.get(id).kind !== 'type').slice(0, KEY_SYMBOLS);
  const symRow = ([id, d]) => [[symInline(id)], [byId.get(id).kind + (byId.get(id).typekind ? ` (${byId.get(id).typekind})` : '')], [String(d)], ownerInline(id, p), [srcInline(byId.get(id).file, byId.get(id).line)]];
  if (keyTypes.length) blocks.push(T(['Type', 'Kind', 'In-degree', 'Owned by', 'Declared at'], keyTypes.map(symRow)));
  if (keyFns.length) blocks.push(T(['Function', 'Kind', 'In-degree', 'Owned by', 'Declared at'], keyFns.map(symRow)));
  // features
  blocks.push(H(2, 'Features', 'features'));
  if (!featIds.length) blocks.push(P('No feature has most of its seeds here.'));
  for (const fid of featIds) {
    const f = FEAT.get(fid);
    blocks.push({ t: 'h', level: 3, inl: [L({ feature: fid }, f.name), ' ', statusBadge(f), ' ', B(f.implementation, IMPL_CLS[f.implementation] || 'muted'), ' ', B(`claim ${f.claim_check}`, CC_CLS[f.claim_check] || 'muted')], id: 'f-' + anchor(fid) });
    if (f.claim) blocks.push(P(f.claim));
    blocks.push(chainBlockFor(f));
  }
  if (S.related.length) {
    blocks.push(H(3, 'Related features (seeds here, home elsewhere)', 'related'));
    blocks.push({ t: 'ul', items: S.related.map(fid => { const f = FEAT.get(fid); return [L({ feature: fid }, f.name), ' ', statusBadge(f), ' (home: ', L({ page: featureHome.get(fid).slug }, featureHome.get(fid).title), ')']; }) });
  }
  // surfaces
  blocks.push(H(2, 'Surfaces', 'surfaces'));
  blocks.push(P('RPC methods, CLI commands, agent tools, config keys, events, IPC channels, preload APIs, UI elements, slash commands and HTTP routes that code on this page registers, handles, reads, emits, listens to, calls or renders.'));
  for (const k of SURFACE_KINDS) {
    const ids = S.surfaces[k];
    if (!ids.length) continue;
    blocks.push(H(3, `${SURFACE_TITLES[k]} (${ids.length})`, 's-' + k));
    blocks.push(T([SURFACE_TITLES[k].replace(/s$/, ''), 'Declared at', 'Handled by / read by', 'Features'], cap(ids, LIST_CAP).map(id => surfaceRow(id))));
    if (ids.length > LIST_CAP) blocks.push(P(`and ${ids.length - LIST_CAP} more; see `, L({ ref: k }, SURFACE_TITLES[k]), '.'));
  }
  // contradictions
  blocks.push(H(2, 'Claims versus code', 'claims'));
  const cc = featIds.filter(id => FEAT.get(id).claim_check !== 'matches');
  if (!cc.length) blocks.push(P('Every feature on this page has claim_check ', C('matches'), '.'));
  for (const fid of cc) {
    const f = FEAT.get(fid);
    blocks.push({ t: 'h', level: 3, inl: [L({ feature: fid }, f.name), ' ', B(`claim ${f.claim_check}`, CC_CLS[f.claim_check])], id: 'c-' + anchor(fid) });
    if (f.claim) blocks.push(P({ strong: 'Claim:' }, ' ', f.claim));
    const site = (f.seeds || []).filter(s => s.startsWith('site:'));
    if (site.length) blocks.push(P('Website: ', ...join(site.map(s => symInline(s)))));
    if (f.claim_note) blocks.push(P({ strong: 'Finding:' }, ' ', f.claim_note));
  }
  // dead code
  blocks.push(H(2, 'Dead-code candidates', 'dead-code'));
  const dead = S.nodes.filter(id => {
    const n = byId.get(id);
    if (!SYMBOL_KINDS.has(n.kind) || n.unresolved) return false;
    if (COV[id] !== '??' || indeg(id) > 0) return false;
    if (n.name === 'main' || n.name === 'init' || /^(Test|Benchmark|Example|Fuzz)/.test(n.name)) return false;
    if (n.kind === 'jsfunc' && (/[:<]/.test(n.name) || n.name.includes('@'))) return false;
    if (outs(id).some(e => e.kind === 'implements')) return false;
    return true;
  });
  blocks.push(P(`${dead.length} symbols that no feature reaches (coverage `, C('??'), ') and that nothing calls, registers, binds or dispatches to. Methods that satisfy an interface, ', C('main'), '/', C('init'), ' and test helpers are left out. A candidate can still be reached by reflection, a build tag or an external caller.'));
  if (dead.length) blocks.push(T(['Symbol', 'Kind', 'Declared at'], cap(dead, 100).map(id => [[symInline(id)], [byId.get(id).kind], [srcInline(byId.get(id).file, byId.get(id).line)]])));
  if (dead.length > 100) blocks.push(P(`and ${dead.length - 100} more.`));
  // dependencies
  blocks.push(H(2, 'Dependencies between pages', 'deps'));
  const outD = PAGES.filter(q => q !== p).map(q => [q, pageDir.get(p.slug + '\t' + q.slug) || 0]).filter(x => x[1]).sort((a, b) => b[1] - a[1] || cmp(a[0].slug, b[0].slug)).slice(0, 10);
  const inD = PAGES.filter(q => q !== p).map(q => [q, pageDir.get(q.slug + '\t' + p.slug) || 0]).filter(x => x[1]).sort((a, b) => b[1] - a[1] || cmp(a[0].slug, b[0].slug)).slice(0, 10);
  blocks.push(T(['Calls into', 'Edges'], outD.map(([q, w]) => [[L({ page: q.slug }, q.title)], [fmt(w)]]), 'num'));
  blocks.push(T(['Called from', 'Edges'], inD.map(([q, w]) => [[L({ page: q.slug }, q.title)], [fmt(w)]]), 'num'));
  return { path: pagePath(p.slug), title: p.title, section: p.section, slug: p.slug, blocks };
}

function surfaceRow(id) {
  const n = byId.get(id);
  const handlers = [];
  for (const e of outs(id)) if (['registers', 'handles', 'reads_cfg', 'binds'].includes(e.kind)) handlers.push(e.to);
  const hs = [...new Set(handlers)].sort(cmp);
  const feats = surfaceFeatures(id);
  return [[{ text: id, code: true, id: anchor(id), href: { ref: n.kind, anchor: anchor(id) } }], [srcInline(n.file, n.line)], hs.length ? join(cap(hs, 3).map(h => symInline(h))).concat(hs.length > 3 ? [` +${hs.length - 3}`] : []) : ['–'], feats.length ? join(cap(feats, 4).map(f => L({ feature: f }, f))).concat(feats.length > 4 ? [` +${feats.length - 4}`] : []) : ['–']];
}
// features per surface node: owners (members by_kind[kind][""]) plus seeds / ui_expected / derived ui
const surfaceFeat = new Map();
{
  const add = (id, f) => (surfaceFeat.get(id) || surfaceFeat.set(id, new Set()).get(id)).add(f);
  for (const fid of Object.keys(MEMBERS).sort(cmp)) {
    const bk = MEMBERS[fid].by_kind || {};
    for (const k of SURFACE_KINDS) for (const id of ((bk[k] || {})[''] || [])) add(id, fid);
  }
  for (const f of D.features) { for (const s of f.seeds || []) add(s, f.id); for (const s of f.ui_expected || []) add(s, f.id); if (Array.isArray(f.ui)) for (const s of f.ui) add(s, f.id); }
}
const surfaceFeatures = id => [...(surfaceFeat.get(id) || [])].sort(cmp);

function featurePage(f) {
  const blocks = [];
  const home = featureHome.get(f.id);
  blocks.push(P(statusBadge(f), ' ', B(f.implementation, IMPL_CLS[f.implementation] || 'muted'), ' ', B(`claim ${f.claim_check}`, CC_CLS[f.claim_check] || 'muted'), ' ', B(`tier ${f.tier}`, 'muted'), ' ', B(f.category, 'muted'), f.new_feature ? [' ', B('new feature', 'info')] : ''));
  blocks.push(P('Home page: ', L({ page: home.slug }, home.title), '. ', `ui_evidence ${f.ui_evidence}`, f.ui_quality ? `, ui_quality ${f.ui_quality}` : '', '.'));
  blocks.push(H(2, 'Claim', 'claim'));
  blocks.push(P(f.claim || '(no claim text)'));
  if ((f.sources || []).length) blocks.push({ t: 'ul', items: f.sources.map(s => [srcInline(s.file, s.line), s.quote ? [' "', s.quote, '"'] : '']) });
  blocks.push(H(2, 'Chain', 'chain'));
  blocks.push(chainBlockFor(f));
  if (f.chains) for (const t of ['entry', 'config', 'output']) for (const [i, ch] of (f.chains[t] || []).entries()) {
    if (f.best_chain === `${t}[${i}]`) continue;
    blocks.push({ t: 'details', summary: `${t}[${i}]: ${ch.length} hops to ${ch.ui}, cost ${ch.cost}${ch.generic ? ' (generic)' : ''}`, blocks: [{ t: 'ol', items: ch.steps.map(st => [{ text: label(st.id), code: true, href: st.file ? { src: st.file, line: st.line } : null }, st.edge_kind_to_next ? ` ${st.dir === '->' ? '-' + st.edge_kind_to_next + '->' : '<-' + st.edge_kind_to_next + '-'}` : '']) }] });
  }
  if (f.tried) {
    const rows = ['entry', 'config', 'output'].filter(t => f.tried[t]).map(t => { const tr = f.tried[t]; return [[t], [tr.category || '–'], [tr.reason || '–'], tr.stopped_at ? [srcInline(tr.stopped_at.file, tr.stopped_at.line)] : ['–']]; });
    if (rows.length) blocks.push({ t: 'details', summary: 'Where each search stopped', blocks: [T(['Search', 'Category', 'Reason', 'Stopped at'], rows)] });
  }
  if (f.generic_reason) blocks.push(P({ strong: 'Generic:' }, ' ', f.generic_reason));
  blocks.push(H(2, 'UI: expected versus derived', 'ui'));
  const exp = new Set(f.ui_expected || []), der = new Set(Array.isArray(f.ui) ? f.ui : []), reached = new Set(f.ui_expected_reached || []);
  const allUi = [...new Set([...exp, ...der])].sort(cmp);
  if (!allUi.length) blocks.push(P(B('??', 'bad'), ' No UI element is expected and none is derived.'));
  else blocks.push(T(['UI element', 'Expected', 'Derived (chain end)', 'Declared at'], allUi.map(u => [[symInline(u)], [exp.has(u) ? (reached.has(u) ? 'yes, reached' : 'yes, not reached') : 'no'], [der.has(u) ? 'yes' : 'no'], [srcInline((byId.get(u) || {}).file, (byId.get(u) || {}).line)]])));
  if ((f.ui_expected_missing || []).length) blocks.push(P(B('missing', 'bad'), ' Expected but absent from the graph: ', ...join(f.ui_expected_missing.map(C))));
  blocks.push(H(2, 'Seeds', 'seeds'));
  blocks.push(P(`From ${f.seeds_from || 'features.json'}.`));
  blocks.push(T(['Seed', 'Kind', 'Declared at'], (f.seeds || []).map(s => [[symInline(s)], [(byId.get(s) || {}).kind || (s.startsWith('gopkg:') ? 'gopkg' : '?')], [srcInline((byId.get(s) || {}).file, (byId.get(s) || {}).line)]])));
  if ((f.seed_issues || []).length) blocks.push({ t: 'details', summary: `Seed issues (${f.seed_issues.length})`, blocks: [{ t: 'ul', items: f.seed_issues.map(x => [x]) }] });
  if ((f.seeds_missing || []).length) blocks.push(P(B('missing seeds', 'bad'), ' ', ...join(f.seeds_missing.map(x => C(typeof x === 'string' ? x : x.id)))));
  blocks.push(H(2, 'Evidence', 'evidence'));
  if ((f.evidence || []).length) blocks.push(T(['Where', 'Node', 'Note'], f.evidence.map(e => [[srcInline(e.file, e.line)], e.node ? [symInline(e.node)] : ['–'], [e.note || '']])));
  else blocks.push(P('No curated evidence.'));
  if (f.claim_note) { blocks.push(H(2, 'Claim check', 'claim-note')); blocks.push(P(B(`claim ${f.claim_check}`, CC_CLS[f.claim_check] || 'muted'), ' ', f.claim_note)); }
  blocks.push(H(2, 'History', 'history'));
  blocks.push(T(['Round', 'By', 'Change'], (f.history || []).map(h => [[h.round || ''], [h.by || ''], [h.change || '']])));
  if ((f.overlays || []).length) blocks.push(P('Mapping files: ', ...join(f.overlays.map(o => srcInline(o, null)))));
  blocks.push(H(2, 'Members by kind', 'members'));
  const mem = MEMBERS[f.id];
  if (!mem) blocks.push(P('No members.'));
  else {
    blocks.push(P(`Nodes this feature owns (reached from its seeds, reached by at most ${D.members.rules.shared_when_reached_by_more_than} features). It also reaches ${fmt(mem.shared_reached || 0)} shared nodes.`));
    const kinds = Object.keys(mem.by_kind).sort(cmp);
    blocks.push(T(['Kind', 'Count'], kinds.map(k => [[k], [fmt(Object.values(mem.by_kind[k]).reduce((s, a) => s + a.length, 0))]]), 'num'));
    for (const k of kinds) {
      const ids = [];
      for (const grp of Object.keys(mem.by_kind[k]).sort(cmp)) for (const nm of mem.by_kind[k][grp]) ids.push(memberId(k, grp, nm));
      ids.sort(cmp);
      blocks.push({ t: 'details', summary: `${k} (${ids.length}${ids.length > MEMBER_CAP ? `, first ${MEMBER_CAP}` : ''})`, blocks: [{ t: 'ul', cls: 'cols', items: cap(ids, MEMBER_CAP).map(id => [byId.has(id) ? { ...symInline(id), feats: undefined } : C(id)]) }] });
    }
  }
  return { path: featurePath(f.id), title: f.name, section: 'ref', slug: 'feature/' + f.id, blocks, crumbs: [L({ page: 'features' }, 'Features'), L({ page: home.slug }, home.title)] };
}
function memberId(kind, grp, nm) {
  if (grp === '') return nm;
  if (kind === 'jsfunc') return `js:${grp}#${nm}`;
  return `go:${MODULE}${grp === '.' ? '' : '/' + grp}.${nm}`;
}

function refPage(kind) {
  const ids = G.nodes.filter(n => n.kind === kind).map(n => n.id).sort(cmp);
  const blocks = [P(`${fmt(ids.length)} ${SURFACE_TITLES[kind].toLowerCase()} in the graph, each with where it is declared, what handles it, who calls it, the features that seed or own it and the subsystem page it belongs to.`)];
  const rows = ids.map(id => {
    const n = byId.get(id);
    const handlers = [...new Set(outs(id).filter(e => ['registers', 'handles', 'reads_cfg', 'binds'].includes(e.kind)).map(e => e.to))].sort(cmp);
    const callers = [...new Set(ins(id).filter(e => ['invokes', 'writes_cfg', 'emits', 'listens', 'renders', 'launches'].includes(e.kind)).map(e => e.from))].sort(cmp);
    const feats = surfaceFeatures(id);
    const pg = surfacePage(id);
    const extra = kind === 'cli' && n.short ? [' ', n.short] : kind === 'cfg' && n.type ? [' ', C(n.type)] : [];
    return [[{ text: id, code: true, id: anchor(id) }, ...extra], [srcInline(n.file, n.line)], handlers.length ? join(cap(handlers, 3).map(symInline)).concat(handlers.length > 3 ? [` +${handlers.length - 3}`] : []) : ['–'], callers.length ? join(cap(callers, 3).map(symInline)).concat(callers.length > 3 ? [` +${callers.length - 3}`] : []) : ['–'], feats.length ? join(cap(feats, 4).map(f => L({ feature: f }, f))).concat(feats.length > 4 ? [` +${feats.length - 4}`] : []) : ['–'], pg ? [L({ page: pg.slug }, pg.title)] : ['–']];
  });
  blocks.push(T([SURFACE_TITLES[kind].replace(/s$/, ''), 'Declared at', 'Handled / read by', 'Called / written / emitted by', 'Features', 'Page'], rows));
  return { path: refPath(kind), title: SURFACE_TITLES[kind], section: 'ref', slug: 'ref/' + kind, blocks, crumbs: [L({ page: 'reference' }, 'Reference')] };
}

function featuresIndexPage() {
  const blocks = [P(`${D.features.length} features. `, B(`${D.features.filter(f => f.flag === '??').length} ??`, 'bad'), ' have no chain to any UI element; ', B(`${D.features.filter(f => f.flag === '??claimed').length} ??claimed`, 'bad'), ' have an expected UI that no chain reaches.')];
  const counts = {}; for (const f of D.features) counts[f.ui_status] = (counts[f.ui_status] || 0) + 1;
  blocks.push(T(['ui_status', 'Features'], Object.keys(counts).sort(cmp).map(k => [[B(k, STATUS_CLS[k] || 'muted')], [String(counts[k])]]), 'num'));
  for (const p of PAGES) {
    const ids = SCOPES.get(p.slug).home;
    if (!ids.length) continue;
    blocks.push({ t: 'h', level: 2, inl: [L({ page: p.slug }, p.title), ` (${ids.length})`], id: 'p-' + p.slug });
    blocks.push(T(['Feature', 'UI', 'Implementation', 'Claim', 'Category'], ids.map(id => { const f = FEAT.get(id); return [[L({ feature: id }, f.name)], [statusBadge(f)], [B(f.implementation, IMPL_CLS[f.implementation] || 'muted')], [B(f.claim_check, CC_CLS[f.claim_check] || 'muted')], [f.category]]; })));
  }
  return { path: 'features.html', title: 'Features', section: 'ref', slug: 'features', blocks };
}
function referenceIndexPage() {
  const blocks = [P('Every surface the feature map extracts, one table per kind.')];
  blocks.push(T(['Kind', 'Count'], SURFACE_KINDS.map(k => [[L({ ref: k }, SURFACE_TITLES[k])], [fmt(G.nodes.filter(n => n.kind === k).length)]]), 'num'));
  return { path: 'reference.html', title: 'Reference', section: 'ref', slug: 'reference', blocks };
}

function overviewPage() {
  const blocks = [];
  blocks.push(P('A wiki for Overkill generated from the feature map in ', C('docs/featuremap/'), '. Pages, scopes, symbol tables, chains and surfaces are computed from ', C('graph.json'), ', ', C('chains.json'), ', ', C('members.json'), ' and ', C('coverage.json'), '; prose is optional and every code reference in it is checked against the graph and the files on disk.'));
  blocks.push(H(2, 'Overview', 'overview'));
  blocks.push(...proseSection('index'));
  blocks.push(H(2, 'Subsystems', 'subsystems'));
  blocks.push(P(`The code graph has ${fmt(UNITS.length)} units (Go packages, with packages over ${SPLIT_PACKAGE_AT} symbols split by file, and frontend files). A Louvain pass over their coupling (resolution ${RESOLUTION}) gives ${CLUSTERS.length} clusters, which make ${PAGES.length} pages.`));
  const rows = [];
  for (const [sk, st] of SECTIONS) for (const p of PAGES.filter(x => x.section === sk)) {
    const S = SCOPES.get(p.slug);
    rows.push([[st], [L({ page: p.slug }, p.title)], [fmt(S.files.size)], [fmt([...S.files.keys()].reduce((s, f) => s + lineCount(f), 0))], [fmt(S.nodes.length)], [String(S.home.length)], [String(S.home.filter(id => FEAT.get(id).flag).length)]]);
  }
  blocks.push(T(['Section', 'Page', 'Files', 'Lines', 'Symbols', 'Features', '??'], rows, 'num'));
  blocks.push(H(2, 'The graph', 'graph'));
  const kc = {}; for (const n of G.nodes) kc[n.kind] = (kc[n.kind] || 0) + 1;
  const ec = {}; for (const e of G.edges) ec[e.kind] = (ec[e.kind] || 0) + 1;
  blocks.push(T(['Node kind', 'Count'], Object.keys(kc).sort(cmp).map(k => [[k], [fmt(kc[k])]]), 'num'));
  blocks.push(T(['Edge kind', 'Count'], Object.keys(ec).sort(cmp).map(k => [[k], [fmt(ec[k])]]), 'num'));
  const st = {}; for (const f of D.features) st[f.ui_status] = (st[f.ui_status] || 0) + 1;
  blocks.push(T(['Feature ui_status', 'Count'], Object.keys(st).sort(cmp).map(k => [[B(k, STATUS_CLS[k] || 'muted')], [String(st[k])]]), 'num'));
  return { path: 'index.html', title: 'Overview', section: 'start', slug: 'index', blocks };
}
function gettingStartedPage() {
  const blocks = [];
  blocks.push(...proseSection('getting-started'));
  blocks.push(H(2, 'Entry points', 'entry'));
  const rows = [];
  for (const n of G.nodes.filter(n => n.kind === 'func' && n.name === 'main' && n.file && n.file.startsWith('cmd/')).sort((a, b) => cmp(a.id, b.id))) rows.push([['Go CLI (', C('cmd/overkill'), ')'], [symInline(n.id)]]);
  for (const pj of ['desktop/package.json', 'tui/package.json', 'ide/vscode/package.json']) {
    const lines = fileLines(pj); if (!lines) continue;
    let j; try { j = JSON.parse(lines.join('\n')); } catch { continue; }
    const dir = path.posix.dirname(pj);
    const ln = lines.findIndex(l => /"main"\s*:/.test(l)) + 1;
    if (j.main) rows.push([[C(pj), ' main'], [srcInline(path.posix.normalize(dir + '/' + j.main), null), ' (', srcInline(pj, ln || null), ')']]);
    const sl = lines.findIndex(l => /"scripts"\s*:/.test(l)) + 1;
    if (j.scripts) rows.push([[C(pj), ' scripts'], [Object.keys(j.scripts).sort(cmp).map(s => s).join(', '), ' (', srcInline(pj, sl || null), ')']]);
  }
  blocks.push(T(['Entry', 'Where'], rows));
  const mk = fileLines('Makefile');
  if (mk) {
    blocks.push(H(2, 'Make targets', 'make'));
    const tr = [];
    mk.forEach((l, i) => { const m = /^([A-Za-z][\w-]*):(?!=)/.exec(l); if (m) tr.push([[C('make ' + m[1])], [srcInline('Makefile', i + 1)], [C((mk[i + 1] || '').trim())]]); });
    blocks.push(T(['Target', 'Defined at', 'First recipe line'], tr));
  }
  blocks.push(H(2, 'Top-level CLI commands', 'cli'));
  const cl = G.nodes.filter(n => n.kind === 'cli' && n.name.split(' ').length === 2).sort((a, b) => cmp(a.id, b.id));
  blocks.push(T(['Command', 'Summary', 'Registered at', 'Page'], cl.map(n => { const pg = surfacePage(n.id); return [[L({ ref: 'cli', anchor: anchor(n.id) }, n.name, true)], [n.short || ''], [srcInline(n.file, n.line)], pg ? [L({ page: pg.slug }, pg.title)] : ['–']]; })));
  return { path: 'getting-started.html', title: 'Getting started', section: 'start', slug: 'getting-started', blocks };
}
function glossaryPage() {
  const blocks = [];
  blocks.push(...proseSection('glossary'));
  blocks.push(H(2, 'Feature map terms', 'terms'));
  const terms = [
    ['ui_status confirmed', 'a chain ends at one of the feature\'s expected UI elements (ui_expected)'],
    ['ui_status derived', 'a chain that does not go through agent tool dispatch reaches some other, specific UI element'],
    ['ui_status generic', 'chains reach only generic UI ends (UI nodes that the entry walks of many features reach through shared runtime)'],
    ['ui_status via_chat', 'the only chains go through agent tool dispatch: the UI reaches the code only when the model calls a tool'],
    ['??claimed / claimed_only', 'a UI is expected for the feature but no chain reaches it'],
    ['?? (no UI)', 'no chain from the feature\'s seeds reaches any UI element'],
    ['chain', 'a path in the graph from a feature seed to a ui:* node; entry chains walk callers, config chains go through a config key, output chains go through an event'],
    ['seed', 'a graph node the curated mapping names as the start of a feature'],
    ['owned / shared / orphan', 'a Go or JS symbol reached from the seeds of at most 25% of features is owned by them; more is shared; none is orphan (coverage ??)'],
    ['claim_check', 'matches, partial or contradicts: whether the code does what the catalog and website claim'],
    ['implementation', 'real, partial, stub or missing'],
    ['unit', 'a Go package (large packages split by file) or a frontend file; units are what the wiki clusters into pages'],
    ['in-degree', 'distinct callers of a symbol over uses, dispatch, registers, handles, binds, invokes and matches edges'],
    ['dead-code candidate', 'an orphan symbol with in-degree 0 that does not implement an interface method'],
  ];
  blocks.push(T(['Term', 'Meaning'], terms.map(([a, b]) => [[{ strong: a }], [b]])));
  blocks.push(H(2, 'Node kinds', 'kinds'));
  const kc = {}; for (const n of G.nodes) kc[n.kind] = (kc[n.kind] || 0) + 1;
  blocks.push(T(['Kind', 'Count', 'Reference'], Object.keys(kc).sort(cmp).map(k => [[C(k)], [fmt(kc[k])], SURFACE_KINDS.includes(k) ? [L({ ref: k }, SURFACE_TITLES[k])] : ['–']]), 'num'));
  blocks.push(H(2, 'Subsystems', 'subsystems'));
  blocks.push(T(['Page', 'Section', 'Units'], [...PAGES].sort((a, b) => cmp(a.title.toLowerCase(), b.title.toLowerCase()) || cmp(a.slug, b.slug)).map(p => [[L({ page: p.slug }, p.title)], [SECTIONS.find(s => s[0] === p.section)[1]], [p.units.slice(0, 6).join(', ') + (p.units.length > 6 ? `, +${p.units.length - 6}` : '')]])));
  blocks.push(H(2, 'Features A to Z', 'features'));
  blocks.push(T(['Feature', 'Id', 'Claim'], [...D.features].sort((a, b) => cmp(a.name.toLowerCase(), b.name.toLowerCase()) || cmp(a.id, b.id)).map(f => [[L({ feature: f.id }, f.name)], [C(f.id)], [f.claim]])));
  return { path: 'glossary.html', title: 'Glossary', section: 'ref', slug: 'glossary', blocks };
}

// ---------------------------------------------------------------------------------------------------------------
// Rendering
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
// Artifact mode (--artifact): the same blocks render for a hash-routed single page. Page links become #<slug>, links to
// an anchor become #<slug>--<encoded anchor> (element ids become x-<encoded anchor>), and links to repo files become
// plain text spans, since the published page cannot open them. Off (null) for the static wiki, whose bytes do not change.
let ART = null;
// page path -> slug: index -> overview, feature/<id> -> f-<id>, ref/<kind> -> ref-<kind>, <x>.html -> <x>. A top-level
// page that would land in one of those namespaces (overview, f-*, ref-*) or in p-* gets a p- prefix, so the map is
// injective; buildArtifact also checks that every slug matches ART_SLUG_RE (no "--", which separates the anchor).
const ART_SLUG_RE = /^[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*$/;
function artSlug(pagePathOrSlug) {
  const stem = pagePathOrSlug.replace(/\.html$/, '');
  if (stem === 'index') return 'overview';
  if (stem.startsWith('feature/')) return 'f-' + stem.slice(8);
  if (stem.startsWith('ref/')) return 'ref-' + stem.slice(4);
  return stem === 'overview' || /^(f|ref|p)-/.test(stem) ? 'p-' + stem : stem;
}
// anchor -> [A-Za-z0-9-]: letters and digits stay, every other UTF-8 byte becomes -<2 hex digits> (prefix-free, so injective)
const artAnchor = a => [...Buffer.from(String(a), 'utf8')].map(b => ((b >= 48 && b <= 57) || (b >= 65 && b <= 90) || (b >= 97 && b <= 122) ? String.fromCharCode(b) : '-' + b.toString(16).padStart(2, '0'))).join('');
const artId = a => 'x-' + artAnchor(a);
function artHref(h, fromPath) {
  if (typeof h === 'string') return h.startsWith('#') ? `#${artSlug(fromPath)}--${artAnchor(h.slice(1))}` : null;
  if (h.src) return null;
  if (h.page) return '#' + artSlug(h.page === 'index' ? 'index' : h.page);
  if (h.feature) return '#' + artSlug(featurePath(h.feature));
  if (h.ref) return '#' + artSlug(refPath(h.ref)) + (h.anchor ? '--' + artAnchor(h.anchor) : '');
  return null;
}
function resolveHref(h, fromPath, md) {
  if (h == null) return null;
  if (ART && !md) return artHref(h, fromPath);
  if (typeof h === 'string') return h;
  const ext = md ? '.md' : '.html';
  const site = p => { const t = md ? p.replace(/\.html$/, '.md') : p; return relHref(fromPath, t); };
  if (h.src) { const toRoot = '../'.repeat((fromPath.match(/\//g) || []).length) + (md ? '../../../' : SRC_FROM_SITE); return toRoot + h.src + (h.line ? `#L${h.line}` : ''); }
  if (h.page) return site(h.page === 'index' ? 'index.html' : `${h.page}.html`);
  if (h.feature) return site(featurePath(h.feature));
  if (h.ref) return site(refPath(h.ref)) + (h.anchor ? '#' + h.anchor : '');
  void ext;
  return null;
}
function inlHTML(x, from) {
  if (x == null || x === '') return '';
  if (Array.isArray(x)) return x.map(y => inlHTML(y, from)).join('');
  if (typeof x === 'string') return esc(x);
  if (x.code !== undefined && x.text === undefined) return `<code>${esc(x.code)}</code>`;
  if (x.badge !== undefined) return `<span class="badge ${x.cls || ''}">${esc(x.badge)}</span>`;
  if (x.strong !== undefined) return `<strong>${esc(x.strong)}</strong>`;
  if (x.em !== undefined) return `<em>${esc(x.em)}</em>`;
  if (x.bad !== undefined) return `<span class="unverified-ref">${esc(x.bad)}</span>`;
  if (x.text !== undefined) {
    const href = resolveHref(x.href, from, false);
    const inner = x.code ? `<code>${esc(x.text)}</code>` : esc(x.text);
    const idAttr = x.id ? ` id="${esc(ART ? artId(x.id) : x.id)}"` : '';
    let s;
    if (ART && x.href && x.href.src) { const loc = x.href.src + (x.href.line ? ':' + x.href.line : ''); s = `<span class="src"${idAttr} title="${esc(loc)}">${inner}</span>`; }
    else s = href ? `<a href="${esc(href)}"${idAttr}>${inner}</a>` : `<span${idAttr}>${inner}</span>`;
    if (x.feats && x.feats.length) s += `<sup class="feats">${x.feats.map(f => `<a href="${esc(resolveHref({ feature: f }, from, false))}" title="feature ${esc(f)}">${esc(f)}</a>`).join(' ')}</sup>`;
    return s;
  }
  return '';
}
const mdEsc = s => String(s).replace(/\|/g, '\\|').replace(/\n/g, ' ');
function inlMD(x, from) {
  if (x == null || x === '') return '';
  if (Array.isArray(x)) return x.map(y => inlMD(y, from)).join('');
  if (typeof x === 'string') return x.replace(/([*_[\]<>])/g, '\\$1');
  const code = s => { const t = String(s); return t.includes('`') ? '`` ' + t + ' ``' : '`' + t + '`'; };
  if (x.code !== undefined && x.text === undefined) return code(x.code);
  if (x.badge !== undefined) return `**[${x.badge}]**`;
  if (x.strong !== undefined) return `**${x.strong}**`;
  if (x.em !== undefined) return `*${x.em}*`;
  if (x.bad !== undefined) return `~~${x.bad}~~`;
  if (x.text !== undefined) {
    const href = resolveHref(x.href, from, true);
    const inner = x.code ? code(x.text) : x.text.replace(/([*_[\]<>])/g, '\\$1');
    let s = href ? `[${inner}](${href.replace(/ /g, '%20').replace(/\(/g, '%28').replace(/\)/g, '%29')})` : inner;
    if (x.feats && x.feats.length) s += ' (' + x.feats.map(f => `[${f}](${resolveHref({ feature: f }, from, true)})`).join(', ') + ')';
    return s;
  }
  return '';
}

function chainSVG(b, from) {
  const steps = b.steps || [];
  const W = 680, BH = 44, GAP = 24, PAD = 8;
  const n = steps.length + (b.end === 'q' ? 1 : 0);
  const Ht = PAD * 2 + n * BH + Math.max(0, n - 1) * GAP;
  const parts = [`<svg class="chain" viewBox="0 0 ${W} ${Ht}" width="100%" style="max-width:${W}px" role="img" aria-label="${esc(b.caption || 'chain')}">`];
  parts.push(`<title>${esc((b.caption || '') + ': ' + steps.map(s => s.id).join(' -> ') + (b.end === 'q' ? ' -> ??' : ''))}</title>`);
  const trunc = (s, k) => (s.length > k ? s.slice(0, k - 1) + '…' : s);
  steps.forEach((s, i) => {
    const y = PAD + i * (BH + GAP);
    const kind = s.kind || '?';
    const cls = kind === 'ui' ? 'k-ui' : (s.id || '').startsWith('go:') ? 'k-go' : (s.id || '').startsWith('js:') ? 'k-js' : 'k-bridge';
    const lab = label(s.id || '?');
    const href = s.file && !ART ? resolveHref({ src: s.file, line: s.line }, from, false) : null;
    const fl = s.file ? `${s.file}${s.line ? ':' + s.line : ''}` : '';
    parts.push(`<g class="${cls}"><rect x="1" y="${y}" width="${W - 2}" height="${BH}" rx="6"/>`);
    parts.push(`<text x="12" y="${y + 18}" class="kd">${esc(kind)}</text><text x="78" y="${y + 18}" class="id">${esc(trunc(lab, 80))}</text>`);
    if (fl) parts.push(href ? `<a href="${esc(href)}"><text x="78" y="${y + 35}" class="fl">${esc(trunc(fl, 84))}</text></a>` : `<text x="78" y="${y + 35}" class="fl">${esc(fl)}</text>`);
    parts.push('</g>');
    if (i < n - 1) {
      const ay = y + BH;
      const ek = s.edge_kind_to_next;
      const lbl = ek ? (s.dir === '->' ? `-${ek}->` : `<-${ek}-`) : '';
      const at = s.edge_at ? ` @ ${s.edge_at}` : '';
      parts.push(`<line x1="40" y1="${ay}" x2="40" y2="${ay + GAP - 2}" class="ar"/><path d="M35 ${ay + GAP - 7} L40 ${ay + GAP - 1} L45 ${ay + GAP - 7}" class="ah"/>`);
      if (lbl || at) parts.push(`<text x="54" y="${ay + 16}" class="ek">${esc(trunc(lbl + at, 90))}</text>`);
    }
  });
  if (b.end === 'q') {
    const y = PAD + steps.length * (BH + GAP);
    parts.push(`<g class="k-q"><rect x="1" y="${y}" width="${W - 2}" height="${BH}" rx="6"/><text x="12" y="${y + 18}" class="kd">??</text><text x="78" y="${y + 18}" class="id">no UI element reached</text><text x="78" y="${y + 35}" class="fl">${esc(trunc(b.reason || '', 84))}</text></g>`);
  }
  parts.push('</svg>');
  return parts.join('');
}
function chainMD(b, from) {
  const lines = [`*${b.caption || 'chain'}*`, ''];
  (b.steps || []).forEach((s, i) => {
    const loc = s.file ? ` ([${s.file}${s.line ? ':' + s.line : ''}](${resolveHref({ src: s.file, line: s.line }, from, true)}))` : '';
    lines.push(`${i + 1}. \`${s.kind}\` \`${label(s.id || '?')}\`${loc}${s.edge_kind_to_next ? ` ${s.dir === '->' ? `\`-${s.edge_kind_to_next}->\`` : `\`<-${s.edge_kind_to_next}-\``}` : ''}`);
  });
  if (b.end === 'q') lines.push(`${(b.steps || []).length + 1}. **?? no UI element reached**: ${b.reason || ''}`);
  return lines.join('\n');
}

function blocksHTML(blocks, from) {
  const o = [];
  for (const b of blocks) {
    if (b.t === 'h') o.push(`<h${b.level}${b.id ? ` id="${esc(ART ? artId(b.id) : b.id)}"` : ''}>${inlHTML(b.inl, from)}</h${b.level}>`);
    else if (b.t === 'p') o.push(`<p>${inlHTML(b.inl, from)}</p>`);
    else if (b.t === 'note') o.push(`<p class="note">${inlHTML(b.inl, from)}</p>`);
    else if (b.t === 'ul' || b.t === 'ol') o.push(`<${b.t}${b.cls ? ` class="${b.cls}"` : ''}>${b.items.map(it => `<li>${inlHTML(it, from)}</li>`).join('')}</${b.t}>`);
    else if (b.t === 'table') o.push(`<div class="tw"><table${b.cls ? ` class="${b.cls}"` : ''}><thead><tr>${b.head.map(h => `<th>${esc(h)}</th>`).join('')}</tr></thead><tbody>${b.rows.map(r => `<tr>${r.map(c => `<td>${inlHTML(c, from)}</td>`).join('')}</tr>`).join('')}</tbody></table></div>`);
    else if (b.t === 'chain') o.push(ART ? `<figure class="chainfig"><div class="sx">${chainSVG(b, from)}</div><figcaption>${esc(b.caption || '')}</figcaption></figure>` : `<figure class="chainfig">${chainSVG(b, from)}<figcaption>${esc(b.caption || '')}</figcaption></figure>`);
    else if (b.t === 'banner') o.push(`<div class="banner" role="alert"><strong>Unverified.</strong> The curated prose on this page failed the citation gate (<code>node tools/featuremap/wiki.mjs --check</code>):<ul>${b.items.map(x => `<li>${esc(x)}</li>`).join('')}</ul></div>`);
    else if (b.t === 'pre') o.push(`<pre>${esc(b.text)}</pre>`);
    else if (b.t === 'prose') o.push(`<div class="prose">${blocksHTML(b.blocks, from)}</div>`);
    else if (b.t === 'details') o.push(`<details${b.open ? ' open' : ''}><summary>${esc(b.summary)}</summary>${blocksHTML(b.blocks, from)}</details>`);
  }
  return o.join('\n');
}
function blocksMD(blocks, from) {
  const o = [];
  for (const b of blocks) {
    if (b.t === 'h') o.push(`${'#'.repeat(b.level)} ${inlMD(b.inl, from)}`);
    else if (b.t === 'p') o.push(inlMD(b.inl, from));
    else if (b.t === 'note') o.push('> ' + inlMD(b.inl, from));
    else if (b.t === 'ul') o.push(b.items.map(it => `- ${inlMD(it, from)}`).join('\n'));
    else if (b.t === 'ol') o.push(b.items.map((it, i) => `${i + 1}. ${inlMD(it, from)}`).join('\n'));
    else if (b.t === 'table') { if (!b.rows.length) continue; o.push([`| ${b.head.map(mdEsc).join(' | ')} |`, `|${b.head.map(() => '---').join('|')}|`, ...b.rows.map(r => `| ${r.map(c => mdEsc(inlMD(c, from))).join(' | ')} |`)].join('\n')); }
    else if (b.t === 'chain') o.push(chainMD(b, from));
    else if (b.t === 'banner') o.push(['> **Unverified.** The curated prose on this page failed the citation gate:', ...b.items.map(x => `> - ${x}`)].join('\n'));
    else if (b.t === 'pre') o.push('```text\n' + b.text + '\n```');
    else if (b.t === 'prose') o.push(blocksMD(b.blocks, from));
    else if (b.t === 'details') o.push(`**${b.summary}**\n\n` + blocksMD(b.blocks, from));
  }
  return o.join('\n\n');
}

function navHTML(cur) {
  const o = ['<nav class="side" aria-label="Pages">'];
  for (const [sk, st] of SECTIONS) {
    const items = [];
    if (sk === 'start') items.push(['index.html', 'Overview', 'index'], ['getting-started.html', 'Getting started', 'getting-started']);
    for (const p of PAGES.filter(x => x.section === sk)) items.push([pagePath(p.slug), p.title, p.slug]);
    if (sk === 'ref') items.push(['features.html', `Features (${D.features.length})`, 'features'], ['reference.html', 'Surfaces', 'reference'], ['glossary.html', 'Glossary', 'glossary']);
    if (!items.length) continue;
    o.push(`<div class="sec"><div class="st">${esc(st)}</div><ul>`);
    for (const [href, title, slug] of items) o.push(`<li${slug === cur.slug || (cur.slug.startsWith('ref/') && slug === 'reference') || (cur.slug.startsWith('feature/') && slug === 'features') ? ' class="cur"' : ''}><a href="${esc(relHref(cur.path, href))}">${esc(title)}</a></li>`);
    o.push('</ul></div>');
  }
  o.push('</nav>');
  return o.join('');
}
function pageHTML(pg) {
  const root = '../'.repeat((pg.path.match(/\//g) || []).length);
  const crumbs = pg.crumbs ? `<div class="crumbs">${pg.crumbs.map(c => inlHTML(c, pg.path)).join(' / ')}</div>` : (pg.section && pg.section !== 'start' ? `<div class="crumbs">${esc((SECTIONS.find(s => s[0] === pg.section) || [, ''])[1])}</div>` : '');
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${esc(pg.title)} · Overkill wiki</title>
<link rel="stylesheet" href="${root}assets/wiki.css">
<script defer src="${root}assets/wiki.js"></script>
</head>
<body data-root="${root}">
<header class="top"><a class="brand" href="${root}index.html">Overkill wiki</a><div class="search"><input id="q" type="search" placeholder="Search pages, symbols, features, surfaces" autocomplete="off" aria-label="Search"><div id="results" hidden></div></div><button id="navbtn" type="button" aria-label="Pages">Pages</button></header>
<div class="wrap">
${navHTML(pg)}
<main>
${crumbs}<h1>${esc(pg.title)}</h1>
${blocksHTML(pg.blocks, pg.path)}
<footer>Generated by <code>tools/featuremap/wiki.mjs</code> from <code>docs/featuremap/</code>. Do not edit; regenerate with <code>node tools/featuremap/run.mjs</code>.</footer>
</main>
</div>
</body>
</html>
`;
}
function pageMD(pg) {
  const from = pg.path;
  const crumbs = pg.crumbs ? pg.crumbs.map(c => inlMD(c, from)).join(' / ') + '\n\n' : '';
  return `<!-- Generated by tools/featuremap/wiki.mjs. Do not edit. -->\n\n${crumbs}# ${pg.title}\n\n${blocksMD(pg.blocks, from)}\n`;
}

const CSS = `:root{--bg:#fbfbfa;--fg:#1d1f21;--muted:#5f6368;--line:#dcdcd8;--panel:#f1f1ee;--link:#1a5fb4;--code:#efefeb;
--ok:#1e7a3c;--ok-bg:#e3f3e8;--info:#1a5fb4;--info-bg:#e4eefa;--warn:#8a5a00;--warn-bg:#fbf0d9;--bad:#b3261e;--bad-bg:#fbe6e4;--chat:#6b4fa0;--chat-bg:#eee8f7;
--go:#e8f1f8;--go-s:#5b8db8;--js:#f6f1e1;--js-s:#b39a4a;--br:#eef0ea;--br-s:#7b8a6a;--ui:#e3f3e8;--ui-s:#1e7a3c;--q:#fbe6e4;--q-s:#b3261e}
@media (prefers-color-scheme:dark){:root:not([data-theme="light"]){--bg:#17181a;--fg:#e6e6e3;--muted:#a0a3a8;--line:#33363a;--panel:#1f2123;--link:#7fb0ff;--code:#26282b;
--ok:#7fd49a;--ok-bg:#1d3326;--info:#7fb0ff;--info-bg:#1c2a3d;--warn:#e8c26a;--warn-bg:#3a2f17;--bad:#ff8a80;--bad-bg:#3d1f1d;--chat:#c3a8f0;--chat-bg:#2c2440;
--go:#1c2a36;--go-s:#5b8db8;--js:#2e2a1c;--js-s:#b39a4a;--br:#23271f;--br-s:#8a9a78;--ui:#1d3326;--ui-s:#7fd49a;--q:#3d1f1d;--q-s:#ff8a80}}
:root[data-theme="dark"]{--bg:#17181a;--fg:#e6e6e3;--muted:#a0a3a8;--line:#33363a;--panel:#1f2123;--link:#7fb0ff;--code:#26282b;--ok:#7fd49a;--ok-bg:#1d3326;--info:#7fb0ff;--info-bg:#1c2a3d;--warn:#e8c26a;--warn-bg:#3a2f17;--bad:#ff8a80;--bad-bg:#3d1f1d;--chat:#c3a8f0;--chat-bg:#2c2440;--go:#1c2a36;--js:#2e2a1c;--br:#23271f;--ui:#1d3326;--q:#3d1f1d}
*{box-sizing:border-box}html,body{margin:0;background:var(--bg);color:var(--fg)}
body{font:15px/1.55 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
a{color:var(--link);text-decoration:none}a:hover{text-decoration:underline}
code,pre,.chain text{font-family:ui-monospace,SFMono-Regular,Consolas,"Liberation Mono",monospace}
code{background:var(--code);padding:1px 4px;border-radius:4px;font-size:.88em;overflow-wrap:anywhere}
pre{background:var(--code);padding:10px 12px;border-radius:6px;overflow:auto}
.top{position:sticky;top:0;z-index:5;display:flex;gap:12px;align-items:center;padding:10px 16px;background:var(--panel);border-bottom:1px solid var(--line)}
.brand{font-weight:600;color:var(--fg);white-space:nowrap}
.search{position:relative;flex:1;max-width:560px}
#q{width:100%;padding:7px 10px;border:1px solid var(--line);border-radius:6px;background:var(--bg);color:var(--fg);font:inherit}
#results{position:absolute;left:0;right:0;top:40px;max-height:70vh;overflow:auto;background:var(--bg);border:1px solid var(--line);border-radius:6px;box-shadow:0 6px 24px rgba(0,0,0,.15)}
#results a{display:block;padding:6px 10px;border-bottom:1px solid var(--line);color:var(--fg)}#results a:hover,#results a.sel{background:var(--panel);text-decoration:none}
#results .k{display:inline-block;min-width:64px;font-size:.75em;color:var(--muted);text-transform:uppercase}
#results .s{display:block;font-size:.8em;color:var(--muted);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
#navbtn{display:none;margin-left:auto;padding:6px 10px;border:1px solid var(--line);border-radius:6px;background:var(--bg);color:var(--fg);font:inherit}
.wrap{display:flex;align-items:flex-start}
.side{position:sticky;top:53px;width:260px;flex:none;max-height:calc(100vh - 53px);overflow:auto;padding:12px 12px 40px;border-right:1px solid var(--line);font-size:.92em}
.side .st{margin:12px 0 4px;font-size:.75em;font-weight:600;text-transform:uppercase;letter-spacing:.04em;color:var(--muted)}
.side ul{list-style:none;margin:0;padding:0}.side li a{display:block;padding:3px 8px;border-radius:5px;color:var(--fg)}
.side li.cur a{background:var(--panel);font-weight:600}
main{flex:1;min-width:0;max-width:1100px;padding:16px 28px 60px}
h1{margin:.2em 0 .4em;font-size:1.8em}h2{margin-top:1.8em;padding-bottom:4px;border-bottom:1px solid var(--line)}h3{margin-top:1.4em}
.crumbs{font-size:.85em;color:var(--muted)}
.tw{overflow-x:auto;margin:10px 0}table{border-collapse:collapse;font-size:.88em;min-width:50%}
th,td{border:1px solid var(--line);padding:4px 8px;text-align:left;vertical-align:top}th{background:var(--panel)}
table.num td:not(:first-child){text-align:right;font-variant-numeric:tabular-nums}
.badge{display:inline-block;padding:0 7px;border-radius:9px;font-size:.78em;font-weight:600;line-height:1.6;background:var(--panel);color:var(--muted);white-space:nowrap}
.badge.ok{background:var(--ok-bg);color:var(--ok)}.badge.info{background:var(--info-bg);color:var(--info)}.badge.warn{background:var(--warn-bg);color:var(--warn)}
.badge.bad{background:var(--bad-bg);color:var(--bad);outline:1px solid var(--bad)}.badge.chat{background:var(--chat-bg);color:var(--chat)}
.banner{border:2px solid var(--bad);background:var(--bad-bg);color:var(--fg);border-radius:8px;padding:10px 14px;margin:12px 0}.banner strong{color:var(--bad)}
.unverified-ref{color:var(--bad);text-decoration:line-through}
.note{color:var(--muted);font-size:.9em;border-left:3px solid var(--line);padding-left:10px}
.prose{border-left:3px solid var(--ok);padding-left:14px}
sup.feats{font-size:.7em;margin-left:3px}sup.feats a{margin-right:3px}
details{margin:8px 0;padding:4px 10px;border:1px solid var(--line);border-radius:6px}details summary{cursor:pointer;font-weight:600}
ul.cols{columns:2;font-size:.88em}
.chainfig{margin:8px 0 16px}.chainfig figcaption{font-size:.82em;color:var(--muted)}
.chain text{font-size:12px;fill:var(--fg)}.chain .kd{font-weight:700;fill:var(--muted)}.chain .fl{fill:var(--link)}.chain .ek{fill:var(--muted);font-size:11px}
.chain rect{stroke-width:1.2}.chain .ar{stroke:var(--muted)}.chain .ah{fill:none;stroke:var(--muted)}
.k-go rect{fill:var(--go);stroke:var(--go-s)}.k-js rect{fill:var(--js);stroke:var(--js-s)}.k-bridge rect{fill:var(--br);stroke:var(--br-s)}.k-ui rect{fill:var(--ui);stroke:var(--ui-s)}
.k-q rect{fill:var(--q);stroke:var(--q-s);stroke-width:2;stroke-dasharray:5 3}.k-q .kd,.k-q .id{fill:var(--bad)}
footer{margin-top:48px;font-size:.8em;color:var(--muted)}
@media (max-width:820px){.side{display:none;position:fixed;top:53px;left:0;bottom:0;z-index:4;background:var(--bg);max-height:none}body.nav .side{display:block}#navbtn{display:block}main{padding:12px 16px 48px}ul.cols{columns:1}}
`;
const JS = `(function(){
var root=document.body.getAttribute('data-root')||'';
var btn=document.getElementById('navbtn');if(btn)btn.addEventListener('click',function(){document.body.classList.toggle('nav')});
var q=document.getElementById('q'),res=document.getElementById('results');if(!q||!res)return;
var idx=null,loading=false,sel=-1;
function load(cb){if(idx){cb();return}if(loading)return;loading=true;var s=document.createElement('script');s.src=root+'assets/search-index.js';s.onload=function(){idx=window.WIKI_INDEX||[];cb()};s.onerror=function(){res.hidden=false;res.textContent='Search index failed to load.'};document.head.appendChild(s)}
function esc(t){return String(t).replace(/[&<>"]/g,function(c){return{'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]})}
function run(){var v=q.value.trim().toLowerCase();sel=-1;if(!v){res.hidden=true;res.innerHTML='';return}
var terms=v.split(/\\s+/),out=[];
for(var i=0;i<idx.length;i++){var e=idx[i],t=e[0].toLowerCase(),h=t+' '+(e[3]||'').toLowerCase(),ok=true,sc=0;
for(var j=0;j<terms.length;j++){var p=h.indexOf(terms[j]);if(p<0){ok=false;break}sc+=t.indexOf(terms[j])===0?0:(t.indexOf(terms[j])>0?1:3)}
if(!ok)continue;if(t===v)sc-=5;sc+=e[4]||0;out.push([sc,t.length,i])}
out.sort(function(a,b){return a[0]-b[0]||a[1]-b[1]||a[2]-b[2]});
res.innerHTML=out.slice(0,40).map(function(o){var e=idx[o[2]],u=e[2].charAt(0)==='@'?root+'../../'+e[2].slice(1):root+e[2],sub=e[2].charAt(0)==='@'?e[2].slice(1).replace('#L',':')+(e[3]?' · '+e[3]:''):e[3];return '<a href="'+esc(u)+'"><span class="k">'+esc(e[1])+'</span>'+esc(e[0])+(sub?'<span class="s">'+esc(sub)+'</span>':'')+'</a>'}).join('')||'<a>No match</a>';
res.hidden=false}
q.addEventListener('focus',function(){load(function(){if(q.value)run()})});
q.addEventListener('input',function(){load(run)});
q.addEventListener('keydown',function(ev){var as=res.querySelectorAll('a[href]');if(ev.key==='ArrowDown'||ev.key==='ArrowUp'){ev.preventDefault();if(!as.length)return;sel=(sel+(ev.key==='ArrowDown'?1:-1)+as.length)%as.length;as.forEach(function(a,i){a.classList.toggle('sel',i===sel)})}else if(ev.key==='Enter'){var a=as[sel>=0?sel:0];if(a)location.href=a.getAttribute('href')}else if(ev.key==='Escape'){res.hidden=true}});
document.addEventListener('click',function(ev){if(!res.contains(ev.target)&&ev.target!==q)res.hidden=true});
document.addEventListener('keydown',function(ev){if(ev.key==='/'&&document.activeElement!==q){ev.preventDefault();q.focus()}});
})();
`;

function searchIndex() {
  // [title, kind, target, subtitle, rank penalty]; target is a path from docs/wiki/, or @<repo path>#L<line> for source
  const e = [];
  e.push(['Overview', 'page', 'index.html', 'Start here', 0], ['Getting started', 'page', 'getting-started.html', 'Start here', 0], ['Glossary', 'page', 'glossary.html', 'Reference', 0], ['Features', 'page', 'features.html', 'Reference', 0], ['Surfaces', 'page', 'reference.html', 'Reference', 0]);
  for (const p of PAGES) e.push([p.title, 'page', pagePath(p.slug), (SECTIONS.find(s => s[0] === p.section) || [, ''])[1] + ' · ' + p.units.slice(0, 4).join(', '), 0]);
  for (const k of SURFACE_KINDS) e.push([SURFACE_TITLES[k], 'page', refPath(k), 'Reference', 0]);
  for (const f of D.features) e.push([f.name, 'feature', featurePath(f.id), `${f.id} · ${f.ui === '??' ? '?? no UI' : f.ui === '??claimed' ? '??claimed' : f.ui_status} · ${featureHome.get(f.id).title}`, 1]);
  for (const n of G.nodes) {
    if (SURFACE_KINDS.includes(n.kind)) { e.push([n.id, n.kind, refPath(n.kind) + '#' + anchor(n.id), '', 2]); continue; }
    if (!SYMBOL_KINDS.has(n.kind) || n.unresolved || !n.file) continue;
    const pg = pageOfNode(n.id);
    e.push([label(n.id), n.kind, '@' + n.file + (n.line ? `#L${n.line}` : ''), pg ? pg.title : '', 3]);
  }
  return e;
}

// ---------------------------------------------------------------------------------------------------------------
// Main
if (PAGES_ONLY) {
  process.stdout.write(JSON.stringify(PAGES.map(p => ({ slug: p.slug, title: p.title, section: (SECTIONS.find(s => s[0] === p.section) || [, ''])[1], units: p.units })), null, 1) + '\n');
  process.exit(0);
}
const st = selfTest();
if (CHECK) {
  let bad = 0;
  const lines = [];
  for (const [slug, g] of [...GATE.entries()].sort((a, b) => cmp(a[0], b[0]))) {
    lines.push(`${g.fails.length ? 'FAIL' : 'ok  '} ${slug}.md (${g.markers.length} markers)`);
    for (const f of g.fails) lines.push(`     ${f}`);
    if (g.fails.length) bad++;
  }
  if (!GATE.size) lines.push('no prose files in tools/featuremap/wiki/prose/ (nothing to check)');
  lines.push(`self-test: ${st.caught} failures raised on invented citations; ${st.missed.length ? 'MISSED ' + st.missed.join(', ') : 'none missed'}; real citations ${st.realFails.length ? 'FAILED: ' + st.realFails.join('; ') : 'pass'}`);
  process.stdout.write(lines.join('\n') + '\n');
  process.exit(bad || st.missed.length || st.realFails.length ? 1 : 0);
}
if (st.missed.length || st.realFails.length) { process.stderr.write(`wiki: citation gate self-test failed: missed ${st.missed.join(', ')}; real ${st.realFails.join('; ')}\n`); process.exit(1); }

for (const p of PAGES) ALL.push(subsystemPage(p));
ALL.push(overviewPage(), gettingStartedPage(), glossaryPage(), featuresIndexPage(), referenceIndexPage());
for (const f of D.features) ALL.push(featurePage(f));
for (const k of SURFACE_KINDS) ALL.push(refPage(k));
ALL.sort((a, b) => cmp(a.path, b.path));

// every source link must point at an existing file and a line inside it
const linkProblems = [];
function walkLinks(x, where) {
  if (!x) return;
  if (Array.isArray(x)) { for (const y of x) walkLinks(y, where); return; }
  if (typeof x !== 'object') return;
  if (x.href && x.href.src) { const l = fileLines(x.href.src); if (!l && !isDir(x.href.src)) linkProblems.push(`${where}: missing file ${x.href.src}`); else if (l && x.href.line && x.href.line > l.length) linkProblems.push(`${where}: ${x.href.src}:${x.href.line} is past the end (${l.length} lines)`); }
  for (const k of ['inl', 'items', 'rows', 'blocks']) if (x[k]) walkLinks(x[k], where);
  if (x.t === 'chain') for (const s of x.steps || []) if (s.file) { const l = fileLines(s.file); if (!l) linkProblems.push(`${where}: chain step file missing ${s.file}`); else if (s.line > l.length) linkProblems.push(`${where}: chain step ${s.file}:${s.line} past the end`); }
}
for (const pg of ALL) walkLinks(pg.blocks, pg.path);

if (ARTIFACT) {
  // --artifact: docs/wiki-artifact/ only (docs/wiki is left alone). Same pages and blocks, rendered in artifact mode.
  if (linkProblems.length) { for (const x of linkProblems.slice(0, 20)) process.stderr.write(`wiki: ${x}
`); process.exit(1); }
  ART = {};
  const CORE = new Set(['index.html', 'getting-started.html', 'glossary.html', 'features.html', 'reference.html']);
  const FEATURES_PER_BUNDLE = 50;
  const featPaths = ALL.filter(pg => pg.path.startsWith('feature/')).map(pg => pg.path); // ALL is sorted by path
  const featBundle = new Map(featPaths.map((p, i) => [p, 'feat-' + String(Math.floor(i / FEATURES_PER_BUNDLE) + 1).padStart(2, '0')]));
  const pages = ALL.map(pg => {
    const slug = artSlug(pg.path);
    const bundle = CORE.has(pg.path) ? 'core' : featBundle.get(pg.path) || (pg.path.startsWith('ref/') ? slug : 'sub-' + slug);
    const navKey = pg.path.startsWith('feature/') ? artSlug('features.html') : pg.path.startsWith('ref/') ? artSlug('reference.html') : slug;
    const crumbs = pg.crumbs ? `<div class="crumbs">${pg.crumbs.map(c => inlHTML(c, pg.path)).join(' / ')}</div>` : (pg.section && pg.section !== 'start' ? `<div class="crumbs">${esc((SECTIONS.find(s => s[0] === pg.section) || [, ''])[1])}</div>` : '');
    return { slug, title: pg.title, bundle, nav: navKey, html: `${crumbs}<h1 tabindex="-1">${esc(pg.title)}</h1>
${blocksHTML(pg.blocks, pg.path)}
` };
  });
  const seen = new Map(), bad = [];
  for (const p of pages) {
    if (!ART_SLUG_RE.test(p.slug)) bad.push(`slug "${p.slug}" is not letters, digits and single inner hyphens`);
    if (!/^[a-z0-9-]+$/.test(p.bundle)) bad.push(`bundle name "${p.bundle}"`);
    if (seen.has(p.slug)) bad.push(`slug "${p.slug}" is used by two pages`);
    seen.set(p.slug, p);
  }
  const home = artSlug('index.html');
  const nav = [];
  for (const [sk, st] of SECTIONS) {
    const items = [];
    if (sk === 'start') items.push([home, 'Overview', null], [artSlug('getting-started.html'), 'Getting started', null]);
    for (const p of PAGES.filter(x => x.section === sk)) items.push([artSlug(pagePath(p.slug)), p.title, null]);
    if (sk === 'ref') items.push([artSlug('features.html'), 'Features', D.features.length], [artSlug('reference.html'), 'Surfaces', SURFACE_KINDS.length], [artSlug('glossary.html'), 'Glossary', null]);
    for (const [s] of items) if (!seen.has(s)) bad.push(`nav item "${s}" has no page`);
    if (items.length) nav.push([st, items]);
  }
  // search: the static index with targets rewritten; a source symbol links to the page that holds it (its subtitle
  // names that page), with file:line kept as text
  const titleSlug = new Map();
  for (const p of PAGES) titleSlug.set(p.title, titleSlug.has(p.title) ? null : artSlug(pagePath(p.slug)));
  const search = searchIndex().map(([t, k, target, sub, rank]) => {
    if (target.startsWith('@')) {
      const [file, line] = target.slice(1).split('#L');
      const ps = sub ? titleSlug.get(sub) : null;
      return [t, k, ps ? '#' + ps : '', file + (line ? ':' + line : '') + (sub ? ' · ' + sub : ''), rank];
    }
    const [p, a] = target.split('#');
    const slug = artSlug(p);
    if (!seen.has(slug)) bad.push(`search target ${target} has no page`);
    return [t, k, '#' + slug + (a ? '--' + artAnchor(a) : ''), sub, rank];
  });
  if (bad.length) { for (const x of bad.slice(0, 20)) process.stderr.write(`wiki: artifact: ${x}
`); process.exit(1); }
  const footer = 'Generated by tools/featuremap/wiki.mjs --artifact from docs/featuremap/. Source paths are shown as text; open them in the repository. Regenerate with node tools/featuremap/run.mjs.';
  const r = writeArtifact(ART_OUT, { home, nav, pages, search, footer });
  process.stderr.write(`wiki: artifact: ${pages.length} pages in ${r.bundles} bundles, ${r.files} files, ${(r.bytes / 1048576).toFixed(1)} MB (largest ${r.largest[0]}, ${(r.largest[1] / 1048576).toFixed(2)} MB) in ${path.relative(ROOT, ART_OUT).split(path.sep).join('/') || ART_OUT}
`);
  process.exit(0);
}

// write (clean outputs first so removed pages do not linger)
const keep = new Set();
if (fs.existsSync(OUT)) for (const e of fs.readdirSync(OUT)) if (!keep.has(e)) fs.rmSync(path.join(OUT, e), { recursive: true, force: true });
const write = (rel, text) => { const p = path.join(OUT, rel); fs.mkdirSync(path.dirname(p), { recursive: true }); fs.writeFileSync(p, text); };
for (const pg of ALL) { write(pg.path, pageHTML(pg)); write(path.posix.join('md', pg.path.replace(/\.html$/, '.md')), pageMD(pg)); }
write('assets/wiki.css', CSS);
write('assets/wiki.js', JS);
const idx = searchIndex();
write('search.json', JSON.stringify(idx) + '\n');
write('assets/search-index.js', 'window.WIKI_INDEX=' + JSON.stringify(idx) + ';\n');
write('.gitignore', [
  '# Generated by tools/featuremap/wiki.mjs (node tools/featuremap/run.mjs). Do not edit.',
  '# The root *.html rule would hide the pages.',
  '!*.html',
  '# The Markdown mirror (about 11 MB) is regenerated with the site and stays out of git,',
  '# so the tracked wiki stays under 25 MB.',
  'md/',
  '',
].join('\n'));
let bytes = 0, files = 0, mdBytes = 0;
const walk = d => { for (const e of fs.readdirSync(d, { withFileTypes: true })) { const p = path.join(d, e.name); if (e.isDirectory()) walk(p); else { const b = fs.statSync(p).size; bytes += b; files++; if (p.startsWith(MD_OUT + path.sep)) mdBytes += b; } } };
walk(OUT);
const failed = [...GATE.values()].filter(g => g.fails.length).length;
process.stderr.write(`wiki: ${ALL.length} pages (${PAGES.length} subsystem, ${D.features.length} feature, ${SURFACE_KINDS.length} reference), ${files} files, ${(bytes / 1048576).toFixed(1)} MB (${((bytes - mdBytes) / 1048576).toFixed(1)} MB without the gitignored md/ mirror); prose ${PROSE.size} files, ${failed} failing the gate; ${linkProblems.length} bad source links\n`);
for (const x of linkProblems.slice(0, 20)) process.stderr.write(`wiki: ${x}\n`);
if (linkProblems.length) process.exit(1);
