// fmdata.mjs: shared loader for report.mjs, viewer.mjs and viewer_check.mjs.
//
// Reads only generated files (docs/featuremap/{chains,bridges,members,coverage,graph}.json)
// plus the catalog text (claim, sources) from tools/featuremap/features.json and
// mapping/new-features.json, because chains.json does not repeat the claim.
// Every list it returns is sorted or kept in the generated order, and nothing
// reads the clock, so the report and the viewer are byte-identical for the same inputs.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

export const HERE = path.dirname(fileURLToPath(import.meta.url));
export const ROOT = path.resolve(HERE, '..', '..');
export const OUT = path.join(ROOT, 'docs', 'featuremap');
export const MODULE = 'github.com/Sahaj-Tech-ltd/overkill';

export const cmp = (a, b) => (a < b ? -1 : a > b ? 1 : 0); // code-unit order, never locale
// Go ids lose the module path: go:github.com/Sahaj-Tech-ltd/overkill/internal/api.X -> go:~/internal/api.X
export const short = s => (typeof s === 'string' ? s.split(MODULE).join('~') : s);
export const loc = (file, line) => (file ? (line ? `${file}:${line}` : file) : '');

const readJSON = f => JSON.parse(fs.readFileSync(f, 'utf8'));
function readEntries(f) {
  if (!fs.existsSync(f)) return [];
  const d = readJSON(f);
  if (Array.isArray(d)) return d;
  if (Array.isArray(d.features)) return d.features;
  if (Array.isArray(d.entries)) return d.entries;
  return Object.entries(d).map(([id, v]) => ({ id, ...v }));
}

export const CHAIN_TYPES = ['entry', 'config', 'output'];
export const FLAG_STATUSES = ['??', 'claimed_only'];

// The point where a feature without a chain stops: the tried entry build.mjs names in
// stop_type (stop node closest to a UI), else the one with the largest depth (ties: entry, config, output).
export function farthest(f) {
  // build.mjs names the search whose stop is closest to a UI (stop_type); older files fall back to depth
  if (f.stop_type && f.tried && f.tried[f.stop_type]) return { type: f.stop_type, ...f.tried[f.stop_type] };
  let best = null;
  for (const t of CHAIN_TYPES) {
    const tr = f.tried && f.tried[t];
    if (!tr) continue;
    if (!best || (tr.depth || 0) > (best.depth || 0)) best = { type: t, ...tr };
  }
  return best;
}

export function flagOf(f) {
  if (f.ui === '??') return '??';
  if (f.ui === '??claimed') return '??claimed';
  return null;
}

// Bridge breaks, one group per bridges.json list. `report` says whether REPORT.md
// lists every item (true) or only counts it (the viewer lists every group).
export function bridgeGroups(b) {
  const g = [];
  const add = (key, title, report, items) => g.push({ key, title, report, items });
  const at = (s) => s || '';
  add('rpc.frontend_calls_without_go_handler', 'RPC methods a frontend calls that have no Go handler', true,
    (b.rpc.frontend_calls_without_go_handler || []).map(x => ({ id: x.id, detail: 'called by ' + (x.frontend_callers || []).join(', '), at: '' })));
  add('rpc.go_handlers_without_any_caller', 'RPC methods with a Go handler and no caller at all', true,
    (b.rpc.go_handlers_without_any_caller || []).map(x => ({ id: x.id, detail: 'handlers: ' + (x.handlers || []).join(', '), at: '' })));
  add('rpc.go_handlers_called_only_by_go', 'RPC methods called only from Go (no frontend caller)', false,
    (b.rpc.go_handlers_called_only_by_go || []).map(x => ({ id: x.id, detail: 'go callers: ' + (x.go_callers || []).join(', '), at: '' })));
  add('cfg.frontend_writes_without_go_field', 'Config keys a frontend writes that no Go field reads', true,
    (b.cfg.frontend_writes_without_go_field || []).map(x => ({ id: x.id, detail: 'writers: ' + (x.writers || []).join(', ') + ((x.go_near_match || []).length ? '; near match: ' + x.go_near_match.join(', ') : ''), at: '' })));
  add('cfg.dynamic_frontend_writes', 'Frontend config writes whose key is runtime data (not joinable)', true,
    (b.cfg.dynamic_frontend_writes || []).map(x => { const m = /^(\S+) (.*) @ (\S+)$/.exec(x); return m ? { id: m[1], detail: m[2], at: m[3] } : { id: x, detail: '', at: '' }; }));
  add('cfg.go_leaf_keys_written_by_neither_frontend', 'Go config keys no frontend writes (TOML only)', false,
    (b.cfg.go_leaf_keys_not_written_by_desktop || []).filter(x => !x.tui_writes).map(x => ({ id: x.id, detail: 'field ' + x.field, at: '' })));
  add('events.emitted_never_listened', 'Events emitted but never listened to', true,
    (b.events.emitted_never_listened || []).map(x => ({ id: x.id, detail: 'emitted by ' + (x.emitted_by || []).join(', '), at: at(x.first_emit) })));
  add('events.listened_never_emitted', 'Events listened to but never emitted (many are Node/Electron/DOM events)', false,
    (b.events.listened_never_emitted || []).map(x => ({ id: x.id, detail: 'listened by ' + (x.listened_by || []).join(', '), at: at(x.first_listen) })));
  add('ipc.preload_apis_without_renderer_caller', 'Preload APIs no renderer code calls', true,
    (b.ipc.preload_apis_without_renderer_caller || []).map(x => ({ id: x.id, detail: 'forwards to ' + (x.forwards_to || []).join(', '), at: at(x.at) })));
  add('ipc.push_channels_broken', 'Push channels with a sender but no listener (or the reverse)', true,
    (b.ipc.push_channels || []).filter(x => !x.ok).map(x => ({ id: x.id, detail: 'emitted by ' + (x.emitted_by || []).join(', ') + '; listened by ' + (x.listened_by || []).join(', '), at: '' })));
  add('ipc.registered_never_invoked', 'IPC channels registered but never invoked', true,
    (b.ipc.registered_never_invoked || []).map(x => (typeof x === 'string' ? { id: x, detail: '', at: '' } : { id: x.id, detail: '', at: at(x.at) })));
  add('ipc.invoked_never_registered', 'IPC channels invoked but never registered', true,
    (b.ipc.invoked_never_registered || []).map(x => (typeof x === 'string' ? { id: x, detail: '', at: '' } : { id: x.id, detail: '', at: at(x.at) })));
  add('edges_to_undeclared_nodes', 'Edges to nodes no source declares (dropped from graph.json)', true,
    ((b.edges_to_undeclared_nodes || {}).edges || []).map(x => ({ id: x.from, detail: `-${x.kind}-> ${x.to} (missing: ${x.missing})`, at: loc(x.file, x.line) })));
  for (const k of ['cli', 'http', 'slash']) {
    add(`${k}.frontend_invokes_without_registration`, `${k.toUpperCase()} calls from a frontend with no registration`, true,
      (b[k].frontend_invokes_without_registration || []).map(x => (typeof x === 'string' ? { id: x, detail: '', at: '' } : { id: x.id, detail: JSON.stringify(x), at: '' })));
    add(`${k}.registered_without_frontend_caller`, `${k.toUpperCase()} registrations with no frontend caller`, false,
      (b[k].registered_without_frontend_caller || []).map(x => (typeof x === 'string' ? { id: x, detail: '', at: '' } : { id: x.id, detail: '', at: '' })));
  }
  return g;
}

export function load({ graph = true } = {}) {
  const chains = readJSON(path.join(OUT, 'chains.json'));
  const bridges = readJSON(path.join(OUT, 'bridges.json'));
  const members = readJSON(path.join(OUT, 'members.json'));
  const coverage = readJSON(path.join(OUT, 'coverage.json'));
  const g = graph && fs.existsSync(path.join(OUT, 'graph.json')) ? readJSON(path.join(OUT, 'graph.json')) : null;

  const catalog = new Map();
  for (const e of readEntries(path.join(HERE, 'features.json'))) catalog.set(e.id, e);
  for (const e of readEntries(path.join(HERE, 'mapping', 'new-features.json'))) if (!catalog.has(e.id)) catalog.set(e.id, e);

  const features = [...chains.features].sort((a, b) => cmp(a.id, b.id)).map(f => {
    const c = catalog.get(f.id) || {};
    return { ...f, claim: c.claim || '', sources: c.sources || [], flag: flagOf(f) };
  });
  return { chains, bridges, members, coverage, graph: g, features };
}

// Summary counts shared by REPORT.md and the viewer (viewer_check.mjs compares them).
export function summarize(d) {
  const count = (key) => { const m = {}; for (const f of d.features) { const v = f[key] === undefined ? '(none)' : String(f[key]); m[v] = (m[v] || 0) + 1; } return Object.fromEntries(Object.entries(m).sort((a, b) => cmp(a[0], b[0]))); };
  const s = d.chains.summary;
  const groups = bridgeGroups(d.bridges);
  return {
    features: d.features.length,
    flagged: d.features.filter(f => f.flag).length,
    flagged_unmapped: d.features.filter(f => f.flag === '??').length,
    flagged_claimed: d.features.filter(f => f.flag === '??claimed').length,
    tier: count('tier'),
    category: count('category'),
    ui_status: count('ui_status'),
    ui_evidence: count('ui_evidence'),
    ui_quality: count('ui_quality'),
    claim_check: count('claim_check'),
    implementation: count('implementation'),
    chain_types: s.features_with_chain_type,
    exclusives: d.features.filter(f => f.tier === 'exclusive').length,
    input_errors: (s.input_errors || []).length,
    input_warnings: (s.input_warnings || []).length,
    mapping_files: (s.mapping || {}).files || [],
    hubs: s.hubs,
    generic_ui_nodes: s.generic_ui_nodes ?? 0,
    generic_limit: (d.chains.rules || {}).generic_limit,
    coverage: d.coverage.totals,
    orphan_packages: Object.keys(d.members.orphans).length,
    graph_nodes: d.graph ? d.graph.nodes.length : null,
    graph_edges: d.graph ? d.graph.edges.length : null,
    bridge_breaks: Object.fromEntries(groups.map(x => [x.key, x.items.length])),
  };
}
