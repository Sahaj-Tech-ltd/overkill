'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {AgentHub, AccountStore} = require('../src/agent-hub.cjs');
const {WorkflowRunner, WorkflowStore, validateWorkflow, render, BUILTINS} = require('../src/workflows.cjs');

const fake = path.join(__dirname, 'fixtures', 'fake-claude-workflow.cjs');
const binaries = () => ({command: process.execPath, prefix: [fake]});
const node = `"${process.execPath}"`;

async function setup(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-wf-hub-'));
  const workspace = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-wf-ws-'));
  const hub = new AgentHub({store: new AccountStore(root), binaries});
  const events = [];
  hub.on('event', e => events.push(e));
  await hub.addAccount({name: 'alpha', provider: 'claude', role: 'sub'});
  await hub.addAccount({name: 'beta', provider: 'claude', role: 'sub'});
  const runner = new WorkflowRunner({hub});
  const runs = [];
  runner.on('run', r => runs.push(r));
  t.after(async () => {
    for (const r of runner.list()) if (r.status === 'running') await runner.stop(r.id).catch(() => {});
    runner.dispose();
    await hub.closeAll();
    for (const dir of [root, workspace]) fs.rmSync(dir, {recursive: true, force: true, maxRetries: 10, retryDelay: 100});
  });
  const waitFor = (predicate, label, ms = 10000) => new Promise((resolve, reject) => {
    const started = Date.now();
    const tick = () => { const hit = runs.find(predicate); if (hit) return resolve(hit); if (Date.now() - started > ms) return reject(new Error(`timed out waiting for ${label}`)); setTimeout(tick, 15); };
    tick();
  });
  return {hub, runner, workspace, events, runs, waitFor};
}
const step = (view, id) => view.steps.find(s => s.id === id);

test('sequential prompts fill templates, continue a session and set a permission mode', async t => {
  const {hub, runner, workspace, runs, events} = await setup(t);
  const wf = {name: 'seq', inputs: [{name: 'who', label: 'Account', default: 'alpha'}, {name: 'topic', default: 'apples'}], steps: [
    {id: 'first', type: 'prompt', account: '{{inputs.who}}', prompt: 'count {{inputs.topic}}'},
    {id: 'second', type: 'prompt', session: 'first', prompt: 'count again after {{ steps.first.text }}'},
    {id: 'third', type: 'prompt', account: 'beta', prompt: 'say {{steps.second.text}} / {{steps.first.ok}} / {{inputs.topic}}'},
    {id: 'mode', type: 'prompt', account: 'alpha', mode: 'acceptEdits', prompt: 'show mode'},
  ]};
  const started = runner.run(wf, {workspace, inputs: {topic: 'pears'}});
  assert.equal(started.status, 'running');
  assert.deepEqual(started.steps.map(s => s.status), ['waiting', 'waiting', 'waiting', 'waiting']);
  const done = await runner.wait(started.id);
  assert.equal(done.status, 'done', done.error);
  assert.equal(step(done, 'first').text, 'count 1');
  assert.equal(step(done, 'second').text, 'count 2', 'the second step continued the first session');
  assert.equal(step(done, 'second').session, step(done, 'first').session);
  assert.notEqual(step(done, 'third').session, step(done, 'first').session);
  assert.equal(step(done, 'third').text, 'echo: say count 2 / true / pears');
  assert.equal(step(done, 'mode').text, 'mode acceptEdits');
  assert.ok(done.steps.every(s => s.ok === true && s.startedAt && s.endedAt >= s.startedAt));
  assert.match(step(done, 'first').historyId, /^wf-\d+$/);
  assert.equal(hub.sessions.size, 0, 'the run closes the sessions it started');
  const sessionIds = new Set(done.steps.map(s => s.session));
  for (const id of sessionIds) assert.ok(events.some(e => e.type === 'session_event' && e.event.session === id && e.event.kind === 'status' && e.event.status === 'closed'));
  assert.ok(runs.some(r => r.id === started.id && step(r, 'second').status === 'running'), 'progress is emitted as it happens');
  assert.throws(() => runner.run(wf, {workspace, inputs: {nope: 'x'}}), /no input called "nope"/);
  assert.throws(() => runner.run(wf, {workspace: 'relative'}), /workspace/);
});

test('fan-out spreads items over accounts with a concurrency cap; parallel steps run at once', async t => {
  const {runner, workspace, runs, hub} = await setup(t);
  const wf = {name: 'fan', inputs: [{name: 'list'}, {name: 'json'}], steps: [
    {id: 'fan', type: 'fanout', accounts: ['alpha', 'beta'], concurrency: 2, items: '{{inputs.list}}', prompt: 'fan item {{item}}', onFail: 'continue'},
    {id: 'fan2', type: 'fanout', accounts: ['beta'], items: '{{inputs.json}}', prompt: 'fan item {{item}}'},
    {id: 'both', type: 'parallel', steps: [
      {id: 'p1', type: 'prompt', account: 'alpha', prompt: 'count p1'},
      {id: 'p2', type: 'prompt', account: 'beta', prompt: 'count p2'},
    ]},
    {id: 'after', type: 'prompt', account: 'alpha', prompt: 'got {{steps.p1.text}} and {{steps.p2.text}}'},
  ]};
  const r = runner.run(wf, {workspace, inputs: {list: '- one\n- two\n```\nboom\n3. four\n\nfive', json: '["x", "y"]'}});
  const done = await runner.wait(r.id);
  assert.equal(done.status, 'done', done.error);
  const fan = step(done, 'fan');
  assert.equal(fan.status, 'failed');
  assert.equal(fan.ok, false);
  assert.deepEqual(fan.items.map(i => [i.item, i.status, i.text]), [['one', 'done', 'did one'], ['two', 'done', 'did two'], ['boom', 'failed', 'item failed'], ['four', 'done', 'did four'], ['five', 'done', 'did five']]);
  assert.deepEqual(fan.items.map(i => i.account), ['alpha', 'beta', 'alpha', 'beta', 'alpha']);
  assert.match(fan.text, /## one\n\ndid one/);
  let peak = 0;
  for (const v of runs.filter(v => v.id === r.id)) peak = Math.max(peak, step(v, 'fan').items.filter(i => i.status === 'running').length);
  assert.ok(peak <= 2 && peak >= 1, `at most 2 items at once (saw ${peak})`);
  assert.deepEqual(step(done, 'fan2').items.map(i => i.text), ['did x', 'did y']);
  assert.ok(runs.some(v => v.id === r.id && step(v, 'p1').status === 'running' && step(v, 'p2').status === 'running'), 'both parallel children were running together');
  assert.equal(step(done, 'both').status, 'done');
  assert.equal(step(done, 'p1').parent, 'both');
  assert.equal(step(done, 'after').text, 'echo: got count 1 and count 1');
  assert.equal(hub.sessions.size, 0);

  // A fan-out over too many items fails before starting any session.
  const big = runner.run({name: 'big', inputs: [{name: 'list'}], steps: [{id: 'fan', type: 'fanout', accounts: ['alpha'], items: '{{inputs.list}}', prompt: 'fan item {{item}}'}]}, {workspace, inputs: {list: Array.from({length: 201}, (_, i) => `i${i}`).join('\n')}});
  const bigDone = await runner.wait(big.id);
  assert.equal(bigDone.status, 'failed');
  assert.match(bigDone.error, /201; a fan-out takes at most 200/);
});

test('a judge sends the work back with its notes until it passes, and gives up after max retries', async t => {
  const {runner, workspace} = await setup(t);
  const wf = {name: 'judged', steps: [
    {id: 'impl', type: 'prompt', account: 'alpha', prompt: 'build it'},
    {id: 'look', type: 'prompt', account: 'beta', prompt: 'saw {{steps.impl.text}}'},
    {id: 'check', type: 'judge', account: 'beta', prompt: 'JUDGE: {{steps.look.text}}', retry: 'impl', max: 2},
  ]};
  const done = await runner.wait(runner.run(wf, {workspace}).id);
  assert.equal(done.status, 'done', done.error);
  assert.equal(step(done, 'impl').attempts, 2);
  assert.equal(step(done, 'impl').text, 'fixed version with tests', 'the retry carried the judge notes');
  assert.equal(step(done, 'look').attempts, 2, 'steps between the target and the judge run again');
  assert.equal(step(done, 'look').text, 'echo: saw fixed version with tests');
  assert.equal(step(done, 'check').attempts, 2);
  assert.equal(step(done, 'check').verdict, 'PASS');
  assert.equal(step(done, 'check').text, 'looks good');

  const never = {name: 'never', steps: [
    {id: 'impl', type: 'prompt', account: 'alpha', prompt: 'count'},
    {id: 'check', type: 'judge', account: 'beta', prompt: 'JUDGE: nothing', retry: 'impl', max: 1},
    {id: 'later', type: 'prompt', account: 'alpha', prompt: 'never sent'},
  ]};
  const failed = await runner.wait(runner.run(never, {workspace}).id);
  assert.equal(failed.status, 'failed');
  assert.match(failed.error, /check/);
  assert.equal(step(failed, 'check').attempts, 2);
  assert.equal(step(failed, 'check').verdict, 'FAIL');
  assert.match(step(failed, 'check').text, /Still failing after 1 retry\.\n\nmissing tests/);
  assert.equal(step(failed, 'impl').text, 'count 2', 'the retry continued the same session');
  assert.equal(step(failed, 'later').status, 'skipped');
});

test('shell steps need allowShell, see inputs as environment variables, and feed if/else', async t => {
  const {runner, workspace} = await setup(t);
  const wf = {name: 'sh', inputs: [{name: 'name', default: 'world'}], steps: [
    {id: 'sh', type: 'shell', command: `${node} -e "console.log('hello ' + process.env.WF_INPUT_NAME); process.exit(3)"`},
    {id: 'branch', type: 'if', when: 'sh.ok', then: [{id: 'yes', type: 'prompt', account: 'alpha', prompt: 'passed'}], else: [{id: 'no', type: 'prompt', account: 'alpha', prompt: 'failed with {{steps.sh.text}}'}]},
    {id: 'match', type: 'if', when: {step: 'sh', matches: '^HELLO \\w+', flags: 'i'}, then: [{id: 'matched', type: 'prompt', account: 'beta', prompt: 'matched'}]},
    {id: 'ok', type: 'shell', command: `${node} -e "console.log('fine')"`, cwd: '.'},
    {id: 'slow', type: 'shell', command: `${node} -e "setTimeout(() => {}, 20000)"`, timeoutSec: 1},
  ]};
  assert.throws(() => runner.run(wf, {workspace}), /runs shell commands \(sh, ok, slow\)\. Allow shell commands/);
  const done = await runner.wait(runner.run(wf, {workspace, allowShell: true, inputs: {name: 'Ada'}}).id);
  assert.equal(done.status, 'done', done.error);
  assert.equal(step(done, 'sh').ok, false);
  assert.equal(step(done, 'sh').status, 'failed');
  assert.match(step(done, 'sh').text, /^hello Ada\s+\[exit code 3\]$/);
  assert.equal(step(done, 'branch').text, 'else');
  assert.equal(step(done, 'yes').status, 'skipped');
  assert.match(step(done, 'no').text, /^echo: failed with hello Ada/);
  assert.equal(step(done, 'matched').text, 'echo: matched');
  assert.equal(step(done, 'ok').text, 'fine');
  assert.equal(step(done, 'ok').ok, true);
  assert.match(step(done, 'slow').text, /stopped after 1 seconds/);
  assert.throws(() => validateWorkflow({name: 'x', inputs: [{name: 'a'}], steps: [{id: 's', type: 'shell', command: 'echo {{inputs.a}}'}]}), /not templated/);
  assert.throws(() => validateWorkflow({name: 'x', steps: [{id: 's', type: 'shell', command: 'echo', cwd: '../up'}]}), /inside the workspace/);
});

test('stopping a run interrupts and closes its sessions and skips the rest', async t => {
  const {hub, runner, workspace, waitFor, events} = await setup(t);
  const wf = {name: 'stop', steps: [
    {id: 'warm', type: 'prompt', account: 'beta', prompt: 'count'},
    {id: 'stuck', type: 'prompt', account: 'alpha', prompt: 'hang here'},
    {id: 'next', type: 'prompt', account: 'alpha', prompt: 'never'},
  ]};
  const r = runner.run(wf, {workspace});
  const running = await waitFor(v => v.id === r.id && step(v, 'stuck').status === 'running' && step(v, 'stuck').session, 'stuck step running');
  const warmSession = step(running, 'warm').session, stuckSession = step(running, 'stuck').session;
  assert.equal(hub.sessions.size, 2, 'sessions stay open while the run is going');
  await new Promise(resolve => setTimeout(resolve, 100));
  const stopped = await runner.stop(r.id);
  assert.equal(stopped.status, 'stopped');
  assert.equal(step(stopped, 'warm').status, 'done');
  assert.equal(step(stopped, 'stuck').status, 'stopped');
  assert.equal(step(stopped, 'next').status, 'skipped');
  assert.equal(hub.sessions.size, 0);
  for (const id of [warmSession, stuckSession]) assert.ok(events.some(e => e.type === 'session_event' && e.event.session === id && e.event.kind === 'status' && e.event.status === 'closed'), `session ${id} closed`);
  assert.equal((await runner.stop(r.id)).status, 'stopped', 'stopping again is harmless');

  // Stopping during a shell command kills it.
  const sh = runner.run({name: 'sh', steps: [{id: 'long', type: 'shell', command: `${node} -e "setTimeout(() => {}, 30000)"`, timeoutSec: 60}]}, {workspace, allowShell: true});
  await waitFor(v => v.id === sh.id && step(v, 'long').status === 'running', 'shell running');
  const t0 = Date.now();
  const shStopped = await runner.stop(sh.id);
  assert.equal(shStopped.status, 'stopped');
  assert.ok(Date.now() - t0 < 10000);
});

test('validation catches unknown types, missing fields, bad references, duplicates and caps', () => {
  const bad = (wf, pattern) => assert.throws(() => validateWorkflow(wf), pattern);
  const p = (id, extra = {}) => ({id, type: 'prompt', account: 'alpha', prompt: 'hi', ...extra});
  bad(null, /JSON object/);
  bad({name: 'Bad Name', steps: [p('a')]}, /Name: use/);
  bad({name: 'x', steps: []}, /at least one step/);
  bad({name: 'x', steps: [{id: 'a', type: 'teleport'}]}, /unknown type "teleport"/);
  bad({name: 'x', steps: [{id: 'a', type: 'prompt', prompt: 'hi'}]}, /Step "a": account is required/);
  bad({name: 'x', steps: [{id: 'a', type: 'prompt', account: 'alpha'}]}, /Step "a": prompt is required/);
  bad({name: 'x', steps: [p('a', {colour: 'red'})]}, /"colour" is not a field of a prompt step/);
  bad({name: 'x', extra: 1, steps: [p('a')]}, /Unknown workflow field "extra"/);
  bad({name: 'x', steps: [p('a'), p('a')]}, /Step "a": the id is used more than once/);
  bad({name: 'x', steps: [p('a', {prompt: '{{steps.ghost.text}}'})]}, /refers to a step that does not exist/);
  bad({name: 'x', steps: [p('a', {prompt: '{{steps.b.text}}'}), p('b')]}, /refers to step "b", which has not run at this point/);
  bad({name: 'x', steps: [p('a'), p('b', {prompt: '{{steps.a.secret}}'})]}, /a step offers text, ok, status/);
  bad({name: 'x', steps: [p('a', {prompt: '{{inputs.nope}}'})]}, /names an input the workflow does not declare/);
  bad({name: 'x', steps: [p('a', {prompt: '{{process.env.HOME}}'})]}, /not a placeholder this field can use/);
  bad({name: 'x', steps: [p('a', {account: '{{steps.b.text}}'})]}, /account: \{\{steps\.b\.text\}\} is not a placeholder/);
  bad({name: 'x', steps: [{id: 'a', type: 'parallel', steps: [p('b'), p('c', {prompt: '{{steps.b.text}}'})]}]}, /refers to step "b", which has not run/);
  bad({name: 'x', steps: [p('a', {session: 'b'}), {id: 'b', type: 'shell', command: 'x'}]}, /session must be "new" or the id of an earlier prompt step|has not run/);
  bad({name: 'x', steps: [{id: 'a', type: 'shell', command: 'x'}, {id: 'b', type: 'prompt', session: 'a', prompt: 'x'}]}, /not a prompt step/);
  bad({name: 'x', steps: [p('a'), {id: 'b', type: 'prompt', session: 'a', account: 'beta', prompt: 'x'}]}, /leave account out/);
  bad({name: 'x', steps: [p('a'), {id: 'par', type: 'parallel', steps: [{id: 'b', type: 'prompt', session: 'a', prompt: 'x'}, {id: 'c', type: 'prompt', session: 'a', prompt: 'y'}]}]}, /"b" and "c" both continue session "a" at the same time/);
  bad({name: 'x', steps: [{id: 'f', type: 'fanout', accounts: ['alpha'], items: 'a', prompt: 'no item here'}]}, /put \{\{item\}\} in the prompt/);
  bad({name: 'x', steps: [{id: 'f', type: 'fanout', accounts: ['alpha'], items: 'a', prompt: '{{item}}', concurrency: 7}]}, /concurrency must be a whole number from 1 to 6/);
  bad({name: 'x', steps: [{id: 'f', type: 'fanout', accounts: [], items: 'a', prompt: '{{item}}'}]}, /accounts must list 1–10/);
  bad({name: 'x', steps: [{id: 'par', type: 'parallel', steps: Array.from({length: 7}, (_, i) => p(`c${i}`))}]}, /1–6 steps to run at once/);
  bad({name: 'x', steps: Array.from({length: 51}, (_, i) => p(`s${i}`))}, /At most 50 steps in a workflow \(this one has 51\)/);
  bad({name: 'x', steps: [{id: 'j', type: 'judge', account: 'a', prompt: 'x', retry: 'later'}, p('later')]}, /must be an earlier step in the same list/);
  bad({name: 'x', steps: [p('a'), {id: 'par', type: 'parallel', steps: [{id: 'j', type: 'judge', account: 'a', prompt: 'x', retry: 'a'}]}]}, /cannot sit directly inside a parallel step/);
  bad({name: 'x', steps: [p('a'), {id: 'j', type: 'judge', account: 'a', prompt: 'x', retry: 'a', max: 11}]}, /max must be a whole number from 1 to 10/);
  bad({name: 'x', steps: [p('a'), {id: 'i', type: 'if', when: 'a.text', then: [p('b')]}]}, /when must be "<step id>\.ok"/);
  bad({name: 'x', steps: [{id: 'i', type: 'if', when: 'b.ok', then: [p('c')]}, p('b')]}, /has not run at this point/);
  bad({name: 'x', steps: [p('a'), {id: 'i', type: 'if', when: {step: 'a', matches: '('}, then: [p('b')]}]}, /not a valid regular expression/);
  bad({name: 'x', steps: [p('a'), {id: 'i', type: 'if', when: 'a.ok'}]}, /give then or else at least one step/);
  bad({name: 'x', steps: [p('a'), {id: 'i', type: 'if', when: 'a.ok', then: [p('b')], else: [p('c', {prompt: '{{steps.b.text}}'})]}]}, /refers to step "b", which has not run/);
  // Errors are collected, one per line.
  try { validateWorkflow({name: 'x', steps: [{id: 'a', type: 'nope'}, {id: 'b', type: 'prompt'}]}); assert.fail('should throw'); }
  catch (error) { assert.ok(error.errors.length >= 3); assert.equal(error.message.split('\n').length, error.errors.length); }
  // A valid nested workflow passes and reads steps from both if branches afterwards.
  const ok = validateWorkflow({name: 'fine', inputs: [{name: 'a', default: '1'}], steps: [p('a'), {id: 'i', type: 'if', when: 'a.ok', then: [p('b')], else: [p('c')]}, p('d', {prompt: '{{steps.b.text}}{{steps.c.ok}}{{inputs.a}}'})]});
  assert.equal(ok.steps.length, 3);
  // Templates are lookups only.
  assert.equal(render('{{a.b}} {{ a.c }} {{constructor}} {{a.__proto__}} {{x}}', {a: {b: 'B', c: 2}}), 'B 2   ');
});

test('workflow store lists built-ins, saves to the project or user folder, and reports broken files', async t => {
  const workspace = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-wf-store-'));
  const userDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-wf-user-'));
  t.after(() => { for (const dir of [workspace, userDir]) fs.rmSync(dir, {recursive: true, force: true}); });
  const store = new WorkflowStore({userDir});
  const listed = await store.list({workspace});
  assert.deepEqual(listed.map(w => [w.name, w.scope]), BUILTINS.map(b => [b.name, 'builtin']));
  assert.equal(listed.find(w => w.name === 'implement-test-fix').shell, true);
  assert.equal(listed.find(w => w.name === 'propose-and-pick').shell, false);
  const wf = {name: 'mine', description: 'd', steps: [{id: 'a', type: 'prompt', account: 'alpha', prompt: 'hi'}]};
  const saved = await store.save({workspace, workflow: wf});
  assert.equal(saved.file, path.join(workspace, '.overkill', 'workflows', 'mine.json'));
  await store.save({workspace, scope: 'user', workflow: {...wf, name: 'shared'}});
  assert.ok(fs.existsSync(path.join(userDir, 'shared.json')));
  // A project copy of a built-in overrides it.
  const copy = (await store.get({workspace, name: 'implement-test-fix'})).workflow;
  copy.steps[1].command = 'npm run test:unit';
  await store.save({workspace, workflow: copy});
  assert.equal((await store.get({workspace, name: 'implement-test-fix'})).scope, 'project');
  fs.writeFileSync(path.join(workspace, '.overkill', 'workflows', 'broken.json'), '{"name": "broken", "steps": [{"id": "a", "type": "warp"}]}');
  const all = await store.list({workspace});
  assert.equal(all.find(w => w.name === 'mine').scope, 'project');
  assert.equal(all.find(w => w.name === 'shared').scope, 'user');
  assert.match(all.find(w => w.name === 'broken').error, /unknown type "warp"/);
  await assert.rejects(store.get({workspace, name: 'broken'}), /cannot be used/);
  await assert.rejects(store.save({workspace, workflow: {name: 'x', steps: [{id: 'a', type: 'warp'}]}}), /unknown type/);
  await store.remove({workspace, name: 'implement-test-fix'});
  assert.equal((await store.get({workspace, name: 'implement-test-fix'})).scope, 'builtin');
  await assert.rejects(store.remove({workspace, name: 'implement-test-fix'}), /no saved workflow/);
  await assert.rejects(store.get({workspace, name: 'ghost'}), /no workflow called ghost/);
});

test('the propose-and-pick built-in runs end to end and the winner continues its own session', async t => {
  const {runner, workspace} = await setup(t);
  const wf = JSON.parse(JSON.stringify(BUILTINS.find(b => b.name === 'propose-and-pick')));
  // The fake CLI answers "pick…" prompts; point the judge prompt at it.
  wf.steps[1].prompt = 'pick one, prefer B: {{steps.a.text}} / {{steps.b.text}}';
  const done = await runner.wait(runner.run(wf, {workspace, inputs: {task: 'count', first: 'alpha', second: 'beta', judge: 'alpha'}}).id);
  assert.equal(done.status, 'done', done.error);
  assert.equal(step(done, 'winner').text, 'else');
  assert.equal(step(done, 'build-a').status, 'skipped');
  assert.equal(step(done, 'build-b').session, step(done, 'b').session);
  assert.match(step(done, 'build-b').text, /^echo: Your plan was picked/);
});
