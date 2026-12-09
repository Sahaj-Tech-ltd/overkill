'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {EventEmitter} = require('node:events');
const {ExtensionHost, validateManifest, readManifest, createProtocolHandler, filterEvent, ERR} = require('../src/extensions.cjs');
const {Policy} = require('../src/policy.cjs');

const EXAMPLE = path.join(__dirname, '..', 'examples', 'extensions', 'standup');

class FakeHub extends EventEmitter {
  constructor(workspace) { super(); this.sent = []; this.items = [{id: 's1', account: 'lead', provider: 'claude', role: 'main', status: 'idle', workspace, worktree: null, historyId: 'secret-history'}]; }
  listSessions() { return this.items; }
  async send(input) { this.sent.push(input); return {sent: true}; }
}
async function waitFor(fn, ms = 60000, label = 'condition') {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) throw new Error(`Timed out waiting for ${label}`);
    await new Promise(r => setTimeout(r, 25));
  }
}
function writeExt(root, name, manifest, files = {}) {
  const dir = path.join(root, name);
  fs.mkdirSync(dir, {recursive: true});
  fs.writeFileSync(path.join(dir, 'extension.json'), JSON.stringify({name, version: '0.1.0', ...manifest}));
  for (const [file, text] of Object.entries(files)) { fs.mkdirSync(path.dirname(path.join(dir, file)), {recursive: true}); fs.writeFileSync(path.join(dir, file), text); }
  return dir;
}
function setup(t, options = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-ext-'));
  const userDir = path.join(root, 'extensions'), stateDir = path.join(root, 'state'), ws = path.join(root, 'ws');
  fs.mkdirSync(userDir, {recursive: true}); fs.mkdirSync(ws);
  if (options.example !== false) fs.cpSync(EXAMPLE, path.join(userDir, 'standup'), {recursive: true});
  const hub = new FakeHub(ws);
  const hosts = [];
  const make = (extra = {}) => { const h = new ExtensionHost({userDir, stateDir, hub, timeoutMs: 5000, activationTimeoutMs: 60000, restartBaseMs: 20, ...options.host, ...extra}); hosts.push(h); return h; };
  const cleanups = [];
  t.after(async () => { await Promise.all(hosts.map(h => h.dispose())); for (const fn of cleanups) fn(); fs.rmSync(root, {recursive: true, force: true, maxRetries: 10, retryDelay: 100}); });
  return {root, userDir, stateDir, ws, hub, make, onCleanup: fn => cleanups.push(fn)};
}
const view = (host, name) => host.list().find(e => e.name === name);

test('loads the example extension: commands, slash command, panel, sandboxed process', async t => {
  const {make} = setup(t);
  const host = make();
  await host.load();
  await waitFor(() => view(host, 'standup').status === 'running', 60000, 'standup to run');
  const ext = view(host, 'standup');
  assert.deepEqual(ext.errors, []);
  assert.equal(ext.source, 'user');
  assert.deepEqual(ext.permissions, ['sessions.read', 'notify', 'storage']);
  assert.equal(ext.sandboxed, process.allowedNodeEnvironmentFlags.has('--permission'));
  const st = host.status();
  assert.equal(st.sandbox, process.allowedNodeEnvironmentFlags.has('--permission'));
  assert.match(st.sandboxRuntime, /^(Electron \S+ \()?Node \d+/, 'status names the runtime for the sandbox notice');
  await waitFor(() => view(host, 'standup').commands.find(c => c.id === 'standup.turns').kind === 'handler', 60000, 'handler registration');
  assert.deepEqual(host.slashCommands(), [{name: 'standup', description: 'Standup summary of this session, optionally focused on a topic', extension: 'standup'}]);
  assert.deepEqual(host.panels(), [{extension: 'standup', id: 'sessions', title: 'Sessions', url: 'overkill-ext://standup/panel/index.html'}]);
});

test('prompt commands and slash commands send to the selected session', async t => {
  const {make, hub} = setup(t);
  const host = make();
  await host.load();
  const sends = [];
  host.on('send', e => sends.push(e));
  const r = await host.runCommand('standup.summary', {session: 's1'});
  assert.equal(r.sent, true);
  assert.equal(hub.sent.length, 1);
  assert.equal(hub.sent[0].session, 's1');
  assert.match(hub.sent[0].text, /^Give me a standup summary of the work in this session for \d{4}-\d{2}-\d{2}:/);
  assert.equal(sends[0].origin, 'command');
  await assert.rejects(host.runCommand('standup.summary', {}), /Select a session first/);
  await assert.rejects(host.runCommand('standup.summary', {session: 'nope'}), /not running/);
  await assert.rejects(host.runCommand('standup.missing', {session: 's1'}), /no command missing/);
  const s = await host.runSlash('/standup', {session: 's1', input: 'the login bug'});
  assert.match(s.text, /Focus on: the login bug$/);
  assert.equal(hub.sent[1].text, s.text);
  assert.throws(() => host.expandSlash('nope'), /no slash command/);
});

test('RPC round trips: events, storage, notify and a registered command handler', async t => {
  const {make, hub} = setup(t);
  const host = make();
  await host.load();
  await waitFor(() => view(host, 'standup').commands.find(c => c.id === 'standup.turns').kind === 'handler', 60000, 'handler registration');
  // The extension subscribes to session events; a finished turn is counted in its storage.
  await waitFor(() => host.extensions.get('standup').subscribed, 60000, 'subscription');
  hub.emit('event', {type: 'session_event', event: {session: 's1', kind: 'turn_end', ok: true, text: 'done', costUsd: 0.1}});
  hub.emit('event', {type: 'session_event', event: {session: 's1', kind: 'text_delta', text: 'ignored'}});
  const ext = host.extensions.get('standup');
  const key = `turns:${new Date().toISOString().slice(0, 10)}`;
  await waitFor(async () => (await host.storageGet(ext, key)) === 1, 60000, 'storage count');
  const notes = [];
  host.on('notify', n => notes.push(n));
  const r = await host.runCommand('standup.turns', {session: 's1'});
  assert.deepEqual(r.result, {count: 1, sessions: 1});
  assert.deepEqual(notes, [{extension: 'standup', text: '1 turn finished today across 1 open session.'}]);
  assert.equal(hub.sent.length, 0, 'the handler did not send anything');
});

test('filtered events never carry approvals, deltas or tool input/output', () => {
  assert.equal(filterEvent({type: 'session_event', event: {session: 's1', kind: 'approval', title: 'rm -rf'}}), null);
  assert.equal(filterEvent({type: 'session_event', event: {session: 's1', kind: 'text_delta', text: 'x'}}), null);
  assert.deepEqual(filterEvent({type: 'session_event', event: {session: 's1', kind: 'tool', name: 'Bash', input: 'cat ~/.ssh/id', output: 'KEY', status: 'completed'}}), {type: 'tool', session: 's1', name: 'Bash', status: 'completed'});
  assert.deepEqual(filterEvent({type: 'session', session: {id: 's1', account: 'a', provider: 'claude', historyId: 'h'}}).session.historyId, undefined);
  assert.equal(filterEvent({type: 'notice', text: 'x'}), null);
});

test('calls outside the manifest permissions are denied, in main.js and in panels', async t => {
  const {make, userDir} = setup(t, {example: false});
  writeExt(userDir, 'nosy', {main: 'main.js', permissions: [], contributes: {commands: [{id: 'probe', title: 'Probe'}], panels: [{id: 'p', title: 'P', html: 'p.html'}]}}, {
    'p.html': '<!doctype html>',
    'main.js': `
      const results = {};
      const tryIt = async (name, fn) => { try { await fn(); results[name] = 'allowed'; } catch (e) { results[name] = e.message; } };
      exports.activate = async ok => {
        await tryIt('list', () => ok.sessions.list());
        await tryIt('send', () => ok.sessions.send('s1', 'hi'));
        await tryIt('notify', () => ok.ui.notify('hi'));
        await tryIt('get', () => ok.storage.get('k'));
        await tryIt('set', () => ok.storage.set('k', 1));
        await tryIt('onEvent', () => ok.sessions.onEvent(() => {}));
        await tryIt('undeclared', () => ok.commands.register('other', () => 1));
        await ok.commands.register('probe', () => results);
      };`,
  });
  const host = make();
  await host.load();
  await waitFor(() => view(host, 'nosy').commands[0].kind === 'handler', 60000, 'probe handler');
  const {result} = await host.runCommand('nosy.probe', {});
  assert.match(result.list, /sessions\.list needs the "sessions\.read" permission/);
  assert.match(result.send, /sessions\.send needs the "sessions\.send" permission/);
  assert.match(result.notify, /needs the "notify" permission/);
  assert.match(result.get, /needs the "storage" permission/);
  assert.match(result.set, /needs the "storage" permission/);
  assert.match(result.onEvent, /needs the "sessions\.read" permission/);
  assert.match(result.undeclared, /"other" is not declared in extension\.json/);
  const denied = await host.handlePanelMessage('nosy', {type: 'overkill:request', id: 7, method: 'sessions.list'});
  assert.equal(denied.id, 7);
  assert.equal(denied.error.code, ERR.DENIED);
  // The host itself refuses a subscription even if the client-side check is skipped.
  await assert.rejects(host.call(host.extensions.get('nosy'), 'sessions.subscribe', {}, 'main'), e => e.code === ERR.DENIED);
});

test('a crashing extension is restarted with backoff, at most 3 times', async t => {
  const {make, userDir} = setup(t, {example: false});
  writeExt(userDir, 'crashy', {main: 'main.js'}, {'main.js': 'setTimeout(() => { console.error("boom here"); process.exit(3); }, 30);'});
  const host = make();
  const states = [];
  host.on('change', list => { const e = list.find(x => x.name === 'crashy'); if (e) states.push(e.status); });
  await host.load();
  await waitFor(() => view(host, 'crashy').status === 'crashed', 90000, 'crashed state');
  const ext = view(host, 'crashy');
  assert.equal(ext.restarts, 4);
  assert.match(ext.lastError, /exit 3.*boom here.*Not restarted after 3 restarts/s);
  assert.equal(states.filter(s => s === 'restarting').length, 3);
  // Turning it off and on again gives it a fresh budget.
  await host.disable('crashy');
  assert.equal(view(host, 'crashy').restarts, 0);
});

test('a hung command is killed after the timeout', async t => {
  const {make, userDir} = setup(t, {example: false});
  writeExt(userDir, 'hangs', {main: 'main.js', contributes: {commands: [{id: 'wait', title: 'Wait'}]}}, {'main.js': 'exports.activate = ok => ok.commands.register("wait", () => new Promise(() => {}));'});
  const host = make({timeoutMs: 300, activationTimeoutMs: 30000, maxRestarts: 1, restartBaseMs: 60000});
  await host.load();
  await waitFor(() => view(host, 'hangs').commands[0].kind === 'handler', 60000, 'handler');
  const started = Date.now();
  await assert.rejects(host.runCommand('hangs.wait', {}), e => e.code === ERR.TIMEOUT && /did not answer within/.test(e.message));
  assert.ok(Date.now() - started < 3000);
  await waitFor(() => view(host, 'hangs').status === 'restarting', 60000, 'killed and restarting');
  assert.match(view(host, 'hangs').lastError, /commands.run did not answer/);
});

test('a hung activation is killed after the activation timeout', async t => {
  const {make, userDir} = setup(t, {example: false});
  writeExt(userDir, 'slowstart', {main: 'main.js'}, {'main.js': 'exports.activate = () => new Promise(() => {});'});
  const host = make({activationTimeoutMs: 1500, maxRestarts: 1, restartBaseMs: 60000});
  await host.load();
  await waitFor(() => view(host, 'slowstart').status === 'restarting', 60000, 'activation killed');
  assert.match(view(host, 'slowstart').lastError, /did not finish starting within 2 s/);
});

test('a main.js that throws while starting reports why', async t => {
  const {make, userDir} = setup(t, {example: false});
  writeExt(userDir, 'throws', {main: 'main.js'}, {'main.js': 'throw new Error("missing config file")'});
  const host = make({maxRestarts: 0});
  await host.load();
  await waitFor(() => view(host, 'throws').status === 'crashed', 60000, 'crashed');
  assert.match(view(host, 'throws').lastError, /^main\.js failed to start: Error: missing config file/);
});

test('manifest validation gives clear errors', t => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-man-'));
  t.after(() => fs.rmSync(root, {recursive: true, force: true}));
  const dir = path.join(root, 'good');
  fs.mkdirSync(dir); fs.writeFileSync(path.join(dir, 'main.js'), ''); fs.writeFileSync(path.join(dir, 'p.html'), '');
  fs.writeFileSync(path.join(root, 'outside.html'), '');
  const ok = {name: 'good', version: '1.2.3', main: 'main.js', permissions: ['storage'], contributes: {commands: [{id: 'a', title: 'A'}], slashCommands: [{name: 's', description: 'S', prompt: 'Do {{input}}'}], panels: [{id: 'p', title: 'P', html: 'p.html'}]}};
  assert.deepEqual(validateManifest(ok, {dir, folder: 'good'}).errors, []);
  const cases = [
    [{...ok, name: 'Bad Name'}, /^name: must be 1-40 lowercase/],
    [{...ok, name: 'other'}, /name: must match the folder name "good"/],
    [{...ok, version: '1'}, /version: must be a version like 1\.0\.0/],
    [{...ok, extra: 1}, /extra: is not a known extension\.json field/],
    [{...ok, permissions: ['fs.write']}, /permissions\[0\]: "fs\.write" is not a permission/],
    [{...ok, permissions: ['storage', 'storage']}, /permissions: lists a permission twice/],
    [{...ok, main: undefined}, /contributes\.commands\[0\]: needs a prompt, or a main\.js/],
    [{...ok, main: 'main.py'}, /main: must be a \.js or \.cjs file/],
    [{...ok, main: '../main.js'}, /main: must not contain empty, "\." , "\.\." or hidden segments/],
    [{...ok, main: 'missing.js'}, /main: missing\.js does not exist/],
    [{...ok, contributes: {...ok.contributes, slashCommands: [{name: 's', description: 'S', prompt: 'Use {{secret}}'}]}}, /slashCommands\[0\]\.prompt: uses \{\{secret\}\}/],
    [{...ok, contributes: {...ok.contributes, slashCommands: [{name: '/s', description: 'S', prompt: 'x'}]}}, /slashCommands\[0\]\.name: .*no leading \//],
    [{...ok, contributes: {...ok.contributes, panels: [{id: 'p', title: 'P', html: '../outside.html'}]}}, /panels\[0\]\.html: must not contain/],
    [{...ok, contributes: {...ok.contributes, panels: [{id: 'p', title: 'P', html: 'C:/x.html'}]}}, /panels\[0\]\.html: must be a relative path/],
    [{...ok, contributes: {...ok.contributes, panels: [{id: 'p', title: 'P', html: 'nope.html'}]}}, /panels\[0\]\.html: nope\.html does not exist/],
    [{...ok, contributes: {...ok.contributes, commands: [{id: 'a', title: 'A'}, {id: 'a', title: 'B'}]}}, /commands\[1\]: "a" is used twice/],
    [{...ok, contributes: {...ok.contributes, themes: []}}, /contributes\.themes: is not a known contribution/],
    [{...ok, contributes: {commands: [{id: 'a', title: 'A', run: 'x'}]}}, /commands\[0\]\.run: is not a known command field/],
    [[], /must contain a JSON object/],
  ];
  for (const [manifest, pattern] of cases) {
    const {errors, manifest: m} = validateManifest(manifest, {dir, folder: 'good'});
    assert.equal(m, undefined);
    assert.ok(errors.some(e => pattern.test(e)), `expected ${pattern} in ${JSON.stringify(errors)}`);
  }
  fs.writeFileSync(path.join(dir, 'extension.json'), '{ nope');
  assert.match(readManifest(dir, 'good').errors[0], /not valid JSON/);
  assert.match(readManifest(path.join(root, 'none'), 'none').errors[0], /extension\.json is missing/);
});

test('invalid extensions are listed with errors and never started', async t => {
  const {make, userDir} = setup(t, {example: false});
  writeExt(userDir, 'broken', {version: 'x', main: 'main.js'}, {'main.js': 'throw new Error("must not run")'});
  const host = make();
  await host.load();
  const ext = view(host, 'broken');
  assert.equal(ext.status, 'invalid');
  assert.match(ext.errors[0], /version/);
  assert.equal(host.extensions.get('broken').child, null);
  await assert.rejects(host.runCommand('broken.x', {}), /turned off or has errors/);
});

test('disabled state persists across hosts', async t => {
  const {make} = setup(t);
  const host = make();
  await host.load();
  await host.disable('standup');
  assert.equal(view(host, 'standup').status, 'disabled');
  assert.equal(host.extensions.get('standup').child, null);
  assert.deepEqual(host.panels(), []);
  await host.dispose();
  const again = make();
  await again.load();
  assert.equal(view(again, 'standup').enabled, false);
  assert.equal(again.extensions.get('standup').child, null);
  await again.enable('standup');
  await waitFor(() => view(again, 'standup').status === 'running', 60000, 'running after enable');
});

test('panel bridge: list, storage, subscribe, bad messages', async t => {
  const {make, hub} = setup(t);
  const host = make();
  await host.load();
  const req = (id, method, params) => host.handlePanelMessage('standup', {type: 'overkill:request', id, method, params});
  const list = await req(1, 'sessions.list');
  assert.deepEqual(list, {type: 'overkill:response', id: 1, result: [{id: 's1', account: 'lead', provider: 'claude', role: 'main', status: 'idle', workspace: hub.items[0].workspace, bot: ''}]});
  assert.deepEqual((await req(2, 'storage.set', {key: 'note', value: {a: 1}})).result.saved, true);
  assert.deepEqual((await req(3, 'storage.get', {key: 'note'})).result, {a: 1});
  assert.equal((await req(4, 'storage.get', {key: '../escape'})).error.code, ERR.PARAMS);
  assert.equal((await req(5, 'sessions.send', {session: 's1', text: 'hi'})).error.code, ERR.DENIED, 'standup did not ask for sessions.send');
  assert.equal((await req(6, 'commands.register', {id: 'summary'})).error.code, ERR.METHOD);
  assert.equal((await req(7, 'eval', {})).error.code, ERR.METHOD);
  assert.equal((await host.handlePanelMessage('standup', {id: 8, method: 'sessions.list'})).error.code, ERR.INVALID, 'needs the request envelope');
  assert.equal((await host.handlePanelMessage('ghost', {type: 'overkill:request', id: 9, method: 'sessions.list'})).error.code, ERR.UNAVAILABLE);
  const events = [];
  host.on('panel-event', e => events.push(e));
  assert.deepEqual((await req(10, 'sessions.subscribe')).result, {subscribed: true});
  hub.emit('event', {type: 'session_event', event: {session: 's1', kind: 'status', status: 'running'}});
  assert.deepEqual(events, [{extension: 'standup', event: {type: 'status', session: 's1', status: 'running'}}]);
  await req(11, 'sessions.unsubscribe');
  hub.emit('event', {type: 'session_event', event: {session: 's1', kind: 'status', status: 'idle'}});
  assert.equal(events.length, 1);
  // Storage is capped.
  const small = make({storageMaxBytes: 100});
  await small.load();
  const r = await small.handlePanelMessage('standup', {type: 'overkill:request', id: 12, method: 'storage.set', params: {key: 'big', value: 'x'.repeat(200)}});
  assert.equal(r.error.code, ERR.LIMIT);
});

test('protocol handler serves panel files only from inside the extension folder', async t => {
  const {make, userDir, root, onCleanup} = setup(t);
  fs.writeFileSync(path.join(root, 'secret.txt'), 'SECRET');
  fs.writeFileSync(path.join(userDir, 'standup', 'tool.exe'), 'MZ');
  fs.writeFileSync(path.join(userDir, 'standup', '.env'), 'TOKEN=1');
  fs.mkdirSync(path.join(root, 'outside'));
  fs.writeFileSync(path.join(root, 'outside', 'leak.html'), 'LEAK');
  const link = path.join(userDir, 'standup', 'linked');
  fs.symlinkSync(path.join(root, 'outside'), link, 'junction');
  onCleanup(() => { try { fs.unlinkSync(link); } catch { try { fs.rmdirSync(link); } catch {} } });
  const host = make();
  await host.load();
  const handle = createProtocolHandler(host);
  const get = (url, method = 'GET') => handle({url, method});
  const page = await get('overkill-ext://standup/panel/index.html');
  assert.equal(page.status, 200);
  assert.equal(page.headers.get('content-type'), 'text/html; charset=utf-8');
  const csp = page.headers.get('content-security-policy');
  assert.match(csp, /default-src 'none'/); assert.match(csp, /connect-src 'none'/); assert.match(csp, /sandbox allow-scripts/);
  assert.match(csp, /script-src 'self' overkill-ext:\/\/standup;/);
  assert.equal(page.headers.get('x-content-type-options'), 'nosniff');
  assert.match(await page.text(), /panel-api\.js/);
  assert.equal((await get('overkill-ext://standup/panel/panel.js')).headers.get('content-type'), 'text/javascript; charset=utf-8');
  const api = await get('overkill-ext://standup/__overkill/panel-api.js');
  assert.equal(api.status, 200);
  assert.match(await api.text(), /overkill:request/);
  for (const [url, status] of [
    ['overkill-ext://standup/..%2f..%2fsecret.txt', 403],
    ['overkill-ext://standup/panel/..%2F..%2F..%2Fsecret.txt', 403],
    ['overkill-ext://standup/..%5c..%5csecret.txt', 403],
    ['overkill-ext://standup/%2e%2e/%2e%2e/secret.txt', 404],
    ['overkill-ext://standup/extension.json', 403],
    ['overkill-ext://standup/.env', 403],
    ['overkill-ext://standup/tool.exe', 403],
    ['overkill-ext://standup/linked/leak.html', 403],
    ['overkill-ext://standup/missing.html', 404],
    ['overkill-ext://standup/panel', 403],
    ['overkill-ext://ghost/index.html', 404],
    ['overkill-ext://standup/%E0%A4%A.html', 400],
    ['https://standup/panel/index.html', 400],
  ]) {
    const r = await get(url);
    assert.equal(r.status, status, url);
    assert.doesNotMatch(await r.text(), /SECRET|LEAK|TOKEN/, url);
  }
  assert.equal((await get('overkill-ext://standup/panel/index.html', 'POST')).status, 405);
  assert.equal((await get('overkill-ext://standup/panel/index.html', 'HEAD')).status, 200);
  await host.disable('standup');
  assert.equal((await get('overkill-ext://standup/panel/index.html')).status, 404, 'disabled extensions are not served');
});

test('workspace extensions load only after the workspace is trusted', async t => {
  const {make, ws, hub} = setup(t, {example: false});
  writeExt(path.join(ws, '.overkill', 'extensions'), 'local', {contributes: {commands: [{id: 'go', title: 'Go', prompt: 'Run the checks in {{workspace}}'}]}});
  const host = make({workspace: ws});
  await host.load();
  assert.equal(view(host, 'local'), undefined);
  assert.equal(host.status().workspaceTrusted, false);
  await assert.rejects(host.trustWorkspace('relative/dir'), /Choose a workspace folder/);
  await host.trustWorkspace(ws);
  assert.equal(view(host, 'local').source, 'workspace');
  const r = await host.runCommand('local.go', {session: 's1'});
  assert.equal(r.text, `Run the checks in ${ws}`);
  assert.equal(hub.sent.length, 1);
  // Trust persists; untrusting removes them again.
  const again = make({workspace: ws});
  await again.load();
  assert.ok(view(again, 'local'));
  await again.untrustWorkspace(ws);
  assert.equal(view(again, 'local'), undefined);
});

test('managed policy can turn extensions off or allow only some', async t => {
  const {make, userDir} = setup(t);
  writeExt(userDir, 'other', {contributes: {commands: [{id: 'x', title: 'X', prompt: 'x'}]}});
  const off = make({policy: new Policy({present: true, rules: {disableExtensions: true}})});
  await off.load();
  assert.deepEqual(off.list(), []);
  assert.match(off.status().blocked, /turned off by your administrator/);
  await assert.rejects(off.enable('standup'), /administrator/);
  const some = make({policy: new Policy({present: true, rules: {allowedExtensions: ['other']}})});
  await some.load();
  assert.equal(view(some, 'other').status, 'ready');
  assert.equal(view(some, 'standup').status, 'invalid');
  assert.match(view(some, 'standup').errors[0], /administrator has not allowed/);
});

test('dispose stops every extension process', async t => {
  const {make} = setup(t);
  const host = make();
  await host.load();
  await waitFor(() => view(host, 'standup').status === 'running', 60000, 'running');
  const child = host.extensions.get('standup').child;
  const exited = new Promise(resolve => child.once('exit', resolve));
  host.dispose();
  await exited;
  assert.equal(host.extensions.get('standup').child, null);
  await assert.rejects(host.load(), /disposed/);
});

test('a runtime without the permission model reports the sandbox as not active', async t => {
  const {make} = setup(t, {example: false});
  const host = make({sandbox: false});
  await host.load();
  const st = host.status();
  assert.equal(st.sandbox, false);
  assert.ok(st.sandboxRuntime.includes(process.versions.node));
});
