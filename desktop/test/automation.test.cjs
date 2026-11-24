'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {EventEmitter} = require('node:events');
const {LocalDatabase, redact} = require('../src/database.cjs');
const {Daemon} = require('../src/daemon.cjs');

// A pretend Docker that remembers one container.
function fakeDocker({image = true, docker = true} = {}) {
  const calls = [], state = {exists: false, running: false};
  const impl = (cmd, args, options, cb) => {
    calls.push(args);
    const ok = out => setImmediate(() => cb(null, out, '')), fail = err => setImmediate(() => cb(new Error(err), '', err));
    if (!docker) return fail('docker: not recognized');
    const [verb] = args;
    if (verb === 'version') return ok('29.0.0');
    if (verb === 'image') return image ? ok('sha256:x') : fail('No such image');
    if (verb === 'inspect') return state.exists ? ok(args[2].includes('Running') ? String(state.running) : 'exited') : fail('No such object');
    if (verb === 'run') { state.exists = true; state.running = true; return ok('cid'); }
    if (verb === 'start') { state.running = true; return ok(''); }
    if (verb === 'stop') { state.running = false; return ok(''); }
    if (verb === 'exec') return state.running ? ok('accepting') : fail('not running');
    if (verb === 'pull') { image = true; return ok('pulled'); }
    return ok('');
  };
  return {impl, calls, state};
}
const tmp = t => { const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-auto-')); t.after(() => fs.rmSync(dir, {recursive: true, force: true})); return dir; };

test('local database starts a loopback Postgres from a local image and shares its URL', async t => {
  const env = {}, docker = fakeDocker(), dir = tmp(t);
  const db = new LocalDatabase({dir, env, execFileImpl: docker.impl, readyTimeoutMs: 2000});
  assert.equal((await db.state()).running, false);
  const s = await db.start();
  assert.equal(s.running, true);
  const run = docker.calls.find(a => a[0] === 'run');
  assert.ok(run.includes('--pull') && run[run.indexOf('--pull') + 1] === 'never', 'never downloads on start');
  assert.match(run[run.indexOf('-p') + 1], /^127\.0\.0\.1:\d+:5432$/, 'loopback only');
  assert.match(env.DATABASE_URL, /^postgres:\/\/overkill:[^@]+@127\.0\.0\.1:\d+\/overkill\?sslmode=disable$/);
  const url = env.DATABASE_URL;
  await db.stop();
  assert.equal(env.DATABASE_URL, undefined);
  await db.start();
  assert.equal(env.DATABASE_URL, url, 'restarting keeps the same password and port');
  assert.equal(docker.calls.filter(a => a[0] === 'run').length, 1);
});

test('local database explains missing Docker or image, and accepts an external URL', async t => {
  const env = {}, dir = tmp(t);
  assert.match((await new LocalDatabase({dir, env, execFileImpl: fakeDocker({docker: false}).impl}).state()).detail, /not installed/);
  const noImage = new LocalDatabase({dir, env, execFileImpl: fakeDocker({image: false}).impl});
  await assert.rejects(noImage.start(), /not on this computer/);
  await assert.rejects(noImage.useExternal('mysql://x'), /postgres/);
  const s = await noImage.useExternal('postgres://me:secret@db.example:5432/ok');
  assert.equal(s.mode, 'external');
  assert.ok(!s.where.includes('secret'), 'the password is never shown');
  assert.equal(env.DATABASE_URL, 'postgres://me:secret@db.example:5432/ok');
  await noImage.forget();
  assert.equal(env.DATABASE_URL, undefined);
  assert.equal(redact('postgres://a:b@h/x'), 'postgres://a:%E2%80%A2%E2%80%A2%E2%80%A2%E2%80%A2@h/x');
});

test('daemon needs the database, runs overkill daemon start with it, and stops', async t => {
  const env = {}, spawned = [], execs = [];
  const spawnImpl = (cmd, args, options) => { const c = new EventEmitter(); c.stdout = new EventEmitter(); c.stderr = new EventEmitter(); c.pid = 4242; c.kill = () => c.emit('close', 0); spawned.push({cmd, args, env: options.env, child: c}); return c; };
  const execFileImpl = (cmd, args, options, cb) => { execs.push(args); if (args[0] === 'daemon' && args[1] === 'stop') setImmediate(() => spawned.at(-1).child.emit('close', 0)); cb?.(null, '', ''); };
  const changes = [];
  const d = new Daemon({executable: 'overkill', env, spawnImpl, execFileImpl, onChange: s => changes.push(s)});
  assert.throws(() => d.start(), /database first/);
  env.DATABASE_URL = 'postgres://x';
  d.start();
  assert.deepEqual(spawned[0].args, ['daemon', 'start']);
  assert.equal(spawned[0].env.DATABASE_URL, 'postgres://x');
  spawned[0].child.stdout.emit('data', '\x1b[32m✓ cron scheduler started (0 jobs)\x1b[0m\n');
  assert.equal(d.state().running, true);
  assert.match(d.state().log, /^✓ cron scheduler started/);
  const s = await d.stop();
  assert.equal(s.running, false);
  assert.ok(execs.some(a => a.join(' ') === 'daemon stop'));
  assert.ok(changes.length >= 2);
});
