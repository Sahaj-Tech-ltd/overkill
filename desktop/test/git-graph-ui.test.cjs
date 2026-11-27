'use strict';
// Loads the renderer module (src/git-graph.js) against a small fake DOM and
// stubbed window.overkill.gitx calls, to check that each tab renders and the
// entry points are added to the team view, without Electron.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), path = require('node:path'), vm = require('node:vm');

class Node {
  constructor(tag, doc) { this.tagName = String(tag).toUpperCase(); this.doc = doc; this.children = []; this.parent = null; this.attrs = {}; this.dataset = {}; this.handlers = {}; this.text = ''; this.hidden = false; this.disabled = false; this._value = ''; this.checked = false; this.open = false; this.nodeType = 1; const self = this; this.classList = {toggle(c, on) { const s = new Set(self.className.split(' ').filter(Boolean)); if (on === undefined ? !s.has(c) : on) s.add(c); else s.delete(c); self.className = [...s].join(' '); }, contains: c => self.className.split(' ').includes(c)}; this.className = ''; }
  set textContent(v) { this.children = []; this.text = String(v); }
  get textContent() { return this.text + this.children.map(c => c.textContent).join(''); }
  // A select shows its first option until one is picked, like the DOM.
  get value() { return this._value || (this.tagName === 'SELECT' ? this.children.find(c => c.tagName === 'OPTION')?.value || '' : ''); }
  set value(v) { this._value = String(v); }
  set id(v) { this.attrs.id = v; } get id() { return this.attrs.id; }
  setAttribute(k, v) { if (k === 'class') this.className = v; else if (k === 'hidden') this.hidden = true; else if (k === 'disabled') this.disabled = true; else if (k === 'value') this.value = v; else if (k === 'checked') this.checked = true; else this.attrs[k] = String(v); }
  getAttribute(k) { return k === 'class' ? this.className : this.attrs[k] ?? null; }
  get title() { return this.attrs.title || ''; } set title(v) { this.attrs.title = String(v); }
  get options() { return this.children.filter(c => c.tagName === 'OPTION').map(o => ({value: o.value})); }
  addEventListener(name, fn) { (this.handlers[name] ||= []).push(fn); }
  dispatch(name, extra = {}) { const event = {currentTarget: this, target: this, preventDefault() {}, ...extra}; return Promise.all((this.handlers[name] || []).map(fn => fn(event))); }
  click() { return this.dispatch('click'); }
  adopt(c) { if (c === null || c === undefined || c === false) throw new Error('null child would print as text'); if (typeof c === 'string') { const t = new Node('#text', this.doc); t.nodeType = 3; t.text = c; c = t; } if (c.parent) c.parent.children = c.parent.children.filter(x => x !== c); c.parent = this; return c; }
  append(...cs) { for (const c of cs) this.children.push(this.adopt(c)); }
  prepend(...cs) { this.children.unshift(...cs.map(c => this.adopt(c))); }
  replaceChildren(...cs) { this.children = []; this.text = ''; this.append(...cs); }
  after(n) { const p = this.parent; p.adopt(n); p.children.splice(p.children.indexOf(this) + 1, 0, n); }
  before(n) { const p = this.parent; p.adopt(n); p.children.splice(p.children.indexOf(this), 0, n); }
  remove() { if (this.parent) this.parent.children = this.parent.children.filter(x => x !== this); this.parent = null; }
  showModal() { this.open = true; } close() { this.open = false; }
  focus() {} select() {} scrollIntoView() {}
  get parentElement() { return this.parent; }
  *walk() { for (const c of this.children) { if (c.nodeType === 1) { yield c; yield* c.walk(); } } }
  matches(sel) {
    const m = /^([a-z]*)((?:[#.][\w-]+)*)((?:\[[\w-]+(?:="[^"]*")?\])*)$/i.exec(sel);
    if (!m) throw new Error(`selector ${sel}`);
    if (m[1] && this.tagName !== m[1].toUpperCase()) return false;
    for (const p of m[2].match(/[#.][\w-]+/g) || []) if (p[0] === '#' ? this.id !== p.slice(1) : !this.className.split(' ').includes(p.slice(1))) return false;
    for (const a of m[3].match(/\[[^\]]+\]/g) || []) { const [, k, v] = /\[([\w-]+)(?:="([^"]*)")?\]/.exec(a); if (v === undefined ? this.attrs[k] === undefined : this.attrs[k] !== v) return false; }
    return true;
  }
  querySelectorAll(sel) {
    const parts = sel.trim().split(/\s+/);
    return [...this.walk()].filter(n => {
      if (!n.matches(parts.at(-1))) return false;
      let cur = n.parent, i = parts.length - 2;
      while (i >= 0 && cur) { if (cur.nodeType === 1 && cur.matches(parts[i])) i--; cur = cur.parent; }
      return i < 0;
    });
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}
function makeDoc() {
  const doc = {readyState: 'complete'};
  doc.body = new Node('body', doc);
  doc.createElement = t => new Node(t, doc);
  doc.createElementNS = (_, t) => new Node(t, doc);
  doc.createTextNode = t => { const n = new Node('#text', doc); n.nodeType = 3; n.text = t; return n; };
  doc.getElementById = id => doc.body.querySelector(`#${id}`);
  doc.querySelector = s => doc.body.querySelector(s);
  doc.addEventListener = () => {};
  return doc;
}
// Objects made inside the vm context have other prototypes; compare as JSON.
const plain = x => JSON.parse(JSON.stringify(x));
const tick = () => new Promise(r => setTimeout(r, 0));
const settle = async () => { for (let i = 0; i < 10; i++) await tick(); };

function load(stubs) {
  const doc = makeDoc();
  // The team view's sidebar item and Source control dialog the module hooks into.
  const side = doc.createElement('nav'); const gitBtn = doc.createElement('button'); gitBtn.id = 'team-git-open'; side.append(gitBtn); doc.body.append(side);
  const dlg = doc.createElement('dialog'); dlg.id = 'team-git';
  const head = doc.createElement('div'); head.className = 'git-head'; const refresh = doc.createElement('button'); refresh.id = 'team-git-refresh'; head.append(refresh);
  const pr = doc.createElement('form'); pr.id = 'team-git-pr'; const acts = doc.createElement('div'); acts.className = 'dialog-actions'; pr.append(acts);
  const t = doc.createElement('input'); t.id = 'team-git-pr-title'; const b = doc.createElement('textarea'); b.id = 'team-git-pr-body'; pr.append(t, b);
  const diff = doc.createElement('div'); diff.id = 'team-git-diff';
  dlg.append(head, pr, diff); doc.body.append(dlg);
  const calls = [];
  const gitx = new Proxy({}, {get: (_, name) => async input => { calls.push([name, input]); if (!(name in stubs)) throw new Error(`unstubbed ${String(name)}`); return typeof stubs[name] === 'function' ? stubs[name](input) : stubs[name]; }});
  const confirms = [];
  const window = {overkill: {gitx, hub: {accounts: async () => [{name: 'lead', provider: 'claude'}]}}, confirm: q => { confirms.push(q); return true; }};
  class MutationObserver { observe() {} }
  const ctx = vm.createContext({window, document: doc, navigator: {clipboard: {writeText: async () => {}}}, MutationObserver, console, setTimeout, Promise, Date, Map, Set, JSON, Math, Number, String, RegExp, Object, Array, Error, Proxy});
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../src/git-graph.js'), 'utf8'), ctx, {filename: 'git-graph.js'});
  return {doc, calls, window, confirms};
}

const GRAPH = {root: '/r', head: {branch: 'main', hash: 'a'.repeat(40), detached: false}, width: 2, truncated: true, busy: '', worktrees: [], stashes: [], commits: [
  {hash: 'a'.repeat(40), short: 'aaaaaaa', parents: ['b'.repeat(40), 'c'.repeat(40)], author: 'Tess', email: 't@x', time: 1700000000, subject: 'Merge feat', refs: [{type: 'head', name: 'HEAD'}, {type: 'branch', name: 'main', current: true}], pr: 0, col: 0, into: [], pass: [], out: [0, 1]},
  {hash: 'c'.repeat(40), short: 'ccccccc', parents: ['b'.repeat(40)], author: 'Sam', email: 's@x', time: 1700000000, subject: 'Feat (#4)', refs: [{type: 'worktree', name: 'wt', path: '/w'}], pr: 4, col: 1, into: [1], pass: [0], out: [1]},
  {hash: 'b'.repeat(40), short: 'bbbbbbb', parents: [], author: 'Tess', email: 't@x', time: 1690000000, subject: 'init', refs: [{type: 'tag', name: 'v1'}], pr: 0, col: 0, into: [0, 1], pass: [], out: []},
]};
const SHOW = {hash: 'a'.repeat(40), short: 'aaaaaaa', parents: ['b'.repeat(40), 'c'.repeat(40)], author: 'Tess', time: 1700000000, message: 'Merge feat\n\nbody', subject: 'Merge feat', files: [{status: 'A', path: 'b.txt', from: '', added: 1, deleted: 0}], patch: 'diff --git a/b.txt b/b.txt\n+bee\n', truncated: false};
const STUBS = {
  worktrees: {root: '/r', worktrees: [{path: '/r', branch: 'main', main: true, current: true, dirty: 0, changed: [], sessions: []}, {path: '/w', branch: 'agent', main: false, current: false, dirty: 2, changed: ['a.txt'], sessions: [{id: 's1', account: 'lead', status: 'idle'}], ahead: 1, behind: 0, base: 'main'}], overlaps: [{file: 'a.txt', worktrees: ['/r', '/w']}]},
  lastAction: {available: true, kind: 'commit', description: 'commit: Merge feat', undo: 'Undo the commit and keep its changes staged', expect: 'a'.repeat(40), commits: ['aaaaaaa Merge feat']},
  undo: {undone: 'commit'}, graph: GRAPH, show: SHOW, prForCommit: {prs: [{number: 4, title: 'Feat', url: 'https://github.com/o/r/pull/4'}]},
  branches: {local: [{name: 'main', current: true, subject: 's', upstream: 'origin/main', ahead: 1, behind: 0, time: 1}, {name: 'old', current: false, subject: 's', upstream: '', time: 1}], remote: [{name: 'origin/x', subject: 's', time: 1}], tags: [{name: 'v1', subject: 's', time: 1}]},
  checkout: {branch: 'old'},
  stashes: [{index: 0, ref: 'stash@{0}', hash: 'f'.repeat(40), message: 'wip', branch: 'main', time: 1}],
  stashShow: {patch: '+x\n'},
  rebasePlan: {base: 'main', mergeBase: 'b'.repeat(40), branch: 'feat', commits: [{hash: '1'.repeat(40), short: '1111111', subject: 'one', message: 'one', pushed: false, merge: false}, {hash: '2'.repeat(40), short: '2222222', subject: 'two', message: 'two', pushed: true, merge: false}]},
  rebaseApply: {rebased: true, commits: 1},
  inbox: {login: 'me', fetched: Date.now(), total: 2, snoozed: [], groups: [{key: 'needs_review', title: 'Needs your review', items: [{number: 1, title: 'Fix', url: 'https://github.com/o/r/pull/1', repo: 'o/r', author: 'sam', checks: 'SUCCESS', head: 'f', base: 'main', additions: 1, deletions: 2, updated: '2026-11-25T00:00:00Z', reason: 'review'}]}, {key: 'ci_failing', title: 'CI failing', items: [{number: 2, title: 'Mine', url: 'https://github.com/o/r/pull/2', repo: 'o/r', author: 'me', checks: 'FAILURE', head: 'g', base: 'main', additions: 1, deletions: 0, updated: '', reason: 'mine'}]}]},
  inboxAgent: {id: 's2'}, inboxWatch: {id: 'w1'},
  patchList: [{name: 'x-2026.patch', bytes: 2048, time: Date.now()}], patchShare: {url: 'https://gist.github.com/me/1'},
  files: {files: ['a.txt', 'b.txt']},
  blame: {path: 'a.txt', truncated: false, commits: {['a'.repeat(40)]: {hash: 'a'.repeat(40), short: 'aaaaaaa', author: 'Tess Doe', email: 't@x', time: 1700000000, summary: 'S (#9)', pr: 9}, ['0'.repeat(40)]: {uncommitted: true}}, lines: [{line: 1, hash: 'a'.repeat(40), text: 'one'}, {line: 2, hash: 'a'.repeat(40), text: 'two'}, {line: 3, hash: '0'.repeat(40), text: 'new'}]},
  fileHistory: {path: 'a.txt', start: 0, end: 0, commits: [{hash: 'a'.repeat(40), short: 'aaaaaaa', author: 'Tess', time: 1700000000, subject: 'Merge feat', path: 'a.txt'}]},
  draftPr: {title: 'Add widget', body: 'Body'},
};

test('graph, entry points, undo and commit details render', async () => {
  const {doc, calls, window, confirms} = load(STUBS);
  assert.ok(doc.getElementById('gitx-open'), 'sidebar entry added');
  assert.ok(doc.getElementById('gitx-from-git'), 'Source control button added');
  assert.ok(doc.getElementById('gitx-pr-draft'), 'PR form button added');
  await window.overkillGitx.open({tab: 'graph'});
  await settle();
  const rows = doc.body.querySelectorAll('.gitx-row');
  assert.equal(rows.length, 3);
  assert.equal(rows[0].querySelectorAll('circle').length, 1);
  assert.equal(rows[0].querySelectorAll('path').length, 2, 'merge row draws two edges down');
  assert.equal(rows[1].querySelectorAll('line').length, 1, 'pass-through lane');
  assert.ok(doc.body.querySelector('.ref-worktree'));
  assert.ok(doc.body.querySelector('.gitx-more'), 'load more shown when truncated');
  assert.equal(doc.getElementById('gitx-branch').textContent, 'main');
  assert.match(doc.body.querySelector('.gitx-commit-title').textContent, /Merge feat/);
  assert.match(doc.body.querySelector('.gitx-pr-line').textContent, /#4 Feat/);
  const undo = doc.getElementById('gitx-undo');
  assert.equal(undo.textContent, 'Undo commit'); assert.equal(undo.disabled, false);
  await undo.click(); await settle();
  assert.match(confirms[0], /Undo the commit/);
  assert.deepEqual(plain(calls.find(c => c[0] === 'undo')[1]), {expect: 'a'.repeat(40)});
  // The worktree selector lists the other worktree.
  assert.equal(doc.getElementById('gitx-scope').children.length, 2);
  // The PR form gets an AI draft.
  await doc.getElementById('gitx-pr-draft').click(); await settle();
  assert.equal(doc.getElementById('team-git-pr-title').value, 'Add widget');
});

test('file, branches, stashes, rebase, inbox and patches tabs render and act', async () => {
  const {doc, calls, window} = load(STUBS);
  await window.overkillGitx.open({tab: 'file', file: 'a.txt', mode: 'blame'});
  await settle();
  const lines = doc.body.querySelectorAll('.gitx-bl');
  assert.equal(lines.length, 3);
  assert.match(lines[0].textContent, /Tess .*#9/);
  assert.ok(lines[2].className.includes('uncommitted'));
  await window.overkillGitx.open({tab: 'file', file: 'a.txt', mode: 'history'}); await settle();
  assert.equal(doc.body.querySelectorAll('.gitx-hist').length, 1);

  await doc.getElementById('gitx-tab-branches').click(); await settle();
  assert.match(doc.body.querySelector('.gitx-warn').textContent, /a\.txt is changed in 2 worktrees/);
  assert.match(doc.body.querySelector('.gitx-sessions').textContent, /lead \(idle\)/);
  const sw = doc.body.querySelectorAll('button').find(b => b.textContent === 'Switch');
  await sw.click(); await settle();
  assert.deepEqual(plain(calls.find(c => c[0] === 'checkout')[1]), {branch: 'old'});

  await doc.getElementById('gitx-tab-stashes').click(); await settle();
  assert.match(doc.body.querySelector('.ref-stash').textContent, /stash@\{0\}/);

  await doc.getElementById('gitx-tab-rebase').click(); await settle();
  await doc.body.querySelectorAll('button').find(b => b.textContent === 'Load commits').click(); await settle();
  assert.equal(doc.body.querySelectorAll('.gitx-rebase-row').length, 2);
  assert.ok(doc.body.querySelector('.gitx-warn-chip'), 'pushed commit flagged');
  await doc.body.querySelectorAll('button').find(b => b.textContent === 'Start rebase').click(); await settle();
  const apply = calls.find(c => c[0] === 'rebaseApply')[1];
  assert.deepEqual(apply.steps.map(s => s.action), ['pick', 'pick']);
  assert.equal(apply.base, 'main');

  await doc.getElementById('gitx-tab-inbox').click(); await settle();
  assert.equal(doc.body.querySelectorAll('.gitx-pr').length, 2);
  assert.ok(doc.body.querySelector('.ci-bad'));
  await doc.body.querySelectorAll('button').find(b => b.textContent === 'Fix with agent').click(); await settle();
  assert.deepEqual(plain(calls.find(c => c[0] === 'inboxAgent')[1]), {url: 'https://github.com/o/r/pull/2', account: 'lead', task: 'fix'});

  await doc.getElementById('gitx-tab-patches').click(); await settle();
  await doc.body.querySelectorAll('button').find(b => b.textContent === 'Share as secret gist').click(); await settle();
  assert.equal(calls.find(c => c[0] === 'patchShare')[1].consent, 'upload-secret-gist');
  assert.equal(doc.body.querySelectorAll('.dialog-error').filter(e => !e.hidden && e.textContent).length, 0);
});
