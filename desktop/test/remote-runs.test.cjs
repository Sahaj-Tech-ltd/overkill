'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {RemoteRuns, checkTarget, cliArgv, launchScript, shq} = require('../src/remote-runs.cjs');
const {makeRemoteHome} = require('./fixtures/remote-home.cjs');
const {startDaytona, startE2B} = require('./fixtures/fake-sandboxes.cjs');

const FAKE_SSH = path.join(__dirname, 'fixtures', 'fake-ssh.cjs');
const NASTY = `it's "quoted" $(touch pwned1) \`touch pwned2\` $HOME \\ back\\slash\nsecond line; rm -rf ~/nothing && echo hi | cat > pwned3 'end`;

function setup(t, {setsid = false, tickMs = 40} = {}) {
  const remote = makeRemoteHome({setsid});
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-remote-runs-'));
  const sshLog = path.join(dir, 'ssh.log');
  const binaries = name => {
    if (name !== 'ssh') throw new Error(`unexpected binary ${name}`);
    return {command: process.execPath, prefix: [FAKE_SSH, '--fake-home', remote.home, '--fake-log', sshLog]};
  };
  const file = path.join(dir, 'remote-runs.json');
  const instances = [];
  const make = (extra = {}) => {
    const runs = new RemoteRuns({file, binaries, tickMs, waitMs: 10, ...SLOW, ...extra});
    const events = [];
    let polls = 0;
    const tick = runs.pollRun.bind(runs);
    runs.pollRun = async run => { polls++; return tick(run); };
    runs.on('event', e => events.push({...e, poll: polls}));
    instances.push(runs);
    return {runs, events};
  };
  t.after(async () => {
    for (const r of instances) {
      await release(remote, r);
      await r.close();
    }
    remote.cleanup();
    fs.rmSync(dir, {recursive: true, force: true});
  });
  return {remote, dir, file, make, sshLog, ssh: {name: 'box', type: 'ssh', host: 'me@box'}};
}
// Generous limits: Windows process start-up can take seconds each on a loaded machine.
const SLOW = {execTimeoutMs: 240000};
async function waitFor(check, what, timeout = 400000) {
  const end = Date.now() + timeout;
  for (;;) {
    const value = check();
    if (value) return value;
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`);
    await new Promise(r => setTimeout(r, 25));
  }
}
// Lets a gated fake CLI finish and stops anything still running, so no process outlives a failed test.
async function release(remote, runs) {
  try { fs.writeFileSync(path.join(remote.home, 'release'), ''); } catch {}
  for (const run of runs.runs) if (['running', 'starting'].includes(run.status)) await runs.stop(run.id).catch(() => {});
}
const done = (runs, id) => () => ['finished', 'failed', 'stopped'].includes(runs.get(id).status);

test('shell quoting survives a POSIX shell round trip', async t => {
  const remote = makeRemoteHome();
  t.after(() => remote.cleanup());
  for (const value of [NASTY, "'", "''", '', 'a\'b"c$d`e\\f\n\tg', '-rf']) {
    const r = await remote.runScript(`printf '%s' ${shq(value)}`);
    assert.equal(r.stdout.toString('utf8'), value);
  }
  const run = {id: 'rabc', provider: 'claude', runtime: {cli: ''}, permissionMode: 'acceptEdits', model: '', workspace: '~/w', sessionId: ''};
  assert.deepEqual(cliArgv(run, '--help me', false).slice(0, 3), ['claude', '-p', ' --help me'], 'a prompt starting with - is not read as an option');
  assert.match(launchScript(run, 1, cliArgv(run, 'x', false)), /nohup setsid sh/);
});

test('ssh run: starts detached, streams events incrementally, finishes, persists', async t => {
  const {remote, make, file, sshLog, ssh} = setup(t);
  fs.mkdirSync(path.join(remote.home, "my proj's"));
  const {runs, events} = make();
  const started = await runs.start({runtime: ssh, account: 'lead', workspace: "~/my proj's", prompt: `slow ${NASTY}`, provider: 'claude'});
  assert.equal(started.status, 'running');
  assert.equal(started.where, 'me@box');
  const first = await waitFor(() => events.find(e => e.kind === 'text_final'), 'the first message');
  assert.equal(runs.get(started.id).status, 'running');
  fs.writeFileSync(path.join(remote.home, 'release'), '');
  await waitFor(done(runs, started.id), 'the run to finish');
  const run = runs.get(started.id);
  assert.equal(run.status, 'finished', run.error);
  assert.equal(run.lastAnswer, 'All tests pass.');
  assert.equal(run.costUsd, 0.12);
  assert.match(run.sessionId, /^sess-\d+$/);
  assert.equal(run.segments.length, 1);

  const kinds = events.filter(e => e.run === started.id).map(e => e.kind);
  for (const kind of ['status', 'message', 'info', 'text_final', 'tool', 'plan', 'stats', 'turn_end']) assert.ok(kinds.includes(kind), `emits ${kind}`);
  const tool = events.filter(e => e.kind === 'tool');
  assert.deepEqual(tool.map(e => [e.name, e.status]), [['Bash', 'running'], ['Bash', 'completed']]);
  assert.equal(tool[1].output, '12 passing');
  const end = events.find(e => e.kind === 'turn_end');
  assert.equal(end.ok, true); assert.equal(end.text, 'All tests pass.'); assert.equal(end.costUsd, 0.12);
  assert.equal(first.text, 'Looking at the code');
  assert.ok(end.poll > first.poll, 'the answer arrived in a later poll than the first message');

  // The exact prompt reached the CLI's argv; nothing in it was executed.
  const [argv] = remote.argvs();
  assert.deepEqual(argv.slice(0, 3), ['claude', '-p', `slow ${NASTY}`]);
  assert.deepEqual(argv.slice(3), ['--output-format', 'stream-json', '--verbose', '--permission-mode', 'acceptEdits']);
  assert.match(remote.cwd(0), /my proj's$/);
  for (const f of ['pwned1', 'pwned2', 'pwned3']) {
    assert.equal(fs.existsSync(path.join(remote.home, f)), false, `${f} not created`);
    assert.equal(fs.existsSync(path.join(remote.home, "my proj's", f)), false, `${f} not created in the workspace`);
  }
  // ssh never carried the prompt on its command line (the script goes over stdin).
  for (const line of fs.readFileSync(sshLog, 'utf8').trim().split('\n')) assert.deepEqual(JSON.parse(line).argv.slice(-2), ['me@box', 'sh -s']);

  // The status flips in memory first, then the file is written.
  const saved = await waitFor(() => { const list = JSON.parse(fs.readFileSync(file, 'utf8')); return list[0].status === 'finished' && list; }, 'the saved status');
  assert.equal(saved[0].status, 'finished');
  assert.ok(saved[0].offset > 0);

  const history = await runs.history(started.id);
  assert.deepEqual(history.filter(e => e.kind === 'text_final').map(e => e.text), ['Looking at the code', 'All tests pass.']);
  assert.equal(history[0].kind, 'message');
});

test('continue resumes the same conversation as a new segment', async t => {
  const {remote, make, ssh} = setup(t);
  const {runs, events} = make();
  const {id} = await runs.start({runtime: ssh, account: 'lead', workspace: '~', prompt: 'first', provider: 'claude', model: 'opus', permissionMode: 'plan'});
  await waitFor(done(runs, id), 'first segment');
  const sid = runs.get(id).sessionId;
  await assert.rejects(runs.continue('nope', 'x'), /gone/);
  await runs.continue(id, 'second');
  assert.equal(runs.get(id).status, 'running');
  await assert.rejects(runs.continue(id, 'third'), /Wait for the run to finish/);
  await waitFor(done(runs, id), 'second segment');
  const run = runs.get(id);
  assert.equal(run.status, 'finished', run.error);
  assert.equal(run.sessionId, sid);
  assert.equal(run.lastAnswer, `Continued ${sid}`);
  assert.equal(run.costUsd, 0.17);
  assert.deepEqual(run.segments.map(s => [s.n, s.status, s.costUsd]), [[1, 'finished', 0.12], [2, 'finished', 0.05]]);
  const argv = remote.argvs()[1];
  assert.deepEqual(argv.slice(-4), ['--model', 'opus', '--resume', sid]);
  assert.ok(argv.includes('plan'));
  assert.equal(events.filter(e => e.kind === 'turn_end').length, 2);
  assert.equal(events.filter(e => e.kind === 'text_final' && e.text === 'Looking at the code').length, 1, 'the first segment is not replayed');
});

test('stop kills the remote process', async t => {
  const {remote, make, ssh} = setup(t);
  const {runs, events} = make();
  const {id} = await runs.start({runtime: ssh, account: 'lead', workspace: '~', prompt: 'hang forever', provider: 'claude'});
  await waitFor(() => events.some(e => e.kind === 'text_final' && e.text === 'still going'), 'output from the hanging run');
  const stopped = await runs.stop(id);
  assert.equal(stopped.status, 'stopped');
  assert.equal(stopped.segments[0].status, 'stopped');
  const dir = path.join(remote.home, '.overkill-runs', id);
  const pids = ['pid', 'cli.pid'].map(f => fs.readFileSync(path.join(dir, f), 'utf8').trim());
  const alive = await remote.runScript(pids.map(p => `kill -0 ${p} 2>/dev/null && echo alive`).join('; ') + '; true');
  assert.equal(alive.stdout.toString().trim(), '', 'no process left');
  const size = fs.statSync(path.join(dir, 'out.jsonl')).size;
  await new Promise(r => setTimeout(r, 400));
  assert.equal(fs.statSync(path.join(dir, 'out.jsonl')).size, size, 'output stopped growing');
  assert.equal((await runs.stop(id)).status, 'stopped', 'stopping twice is harmless');
});

test('a crash fails the run with the err.log tail; not signed in is called out', async t => {
  const {make, ssh} = setup(t);
  const {runs, events} = make();
  const crash = await runs.start({runtime: ssh, account: 'lead', workspace: '~', prompt: 'crash now', provider: 'claude'});
  const login = await runs.start({runtime: ssh, account: 'lead', workspace: '~', prompt: 'nologin', provider: 'claude'});
  await waitFor(() => done(runs, crash.id)() && done(runs, login.id)(), 'both runs to end');
  const c = runs.get(crash.id);
  assert.equal(c.status, 'failed');
  assert.match(c.error, /exit 3/);
  assert.match(c.error, /the model exploded/);
  assert.ok(events.some(e => e.run === crash.id && e.kind === 'error' && /exploded/.test(e.message)));
  const l = runs.get(login.id);
  assert.equal(l.status, 'failed');
  assert.equal(l.needsLogin, true);
  assert.match(l.error, /not signed in/);
  await assert.rejects(runs.continue(crash.id, 'again'), /never started a conversation/);
});

test('a missing workspace or unreachable host is reported', async t => {
  const {make, ssh} = setup(t);
  const {runs} = make();
  const {id} = await runs.start({runtime: ssh, account: 'lead', workspace: '/no/such/dir', prompt: 'hi', provider: 'claude'});
  await waitFor(done(runs, id), 'the run to fail');
  assert.match(runs.get(id).error, /exit|no such|not found|can't cd/i);
  await assert.rejects(runs.start({runtime: {...ssh, host: 'down-host'}, account: 'lead', workspace: '~', prompt: 'hi'}), /Connection refused/);
  assert.equal(runs.list().find(r => r.where === 'down-host').status, 'failed', 'the failed start stays listed');
  await assert.rejects(runs.start({runtime: ssh, account: 'lead', workspace: 'relative/dir', prompt: 'hi'}), /absolute path/);
  await assert.rejects(runs.start({runtime: ssh, account: 'lead', workspace: '~', prompt: '  '}), /Write the prompt/);
  await assert.rejects(runs.start({runtime: {type: 'docker-run', name: 'x', image: 'node'}, account: 'lead', prompt: 'hi'}), /SSH host, a Daytona/);
});

test('a new instance picks up a running run from its saved offset', async t => {
  const {remote, make, file, ssh} = setup(t);
  const a = make();
  const {id} = await a.runs.start({runtime: ssh, account: 'lead', workspace: '~', prompt: 'slow please', provider: 'claude'});
  await waitFor(() => a.events.some(e => e.kind === 'text_final'), 'the first event');
  await a.runs.close();
  fs.writeFileSync(path.join(remote.home, 'release'), '');
  const seenByA = a.events.filter(e => ['text_final', 'tool', 'plan', 'turn_end'].includes(e.kind)).length;
  assert.equal(a.runs.get(id).status, 'running');
  assert.ok(JSON.parse(fs.readFileSync(file, 'utf8'))[0].offset > 0);

  const b = make();
  const listed = await b.runs.load();
  assert.equal(listed[0].status, 'running');
  await waitFor(done(b.runs, id), 'B to see the run finish');
  assert.equal(b.runs.get(id).status, 'finished', b.runs.get(id).error);
  const seenByB = b.events.filter(e => ['text_final', 'tool', 'plan', 'turn_end'].includes(e.kind));
  assert.equal(seenByA + seenByB.length, 6, 'every event exactly once across the two instances');
  assert.ok(!seenByB.some(e => e.kind === 'text_final' && e.text === 'Looking at the code'), 'B does not replay what A showed');
  assert.ok(seenByB.some(e => e.kind === 'turn_end'));
});

test('remove deletes the remote run folder and forgets the run', async t => {
  const {remote, make, file, ssh} = setup(t);
  const {runs} = make();
  const {id} = await runs.start({runtime: ssh, account: 'lead', workspace: '~', prompt: 'hang', provider: 'claude'});
  assert.ok(fs.existsSync(path.join(remote.home, '.overkill-runs', id)));
  assert.deepEqual(await runs.remove(id), {removed: true});
  assert.equal(fs.existsSync(path.join(remote.home, '.overkill-runs', id)), false);
  assert.deepEqual(runs.list(), []);
  assert.deepEqual(JSON.parse(fs.readFileSync(file, 'utf8')), []);
  assert.throws(() => runs.get(id), /gone/);
});

test('codex runs: exec --json events, resume by thread id, setsid when present', async t => {
  const {remote, make, ssh} = setup(t, {setsid: true});
  const {runs, events} = make();
  const {id} = await runs.start({runtime: ssh, account: 'rev', workspace: '~', prompt: 'look around', provider: 'codex', permissionMode: 'read-only'});
  await waitFor(done(runs, id), 'the codex run');
  let run = runs.get(id);
  assert.equal(run.status, 'finished', run.error);
  assert.equal(run.sessionId, '0199a213-81c0-7800-8aa1-bbab2a035a53');
  assert.equal(run.lastAnswer, 'codex finished');
  assert.deepEqual(run.stats.input, 600); assert.deepEqual(run.stats.cacheRead, 400); assert.deepEqual(run.stats.output, 50);
  assert.deepEqual(events.filter(e => e.kind === 'tool').map(e => [e.name, e.status]), [['Command', 'running'], ['Command', 'completed']]);
  assert.deepEqual(events.find(e => e.kind === 'plan').items, [{text: 'List files', status: 'completed'}, {text: 'Report', status: 'pending'}]);
  assert.ok(fs.existsSync(path.join(remote.home, 'setsid-used')), 'started through setsid');
  assert.deepEqual(remote.argvs()[0], ['codex', 'exec', '-s', 'read-only', '--json', '--skip-git-repo-check', 'look around']);

  await runs.continue(id, 'failturn now');
  await waitFor(done(runs, id), 'the resumed codex run');
  run = runs.get(id);
  assert.deepEqual(remote.argvs()[1], ['codex', 'exec', '-s', 'read-only', 'resume', '--json', '--skip-git-repo-check', '0199a213-81c0-7800-8aa1-bbab2a035a53', 'failturn now']);
  assert.equal(run.status, 'failed');
  assert.match(run.error, /stream disconnected/);
  assert.equal(events.filter(e => e.kind === 'turn_end').at(-1).ok, false);
});

test('daytona sandbox: create, run detached, poll, park, wake, destroy; the key stays out of the file', async t => {
  const remote = makeRemoteHome();
  const key = 'dtn-secret-key-123';
  const api = await startDaytona(remote, {key});
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-remote-dt-'));
  const runs = new RemoteRuns({file: path.join(dir, 'runs.json'), tickMs: 40, waitMs: 10, ...SLOW});
  t.after(async () => { await release(remote, runs); await runs.close(); await api.close(); remote.cleanup(); fs.rmSync(dir, {recursive: true, force: true}); });
  const events = [];
  runs.on('event', e => events.push(e));
  const runtime = {name: 'dt', type: 'daytona', apiKey: key, snapshot: 'claude-ready', apiUrl: `${api.url}/api`, env: {CLAUDE_CODE_OAUTH_TOKEN: 'sandbox-env-secret'}};
  const {id} = await runs.start({runtime, account: 'lead', workspace: '~', prompt: 'hello daytona', provider: 'claude'});
  await waitFor(done(runs, id), 'the daytona run');
  let run = runs.get(id);
  assert.equal(run.status, 'finished', run.error);
  assert.equal(run.sandboxId, 'dt-sb-1');
  assert.equal(run.lastAnswer, 'All tests pass.');
  const create = api.requests.find(r => r.method === 'POST' && r.path === '/api/sandbox');
  assert.deepEqual(create.body, {labels: {'overkill-run': id}, autoStopInterval: 0, snapshot: 'claude-ready', env: {CLAUDE_CODE_OAUTH_TOKEN: 'sandbox-env-secret'}});
  await waitFor(() => api.requests.some(r => r.path === '/api/sandbox/dt-sb-1/stop'), 'the sandbox to be parked after finishing');
  assert.ok(events.some(e => e.kind === 'info' && /Creating a Daytona sandbox/.test(e.text)));

  await runs.continue(id, 'more');
  assert.ok(api.requests.some(r => r.path === '/api/sandbox/dt-sb-1/start'), 'woken for the next segment');
  await waitFor(done(runs, id), 'the second daytona segment');
  run = runs.get(id);
  assert.equal(run.status, 'finished', run.error);
  assert.match(run.lastAnswer, /^Continued sess-/);

  const saved = fs.readFileSync(path.join(dir, 'runs.json'), 'utf8');
  assert.ok(!saved.includes(key) && !saved.includes('sandbox-env-secret'), 'no key or env value on disk');
  assert.ok(!JSON.stringify(events).includes(key));
  await runs.remove(id);
  assert.equal(api.sandboxes.get('dt-sb-1').deleted, true);
});

test('e2b sandbox: create, Connect RPC commands, keep-alive, pause, resume after restart, destroy', async t => {
  const remote = makeRemoteHome();
  const key = 'e2b_secret_key_456';
  const api = await startE2B(remote, {key});
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-remote-e2b-'));
  const file = path.join(dir, 'runs.json');
  const runtime = {name: 'e2b', type: 'e2b', apiKey: key, template: 'claude-code', apiUrl: api.url, envdUrl: api.url, timeoutSec: 7200};
  const a = new RemoteRuns({file, tickMs: 40, waitMs: 10, ...SLOW});
  let b = null;
  t.after(async () => { await a.close(); if (b) { await release(remote, b); await b.close(); } await api.close(); remote.cleanup(); fs.rmSync(dir, {recursive: true, force: true}); });
  const aEvents = [];
  a.on('event', e => aEvents.push(e));
  const {id} = await a.start({runtime, account: 'lead', workspace: '~', prompt: 'slow e2b', provider: 'claude'});
  const create = api.requests.find(r => r.path === '/v2/sandboxes');
  assert.deepEqual(create.body, {templateID: 'claude-code', timeout: 7200, metadata: {'overkill-run': id}});
  await waitFor(() => aEvents.some(e => e.kind === 'text_final'), 'the first e2b event');
  await a.close();
  fs.writeFileSync(path.join(remote.home, 'release'), '');

  // A new app instance gets the key from the runtimes store and the envd token from the API.
  b = new RemoteRuns({file, tickMs: 40, waitMs: 10, ...SLOW, resolveRuntime: async name => (name === 'e2b' ? {apiKey: key, envdUrl: api.url, apiUrl: api.url} : null)});
  await b.load();
  await waitFor(done(b, id), 'the e2b run, seen by the second instance');
  let run = b.get(id);
  assert.equal(run.status, 'finished', run.error);
  assert.ok(api.requests.some(r => r.method === 'GET' && r.path === '/sandboxes/e2b-sb-1'), 'token fetched again after restart');
  assert.ok(api.requests.some(r => r.path === '/sandboxes/e2b-sb-1/timeout'), 'keep-alive pushed the expiry out');
  await waitFor(() => api.sandboxes.get('e2b-sb-1').paused, 'the sandbox to be paused between segments');
  for (const r of api.requests.filter(r => r.path === '/process.Process/Start')) assert.equal(r.headers['x-access-token'], 'envd-token-1');

  await b.continue(id, 'again');
  await waitFor(done(b, id), 'the resumed e2b segment');
  run = b.get(id);
  assert.equal(run.status, 'finished', run.error);
  assert.ok(api.requests.some(r => r.path === '/sandboxes/e2b-sb-1/connect'));
  assert.ok(!fs.readFileSync(file, 'utf8').includes(key));
  assert.ok(!fs.readFileSync(file, 'utf8').includes('envd-token-1'), 'the envd token is not stored either');
  await b.remove(id);
  assert.equal(api.sandboxes.get('e2b-sb-1').deleted, true);
});

test('cloud targets are validated and keys never leak into errors or saved runtimes', async () => {
  assert.throws(() => checkTarget({name: 'x', type: 'e2b', apiKey: 'k'.repeat(10)}), /template/);
  assert.throws(() => checkTarget({name: 'x', type: 'daytona'}), /API key/);
  assert.throws(() => checkTarget({name: 'x', type: 'modal', apiKey: 'k'.repeat(10)}), /SSH host, a Daytona/);
  assert.throws(() => checkTarget({name: 'x', type: 'daytona', apiKey: 'k'.repeat(10), env: {'BAD NAME': 'v'}}), /not valid/);
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-remote-bad-'));
  const key = 'wrong-key-789xyz';
  const remote = makeRemoteHome();
  const api = await startDaytona(remote, {key: 'the-right-key'});
  const runs = new RemoteRuns({file: path.join(dir, 'runs.json'), waitMs: 10, ...SLOW});
  try {
    await assert.rejects(runs.start({runtime: {name: 'dt', type: 'daytona', apiKey: key, apiUrl: `${api.url}/api`}, account: 'lead', workspace: '~', prompt: 'hi'}), error => {
      assert.match(error.message, /401/); assert.ok(!error.message.includes(key)); return true;
    });
    assert.ok(!fs.readFileSync(path.join(dir, 'runs.json'), 'utf8').includes(key));
  } finally { await runs.close(); await api.close(); remote.cleanup(); fs.rmSync(dir, {recursive: true, force: true}); }
});
