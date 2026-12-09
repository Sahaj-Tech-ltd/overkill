#!/usr/bin/env node
// build.mjs: merge the raw extractor graphs into one graph, report how well
// the cross-language bridges join, find feature -> UI chains, and compute
// symbol coverage. Node built-ins only, no LLM, no clock: the same inputs
// always give byte-identical outputs.
//
//   node tools/featuremap/build.mjs [--root <repo>] [--features <file>] [--mapping <dir>]
//                                   [--out <dir>] [--graph] [--only <id,id,...>]
//
// Inputs:  docs/featuremap/raw/*.json (every file shaped {source,nodes,edges};
//          other files there, such as surfaces.json, are skipped)
//          tools/featuremap/features.json (curated catalog: feature claims and coarse seeds)
//          tools/featuremap/mapping/new-features.json (optional: whole new feature objects)
//          tools/featuremap/mapping/part-*.json (curated overlays, applied in filename order)
// Outputs: <out>/graph.json     merged graph (only when <out> is docs/featuremap, or with --graph)
//          <out>/bridges.json   join quality of rpc / cfg / event / ipc / preload / cli / http / slash
//          <out>/chains.json    per feature: up to 3 cheapest chains to a ui:* node per chain type, ui_status
//          <out>/coverage.json  per go/js symbol: owning features, "shared", or "??" (orphan)
//          <out>/members.json   per feature: the nodes it owns, by kind; orphans by package
//
// --out <dir>   write the outputs there (relative to the repo root), so several
//               checkers can build into docs/featuremap/_tmp/<label>/ at once.
// --graph       also write graph.json when --out is not docs/featuremap.
// --only <ids>  find chains only for these feature ids (comma separated);
//               chains.json then lists only them. Coverage still uses every feature.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const args = process.argv.slice(2);
const opt = (name, dflt) => { const i = args.indexOf(name); return i >= 0 && i + 1 < args.length ? args[i + 1] : dflt; };
const ROOT = path.resolve(opt('--root', path.join(HERE, '..', '..')));
const DEFAULT_OUT = path.resolve(ROOT, 'docs/featuremap');
const OUT = path.resolve(ROOT, opt('--out', 'docs/featuremap'));
const WRITE_GRAPH = OUT === DEFAULT_OUT || args.includes('--graph');
const RAW = path.resolve(ROOT, opt('--raw', 'docs/featuremap/raw'));
const FEATURES = path.resolve(ROOT, opt('--features', 'tools/featuremap/features.json'));
const MAPPING = path.resolve(ROOT, opt('--mapping', 'tools/featuremap/mapping'));
const ONLY = opt('--only', null);

// ---------------------------------------------------------------- helpers
const cmp = (a, b) => (a < b ? -1 : a > b ? 1 : 0); // code-unit order, never locale
const uniqSorted = arr => [...new Set(arr)].sort(cmp);
const log = (...a) => process.stderr.write(a.join(' ') + '\n');

// stable JSON: object keys sorted (except the leading keys given), arrays kept in order
function stable(v, lead = []) {
  if (v === null || typeof v !== 'object') return JSON.stringify(v);
  if (Array.isArray(v)) return '[' + v.map(x => stable(x, lead)).join(',') + ']';
  const keys = Object.keys(v).filter(k => v[k] !== undefined);
  const first = lead.filter(k => keys.includes(k));
  const rest = keys.filter(k => !lead.includes(k)).sort(cmp);
  return '{' + [...first, ...rest].map(k => JSON.stringify(k) + ':' + stable(v[k], lead)).join(',') + '}';
}
// pretty-ish: top-level object, one array element per line for the named arrays
function writeJSON(file, obj, lineArrays = [], lead = []) {
  const parts = [];
  const keys = Object.keys(obj).sort(cmp);
  for (const k of keys) {
    const v = obj[k];
    if (lineArrays.includes(k) && Array.isArray(v)) {
      parts.push(JSON.stringify(k) + ':[\n' + v.map(x => stable(x, lead)).join(',\n') + '\n]');
    } else if (lineArrays.includes(k) && v && typeof v === 'object') {
      const ks = Object.keys(v).sort(cmp);
      parts.push(JSON.stringify(k) + ':{\n' + ks.map(x => JSON.stringify(x) + ':' + stable(v[x], lead)).join(',\n') + '\n}');
    } else {
      parts.push(JSON.stringify(k) + ':' + stable(v, lead));
    }
  }
  const text = '{' + parts.join(',\n') + '}\n';
  fs.writeFileSync(file, text);
  return text.length;
}

const NODE_LEAD = ['id', 'kind', 'name', 'file', 'line', 'from', 'to'];
const MODULE = 'github.com/Sahaj-Tech-ltd/overkill';
// Which source's location/props win when one id comes from several sources:
// the defining side (Go registers rpc/cfg/cli/tool) first.
const SOURCE_PRIORITY = ['go', 'desktop', 'tui', 'web', 'ide', 'website'];
const srcRank = s => { const i = SOURCE_PRIORITY.indexOf(s); return i < 0 ? SOURCE_PRIORITY.length : i; };

// ---------------------------------------------------------------- 1. merge
const rawFiles = fs.readdirSync(RAW).filter(f => f.endsWith('.json')).sort(cmp);
const graphs = [];
const skipped = [];
for (const f of rawFiles) {
  const g = JSON.parse(fs.readFileSync(path.join(RAW, f), 'utf8'));
  if (!g || !Array.isArray(g.nodes) || !Array.isArray(g.edges) || typeof g.source !== 'string') { skipped.push(f); continue; }
  graphs.push({ file: f, g });
}
graphs.sort((a, b) => srcRank(a.g.source) - srcRank(b.g.source) || cmp(a.g.source, b.g.source) || cmp(a.file, b.file));

const merged = new Map(); // id -> node
const kindConflicts = [];
for (const { g } of graphs) {
  const src = g.source;
  for (const n of g.nodes) {
    let m = merged.get(n.id);
    if (!m) {
      m = { ...n, sources: [src] };
      merged.set(n.id, m);
      m._sites = [`${src}:${n.file}:${n.line}`];
      continue;
    }
    if (!m.sources.includes(src)) m.sources.push(src);
    m._sites.push(`${src}:${n.file}:${n.line}`);
    if (m.kind !== n.kind) kindConflicts.push({ id: n.id, kinds: uniqSorted([m.kind, n.kind]) });
    if (!m.file && n.file) { m.file = n.file; m.line = n.line; }
    for (const [k, v] of Object.entries(n)) {
      if (['id', 'kind', 'name', 'file', 'line'].includes(k)) continue;
      if (!(k in m)) { m[k] = v; continue; }
      if (Array.isArray(m[k]) && Array.isArray(v)) {
        const seen = new Map(); for (const x of [...m[k], ...v]) seen.set(stable(x), x);
        m[k] = [...seen.keys()].sort(cmp).map(s => seen.get(s));
      } else if (stable(m[k]) !== stable(v)) {
        // scalar conflict: keep the higher-priority source's value, keep the other per source
        m.by_source = m.by_source || {};
        m.by_source[src] = { ...(m.by_source[src] || {}), [k]: v };
      }
    }
  }
}
const nodeIds = [...merged.keys()].sort(cmp);
const nodes = nodeIds.map(id => {
  const m = merged.get(id);
  m.sources = m.sources.slice().sort(cmp);
  if (m.sources.length > 1) m.sites = uniqSorted(m._sites);
  delete m._sites;
  return m;
});
const edgeMap = new Map();
let danglingEdges = 0;
const droppedEdges = []; // an extractor pointed at a node no source declares (e.g. desktop slash -> slash:core:/x that Go lacks)
for (const { g } of graphs) for (const e of g.edges) {
  if (!merged.has(e.from) || !merged.has(e.to)) { danglingEdges++; droppedEdges.push({ ...e, source: g.source, missing: !merged.has(e.to) ? e.to : e.from }); continue; }
  const k = `${e.from}\u0000${e.to}\u0000${e.kind}\u0000${e.file}\u0000${String(e.line).padStart(8, '0')}`;
  if (!edgeMap.has(k)) edgeMap.set(k, { from: e.from, to: e.to, kind: e.kind, file: e.file, line: e.line });
}
// Derived join edges (build.mjs, not an extractor): a frontend HTTP call
// http:<METHOD> <path> matches a Go route registered without a method
// (http:ANY <path>) on exactly the same path. Prefix/subtree routes are not
// matched, because desktop-local servers (remote.cjs) serve similar paths.
// A route a frontend local server registers itself (remote.cjs `p === '/api/sessions' &&
// method === 'GET'`) is served there, so it is not joined to a Go route of the same path.
let derivedEdges = 0;
const jsServed = new Set();
for (const { g } of graphs) if (g.source !== 'go') for (const e of g.edges) if (e.kind === 'registers' && e.from.startsWith('http:')) jsServed.add(e.from);
for (const id of nodeIds) {
  const m = /^http:([A-Z]+) (.*)$/.exec(id); if (!m || m[1] === 'ANY') continue;
  const any = `http:ANY ${m[2]}`;
  const n = merged.get(id), a = merged.get(any);
  if (!a || !a.sources.includes('go') || n.sources.includes('go') || jsServed.has(id)) continue;
  const k = [id, any, 'matches', '', '0'.padStart(8, '0')].join('\u0000');
  if (!edgeMap.has(k)) { edgeMap.set(k, { from: id, to: any, kind: 'matches', file: '', line: 0 }); derivedEdges++; }
}
const edges = [...edgeMap.keys()].sort(cmp).map(k => edgeMap.get(k));
// the padded line in the key makes (from,to,kind,file,line) order numeric on line
const countBy = (arr, f) => { const o = {}; for (const x of arr) { const k = f(x); o[k] = (o[k] || 0) + 1; } return Object.fromEntries(Object.keys(o).sort(cmp).map(k => [k, o[k]])); };
const graphStats = {
  nodes: nodes.length, edges: edges.length, dangling_edges_dropped: danglingEdges, derived_matches_edges: derivedEdges,
  nodes_by_kind: countBy(nodes, n => n.kind), edges_by_kind: countBy(edges, e => e.kind),
  nodes_by_source_count: countBy(nodes, n => String(n.sources.length)),
  kind_conflicts: kindConflicts.length,
};
fs.mkdirSync(OUT, { recursive: true });
if (WRITE_GRAPH) {
  writeJSON(path.join(OUT, 'graph.json'), {
    source: 'merged', inputs: graphs.map(x => ({ file: `raw/${x.file}`, source: x.g.source, nodes: x.g.nodes.length, edges: x.g.edges.length })),
    skipped_inputs: skipped.map(f => `raw/${f}`), stats: graphStats, nodes, edges,
  }, ['nodes', 'edges'], NODE_LEAD);
  log(`build: graph.json nodes=${nodes.length} edges=${edges.length} bytes=${fs.statSync(path.join(OUT, 'graph.json')).size}`);
} else log(`build: graph nodes=${nodes.length} edges=${edges.length} (graph.json not written to ${OUT}; pass --graph)`);

// ---------------------------------------------------------------- index
const N = nodes.length;
const idx = new Map(nodeIds.map((id, i) => [id, i]));
const KINDS = uniqSorted(edges.map(e => e.kind));
const kindCode = new Map(KINDS.map((k, i) => [k, i]));
const out = Array.from({ length: N }, () => []);
const inn = Array.from({ length: N }, () => []);
edges.forEach((e, ei) => { const f = idx.get(e.from), t = idx.get(e.to); out[f].push(ei); inn[t].push(ei); });
const EF = new Int32Array(edges.length), ET = new Int32Array(edges.length), EK = new Int32Array(edges.length);
edges.forEach((e, i) => { EF[i] = idx.get(e.from); ET[i] = idx.get(e.to); EK[i] = kindCode.get(e.kind); });
// neighbour lists are in edge order = (from,to,kind,file,line): out[] sorted by (to,kind,...);
// in[] needs sorting by (from,kind,...)
for (const l of inn) l.sort((a, b) => EF[a] - EF[b] || a - b);
const K = k => (kindCode.has(k) ? kindCode.get(k) : -1);
const kindSet = ks => new Set(ks.map(K).filter(x => x >= 0));
const isUnresolved = i => nodeIds[i].startsWith('js:?');
const nk = i => nodes[i].kind;
const isUI = i => nodes[i].kind === 'ui';
const GO_SYM = new Set(['func', 'method', 'type', 'field', 'var', 'const']);

// Dispatchers: the Go extractor links each rpc/slash to both the function
// holding the switch (handleRPC) and the case's handler. A node D is a
// dispatcher when some bridge node registers both D and E while D uses E.
// Chain walks and coverage skip `registers` edges into dispatchers and never
// step onto a dispatcher while walking callers; otherwise every rpc would
// "reach" everything handleRPC touches.
const usesPair = new Set();
edges.forEach((e, i) => { if (e.kind === 'uses') usesPair.add(EF[i] * N + ET[i]); });
const dispatcher = new Uint8Array(N);
for (let b = 0; b < N; b++) {
  if (!['rpc', 'slash', 'http', 'cli', 'tool'].includes(nk(b))) continue;
  const regs = out[b].filter(ei => EK[ei] === K('registers')).map(ei => ET[ei]);
  for (const d of regs) for (const e of regs) if (d !== e && usesPair.has(d * N + e)) dispatcher[d] = 1;
}
const dispatcherIds = nodeIds.filter((_, i) => dispatcher[i]);
const skipEdge = ei => EK[ei] === K('registers') && dispatcher[ET[ei]] === 1;

// package / grouping key of a node
function pkgOf(id) {
  if (id.startsWith('gopkg:')) return id.slice(6);
  if (id.startsWith('go:')) {
    const s = id.slice(3); const sl = s.lastIndexOf('/'); const dot = s.indexOf('.', sl < 0 ? 0 : sl);
    return dot >= 0 ? s.slice(0, dot) : s;
  }
  if (id.startsWith('js:')) { const h = id.indexOf('#'); return h >= 0 ? id.slice(3, h) : id.slice(3); }
  return '';
}
const relPkg = p => (p === MODULE ? '.' : p.startsWith(MODULE + '/') ? p.slice(MODULE.length + 1) : p);

const has = (i, dirList, kind, pred = () => true) => {
  const kc = K(kind); if (kc < 0) return false;
  for (const ei of (dirList === 'out' ? out[i] : inn[i])) if (EK[ei] === kc && pred(dirList === 'out' ? ET[ei] : EF[ei], ei)) return true;
  return false;
};
const neighbours = (i, dirList, kinds) => {
  const r = []; const ks = kindSet(kinds);
  for (const ei of (dirList === 'out' ? out[i] : inn[i])) if (ks.has(EK[ei])) r.push({ n: dirList === 'out' ? ET[ei] : EF[ei], ei });
  return r;
};
const surfaceOf = id => {
  if (id.startsWith('js:desktop/') || id.startsWith('ui:desktop')) return 'desktop';
  if (id.startsWith('js:tui/') || id.startsWith('ui:tui')) return 'tui';
  if (id.startsWith('js:internal/web/static/')) return 'web';
  if (id.startsWith('js:ide/')) return 'ide';
  if (id.startsWith('go:') || id.startsWith('gopkg:')) return 'go';
  if (id.startsWith('ui:')) return id.slice(3, id.indexOf('#'));
  return '';
};
const isFront = id => id.startsWith('js:desktop/') || id.startsWith('js:tui/') || id.startsWith('js:internal/web/static/') || id.startsWith('js:ide/');
const isFrontOrSlash = id => isFront(id) || id.startsWith('slash:desktop:') || id.startsWith('slash:tui:');
const loc = i => `${nodes[i].file}:${nodes[i].line}`;
const eloc = ei => `${edges[ei].file}:${edges[ei].line}`;

// ---------------------------------------------------------------- 2. bridges
function refList(list) { return uniqSorted(list); }
function bridgeRPC() {
  const calledFront = [], backendOnly = [], goClientOnly = [], joined = [];
  for (let i = 0; i < N; i++) {
    if (nk(i) !== 'rpc') continue;
    const id = nodeIds[i];
    const reg = neighbours(i, 'out', ['registers']).filter(x => nodeIds[x.n].startsWith('go:'));
    const callers = neighbours(i, 'in', ['invokes']);
    const front = callers.filter(x => isFront(nodeIds[x.n]));
    const goc = callers.filter(x => nodeIds[x.n].startsWith('go:'));
    const entry = {
      id, pkgs: nodes[i].pkgs || [],
      handlers: refList(reg.map(x => nodeIds[x.n])).slice(0, 4),
      frontend_callers: refList(front.map(x => `${nodeIds[x.n]} @ ${eloc(x.ei)}`)),
      go_callers: refList(goc.map(x => `${nodeIds[x.n]} @ ${eloc(x.ei)}`)).slice(0, 6),
    };
    if (!reg.length && front.length) calledFront.push(entry);
    else if (reg.length && !front.length && goc.length) goClientOnly.push(entry);
    else if (reg.length && !front.length) backendOnly.push(entry);
    else if (reg.length && front.length) joined.push(id);
  }
  return {
    summary: { joined: joined.length, frontend_calls_without_go_handler: calledFront.length, go_handlers_called_only_by_go: goClientOnly.length, go_handlers_without_any_caller: backendOnly.length },
    frontend_calls_without_go_handler: calledFront,
    go_handlers_called_only_by_go: goClientOnly.map(e => ({ id: e.id, pkgs: e.pkgs, go_callers: e.go_callers })),
    go_handlers_without_any_caller: backendOnly.map(e => ({ id: e.id, pkgs: e.pkgs, handlers: e.handlers })),
    joined,
  };
}
function bridgeCfg() {
  const goCfgKeys = nodes.filter(n => n.kind === 'cfg' && n.sources.includes('go')).map(n => n.id.slice(4)).sort(cmp);
  const writtenNotRead = [], goNotWritten = [], dynamic = [];
  let joined = 0;
  for (let i = 0; i < N; i++) {
    const id = nodeIds[i];
    if (id.startsWith('js:?unresolved#cfg:')) {
      for (const x of neighbours(i, 'in', ['writes_cfg'])) dynamic.push(`${nodeIds[x.n]} writes ${id.slice('js:?unresolved#cfg:'.length)} @ ${eloc(x.ei)}`);
      continue;
    }
    if (nk(i) !== 'cfg') continue;
    const reads = neighbours(i, 'out', ['reads_cfg']);
    const writers = neighbours(i, 'in', ['writes_cfg']).filter(x => isFront(nodeIds[x.n]));
    const desk = writers.filter(x => nodeIds[x.n].startsWith('js:desktop/'));
    const tui = writers.filter(x => nodeIds[x.n].startsWith('js:tui/'));
    if (writers.length && !reads.length) {
      // likely spelling the backend maps by hand (config.update accepts aliases such as
      // compaction.soft_trigger for soft_trigger_percent): Go keys in the same section whose
      // leaf starts with this leaf, or Go keys ending in this whole key
      const key = id.slice(4), dot = key.lastIndexOf('.'), sec = dot >= 0 ? key.slice(0, dot) : '', leaf = key.slice(dot + 1);
      const near = goCfgKeys.filter(g => g !== key && ((g.lastIndexOf('.') >= 0 ? g.slice(0, g.lastIndexOf('.')) : '') === sec && g.slice(g.lastIndexOf('.') + 1).startsWith(leaf) || g.endsWith('.' + key)));
      writtenNotRead.push({ id, writers: refList(writers.map(x => `${nodeIds[x.n]} @ ${eloc(x.ei)}`)), go_near_match: near.length ? near.map(g => `cfg:${g}`) : undefined });
    }
    if (reads.length) {
      if (writers.length) joined++;
      const isLeaf = !has(i, 'out', 'contains');
      if (!desk.length && isLeaf) goNotWritten.push({ id, field: nodeIds[reads[0].n].replace('go:' + MODULE + '/', ''), tui_writes: tui.length > 0 });
    }
  }
  return {
    summary: { joined, frontend_writes_without_go_field: writtenNotRead.length, go_leaf_keys_not_written_by_desktop: goNotWritten.length, go_leaf_keys_written_by_neither_frontend: goNotWritten.filter(x => !x.tui_writes).length, dynamic_frontend_writes: dynamic.length },
    frontend_writes_without_go_field: writtenNotRead,
    dynamic_frontend_writes: uniqSorted(dynamic),
    go_leaf_keys_not_written_by_desktop: goNotWritten,
  };
}
function bridgeEvents() {
  const emittedNotListened = [], listenedNotEmitted = [];
  let joined = 0;
  for (let i = 0; i < N; i++) {
    if (nk(i) !== 'event') continue;
    const em = neighbours(i, 'in', ['emits']);
    const li = neighbours(i, 'in', ['listens']);
    const sides = xs => uniqSorted(xs.map(x => surfaceOf(nodeIds[x.n]) || nk(x.n)));
    const e = { id: nodeIds[i], emitted_by: sides(em), listened_by: sides(li), first_emit: em.length ? eloc(em[0].ei) : undefined, first_listen: li.length ? eloc(li[0].ei) : undefined };
    if (em.length && !li.length) emittedNotListened.push(e);
    else if (li.length && !em.length) listenedNotEmitted.push(e);
    else if (em.length && li.length) joined++;
  }
  return {
    summary: { joined, emitted_never_listened: emittedNotListened.length, listened_never_emitted: listenedNotEmitted.length },
    note: 'One event: namespace holds Overkill stream/SSE events, Go enum events, Electron/Node emitter events and third-party protocol events (Slack, Matrix, Claude Code stream-json); identical names merge.',
    emitted_never_listened: emittedNotListened, listened_never_emitted: listenedNotEmitted,
  };
}
function bridgeIPC() {
  const regNotInv = [], invNotReg = [], push = [];
  let joined = 0;
  for (let i = 0; i < N; i++) {
    if (nk(i) !== 'ipc') continue;
    const id = nodeIds[i];
    const handlers = neighbours(i, 'out', ['handles']);
    const registered = handlers.length > 0 || nodes[i].registered === true;
    const inv = neighbours(i, 'in', ['invokes']);
    const emits = neighbours(i, 'in', ['emits']);
    const listens = neighbours(i, 'in', ['listens']);
    if (emits.length || (listens.length && !inv.length)) {
      push.push({ id, emitted_by: refList(emits.map(x => nodeIds[x.n])).slice(0, 6), listened_by: refList(listens.map(x => nodeIds[x.n])).slice(0, 6), ok: emits.length > 0 && listens.length > 0 });
      continue;
    }
    if (registered && !inv.length) regNotInv.push({ id, handlers: refList(handlers.map(x => nodeIds[x.n])) });
    else if (!registered && inv.length) invNotReg.push({ id, invoked_by: refList(inv.map(x => `${nodeIds[x.n]} @ ${eloc(x.ei)}`)) });
    else if (registered && inv.length) joined++;
  }
  const preloadNoCaller = [];
  for (let i = 0; i < N; i++) {
    if (nk(i) !== 'preload') continue;
    const callers = neighbours(i, 'in', ['invokes']).filter(x => isFront(nodeIds[x.n]));
    if (!callers.length) preloadNoCaller.push({ id: nodeIds[i], at: loc(i), forwards_to: refList(neighbours(i, 'out', ['invokes', 'listens']).map(x => nodeIds[x.n])) });
  }
  return {
    summary: { joined, registered_never_invoked: regNotInv.length, invoked_never_registered: invNotReg.length, push_channels: push.length, push_channels_broken: push.filter(p => !p.ok).length, preload_apis_without_renderer_caller: preloadNoCaller.length },
    registered_never_invoked: regNotInv, invoked_never_registered: invNotReg, push_channels: push,
    preload_apis_without_renderer_caller: preloadNoCaller,
  };
}
// cli / http / slash: frontend invokes vs Go registration
function bridgeSimple(kind, frontendIsCaller = true) {
  const dangling = [], backendOnly = []; let joined = 0;
  for (let i = 0; i < N; i++) {
    if (nk(i) !== kind) continue;
    const id = nodeIds[i];
    // an http call joined to a Go route through a derived `matches` edge counts as registered there
    const viaMatch = neighbours(i, 'out', ['matches']).flatMap(x => neighbours(x.n, 'out', ['registers']));
    const goReg = [...neighbours(i, 'out', ['registers']), ...viaMatch].filter(x => nodeIds[x.n].startsWith('go:'));
    const jsReg = neighbours(i, 'out', ['registers']).filter(x => isFront(nodeIds[x.n]));
    const front = [...neighbours(i, 'in', ['invokes', 'launches']), ...neighbours(i, 'in', ['matches']).flatMap(x => neighbours(x.n, 'in', ['invokes']))].filter(x => isFrontOrSlash(nodeIds[x.n]));
    if (front.length && !goReg.length && !jsReg.length) dangling.push({ id, invoked_by: refList(front.map(x => `${nodeIds[x.n]} @ ${eloc(x.ei)}`)) });
    else if (goReg.length && !front.length) backendOnly.push(id);
    else if (front.length) joined++;
  }
  return { summary: { joined, frontend_invokes_without_registration: dangling.length, registered_without_frontend_caller: backendOnly.length }, frontend_invokes_without_registration: dangling, registered_without_frontend_caller: backendOnly };
}
const bridges = {
  about: 'Join quality between the Go graph and the desktop/TUI graphs, computed from graph.json. Lists are sorted by id.',
  rpc: bridgeRPC(), cfg: bridgeCfg(), events: bridgeEvents(), ipc: bridgeIPC(),
  cli: bridgeSimple('cli'), http: bridgeSimple('http'), slash: bridgeSimple('slash'),
  kind_conflicts: kindConflicts.sort((a, b) => cmp(a.id, b.id)),
  edges_to_undeclared_nodes: {
    note: 'Edges dropped from graph.json because no source declares one endpoint. Desktop chat slash entries forward to slash:core:/<word>; a missing target means the Go agent has no such slash command.',
    edges: droppedEdges.sort((a, b) => cmp(a.missing, b.missing) || cmp(a.from, b.from) || cmp(a.file, b.file) || a.line - b.line),
    missing_targets: uniqSorted(droppedEdges.map(e => e.missing)),
  },
  dispatchers: { note: 'Nodes that hold a method switch: some bridge node registers both this node and a handler it calls. Chains and coverage skip registers edges into them.', ids: dispatcherIds },
};
bridges.summary = Object.fromEntries(['rpc', 'cfg', 'events', 'ipc', 'cli', 'http', 'slash'].map(k => [k, bridges[k].summary]));
writeJSON(path.join(OUT, 'bridges.json'), bridges, []);
log('build: bridges.json', JSON.stringify(bridges.summary));

// ---------------------------------------------------------------- 3. features: catalog + curated overlays
// features.json is the catalog. tools/featuremap/mapping/ holds the curated
// part of this round: new-features.json (whole new feature objects) and
// part-*.json (per-feature overlays), applied in that order, parts in filename
// order. A file that does not parse, or an entry that is malformed or names an
// unknown id, is skipped and listed under summary.input_errors in chains.json;
// it never stops the build.
const inputErrors = [];   // {file, id?, error}: the file, entry or field was skipped
const inputWarnings = []; // {file, id?, warning}: applied, but worth a look
const relFile = f => path.relative(ROOT, f).split(path.sep).join('/');
const cleanMsg = m => String(m).split(ROOT).join('<repo>').split(ROOT.split(path.sep).join('/')).join('<repo>');
const isStrList = v => Array.isArray(v) && v.every(x => typeof x === 'string');
function readJSONInput(file) {
  try { return { ok: true, v: JSON.parse(fs.readFileSync(file, 'utf8')) }; }
  catch (e) { inputErrors.push({ file: relFile(file), error: `cannot read or parse: ${cleanMsg(e.message)}` }); return { ok: false }; }
}
// accepted shapes: [entry...], {features:[entry...]}, {entries:[entry...]}, {<id>: {...entry}}
function entriesOf(doc, file) {
  if (Array.isArray(doc)) return doc;
  if (doc && typeof doc === 'object') {
    if (Array.isArray(doc.features)) return doc.features;
    if (Array.isArray(doc.entries)) return doc.entries;
    const ks = Object.keys(doc).sort(cmp);
    if (ks.length && ks.every(k => doc[k] && typeof doc[k] === 'object' && !Array.isArray(doc[k]))) return ks.map(k => ({ ...doc[k], id: doc[k].id ?? k }));
  }
  inputErrors.push({ file, error: 'expected [entry, ...], {"features": [...]}, {"entries": [...]} or {"<id>": {...}}' });
  return [];
}
const CATALOG = relFile(FEATURES);
const OVERLAY_FIELDS = ['seeds', 'ui_expected', 'implementation', 'claim_check', 'claim_note', 'evidence', 'history'];
const LIST_FIELDS = new Set(['seeds', 'ui_expected']);
const NEW_REQUIRED = ['name', 'category', 'claim', 'sources', 'tier'];
const featuresDoc = JSON.parse(fs.readFileSync(FEATURES, 'utf8'));
const featById = new Map();
for (const f of featuresDoc.features || []) {
  // catalog ui seeds are curated evidence: they become ui_expected
  const seeds = isStrList(f.seeds) ? f.seeds : [];
  featById.set(f.id, { ...f, seeds: seeds.filter(s => !s.startsWith('ui:')), ui_expected: uniqSorted([...(isStrList(f.ui_expected) ? f.ui_expected : []), ...seeds.filter(s => s.startsWith('ui:'))]), _seedsFrom: CATALOG, _overlays: [], _new: false });
}
const mappingFiles = fs.existsSync(MAPPING) && fs.statSync(MAPPING).isDirectory() ? fs.readdirSync(MAPPING).sort(cmp) : [];
const partFiles = mappingFiles.filter(f => /^part-.*\.json$/.test(f));
let newFeatureCount = 0, overlayCount = 0;
// list fields must be lists of strings; anything else is skipped with an error
function checkedFields(e, file, keys) {
  const r = {};
  for (const k of keys) {
    if (!(k in e) || e[k] === undefined) continue;
    if (LIST_FIELDS.has(k) && !isStrList(e[k])) { inputErrors.push({ file, id: e.id, error: `${k} must be a list of strings; field skipped` }); continue; }
    r[k] = e[k];
  }
  return r;
}
if (mappingFiles.includes('new-features.json')) {
  const file = relFile(path.join(MAPPING, 'new-features.json'));
  const doc = readJSONInput(path.join(MAPPING, 'new-features.json'));
  if (doc.ok) for (const e of entriesOf(doc.v, file)) {
    if (!e || typeof e !== 'object' || Array.isArray(e) || typeof e.id !== 'string' || !e.id) { inputErrors.push({ file, error: `entry without a string id skipped: ${stable(e).slice(0, 120)}` }); continue; }
    if (featById.has(e.id)) { inputErrors.push({ file, id: e.id, error: 'id already exists (catalog or an earlier entry); overlay it from a part-*.json file instead' }); continue; }
    const missingKeys = NEW_REQUIRED.filter(k => e[k] === undefined);
    if (missingKeys.length) inputWarnings.push({ file, id: e.id, warning: `new feature lacks ${missingKeys.join(', ')}` });
    const f = { ...e, seeds: [], ui_expected: [], _seedsFrom: file, _overlays: [file], _new: true };
    Object.assign(f, checkedFields(e, file, ['seeds', 'ui_expected']));
    featById.set(e.id, f); newFeatureCount++;
  }
}
for (const pf of partFiles) {
  const file = relFile(path.join(MAPPING, pf));
  const doc = readJSONInput(path.join(MAPPING, pf));
  if (!doc.ok) continue;
  for (const e of entriesOf(doc.v, file)) {
    if (!e || typeof e !== 'object' || Array.isArray(e) || typeof e.id !== 'string' || !e.id) { inputErrors.push({ file, error: `entry without a string id skipped: ${stable(e).slice(0, 120)}` }); continue; }
    const f = featById.get(e.id);
    if (!f) { inputErrors.push({ file, id: e.id, error: 'unknown feature id; entry skipped (add it to mapping/new-features.json first)' }); continue; }
    const extra = Object.keys(e).filter(k => k !== 'id' && !OVERLAY_FIELDS.includes(k)).sort(cmp);
    if (extra.length) inputWarnings.push({ file, id: e.id, warning: `fields ignored (not overlay fields): ${extra.join(', ')}` });
    const fields = checkedFields(e, file, OVERLAY_FIELDS);
    const earlier = f._overlays.filter(x => x !== file && !(f._new && x === f._overlays[0]));
    if (earlier.length && Object.keys(fields).length) inputWarnings.push({ file, id: e.id, warning: `also overlaid by ${earlier.join(', ')}; the later file wins for the fields it sets (${Object.keys(fields).sort(cmp).join(', ')})` });
    Object.assign(f, fields);
    if ('seeds' in fields) f._seedsFrom = file;
    if (!f._overlays.includes(file)) f._overlays.push(file);
    overlayCount++;
  }
}
const features = [...featById.values()].sort((a, b) => cmp(a.id, b.id));
for (const f of features) {
  // ui:* seeds are evidence, not start nodes: move them to ui_expected
  const uiS = f.seeds.filter(s => s.startsWith('ui:'));
  if (uiS.length) inputWarnings.push({ file: f._seedsFrom, id: f.id, warning: `ui seeds moved to ui_expected: ${uiS.join(', ')}` });
  f.seeds = uniqSorted(f.seeds.filter(s => !s.startsWith('ui:')));
  f.ui_expected = uniqSorted([...f.ui_expected, ...uiS]);
}
let onlySet = null;
if (ONLY !== null) {
  const ids = uniqSorted(ONLY.split(',').map(s => s.trim()).filter(Boolean));
  for (const id of ids) if (!featById.has(id)) inputErrors.push({ file: '--only', id, error: 'unknown feature id' });
  onlySet = new Set(ids.filter(id => featById.has(id)));
}
const errKey = e => [e.file, e.id || '', e.error || e.warning || ''];
const byErr = (a, b) => { const x = errKey(a), y = errKey(b); return cmp(x[0], y[0]) || cmp(x[1], y[1]) || cmp(x[2], y[2]); };
inputErrors.sort(byErr); inputWarnings.sort(byErr);
for (const e of inputErrors) log(`build: input error: ${e.file}${e.id ? ` [${e.id}]` : ''}: ${e.error}`);

// ---------------------------------------------------------------- 4. chains
const byName = new Map(); // name-after-prefix -> ids, for did_you_mean on missing seeds
for (const id of nodeIds) {
  const c = id.indexOf(':'); if (c < 0) continue;
  const tail = id.slice(c + 1).replace(/^(desktop|tui|gateway|core):/, '');
  if (!byName.has(tail)) byName.set(tail, []); byName.get(tail).push(id);
}
const didYouMean = s => { const c = s.indexOf(':'); const tail = s.slice(c + 1).replace(/^(desktop|tui|gateway|core):/, ''); return { id: s, did_you_mean: (byName.get(tail) || []).slice(0, 5) }; };
// expand a seed into start nodes: gopkg -> every declaration it contains (and their fields/methods)
function expandSeed(i) {
  if (nk(i) !== 'gopkg') return [i];
  const outSet = new Set();
  const stack = [i];
  const p = nodeIds[i].slice(6);
  while (stack.length) {
    const x = stack.pop();
    for (const y of neighbours(x, 'out', ['contains'])) {
      const yid = nodeIds[y.n];
      if (!yid.startsWith('go:') || pkgOf(yid) !== p || outSet.has(y.n)) continue;
      outSet.add(y.n); stack.push(y.n);
    }
  }
  return [...outSet].sort((a, b) => a - b);
}

const ENTRY_REV = kindSet(['uses', 'dispatch', 'registers', 'handles', 'invokes', 'binds', 'matches']);
// a caller step P -k-> X is allowed when k is a caller kind, the edge is not a
// registers edge into a dispatcher, and P itself is not a dispatcher
const revOK = ei => ENTRY_REV.has(EK[ei]) && !skipEdge(ei) && dispatcher[EF[ei]] === 0;
const KC = { uses: K('uses'), registers: K('registers'), dispatch: K('dispatch'), reads_cfg: K('reads_cfg'), writes_cfg: K('writes_cfg'), emits: K('emits'), listens: K('listens'), renders: K('renders'), invokes: K('invokes'), handles: K('handles'), binds: K('binds') };
const MAX_DEPTH = 24;

// Weights. Entering node X costs COST_UNIT * (1 + log2(1 + deg(X))), rounded to
// an integer so that path sums are exact. deg counts X's edges of every kind
// except contains and implements (implements mirrors dispatch). A chain through
// a busy node (a big handler, a root component) therefore costs more than one
// through specific code.
const COST_UNIT = 1000;
const WEIGHT_KINDS = kindSet(KINDS.filter(k => k !== 'contains' && k !== 'implements'));
const degree = new Int32Array(N);
edges.forEach((e, i) => { if (WEIGHT_KINDS.has(EK[i])) { degree[EF[i]]++; degree[ET[i]]++; } });
const cost = new Int32Array(N);
for (let i = 0; i < N; i++) cost[i] = COST_UNIT + Math.round(COST_UNIT * Math.log2(1 + degree[i]));

// Hubs: code nodes that are not semantic steps (DOM/query helpers, loggers,
// error helpers, mutex and state fields, shared types). Rule: a go/js symbol
// whose number of distinct `uses` callers is at or above the HUB_PERCENTILE
// value of that number over all go/js symbols with at least one caller (and at
// least HUB_MIN). Exempt: abstract interface methods (dispatch points such as
// tools.Tool.Execute) and entry points (registered by an rpc/slash/http/cli/
// tool/ipc/event node, an ipc handler, or bound to a UI element). Searches never
// expand through a hub unless it is a start node; a hub can still be entered.
const HUB_PERCENTILE = 0.98, HUB_MIN = 8;
const isCode = i => (nodeIds[i].startsWith('go:') && GO_SYM.has(nk(i))) || (nodeIds[i].startsWith('js:') && !isUnresolved(i));
const fanIn = new Int32Array(N);
for (let i = 0; i < N; i++) { let last = -1; for (const ei of inn[i]) if (EK[ei] === KC.uses && EF[ei] !== last) { fanIn[i]++; last = EF[ei]; } }
const BRIDGE_KINDS = new Set(['rpc', 'slash', 'http', 'cli', 'tool', 'ipc', 'event']);
const isEntryPoint = i => inn[i].some(ei => (EK[ei] === KC.registers && BRIDGE_KINDS.has(nk(EF[ei]))) || EK[ei] === KC.handles || EK[ei] === KC.binds);
const fanVals = []; for (let i = 0; i < N; i++) if (isCode(i) && fanIn[i] > 0) fanVals.push(fanIn[i]);
fanVals.sort((a, b) => a - b);
const hubThreshold = fanVals.length ? Math.max(HUB_MIN, fanVals[Math.ceil(HUB_PERCENTILE * fanVals.length) - 1]) : Infinity;
const hub = new Uint8Array(N);
for (let i = 0; i < N; i++) if (isCode(i) && fanIn[i] >= hubThreshold && nodes[i].abstract !== true && !isEntryPoint(i)) hub[i] = 1;
const hubIds = nodeIds.filter((_, i) => hub[i]);

// Chat dispatch: an abstract interface method that dispatches to the handler
// some tool:<name> registers (tools.Tool.Execute). A chain through one exists
// only because the model calls the tool during a chat turn.
const chatDispatch = new Set();
for (let i = 0; i < N; i++) if (nk(i) === 'tool') for (const ei of out[i]) if (EK[ei] === KC.registers) {
  for (const ej of inn[ET[ei]]) if (EK[ej] === KC.dispatch && nodes[EF[ej]].abstract === true) chatDispatch.add(EF[ej]);
}
const chatDispatchIds = [...chatDispatch].sort((a, b) => a - b).map(i => nodeIds[i]);

// Deterministic Dijkstra over integer states (node*16 + sub). The heap key is
// dist*SHIFT + state, so states settle in (cost, node id, sub) order; a state
// keeps the first parent that reached it at its final cost, which is the one
// with the smallest state. UI nodes end a chain and are not expanded; hubs are
// not expanded unless they are start nodes; depth is capped at MAX_DEPTH hops.
const SHIFT = 2 ** Math.ceil(Math.log2(N * 16 + 1));
function heapPush(h, x) { h.push(x); let k = h.length - 1; while (k > 0) { const p = (k - 1) >> 1; if (h[p] <= x) break; h[k] = h[p]; k = p; } h[k] = x; }
function heapPop(h) {
  const top = h[0], last = h.pop();
  if (h.length) { let k = 0; const n = h.length; for (;;) { let c = 2 * k + 1; if (c >= n) break; if (c + 1 < n && h[c + 1] < h[c]) c++; if (h[c] >= last) break; h[k] = h[c]; k = c; } h[k] = last; }
  return top;
}
function search(starts, expand, maxDepth = MAX_DEPTH) {
  const dist = new Map(), parent = new Map(), depth = new Map(), done = new Set(), order = [], heap = [];
  const startNodes = new Set();
  for (const s of [...new Set(starts)].sort((a, b) => a - b)) { dist.set(s, 0); parent.set(s, null); depth.set(s, 0); heapPush(heap, s); startNodes.add(s >> 4); }
  while (heap.length) {
    const key = heapPop(heap), s = key % SHIFT, d = (key - s) / SHIFT;
    if (done.has(s) || d !== dist.get(s)) continue;
    done.add(s); order.push(s);
    const i = s >> 4, h = depth.get(s);
    if ((h > 0 && isUI(i)) || h >= maxDepth || (hub[i] && !startNodes.has(i))) continue;
    for (const [t, ei, dir] of expand(s)) {
      const j = t >> 4; if (isUnresolved(j)) continue;
      const nd = d + cost[j], od = dist.get(t);
      if (od !== undefined && od <= nd) continue;
      dist.set(t, nd); parent.set(t, [s, ei, dir]); depth.set(t, h + 1); heapPush(heap, nd * SHIFT + t);
    }
  }
  return { dist, parent, depth, order };
}
function pathTo(res, s) {
  const steps = [];
  let cur = s;
  while (cur !== undefined && cur !== null) { steps.push(cur); const p = res.parent.get(cur); if (!p) break; cur = p[0]; }
  return steps; // target -> start
}
// render a chain oriented seed -> ui; per hop, the edge and whether it points seed->ui ('->') or ui->seed ('<-')
function renderChain(res, target) {
  const st = pathTo(res, target).reverse();
  const chain = [];
  for (let k = 0; k < st.length; k++) {
    const i = st[k] >> 4;
    const step = { id: nodeIds[i], kind: nodes[i].kind, file: nodes[i].file, line: nodes[i].line, edge_kind_to_next: null };
    if (k + 1 < st.length) {
      const p = res.parent.get(st[k + 1]); // [st[k], ei, dir]
      const e = edges[p[1]];
      step.edge_kind_to_next = e.kind; step.dir = p[2]; step.edge_at = `${e.file}:${e.line}`;
    }
    chain.push(step);
  }
  return chain;
}
const chainText = ch => ch.map(s => s.id + (s.edge_kind_to_next ? (s.dir === '->' ? ` -${s.edge_kind_to_next}-> ` : ` <-${s.edge_kind_to_next}- `) : '')).join('');

const KIND_RANK = { ui: 9, preload: 8, ipc: 7, jsfunc: 6, slash: 5, cli: 5, http: 5, rpc: 5, tool: 5, event: 4, cfg: 4, func: 1, method: 1, type: 1, field: 1, var: 1, const: 1, gopkg: 0, claim: 0 };
// Specificity (filled in after every feature's walks ran, see "4b. specificity"):
// walkReach[n] = number of features whose entry walk settles node n. A node reached by
// more than genericLimit features is shared runtime (the agent loop, a state refresh, a
// shared client); a UI node above the limit is a generic UI end.
let walkReach = null, genericLimit = Infinity;
const isGenericNode = i => walkReach !== null && walkReach[i] > genericLimit;
// pathSpecific(res): the settled states whose path from the start stays on feature-specific
// nodes. Parents settle before children, so one pass over res.order is enough.
function pathSpecific(res) {
  const ok = new Set();
  for (const s of res.order) { const p = res.parent.get(s); if (!isGenericNode(s >> 4) && (!p || ok.has(p[0]))) ok.add(s); }
  return ok;
}
// a node's callers under the entry rule (also the rule of the config caller walk), sorted by id
const callersOf = i => uniqSorted(inn[i].filter(ei => revOK(ei) && !isUnresolved(EF[ei])).map(ei => nodeIds[EF[ei]])).map(c => idx.get(c));
// farthest state by (phase, kind rank, extra(s), depth, smaller id); only among `allowed` when given
function farthest(res, phaseOf = () => 0, allowed = null, extra = () => 0) {
  let best = null, bestKey = null;
  for (const s of res.order) {
    if (allowed && !allowed.has(s)) continue;
    const i = s >> 4;
    const key = [phaseOf(s & 15), KIND_RANK[nk(i)] ?? 0, extra(s), res.depth.get(s)];
    let better = !best;
    for (let k = 0; !better && k < key.length; k++) { if (key[k] !== bestKey[k]) { better = key[k] > bestKey[k]; break; } if (k === key.length - 1) better = cmp(nodeIds[i], nodeIds[best >> 4]) < 0; }
    if (better) { best = s; bestKey = key; }
  }
  return best;
}
let currentRoot = new Map(); // start node -> the seed id it came from (per feature)
let currentExpected = new Set(); // ui_expected ids of the feature being searched
// UI ends rank by specificity: ui_expected ends (0), specific UI ends (1), generic UI ends (2)
const uiRank = s => (currentExpected.has(nodeIds[s >> 4]) ? 0 : isGenericNode(s >> 4) ? 2 : 1);
function pickTargets(res, maxN = 3) {
  // res.order is settled order: (cost, node id) ascending
  const seenNode = new Set(); const uniq = [];
  for (const s of res.order) if (isUI(s >> 4) && res.depth.get(s) > 0 && !seenNode.has(s >> 4)) { seenNode.add(s >> 4); uniq.push(s); }
  // expected UI ends first (cheapest first); then among specific UI ends, and after them
  // among generic ones: the cheapest chain, then a chain from a seed not covered yet, then
  // a surface not covered yet, then the rest
  const rootOf = s => { let cur = s; for (;;) { const p = res.parent.get(cur); if (!p) return currentRoot.get(cur >> 4) ?? nodeIds[cur >> 4]; cur = p[0]; } };
  const picked = []; const roots = new Set(); const surf = new Set();
  const take = s => { picked.push(s); roots.add(rootOf(s)); surf.add(surfaceOf(nodeIds[s >> 4])); };
  for (const s of uniq) { if (picked.length >= maxN) break; if (uiRank(s) === 0) take(s); }
  for (const rank of [1, 2]) {
    const list = uniq.filter(s => uiRank(s) === rank);
    let first = !picked.length;
    for (const s of list) { if (picked.length >= maxN) break; if (first || !roots.has(rootOf(s))) { take(s); first = false; } }
    for (const s of list) { if (picked.length >= maxN) break; if (!picked.includes(s) && !surf.has(surfaceOf(nodeIds[s >> 4]))) take(s); }
    for (const s of list) { if (picked.length >= maxN) break; if (!picked.includes(s)) take(s); }
  }
  picked.sort((a, b) => uiRank(a) - uiRank(b) || res.dist.get(a) - res.dist.get(b) || cmp(nodeIds[a >> 4], nodeIds[b >> 4]) || a - b);
  return picked;
}
const BRIDGE_STOP = new Set(['rpc', 'cli', 'http', 'slash', 'ipc', 'preload']);
// What lies past the stop state s: its subtree in the search tree (states first reached through s).
function subtreeOf(res, s) {
  const kids = new Map();
  for (const t of res.order) { const p = res.parent.get(t); if (p) { if (!kids.has(p[0])) kids.set(p[0], []); kids.get(p[0]).push(t); } }
  const sub = []; const stack = [...(kids.get(s) || [])];
  while (stack.length) { const t = stack.pop(); sub.push(t); for (const c of kids.get(t) || []) stack.push(c); }
  return sub.sort((a, b) => a - b);
}
// Where a search without a chain stopped. stopped_at is the node closest to a UI (phase,
// then kind rank, then depth) along a path that stays on feature-specific nodes, so a climb
// through shared runtime (a daemon start function, the agent loop, a shared client) does not
// pick the stop; that climb's end is reported apart as generic_stop. category is one of:
// "only via chat turn", "no frontend caller", "only Go callers", "only shared callers",
// "no caller", "depth limit", "hub", or the phase reason of a config/output walk.
function stopInfo(res, phaseOf, reasonFn) {
  const whole = farthest(res, phaseOf);
  if (whole === null || whole === undefined) return { stopped_at: null, visited: 0, category: 'no start node', reason: 'no start node in the graph' };
  // in caller-walk states (entry, config writer/caller walk), prefer the frontier of the
  // feature's own code: a node whose callers are all shared (2: the walk goes on only through
  // shared runtime), then one with no caller at all (1), over one that still has a specific
  // caller (0); forward phases of config/output walks keep the plain order
  const frontier = t => {
    if (reasonFn(t).category) return 0;
    const cs = callersOf(t >> 4);
    return !cs.length ? 1 : cs.every(isGenericNode) ? 2 : 0;
  };
  const sp = farthest(res, phaseOf, pathSpecific(res), frontier);
  const s = sp === null || sp === undefined ? whole : sp;
  const i = s >> 4, id = nodeIds[i], k = nk(i);
  const why = reasonFn(s); // {category?, text}
  // the stop's callers under the entry rule (also the rule of the config caller walk)
  const callers = callersOf(i);
  const sharedCallers = callers.filter(isGenericNode);
  const beyond = subtreeOf(res, s);
  const chatPast = k === 'tool' || callers.some(c => chatDispatch.has(c) || nk(c) === 'tool') || beyond.some(t => chatDispatch.has(t >> 4) || nk(t >> 4) === 'tool');
  const tail = sharedCallers.length ? `; its callers are shared code (${nodeIds[sharedCallers[0]]}, in the entry walk of ${walkReach[sharedCallers[0]]} features${sharedCallers.length > 1 ? `, and ${sharedCallers.length - 1} more` : ''}), and climbing them reaches no UI either` : '';
  let category, reason;
  if (res.depth.get(s) >= MAX_DEPTH) { category = 'depth limit'; reason = `depth limit ${MAX_DEPTH} reached at ${id}`; }
  else if (hub[i] && res.depth.get(s) > 0) { category = 'hub'; reason = `${id} is a hub (see hubs); the search does not expand through it`; }
  else if (why.category) { category = why.category; reason = why.text; }
  else if (chatPast) { category = 'only via chat turn'; reason = `${id} is reached only through an agent tool or chat dispatch: the model calls it during a chat turn, and no static caller reaches a UI${tail}`; }
  else if (!callers.length) { category = BRIDGE_STOP.has(k) || k === 'jsfunc' ? 'no frontend caller' : 'no caller'; reason = category === 'no caller' && isCode(i) ? `nothing calls ${id}, so no rpc/http/cli/slash/ipc registration or UI reaches it` : why.text; }
  else if (callers.every(c => nodeIds[c].startsWith('go:'))) { category = 'only Go callers'; reason = `${id} is called only from Go code (${nodeIds[callers[0]]}${callers.length > 1 ? ` and ${callers.length - 1} more` : ''})${tail || ', and climbing them reaches no UI'}`; }
  else { category = 'only shared callers'; reason = `${why.text}${tail}`; }
  const at = j => ({ id: nodeIds[j], kind: nk(j), file: nodes[j].file, line: nodes[j].line });
  const r = { stopped_at: at(i), depth: res.depth.get(s), visited: res.order.length, category, reason, path: chainText(renderChain(res, s)) };
  if (whole !== s) r.generic_stop = { ...at(whole >> 4), depth: res.depth.get(whole), path: chainText(renderChain(res, whole)) };
  return r;
}
// a walk: the search result plus how to name its phases and why it stops; finished per feature
// once the specificity counts exist
const walk = (res, phaseOf, reasonFn) => ({ res, phaseOf, reasonFn });
const finish = w => {
  const targets = pickTargets(w.res);
  return { chains: targets.map(t => ({ steps: renderChain(w.res, t), cost: w.res.dist.get(t) })), stop: targets.length ? null : stopInfo(w.res, w.phaseOf, w.reasonFn) };
};

// (a) entry chain: callers up to a ui node. Direction rule: every hop goes from a node to
// one of its callers (`<-` along ENTRY_REV), so a chain cannot climb into a shared node and
// come back down into a sibling branch; the only `->` hop is a final component-render onto
// the TUI component a function renders (weak link).
function entryChains(starts) {
  const res = search(starts.map(i => i * 16), s => {
    const i = s >> 4, r = [];
    for (const ei of inn[i]) if (revOK(ei)) r.push([EF[ei] * 16, ei, '<-']);
    // TUI components: a function that renders its own component node is exposed
    // by that component (weak link "component-render")
    if (nk(i) === 'jsfunc') for (const ei of out[i]) {
      const u = ET[ei];
      if (EK[ei] === KC.renders && nodes[u].uiKind === 'component' && nodeIds[u].slice(nodeIds[u].indexOf('#') + 1) === nodeIds[i].slice(nodeIds[i].indexOf('#') + 1)) r.push([u * 16, ei, '->']);
    }
    return r;
  });
  return walk(res, () => 0, s => {
    const i = s >> 4, id = nodeIds[i], k = nk(i);
    if (k === 'tool') return { text: `${id} is an agent tool: the model calls it at runtime, so no static caller reaches a UI` };
    if (['rpc', 'cli', 'http', 'slash'].includes(k)) return { text: `${id} has no caller in the desktop, TUI, web or IDE graph` };
    if (k === 'preload' || k === 'ipc') return { text: `${id} has no renderer caller bound to a UI element` };
    if (k === 'jsfunc') return { text: `no UI element binds to ${id} or any of its callers` };
    if (k === 'cfg') return { text: `${id} is not referenced by code that a UI reaches` };
    return { text: `no rpc/http/cli/slash/ipc registration reaches ${id}` };
  });
}

// (b) config chain. subs: 0..3 forward uses depth from seed; 4 cfg key; 5 caller walk (entry rules)
// Direction rule: seed -(uses|registers|dispatch){0,3}-> field <-reads_cfg- cfg key
// <-(writes_cfg|uses)- writer or Go code naming the key <-callers*- ui. Once the walk has
// left the forward phase it only moves to callers.
function configChains(starts, seedPkgs) {
  const initial = starts.map(i => (nk(i) === 'cfg' ? i * 16 + 4 : i * 16 + 0));
  const res = search(initial, s => {
    const i = s >> 4, sub = s & 15, r = [];
    if (sub <= 3) {
      // a field read from a cfg key: hop to the key
      for (const ei of inn[i]) if (EK[ei] === KC.reads_cfg) r.push([EF[ei] * 16 + 4, ei, '<-']);
      const expandHere = sub === 0 || seedPkgs.has(pkgOf(nodeIds[i]));
      if (sub < 3 && expandHere) for (const ei of out[i]) {
        if (EK[ei] !== KC.uses && EK[ei] !== KC.registers && EK[ei] !== KC.dispatch) continue;
        if (skipEdge(ei)) continue;
        const t = ET[ei], tid = nodeIds[t];
        if (seedPkgs.has(pkgOf(tid)) || nk(t) === 'field') r.push([t * 16 + sub + 1, ei, '->']);
      }
    } else if (sub === 4) {
      // writers of the key (any side), or Go code naming the key (exclusives catalogue)
      for (const ei of inn[i]) if ((EK[ei] === KC.writes_cfg || (EK[ei] === KC.uses && nodeIds[EF[ei]].startsWith('go:'))) && dispatcher[EF[ei]] === 0) r.push([EF[ei] * 16 + 5, ei, '<-']);
    } else if (sub === 5) {
      for (const ei of inn[i]) if (revOK(ei)) r.push([EF[ei] * 16 + 5, ei, '<-']);
    }
    return r;
  });
  return walk(res, sub => (sub <= 3 ? 0 : sub === 4 ? 1 : 2), s => {
    const i = s >> 4, sub = s & 15, id = nodeIds[i];
    if (sub <= 3) return { category: 'no config field', text: 'no config field (a Go field some cfg key reads_cfg) within 3 uses of the seed' };
    if (sub === 4) return { category: 'no config writer', text: `${id} has no frontend writer and no code a UI reaches references it` };
    return { text: `cfg reached, but no UI element reaches ${id} (writer/caller walk stopped)` };
  });
}

// (c) output chain. subs: 0..3 forward from seed; 6 event; 8..11 listener forward depth; 12 target ui
// Direction rule: seed -(uses|registers|dispatch){0,3}-> code -emits-> event (-emits-> wire-name
// event)* <-listens- listener -(uses|invokes){0,3}-> code -renders-> ui. The listener side
// never emits again: a listener (or a helper it calls) that emits another event is not
// relaying this one, so following it walks up into a shared listener and down into an
// unrelated event's UI (event:hello <-listens- IdeBridge.onMessage -emits-> event:error
// <-listens- team.js browser.onEvent).
function outputChains(starts) {
  const initial = starts.map(i => (nk(i) === 'event' ? i * 16 + 6 : i * 16));
  const res = search(initial, s => {
    const i = s >> 4, sub = s & 15, r = [];
    if (sub <= 3 || (sub >= 8 && sub <= 11)) {
      if (sub <= 3) for (const ei of out[i]) if (EK[ei] === KC.emits && nk(ET[ei]) === 'event') r.push([ET[ei] * 16 + 6, ei, '->']);
      if (sub >= 8) for (const ei of out[i]) if (EK[ei] === KC.renders) r.push([ET[ei] * 16 + 12, ei, '->']);
      const lim = sub <= 3 ? 3 : 11;
      if (sub < lim) for (const ei of out[i]) {
        if (skipEdge(ei)) continue;
        const k = EK[ei];
        if (sub <= 3 ? (k === KC.uses || k === KC.registers || k === KC.dispatch) : (k === KC.uses || k === KC.invokes)) {
          const t = ET[ei]; if (nk(t) === 'ui' || nk(t) === 'event') continue;
          r.push([t * 16 + sub + 1, ei, '->']);
        }
      }
    } else if (sub === 6) {
      for (const ei of out[i]) if (EK[ei] === KC.emits && nk(ET[ei]) === 'event') r.push([ET[ei] * 16 + 6, ei, '->']);
      for (const ei of inn[i]) if (EK[ei] === KC.listens) r.push([EF[ei] * 16 + 8, ei, '<-']);
    }
    return r;
  });
  return walk(res, sub => (sub <= 3 ? 0 : sub === 6 ? 1 : sub >= 8 && sub <= 11 ? 2 : 3), s => {
    const i = s >> 4, sub = s & 15, id = nodeIds[i];
    if (sub <= 3) return { category: 'no event', text: 'no event emitted by the seed or code it calls within 3 hops' };
    if (sub === 6) return { category: 'no listener', text: `${id} is emitted but has no listener` };
    return { category: 'listener renders nothing', text: `listener ${id} renders no UI element within 3 calls` };
  });
}

// broken or one-sided bridges on a feature's own seeds
function seedIssues(i) {
  const id = nodeIds[i], k = nk(i), r = [];
  const ipcUnhandled = j => !neighbours(j, 'out', ['handles']).length && nodes[j].registered !== true;
  if (k === 'preload') for (const x of neighbours(i, 'out', ['invokes'])) if (nk(x.n) === 'ipc' && ipcUnhandled(x.n)) r.push(`${id} -> ${nodeIds[x.n]} has no main-process handler`);
  if (k === 'preload' && !neighbours(i, 'in', ['invokes']).some(x => isFront(nodeIds[x.n]))) r.push(`${id} has no renderer caller`);
  if (k === 'ipc' && ipcUnhandled(i) && !neighbours(i, 'in', ['emits']).length) r.push(`${id} has no main-process handler`);
  if (k === 'rpc') {
    if (!neighbours(i, 'out', ['registers']).some(x => nodeIds[x.n].startsWith('go:'))) r.push(`${id} has no Go handler`);
    if (!neighbours(i, 'in', ['invokes']).some(x => isFront(nodeIds[x.n]))) r.push(`${id} has no desktop/TUI caller`);
  }
  if (k === 'cfg') {
    if (!neighbours(i, 'out', ['reads_cfg']).length) r.push(`${id} is read by no Go config field`);
    if (!neighbours(i, 'in', ['writes_cfg']).some(x => isFront(nodeIds[x.n]))) r.push(`${id} is written by no frontend`);
  }
  if (['cli', 'slash', 'http'].includes(k) && !neighbours(i, 'in', ['invokes', 'launches']).some(x => isFrontOrSlash(nodeIds[x.n]))) r.push(`${id} has no desktop/TUI caller`);
  return r;
}

// per feature: seeds -> start nodes (all features; coverage needs every one)
const prep = features.map(f => {
  const present = f.seeds.filter(s => idx.has(s));
  const missing = f.seeds.filter(s => !idx.has(s)).map(didYouMean);
  const startIdx = present.map(s => idx.get(s)).sort((a, b) => a - b);
  const root = new Map();
  for (const i of startIdx) for (const x of expandSeed(i)) if (!root.has(x)) root.set(x, nodeIds[i]);
  const starts = [...root.keys()].sort((a, b) => a - b);
  const uiPresent = f.ui_expected.filter(s => idx.has(s));
  const uiMissing = f.ui_expected.filter(s => !idx.has(s)).map(didYouMean);
  const owner = [...new Set([...starts, ...uiPresent.map(s => idx.get(s))])].sort((a, b) => a - b);
  return { present, missing, startIdx, root, starts, uiPresent, uiMissing, owner };
});

const CHAIN_TYPES = ['entry', 'config', 'output'];
// Every feature's walks run first, also under --only: the specificity counts below need
// every feature's entry walk, so a feature's entry is the same as in a full build.
const walks = features.map((f, fi) => {
  const p = prep[fi];
  if (!p.starts.length) return null;
  const seedPkgs = new Set();
  for (const i of p.startIdx) {
    const q = pkgOf(nodeIds[i]); if (q) seedPkgs.add(q);
    if (!nodeIds[i].startsWith('go:') && !nodeIds[i].startsWith('gopkg:')) for (const x of neighbours(i, 'out', ['registers'])) { const r = pkgOf(nodeIds[x.n]); if (r) seedPkgs.add(r); }
  }
  return { entry: entryChains(p.starts), config: configChains(p.starts, seedPkgs), output: outputChains(p.starts) };
});

// ---------------------------------------------------------------- 4b. specificity
// walkReach[n]: how many features' entry walks settle node n (UI ends included). A node
// above GENERIC_SHARE of all features is generic: the entry walk climbs from feature code
// into shared runtime (Agent.Run behind rpc:agent.send, renderer.js#applyState, a daemon
// start function) and from there reaches every UI that touches it. A chain that ends at a
// generic UI node that is not in ui_expected is labelled generic, and the ?? stop is the
// last node before the walk enters generic nodes. GENERIC_SHARE is read off the
// distribution of walkReach over UI nodes (rules.ui_reach_distribution in chains.json; README,
// "Specificity"): UI nodes reached by up to 19 features (7.0% of 273: the automation, memory
// and team tabs of one product area) are followed by nothing until 24 features (8.8%: the
// exclusives panel, then settings, emergency stop, chat). 8% (limit 21) sits in that gap.
const GENERIC_SHARE = 0.08;
walkReach = new Int32Array(N);
{
  const seen = new Int32Array(N).fill(-1);
  walks.forEach((w, fi) => { if (w) for (const s of w.entry.res.order) { const i = s >> 4; if (seen[i] !== fi) { seen[i] = fi; walkReach[i]++; } } });
}
genericLimit = Math.floor(features.length * GENERIC_SHARE);
const genericUI = [];
for (let i = 0; i < N; i++) if (isUI(i) && walkReach[i] > genericLimit) genericUI.push(i);
genericUI.sort((a, b) => walkReach[b] - walkReach[a] || a - b);
// [features reaching it, number of UI nodes], most reached first: the distribution GENERIC_SHARE is read from
const uiReachDistribution = (() => { const m = new Map(); for (let i = 0; i < N; i++) if (isUI(i) && walkReach[i] > 0) m.set(walkReach[i], (m.get(walkReach[i]) || 0) + 1); return [...m].sort((a, b) => b[0] - a[0]); })();
// the first node of a chain (from the seed) that is generic: where it enters shared runtime
const sharedEntry = ch => { for (const st of ch) if (isGenericNode(idx.get(st.id))) return st.id; return ch[ch.length - 1].id; };
// Key accessors: Go code that names more than one cfg key (Config.credentialFields lists every
// credential, pluginHostBridge.ConfigValue serves whichever key a plugin asks for, the
// exclusives catalogue). The config walk may step from a key to Go code that names it; through
// an accessor that step lands on code that serves every key it names, so what calls the
// accessor says nothing about this key, and the chain is labelled generic.
const cfgNamed = new Int32Array(N);
for (let i = 0; i < N; i++) if (nodeIds[i].startsWith('go:')) { const ks = new Set(); for (const ei of out[i]) if (EK[ei] === KC.uses && nk(ET[ei]) === 'cfg') ks.add(ET[ei]); cfgNamed[i] = ks.size; }
const keyAccessorStep = ch => { for (let k = 0; k + 1 < ch.length; k++) if (ch[k].kind === 'cfg' && ch[k].dir === '<-' && ch[k].edge_kind_to_next === 'uses' && cfgNamed[idx.get(ch[k + 1].id)] > 1) return k; return -1; };

// Direction rules, checked on every chain written (a violation is listed in
// summary.rule_violations; there should be none). Hop tokens: "<kind" when the edge points
// back toward the seed (a caller step), ">kind" when it points toward the UI.
const CALLER = '<(uses|dispatch|registers|handles|invokes|binds|matches) ';
const SHAPES = {
  entry: new RegExp(`^(${CALLER})*(>renders )?$`),
  config: new RegExp(`^((>(uses|registers|dispatch) ){0,3}<reads_cfg )?<(writes_cfg|uses) (${CALLER})*$`),
  output: new RegExp('^((>(uses|registers|dispatch) ){0,3}>emits )?(>emits )*<listens (>(uses|invokes) ){0,3}>renders $'),
};
const hopSig = ch => ch.slice(0, -1).map(st => (st.dir === '<-' ? '<' : '>') + st.edge_kind_to_next + ' ').join('');
const ruleViolations = [];

const chainOut = [];
const chainTypeCounts = { entry: 0, config: 0, output: 0 };
features.forEach((f, fi) => {
  if (onlySet && !onlySet.has(f.id)) return;
  const p = prep[fi];
  const entry = {
    id: f.id, name: f.name, tier: f.tier, category: f.category, seeds: f.seeds,
    seeds_from: f._seedsFrom !== CATALOG ? f._seedsFrom : undefined,
    overlays: f._overlays.length ? f._overlays : undefined,
    new_feature: f._new || undefined,
    seeds_missing: p.missing.length ? p.missing : undefined,
    ui_expected: f.ui_expected.length ? f.ui_expected : undefined,
    ui_expected_missing: p.uiMissing.length ? p.uiMissing : undefined,
  };
  for (const k of ['implementation', 'claim_check', 'claim_note', 'evidence', 'history']) if (f[k] !== undefined) entry[k] = f[k];
  const issues = p.startIdx.flatMap(seedIssues);
  if (issues.length) entry.seed_issues = issues;
  const hasExp = f.ui_expected.length > 0;
  if (!p.starts.length) {
    entry.ui = hasExp ? '??claimed' : '??';
    entry.ui_status = hasExp ? 'claimed_only' : '??';
    entry.ui_evidence = hasExp ? 'curated' : 'none';
    const why = f.seeds.length ? 'no seed resolves to a graph node' : hasExp ? 'only ui_expected: nothing to chain from' : 'no seeds';
    entry.tried = { entry: { reason: why }, config: { reason: why }, output: { reason: why } };
    chainOut.push(entry); return;
  }
  currentRoot = p.root;
  currentExpected = new Set(f.ui_expected);
  const results = Object.fromEntries(CHAIN_TYPES.map(t => [t, finish(walks[fi][t])]));
  const chains = {}; const tried = {}; const all = [];
  for (const name of CHAIN_TYPES) {
    const r = results[name];
    if (!r.chains.length) { tried[name] = r.stop; continue; }
    chains[name] = r.chains.map(({ steps: ch, cost: chainCost }, ci) => {
      const root = currentRoot.get(idx.get(ch[0].id)) ?? ch[0].id;
      const ui = ch[ch.length - 1].id;
      const c = { length: ch.length - 1, cost: chainCost, ui, ends_expected: currentExpected.has(ui) || undefined, from_seed: root, seed_scope: root.startsWith('gopkg:') ? 'package' : undefined, text: chainText(ch), steps: ch };
      const weak = [];
      if (c.seed_scope === 'package') weak.push('seed is a whole package');
      for (let k = 0; k < ch.length; k++) {
        const st = ch[k], n = merged.get(st.id);
        if ((st.kind === 'http' || st.kind === 'rpc') && Array.isArray(n.pkgs) && n.pkgs.length > 1) weak.push(`${st.id} is registered in ${n.pkgs.length} packages (${n.pkgs.join(', ')})`);
        if (chatDispatch.has(idx.get(st.id))) { weak.push(`agent tool: reached only through the agent loop (${st.id.replace('go:' + MODULE + '/', '')} dispatch)`); c.via_chat = true; }
        if (k + 1 < ch.length && st.edge_kind_to_next === 'renders' && st.dir === '->' && name === 'entry') weak.push('component-render: the function renders its own TUI component');
      }
      if (name === 'output') {
        // wire-mapped: the event was reached through a Go enum -> wire-name mapping (agent.EventDone -> done);
        // name-only: a Go literal and a JS listener share the name, which may be another protocol (ACP, Electron, Slack)
        c.event_join = ch.some((st, k) => st.kind === 'event' && k + 1 < ch.length && ch[k + 1].kind === 'event') ? 'wire-mapped' : 'name-only';
        if (c.event_join === 'name-only') weak.push('event joined by name only (the name may belong to another protocol)');
      }
      if (weak.length) c.weak_links = uniqSorted(weak);
      // generic UI end: many features' entry walks reach it, so the chain shows only that the
      // code runs somewhere behind it (ui_expected ends are never generic)
      const ui_i = idx.get(ui), acc = name === 'config' ? keyAccessorStep(ch) : -1;
      if (!c.ends_expected && isGenericNode(ui_i)) {
        const through = sharedEntry(ch), ti = idx.get(through);
        c.generic = { ui_reach: walkReach[ui_i], through, through_reach: walkReach[ti],
          reason: `${ui} is in the entry walk of ${walkReach[ui_i]} of ${features.length} features (generic above ${genericLimit}); this chain reaches it only through shared ${through} (in the entry walk of ${walkReach[ti]} features)` };
      } else if (!c.ends_expected && acc >= 0) {
        const through = ch[acc + 1].id, ti = idx.get(through);
        c.generic = { ui_reach: walkReach[ui_i], through, through_reach: walkReach[ti], key_accessor: true,
          reason: `this chain reaches ${ui} only through ${through}, Go code that names ${cfgNamed[ti]} config keys (a key accessor, not a writer of ${ch[acc].id})` };
      } else if (!c.ends_expected && ch.slice(0, -1).some(st => isGenericNode(idx.get(st.id)))) {
        // a specific UI end reached from or through a generic node: a config/output chain that
        // starts in or goes down into shared runtime (Agent.Run -> runAdmitted -> emitRecovery
        // -emits-> error) before reaching a UI that only a few features reach
        const through = ch.slice(0, -1).find(st => isGenericNode(idx.get(st.id))).id, ti = idx.get(through);
        c.generic = { ui_reach: walkReach[ui_i], through, through_reach: walkReach[ti],
          reason: `this chain reaches ${ui} only through shared ${through} (in the entry walk of ${walkReach[ti]} of ${features.length} features, generic above ${genericLimit})` };
      }
      if (!SHAPES[name].test(hopSig(ch))) ruleViolations.push(`${f.id} ${name}[${ci}]: ${hopSig(ch).trim()}`);
      all.push({ c, type: name, ci, typeRank: CHAIN_TYPES.indexOf(name) });
      return c;
    });
    chainTypeCounts[name]++;
  }
  // best chain: fewest weak links first, then cheapest, then entry < config < output, then ui id
  const best = l => l.slice().sort((a, b) => (a.c.weak_links || []).length - (b.c.weak_links || []).length || a.c.cost - b.c.cost || a.typeRank - b.typeRank || cmp(a.c.ui, b.c.ui) || a.ci - b.ci)[0];
  const exp = all.filter(x => x.c.ends_expected), plain = all.filter(x => !x.c.via_chat && !x.c.generic),
    gen = all.filter(x => !x.c.via_chat && x.c.generic), chat = all.filter(x => x.c.via_chat);
  let pick = null;
  if (exp.length) { entry.ui_status = 'confirmed'; pick = best(exp); }
  else if (plain.length) { entry.ui_status = 'derived'; pick = best(plain); }
  else if (gen.length) { entry.ui_status = 'generic'; pick = best(gen); entry.generic_reason = pick.c.generic.reason; }
  else if (chat.length) { entry.ui_status = 'via_chat'; pick = best(chat); }
  else entry.ui_status = hasExp ? 'claimed_only' : '??';
  const derived = uniqSorted(all.map(x => x.c.ui));
  entry.ui = derived.length ? derived : hasExp ? '??claimed' : '??';
  if (hasExp && derived.length) {
    const reached = f.ui_expected.filter(u => derived.includes(u));
    entry.ui_expected_reached = reached;
    const unreached = f.ui_expected.filter(u => !derived.includes(u));
    if (unreached.length) entry.ui_expected_unreached = unreached;
  }
  if (pick) { entry.best_chain = `${pick.type}[${pick.ci}]`; entry.chain_text = pick.c.text; }
  entry.ui_evidence = derived.length && hasExp ? 'derived+curated' : derived.length ? 'derived' : hasExp ? 'curated' : 'none';
  // direct: at least one chain without weak links; weak: every chain has one
  if (derived.length) entry.ui_quality = all.some(x => !x.c.weak_links) ? 'direct' : 'weak';
  entry.surfaces_reached = derived.length ? uniqSorted(derived.map(surfaceOf)) : undefined;
  entry.chains = Object.keys(chains).length ? chains : undefined;
  entry.tried = Object.keys(tried).length ? tried : undefined;
  // a feature without any chain: the search whose stop is closest to a UI (kind rank of the
  // stop node, then entry < config < output, then depth) names where the feature stops
  if (!all.length) {
    const key = t => { const tr = tried[t]; return [KIND_RANK[tr.stopped_at ? tr.stopped_at.kind : ''] ?? 0, 2 - CHAIN_TYPES.indexOf(t), tr.depth || 0]; };
    entry.stop_type = CHAIN_TYPES.filter(t => tried[t]).sort((a, b) => { const x = key(a), y = key(b); return y[0] - x[0] || y[1] - x[1] || y[2] - x[2]; })[0];
  }
  chainOut.push(entry);
});
const UI_STATUSES = ['confirmed', 'derived', 'generic', 'via_chat', 'claimed_only', '??'];
ruleViolations.sort(cmp);
for (const v of ruleViolations) log(`build: chain breaks its direction rule: ${v}`);
const statusCounts = Object.fromEntries(UI_STATUSES.map(s => [s, chainOut.filter(x => x.ui_status === s).length]));
const chainsDoc = {
  about: 'Per feature: up to 3 cheapest chains from its seeds to ui:* nodes, per chain type (entry: callers up to a UI; config: seed -> Go field <- cfg key <- frontend writer <- UI; output: seed -> event <- listener -> UI). Steps run seed -> UI; dir "->" means the edge points toward the UI end, "<-" means it points back toward the seed. ui_status: confirmed (a chain ends at a ui_expected id), derived (a non-chat chain reaches some other, specific UI), generic (non-chat chains reach only generic UI ends: UI nodes in the entry walk of more than rules.generic_limit features, reached through shared runtime such as the chat send path or a state refresh), via_chat (only chains through agent tool dispatch), claimed_only (ui_expected given, no chain; ui is "??claimed"), ?? (nothing). "tried" says where each chain type without a chain stopped.',
  rules: {
    max_depth: MAX_DEPTH,
    search: `Dijkstra over (node, phase) states; entering node X costs ${COST_UNIT} * (1 + log2(1 + deg(X))) rounded to an integer, deg = X's edges of every kind except contains/implements; ties by node id`,
    hubs: `go/js symbols with >= ${hubThreshold} distinct uses-callers (the ${HUB_PERCENTILE * 100}th percentile over symbols with a caller, min ${HUB_MIN}), except abstract interface methods and entry points (registered by a bridge node, ipc handler, UI-bound); never expanded unless a start node`,
    hub_threshold: hubThreshold,
    target_choice: 'per chain type: ui_expected ends first, then specific UI ends, then generic UI ends; within each: cheapest, then new seed, then new surface; best chain = among expected ends, else non-chat chains to specific UI ends, else non-chat chains to generic UI ends, else chat chains: fewest weak links first, then cheapest, then entry < config < output, then ui id',
    generic_share: GENERIC_SHARE,
    generic_limit: genericLimit,
    ui_reach_distribution: uiReachDistribution,
    generic: `a node is generic when the entry walks of more than ${genericLimit} features (${GENERIC_SHARE * 100}% of ${features.length}) settle it; a chain ending at a generic UI node not in ui_expected is labelled generic; a search without a chain stops at the last node of a path that stays on non-generic nodes (stopped_at), and the generic climb past it is generic_stop`,
    direction: { entry: SHAPES.entry.source, config: SHAPES.config.source, output: SHAPES.output.source, tokens: '"<kind " = edge points back toward the seed (caller step), ">kind " = edge points toward the UI' },
    chat_dispatch: chatDispatchIds,
    entry_reverse_kinds: ['binds', 'dispatch', 'handles', 'invokes', 'matches', 'registers', 'uses'],
    config_forward: 'uses/registers/dispatch, depth <= 3, expanding only inside the seed packages (fields of any package may be entered)',
    output_forward: 'uses/registers/dispatch depth <= 3 to an emits edge, optional wire-name emits, then a listener; listener side uses/invokes depth <= 3 to a renders edge, never another emits',
    skip: 'js:?unresolved placeholder nodes are never traversed; gopkg seeds expand to every declaration in the package; ui seeds become ui_expected',
  },
  summary: {
    features: chainOut.length, features_total: features.length, only: onlySet ? [...onlySet].sort(cmp) : undefined,
    ui_status: statusCounts,
    with_ui: statusCounts.confirmed + statusCounts.derived + statusCounts.generic + statusCounts.via_chat,
    generic_ui_nodes: genericUI.length,
    rule_violations: ruleViolations,
    flagged_unmapped: statusCounts.claimed_only + statusCounts['??'],
    ui_evidence: countBy(chainOut, x => x.ui_evidence), ui_quality: countBy(chainOut.filter(x => x.ui_quality), x => x.ui_quality),
    features_with_chain_type: chainTypeCounts, features_with_missing_seeds: chainOut.filter(x => x.seeds_missing).length,
    features_with_ui_expected: chainOut.filter(x => x.ui_expected).length,
    hubs: hubIds.length,
    mapping: { files: [...(mappingFiles.includes('new-features.json') ? ['new-features.json'] : []), ...partFiles], overlay_entries_applied: overlayCount, new_features: newFeatureCount, features_overlaid: features.filter(f => f._overlays.length).length },
    input_errors: inputErrors, input_warnings: inputWarnings,
  },
  hubs: hubIds,
  generic_ui: genericUI.map(i => ({ id: nodeIds[i], features: walkReach[i] })),
  features: chainOut,
};
const chainsBytes = writeJSON(path.join(OUT, 'chains.json'), chainsDoc, ['features']);
log(`build: chains.json bytes=${chainsBytes}`, JSON.stringify({ ...chainsDoc.summary, input_errors: inputErrors.length, input_warnings: inputWarnings.length }));

// ---------------------------------------------------------------- 5. coverage
const COV_FWD = kindSet(['uses', 'dispatch', 'registers', 'binds', 'invokes', 'handles']);
const reachCount = new Int32Array(N);
const reachers = Array.from({ length: N }, () => null);
features.forEach((f, fi) => {
  const seen = new Uint8Array(N); const stack = [];
  for (const s of prep[fi].owner) { seen[s] = 1; stack.push(s); }
  while (stack.length) {
    const x = stack.pop();
    for (const ei of out[x]) {
      if (!COV_FWD.has(EK[ei]) || skipEdge(ei)) continue;
      const t = ET[ei]; if (seen[t] || isUnresolved(t)) continue;
      seen[t] = 1; stack.push(t);
    }
  }
  for (let i = 0; i < N; i++) if (seen[i]) { reachCount[i]++; (reachers[i] ||= []).push(fi); }
});
const shareLimit = Math.floor(features.length * 0.25);
const isSymbol = i => isCode(i);
const covNodes = {}; const byPkg = {};
const totals = { symbols: 0, owned: 0, shared: 0, orphan: 0 };
const symPkg = i => (nodeIds[i].startsWith('go:') ? relPkg(pkgOf(nodeIds[i])) : pkgOf(nodeIds[i]));
for (let i = 0; i < N; i++) {
  if (!isSymbol(i)) continue;
  const id = nodeIds[i];
  totals.symbols++;
  const bp = (byPkg[symPkg(i)] ||= { symbols: 0, owned: 0, shared: 0, orphan: 0 });
  bp.symbols++;
  if (reachCount[i] === 0) { covNodes[id] = '??'; bp.orphan++; totals.orphan++; }
  else if (reachCount[i] > shareLimit) { covNodes[id] = `shared:${reachCount[i]}`; bp.shared++; totals.shared++; }
  else { covNodes[id] = reachers[i].map(fi => features[fi].id); bp.owned++; totals.owned++; }
}
const perFeature = {};
features.forEach((f, fi) => { perFeature[f.id] = { start_nodes: prep[fi].owner.length, owns: 0 }; });
for (let i = 0; i < N; i++) if (reachers[i] && reachCount[i] <= shareLimit && isSymbol(i)) for (const fi of reachers[i]) perFeature[features[fi].id].owns++;
const covBytes = writeJSON(path.join(OUT, 'coverage.json'), {
  about: 'Per go/js symbol: the features whose seeds (and ui_expected elements) reach it forward (uses/dispatch/registers, plus binds/invokes/handles so frontend seeds reach code), "shared:<n>" when more than 25% of features reach it, "??" when no feature does (orphan).',
  rules: { forward_kinds: ['binds', 'dispatch', 'handles', 'invokes', 'registers', 'uses'], shared_when_reached_by_more_than: shareLimit, features: features.length },
  totals, by_package: byPkg, per_feature: perFeature, nodes: covNodes,
}, ['by_package', 'per_feature', 'nodes']);
log(`build: coverage.json bytes=${covBytes}`, JSON.stringify(totals));

// ---------------------------------------------------------------- 6. members
// Per feature: every node it owns (reached forward from its seeds and
// ui_expected under the coverage rules, by at most shared_when_reached_by_more_than
// features), grouped by node kind; gopkg nodes are left out. Orphan go/js
// symbols are grouped by package.
// by_kind: {kind: {group: [name]}}: go symbols are grouped by package path
// (relative to the module) with the name after "go:<pkg>."; js functions by
// file with the name after "#"; every other node under "" with its full id.
// So go:<module>/internal/api.Server.mu is by_kind.field["internal/api"] "Server.mu".
const memberKey = i => {
  const id = nodeIds[i];
  if (id.startsWith('go:')) { const p = pkgOf(id); return [relPkg(p), id.slice(3 + p.length + 1)]; }
  if (id.startsWith('js:')) { const h = id.indexOf('#'); if (h > 0) return [id.slice(3, h), id.slice(h + 1)]; }
  return ['', id];
};
const members = {};
features.forEach((f, fi) => { members[f.id] = { owns: 0, shared_reached: 0, by_kind: {} }; });
for (let i = 0; i < N; i++) {
  if (!reachers[i] || nk(i) === 'gopkg') continue;
  const shared = reachCount[i] > shareLimit;
  for (const fi of reachers[i]) {
    const m = members[features[fi].id];
    if (shared) { m.shared_reached++; continue; }
    m.owns++;
    const [grp, short] = memberKey(i);
    ((m.by_kind[nk(i)] ||= {})[grp] ||= []).push(short);
  }
}
const orphanPkgs = {};
for (let i = 0; i < N; i++) if (isSymbol(i) && reachCount[i] === 0) { const o = (orphanPkgs[symPkg(i)] ||= { count: 0, names: [] }); o.count++; o.names.push(memberKey(i)[1]); }
const memBytes = writeJSON(path.join(OUT, 'members.json'), {
  about: 'Per feature: the nodes it owns (forward from its seeds and ui_expected under the coverage.json rules, reached by at most shared_when_reached_by_more_than features), grouped by kind; shared_reached counts nodes it reaches that are shared. orphans: go/js symbols no feature reaches, by package.',
  rules: { forward_kinds: ['binds', 'dispatch', 'handles', 'invokes', 'registers', 'uses'], shared_when_reached_by_more_than: shareLimit, features: features.length, excluded_kinds: ['gopkg'] },
  totals: { features: features.length, owned_nodes: [...Array(N).keys()].filter(i => reachers[i] && reachCount[i] <= shareLimit && nk(i) !== 'gopkg').length, orphan_symbols: totals.orphan, orphan_packages: Object.keys(orphanPkgs).length },
  features: members, orphans: orphanPkgs,
}, ['features', 'orphans']);
log(`build: members.json bytes=${memBytes}`);
