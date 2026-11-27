const {test} = require('node:test');
const assert = require('node:assert/strict');
const http = require('node:http');
const {once} = require('node:events');
const {createChatCalls, parseCheckpointList} = require('../src/chat-controls.cjs');
const {Backend, STREAM_EVENTS} = require('../src/backend.cjs');
const {fakeChatBackend, checkpointTable} = require('./fixtures/chat-backend.cjs');

const sessionID = value => { if (typeof value !== 'string' || !/^[\w-]{1,128}$/.test(value)) throw new Error('Invalid session.'); return value; };

test('mode readback uses mode.get when present and degrades when the method is missing', async () => {
  // The real mode.get shape (internal/api handleModeGet).
  let reply = {session_id: 'chat-1', mode: 'build', level: 'yolo', planning: false, configured_level: 'supervised', live: true};
  const backend = fakeChatBackend({'mode.get': () => reply});
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  assert.deepEqual(await calls.mode('chat-1'), {available: true, mode: 'yolo', plan: false});
  reply = {session_id: 'chat-1', mode: 'plan', level: 'safe', planning: true, live: true};
  assert.deepEqual(await calls.mode('chat-1'), {available: true, mode: 'plan', plan: true});
  assert.deepEqual(backend.calls.at(-1), ['mode.get', {session_id: 'chat-1'}]);
  const missing = fakeChatBackend({});
  assert.deepEqual(await createChatCalls({backend: missing, runOverkill: async () => ({}), sessionID}).mode('chat-1'), {available: false});
  await assert.rejects(calls.mode('../bad'), /Invalid session/);
});

test('thinking, model and steer validate input before calling the backend', async () => {
  const backend = fakeChatBackend({'thinking.set_level': params => params, 'models.select': params => ({status: 'ok', ...params}), 'agent.steer': () => ({status: 'steered'}),
    'config.get': () => ({agent: {default_provider: 'desktop', default_model: 'main'}, thinking: {level: 'low'}}),
    'models.list': () => ({models: [{id: 'main', name: 'Main', context_window: 128000}, {id: 'bad id"', name: 'x'}]})});
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  assert.deepEqual(await calls.thinking('high'), {level: 'high'});
  await assert.rejects(calls.thinking('on'), /thinking level/);
  assert.deepEqual(await calls.models(), {provider: 'desktop', current: 'main', models: [{id: 'main', name: 'Main', contextWindow: 128000}]});
  assert.deepEqual(await calls.config(), {provider: 'desktop', model: 'main', thinking: 'low', autonomy: ''});
  assert.equal((await calls.selectModel({provider: 'desktop', model: 'next-model'})).model, 'next-model');
  await assert.rejects(calls.selectModel({model: 'x"\n[security]'}), /valid model/);
  await calls.steer({sessionID: 'chat-1', message: 'Use the smaller fix'});
  assert.deepEqual(backend.calls.at(-1), ['agent.steer', {session_id: 'chat-1', message: 'Use the smaller fix'}]);
  await assert.rejects(calls.steer({sessionID: 'chat-1', message: '   '}), /guidance/);
});

test('undo, fork and restore refuse while a response runs or after Stop all agents', async () => {
  const backend = fakeChatBackend({'agent.undo': () => ({status: 'undone', removed_text: 'hello'}), 'agent.fork': () => ({session: {id: 'chat-2'}})});
  let stopped = false;
  const calls = createChatCalls({backend, runOverkill: async () => ({ok: true, stdout: '', stderr: ''}), sessionID, admit: () => { if (stopped) throw new Error('All agents in this app are stopped.'); }});
  assert.equal((await calls.undo('chat-1')).removed_text, 'hello');
  assert.equal((await calls.fork('chat-1')).session.id, 'chat-2');
  backend.streams.set('running', {});
  await assert.rejects(calls.undo('chat-1'), /Stop the current response/);
  await assert.rejects(calls.fork('chat-1'), /Stop the current response/);
  await assert.rejects(calls.restoreCheckpoint({sessionID: 'chat-1', id: '20261126-101010-000001-abcd1234'}), /Stop the current response/);
  backend.streams.clear(); stopped = true;
  await assert.rejects(calls.undo('chat-1'), /stopped/);
  await assert.rejects(calls.thinking('off'), /stopped/);
  // Reads still work after Stop all agents.
  backend.credentials = null;
  await assert.rejects(calls.mode('chat-1'), /not connected/);
});

test('usage and goal report unavailability instead of failing', async () => {
  const backend = fakeChatBackend({'session.usage': () => { throw new Error('usage tracking not wired — configure [cost] in your config'); }});
  backend.get = async () => { throw new Error('Backend HTTP 501.'); };
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  assert.equal((await calls.usage({sessionID: 'chat-1'})).available, false);
  assert.deepEqual(await calls.goal('chat-1'), {available: false});
  await assert.rejects(calls.usage({scope: 'weekly'}), /scope/);
  const working = fakeChatBackend({'session.usage': params => ({report: {summary: {input_tokens: 5}}, params})});
  working.get = async (route, query) => ({session_id: query.session_id, objective: 'Ship', status: 'active', route});
  const ok = createChatCalls({backend: working, runOverkill: async () => ({}), sessionID});
  assert.deepEqual((await ok.usage({sessionID: 'chat-1'})).params, {scope: 'session', session_id: 'chat-1'});
  assert.deepEqual((await ok.usage({scope: 'daily'})).params, {scope: 'daily'});
  assert.deepEqual(await ok.goal('chat-1'), {available: true, session_id: 'chat-1', objective: 'Ship', status: 'active', route: '/api/goal'});
});

test('checkpoints run the CLI with the backend home and only restore this chat’s checkpoints', async () => {
  const backend = fakeChatBackend({});
  const runs = [];
  const runOverkill = async (executable, args, options) => {
    runs.push({executable, args, options});
    if (args[1] === 'list') return {ok: true, stdout: checkpointTable([['20261126-101010-000001-abcd1234', '2026-11-26 10:10:10', 'fs_write a.txt'], ['20261126-101011-000002-abcd1235', '2026-11-26 10:10:11', '-']]), stderr: ''};
    return {ok: true, stdout: 'Skipped (files too large to restore):\n  /work/big.bin\nRestored checkpoint 20261126-101010-000001-abcd1234\n', stderr: ''};
  };
  const calls = createChatCalls({backend, runOverkill, sessionID});
  const {checkpoints} = await calls.checkpoints('chat-1');
  assert.deepEqual(checkpoints, [{id: '20261126-101010-000001-abcd1234', created: '2026-11-26 10:10:10', reason: 'fs_write a.txt'}, {id: '20261126-101011-000002-abcd1235', created: '2026-11-26 10:10:11', reason: ''}]);
  assert.deepEqual(runs[0], {executable: backend.executable, args: ['checkpoint', 'list', '--session', 'chat-1', '--json'], options: {cwd: backend.home, timeoutMs: 60000, env: {OVERKILL_HOME: backend.home}}});
  assert.deepEqual(await calls.restoreCheckpoint({sessionID: 'chat-1', id: '20261126-101010-000001-abcd1234'}), {restored: true, id: '20261126-101010-000001-abcd1234', skipped: ['/work/big.bin']});
  assert.deepEqual(runs.at(-1).args, ['checkpoint', 'restore', '20261126-101010-000001-abcd1234']);
  await assert.rejects(calls.restoreCheckpoint({sessionID: 'chat-1', id: '20991126-101010-000001-ffffffff'}), /does not belong/);
  await assert.rejects(calls.restoreCheckpoint({sessionID: 'chat-1', id: '../../etc'}), /Invalid checkpoint/);
  assert.deepEqual(parseCheckpointList('No checkpoints found.\n'), []);
  // The JSON shape `overkill checkpoint list --json` prints.
  assert.deepEqual(parseCheckpointList(JSON.stringify([{id: '20261126-101010-000001-abcd1234', session_id: 'chat-1', reason: 'fs_write a.txt', created_at: '2026-11-26T10:10:10Z', files: 2}, {id: '../bad'}])), [{id: '20261126-101010-000001-abcd1234', created: '2026-11-26 10:10:10', reason: 'fs_write a.txt', files: 2}]);
});

test('backend GET is limited to its read-only routes and advisory SSE types pass through', async t => {
  const token = 'a'.repeat(40);
  const server = http.createServer((req, res) => { assert.equal(req.headers.authorization, `Bearer ${token}`); res.writeHead(200, {'Content-Type': 'application/json'}); res.end(JSON.stringify({path: req.url})); });
  server.listen(0, '127.0.0.1'); await once(server, 'listening'); t.after(() => server.close());
  const backend = new Backend({}); backend.credentials = {address: `http://127.0.0.1:${server.address().port}`, token};
  assert.deepEqual(await backend.get('/api/goal', {session_id: 'chat-1'}), {path: '/api/goal?session_id=chat-1'});
  await assert.rejects(backend.get('/rpc'), /Unknown backend route/);
  for (const type of ['reasoning', 'red_team_recommended', 'reflexion', 'speculation_ready', 'self_evaluation']) assert.ok(STREAM_EVENTS.includes(type), type);
});

test('backend start writes the safety profile to user.yaml beside config.toml', async () => {
  const writes = [];
  const backend = new Backend({home: '/fixture', writeConfig: async (file, text) => { writes.push([file.replace(/\\/g, '/'), text]); }, spawnProcess: () => { throw new Error('spawn blocked in test'); }});
  await assert.rejects(backend.start({provider: 'openai', model: 'fixture', baseURL: '', apiKey: 'fixture-key', behaviour: {safetyProfile: 'paranoid'}}), /spawn blocked/);
  assert.deepEqual(writes.map(([file]) => file), ['/fixture/config.toml', '/fixture/user.yaml']);
  assert.equal(writes[1][1], 'schema_version: 1\nprofile: paranoid\n');
  writes.length = 0;
  await assert.rejects(new Backend({home: '/fixture', writeConfig: async file => { writes.push(file); }, spawnProcess: () => { throw new Error('spawn blocked in test'); }}).start({provider: 'openai', model: 'fixture', baseURL: '', apiKey: 'fixture-key'}), /spawn blocked/);
  assert.equal(writes.length, 1, 'no user.yaml without agent behaviour settings');
});

test('session.set_model switches this chat only and degrades on an older backend', async () => {
  const backend = fakeChatBackend({'session.set_model': params => ({session_id: params.session_id, provider: params.provider || 'desktop', model: params.model, live: true})});
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  assert.deepEqual(await calls.setModel({sessionID: 'chat-1', model: 'next-model'}), {available: true, session_id: 'chat-1', provider: 'desktop', model: 'next-model', live: true});
  assert.deepEqual(backend.calls.at(-1), ['session.set_model', {session_id: 'chat-1', model: 'next-model'}]);
  await calls.setModel({sessionID: 'chat-1', model: 'm2', provider: 'desktop'});
  assert.deepEqual(backend.calls.at(-1), ['session.set_model', {session_id: 'chat-1', model: 'm2', provider: 'desktop'}]);
  await assert.rejects(calls.setModel({sessionID: 'chat-1', model: 'bad model'}), /valid model/);
  await assert.rejects(calls.setModel({sessionID: '../x', model: 'm'}), /Invalid session/);
  const busy = fakeChatBackend({'session.set_model': () => { throw new Error('a turn is running in this chat; switch the model after it finishes or is stopped'); }});
  await assert.rejects(createChatCalls({backend: busy, runOverkill: async () => ({}), sessionID}).setModel({sessionID: 'chat-1', model: 'm'}), /a turn is running/);
  assert.deepEqual(await createChatCalls({backend: fakeChatBackend({}), runOverkill: async () => ({}), sessionID}).setModel({sessionID: 'chat-1', model: 'm'}), {available: false});
});

test('goal pause, resume and clear call the goal RPCs and explain refusals', async () => {
  const goal = {objective: 'Ship', active: true, status: 'active', token_budget: 1000, tokens_used: 10, time_budget_s: 600, time_used_s: 12.5};
  const backend = fakeChatBackend({
    'goal.pause': params => ({session_id: params.session_id, goal: {...goal, active: false, status: 'paused'}}),
    'goal.resume': params => ({session_id: params.session_id, goal}),
    'goal.clear': params => ({session_id: params.session_id, goal: null, cleared: true}),
  });
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  assert.equal((await calls.goalPause('chat-1')).goal.status, 'paused');
  assert.deepEqual(backend.calls.at(-1), ['goal.pause', {session_id: 'chat-1'}]);
  assert.equal((await calls.goalResume('chat-1')).goal.active, true);
  assert.deepEqual(await calls.goalClear('chat-1'), {session_id: 'chat-1', goal: null, cleared: true});
  const none = fakeChatBackend({'goal.pause': () => { throw new Error('no goal is set for this chat'); }});
  await assert.rejects(createChatCalls({backend: none, runOverkill: async () => ({}), sessionID}).goalPause('chat-1'), /no goal is set/);
  await assert.rejects(createChatCalls({backend: fakeChatBackend({}), runOverkill: async () => ({}), sessionID}).goalClear('chat-1'), /needs a newer backend/);
  const stopped = true;
  await assert.rejects(createChatCalls({backend, runOverkill: async () => ({}), sessionID, admit: () => { if (stopped) throw new Error('All agents in this app are stopped.'); }}).goalResume('chat-1'), /stopped/);
});

test('Memo, fun facts, quotes and personality read the backend and degrade when it is older', async () => {
  const backend = fakeChatBackend({
    'memo.phrase': params => ({phrase: params.action ? `tool:${params.action}` : `input:${params.input}`, category: 'contextual'}),
    'fun.fact': params => ({fact: 'Grace Hopper taped a moth into the log book.', category: params.category || 'history'}),
    'fun.quote': () => ({line: 'I have seen things you people would not believe.', film: 'Blade Runner', year: 1982, category: 'awe'}),
    'personality.status': () => ({level: 'witty', language: 'en', cooking: {active: true, count: 3}, milestones: [{kind: 'first_success', at: '2026-11-26T10:00:00Z', note: 'Tests went green'}, {nope: 1}], fingerprint: {family: 'claude', context_window: 200000}, style: {verbosity: 'low', depth: null}}),
  });
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  assert.deepEqual(await calls.memo({action: 'fs_read'}), {phrase: 'tool:fs_read', category: 'contextual'});
  assert.deepEqual(backend.calls.at(-1), ['memo.phrase', {action: 'fs_read'}]);
  assert.deepEqual(await calls.memo({input: 'fix the bug'}), {phrase: 'input:fix the bug', category: 'contextual'});
  assert.deepEqual(await calls.funFact({}), {available: true, fact: 'Grace Hopper taped a moth into the log book.', category: 'history'});
  await assert.rejects(calls.funFact({category: '<script>'}), /category/);
  assert.deepEqual(await calls.funQuote({situation: 'success'}), {available: true, line: 'I have seen things you people would not believe.', film: 'Blade Runner', year: 1982, category: 'awe'});
  const status = await calls.personality();
  assert.deepEqual(status.cooking, {active: true, count: 3});
  assert.deepEqual(status.milestones, [{kind: 'first_success', at: '2026-11-26T10:00:00Z', note: 'Tests went green'}]);
  assert.deepEqual(status.fingerprint, {family: 'claude', contextWindow: 200000});
  assert.deepEqual(status.style, {verbosity: 'low'});
  const old = createChatCalls({backend: fakeChatBackend({'fun.quote': () => ({available: false})}), runOverkill: async () => ({}), sessionID});
  assert.deepEqual(await old.funFact(), {available: false, missing: true});
  assert.deepEqual(await old.funQuote(), {available: false});
  assert.deepEqual(await old.personality(), {available: false});
});

test('exclusives list sanitises rows; switches save first, then apply live only when config.update takes them', async () => {
  const {validExclusiveKey} = require('../src/settings.cjs');
  const saved = [];
  const snapshot = {agent: {spec_driven: true}};
  const backend = fakeChatBackend({
    'exclusives.status': () => ({items: [
      {id: 'memo', section: 'Personality & Soul', name: 'Memo thinking indicator', state: 'on', reason: 'memo engine wired', how: 'always on'},
      {id: 'cook', section: 'Personality & Soul', name: 'Cooking mode', state: 'off', reason: 'switched off', config_key: 'personality.cooking'},
      {id: 'evil', section: 'X', name: 'Bad key', state: 'weird', config_key: 'providers.models'},
      {id: 'blank'}, 'junk',
    ]}),
    'config.update': () => snapshot,
  });
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID, validExclusiveKey, saveExclusive: async (key, value) => { saved.push([key, value]); }, savedExclusives: async () => ({'personality.cooking': true})});
  const list = await calls.exclusives();
  assert.equal(list.available, true);
  assert.deepEqual(list.saved, {'personality.cooking': true});
  assert.deepEqual(list.items.map(item => [item.id, item.state, item.config_key]), [['memo', 'on', undefined], ['cook', 'off', 'personality.cooking'], ['evil', 'unavailable', undefined]]);
  assert.deepEqual(await calls.setExclusive({key: 'personality.cooking', value: true}), {saved: true, live: false, key: 'personality.cooking', value: true});
  assert.deepEqual(backend.calls.at(-1), ['config.update', {patch: {personality: {cooking: true}}}]);
  assert.equal((await calls.setExclusive({key: 'agent.spec_driven', value: true})).live, true);
  assert.deepEqual(saved, [['personality.cooking', true], ['agent.spec_driven', true]]);
  await assert.rejects(calls.setExclusive({key: 'providers.models', value: true}), /no switch/);
  await assert.rejects(calls.setExclusive({key: 'personality.cooking', value: 'on'}), /on or off/);
  // An older backend: no live state, the saved switches still come back.
  const old = createChatCalls({backend: fakeChatBackend({}), runOverkill: async () => ({}), sessionID, validExclusiveKey, savedExclusives: async () => ({'a.b': false})});
  assert.deepEqual(await old.exclusives(), {available: false, items: [], saved: {'a.b': false}});
});
