const {test} = require('node:test');
const assert = require('node:assert/strict');
const {createOrchestrationCalls, parseLatsCommand, contractFromSpec, statusView} = require('../src/orchestration.cjs');
const panel = require('../src/orchestration-panel.js');
const tools = require('../src/chat-tools.js');

test('/lats parses an optional branch count and refuses empty or single-branch races', () => {
  assert.deepEqual(parseLatsCommand('/lats 3 make the parser tests pass'), {branches: 3, task: 'make the parser tests pass'});
  assert.deepEqual(parseLatsCommand('/lats fix the flaky test'), {branches: 0, task: 'fix the flaky test'});
  assert.match(parseLatsCommand('/lats').error, /task/);
  assert.match(parseLatsCommand('/lats 1 do it').error, /2 or more/);
  assert.equal(parseLatsCommand('/goal set x'), null);
  assert.equal(tools.isLatsCommand('/lats 2 x'), true);
  assert.equal(tools.isLatsCommand('/latsy'), false);
  assert.deepEqual(tools.slashMatches('/la').map(item => item.command), ['/lats']);
});

test('contract spec maps to a verifiable autonomous contract', () => {
  const spec = {name: 'Users', endpoint: 'GET /users', schema_version: '2', schema: {type: 'object'}, acceptance_criteria: ['Returns users'], owned_paths: ['backend', ''], artifacts: [{name: 'Server', path: 'backend/users.go'}]};
  const contract = contractFromSpec(spec, {commands: 'go test ./backend/...\n\n', isolate: true});
  assert.deepEqual(contract.scope, ['backend']);
  assert.deepEqual(contract.expected_outputs, [{kind: 'file', spec: 'backend/users.go'}]);
  assert.deepEqual(contract.acceptance, [{name: 'check 1', cmd: 'go test ./backend/...', expect_exit: 0}]);
  assert.equal(contract.isolation, 'worktree');
  assert.match(contract.goal, /Users[\s\S]*GET \/users[\s\S]*Returns users/);
  const behavior = contractFromSpec({...spec, artifacts: []}, {commands: ['npm test']});
  assert.deepEqual(behavior.expected_outputs, [{kind: 'behavior', spec: 'acceptance commands pass'}]);
  assert.equal(behavior.isolation, undefined);
  assert.throws(() => contractFromSpec({...spec, artifacts: []}, {commands: ''}), /artifact path|acceptance command/);
  // No owned paths would mean an unscoped child: refused.
  assert.throws(() => contractFromSpec({...spec, owned_paths: []}, {commands: 'go test ./...'}), /owned path/);
  assert.throws(() => contractFromSpec({...spec, owned_paths: [' ', '']}, {commands: 'go test ./...'}), /owned path/);
});

const rawStatus = {ready: true, status: {
  lats: {available: true, reason: 'ok'}, contracts: {available: true, reason: 'ok'}, default_branches: 2, max_branches: 4,
  races: [{id: 'race-0123abcd', task: 'fix it', status: 'running', branches: [
    {id: 'b1', approach: 'direct', status: 'running', tool_calls: 3, last_tool: 'fs a.go'},
    {id: 'b2', approach: 'careful', status: 'completed', tool_calls: 5, scored: true, score: 2.1, check: {passed: true, command: 'go test'}, winner: true, kept: true, git_branch: 'overkill/delegate/x'},
  ]}],
  contract_items: [{id: 'contract-1', goal: 'Implement users\nmore', running: false, report: {status: 'violated', reason: 'path outside scope', steps_used: 2, acceptance: [{name: 'check 1', passed: false}]}, status: {done: [], pending: ['backend/users.go']}}],
  file_state: {reads: 4, writes: 2, conflicts: [{kind: 'child_wrote_parent_read', path: '/w/a.go', writer: 'child-1', other: 'parent', at: '2026-11-28T00:00:00Z'}]},
}};

test('status view keeps only the fields the panel shows', () => {
  const view = statusView(rawStatus);
  assert.equal(view.ready, true);
  assert.equal(view.races[0].branches[1].winner, true);
  assert.equal(view.races[0].branches[0].lastTool, 'fs a.go');
  assert.equal(view.contractItems[0].status, 'violated');
  assert.deepEqual(view.contractItems[0].pending, ['backend/users.go']);
  assert.equal(view.fileState.conflicts.length, 1);
  assert.deepEqual(statusView({ready: false, reason: 'later'}), {ready: false, reason: 'later'});
});

test('orchestration calls validate input and call only their RPCs', async () => {
  const calls = [];
  const backend = {credentials: {}, call: async (method, params) => { calls.push([method, params]); return method === 'lats.start' ? {race_id: 'race-0123abcd'} : method === 'contract.run' ? {contract_id: 'contract-9'} : rawStatus; }};
  let admitted = 0;
  const api = createOrchestrationCalls({backend, sessionID: id => { if (id !== 's1') throw new Error('bad session'); return id; }, admit: () => { admitted++; }});
  assert.deepEqual(await api.latsStart({sessionID: 's1', command: '/lats 3 fix it'}), {raceID: 'race-0123abcd'});
  assert.deepEqual(calls.at(-1), ['lats.start', {session_id: 's1', task: 'fix it', branches: 3}]);
  await assert.rejects(api.latsStart({sessionID: 's1', command: '/lats'}), /task/);
  await api.latsCancel({sessionID: 's1', raceID: 'race-0123abcd'});
  await assert.rejects(api.latsCancel({sessionID: 's1', raceID: '../x'}), /Invalid race/);
  const run = await api.contractRun({sessionID: 's1', spec: {name: 'U', endpoint: 'GET /u', owned_paths: ['u.go'], artifacts: [{path: 'u.go'}]}, commands: ''});
  assert.equal(run.contractID, 'contract-9');
  assert.equal(calls.at(-1)[0], 'contract.run');
  assert.deepEqual(calls.at(-1)[1].contract.expected_outputs, [{kind: 'file', spec: 'u.go'}]);
  assert.deepEqual(calls.at(-1)[1].contract.scope, ['u.go']);
  assert.equal(admitted, 3);
  assert.equal((await api.status({sessionID: 's1'})).races.length, 1);
  await assert.rejects(api.status({sessionID: 'evil'}), /bad session/);
  backend.credentials = null;
  await assert.rejects(api.status({sessionID: 's1'}), /not connected/);
});

function fakeDOM() {
  class Element {
    constructor(tag = 'div') { this.tagName = tag.toUpperCase(); this.children = []; this.handlers = {}; this.text = ''; this.dataset = {}; this.hidden = false; this.disabled = false; }
    set textContent(value) { this.text = String(value); this.children = []; }
    get textContent() { return this.text + this.children.map(child => child.textContent).join(' '); }
    append(...children) { this.children.push(...children); }
    replaceChildren(...children) { this.text = ''; this.children = [...children]; }
    addEventListener(name, fn) { (this.handlers[name] ??= []).push(fn); }
    setAttribute() {}
    async emit(name) { await Promise.all((this.handlers[name] || []).map(fn => fn({}))); }
  }
  const nodes = new Map();
  return {getElementById(id) { if (!nodes.has(id)) nodes.set(id, new Element()); return nodes.get(id); }, createElement: tag => new Element(tag)};
}
const all = node => [node, ...node.children.flatMap(all)];

test('sub-agents panel shows each branch, contract runs and conflicts, and cancels races', async () => {
  const doc = fakeDOM(), calls = [];
  const api = {orchestration: {status: async () => statusView(rawStatus), latsCancel: async input => { calls.push(input); return {cancelled: true}; }, latsStart: async input => { calls.push(input); return {raceID: 'race-0123abcd'}; }}};
  const view = panel.create({api, document: doc, session: () => ({id: 's1'})});
  await view.refresh();
  const text = doc.getElementById('orchestration-view').textContent;
  assert.match(text, /b1 · Running · 3 tool calls · last: fs a\.go/);
  assert.match(text, /b2 · Completed · 5 tool calls · score 2\.10 · check passed · winner/);
  assert.match(text, /Committed on overkill\/delegate\/x/);
  assert.match(text, /contract-1 · violated/);
  assert.match(text, /Sub-agent changed a file the main agent read: a\.go/);
  const cancel = all(doc.getElementById('orchestration-view')).find(node => node.tagName === 'BUTTON' && node.text === 'Cancel race');
  await cancel.emit('click');
  assert.deepEqual(calls[0], {sessionID: 's1', raceID: 'race-0123abcd'});
  await view.startLats('/lats 2 go');
  assert.deepEqual(calls[1], {sessionID: 's1', command: '/lats 2 go'});
  view.reset();
  assert.equal(doc.getElementById('orchestration-view').children.length, 0);
});

test('panel explains when the chat has no runtime yet and when LATS is unavailable', async () => {
  const doc = fakeDOM();
  const notReady = panel.create({api: {orchestration: {status: async () => ({ready: false, reason: 'starts with the first message'})}}, document: doc, session: () => ({id: 's1'})});
  await notReady.refresh();
  assert.match(doc.getElementById('orchestration-view').textContent, /first message/);
  const unavailable = statusView({...rawStatus, status: {...rawStatus.status, lats: {available: false, reason: 'not a git repository'}, races: []}});
  panel.create({api: {}, document: doc, session: () => ({id: 's1'})}).render(unavailable);
  assert.match(doc.getElementById('orchestration-view').textContent, /LATS is unavailable here: not a git repository/);
});
