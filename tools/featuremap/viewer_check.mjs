#!/usr/bin/env node
// viewer_check.mjs: test docs/featuremap/index.html without a browser.
//
//   node tools/featuremap/viewer_check.mjs   (run.mjs calls it after viewer.mjs)
//
// 1. Parses the embedded JSON and checks its counts against REPORT.md (summary
//    table, section headers, bridge table, exclusives table) and against chains.json.
// 2. Runs the page script in a small stand-in DOM (node:vm), renders every
//    feature, a few symbol searches and the bridges tab, and fails on any exception.
// 3. Checks the page loads nothing from the network and stays under 6 MB.
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { OUT, load } from './fmdata.mjs';

const fail = []; const ok = [];
const check = (name, got, want) => (String(got) === String(want) ? ok : fail).push(`${name}: got ${got}, want ${want}`);

const html = fs.readFileSync(path.join(OUT, 'index.html'), 'utf8');
const report = fs.readFileSync(path.join(OUT, 'REPORT.md'), 'utf8');
const m = /<script type="application\/json" id="fm-data">([\s\S]*?)<\/script>/.exec(html);
if (!m) { console.error('viewer_check: no embedded JSON'); process.exit(1); }
const D = JSON.parse(m[1]);

// ---------------------------------------------------------------- vs REPORT.md
const row = label => { const r = new RegExp('^\\| ' + label.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + ' \\| (\\S+) \\|$', 'm').exec(report); return r ? r[1] : 'missing'; };
const header = title => { const r = new RegExp('^##+ ' + title.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + ' \\((\\d+)\\)$', 'm').exec(report); return r ? r[1] : 'missing'; };
const F = D.features;
check('features', F.length, row('features'));
check('flagged ??', F.filter(f => f.flag === '??').length, row('flagged ?? (no chain to any UI)'));
check('flagged ??claimed', F.filter(f => f.flag === '??claimed').length, row('flagged ??claimed (UI claimed, no chain)'));
check('exclusives', F.filter(f => f.tier === 'exclusive').length, row('website exclusives'));
check('graph nodes', D.sym.id.length, row('graph nodes'));
check('orphan symbols', D.sym.o.filter(o => o >= 0 && D.sym.sets[o] === '??').length, row('orphan symbols'));
check('orphan packages', D.orphans.length, row('packages/files with orphans'));
check('flagged section', F.filter(f => f.flag).length, header('Features flagged ?? or ??claimed'));
check('via_chat section', F.filter(f => f.st === 'via_chat').length, header('Features reachable only through the chat box (via_chat,').replace('missing', (/via_chat, (\d+)\)/.exec(report) || [])[1]));
check('generic section', F.filter(f => f.st === 'generic').length, (/^## Features reached only through shared runtime \(generic, (\d+)\)$/m.exec(report) || [])[1] || 'missing');
check('contradictions', F.filter(f => f.cc === 'contradicts').length, header('Claim contradictions'));
check('stub or missing', F.filter(f => f.impl === 'stub' || f.impl === 'missing').length, header('Implementation stub or missing'));
check('exclusives section', F.filter(f => f.tier === 'exclusive').length, header('Website exclusives'));
for (const g of D.groups) check('bridge ' + g.key, g.items.length, row(g.title));
const exRows = report.split('## Website exclusives')[1].split('\n').filter(l => l.startsWith('| **'));
check('exclusive rows', exRows.length, F.filter(f => f.tier === 'exclusive').length);
for (const f of F.filter(x => x.tier === 'exclusive')) {
  const r = exRows.find(l => l.startsWith(`| **${f.id}** |`));
  check('exclusive row ' + f.id, r ? r.split(' | ').slice(1, 4).join('/') : 'missing', [f.impl, f.cc, f.st].join('/'));
}
const flaggedRows = report.split('## Features flagged')[1].split('\n## ')[0].split('\n').filter(l => l.startsWith('| **')).map(l => /\*\*(.+?)\*\*/.exec(l)[1]);
check('flagged ids', flaggedRows.join(','), F.filter(f => f.flag).map(f => f.id).join(','));

// ---------------------------------------------------------------- vs chains.json
const d = load({ graph: false });
check('chains features', d.chains.features.length, F.length);
for (const [k, v] of Object.entries(d.chains.summary.ui_status)) check('ui_status ' + k, F.filter(f => f.st === k).length, v);
// build.mjs counts flagged_unmapped as claimed_only + ?? (both have no chain to any UI)
check('flagged_unmapped', F.filter(f => f.flag === '??' || f.flag === '??claimed').length, d.chains.summary.flagged_unmapped);
check('coverage orphan', D.summary.coverage.orphan, d.coverage.totals.orphan);
let chainCount = 0, chainCountSrc = 0;
for (const f of F) for (const l of Object.values(f.chains)) chainCount += l.length;
for (const f of d.chains.features) for (const l of Object.values(f.chains || {})) chainCountSrc += l.length;
check('chains embedded', chainCount, chainCountSrc);
for (const f of F) { const src = d.members.features[f.id]; if (src) check('owns ' + f.id, Object.values(f.mem.kinds).reduce((a, b) => a + b, 0), src.owns); }

// ---------------------------------------------------------------- page safety
check('no external src/href', /\b(src|href)=["']?(https?:)?\/\//i.test(html), false);
check('no fetch/XHR', /\bfetch\(|XMLHttpRequest|import\(/.test(html), false);
check('size under 6 MB', Buffer.byteLength(html) < 6 * 1024 * 1024, true);

// ---------------------------------------------------------------- run the script in a stand-in DOM
const script = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].map(x => x[1]).join('\n');
class El {
  constructor(tag) { this.tagName = tag; this.children = []; this.attrs = {}; this.dataset = {}; this.style = {}; this._text = ''; this.value = ''; this.checked = false; this.nodeType = 1; this.listeners = {}; this.scrollTop = 0;
    this.classList = { set: new Set(), toggle: (c, on) => (on ?? !this.classList.set.has(c)) ? this.classList.set.add(c) : this.classList.set.delete(c), add: c => this.classList.set.add(c), contains: c => this.classList.set.has(c) }; }
  set className(v) { this.classList.set = new Set(String(v).split(/\s+/).filter(Boolean)); } get className() { return [...this.classList.set].join(' '); }
  setAttribute(k, v) { this.attrs[k] = String(v); if (k === 'id') this.id = String(v); if (k.startsWith('data-')) this.dataset[k.slice(5)] = String(v); }
  getAttribute(k) { return this.attrs[k]; }
  addEventListener(t, fn) { (this.listeners[t] ||= []).push(fn); }
  append(...k) { for (const c of k) this.children.push(typeof c === 'string' ? { nodeType: 3, text: c } : c); }
  replaceChildren(...k) { this.children = []; this.append(...k); }
  set textContent(v) { this.children = []; this._text = String(v); } get textContent() { return this._text + this.children.map(c => (c.nodeType === 3 ? c.text : c.textContent)).join(''); }
  *walk() { yield this; for (const c of this.children) if (c.nodeType === 1) yield* c.walk(); }
}
const root = new El('html'); const byId = {};
const mk = (tag, id, attrs = {}) => { const e = new El(tag); if (id) { e.setAttribute('id', id); byId[id] = e; } for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v); root.append(e); return e; };
mk('script', 'fm-data').textContent = m[1];
for (const id of ['stats', 'filters', 'q', 'fcount', 'flist', 'detail', 'sq', 'sres', 'bres']) mk(id === 'q' || id === 'sq' ? 'input' : 'div', id);
const views = ['features', 'symbols', 'bridges'].map(id => mk('section', id));
const tabs = ['features', 'symbols', 'bridges'].map(t => { const b = mk('button', null, { 'data-tab': t }); return b; });
const document = {
  getElementById: id => byId[id] || null,
  createElement: t => new El(t),
  querySelector: s => (s.startsWith('#') ? byId[s.slice(1)] || [...root.walk()].find(e => e.id === s.slice(1)) || null : null),
  querySelectorAll: s => (s === '.tabs button' ? tabs : s === '.view' ? views : s === '#flist li' ? byId.flist.children : []),
};
const loc = { hash: '' };
const ctx = vm.createContext({ document, location: loc, history: { replaceState: (a, b, h) => { loc.hash = h; } }, console });
let runErr = null;
try {
  vm.runInContext(script, ctx, { filename: 'index.html' });
  const show = vm.runInContext('show', ctx);
  for (const f of F) show(f.id);
  check('detail renders', byId.detail.textContent.includes(F[F.length - 1].name), true);
  // a ?? feature draws a ?? terminal box
  const q = F.find(f => f.flag); show(q.id);
  check('?? terminal box', [...byId.detail.walk()].some(e => e.classList.contains('term')), true);
  // filters
  byId.q.value = 'doom'; vm.runInContext('renderList()', ctx);
  check('search filters list', byId.flist.children.length > 0 && byId.flist.children.length < F.length, true);
  byId.q.value = ''; vm.runInContext('renderList()', ctx);
  check('list shows all', byId.flist.children.length, F.length);
  // symbols
  const orphanIdx = D.sym.o.findIndex(o => o >= 0 && D.sym.sets[o] === '??');
  byId.sq.value = D.sym.id[orphanIdx]; vm.runInContext('symSearch()', ctx);
  check('symbol search finds orphan', byId.sres.textContent.includes('?? orphan'), true);
  const ownedIdx = D.sym.o.findIndex(o => o >= 0 && Array.isArray(D.sym.sets[o]));
  byId.sq.value = D.sym.id[ownedIdx]; vm.runInContext('symSearch()', ctx);
  check('symbol search finds owner', byId.sres.textContent.includes(F[D.sym.sets[D.sym.o[ownedIdx]][0]].id), true);
  check('bridges tab renders', byId.bres.textContent.includes(D.groups[0].title), true);
} catch (e) { runErr = e; }
if (runErr) fail.push('page script threw: ' + (runErr.stack || runErr));

process.stderr.write(`viewer_check: ${ok.length} checks passed, ${fail.length} failed\n`);
if (fail.length) { for (const f of fail) process.stderr.write('  FAIL ' + f + '\n'); process.exit(1); }
