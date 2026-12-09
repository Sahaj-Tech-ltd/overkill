#!/usr/bin/env node
// viewer.mjs: write docs/featuremap/index.html, one self-contained page (inline CSS
// and JS, no network) for browsing the feature map.
//
//   node tools/featuremap/viewer.mjs        (run.mjs calls it after report.mjs)
//
// It embeds a compact JSON built only from the generated files (chains, bridges,
// members, coverage, graph) plus the catalog claim text: every feature with its
// chains, tried searches, evidence, history and member counts (top 50 member ids),
// every graph node id with its kind, location and owners (Symbols tab), and the
// bridge breaks (Bridges tab). Go ids drop the module path (go:~/...).
// No clock, sorted inputs: same inputs, same bytes. viewer_check.mjs tests it.
import fs from 'node:fs';
import path from 'node:path';
import { OUT, MODULE, cmp, load, summarize, bridgeGroups, farthest, CHAIN_TYPES } from './fmdata.mjs';

const d = load();
if (!d.graph) { process.stderr.write('viewer: docs/featuremap/graph.json is missing; run node tools/featuremap/run.mjs\n'); process.exit(1); }
const S = summarize(d);
const TOP = 50;

// ------------------------------------------------------------ node table
const nodes = [...d.graph.nodes].sort((a, b) => cmp(a.id, b.id));
const nodeIdx = new Map(nodes.map((n, i) => [n.id, i]));
const kinds = [...new Set(nodes.map(n => n.kind))].sort(cmp);
const kindIdx = new Map(kinds.map((k, i) => [k, i]));
const files = [...new Set(nodes.map(n => n.file || ''))].sort(cmp);
const fileIdx = new Map(files.map((f, i) => [f, i]));
const featIdx = new Map(d.features.map((f, i) => [f.id, i]));

// owners: go/js symbols from coverage.json; other kinds from members.json (owned only)
const owners = new Map(); // node id -> [feature idx] | 'shared:n' | '??'
for (const [id, v] of Object.entries(d.coverage.nodes)) owners.set(id, Array.isArray(v) ? v.map(x => featIdx.get(x)).filter(x => x !== undefined).sort((a, b) => a - b) : v);
const SYMBOL_KINDS = new Set(['func', 'method', 'type', 'field', 'var', 'const', 'jsfunc']);
const memberOf = new Map(d.features.map(f => [f.id, []]));
for (const f of d.features) {
  const m = d.members.features[f.id];
  if (!m) continue;
  for (const [kind, groups] of Object.entries(m.by_kind)) {
    if (SYMBOL_KINDS.has(kind)) continue;
    for (const ids of Object.values(groups)) for (const id of ids) {
      const cur = owners.get(id);
      const arr = Array.isArray(cur) ? cur : [];
      if (!arr.includes(featIdx.get(f.id))) arr.push(featIdx.get(f.id));
      arr.sort((a, b) => a - b);
      owners.set(id, arr);
    }
  }
}
for (const [id, v] of owners) if (Array.isArray(v)) for (const fi of v) memberOf.get(d.features[fi].id).push(id);

// owner sets are deduplicated into a table; -1 means no owner recorded (a non-symbol
// node that is shared or unreached)
const setKey = v => (Array.isArray(v) ? v.join(',') : String(v));
const sets = []; const setIdx = new Map();
const own = nodes.map(n => {
  const v = owners.get(n.id);
  if (v === undefined) return -1;
  const k = setKey(v);
  if (!setIdx.has(k)) { setIdx.set(k, sets.length); sets.push(v); }
  return setIdx.get(k);
});

// ------------------------------------------------------------ features
const KIND_ORDER = ['rpc', 'http', 'cli', 'tool', 'slash', 'cfg', 'ipc', 'preload', 'event', 'ui', 'func', 'method', 'type', 'jsfunc', 'field', 'var', 'const', 'claim'];
const korder = k => { const i = KIND_ORDER.indexOf(k); return i < 0 ? KIND_ORDER.length : i; };
const kindOf = id => { const i = nodeIdx.get(id); return i === undefined ? '' : nodes[i].kind; };
const step = s => [s.id, s.kind, s.file || '', s.line || 0, s.edge_kind_to_next || '', s.dir || '', s.edge_at || ''];

const features = d.features.map(f => {
  const m = d.members.features[f.id] || { by_kind: {}, owns: 0, shared_reached: 0 };
  const byKind = {};
  for (const [k, groups] of Object.entries(m.by_kind)) byKind[k] = Object.values(groups).reduce((a, x) => a + x.length, 0);
  const top = [...memberOf.get(f.id)].sort((a, b) => korder(kindOf(a)) - korder(kindOf(b)) || cmp(a, b)).slice(0, TOP);
  const chains = {};
  for (const t of CHAIN_TYPES) {
    const list = (f.chains || {})[t];
    if (!list || !list.length) continue;
    chains[t] = list.map(c => ({ cost: c.cost, len: c.length, ui: c.ui, seed: c.from_seed, exp: !!c.ends_expected, chat: !!c.via_chat, weak: c.weak_links || [], gen: c.generic ? c.generic.reason : '', join: c.event_join || '', scope: c.seed_scope || '', steps: c.steps.map(step) }));
  }
  const tried = {};
  for (const t of CHAIN_TYPES) {
    const tr = (f.tried || {})[t];
    if (tr) tried[t] = { depth: tr.depth || 0, path: tr.path || '', reason: tr.reason || '', visited: tr.visited || 0, stop: tr.stopped_at ? tr.stopped_at.id : '', cat: tr.category || '', gstop: tr.generic_stop ? tr.generic_stop.id : '' };
  }
  const far = farthest(f);
  return {
    id: f.id, name: f.name, cat: f.category, tier: f.tier, flag: f.flag,
    claim: f.claim, sources: f.sources.map(s => [s.file || '', s.line || 0, s.quote || '']),
    seeds: f.seeds || [], seeds_from: f.seeds_from || '', seed_issues: f.seed_issues || [], seeds_missing: f.seeds_missing || [],
    ue: f.ui_expected || [], uer: f.ui_expected_reached || [], ueu: f.ui_expected_unreached || [], uem: f.ui_expected_missing || [],
    ui: f.ui, st: f.ui_status, ev: f.ui_evidence, q: f.ui_quality || '', surfaces: f.surfaces_reached || [],
    cc: f.claim_check || '', cn: f.claim_note || '', impl: f.implementation || '',
    evidence: (f.evidence || []).map(e => [e.node || '', e.file || '', e.line || 0, e.note || '']),
    hist: (f.history || []).map(h => [h.round || '', h.by || '', h.change || '']),
    overlays: f.overlays || [], nf: !!f.new_feature,
    best: f.best_chain || '', ct: f.chain_text || '', gr: f.generic_reason || '', chains, tried, far: far ? far.type : '',
    mem: { owns: m.owns || 0, shared: m.shared_reached || 0, kinds: byKind, top },
  };
});

const groups = bridgeGroups(d.bridges).map(g => ({ key: g.key, title: g.title, items: g.items.map(x => [x.id, x.detail, x.at]) }));
const byPkg = d.coverage.by_package || {};
const orphans = Object.entries(d.members.orphans).map(([pkg, v]) => [pkg, v.count, byPkg[pkg] ? byPkg[pkg].symbols : 0]).sort((a, b) => b[1] - a[1] || cmp(a[0], b[0]));

const data = {
  module: MODULE, summary: S, features, groups, orphans,
  sym: { kinds, files, sets, id: nodes.map(n => n.id), k: nodes.map(n => kindIdx.get(n.kind)), f: nodes.map(n => fileIdx.get(n.file || '')), l: nodes.map(n => n.line || 0), o: own },
};
const json = JSON.stringify(data).split(MODULE).join('~').replace(/</g, '\\u003c');

// ------------------------------------------------------------ page
const CSS = String.raw`
:root{--bg:#f7f7f5;--panel:#ffffff;--ink:#1d1d1b;--muted:#6b6b66;--line:#e2e1dc;--soft:#f0efea;--accent:#2457c5;--warn:#b4232a;--warn-bg:#fdecec;--ok:#1e7a46;--ok-bg:#e6f4ec;--mid:#8a5a00;--mid-bg:#fbf1dc;--chat:#6b3fa0;--chat-bg:#f1eaf9;--ui:#0b6e79;--ui-bg:#e3f3f4;--sel:#e8eefb}
@media (prefers-color-scheme:dark){:root{--bg:#121212;--panel:#1b1b1b;--ink:#e9e8e4;--muted:#9a9a94;--line:#2e2e2c;--soft:#232322;--accent:#7ea4ff;--warn:#ff8a8a;--warn-bg:#3a1c1c;--ok:#6fd49a;--ok-bg:#17301f;--mid:#f0c060;--mid-bg:#33290f;--chat:#c9a6ff;--chat-bg:#2a2038;--ui:#6fd3dc;--ui-bg:#123033;--sel:#1f2a44}}
*{box-sizing:border-box}html,body{margin:0;height:100%}
body{background:var(--bg);color:var(--ink);font:14px/1.45 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
code,.mono{font-family:ui-monospace,SFMono-Regular,Consolas,"Liberation Mono",monospace;font-size:12.5px;overflow-wrap:anywhere}
header{display:flex;align-items:center;gap:16px;padding:10px 16px;border-bottom:1px solid var(--line);background:var(--panel);position:sticky;top:0;z-index:2}
header h1{font-size:16px;margin:0;font-weight:650}
.tabs{display:flex;gap:4px}.tabs button{border:1px solid var(--line);background:var(--soft);color:var(--ink);padding:5px 12px;border-radius:6px;cursor:pointer;font:inherit}
.tabs button[aria-selected=true]{background:var(--ink);color:var(--panel);border-color:var(--ink)}
.stats{margin-left:auto;color:var(--muted);font-size:12.5px;text-align:right}
main{height:calc(100% - 53px)}.view{height:100%;display:none}.view.on{display:grid}
#features{grid-template-columns:minmax(300px,380px) 1fr}
.left{border-right:1px solid var(--line);display:flex;flex-direction:column;min-height:0;background:var(--panel)}
.filters{padding:10px;display:grid;grid-template-columns:1fr 1fr;gap:6px;border-bottom:1px solid var(--line)}
.filters input[type=search]{grid-column:1/3}
input,select{font:inherit;color:var(--ink);background:var(--bg);border:1px solid var(--line);border-radius:6px;padding:5px 7px;min-width:0}
label.chk{grid-column:1/3;display:flex;gap:6px;align-items:center;color:var(--muted);font-size:13px}
.count{padding:6px 10px;color:var(--muted);font-size:12.5px;border-bottom:1px solid var(--line)}
#flist{overflow:auto;flex:1;list-style:none;margin:0;padding:0}
#flist li{padding:7px 10px;border-bottom:1px solid var(--line);cursor:pointer}
#flist li:hover{background:var(--soft)}#flist li.sel{background:var(--sel)}
#flist .nm{font-weight:560}#flist .sub{display:flex;flex-wrap:wrap;gap:4px;margin-top:3px;align-items:center}
.badge{display:inline-block;font-size:11px;line-height:1;padding:3px 6px;border-radius:4px;background:var(--soft);color:var(--muted);border:1px solid var(--line);white-space:nowrap}
.b-flag{background:var(--warn);color:#fff;border-color:var(--warn);font-weight:700}
.b-bad{background:var(--warn-bg);color:var(--warn);border-color:transparent}
.b-mid{background:var(--mid-bg);color:var(--mid);border-color:transparent}
.b-ok{background:var(--ok-bg);color:var(--ok);border-color:transparent}
.b-chat{background:var(--chat-bg);color:var(--chat);border-color:transparent}
.right{overflow:auto;padding:18px 24px 60px;min-width:0}
.right h2{margin:0 0 2px;font-size:20px}.right h3{font-size:14px;margin:22px 0 8px;text-transform:uppercase;letter-spacing:.04em;color:var(--muted)}
.card{background:var(--panel);border:1px solid var(--line);border-radius:8px;padding:12px 14px;margin:8px 0}
.claim{font-size:15px}.muted{color:var(--muted)}.small{font-size:12.5px}
ul.plain{list-style:none;margin:0;padding:0}ul.plain li{padding:2px 0}
.grid2{display:grid;grid-template-columns:1fr 1fr;gap:12px}
.chainhead{display:flex;flex-wrap:wrap;gap:6px;align-items:center;margin-bottom:8px}
.chain{display:flex;flex-direction:column;align-items:stretch;max-width:860px}
.step{border:1px solid var(--line);border-radius:7px;padding:7px 10px;background:var(--bg);display:grid;grid-template-columns:auto 1fr;gap:2px 10px;align-items:baseline}
.step .k{font-size:11px;color:var(--muted);text-transform:uppercase;letter-spacing:.03em;min-width:56px}
.step .loc{grid-column:2;font-size:12px;color:var(--muted)}
.step.seed{border-left:4px solid var(--accent)}.step.uiend{border-left:4px solid var(--ui);background:var(--ui-bg)}
.step.term{border:2px dashed var(--warn);background:var(--warn-bg);color:var(--warn)}
.step.term .k{color:var(--warn);font-weight:700}
.edge{margin-left:22px;padding:3px 0 3px 14px;border-left:2px solid var(--line);font-size:12px;color:var(--muted)}
.edge b{color:var(--ink);font-weight:600}
table{border-collapse:collapse;width:100%}td,th{border-bottom:1px solid var(--line);padding:5px 8px;text-align:left;vertical-align:top}th{font-size:12px;color:var(--muted);font-weight:600}
.bar{display:grid;grid-template-columns:90px 1fr 60px;gap:8px;align-items:center;font-size:12.5px;padding:2px 0}
.bar i{display:block;height:8px;background:var(--accent);border-radius:3px;opacity:.75}
details{margin:6px 0}summary{cursor:pointer}
.pad{padding:16px 24px;overflow:auto}
#symbols,#bridges{grid-template-columns:1fr}
.symbar{display:flex;gap:8px;align-items:center;margin-bottom:12px}.symbar input{flex:1;max-width:720px;font-family:ui-monospace,Consolas,monospace}
a.fl{color:var(--accent);cursor:pointer;text-decoration:none}a.fl:hover{text-decoration:underline}
.empty{color:var(--muted);padding:30px 0}
`;

const JS = String.raw`
const D = JSON.parse(document.getElementById('fm-data').textContent);
const F = D.features, SY = D.sym;
const $ = s => document.querySelector(s);
function h(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  if (attrs) for (const [k, v] of Object.entries(attrs)) { if (v == null || v === false) continue; if (k === 'class') e.className = v; else if (k.startsWith('on')) e.addEventListener(k.slice(2), v); else e.setAttribute(k, v === true ? '' : v); }
  for (const k of kids.flat(Infinity)) if (k != null && k !== false) e.append(k.nodeType ? k : String(k));
  return e;
}
const badge = (t, cls) => h('span', { class: 'badge ' + (cls || '') }, t);
const loc = (f, l) => (f ? (l ? f + ':' + l : f) : '');
const symIndex = new Map(SY.id.map((id, i) => [id, i]));
const symLoc = id => { const i = symIndex.get(id); return i === undefined ? '' : loc(SY.files[SY.f[i]], SY.l[i]); };
const symKind = id => { const i = symIndex.get(id); return i === undefined ? '' : SY.kinds[SY.k[i]]; };
const statusCls = { confirmed: 'b-ok', derived: 'b-ok', generic: 'b-mid', via_chat: 'b-chat', claimed_only: 'b-bad', '??': 'b-bad' };
const ccCls = { matches: 'b-ok', partial: 'b-mid', contradicts: 'b-bad' };
const implCls = { real: 'b-ok', partial: 'b-mid', stub: 'b-bad', missing: 'b-bad' };

// ---------------------------------------------------------- header + tabs
const S = D.summary;
$('#stats').textContent = S.features + ' features, ' + S.flagged + ' flagged ??, ' + S.exclusives + ' exclusives, ' + S.graph_nodes + ' nodes, ' + S.graph_edges + ' edges';
function tab(name) {
  for (const b of document.querySelectorAll('.tabs button')) b.setAttribute('aria-selected', b.dataset.tab === name);
  for (const v of document.querySelectorAll('.view')) v.classList.toggle('on', v.id === name);
}
for (const b of document.querySelectorAll('.tabs button')) b.addEventListener('click', () => { tab(b.dataset.tab); if (b.dataset.tab !== 'features') history.replaceState(null, '', '#' + b.dataset.tab); });

// ---------------------------------------------------------- feature list
const FILTERS = [['tier', 'tier'], ['cat', 'category'], ['st', 'ui_status'], ['cc', 'claim_check'], ['impl', 'implementation']];
const fwrap = $('#filters');
for (const [key, label] of FILTERS) {
  const vals = [...new Set(F.map(f => f[key] || ''))].sort();
  const sel = h('select', { id: 'f-' + key, 'aria-label': label }, h('option', { value: '' }, label + ': all'), vals.map(v => h('option', { value: v }, v + ' (' + F.filter(f => (f[key] || '') === v).length + ')')));
  sel.addEventListener('change', renderList);
  fwrap.append(sel);
}
const onlyFlag = h('input', { type: 'checkbox', id: 'f-flag' }); onlyFlag.addEventListener('change', renderList);
fwrap.append(h('label', { class: 'chk' }, onlyFlag, 'only ?? / ??claimed (' + S.flagged + ')'));
$('#q').addEventListener('input', renderList);
let current = null;
function renderList() {
  const q = $('#q').value.trim().toLowerCase();
  const want = Object.fromEntries(FILTERS.map(([k]) => [k, $('#f-' + k).value]));
  const list = F.filter(f => (!q || (f.id + ' ' + f.name + ' ' + f.claim).toLowerCase().includes(q)) && FILTERS.every(([k]) => !want[k] || (f[k] || '') === want[k]) && (!onlyFlag.checked || f.flag));
  $('#fcount').textContent = list.length + ' of ' + F.length + ' features';
  const ul = $('#flist'); ul.replaceChildren();
  for (const f of list) {
    const li = h('li', { class: f.id === current ? 'sel' : '', 'data-id': f.id, onclick: () => show(f.id) },
      h('div', { class: 'nm' }, f.name),
      h('div', { class: 'sub' }, f.flag ? badge(f.flag, 'b-flag') : null, badge(f.st, statusCls[f.st]), badge(f.tier),
        f.impl && f.impl !== 'real' ? badge(f.impl, implCls[f.impl]) : null, f.cc && f.cc !== 'matches' ? badge(f.cc, ccCls[f.cc]) : null,
        h('code', { class: 'muted' }, f.id)));
    ul.append(li);
  }
}

// ---------------------------------------------------------- chain diagram
function stepBox(id, kind, file, line, cls) {
  return h('div', { class: 'step ' + (cls || '') }, h('span', { class: 'k' }, kind || symKind(id) || 'node'), h('code', null, id), h('span', { class: 'loc mono' }, loc(file, line) || symLoc(id) || ''));
}
function edgeRow(kind, dir, at) {
  const arrow = dir === '<-' ? '↑' : '↓';
  return h('div', { class: 'edge' }, arrow + ' ', h('b', null, kind), dir === '<-' ? ' (points back toward the seed)' : '', at ? h('span', { class: 'mono' }, '  edge at ' + at) : null);
}
function chainView(c) {
  const box = h('div', { class: 'chain' });
  c.steps.forEach((s, i) => {
    const [id, kind, file, line, edge, dir, at] = s;
    box.append(stepBox(id, kind, file, line, i === 0 ? 'seed' : (i === c.steps.length - 1 && kind === 'ui' ? 'uiend' : '')));
    if (i < c.steps.length - 1) box.append(edgeRow(edge, dir, at));
  });
  if (!c.steps.length || c.steps[c.steps.length - 1][1] !== 'ui') box.append(h('div', { class: 'step term' }, h('span', { class: 'k' }, '??'), h('span', null, 'no UI element at the end of this chain')));
  return box;
}
// tried paths are text: "a <-uses- b -emits-> c"; draw them with a ?? terminal box
function triedView(t) {
  const parts = t.path.split(/ (<-[a-z_]+-|-[a-z_]+->) /);
  const box = h('div', { class: 'chain' });
  for (let i = 0; i < parts.length; i += 2) {
    box.append(stepBox(parts[i], '', '', 0, i === 0 ? 'seed' : ''));
    if (i + 1 < parts.length) { const tok = parts[i + 1]; const back = tok.startsWith('<-'); box.append(edgeRow(tok.replace(/^<-|-$|^-|->$/g, ''), back ? '<-' : '->', '')); }
  }
  box.append(h('div', { class: 'step term' }, h('span', { class: 'k' }, '??'), h('span', null, t.reason + (t.stop && t.stop !== parts[parts.length - 1] ? ' (stopped at ' + t.stop + ')' : ''))));
  return box;
}
const idList = (ids, mark) => ids.length ? h('ul', { class: 'plain' }, ids.map(id => h('li', null, mark ? mark(id) : null, h('code', null, id), ' ', h('span', { class: 'muted small mono' }, symLoc(id))))) : h('div', { class: 'muted small' }, 'none');

// ---------------------------------------------------------- feature detail
function show(id, push = true) {
  const f = F.find(x => x.id === id); if (!f) return;
  current = id;
  for (const li of document.querySelectorAll('#flist li')) li.classList.toggle('sel', li.dataset.id === id);
  if (push) history.replaceState(null, '', '#f=' + encodeURIComponent(id));
  tab('features');
  const R = $('#detail'); R.replaceChildren(); R.scrollTop = 0;
  R.append(h('h2', null, f.name, ' ', f.flag ? badge(f.flag, 'b-flag') : null), h('code', { class: 'muted' }, f.id),
    h('div', { class: 'chainhead', style: 'margin-top:8px' }, badge('tier ' + f.tier), badge(f.cat), badge('ui ' + f.st, statusCls[f.st]), badge('evidence ' + f.ev), f.q ? badge('quality ' + f.q) : null,
      f.impl ? badge('impl ' + f.impl, implCls[f.impl]) : null, f.cc ? badge('claim ' + f.cc, ccCls[f.cc]) : null, f.nf ? badge('new feature') : null));

  R.append(h('h3', null, 'Claim'), h('div', { class: 'card' }, h('div', { class: 'claim' }, f.claim || '(no claim)'),
    f.sources.length ? h('ul', { class: 'plain small', style: 'margin-top:8px' }, f.sources.map(s => h('li', null, h('code', null, loc(s[0], s[1])), ' ', h('span', { class: 'muted' }, s[2])))) : null,
    f.cn ? h('div', { style: 'margin-top:10px' }, h('b', null, 'What the code does: '), f.cn) : null));

  R.append(h('h3', null, 'Seeds'), h('div', { class: 'card' }, idList(f.seeds),
    f.seeds_from ? h('div', { class: 'muted small', style: 'margin-top:6px' }, 'seeds from ' + f.seeds_from) : null,
    f.seed_issues.length ? h('div', { class: 'small', style: 'margin-top:6px' }, h('b', null, 'Seed issues: '), f.seed_issues.join('; ')) : null,
    f.seeds_missing.length ? h('div', { class: 'small' }, h('b', null, 'Missing seeds: '), JSON.stringify(f.seeds_missing)) : null));

  const reached = new Set(f.uer);
  R.append(h('h3', null, 'UI: expected vs derived'), h('div', { class: 'grid2' },
    h('div', { class: 'card' }, h('div', { class: 'small muted' }, 'ui_expected (curated)'), idList(f.ue, id => badge(reached.has(id) ? 'reached' : (f.uem.includes(id) ? 'not in graph' : 'unreached'), reached.has(id) ? 'b-ok' : 'b-bad'))),
    h('div', { class: 'card' }, h('div', { class: 'small muted' }, 'derived UI ends'), Array.isArray(f.ui) ? idList(f.ui) : h('div', null, badge(f.ui, 'b-flag'), ' no chain reaches a UI element'),
      f.surfaces.length ? h('div', { class: 'small muted', style: 'margin-top:6px' }, 'surfaces: ' + f.surfaces.join(', ')) : null)));

  R.append(h('h3', null, 'Chains'));
  if (f.ct) R.append(h('div', { class: 'small muted' }, 'best: ' + f.best));
  if (f.gr) R.append(h('div', { class: 'small' }, h('b', null, 'generic: '), f.gr));
  let any = false;
  for (const t of ['entry', 'config', 'output']) {
    const list = f.chains[t]; if (!list) continue; any = true;
    list.forEach((c, i) => {
      const isBest = f.best === t + '[' + i + ']';
      R.append(h('div', { class: 'card' }, h('div', { class: 'chainhead' }, h('b', null, t + '[' + i + ']'), isBest ? badge('best', 'b-ok') : null, c.exp ? badge('ends at expected UI', 'b-ok') : null,
        c.chat ? badge('via chat', 'b-chat') : null, c.gen ? badge('generic UI end', 'b-mid') : null, c.join ? badge('event join ' + c.join) : null, badge('cost ' + c.cost), badge(c.len + ' hops'),
        c.weak.map(w => badge('weak: ' + w, 'b-mid'))), c.gen ? h('div', { class: 'small muted' }, c.gen) : null, chainView(c)));
    });
  }
  const triedTypes = Object.keys(f.tried);
  if (!any) R.append(h('div', { class: 'card' }, h('div', null, badge(f.flag || '??', 'b-flag'), ' No chain reaches a UI element. Where each search stopped (deepest first):')));
  const order = triedTypes.sort((a, b) => f.tried[b].depth - f.tried[a].depth || ['entry', 'config', 'output'].indexOf(a) - ['entry', 'config', 'output'].indexOf(b));
  for (const t of order) {
    const tr = f.tried[t];
    const body = h('div', { class: 'card' }, h('div', { class: 'chainhead' }, h('b', null, t), badge('depth ' + tr.depth), badge('visited ' + tr.visited), tr.cat ? badge(tr.cat, 'b-flag') : null, t === f.far ? badge('farthest', 'b-mid') : null), triedView(tr),
      tr.gstop ? h('div', { class: 'small muted', style: 'margin-top:6px' }, 'the generic climb past this stop ended at ', h('code', null, tr.gstop)) : null);
    R.append(any ? h('details', null, h('summary', { class: 'muted small' }, 'no ' + t + ' chain: ' + tr.reason), body) : body);
  }

  R.append(h('h3', null, 'Evidence'), f.evidence.length ? h('div', { class: 'card' }, h('table', null, h('tr', null, h('th', null, 'node'), h('th', null, 'file:line'), h('th', null, 'note')),
    f.evidence.map(e => h('tr', null, h('td', null, h('code', null, e[0])), h('td', null, h('code', null, loc(e[1], e[2]))), h('td', null, e[3]))))) : h('div', { class: 'muted small' }, 'none'));

  R.append(h('h3', null, 'History'), h('div', { class: 'card' }, h('table', null, h('tr', null, h('th', null, 'round'), h('th', null, 'by'), h('th', null, 'change')),
    f.hist.map(x => h('tr', null, h('td', null, x[0]), h('td', null, h('code', null, x[1])), h('td', null, x[2]))))),
    h('div', { class: 'muted small' }, 'overlays: ' + (f.overlays.join(', ') || 'none')));

  const kinds = Object.entries(f.mem.kinds).sort((a, b) => b[1] - a[1] || (a[0] < b[0] ? -1 : 1));
  const max = Math.max(1, ...kinds.map(k => k[1]));
  R.append(h('h3', null, 'Members'), h('div', { class: 'card' }, h('div', { class: 'small', style: 'margin-bottom:6px' }, 'owns ' + f.mem.owns + ' nodes; reaches ' + f.mem.shared + ' shared nodes'),
    kinds.map(([k, n]) => h('div', { class: 'bar' }, h('span', null, k), h('i', { style: 'width:' + Math.max(2, Math.round(100 * n / max)) + '%' }), h('span', { class: 'mono' }, String(n)))),
    h('details', null, h('summary', { class: 'small' }, 'top ' + f.mem.top.length + ' member ids (entry points first)'), idList(f.mem.top))));
}

// ---------------------------------------------------------- symbols
const fname = i => F[i].id;
function owner(i) {
  const o = SY.o[i]; if (o < 0) return h('span', { class: 'muted' }, 'no owner recorded (bridge/UI node that is shared or unreached)');
  const v = SY.sets[o];
  if (v === '??') return badge('?? orphan', 'b-flag');
  if (typeof v === 'string') return badge(v.replace('shared:', 'shared by ') + ' features', 'b-mid');
  return h('span', null, v.map((fi, j) => [j ? ', ' : '', h('a', { class: 'fl', onclick: () => show(fname(fi)) }, fname(fi))]));
}
function symSearch() {
  let q = $('#sq').value.trim(); const out = $('#sres'); out.replaceChildren();
  if (!q) { out.append(h('div', { class: 'empty' }, SY.id.length + ' nodes. Type an id or a name (go ids use ~ for ' + D.module + ').')); return; }
  q = q.split(D.module).join('~');
  const ql = q.toLowerCase(); const hits = []; const ex = symIndex.get(q); if (ex !== undefined) hits.push(ex);
  for (let i = 0; i < SY.id.length && hits.length < 300; i++) if (i !== ex && SY.id[i].toLowerCase().includes(ql)) hits.push(i);
  const total = hits.length >= 300 ? '300+' : String(hits.length);
  out.append(h('div', { class: 'muted small', style: 'margin-bottom:6px' }, total + ' matches' + (hits.length >= 300 ? ' (first 300)' : '')));
  out.append(h('table', null, h('tr', null, h('th', null, 'node'), h('th', null, 'kind'), h('th', null, 'file:line'), h('th', null, 'owned by')),
    hits.map(i => h('tr', null, h('td', null, h('code', null, SY.id[i])), h('td', null, SY.kinds[SY.k[i]]), h('td', null, h('code', null, loc(SY.files[SY.f[i]], SY.l[i]))), h('td', null, owner(i))))));
}
$('#sq').addEventListener('input', symSearch);

// ---------------------------------------------------------- bridges
function bridges() {
  const B = $('#bres');
  B.append(h('h2', null, 'Bridge breaks'), h('p', { class: 'muted' }, 'From bridges.json: where the Go side and the frontends do not join.'));
  for (const g of D.groups) {
    B.append(h('details', { open: g.items.length && g.items.length <= 60 ? true : null }, h('summary', null, h('b', null, g.title), ' ', badge(String(g.items.length), g.items.length ? 'b-mid' : 'b-ok'), ' ', h('code', { class: 'muted' }, g.key)),
      g.items.length ? h('table', null, h('tr', null, h('th', null, 'id'), h('th', null, 'detail'), h('th', null, 'at')), g.items.map(x => h('tr', null, h('td', null, h('code', null, x[0])), h('td', { class: 'small' }, x[1]), h('td', null, h('code', null, x[2]))))) : h('div', { class: 'muted small' }, 'none')));
  }
  B.append(h('h2', null, 'Orphan packages'), h('table', null, h('tr', null, h('th', null, 'package or file'), h('th', null, 'orphan symbols'), h('th', null, 'symbols')), D.orphans.slice(0, 60).map(o => h('tr', null, h('td', null, h('code', null, o[0])), h('td', null, String(o[1])), h('td', null, String(o[2]))))));
}

// ---------------------------------------------------------- start
renderList(); symSearch(); bridges();
const m = /^#f=(.+)$/.exec(location.hash);
if (m) show(decodeURIComponent(m[1]), false);
else if (location.hash === '#symbols' || location.hash === '#bridges') tab(location.hash.slice(1));
else show((F.find(f => f.flag) || F[0]).id, false);
`;

const html = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>Overkill feature map</title>
<style>${CSS}</style>
</head>
<body>
<header>
<h1>Overkill feature map</h1>
<nav class="tabs" role="tablist">
<button role="tab" data-tab="features" aria-selected="true">Features</button>
<button role="tab" data-tab="symbols" aria-selected="false">Symbols</button>
<button role="tab" data-tab="bridges" aria-selected="false">Bridges</button>
</nav>
<div class="stats" id="stats"></div>
</header>
<main>
<section class="view on" id="features">
<div class="left">
<div class="filters" id="filters"><input type="search" id="q" placeholder="Search features (id, name, claim)" aria-label="Search features"></div>
<div class="count" id="fcount"></div>
<ul id="flist"></ul>
</div>
<div class="right" id="detail"></div>
</section>
<section class="view" id="symbols"><div class="pad"><h2>Symbols</h2><div class="symbar"><input type="search" id="sq" placeholder="node id or name, e.g. Server.handleRPC or rpc:agent.abort" aria-label="Search symbols"></div><div id="sres"></div></div></section>
<section class="view" id="bridges"><div class="pad" id="bres"></div></section>
</main>
<script type="application/json" id="fm-data">${json}</script>
<script>${JS}</script>
</body>
</html>
`;
fs.writeFileSync(path.join(OUT, 'index.html'), html);
process.stderr.write(`viewer: index.html bytes=${Buffer.byteLength(html)} features=${features.length} symbols=${nodes.length} owner_sets=${sets.length}\n`);
