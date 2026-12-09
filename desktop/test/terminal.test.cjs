'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {Terminals, stripAnsi} = require('../src/terminal.cjs');

// A node-based "shell" so the test runs the same everywhere.
const nodeShell = {file: process.execPath, args: command => ['-e', command], name: 'node'};
function setup(t) {
  const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-term-'));
  const terms = new Terminals({shell: nodeShell});
  const events = [];
  terms.on('event', e => events.push(e));
  t.after(async () => { await terms.closeAll(); fs.rmSync(cwd, {recursive: true, force: true}); });
  const waitFor = (predicate, label, ms = 8000) => new Promise((resolve, reject) => {
    const started = Date.now();
    const tick = () => { const hit = events.find(predicate); if (hit) return resolve(hit); if (Date.now() - started > ms) return reject(new Error(`timed out waiting for ${label}`)); setTimeout(tick, 15); };
    tick();
  });
  return {cwd, terms, events, waitFor};
}

test('runs a command in the workspace and streams output and the exit code', async t => {
  const {cwd, terms, events, waitFor} = setup(t);
  const run = terms.run({cwd, command: 'console.log(process.cwd()); console.error("\\u001b[31mred\\u001b[0m"); process.exit(3)'});
  assert.equal(run.running, true);
  const exit = await waitFor(e => e.type === 'exit' && e.id === run.id, 'exit');
  assert.equal(exit.code, 3);
  const text = events.filter(e => e.type === 'data').map(e => e.text).join('');
  assert.match(text, new RegExp(path.basename(cwd)));
  assert.match(text, /red/);
  assert.doesNotMatch(text, /\u001b/, 'colour codes are stripped');
  assert.equal(terms.list()[0].code, 3);
  assert.match(terms.output(run.id), /red/);
});

test('input reaches a running command and kill stops it', async t => {
  const {cwd, terms, waitFor} = setup(t);
  const run = terms.run({cwd, command: 'process.stdin.on("data", d => console.log("got " + d.toString().trim())); setInterval(() => {}, 1000)'});
  terms.input({id: run.id, text: 'hello'});
  await waitFor(e => e.type === 'data' && /got hello/.test(e.text), 'echo');
  assert.deepEqual(terms.kill(run.id), {killed: true});
  await waitFor(e => e.type === 'exit' && e.id === run.id, 'killed exit');
  assert.throws(() => terms.input({id: run.id, text: 'x'}), /finished/);
  assert.deepEqual(terms.kill(run.id), {killed: false});
  terms.remove(run.id);
  assert.throws(() => terms.output(run.id), /gone/);
});

test('refuses empty commands and missing workspaces', t => {
  const {cwd, terms} = setup(t);
  assert.throws(() => terms.run({cwd, command: '  '}), /Type a command/);
  assert.throws(() => terms.run({command: 'x'}), /workspace/);
  assert.equal(stripAnsi('a\u001b[1mb\u001b[0m\rc'), 'ab\nc');
});

test('the real shell passes the program exit code through', {skip: process.platform !== 'win32' && !process.env.SHELL}, async t => {
  const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-term-'));
  const terms = new Terminals();
  t.after(async () => { await terms.closeAll(); fs.rmSync(cwd, {recursive: true, force: true}); });
  const done = new Promise(resolve => terms.on('event', e => { if (e.type === 'exit') resolve(e); }));
  terms.run({cwd, command: `node -e "process.exit(4)"`});
  assert.equal((await done).code, 4);
});
