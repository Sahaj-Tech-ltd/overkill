#!/usr/bin/env node
// build.mjs: merge the raw extractor graphs into one graph, report how well
// the cross-language bridges join, find feature -> UI chains, and compute
// symbol coverage. Node built-ins only, no LLM, no clock: the same inputs
// always give byte-identical outputs.
//
//   node tools/featuremap/build.mjs [--root <repo>] [--features <file>] [--out <dir>]
//
// Inputs:  docs/featuremap/raw/*.json (every file shaped {source,nodes,edges};
//          other files there, such as surfaces.json, are skipped)
//          tools/featuremap/features.json (the only curated input: feature seeds)
// Outputs: <out>/graph.json     merged graph
//          <out>/bridges.json   join quality of rpc / cfg / event / ipc / preload / cli / http / slash
//          <out>/chains.json    per feature: up to 3 shortest chains to a ui:* node per chain type, or "??"
//          <out>/coverage.json  per go/js symbol: owning features, "shared", or "??" (orphan)
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const args = process.argv.slice(2);
const opt = (name, dflt) => { const i = args.indexOf(name); return i >= 0 && i + 1 < args.length ? args[i + 1] : dflt; };
const ROOT = path.resolve(opt('--root', path.join(HERE, '..', '..')));
const OUT = path.resolve(ROOT, opt('--out', 'docs/featuremap'));
const RAW = path.resolve(ROOT, opt('--raw', 'docs/featuremap/raw'));
const FEATURES = path.resolve(ROOT, opt('--features', 'tools/featuremap/features.json'));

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
const SOURCE_PRIORITY = ['go', 'desktop', 'tui', 'website'];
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
let derivedEdges = 0;
for (const id of nodeIds) {
  const m = /^http:([A-Z]+) (.*)$/.exec(id); if (!m || m[1] === 'ANY') continue;
  const any = `http:ANY ${m[2]}`;
  const n = merged.get(id), a = merged.get(any);
  if (!a || !a.sources.includes('go') || n.sources.includes('go')) continue;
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
writeJSON(path.join(OUT, 'graph.json'), {
  source: 'merged', inputs: graphs.map(x => ({ file: `raw/${x.file}`, source: x.g.source, nodes: x.g.nodes.length, edges: x.g.edges.length })),
  skipped_inputs: skipped.map(f => `raw/${f}`), stats: graphStats, nodes, edges,
}, ['nodes', 'edges'], NODE_LEAD);
log(`build: graph.json nodes=${nodes.length} edges=${edges.length} bytes=${fs.statSync(path.join(OUT, 'graph.json')).size}`);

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
  if (id.startsWith('go:') || id.startsWith('gopkg:')) return 'go';
  if (id.startsWith('ui:')) return id.slice(3, id.indexOf('#'));
  return '';
};
const isFront = id => id.startsWith('js:desktop/') || id.startsWith('js:tui/');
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
    const front = [...neighbours(i, 'in', ['invokes']), ...neighbours(i, 'in', ['matches']).flatMap(x => neighbours(x.n, 'in', ['invokes']))].filter(x => isFrontOrSlash(nodeIds[x.n]));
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

// ---------------------------------------------------------------- 3. chains
const featuresDoc = JSON.parse(fs.readFileSync(FEATURES, 'utf8'));
const features = (featuresDoc.features || []).slice().sort((a, b) => cmp(a.id, b.id));
const byName = new Map(); // name-after-prefix -> ids, for did_you_mean on missing seeds
for (const id of nodeIds) {
  const c = id.indexOf(':'); if (c < 0) continue;
  const tail = id.slice(c + 1).replace(/^(desktop|tui|gateway|core):/, '');
  if (!byName.has(tail)) byName.set(tail, []); byName.get(tail).push(id);
}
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
const KC = { uses: K('uses'), registers: K('registers'), dispatch: K('dispatch'), reads_cfg: K('reads_cfg'), writes_cfg: K('writes_cfg'), emits: K('emits'), listens: K('listens'), renders: K('renders'), invokes: K('invokes') };
const MAX_DEPTH = 24;

// Level-order BFS over integer states (node*16 + sub). The frontier of every
// level is processed in ascending state order and neighbours in ascending
// (node, kind, edge) order; the first parent found is kept. This gives the
// shortest chain with ties broken lexicographically by node id.
function bfs(starts, expand, maxDepth = MAX_DEPTH) {
  const parent = new Map(); // state -> [prevState, edgeIdx, dir] (null for starts)
  const depth = new Map();
  let frontier = uniqSorted(starts).sort((a, b) => a - b);
  for (const s of frontier) { parent.set(s, null); depth.set(s, 0); }
  const order = [...frontier];
  for (let d = 0; d < maxDepth && frontier.length; d++) {
    const next = [];
    for (const s of frontier) {
      for (const [t, ei, dir] of expand(s)) {
        if (parent.has(t) || isUnresolved(t >> 4)) continue;
        parent.set(t, [s, ei, dir]); depth.set(t, d + 1); next.push(t);
      }
      if (isUI(s >> 4) && depth.get(s) > 0) { /* targets are not expanded further */ }
    }
    next.sort((a, b) => a - b);
    order.push(...next);
    frontier = next.filter(s => !isUI(s >> 4));
  }
  return { parent, depth, order };
}
function pathTo(res, s) {
  const steps = [];
  let cur = s, via = null;
  while (cur !== undefined && cur !== null) {
    const p = res.parent.get(cur);
    steps.push({ state: cur, via });
    if (!p) break;
    via = { ei: p[1], dir: p[2] };
    cur = p[0];
  }
  // steps go target -> start; each step's `via` is the edge to the previous (closer-to-target) step
  return steps;
}
// render a chain oriented seed -> ui. `arrows`: per hop, the edge and whether it points seed->ui ('->') or ui->seed ('<-')
function renderChain(res, target) {
  const st = pathTo(res, target).reverse(); // start(seed side) -> target
  // after reverse, st[k].via (if set) is the edge between st[k] and st[k-1] in the original (target->start) list,
  // i.e. between st[k] and st[k+1] in this order... recompute directly from parents instead:
  const nodesInOrder = st.map(x => x.state);
  const chain = [];
  for (let k = 0; k < nodesInOrder.length; k++) {
    const s = nodesInOrder[k], i = s >> 4;
    const step = { id: nodeIds[i], kind: nodes[i].kind, file: nodes[i].file, line: nodes[i].line, edge_kind_to_next: null };
    if (k + 1 < nodesInOrder.length) {
      const p = res.parent.get(nodesInOrder[k + 1]); // [s, ei, dir]: dir tells whether the edge goes s->next
      const e = edges[p[1]];
      step.edge_kind_to_next = e.kind; step.dir = p[2]; step.edge_at = `${e.file}:${e.line}`;
    }
    chain.push(step);
  }
  return chain;
}
const chainText = ch => ch.map(s => s.id + (s.edge_kind_to_next ? (s.dir === '->' ? ` -${s.edge_kind_to_next}-> ` : ` <-${s.edge_kind_to_next}- `) : '')).join('');

const KIND_RANK = { ui: 9, preload: 8, ipc: 7, jsfunc: 6, slash: 5, cli: 5, http: 5, rpc: 5, tool: 5, event: 4, cfg: 4, func: 1, method: 1, type: 1, field: 1, var: 1, const: 1, gopkg: 0, claim: 0 };
function farthest(res, phaseOf = () => 0) {
  let best = null, bestKey = null;
  for (const s of res.order) {
    const i = s >> 4;
    const key = [phaseOf(s & 15), KIND_RANK[nk(i)] ?? 0, res.depth.get(s)];
    if (!best || key[0] > bestKey[0] || (key[0] === bestKey[0] && (key[1] > bestKey[1] || (key[1] === bestKey[1] && (key[2] > bestKey[2] || (key[2] === bestKey[2] && cmp(nodeIds[i], nodeIds[best >> 4]) < 0)))))) { best = s; bestKey = key; }
  }
  return best;
}
function pickTargets(res, maxN = 3) {
  const cands = res.order.filter(s => isUI(s >> 4));
  cands.sort((a, b) => res.depth.get(a) - res.depth.get(b) || cmp(nodeIds[a >> 4], nodeIds[b >> 4]) || a - b);
  const seenNode = new Set(); const uniq = [];
  for (const s of cands) if (!seenNode.has(s >> 4)) { seenNode.add(s >> 4); uniq.push(s); }
  // shortest first; then prefer a chain from a seed not covered yet, then a
  // surface not covered yet, then the rest (all in (length, id) order)
  const rootOf = s => { let cur = s; for (;;) { const p = res.parent.get(cur); if (!p) return currentRoot.get(cur >> 4) ?? nodeIds[cur >> 4]; cur = p[0]; } };
  const picked = []; const roots = new Set(); const surf = new Set();
  const take = s => { picked.push(s); roots.add(rootOf(s)); surf.add(surfaceOf(nodeIds[s >> 4])); };
  for (const s of uniq) { if (picked.length >= maxN) break; if (!picked.length || !roots.has(rootOf(s))) take(s); }
  for (const s of uniq) { if (picked.length >= maxN) break; if (!picked.includes(s) && !surf.has(surfaceOf(nodeIds[s >> 4]))) take(s); }
  for (const s of uniq) { if (picked.length >= maxN) break; if (!picked.includes(s)) take(s); }
  picked.sort((a, b) => res.depth.get(a) - res.depth.get(b) || cmp(nodeIds[a >> 4], nodeIds[b >> 4]));
  return picked;
}
function stopInfo(res, phaseOf, reasonFn) {
  const s = farthest(res, phaseOf);
  if (s === null || s === undefined) return { stopped_at: null, visited: 0, reason: 'no start node in the graph' };
  const i = s >> 4;
  const atLimit = res.depth.get(s) >= MAX_DEPTH;
  return { stopped_at: { id: nodeIds[i], kind: nk(i), file: nodes[i].file, line: nodes[i].line }, depth: res.depth.get(s), visited: res.order.length, reason: atLimit ? `depth limit ${MAX_DEPTH} reached at ${nodeIds[i]}` : reasonFn(s), path: chainText(renderChain(res, s)) };
}

// (a) entry chain: callers up to a ui node
function entryChains(starts) {
  const res = bfs(starts.map(i => i * 16), s => {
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
  const targets = pickTargets(res);
  return {
    chains: targets.map(t => renderChain(res, t)),
    stop: targets.length ? null : stopInfo(res, () => 0, s => {
      const i = s >> 4, id = nodeIds[i], k = nk(i);
      if (k === 'tool') return `${id} is an agent tool: the model calls it at runtime, so no static caller reaches a UI`;
      if (['rpc', 'cli', 'http', 'slash'].includes(k)) return `${id} has no caller in the desktop or TUI graph`;
      if (k === 'preload' || k === 'ipc') return `${id} has no renderer caller bound to a UI element`;
      if (k === 'jsfunc') return `no UI element binds to ${id} or any of its callers`;
      if (k === 'cfg') return `${id} is not referenced by code that a UI reaches`;
      return `no rpc/http/cli/slash/ipc registration reaches ${id}`;
    }),
  };
}

// (b) config chain. subs: 0..3 forward uses depth from seed; 4 cfg key; 5 caller walk (entry rules)
function configChains(starts, seedPkgs) {
  const readsCfg = i => { const r = []; for (const ei of inn[i]) if (EK[ei] === KC.reads_cfg) r.push(ei); return r; };
  const initial = [];
  for (const i of starts) initial.push(nk(i) === 'cfg' ? i * 16 + 4 : i * 16 + 0);
  const res = bfs(initial, s => {
    const i = s >> 4, sub = s & 15, r = [];
    if (sub <= 3) {
      // a field read from a cfg key: hop to the key
      for (const ei of readsCfg(i)) r.push([EF[ei] * 16 + 4, ei, '<-']);
      const expandHere = sub === 0 || seedPkgs.has(pkgOf(nodeIds[i]));
      if (sub < 3 && expandHere) for (const ei of out[i]) {
        if (EK[ei] !== KC.uses && EK[ei] !== KC.registers && EK[ei] !== KC.dispatch) continue;
        if (skipEdge(ei)) continue;
        const t = ET[ei], tid = nodeIds[t];
        if (seedPkgs.has(pkgOf(tid)) || nk(t) === 'field') r.push([t * 16 + sub + 1, ei, '->']);
      }
    } else if (sub === 4) {
      // writers of the key (any side), or Go code naming the key (exclusives catalogue);
      // frontend key tables that only validate a key are references, not writes
      for (const ei of inn[i]) if ((EK[ei] === KC.writes_cfg || (EK[ei] === KC.uses && nodeIds[EF[ei]].startsWith('go:'))) && dispatcher[EF[ei]] === 0) r.push([EF[ei] * 16 + 5, ei, '<-']);
    } else if (sub === 5) {
      for (const ei of inn[i]) if (revOK(ei)) r.push([EF[ei] * 16 + 5, ei, '<-']);
    }
    return r;
  });
  const targets = pickTargets(res);
  const phase = sub => (sub <= 3 ? 0 : sub === 4 ? 1 : 2);
  return {
    chains: targets.map(t => renderChain(res, t)),
    stop: targets.length ? null : stopInfo(res, phase, s => {
      const i = s >> 4, sub = s & 15, id = nodeIds[i];
      if (sub <= 3) return 'no config field (a Go field some cfg key reads_cfg) within 3 uses of the seed';
      if (sub === 4) return `${id} has no frontend writer and no code a UI reaches references it`;
      return `cfg reached, but no UI element reaches ${id} (writer/caller walk stopped)`;
    }),
  };
}

// (c) output chain. subs: 0..3 forward from seed; 6 event; 8..11 listener forward depth; target ui
function outputChains(starts) {
  const initial = starts.map(i => (nk(i) === 'event' ? i * 16 + 6 : i * 16));
  const res = bfs(initial, s => {
    const i = s >> 4, sub = s & 15, r = [];
    if (sub <= 3 || (sub >= 8 && sub <= 11)) {
      for (const ei of out[i]) if (EK[ei] === KC.emits && nk(ET[ei]) === 'event') r.push([ET[ei] * 16 + 6, ei, '->']);
      if (sub >= 8) for (const ei of out[i]) if (EK[ei] === KC.renders) r.push([ET[ei] * 16 + 12, ei, '->']);
      const lim = sub <= 3 ? 3 : 11;
      if (sub < lim) for (const ei of out[i]) {
        if (skipEdge(ei)) continue;
        if (EK[ei] === KC.uses || EK[ei] === KC.registers || EK[ei] === KC.dispatch || (sub >= 8 && EK[ei] === KC.invokes)) {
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
  const targets = pickTargets(res);
  const phase = sub => (sub <= 3 ? 0 : sub === 6 ? 1 : sub >= 8 && sub <= 11 ? 2 : 3);
  return {
    chains: targets.map(t => renderChain(res, t)),
    stop: targets.length ? null : stopInfo(res, phase, s => {
      const i = s >> 4, sub = s & 15, id = nodeIds[i];
      if (sub <= 3) return 'no event emitted by the seed or code it calls within 3 hops';
      if (sub === 6) return `${id} is emitted but has no listener`;
      return `listener ${id} renders no UI element within 3 calls`;
    }),
  };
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
  if (['cli', 'slash', 'http'].includes(k) && !neighbours(i, 'in', ['invokes']).some(x => isFrontOrSlash(nodeIds[x.n]))) r.push(`${id} has no desktop/TUI caller`);
  return r;
}
const TOOL_EXEC = `go:${MODULE}/internal/tools.Tool.Execute`;
let currentRoot = new Map(); // start node -> the seed id it came from (per feature)
const chainOut = [];
const ownerStarts = []; // per feature, start node list (for coverage)
let featNoChain = 0;
const chainTypeCounts = { entry: 0, config: 0, output: 0 };
for (const f of features) {
  const seeds = uniqSorted(f.seeds || []);
  const present = seeds.filter(s => idx.has(s));
  const missing = seeds.filter(s => !idx.has(s)).map(s => {
    const c = s.indexOf(':'); const tail = s.slice(c + 1).replace(/^(desktop|tui|gateway|core):/, '');
    return { id: s, did_you_mean: (byName.get(tail) || []).slice(0, 5) };
  });
  const allIdx = uniqSorted(present).map(s => idx.get(s));
  // ui seeds are curated evidence; chains start from the other seeds so that a
  // ui seed does not hide whether the code is actually wired to a UI
  const uiSeeds = allIdx.filter(i => isUI(i)).map(i => nodeIds[i]);
  const startIdx = allIdx.filter(i => !isUI(i));
  currentRoot = new Map();
  for (const i of startIdx) for (const x of expandSeed(i)) if (!currentRoot.has(x)) currentRoot.set(x, nodeIds[i]);
  const starts = [...currentRoot.keys()].sort((a, b) => a - b);
  ownerStarts.push([...new Set([...starts, ...allIdx.filter(i => isUI(i))])].sort((a, b) => a - b));
  const issues = allIdx.flatMap(seedIssues);
  const entry = { id: f.id, name: f.name, tier: f.tier, category: f.category, seeds, seeds_missing: missing.length ? missing : undefined, ui_seeds: uiSeeds.length ? uiSeeds : undefined, seed_issues: issues.length ? issues : undefined };
  if (!starts.length) {
    entry.ui = uiSeeds.length ? uiSeeds : '??';
    entry.ui_evidence = uiSeeds.length ? 'curated' : 'none';
    const why = uiSeeds.length ? 'only ui seeds: nothing to chain from' : seeds.length ? 'no seed resolves to a graph node' : 'no seeds in features.json';
    entry.tried = { entry: { reason: why }, config: { reason: why }, output: { reason: why } };
    if (!uiSeeds.length) featNoChain++;
    chainOut.push(entry); continue;
  }
  const seedPkgs = new Set();
  for (const i of startIdx) {
    const p = pkgOf(nodeIds[i]); if (p) seedPkgs.add(p);
    if (!nodeIds[i].startsWith('go:') && !nodeIds[i].startsWith('gopkg:')) for (const x of neighbours(i, 'out', ['registers'])) { const q = pkgOf(nodeIds[x.n]); if (q) seedPkgs.add(q); }
  }
  const a = entryChains(starts), b = configChains(starts, seedPkgs), c = outputChains(starts);
  const chains = {}; const tried = {};
  for (const [name, r] of [['entry', a], ['config', b], ['output', c]]) {
    if (r.chains.length) {
      chains[name] = r.chains.map(ch => {
        const root = currentRoot.get(idx.get(ch[0].id)) ?? ch[0].id;
        const c = { length: ch.length - 1, ui: ch[ch.length - 1].id, from_seed: root, seed_scope: root.startsWith('gopkg:') ? 'package' : undefined, text: chainText(ch), steps: ch };
        const weak = [];
        if (c.seed_scope === 'package') weak.push('seed is a whole package');
        for (let k = 0; k < ch.length; k++) {
          const st = ch[k], n = merged.get(st.id);
          if ((st.kind === 'http' || st.kind === 'rpc') && Array.isArray(n.pkgs) && n.pkgs.length > 1) weak.push(`${st.id} is registered in ${n.pkgs.length} packages (${n.pkgs.join(', ')})`);
          if (st.id === TOOL_EXEC) weak.push('agent tool: reached only through the agent loop (tools.Tool.Execute dispatch)');
          if (k + 1 < ch.length && st.edge_kind_to_next === 'renders' && st.dir === '->' && name === 'entry') weak.push('component-render: the function renders its own TUI component');
        }
        if (name === 'output') {
          // wire-mapped: the event was reached through a Go enum -> wire-name mapping (agent.EventDone -> done);
          // name-only: a Go literal and a JS listener share the name, which may be another protocol (ACP, Electron, Slack)
          c.event_join = ch.some((st, k) => st.kind === 'event' && k + 1 < ch.length && ch[k + 1].kind === 'event') ? 'wire-mapped' : 'name-only';
          if (c.event_join === 'name-only') weak.push('event joined by name only (the name may belong to another protocol)');
        }
        if (weak.length) c.weak_links = uniqSorted(weak);
        return c;
      });
      chainTypeCounts[name]++;
    }
    else tried[name] = r.stop;
  }
  const derived = uniqSorted(Object.values(chains).flatMap(l => l.map(x => x.ui)));
  const uis = uniqSorted([...derived, ...uiSeeds]);
  entry.ui = uis.length ? uis : '??';
  entry.ui_evidence = derived.length && uiSeeds.length ? 'derived+curated' : derived.length ? 'derived' : uiSeeds.length ? 'curated' : 'none';
  // direct: at least one chain without weak links; weak: every chain has one
  if (derived.length) entry.ui_quality = Object.values(chains).some(l => l.some(c => !c.weak_links)) ? 'direct' : 'weak';
  entry.surfaces_reached = uis.length ? uniqSorted(uis.map(surfaceOf)) : undefined;
  entry.chains = Object.keys(chains).length ? chains : undefined;
  entry.tried = Object.keys(tried).length ? tried : undefined;
  if (!uis.length) featNoChain++;
  chainOut.push(entry);
}
const chainsDoc = {
  about: 'Per feature: up to 3 shortest chains from its seeds to ui:* nodes, per chain type (entry: callers up to a UI; config: seed -> Go field <- cfg key <- frontend writer <- UI; output: seed -> event <- listener -> UI). Steps run seed -> UI; dir "->" means the edge points toward the UI end, "<-" means it points back toward the seed. "ui": "??" means no chain of any type; "tried" says where each chain type stopped.',
  rules: { max_depth: MAX_DEPTH, entry_reverse_kinds: ['binds', 'dispatch', 'handles', 'invokes', 'registers', 'uses'], config_forward: 'uses/registers/dispatch, depth <= 3, expanding only inside the seed packages (fields of any package may be entered)', output_forward: 'uses/registers/dispatch depth <= 3 to an emits edge; listener side uses/invokes depth <= 3 to a renders edge', skip: 'js:?unresolved placeholder nodes are never traversed; gopkg seeds expand to every declaration in the package' },
  summary: { features: features.length, with_ui: features.length - featNoChain, flagged_unmapped: featNoChain, ui_evidence: countBy(chainOut, x => x.ui_evidence), ui_quality: countBy(chainOut.filter(x => x.ui_quality), x => x.ui_quality), features_with_chain_type: chainTypeCounts, features_with_missing_seeds: chainOut.filter(x => x.seeds_missing).length },
  features: chainOut,
};
const chainsBytes = writeJSON(path.join(OUT, 'chains.json'), chainsDoc, ['features']);
log(`build: chains.json bytes=${chainsBytes}`, JSON.stringify(chainsDoc.summary));

// ---------------------------------------------------------------- 4. coverage
const COV_FWD = kindSet(['uses', 'dispatch', 'registers', 'binds', 'invokes', 'handles']);
const reachCount = new Int32Array(N);
const reachers = Array.from({ length: N }, () => null);
features.forEach((f, fi) => {
  const seen = new Uint8Array(N); const stack = [];
  for (const s of ownerStarts[fi]) { seen[s] = 1; stack.push(s); }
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
const covNodes = {}; const byPkg = {};
const totals = { symbols: 0, owned: 0, shared: 0, orphan: 0 };
for (let i = 0; i < N; i++) {
  const id = nodeIds[i];
  const isSym = (id.startsWith('go:') && GO_SYM.has(nk(i))) || (id.startsWith('js:') && !isUnresolved(i));
  if (!isSym) continue;
  totals.symbols++;
  const p = id.startsWith('go:') ? relPkg(pkgOf(id)) : pkgOf(id);
  const bp = (byPkg[p] ||= { symbols: 0, owned: 0, shared: 0, orphan: 0 });
  bp.symbols++;
  if (reachCount[i] === 0) { covNodes[id] = '??'; bp.orphan++; totals.orphan++; }
  else if (reachCount[i] > shareLimit) { covNodes[id] = `shared:${reachCount[i]}`; bp.shared++; totals.shared++; }
  else { covNodes[id] = reachers[i].map(fi => features[fi].id); bp.owned++; totals.owned++; }
}
const perFeature = {};
features.forEach((f, fi) => { perFeature[f.id] = { start_nodes: ownerStarts[fi].length, owns: 0 }; });
for (let i = 0; i < N; i++) if (reachers[i] && reachCount[i] <= shareLimit) for (const fi of reachers[i]) {
  const id = nodeIds[i]; if ((id.startsWith('go:') && GO_SYM.has(nk(i))) || (id.startsWith('js:') && !isUnresolved(i))) perFeature[features[fi].id].owns++;
}
const covBytes = writeJSON(path.join(OUT, 'coverage.json'), {
  about: 'Per go/js symbol: the features whose seeds reach it forward (uses/dispatch/registers, plus binds/invokes/handles so frontend seeds reach code), "shared:<n>" when more than 25% of features reach it, "??" when no feature does (orphan).',
  rules: { forward_kinds: ['binds', 'dispatch', 'handles', 'invokes', 'registers', 'uses'], shared_when_reached_by_more_than: shareLimit, features: features.length },
  totals, by_package: byPkg, per_feature: perFeature, nodes: covNodes,
}, ['by_package', 'per_feature', 'nodes']);
log(`build: coverage.json bytes=${covBytes}`, JSON.stringify(totals));
