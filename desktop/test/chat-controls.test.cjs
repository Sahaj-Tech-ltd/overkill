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
  await calls.memo({});
  assert.deepEqual(backend.calls.at(-1), ['memo.phrase', {action: 'thinking'}], 'never the no-params form, which lists every phrase');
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

test('exclusives list sanitises rows; switches follow the backend contract for each kind of key', async () => {
  const {validExclusiveKey, EXCLUSIVE_MANAGED} = require('../src/settings.cjs');
  const saved = [], updates = [];
  const backend = fakeChatBackend({
    'exclusives.status': () => ({items: [
      {id: 'personality.memo', section: 'Personality & Soul', name: 'Memo thinking indicator', state: 'on', reason: 'memo engine wired', how: 'always on'},
      {id: 'personality.cooking', section: 'Personality & Soul', name: 'Cooking mode', state: 'off', reason: 'personality is off', config_key: 'personality.level'},
      {id: 'evil', section: 'X', name: 'Bad key', state: 'weird', config_key: 'providers.models'},
      {id: 'blank'}, 'junk',
    ]}),
    'config.update': params => {
      updates.push(params.patch);
      if (params.patch.ouroboros?.enabled === true) throw new Error('ouroboros.enabled needs ouroboros.provider set in config.toml first');
      if (params.patch.security?.sandbox_enabled === true) throw new Error('security.sandbox_enabled=true needs a running Docker engine: the Docker engine is not running');
      return {};
    },
  });
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID, validExclusiveKey, managedExclusive: key => Object.hasOwn(EXCLUSIVE_MANAGED, key),
    saveExclusive: async (key, value) => { saved.push([key, value]); return {key, value: key === 'personality.level' ? (value ? 'subtle' : 'off') : key === 'compaction.strategy' ? (value ? 'seahorse' : 'auto') : value}; },
    savedExclusives: async () => ({'personality.level': false})});
  const list = await calls.exclusives();
  assert.equal(list.available, true);
  assert.deepEqual(list.saved, {'personality.level': false});
  assert.deepEqual(list.items.map(item => [item.id, item.state, item.config_key]), [['personality.memo', 'on', undefined], ['personality.cooking', 'off', 'personality.level'], ['evil', 'unavailable', undefined]]);
  // Personality level: saved in the desktop settings, then sent as the level string; live.
  assert.deepEqual(await calls.setExclusive({key: 'personality.level', value: true}), {saved: true, live: true, applies: 'now', key: 'personality.level', value: true});
  assert.deepEqual(updates.at(-1), {personality: {level: 'subtle'}});
  // Seahorse: a compaction strategy, applied on the next start.
  assert.equal((await calls.setExclusive({key: 'compaction.strategy', value: true})).applies, 'reconnect');
  assert.deepEqual(updates.at(-1), {compaction: {strategy: 'seahorse'}});
  assert.equal((await calls.setExclusive({key: 'rewriter.enabled', value: true})).applies, 'new chats');
  // Prompt compression (the caveman row's switch) applies to new chats.
  assert.equal((await calls.setExclusive({key: 'compaction.prompt_compress', value: true})).applies, 'new chats');
  assert.deepEqual(updates.at(-1), {compaction: {prompt_compress: true}});
  // Plan drift: the backend switches running sessions too.
  assert.deepEqual(await calls.setExclusive({key: 'drift.intent_enabled', value: false}), {saved: true, live: true, applies: 'now', key: 'drift.intent_enabled', value: false});
  assert.deepEqual(updates.at(-1), {drift: {intent_enabled: false}});
  // Feature flags live in features.toml: config.update only, nothing saved here.
  assert.deepEqual(await calls.setExclusive({key: 'features.speculation', value: true}), {saved: false, live: true, applies: 'now', key: 'features.speculation', value: true});
  assert.deepEqual(updates.at(-1), {features: {speculation: true}});
  // Ouroboros: the backend refuses without a review provider and key, and nothing is saved.
  await assert.rejects(calls.setExclusive({key: 'ouroboros.enabled', value: true}), /needs ouroboros.provider/);
  assert.equal((await calls.setExclusive({key: 'ouroboros.enabled', value: false})).applies, 'reconnect');
  assert.deepEqual(saved, [['personality.level', true], ['compaction.strategy', true], ['rewriter.enabled', true], ['compaction.prompt_compress', true], ['drift.intent_enabled', false], ['ouroboros.enabled', false]]);
  // Safety walls: the switches reach new chats; the Docker sandbox is refused (and not saved) without Docker.
  assert.equal((await calls.setExclusive({key: 'deploy_hours.enabled', value: false})).applies, 'new chats');
  assert.deepEqual(updates.at(-1), {deploy_hours: {enabled: false}});
  assert.equal((await calls.setExclusive({key: 'loop_detection.enabled', value: true})).applies, 'new chats');
  await assert.rejects(calls.setExclusive({key: 'security.sandbox_enabled', value: true}), /needs a running Docker engine/);
  assert.deepEqual(saved.slice(6), [['deploy_hours.enabled', false], ['loop_detection.enabled', true]]);
  await assert.rejects(calls.setExclusive({key: 'providers.models', value: true}), /no switch/);
  await assert.rejects(calls.setExclusive({key: 'personality.level', value: 'on'}), /on or off/);
  // An older backend: no live state, the saved switches still come back.
  const old = createChatCalls({backend: fakeChatBackend({}), runOverkill: async () => ({}), sessionID, validExclusiveKey, savedExclusives: async () => ({'a.b': false})});
  assert.deepEqual(await old.exclusives(), {available: false, items: [], saved: {'a.b': false}});
});

test('permissions reads the ledger and setPrivilege switches reader mode', async () => {
  const backend = fakeChatBackend({
    'session.permissions': () => ({session_id: 'chat-1', live: true, privilege_mode: 'writer', entries: [{ts: '2026-11-28T10:00:00Z', tool: 'shell', args: '{"command":"make deploy-prod"}', decision: 'allow_once', risk: 'high', kind: 'blocked_command', reason: 'command blocked'}]}),
    'session.privilege': params => ({session_id: params.session_id, privilege_mode: params.mode}),
  });
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  const result = await calls.permissions('chat-1');
  assert.equal(result.available, true);
  assert.equal(result.live, true);
  assert.equal(result.privilegeMode, 'writer');
  assert.deepEqual(result.entries[0], {at: '2026-11-28T10:00:00Z', tool: 'shell', args: '{"command":"make deploy-prod"}', decision: 'allow_once', risk: 'high', kind: 'blocked_command', reason: 'command blocked'});
  assert.deepEqual(backend.calls.at(-1), ['session.permissions', {session_id: 'chat-1', limit: 200}]);
  assert.deepEqual(await calls.setPrivilege({sessionID: 'chat-1', mode: 'reader'}), {session_id: 'chat-1', privilege_mode: 'reader'});
  await assert.rejects(calls.setPrivilege({sessionID: 'chat-1', mode: 'root'}), /reader or writer/);
  assert.deepEqual(await createChatCalls({backend: fakeChatBackend({}), runOverkill: async () => ({}), sessionID}).permissions('chat-1'), {available: false});
});

test('git snapshots: list, create and restore go through snapshots.* with validated input', async () => {
  const hash = 'a'.repeat(40);
  const backend = fakeChatBackend({
    'snapshots.list': () => ({available: true, auto: true, keep: 50, snapshots: [{index: 0, hash, short: hash.slice(0, 10), message: 'before fs', created: '2026-11-28 10:00:00'}, {hash: 'not-hex'}]}),
    'snapshots.create': params => ({snapshot: {hash, message: params.name || 'manual'}}),
    'snapshots.rollback': params => ({message: `Restored ${params.target}`}),
  });
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  const listed = await calls.snapshots('chat-1');
  assert.equal(listed.available, true); assert.equal(listed.auto, true);
  assert.deepEqual(listed.snapshots, [{hash, short: hash.slice(0, 10), message: 'before fs', created: '2026-11-28 10:00:00', index: 0}]);
  assert.deepEqual(await calls.createSnapshot({sessionID: 'chat-1', name: ' good '}), {hash, message: 'good'});
  assert.deepEqual(backend.calls.at(-1), ['snapshots.create', {session_id: 'chat-1', name: 'good'}]);
  assert.deepEqual(await calls.restoreSnapshot({sessionID: 'chat-1', hash}), {message: `Restored ${hash}`});
  await assert.rejects(calls.restoreSnapshot({sessionID: 'chat-1', hash: 'HEAD~1'}), /Invalid snapshot/);
  const busy = fakeChatBackend({});
  busy.streams.set('x', {});
  await assert.rejects(createChatCalls({backend: busy, runOverkill: async () => ({}), sessionID}).restoreSnapshot({sessionID: 'chat-1', hash}), /Stop the current response/);
  const old = await createChatCalls({backend: fakeChatBackend({}), runOverkill: async () => ({}), sessionID}).snapshots('chat-1');
  assert.equal(old.available, false); assert.equal(old.missing, true);
});

test('draft stash: save, list, pop and drop go through stash.*', async () => {
  const entries = [];
  const backend = fakeChatBackend({
    'stash.save': ({text}) => { const entry = {id: `id-${entries.length + 1}`, text, saved_at: '2026-11-28T10:00:00Z'}; entries.unshift(entry); return {entry, count: entries.length, dropped: 0}; },
    'stash.list': () => ({entries: [...entries, {id: 'bad id!', text: 'x'}]}),
    'stash.pop': ({id} = {}) => { const index = id ? entries.findIndex(e => e.id === id) : 0; const [entry] = entries.splice(index, 1); return {entry}; },
    'stash.drop': ({id}) => { entries.splice(entries.findIndex(e => e.id === id), 1); return {dropped: true}; },
  });
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  await assert.rejects(calls.stashSave({text: '   '}), /draft/);
  assert.deepEqual(await calls.stashSave({text: 'first draft'}), {id: 'id-1', count: 1, dropped: 0});
  await calls.stashSave({text: 'second draft'});
  const listed = await calls.stashList();
  assert.deepEqual(listed.entries.map(e => e.text), ['second draft', 'first draft']);
  assert.equal((await calls.stashPop({})).text, 'second draft');
  assert.deepEqual(backend.calls.at(-1), ['stash.pop', {}]);
  await assert.rejects(calls.stashPop({id: '../x'}), /Invalid stash entry/);
  await calls.stashDrop({id: 'id-1'});
  assert.deepEqual((await calls.stashList()).entries, []);
  assert.deepEqual(await createChatCalls({backend: fakeChatBackend({}), runOverkill: async () => ({}), sessionID}).stashList(), {available: false, entries: []});
});

test('draft stash: a restored draft is never cut short (the backend enforces stash.max_entry_characters)', async () => {
  const long = 'x'.repeat(70000);
  const backend = fakeChatBackend({'stash.pop': () => ({entry: {id: 'id-1', text: long, saved_at: '2026-11-28T10:00:00Z'}}), 'stash.list': () => ({entries: [{id: 'id-1', text: long}]})});
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  assert.equal((await calls.stashList()).entries[0].text.length, 70000);
  assert.equal((await calls.stashPop({id: 'id-1'})).text.length, 70000);
});

test('plugins status and toggle go to the chat backend and validate input', async () => {
  // The real plugins.status shape (internal/api handlePlugins).
  const status = {enabled: true, root: '/p', plugins: [{name: 'fx', state: 'running', tools: 1, commands: 1, restarts: 0, max_restarts: 3, disabled: false}], commands: [{name: 'hello', plugin: 'fx', id: 'hello', title: 'Hello'}]};
  const backend = fakeChatBackend({'plugins.status': () => status, 'plugins.toggle': params => ({...status, plugins: [{...status.plugins[0], state: params.enabled ? 'running' : 'disabled'}]})});
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  assert.deepEqual(await calls.plugins(), {available: true, ...status});
  assert.deepEqual(backend.calls.at(-1), ['plugins.status', {}]);
  await calls.plugins({rescan: true});
  assert.deepEqual(backend.calls.at(-1), ['plugins.status', {rescan: true}], 'Refresh and installs rescan the plugins folder');
  await calls.plugins({rescan: 'yes'});
  assert.deepEqual(backend.calls.at(-1), ['plugins.status', {}]);
  const toggled = await calls.pluginToggle({name: 'fx', enabled: false});
  assert.equal(toggled.plugins[0].state, 'disabled');
  assert.deepEqual(backend.calls.at(-1), ['plugins.toggle', {name: 'fx', enabled: false}]);
  await assert.rejects(calls.pluginToggle({name: '../x', enabled: true}), /Choose a plugin/);
  await assert.rejects(calls.pluginToggle({name: 'fx', enabled: 'yes'}), /on or off/);
  const missing = fakeChatBackend({});
  assert.equal((await createChatCalls({backend: missing, runOverkill: async () => ({}), sessionID}).plugins()).available, false);
});

test('completion audit validates claims and calls session.audit', async () => {
  const backend = fakeChatBackend({'session.audit': params => (params.action === 'snapshot' ? {captured: true, files: 3} : {passed: true, findings: []})});
  let admitted = 0;
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID, admit: () => { admitted++; }});
  assert.deepEqual(await calls.audit({sessionID: 'chat-1', action: 'snapshot'}), {captured: true, files: 3});
  assert.deepEqual(backend.calls.at(-1), ['session.audit', {session_id: 'chat-1', action: 'snapshot'}]);
  await calls.audit({sessionID: 'chat-1', action: 'run', claims: [{description: 'Fixed it', files: ['a.go', 'bad\npath'], tests_pass: true, extra: 1}]});
  assert.deepEqual(backend.calls.at(-1), ['session.audit', {session_id: 'chat-1', action: 'run', claims: [{description: 'Fixed it', files: ['a.go'], tests_pass: true, build_pass: false}]}]);
  assert.equal(admitted, 2);
  await assert.rejects(calls.audit({sessionID: 'chat-1', action: 'run', claims: []}), /1 to 50 claims/);
  await assert.rejects(calls.audit({sessionID: 'chat-1', action: 'run', claims: [{description: '  '}]}), /claim description/);
  await assert.rejects(calls.audit({sessionID: 'chat-1', action: 'delete'}), /audit start or run/);
  await assert.rejects(calls.audit({sessionID: '../x', action: 'snapshot'}), /Invalid session/);
});

test('completion audit waits past the 30 s default RPC timeout (it runs builds and tests)', async () => {
  const backend = fakeChatBackend({'session.audit': () => ({passed: true, findings: []})});
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  await calls.audit({sessionID: 'chat-1', action: 'run', claims: [{description: 'Fixed it'}]});
  const [method, options] = backend.options.at(-1);
  assert.equal(method, 'session.audit');
  assert.ok(options.timeoutMs > 5 * 60 * 1000, 'longer than the server audit limit');
});

test('speculation reads the post-turn prediction with speculation.next', async () => {
  const backend = fakeChatBackend({'speculation.next': () => ({available: true, state: 'ready', summary: 'Run the tests'})});
  const calls = createChatCalls({backend, runOverkill: async () => ({}), sessionID});
  assert.deepEqual(await calls.speculation('chat-1'), {available: true, state: 'ready', summary: 'Run the tests'});
  const [method, params] = backend.calls.at(-1);
  assert.equal(method, 'speculation.next');
  assert.equal(params.session_id, 'chat-1');
  const [, options] = backend.options.at(-1);
  assert.ok(options.timeoutMs > params.wait_ms, 'the call outlives the server-side wait');
  await assert.rejects(calls.speculation('../x'), /Invalid session/);
  // An older backend without the method degrades instead of failing.
  const old = createChatCalls({backend: fakeChatBackend({}), runOverkill: async () => ({}), sessionID});
  assert.deepEqual(await old.speculation('chat-1'), {available: false});
});

test('the chat asks for the speculation after a finished turn and shows it as a chip', () => {
  const fs = require('node:fs'), path = require('node:path');
  const renderer = fs.readFileSync(path.join(__dirname, '../src/renderer.js'), 'utf8');
  const preload = fs.readFileSync(path.join(__dirname, '../src/preload.cjs'), 'utf8');
  assert.match(renderer, /if \(event\.type === 'done' && !data\.blocked\) void showSpeculation\(current\?\.id\);/);
  assert.match(renderer, /async function showSpeculation[\s\S]{0,400}api\.chat\.speculation\(sessionID\)[\s\S]{0,400}addAdvisory\(item\)/);
  assert.match(preload, /'audit', 'speculation'/);
});
