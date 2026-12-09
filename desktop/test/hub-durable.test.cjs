'use strict';
// Durable sessions: store, restart recovery, process records, wire safety, CLI
// version checks, delegation delivery and automatic account choice. Every wait
// is on an event or a promise; nothing sleeps or polls.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {spawn, execFileSync} = require('node:child_process');
const {PassThrough} = require('node:stream');
const {AgentHub, AccountStore} = require('../src/agent-hub.cjs');
const {HubStore} = require('../src/hub-store.cjs');
const {EffectWorker} = require('../src/hub-effects.cjs');
const {ProcessRegistry, osIdentities} = require('../src/process-records.cjs');
const wire = require('../src/wire.cjs');
const compat = require('../src/cli-compat.cjs');
const {CONTINUE_PROMPT} = require('../src/hub-durable.cjs');

const fixtures = path.join(__dirname, 'fixtures');
const replay = () => ({command: process.execPath, prefix: [path.join(fixtures, 'fake-replay.cjs')]});
const classic = provider => ({command: process.execPath, prefix: [path.join(fixtures, provider === 'claude' ? 'fake-claude.cjs' : 'fake-codex.cjs')]});
const tmp = prefix => fs.mkdtempSync(path.join(os.tmpdir(), prefix));
const rm = dir => fs.rmSync(dir, {recursive: true, force: true, maxRetries: 10, retryDelay: 100});
const tick = () => new Promise(resolve => setImmediate(resolve));
// A scratch folder whose stores are closed before it is removed (Windows keeps open files).
function scratch(t, prefix) {
  const dir = tmp(prefix), stores = [];
  t.after(() => { for (const s of stores) s.close(); rm(dir); });
  return {dir, open: file => { const s = new HubStore(file); stores.push(s); return s; }};
}

// Records a hub's events; next() resolves on the first event (past or future) that matches.
function watch(hub) {
  const events = [], waiters = [];
  hub.on('event', e => {
    events.push(e);
    for (const w of waiters.slice()) if (w.pred(e)) { waiters.splice(waiters.indexOf(w), 1); w.resolve(e); }
  });
  const next = (pred, from = 0) => new Promise(resolve => { const hit = events.slice(from).find(pred); if (hit) resolve(hit); else waiters.push({pred, resolve}); });
  return {events, next};
}
const ev = (kind, session, extra = () => true) => e => e.type === 'session_event' && e.event.kind === kind && (!session || e.event.session === session) && extra(e.event);
const exited = child => new Promise(resolve => { if (child.exitCode !== null || child.signalCode !== null) resolve(); else child.once('exit', () => resolve()); });
const alive = pid => { try { process.kill(pid, 0); return true; } catch { return false; } };
const replayLog = dir => { try { return fs.readFileSync(path.join(dir, 'replay-log.jsonl'), 'utf8').trim().split('\n').filter(Boolean).map(l => JSON.parse(l)); } catch { return []; } };

// A hub over an accounts folder and a state folder that outlive it, like the app across restarts.
function world(t, {binaries = replay} = {}) {
  const root = tmp('ok-dur-acct-'), stateDir = tmp('ok-dur-state-'), workspace = tmp('ok-dur-ws-');
  const hubs = [];
  const make = (options = {}) => {
    const hub = new AgentHub({store: new AccountStore(root), binaries, openExternal: () => {}, overkillExecutable: process.execPath, stateDir, ...options});
    hub.setOverkillTools(false);
    hubs.push(hub);
    return {hub, ...watch(hub)};
  };
  // The app dies without shutting down: its store stops taking writes and nothing else runs.
  const crash = async hub => { await hub.effects.stop(); await hub.processes.settled(); hub.durable.close(); };
  const account = async (hub, name, provider = 'claude', transcript = provider === 'claude' ? 'claude-session.jsonl' : 'codex-session.jsonl') => {
    const a = await hub.addAccount({name, provider});
    fs.copyFileSync(path.join(fixtures, 'replay', transcript), path.join(root, 'profiles', name, 'replay.jsonl'));
    return path.join(root, 'profiles', name);
  };
  t.after(async () => { for (const h of hubs) await h.closeAll().catch(() => {}); for (const d of [root, stateDir, workspace]) rm(d); });
  return {root, stateDir, workspace, make, crash, account};
}

// ------------------------------------------------------------------ store --
test('node:sqlite is available to the test runner and to the bundled Electron', () => {
  assert.ok(HubStore.available(), `node:sqlite failed to load: ${HubStore.unavailableReason()}`);
  const [major, minor] = process.versions.node.split('.').map(Number);
  assert.ok(major > 22 || (major === 22 && minor >= 13), `node ${process.versions.node} has node:sqlite without a flag`);
  // Electron is never launched here: its binary names the Node release it embeds.
  let exe = '';
  try { const dist = path.join(path.dirname(require.resolve('electron/package.json')), 'dist'); exe = fs.readdirSync(dist).map(f => path.join(dist, f)).find(f => /^electron(\.exe)?$/i.test(path.basename(f)) || /Electron$/.test(f)) || ''; } catch {}
  if (!exe) return;
  const fd = fs.openSync(exe, 'r'), size = fs.fstatSync(fd).size, chunk = Buffer.alloc(8 * 1024 * 1024);
  let found = '', sqliteSymbol = false, carry = '';
  for (let pos = 0; pos < size && (!found || !sqliteSymbol); pos += chunk.length) {
    const n = fs.readSync(fd, chunk, 0, chunk.length, pos);
    const text = carry + chunk.toString('latin1', 0, n);
    found ||= /nodejs\.org\/download\/release\/v(\d+\.\d+\.\d+)/.exec(text)?.[1] || '';
    sqliteSymbol ||= text.includes('node:sqlite');
    carry = text.slice(-64);
  }
  fs.closeSync(fd);
  assert.ok(found, 'the Electron binary names its Node release');
  const [emaj, emin] = found.split('.').map(Number);
  assert.ok(emaj > 22 || (emaj === 22 && emin >= 13), `Electron embeds Node ${found}, which has node:sqlite unflagged`);
  assert.ok(sqliteSymbol, 'the Electron binary includes node:sqlite');
});

test('store: events, projections, effects and the receipt commit together; a repeated command is a no-op', t => {
  const {dir, open} = scratch(t, 'ok-store-');
  const store = open(path.join(dir, 'h.sqlite'));
  const first = store.commit({stream: 'session:s1', commandId: 'create:s1', events: [{type: 'session.created', payload: {account: 'a', provider: 'claude', workspace: dir, spec: {name: 'a'}, mode: 'default'}}], effects: [{type: 'session.reattach', sessionId: 's1'}]});
  assert.equal(first.committed, true);
  const again = store.commit({stream: 'session:s1', commandId: 'create:s1', events: [{type: 'session.created', payload: {account: 'zzz', provider: 'codex', workspace: dir}}], effects: [{type: 'session.reattach', sessionId: 's1'}]});
  assert.equal(again.committed, false, 'the receipt stops a second application');
  assert.equal(store.session('s1').account, 'a');
  assert.equal(store.effectsFor('s1').length, 1, 'the effect was enqueued once');
  store.commit({stream: 'session:s1', events: [{type: 'session.cli', payload: {cliSessionId: 'abc'}}, {type: 'turn.started', payload: {text: 'go'}}, {type: 'request.opened', payload: {requestId: 'r1', kind: 'approval', view: {title: 'Allow Bash?'}}}]});
  let s = store.session('s1');
  assert.deepEqual([s.cliSessionId, s.turnState, s.turnSeq, s.lastPrompt], ['abc', 'running', 1, 'go']);
  assert.equal(store.pendingRequests('s1').length, 1);
  store.commit({stream: 'session:s1', events: [{type: 'turn.interrupted', payload: {note: 'cut short'}}]});
  s = store.session('s1');
  assert.equal(s.turnState, 'interrupted');
  assert.equal(store.pendingRequests('s1').length, 0, 'a restart cancels what was waiting');
  // A projection failure rolls back the events with it.
  assert.throws(() => store.commit({stream: 'session:s1', events: [{type: 'turn.ended', payload: {ok: true, text: 'x'}}, {type: 'team.created', payload: {id: null}}]}));
  assert.equal(store.session('s1').turnState, 'interrupted', 'nothing from the failed commit is visible');
  assert.equal(store.events('session:s1').map(e => e.type).join(','), 'session.created,session.cli,turn.started,request.opened,turn.interrupted');
  store.commit({stream: 'session:s1', events: [{type: 'session.closed', payload: {}}], cancelEffects: {sessionId: 's1'}});
  assert.equal(store.openSessions().length, 0);
  assert.equal(store.effectsFor('s1').length, 0, 'closing cancels its effects');
});

test('store: effects run when due, retry, and go back to pending after a crash', async t => {
  const {dir, open} = scratch(t, 'ok-fx-');
  const file = path.join(dir, 'h.sqlite');
  let store = open(file);
  const ran = [];
  let failOnce = true;
  const worker = new EffectWorker(store, {backoffMs: () => 0, handlers: {
    ok: async e => { ran.push(e.payload.n); },
    flaky: async e => { if (failOnce) { failOnce = false; throw new Error('first try fails'); } ran.push('flaky'); },
    later: async () => ({retryInMs: 60000}),
  }});
  worker.start();
  store.commit({stream: 'app', events: [], effects: [{type: 'ok', payload: {n: 1}}, {type: 'flaky'}, {type: 'later'}, {type: 'ok', payload: {n: 2}, availableAt: Date.now() + 3600000}]});
  await worker.drain();
  assert.deepEqual(ran, [1, 'flaky']);
  const rows = store.db.prepare('SELECT type, status, attempts FROM effects ORDER BY created_at, id').all().map(r => `${r.type}:${r.status}:${r.attempts}`).sort();
  assert.deepEqual(rows, ['flaky:succeeded:2', 'later:pending:1', 'ok:pending:0', 'ok:succeeded:1']);
  // A claimed effect when the process dies is pending again on the next start.
  const claimed = store.claimNext(Date.now() + 7200000);
  assert.equal(claimed.type, 'later');
  await worker.stop();
  store.close();
  store = open(file);
  assert.equal(store.reconcileEffects(), 1);
  assert.equal(store.effect(claimed.id).status, 'pending');
});

test('store: a process killed mid-transaction keeps every committed event and none of the open one', async t => {
  const {dir, open} = scratch(t, 'ok-crash-');
  const file = path.join(dir, 'h.sqlite');
  const script = `
    const {HubStore} = require(${JSON.stringify(path.join(__dirname, '..', 'src', 'hub-store.cjs'))});
    const store = new HubStore(${JSON.stringify(file)});
    for (let i = 1; i <= 3; i++) store.commit({stream: 'app', events: [{type: 'note', payload: {i}}]});
    store.db.exec('BEGIN IMMEDIATE');
    store.db.prepare("INSERT INTO events (event_id, stream, type, at, payload) VALUES ('torn', 'app', 'note', 0, '{\\"i\\":4}')").run();
    process.stdout.write('mid-transaction\\n');
    process.kill(process.pid, 'SIGKILL');`;
  const child = spawn(process.execPath, ['-e', script], {stdio: ['ignore', 'pipe', 'inherit'], windowsHide: true});
  let out = '';
  child.stdout.on('data', d => { out += d; });
  await exited(child);
  assert.match(out, /mid-transaction/);
  const store = open(file);
  assert.deepEqual(store.events('app').map(e => e.payload.i), [1, 2, 3]);
  store.commit({stream: 'app', events: [{type: 'note', payload: {i: 5}}]});
  assert.deepEqual(store.events('app').map(e => e.payload.i), [1, 2, 3, 5], 'the store keeps working after recovery');
});

test('store: a log truncated mid-write reloads to the last whole commit', t => {
  const {dir, open} = scratch(t, 'ok-torn-');
  const live = path.join(dir, 'live.sqlite'), copy = path.join(dir, 'copy.sqlite');
  const store = open(live);
  for (let i = 1; i <= 5; i++) store.commit({stream: 'app', events: [{type: 'note', payload: {i, pad: 'x'.repeat(2000)}}]});
  // Copy the database and its write-ahead log as a crash would leave them, then tear the last write.
  fs.copyFileSync(live, copy);
  fs.copyFileSync(`${live}-wal`, `${copy}-wal`);
  const size = fs.statSync(`${copy}-wal`).size;
  fs.truncateSync(`${copy}-wal`, size - 1500);
  const reopened = open(copy);
  const seen = reopened.events('app').map(e => e.payload.i);
  assert.ok(seen.length >= 1 && seen.length < 5, `the torn commit is dropped (kept ${seen.join(',')})`);
  assert.deepEqual(seen, seen.map((_, k) => k + 1), 'every surviving commit is whole and in order');
  reopened.commit({stream: 'app', events: [{type: 'note', payload: {i: 99}}]});
  assert.equal(reopened.events('app').at(-1).payload.i, 99);
});

// ------------------------------------------------------------------- wire --
test('wire: the line reader joins chunks, keeps multibyte characters, and bounds line length', async () => {
  const stream = new PassThrough(), got = [], over = [];
  wire.lineReader(stream, {maxLine: 20, onLine: l => got.push(l), onOversize: o => over.push(o)});
  const euro = Buffer.from('{"a":"€"}\n');
  stream.write(euro.subarray(0, 7)); stream.write(euro.subarray(7));
  stream.write('one\r\ntw'); stream.write('o\n\n');
  stream.write('x'.repeat(15)); stream.write('y'.repeat(15)); stream.write('z'.repeat(10) + '\nafter\n');
  stream.write('a'.repeat(25) + '\n');
  stream.end('tail without newline');
  await new Promise(resolve => stream.on('end', resolve));
  await tick();
  assert.deepEqual(got, ['{"a":"€"}', 'one', 'two', 'after', 'tail without newline']);
  assert.deepEqual(over.map(o => o.chars), [40, 25]);
});

test('wire: validators reject malformed messages and pass unknown ones through', () => {
  const bad = [
    ['{not json', /invalid JSON/], ['[1,2]', /not a JSON object/], ['{"no":"type"}', /without a type/],
    ['{"type":"assistant","message":"x"}', /without message/], ['{"type":"assistant","message":{"content":[{"type":"tool_use"}]}}', /tool_use/],
    ['{"type":"control_request","request":{}}', /control_request/], ['{"type":"result"}', /result without subtype/],
    ['{"type":"rate_limit_event"}', /rate_limit_info/], ['{"type":"system","subtype":"init","session_id":5}', /session_id/],
  ];
  for (const [line, reason] of bad) { const d = wire.decodeClaude(line); assert.equal(d.ok, false, line); assert.match(d.reason, reason, line); }
  assert.equal(wire.decodeClaude('{"type":"keep_alive"}').unknown, true);
  assert.equal(wire.decodeClaude('{"type":"assistant","message":{"content":[{"type":"text","text":"hi"},{"type":"thinking","thinking":"..."}]}}').ok, true);
  const rpcBad = [
    ['{"id":1}', /neither result nor error/], ['{"id":{"x":1},"result":1}', /id/], ['{"method":5}', /method/], ['{"jsonrpc":"2.0"}', /neither id nor method/],
    ['{"method":"turn/completed","params":{}}', /turn\/completed without turn/], ['{"method":"item/completed","params":{"item":"x"}}', /item\.type/],
    ['{"method":"x","params":[1]}', /not an object/], ['{"id":2,"error":"boom"}', /malformed error/],
  ];
  for (const [line, reason] of rpcBad) { const d = wire.decodeRpc(line); assert.equal(d.ok, false, line); assert.match(d.reason, reason, line); }
  assert.equal(wire.decodeRpc('{"id":3,"result":null}').kind, 'response');
  assert.equal(wire.decodeRpc('{"id":4,"method":"item/tool/requestUserInput","params":{}}').kind, 'request');
  assert.equal(wire.decodeRpc('{"method":"some/new/notification","params":{"anything":1}}').kind, 'notification');
});

test('claude replay: malformed and oversize lines become session warnings, are saved, and the turn still ends', async t => {
  const w = world(t);
  const {hub, events, next} = w.make();
  hub.maxLine = 1000;
  await w.account(hub, 'lead');
  const s = await hub.startSession({name: 'lead', workspace: w.workspace});
  await hub.send({session: s.id, text: 'hello'});
  const first = await next(ev('turn_end', s.id));
  assert.equal(first.event.text, 'Hi there');
  assert.equal(events.filter(ev('text_delta', s.id)).map(e => e.event.text).join(''), 'Hi there');
  assert.equal(events.filter(ev('warning', s.id)).length, 0, 'a clean transcript gives no warnings');
  await hub.send({session: s.id, text: 'noisy'});
  const end = await next(ev('turn_end', s.id, e => e.text === 'still here'));
  assert.equal(end.event.ok, true);
  const warnings = events.filter(ev('warning', s.id)).map(e => e.event.text);
  assert.equal(warnings.length, 4, warnings.join('\n'));
  assert.match(warnings[0], /invalid JSON/);
  assert.match(warnings[1], /without message/);
  assert.match(warnings[2], /control_request/);
  assert.match(warnings[3], /5,0\d\d characters, over the 1,000 limit/);
  assert.equal(hub.durable.events(`session:${s.id}`).filter(e => e.type === 'warning').length, 4, 'warnings are kept in the store');
  assert.equal(hub.durable.session(s.id).cliSessionId, 'replay-session-1');
  assert.equal(hub.accountLimits.get('lead').usedPercent, 42, 'the rate_limit_event reached the account usage state');
});

test('codex replay: malformed JSON-RPC is reported; partial and model-specific rate limits merge correctly', async t => {
  const w = world(t);
  const {hub, events, next} = w.make();
  await w.account(hub, 'cx', 'codex');
  const s = await hub.startSession({name: 'cx', workspace: w.workspace});
  await next(ev('usage', s.id));
  await hub.send({session: s.id, text: 'hello'});
  const end = await next(ev('turn_end', s.id));
  assert.equal(end.event.text, 'Hi there');
  const warnings = events.filter(ev('warning', s.id)).map(e => e.event.text);
  assert.equal(warnings.length, 3, warnings.join('\n'));
  assert.match(warnings[0], /invalid JSON/);
  assert.match(warnings[1], /item\.type/);
  assert.match(warnings[2], /neither result nor error/);
  // The partial update changed the 5-hour window and kept the weekly one; the other model's 100% was ignored.
  const usage = hub.session(s.id).usage;
  assert.deepEqual(usage.windows.map(x => [x.label, x.usedPercent]), [['5-hour', 64], ['Weekly', 10]]);
  assert.equal(usage.limited, false);
  assert.equal(hub.durable.session(s.id).cliSessionId, 'thr-replay-1');
});

// ---------------------------------------------------------- CLI versions --
test('cli version check: ranges, overrides, a refused broken CLI and a warning for limited support', async t => {
  assert.equal(compat.satisfies('2.1.319', '>=2.1.111'), true);
  assert.equal(compat.satisfies('2.1.110', '>=2.1.111'), false);
  assert.equal(compat.satisfies('0.155.9', '>=0.149.0 <0.156.0'), true);
  assert.equal(compat.satisfies('1.4.0', '^1.2'), true);
  assert.equal(compat.satisfies('2.0.0', '^1.2 || >=3'), false);
  assert.deepEqual(compat.rate(compat.DEFAULT_COMPATIBILITY, 'claude', '2.1.319 (Claude Code)'), {cli: 'claude', version: '2.1.319', status: 'supported', recommended: '>=2.1.111'});
  assert.equal(compat.rate(compat.DEFAULT_COMPATIBILITY, 'codex', 'codex-cli 0.171.0-alpha.13').status, 'supported');
  assert.equal(compat.rate(compat.DEFAULT_COMPATIBILITY, 'codex', 'codex-cli 0.140.2').status, 'broken');
  assert.equal(compat.rate(compat.DEFAULT_COMPATIBILITY, 'claude', 'garbage').status, 'unknown');
  // Its own copy of the CLI, so the version answer is not shared with other tests.
  const bin = tmp('ok-dur-bin-'); t.after(() => rm(bin));
  const cli = path.join(bin, 'claude-cli.cjs');
  fs.copyFileSync(path.join(fixtures, 'fake-replay.cjs'), cli);
  const w = world(t, {binaries: () => ({command: process.execPath, prefix: [cli]})});
  const {hub, events, next} = w.make();
  const dir = await w.account(hub, 'lead');
  fs.writeFileSync(path.join(dir, 'fake-version'), '1.0.3 (Claude Code)');
  await assert.rejects(hub.startSession({name: 'lead', workspace: w.workspace}), /Claude Code 1\.0\.3 does not work with this version of Overkill.*>=2\.1\.111/);
  // An update (a changed binary file) is asked again; a version with limited support starts with a warning.
  fs.writeFileSync(path.join(dir, 'fake-version'), '2.0.5 (Claude Code)');
  fs.appendFileSync(cli, '\n// updated\n');
  const s = await hub.startSession({name: 'lead', workspace: w.workspace});
  const warn = await next(ev('warning', s.id));
  assert.equal(warn.event.code, 'cli_version');
  assert.match(warn.event.text, /2\.0\.5 works with limited compatibility/);
  // The table is configuration: cli-compat.json replaces an entry.
  fs.writeFileSync(path.join(w.root, 'cli-compat.json'), JSON.stringify([{cli: 'claude', ranges: [{range: '>=2.0.0', status: 'supported'}]}]));
  const {hub: hub2, events: events2} = w.make({stateDir: false});
  const s2 = await hub2.startSession({name: 'lead', workspace: w.workspace});
  assert.equal(events2.filter(ev('warning', s2.id)).length, 0);
  assert.equal(events.filter(ev('warning', s.id)).length, 1);
});

// ----------------------------------------------------------------- restart --
test('restart: a Claude session cut short mid-turn comes back, its orphaned CLI is stopped, and it continues with --resume', async t => {
  const w = world(t);
  const one = w.make();
  const dir = await w.account(one.hub, 'lead');
  await one.hub.setDefaultModes({claude: 'bypassPermissions'});
  const s = await one.hub.startSession({name: 'lead', workspace: w.workspace});
  await one.hub.send({session: s.id, text: 'hello'});
  await one.next(ev('turn_end', s.id));
  await one.hub.send({session: s.id, text: 'work slowly'});
  await one.next(ev('tool', s.id, e => e.status === 'running'));
  const orphan = one.hub.session(s.id).child;
  await w.crash(one.hub);
  assert.ok(alive(orphan.pid), 'the CLI outlived the crashed app');

  const two = w.make();
  const report = await two.hub.recover();
  assert.equal(report.restored, 1);
  assert.equal(report.interrupted, 1);
  assert.equal(report.continued, 1);
  assert.deepEqual(report.orphans.killed.map(r => r.pid), [orphan.pid], 'the orphan was identified by pid and start time');
  await exited(orphan);
  const restored = two.hub.session(s.id);
  assert.equal(restored.info().restored.interrupted, true);
  assert.match(restored.info().restored.note, /cut short.*continuing now/);
  const end = await two.next(ev('turn_end', s.id));
  assert.equal(end.event.text, 'continued after the restart');
  const sent = two.events.find(ev('message', s.id, e => e.role === 'user'));
  assert.equal(sent.event.text, CONTINUE_PROMPT);
  const starts = replayLog(dir).filter(l => l.start);
  assert.equal(starts.length, 2);
  assert.deepEqual(starts[1].start.slice(starts[1].start.indexOf('--resume'), starts[1].start.indexOf('--resume') + 2), ['--resume', 'replay-session-1']);
  assert.ok(starts[1].start.includes('bypassPermissions'), 'it comes back in the mode it had');
  const backlog = two.hub.backlog(s.id);
  assert.ok(backlog.events.some(e => e.kind === 'info' && /cut short/.test(e.text)), 'a window opened later still sees the note');
  assert.equal(two.hub.durable.session(s.id).continueCount, 1);
});

test('restart: a session in an attended mode comes back resumable and resumes its conversation on the next message', async t => {
  const w = world(t);
  const one = w.make();
  const dir = await w.account(one.hub, 'lead');
  const s = await one.hub.startSession({name: 'lead', workspace: w.workspace});
  const gone = await one.hub.startSession({name: 'lead', workspace: w.workspace});
  await one.hub.closeSession(gone.id);
  await one.hub.send({session: s.id, text: 'work slowly'});
  await one.next(ev('tool', s.id, e => e.status === 'running'));
  await w.crash(one.hub);

  const two = w.make();
  const report = await two.hub.recover();
  assert.equal(report.restored, 1, 'a session you closed stays closed');
  assert.equal(report.continued, 0);
  const restored = two.hub.session(s.id);
  assert.equal(restored.status, 'resumable');
  assert.match(restored.info().restored.note, /Send a message to carry on/);
  assert.equal(two.hub.listSessions().find(x => x.id === s.id).status, 'resumable');
  assert.equal(replayLog(dir).filter(l => l.start).length, 2, 'no CLI starts until you send a message');
  await two.hub.send({session: s.id, text: 'hello'});
  const end = await two.next(ev('turn_end', s.id));
  assert.equal(end.event.text, 'Hi there');
  const starts = replayLog(dir).filter(l => l.start);
  assert.ok(starts.at(-1).start.includes('--resume') && starts.at(-1).start.includes('replay-session-1'));
  assert.equal(two.hub.durable.session(s.id).turnState, 'idle');
});

test('restart: quitting keeps open sessions (not interrupted) and a Codex thread resumes with thread/resume', async t => {
  const w = world(t);
  const one = w.make();
  const dir = await w.account(one.hub, 'cx', 'codex');
  await one.hub.setDefaultModes({codex: 'full'});
  const s = await one.hub.startSession({name: 'cx', workspace: w.workspace});
  await one.hub.send({session: s.id, text: 'hello'});
  await one.next(ev('turn_end', s.id));
  await one.hub.closeAll();

  const two = w.make();
  const report = await two.hub.recover();
  assert.deepEqual([report.restored, report.interrupted], [1, 0]);
  await two.next(ev('status', s.id, e => e.status === 'idle'));
  const resumed = replayLog(dir).find(l => l.method === 'thread/resume');
  assert.equal(resumed.params.threadId, 'thr-replay-1', 'full access reattaches by itself, resuming the thread');
  await two.hub.send({session: s.id, text: 'hello'});
  assert.equal((await two.next(ev('turn_end', s.id))).event.text, 'Hi there');
});

test('restart: a Codex turn cut short continues on the same thread', async t => {
  const w = world(t);
  const one = w.make();
  const dir = await w.account(one.hub, 'cx', 'codex');
  await one.hub.setRestartResume('always');
  const s = await one.hub.startSession({name: 'cx', workspace: w.workspace});
  await one.hub.send({session: s.id, text: 'work slowly'});
  await one.next(ev('tool', s.id, e => e.status === 'running'));
  await w.crash(one.hub);
  const two = w.make();
  assert.equal((await two.hub.recover()).continued, 1);
  assert.equal((await two.next(ev('turn_end', s.id))).event.text, 'continued after the restart');
  const log = replayLog(dir);
  assert.equal(log.find(l => l.method === 'thread/resume').params.threadId, 'thr-replay-1');
  assert.ok(log.some(l => l.method === 'turn/start' && l.params.input.some(p => p.text === CONTINUE_PROMPT)));
});

test('restart: a usage-limit resume armed before the restart fires after it', async t => {
  const w = world(t);
  const one = w.make();
  one.hub.resumeGraceMs = 50;
  await w.account(one.hub, 'lead');
  const s = await one.hub.startSession({name: 'lead', workspace: w.workspace});
  await one.hub.send({session: s.id, text: 'limit please'});
  const armed = (await one.next(ev('resume', s.id, e => e.at > 0))).event;
  assert.equal(armed.known, true);
  await w.crash(one.hub);
  assert.ok(armed.at > Date.now() + 600000, 'the crash came before the reset');
  const file = path.join(w.stateDir, 'agent-hub.sqlite');
  const before = new HubStore(file);
  const pending = before.effectsFor(s.id).filter(e => e.type === 'limit.resume');
  assert.deepEqual(pending.map(e => [e.status, e.availableAt]), [['pending', armed.at]], 'the resume is a durable effect due at the reset');
  // The reset time arrives while the app is closed (the clock is not waited on).
  before.db.prepare("UPDATE effects SET available_at = ? WHERE type = 'limit.resume' AND status = 'pending'").run(Date.now());
  before.close();

  const two = w.make();
  two.hub.resumeGraceMs = 50;
  const end = two.next(ev('turn_end', s.id, e => e.ok));
  await two.hub.recover();
  const restored = two.hub.session(s.id);
  assert.equal(restored.info().restored.interrupted, false);
  assert.equal((await end).event.text, 'picked the task back up');
  const sent = two.events.find(ev('message', s.id, e => e.role === 'user'));
  assert.match(sent.event.text, /usage limit has reset/);
  assert.equal(two.hub.durable.effectsFor(s.id).length, 0, 'the resume ran once');
});

// --------------------------------------------------------------- processes --
test('processes: orphans are stopped only when their start time still matches (pid reuse simulated)', async t => {
  const store = new HubStore(':memory:');
  t.after(() => store.close());
  const os_ = new Map([[process.pid, {pid: process.pid, ppid: 1, startTime: 'me'}], [101, {pid: 101, ppid: 9, startTime: 'cli-101'}], [102, {pid: 102, ppid: 9, startTime: 'someone-else'}], [104, {pid: 104, ppid: 9, startTime: 'cli-104'}], [900, {pid: 900, ppid: 1, startTime: 'owner-900'}], [105, {pid: 105, ppid: 900, startTime: 'cli-105'}]]);
  const killed = [];
  const identities = async pids => new Map(pids.filter(p => os_.has(p)).map(p => [p, os_.get(p)]));
  const kill = async pid => { killed.push(pid); os_.delete(pid); };
  const old = {ownerId: 'old', ownerPid: 555, ownerStart: 'gone', hostname: os.hostname()};
  store.recordProcess({id: 'a', pid: 101, startTime: 'cli-101', kind: 'claude', session: 's1', ...old});      // still ours: stop it
  store.recordProcess({id: 'b', pid: 102, startTime: 'cli-102', kind: 'codex', session: 's2', ...old});       // pid reused by another program
  store.recordProcess({id: 'c', pid: 104, startTime: '', kind: 'claude', session: 's3', ...old});             // never identified
  store.recordProcess({id: 'd', pid: 103, startTime: 'cli-103', kind: 'claude', session: 's4', ...old});      // already gone
  store.recordProcess({id: 'e', pid: 105, startTime: 'cli-105', kind: 'claude', session: 's5', ownerId: 'live', ownerPid: 900, ownerStart: 'owner-900', hostname: os.hostname()}); // another instance is alive
  store.recordProcess({id: 'f', pid: 101, startTime: 'cli-101', kind: 'claude', session: 's6', ...old, hostname: 'another-computer'});
  const registry = new ProcessRegistry({store, identities, kill});
  await registry.init();
  const report = await registry.cleanupOrphans();
  assert.deepEqual(killed, [101]);
  assert.deepEqual(report.killed.map(r => r.id), ['a']);
  assert.deepEqual(report.skipped.map(r => [r.id, r.reason]), [['b', 'pid reused'], ['c', 'no start time recorded'], ['d', 'not running']]);
  assert.deepEqual(report.kept.map(r => r.id), ['e']);
  assert.deepEqual(store.listProcesses().map(r => r.id).sort(), ['e', 'f'], 'records that can never authorize a kill are forgotten');
});

test('processes: a real orphaned child is stopped with its tree; a reused pid is left alone', async t => {
  const store = new HubStore(':memory:');
  t.after(() => store.close());
  const keepAlive = ['-e', 'process.stdin.resume(); process.stdout.write("up\\n")'];
  const orphan = spawn(process.execPath, keepAlive, {stdio: ['pipe', 'pipe', 'ignore'], windowsHide: true});
  const bystander = spawn(process.execPath, keepAlive, {stdio: ['pipe', 'pipe', 'ignore'], windowsHide: true});
  t.after(() => { for (const c of [orphan, bystander]) if (c.exitCode === null) c.kill(); });
  await Promise.all([orphan, bystander].map(c => new Promise(resolve => c.stdout.once('data', resolve))));
  const before = new ProcessRegistry({store});
  await before.init();
  before.register(orphan, {kind: 'claude', session: 's1'});
  await before.settled();
  const rec = store.listProcesses().find(r => r.pid === orphan.pid);
  assert.ok(rec.startTime, 'the OS start time was recorded without admin rights');
  // A record whose pid now belongs to a different process start must not be signalled.
  store.recordProcess({id: 'reused', pid: bystander.pid, startTime: `${rec.startTime}-not-the-same`, kind: 'codex', ownerId: before.ownerId, ownerPid: process.pid, ownerStart: before.owner.startTime, hostname: os.hostname()});
  orphan.removeAllListeners('exit'); // as after a crash: nobody forgets the record
  const after = new ProcessRegistry({store});
  await after.init();
  const report = await after.cleanupOrphans();
  await exited(orphan);
  assert.deepEqual(report.killed.map(r => r.pid), [orphan.pid]);
  assert.deepEqual(report.skipped.map(r => [r.pid, r.reason]), [[bystander.pid, 'pid reused']]);
  assert.equal(alive(bystander.pid), true, 'the process that reused the pid is untouched');
  const seen = await osIdentities([bystander.pid]);
  assert.ok(seen.get(bystander.pid)?.startTime);
});

// -------------------------------------------------------------- delegation --
async function teamWorld(t) {
  const w = world(t, {binaries: classic});
  const one = w.make();
  await one.hub.addAccount({name: 'cx', provider: 'codex'});
  await one.hub.addAccount({name: 'c1', provider: 'claude'});
  await one.hub.addAccount({name: 'c2', provider: 'claude'});
  return {w, one};
}
const call = async (hub, teamId, name, args = {}) => {
  const r = await hub.teamRpc(teamId, 'tools/call', {name, arguments: args});
  const text = r.content.map(c => c.text).join('');
  if (r.isError) throw new Error(text);
  return JSON.parse(text);
};

test('delegation: on autopilot a report reaches the idle lead by itself; otherwise it rides along with the next turn', async t => {
  const {w, one} = await teamWorld(t);
  const {hub, next, events} = one;
  // Autopilot: no wait_for_reports call, the idle orchestrator gets a Team update message.
  const auto = await hub.startTeam({orchestrator: 'cx', workspace: w.workspace, approvals: 'full'});
  const worker = await call(hub, auto.team.id, 'start_worker', {account: 'c1', task: 'say hello'});
  const update = await next(ev('message', auto.session.id, e => e.role === 'user' && /Team update:/.test(e.text)));
  assert.match(update.event.text, new RegExp(`Report from ${worker.worker} \\(c1\\):\\nHello`));
  await next(ev('turn_end', auto.session.id));
  const box = hub.teamMailbox(auto.team.id, {undelivered: false});
  assert.deepEqual(box.map(m => [m.kind, m.via]), [['report', 'message']]);

  // Approvals by me: the report waits in the mailbox until the lead's next turn.
  const manual = await hub.startTeam({orchestrator: 'cx', workspace: w.workspace, approvals: 'me'});
  const w2 = await call(hub, manual.team.id, 'start_worker', {account: 'c2', task: 'say hello'});
  await next(ev('turn_end', w2.session_tab));
  await tick(); await tick();
  assert.equal(events.filter(ev('message', manual.session.id, e => /Team update/.test(e.text))).length, 0, 'not delivered on its own');
  assert.equal(hub.teamMailbox(manual.team.id).length, 1);
  const mark = events.length;
  await hub.send({session: manual.session.id, text: 'how is it going?'});
  const carried = await next(ev('message', manual.session.id, e => e.role === 'user'));
  assert.match(carried.event.text, /^Team update:\n\nReport from c2-1 \(c2\):\nHello\n\n---\n\nMessage:\n\nhow is it going\?$/);
  await next(ev('turn_end', manual.session.id), mark); // marked delivered once the CLI has taken the turn
  assert.equal(hub.teamMailbox(manual.team.id).length, 0);
  assert.equal(hub.teamMailbox(manual.team.id, {undelivered: false})[0].via, 'next_turn');

  // wait_for_reports still works, and marks what it returns as delivered.
  const w3 = await call(hub, manual.team.id, 'start_worker', {account: 'auto:claude', task: 'say hello'});
  assert.match(w3.picked_because, /^c[12]: 0% of its tightest usage window used/);
  const got = await call(hub, manual.team.id, 'wait_for_reports', {workers: [w3.worker], timeout_seconds: 30});
  assert.deepEqual(got.reports.map(r => r.report), ['Hello']);
  assert.ok(hub.teamMailbox(manual.team.id, {undelivered: false}).some(m => m.via === 'wait_for_reports'));
});

test('delegation: undelivered reports survive a restart and reach the restored lead', async t => {
  const {w, one} = await teamWorld(t);
  const team = await one.hub.startTeam({orchestrator: 'cx', workspace: w.workspace, approvals: 'me'});
  const worker = await call(one.hub, team.team.id, 'start_worker', {account: 'c1', task: 'say hello'});
  await one.next(ev('turn_end', worker.session_tab));
  assert.equal(one.hub.teamMailbox(team.team.id).length, 1);
  await w.crash(one.hub);

  const two = w.make();
  const report = await two.hub.recover();
  assert.equal(report.restored, 2);
  const restoredTeam = two.hub.teams().find(x => x.id === team.team.id);
  assert.equal(restoredTeam.orchestrator, team.session.id);
  assert.deepEqual(restoredTeam.workers.map(x => [x.id, x.session]), [[worker.worker, worker.session_tab]]);
  const lead = two.hub.session(team.session.id);
  assert.match(lead.mcpServers['overkill-team'].env.OVERKILL_BRIDGE_URL, /^http:\/\/127\.0\.0\.1:\d+\/mcp$/, 'a fresh bridge token for the new run');
  const mark = two.events.length;
  await two.hub.send({session: team.session.id, text: 'anything new?'});
  const carried = await two.next(ev('message', team.session.id, e => e.role === 'user'));
  assert.match(carried.event.text, /Report from c1-1 \(c1\):\nHello[\s\S]*Message:\n\nanything new\?/);
  await two.next(ev('turn_end', team.session.id), mark);
  assert.equal(two.hub.teamMailbox(team.team.id).length, 0);
  const status = await call(two.hub, team.team.id, 'worker_status');
  assert.equal(status.workers[0].worker, worker.worker);
});

// ---------------------------------------------------------- account choice --
test('account choice: auto picks by measured usage, skips accounts in a limit window, and remembers across restarts', async t => {
  const w = world(t);
  const one = w.make();
  for (const name of ['a', 'b', 'c']) await w.account(one.hub, name);
  const xDir = await w.account(one.hub, 'x', 'codex');
  const turn = async (name, text) => { const s = await one.hub.startSession({name, workspace: w.workspace}); await one.hub.send({session: s.id, text}); await one.next(ev('turn_end', s.id)); return s; };
  await turn('a', 'busy please');      // 90% used, allowed
  await turn('b', 'blocked please');   // weekly limit hit, resets tomorrow
  assert.equal((await one.hub.chooseAccount('claude')).account.name, 'c', 'no measurement counts as unused');
  await turn('c', 'half please');      // 50%
  const pick = await one.hub.chooseAccount('claude');
  assert.equal(pick.account.name, 'c');
  assert.deepEqual(pick.skipped, ['b']);
  const info = await one.hub.startSession({name: 'auto', provider: 'claude', workspace: w.workspace});
  assert.equal(info.account, 'c');
  assert.ok(one.events.some(ev('info', info.id, e => /^Picked c: 50%.*Skipped \(usage limit\): b\./.test(e.text))));
  // Extra usage that is allowed is not a limit.
  await turn('a', 'overage please');
  assert.equal(one.hub.limitBlocked(one.hub.accountLimits.get('a')), false);
  // Codex: account/rateLimits/updated at 100% puts the only Codex account in a limit window. The hub
  // reads the limits again after a limit hit, and a real Codex then reports the same window as reached.
  const replayFile = path.join(xDir, 'replay.jsonl');
  fs.writeFileSync(replayFile, fs.readFileSync(replayFile, 'utf8').replace('"primary":{"usedPercent":30,', '"rateLimitReachedType":"primary","primary":{"usedPercent":100,'));
  const x = await turn('x', 'limit please');
  await one.next(ev('resume', x.id, e => e.at > 0)); // after the second read
  await assert.rejects(one.hub.chooseAccount('codex'), /Every Codex account is over its usage limit until/);
  await one.hub.closeAll();

  const two = w.make();
  assert.equal(two.hub.limitBlocked(two.hub.accountLimits.get('b')), true, 'limit state is kept in the store');
  assert.equal((await two.hub.chooseAccount('claude', {exclude: ['c']})).account.name, 'a');
});
