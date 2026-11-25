'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {Triggers, payloadValue, validTarget} = require('../src/triggers.cjs');

async function setup(t, options = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-trig-'));
  const file = path.join(dir, 'triggers.json');
  const calls = [];
  let clock = 1_000_000;
  const triggers = new Triggers({file, now: () => clock,
    runWorkflow: async args => { calls.push({kind: 'workflow', ...args}); return {id: 'wf-1', status: 'running'}; },
    runPrompt: async args => { calls.push({kind: 'prompt', ...args}); return {id: 's1'}; }, ...options});
  await triggers.load();
  const fires = [];
  triggers.on('fire', e => fires.push(e));
  await triggers.start();
  t.after(async () => { await triggers.stop(); await triggers.saving?.catch(() => {}); fs.rmSync(dir, {recursive: true, force: true}); });
  const post = (url, body, headers = {}) => fetch(url, {method: 'POST', headers: {'content-type': 'application/json', ...headers}, body: typeof body === 'string' ? body : JSON.stringify(body)});
  const nextFire = (n, ms = 3000) => new Promise((resolve, reject) => {
    const started = Date.now();
    const tick = () => { if (fires.length >= n) return resolve(fires[n - 1]); if (Date.now() - started > ms) return reject(new Error('no fire')); setTimeout(tick, 10); };
    tick();
  });
  return {triggers, file, calls, fires, post, nextFire, advance: ms => { clock += ms; }};
}
const sign = (secret, body) => `sha256=${crypto.createHmac('sha256', secret).update(body).digest('hex')}`;

test('a trigger fires only at its secret URL and passes mapped payload values as inputs', async t => {
  const {triggers, calls, fires, post, nextFire} = await setup(t);
  const tr = await triggers.add({name: 'PR opened', target: {type: 'workflow', name: 'review-changed-files', inputs: {focus: 'pull_request.title', number: 'payload.number', who: 'sender.login', missing: 'no.such.path', labels: 'pull_request.labels'}}});
  assert.match(tr.url, /^http:\/\/127\.0\.0\.1:\d+\/hook\/t[0-9a-f]{10}\/[A-Za-z0-9_-]{32}$/);
  assert.equal(tr.hasSecret, false);
  const base = tr.url.slice(0, tr.url.lastIndexOf('/'));
  const payload = {number: 42, pull_request: {title: 'Fix the bug', labels: ['a', 'b']}, sender: {login: 'octo'}};

  const wrong = await post(`${base}/${'x'.repeat(32)}`, payload);
  assert.equal(wrong.status, 404);
  const unknown = await post(tr.url.replace(tr.id, 'tffffffffff'), payload);
  assert.equal(unknown.status, 404);
  const other = await post(tr.url.replace('/hook/', '/nope/'), payload);
  assert.equal(other.status, 404);
  const get = await fetch(tr.url);
  assert.equal(get.status, 405);
  assert.equal(calls.length, 0);

  const ok = await post(tr.url, payload);
  assert.equal(ok.status, 202);
  const body = await ok.text();
  assert.ok(!body.includes(tr.url.split('/').pop()), 'the token is never echoed');
  assert.equal(JSON.parse(body).accepted, true);
  const fire = await nextFire(1);
  assert.equal(fire.ok, true);
  assert.equal(fire.trigger, tr.id);
  assert.deepEqual(fire.result, {id: 'wf-1', status: 'running'});
  assert.equal(calls[0].kind, 'workflow');
  assert.equal(calls[0].name, 'review-changed-files');
  assert.deepEqual(calls[0].inputs, {focus: 'Fix the bug', number: '42', who: 'octo', missing: '', labels: '["a","b"]'});
  assert.equal(calls[0].allowShell, false);
  assert.equal(fires.length, 1);

  const bad = await post(tr.url, '{not json');
  assert.equal(bad.status, 400);
  // A ping from GitHub is answered without running anything.
  const ping = await post(tr.url, {zen: 'hi'}, {'x-github-event': 'ping'});
  assert.equal(ping.status, 200);
  assert.equal(calls.length, 1);

  // Rotating the token retires the old URL.
  const rotated = await triggers.rotateToken(tr.id);
  assert.notEqual(rotated.url, tr.url);
  assert.equal((await post(tr.url, payload)).status, 404);
  assert.equal((await post(rotated.url, payload)).status, 202);
  await nextFire(2);
});

test('with a secret, the X-Hub-Signature-256 HMAC must match the raw body', async t => {
  const {triggers, calls, post, nextFire} = await setup(t);
  const secret = 'shh-very-secret';
  const tr = await triggers.add({name: 'gh', secret, target: {type: 'prompt', account: 'alpha', prompt: 'New issue: {{payload.issue.title}} by {{payload.issue.user.login}}{{payload.nothing}}'}});
  assert.equal(tr.hasSecret, true);
  assert.ok(!JSON.stringify(triggers.list()).includes(secret), 'views never carry the secret');
  const body = JSON.stringify({issue: {title: 'Crash on start', user: {login: 'ada'}}});
  assert.equal((await post(tr.url, body)).status, 401);
  assert.equal((await post(tr.url, body, {'x-hub-signature-256': sign('wrong-secret', body)})).status, 401);
  assert.equal((await post(tr.url, body, {'x-hub-signature-256': sign(secret, body + ' ')})).status, 401);
  const res = await post(tr.url, body, {'x-hub-signature-256': sign(secret, body)});
  assert.equal(res.status, 202);
  assert.ok(!(await res.text()).includes(secret));
  await nextFire(1);
  assert.deepEqual(calls, [{kind: 'prompt', account: 'alpha', prompt: 'New issue: Crash on start by ada', workspace: '', trigger: {id: tr.id, name: 'gh', fire: calls[0].trigger.fire}}]);
  // Clearing the secret turns the check off.
  await triggers.update(tr.id, {secret: ''});
  assert.equal((await post(tr.url, body)).status, 202);
});

test('rate limit, body cap and disabled triggers', async t => {
  const {triggers, calls, post, advance, nextFire} = await setup(t, {rateLimit: {count: 2, windowMs: 60000}, maxBody: 200});
  const tr = await triggers.add({name: 'ci', target: {type: 'workflow', name: 'implement-test-fix'}});
  assert.equal((await post(tr.url, {n: 1})).status, 202);
  assert.equal((await post(tr.url, {n: 2})).status, 202);
  const limited = await post(tr.url, {n: 3});
  assert.equal(limited.status, 429);
  assert.equal(limited.headers.get('retry-after'), '60');
  advance(61000);
  assert.equal((await post(tr.url, {n: 4})).status, 202);
  await nextFire(3);
  assert.equal(calls.length, 3);

  const big = await post(tr.url, {pad: 'x'.repeat(500)});
  assert.equal(big.status, 413);

  await triggers.update(tr.id, {enabled: false});
  const off = await post(tr.url, {n: 5});
  assert.equal(off.status, 403);
  await new Promise(resolve => setTimeout(resolve, 50));
  assert.equal(calls.length, 3, 'a disabled trigger runs nothing');
});

test('a failing callback is reported in the fire event and lastResult', async t => {
  const {triggers, post, nextFire} = await setup(t, {runWorkflow: async () => { throw new Error('There is no workflow called ghost.'); }});
  const tr = await triggers.add({name: 'x', target: {type: 'workflow', name: 'ghost'}});
  await post(tr.url, {});
  const fire = await nextFire(1);
  assert.equal(fire.ok, false);
  assert.match(fire.error, /no workflow called ghost/);
  assert.match(triggers.list()[0].lastResult, /^error: There is no workflow/);
});

test('triggers persist with their tokens; targets and names are validated', async t => {
  const {triggers, file} = await setup(t);
  const a = await triggers.add({name: 'one', secret: 'abcdefgh', target: {type: 'workflow', name: 'mine', inputs: {x: 'a.b'}, workspace: path.resolve('/tmp/ws'), allowShell: true}});
  const saved = JSON.parse(fs.readFileSync(file, 'utf8'));
  assert.equal(saved[0].secret, 'abcdefgh');
  const again = new Triggers({file});
  const listed = await again.load();
  assert.equal(listed[0].id, a.id);
  assert.equal(listed[0].hasSecret, true);
  assert.equal(listed[0].url, '', 'no URL until the server is listening');
  assert.equal(listed[0].secret, undefined);
  await assert.rejects(triggers.add({name: '', target: {type: 'workflow', name: 'mine'}}), /Name the trigger/);
  await assert.rejects(triggers.add({name: 'x', target: {type: 'shell'}}), /workflow or a prompt/);
  await assert.rejects(triggers.add({name: 'x', target: {type: 'workflow', name: 'Bad Name'}}), /Name the workflow/);
  await assert.rejects(triggers.add({name: 'x', target: {type: 'workflow', name: 'ok', inputs: {x: 'a..b'}}}), /payload path/);
  await assert.rejects(triggers.add({name: 'x', target: {type: 'prompt', account: 'alpha', prompt: '{{inputs.x}}'}}), /payload\.some\.path/);
  await assert.rejects(triggers.add({name: 'x', secret: 'short', target: {type: 'workflow', name: 'ok'}}), /8–256/);
  await assert.rejects(triggers.update('nope', {}), /gone/);
  await triggers.remove(a.id);
  assert.deepEqual(triggers.list(), []);
  assert.throws(() => new Triggers({file, host: '0.0.0.0'}), /this computer only/);
  assert.equal(payloadValue({a: [{b: 'c'}]}, 'a.0.b'), 'c');
  assert.equal(payloadValue({a: {}}, 'a.constructor'), '');
  assert.deepEqual(validTarget({type: 'workflow', name: 'w'}), {type: 'workflow', name: 'w', inputs: {}});
});
