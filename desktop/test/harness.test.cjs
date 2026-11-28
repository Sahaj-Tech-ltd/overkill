const {test} = require('node:test');
const assert = require('node:assert/strict');
const core = require('../src/harness-core.js');
const {create} = require('../src/harness.js');

const tick = () => new Promise(resolve => setImmediate(resolve));

test('personality levels decide the flourishes; off means none', () => {
  assert.equal(core.normalizeLevel('WITTY'), 'witty');
  assert.equal(core.normalizeLevel('none'), 'off');
  assert.equal(core.normalizeLevel(undefined), 'subtle');
  assert.deepEqual(core.flourishes('off'), {level: 'off', memo: false, facts: false, boot: false, quoteEvery: 0});
  assert.equal(core.flourishes('subtle').memo, true);
  assert.deepEqual([1, 2, 3, 4].map(n => core.quoteDue('witty', n)), [false, true, false, true]);
  assert.deepEqual([1, 2].map(n => core.quoteDue('full', n)), [true, true]);
  assert.deepEqual([1, 2].map(n => core.quoteDue('subtle', n)), [false, false]);
  assert.equal(core.isDoomCommand(' /doom '), true);
  assert.equal(core.isDoomCommand('/doomed'), false);
  assert.equal(core.isDoomCommand('play /doom'), false);
});

test('Memo asks for a phrase at turn start, on each new tool and on rotation, and drops stale answers', async () => {
  const asked = [], renders = [];
  let rotate, clock = 0, level = 'witty';
  const pending = [];
  const memo = core.createMemo({
    fetchPhrase: params => { asked.push(params); return new Promise(resolve => pending.push({params, resolve})); },
    getLevel: () => level, render: view => renders.push(view), now: () => clock,
    setTimer: (fn, ms) => { if (ms === 4000) rotate = fn; return ms; }, clearTimer: () => {},
  });
  memo.start('fix the login bug');
  assert.deepEqual(asked, [{input: 'fix the login bug'}]);
  assert.equal(renders.at(-1).phrase, core.FALLBACK_PHRASES[0], 'never blank while waiting');
  memo.tool('fs_read');
  assert.deepEqual(asked.at(-1), {action: 'fs_read'});
  memo.tool('fs_read'); assert.equal(asked.length, 2, 'the same tool right away is not asked twice');
  pending[0].resolve({phrase: 'Sniffing out the bug like a truffle pig...'}); await tick();
  assert.notEqual(renders.at(-1).phrase, 'Sniffing out the bug like a truffle pig...', 'an answer for an older context is dropped');
  pending[1].resolve({phrase: 'Reading the scrolls...'}); await tick();
  assert.equal(renders.at(-1).phrase, 'Reading the scrolls...');
  clock = 65000; rotate(); assert.deepEqual(asked.at(-1), {action: 'fs_read'}, 'rotation re-asks for the current tool');
  pending[2].reject?.(); pending[2].resolve(null); await tick();
  assert.ok(core.FALLBACK_PHRASES.includes(renders.at(-1).phrase), 'an empty answer falls back');
  assert.equal(renders.at(-1).elapsed, '1m 5s');
  memo.stop();
  assert.deepEqual(renders.at(-1), {running: false, phrase: '', plain: false, elapsed: ''});
  // Off: no phrase calls at all, just a plain working line.
  level = 'off'; asked.length = 0;
  memo.start('hello'); memo.tool('shell');
  assert.deepEqual(asked, []); assert.equal(renders.at(-1).plain, true); assert.equal(renders.at(-1).phrase, '');
  memo.stop();
});

test('exclusives grouping, switches and the 33-row fallback catalog', () => {
  assert.equal(core.EXCLUSIVES_CATALOG.length, 33);
  assert.ok(core.EXCLUSIVES_CATALOG.some(item => item.name === 'DriftDetector: plan vs codebase'));
  assert.equal(new Set(core.EXCLUSIVES_CATALOG.map(item => item.section)).size, 9);
  const items = [
    {id: 'a', section: 'Soul', name: 'Memo', state: 'on'},
    {id: 'b', section: 'Security', name: 'Ouroboros', state: 'off', config_key: 'security.ouroboros.enabled'},
    {id: 'c', section: 'Soul', name: 'Cooking', state: 'unwired'},
  ];
  assert.deepEqual(core.groupExclusives(items).map(group => [group.section, group.items.map(item => item.id)]), [['Soul', ['a', 'c']], ['Security', ['b']]]);
  assert.deepEqual(core.groupExclusives(items, 'on').map(group => group.section), ['Soul']);
  assert.deepEqual(core.countStates(items), {on: 1, off: 1, unwired: 1, unavailable: 0, unknown: 0});
  assert.equal(core.switchValue(items[1], {}), false);
  assert.equal(core.switchValue(items[1], {'security.ouroboros.enabled': true}), true);
  assert.equal(core.pendingReconnect(items[1], {'security.ouroboros.enabled': true}), true);
  assert.equal(core.pendingReconnect(items[1], {'security.ouroboros.enabled': false}), false);
  assert.equal(core.goalBudgetText({token_budget: 20000, tokens_used: 1500, time_budget_s: 1800, time_used_s: 95}), '1.5k / 20k tokens · 1m 35s / 30m');
  assert.equal(core.goalBudgetText({tokens_used: 0, time_used_s: 0}), '');
  assert.equal(core.goalStatus({active: false}), 'paused');
});

// A small fake DOM: enough for the harness to build its pages.
class Node {
  constructor(tag) { this.tagName = tag; this.children = []; this.listeners = {}; this.attributes = {}; this.dataset = {}; this.hidden = false; this._text = ''; this.parentNode = null; this.classList = {set: new Set(), add(name) { this.set.add(name); }, remove(name) { this.set.delete(name); }, toggle(name, on) { if (on) this.set.add(name); else this.set.delete(name); }, contains(name) { return this.set.has(name); }}; }
  get textContent() { return this._text + this.children.map(child => (typeof child === 'string' ? child : child.textContent)).join(''); }
  set textContent(value) { this._text = String(value); this.children = []; }
  append(...items) { for (const item of items) { if (typeof item !== 'string') { item.parentNode?.children && (item.parentNode.children = item.parentNode.children.filter(c => c !== item)); item.parentNode = this; } this.children.push(item); } }
  replaceChildren(...items) { for (const child of this.children) if (typeof child !== 'string') child.parentNode = null; this.children = []; this._text = ''; this.append(...items); }
  remove() { if (this.parentNode) { this.parentNode.children = this.parentNode.children.filter(child => child !== this); this.parentNode = null; } }
  setAttribute(name, value) { this.attributes[name] = String(value); }
  getAttribute(name) { return this.attributes[name]; }
  addEventListener(name, fn) { (this.listeners[name] ||= []).push(fn); }
  click() { for (const fn of this.listeners.click || []) fn({target: this}); }
  all(predicate, out = []) { for (const child of this.children) if (typeof child !== 'string') { if (predicate(child)) out.push(child); child.all(predicate, out); } return out; }
}
function fakeDocument(ids) {
  const byId = new Map(ids.map(id => [id, Object.assign(new Node('div'), {id})]));
  const main = new Node('main');
  return {byId, main, getElementById: id => byId.get(id) || null, createElement: tag => new Node(tag), querySelector: selector => (selector === 'main' ? main : null)};
}
const IDS = ['transcript', 'memo-line', 'memo-text', 'memo-meta', 'fun-view', 'exclusives-view', 'fun-button', 'exclusives-button', 'fun-back', 'exclusives-back', 'agents-panel', 'team-view', 'team-close', 'team-button', 'sessions', 'new-session',
  'fun-doom-play', 'fun-doom-status', 'fun-fact', 'fun-fact-next', 'fun-quote', 'fun-quote-next', 'fun-kitchen', 'fun-memo', 'fun-milestones', 'fun-level', 'fun-heading',
  'exclusives-heading', 'exclusives-count', 'exclusives-status', 'exclusives-filters', 'exclusives-list', 'exclusives-refresh', 'settings-button', 'workspace', 'message'];
const noTimers = {setInterval: () => 0, clearInterval: () => {}, setTimeout: () => 0, clearTimeout: () => {}};

test('welcome screen follows the connection; Memo line shows phrases while a turn runs', async () => {
  const document = fakeDocument(IDS);
  document.byId.get('team-view').hidden = true;
  let state = {ready: false, starting: false, current: null, settings: null};
  const calls = [];
  const api = {chat: {
    memo: async params => { calls.push(['memo', params]); return {phrase: params.action ? 'Trunk-deep in the file tree...' : 'Sniffing out the bug like a truffle pig...'}; },
    funFact: async () => ({available: true, fact: 'The first computer bug was a real moth.', category: 'history'}),
    funQuote: async () => ({available: true, line: 'Houston, we have a problem.', film: 'Apollo 13', year: 1995}),
    personality: async () => ({available: true, level: 'full', cooking: {active: false, count: 0}, milestones: [], fingerprint: null, style: null}),
    openDoom: async () => { calls.push(['doom']); return {opened: true}; },
    exclusives: async () => ({available: true, saved: {}, items: [{id: 'personality.doom', section: 'Personality & Soul', name: 'DOOM', state: 'on'}]}),
  }};
  const harness = create({api, document, window: {}, core, getState: () => state, timers: noTimers});
  const transcript = document.byId.get('transcript');
  assert.equal(transcript.children.length, 1, 'the welcome screen fills an empty transcript');
  assert.match(transcript.textContent, /Memo is ready when you are\./);
  assert.match(transcript.textContent, /Connect a provider/);
  state = {ready: true, starting: false, current: {id: 'chat-1'}, settings: {}};
  await harness.stateChanged();
  assert.match(transcript.textContent, /New chat\. Memo is listening\./);
  assert.ok(transcript.children[0].classList.contains('booting'), 'the boot sequence plays once the level is known');
  assert.ok(transcript.children[0].classList.contains('known'));
  assert.match(transcript.textContent, /The first computer bug was a real moth\./);
  assert.equal(harness.level(), 'full', 'with no saved behaviour the backend level counts');
  state = {...state, settings: {behaviour: {personality: 'full'}}};
  // A message arrives: the welcome screen goes, the idle fun fact moves to Memo's line.
  transcript.append(new Node('article'));
  harness.syncHero();
  assert.equal(transcript.children.length, 1);
  assert.equal(document.byId.get('memo-line').dataset.mode, 'fact');
  harness.turnStarted('fix the login bug'); await tick();
  assert.equal(document.byId.get('memo-line').dataset.mode, 'thinking');
  assert.equal(document.byId.get('memo-text').textContent, 'Sniffing out the bug like a truffle pig...');
  assert.match(document.byId.get('memo-meta').textContent, /Esc to interrupt/);
  harness.toolEvent('fs_read'); await tick();
  assert.equal(document.byId.get('memo-text').textContent, 'Trunk-deep in the file tree...');
  await harness.turnFinished('done');
  assert.equal(document.byId.get('memo-line').dataset.mode, 'quote', 'full personality: a quote when the turn finishes');
  assert.match(document.byId.get('memo-text').textContent, /Houston/);
  // /doom is handled here and never sent.
  assert.equal(harness.handleCommand('/doom'), true); await tick();
  assert.deepEqual(calls.at(-1), ['doom']);
  assert.equal(harness.handleCommand('/compact'), false);
});

test('personality off: no phrases, no facts, no quotes', async () => {
  const document = fakeDocument(IDS);
  document.byId.get('team-view').hidden = true;
  const calls = [];
  const api = {chat: {memo: async () => { calls.push('memo'); return {phrase: 'x'}; }, funFact: async () => { calls.push('fact'); return {available: true, fact: 'f'}; }, funQuote: async () => { calls.push('quote'); return {available: true, line: 'q'}; }, personality: async () => ({available: false})}};
  const state = {ready: true, current: {id: 'c'}, settings: {behaviour: {personality: 'off'}}};
  const harness = create({api, document, window: {}, core, getState: () => state, timers: noTimers});
  await harness.stateChanged();
  assert.equal(document.byId.get('transcript').children[0].classList.contains('booting'), false, 'no boot sequence at personality off');
  harness.turnStarted('hello'); await tick();
  assert.equal(document.byId.get('memo-line').dataset.mode, 'plain');
  assert.equal(document.byId.get('memo-text').textContent, 'Working');
  await harness.turnFinished('done');
  assert.deepEqual(calls, []);
  assert.doesNotMatch(document.byId.get('transcript').textContent, /Memo/);
});

test('Exclusives page: live rows with switches, saved notes, and a fallback on an older backend', async () => {
  const document = fakeDocument(IDS);
  document.byId.get('team-view').hidden = true;
  let available = true;
  const saved = [];
  const api = {chat: {
    memo: async () => ({phrase: ''}), funFact: async () => ({available: false, missing: true}), funQuote: async () => ({available: false, missing: true}), personality: async () => ({available: false}),
    exclusives: async () => (available ? {available: true, saved: {}, items: [
      {id: 'memo', section: 'Personality & Soul', name: 'Memo thinking indicator', state: 'on', reason: 'wired', how: 'always on'},
      {id: 'cook', section: 'Personality & Soul', name: 'Cooking mode', state: 'off', reason: 'off in config', config_key: 'personality.cooking'},
      {id: 'estop', section: 'Execution & Control', name: 'Emergency stop', state: 'unwired', reason: 'desktop has its own', how: '/estop'},
    ]} : {available: false, items: [], saved: {}}),
    setExclusive: async input => { saved.push(input); return {saved: true, live: false, ...input}; },
  }};
  const harness = create({api, document, window: {}, core, getState: () => ({ready: true, current: null, settings: {}}), timers: noTimers});
  harness.show('exclusives'); await tick(); await tick();
  assert.equal(document.byId.get('exclusives-view').hidden, false);
  assert.equal(document.main.hidden, true, 'the chat column steps aside');
  assert.equal(document.byId.get('exclusives-heading').textContent, '3 things nobody else has.');
  assert.equal(document.byId.get('exclusives-count').textContent, '1/3');
  const list = document.byId.get('exclusives-list');
  assert.deepEqual(list.all(node => node.className === 'ex-section-title').map(node => node.children[0].textContent), ['Personality & Soul', 'Execution & Control']);
  const switches = list.all(node => node.tagName === 'input');
  assert.equal(switches.length, 1, 'only rows with a config_key get a switch');
  switches[0].checked = true;
  for (const fn of switches[0].listeners.change) fn();
  await tick(); await tick();
  assert.deepEqual(saved, [{key: 'personality.cooking', value: true}]);
  assert.match(list.textContent, /Saved · applies on reconnect/);
  // Filters: only the "Not wired" row.
  const filters = document.byId.get('exclusives-filters').children;
  filters.find(button => button.textContent.startsWith('Not wired')).click();
  assert.deepEqual(list.all(node => node.className === 'ex-name').map(node => node.textContent), ['Emergency stop']);
  // An older backend: the rows from overkill.my, state unknown, no switches.
  available = false;
  await harness.refreshExclusives();
  assert.equal(document.byId.get('exclusives-heading').textContent, '33 things nobody else has.');
  assert.match(document.byId.get('exclusives-status').textContent, /needs a newer backend/i);
  assert.equal(list.all(node => node.tagName === 'input').length, 0);
  harness.show('chat');
  assert.equal(document.main.hidden, false); assert.equal(document.byId.get('exclusives-view').hidden, true);
});

test('Fun page: DOOM, facts, quotes, kitchen and milestones, each degrading on its own', async () => {
  const document = fakeDocument(IDS);
  document.byId.get('team-view').hidden = true;
  let doomError = null, doomState = 'on';
  const api = {chat: {
    memo: async () => ({phrase: ''}),
    funFact: async () => ({available: false, missing: true}),
    funQuote: async () => ({available: true, line: 'I have a bad feeling about this.', film: 'Star Wars', year: 1977, category: 'dread'}),
    personality: async () => ({available: true, level: 'witty', language: 'en', cooking: {active: true, count: 2}, milestones: [{kind: 'first_success', at: '2026-11-26T10:00:00Z', note: 'Green tests'}], fingerprint: {family: 'claude', contextWindow: 200000}, style: {verbosity: 'low'}}),
    openDoom: async () => { if (doomError) throw new Error(doomError); return {opened: true}; },
    exclusives: async () => ({available: true, saved: {}, items: [{id: 'personality.doom', section: 'Personality & Soul', name: 'DOOM', state: doomState, reason: 'the js-dos player is not embedded'}]}),
  }};
  let ready = true;
  const harness = create({api, document, window: {}, core, getState: () => ({ready, current: null, settings: {}}), timers: noTimers});
  harness.show('fun'); await tick(); await tick();
  assert.match(document.byId.get('fun-fact').textContent, /Needs a newer backend \(fun\.fact/);
  assert.match(document.byId.get('fun-quote').textContent, /I have a bad feeling about this\..*Star Wars \(1977\) · dread/);
  assert.match(document.byId.get('fun-kitchen').textContent, /Heard, chef\. Fire in\..*2 services/);
  assert.match(document.byId.get('fun-memo').textContent, /claude.*200k tokens.*Verbosity.*low/);
  assert.match(document.byId.get('fun-milestones').textContent, /First success.*Green tests/);
  assert.equal(document.byId.get('fun-doom-play').disabled, false);
  document.byId.get('fun-doom-play').click(); await tick();
  assert.equal(document.byId.get('fun-doom-status').textContent, 'DOOM is open in its own window.');
  doomError = 'Error invoking remote method \'desktop:chat:openDoom\': Error: Connect a provider first. DOOM is served by the local backend.';
  document.byId.get('fun-doom-play').click(); await tick();
  assert.equal(document.byId.get('fun-doom-status').textContent, 'Connect a provider first. DOOM is served by the local backend.');
  // The backend reports DOOM unavailable (no js-dos player): the button stays off, /doom opens nothing.
  doomError = null; doomState = 'unavailable';
  await harness.refreshFun();
  assert.equal(document.byId.get('fun-doom-play').disabled, true);
  assert.match(document.byId.get('fun-doom-status').textContent, /Needs the js-dos player/);
  assert.equal(await harness.openDoom(), false);
  ready = false; await harness.refreshFun();
  assert.equal(document.byId.get('fun-doom-play').disabled, true);
  assert.match(document.byId.get('fun-quote').textContent, /Connect a provider/);
});
