'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {PrWatcher, summarizeChecks, actionsIds, PR_FIELDS, LIST_FIELDS} = require('../src/pr-watch.cjs');

const MIN = 60000, TICK = MIN;
const SHA1 = 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678';
const SHA2 = 'ffeeddccbbaa99887766554433221100aabbccdd';

// Fake gh: routes each call by its arguments to scripted state. Records every call.
function fakeGh() {
  const gh = {
    calls: [], pr: null, list: [], logs: {}, login: 'me', fail: null,
    exec: async (args, opts) => {
      gh.calls.push({args, cwd: opts?.cwd});
      const cmd = args.join(' ');
      if (gh.fail) return {stdout: '', stderr: gh.fail, code: 1};
      if (args[0] === 'pr' && args[1] === 'view') {
        assert.equal(args[3], '--json'); assert.equal(args[4], PR_FIELDS);
        return {stdout: JSON.stringify(gh.pr), stderr: '', code: 0};
      }
      if (args[0] === 'pr' && args[1] === 'list') {
        assert.equal(cmd, `pr list --state open --json ${LIST_FIELDS} --limit 30`);
        return {stdout: JSON.stringify(gh.list), stderr: '', code: 0};
      }
      if (cmd === 'api user --jq .login') return {stdout: `${gh.login}\n`, stderr: '', code: 0};
      if (args[0] === 'run' && args[1] === 'view') {
        const key = args.includes('--job') ? `job:${args[args.indexOf('--job') + 1]}` : `run:${args[2]}`;
        if (key in gh.logs) return {stdout: gh.logs[key], stderr: '', code: 0};
        return {stdout: '', stderr: 'log not found', code: 1};
      }
      return {stdout: '', stderr: `unexpected gh call: ${cmd}`, code: 1};
    },
    count: re => gh.calls.filter(c => re.test(c.args.join(' '))).length,
  };
  return gh;
}

function basePr(over = {}) {
  return {
    number: 12, title: 'Add widgets', url: 'https://github.com/o/r/pull/12', state: 'OPEN',
    headRefName: 'feat/widgets', headRefOid: SHA1, baseRefName: 'main', mergeStateStatus: 'CLEAN',
    statusCheckRollup: [
      {__typename: 'CheckRun', name: 'lint', workflowName: 'CI', status: 'COMPLETED', conclusion: 'SUCCESS', detailsUrl: 'https://github.com/o/r/actions/runs/100/job/200', startedAt: '2026-11-24T10:00:00Z', completedAt: '2026-11-24T10:01:00Z'},
    ],
    reviews: [], comments: [], ...over,
  };
}
const failing = (name, run, job, extra = {}) => ({__typename: 'CheckRun', name, workflowName: 'CI', status: 'COMPLETED', conclusion: 'FAILURE', detailsUrl: `https://github.com/o/r/actions/runs/${run}/job/${job}`, startedAt: '2026-11-24T10:00:00Z', completedAt: '2026-11-24T10:05:00Z', ...extra});
const comment = (id, login, body, createdAt, extra = {}) => ({id, author: {login}, body, createdAt, viewerDidAuthor: false, ...extra});

function setup(t, opts = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-prwatch-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const repo = path.join(dir, 'repo');
  fs.mkdirSync(repo);
  const clock = {now: Date.UTC(2026, 10, 24, 10, 0)};
  const gh = fakeGh();
  const file = path.join(dir, 'state', 'pr-watches.json');
  const make = () => new PrWatcher({file, exec: gh.exec, now: () => clock.now, tickMs: TICK, ...opts});
  const watcher = make();
  const events = [];
  watcher.on('trigger', e => events.push(e));
  return {dir, repo, clock, gh, file, watcher, events, make};
}

test('baseline records existing comments; a new comment fires once; own comments are skipped', async t => {
  const {repo, clock, gh, watcher, events} = setup(t);
  gh.pr = basePr({comments: [comment('c1', 'alice', 'old note', '2026-11-24T09:00:00Z')], reviews: [{id: 'r1', author: {login: 'bob'}, state: 'APPROVED', body: '', submittedAt: '2026-11-24T09:10:00Z'}]});
  const w = await watcher.add({kind: 'pr', workspace: repo, number: 12, account: 'lead'});
  assert.equal(await watcher.tick(), 1);
  assert.equal(events.length, 0, 'first poll is only a baseline');
  assert.equal(gh.calls[0].cwd, repo);

  clock.now += TICK;
  gh.pr.comments.push(comment('c2', 'alice', 'Please rename `foo` to `bar`.', '2026-11-24T10:30:00Z'));
  gh.pr.comments.push(comment('c3', 'me', 'my own reply', '2026-11-24T10:31:00Z', {viewerDidAuthor: true}));
  gh.pr.reviews.push({id: 'r2', author: {login: 'carol'}, state: 'CHANGES_REQUESTED', body: '', submittedAt: '2026-11-24T10:32:00Z'});
  gh.pr.reviews.push({id: 'r3', author: {login: 'me'}, state: 'COMMENTED', body: 'self review', submittedAt: '2026-11-24T10:33:00Z'});
  await watcher.tick();
  assert.equal(events.length, 1);
  const e = events[0];
  assert.equal(e.event, 'review_comments');
  assert.equal(e.watch, w.id); assert.equal(e.kind, 'pr'); assert.equal(e.account, 'lead');
  assert.deepEqual(e.pr, {number: 12, title: 'Add widgets', url: 'https://github.com/o/r/pull/12', headRefName: 'feat/widgets'});
  assert.match(e.text, /@alice commented:\n {2}> Please rename `foo` to `bar`\./);
  assert.match(e.text, /@carol reviewed \(changes requested\)/);
  assert.doesNotMatch(e.text, /my own reply|self review|old note/);
  assert.match(e.text, /commit on branch feat\/widgets/);
  assert.match(e.text, /Do not push/);
  assert.equal(gh.count(/^api user/), 1);

  clock.now += TICK;
  await watcher.tick();
  assert.equal(events.length, 1, 'the same comment does not fire again');
  gh.pr.comments.push(comment('c4', 'dave', 'one more', '2026-11-24T10:40:00Z'));
  clock.now += TICK;
  await watcher.tick();
  assert.equal(events.length, 2);
  assert.equal(gh.count(/^api user/), 1, 'the signed-in login is looked up once');
  assert.equal(watcher.list()[0].fired, 2);
  assert.equal(watcher.list()[0].seen, undefined, 'seen-state stays internal');
});

test('failing checks fire once per head sha with the log tail; a new push fires again', async t => {
  const {repo, clock, gh, watcher, events} = setup(t);
  const bigLog = `${'x'.repeat(20000)}\nbuild\tRun tests\t2026-11-24T10:04:59.1234567Z \u001b[31mFAIL\u001b[0m widgets.test.js:42 expected 3 got 4\n`;
  gh.logs['job:201'] = bigLog;
  gh.pr = basePr();
  gh.pr.statusCheckRollup.push(failing('test', 100, 201));
  gh.pr.statusCheckRollup.push({__typename: 'StatusContext', context: 'ci/legacy', state: 'SUCCESS', targetUrl: 'https://ci.example/1'});
  await watcher.add({kind: 'pr', workspace: repo, number: 12, account: 'lead', allowPush: true});
  await watcher.tick();
  assert.equal(events.length, 1, 'checks already red on the first poll fire at once');
  const e = events[0];
  assert.equal(e.event, 'checks_failed');
  assert.equal(e.sha, SHA1);
  assert.deepEqual(e.checks, ['test (CI)']);
  assert.match(e.text, /^CI failed on PR #12 \(Add widgets\) at a1b2c3d on branch feat\/widgets/);
  assert.match(e.text, /Failing checks: test \(CI\)\./);
  assert.match(e.text, /build\tRun tests\tFAIL widgets\.test\.js:42 expected 3 got 4/, 'ANSI and timestamps stripped');
  assert.match(e.text, /push branch feat\/widgets/);
  assert.ok(Buffer.byteLength(e.text) < 12 * 1024, 'prompt stays under 12 KB');
  assert.ok(!e.text.includes('x'.repeat(7000)), 'only the tail of the log is kept');
  assert.equal(gh.count(/^run view --job 201 --log-failed$/), 1);

  for (let i = 0; i < 3; i++) { clock.now += TICK; await watcher.tick(); }
  assert.equal(events.length, 1, 'one event per head sha, not one per tick');

  // New push, still red.
  gh.pr.headRefOid = SHA2;
  gh.pr.statusCheckRollup = [failing('test', 101, 301), failing('lint', 101, 302)];
  gh.logs['job:301'] = 'test\tstep\tboom one\n';
  gh.logs['job:302'] = 'lint\tstep\tboom two\n';
  clock.now += TICK;
  await watcher.tick();
  assert.equal(events.length, 2);
  assert.equal(events[1].sha, SHA2);
  assert.match(events[1].text, /at ffeeddc/);
  assert.match(events[1].text, /boom one/); assert.match(events[1].text, /boom two/);
});

test('failing checks wait for pending checks, up to the settle time', async t => {
  const {repo, clock, gh, watcher, events} = setup(t, {settleMs: 5 * MIN});
  gh.pr = basePr({statusCheckRollup: [failing('lint', 100, 200), {__typename: 'CheckRun', name: 'test', workflowName: 'CI', status: 'IN_PROGRESS', conclusion: '', detailsUrl: 'https://github.com/o/r/actions/runs/100/job/201'}]});
  gh.logs['job:200'] = 'lint failed\n';
  await watcher.add({kind: 'pr', workspace: repo, number: 12, account: 'lead'});
  await watcher.tick();
  assert.equal(events.length, 0, 'waits while other checks still run');
  clock.now += TICK;
  gh.pr.statusCheckRollup[1] = failing('test', 100, 201);
  gh.logs['job:201'] = 'test failed\n';
  await watcher.tick();
  assert.equal(events.length, 1);
  assert.deepEqual(events[0].checks, ['lint (CI)', 'test (CI)']);

  // A check that never finishes does not hold the event back forever.
  gh.pr.headRefOid = SHA2;
  gh.pr.statusCheckRollup = [failing('lint', 102, 400), {__typename: 'CheckRun', name: 'slow', status: 'QUEUED'}];
  clock.now += TICK; await watcher.tick();
  clock.now += TICK; await watcher.tick();
  assert.equal(events.length, 1);
  clock.now += 5 * MIN; await watcher.tick();
  assert.equal(events.length, 2);
  assert.match(events[1].text, /Still running when this was sent: slow/);
  assert.match(events[1].text, /log unavailable/, 'a missing log is noted, not fatal');
});

test('conflict fires when the PR turns DIRTY; merged fires once and stops polling', async t => {
  const {repo, clock, gh, watcher, events} = setup(t);
  gh.pr = basePr();
  await watcher.add({kind: 'pr', workspace: repo, number: 12, account: 'lead'});
  await watcher.tick();
  clock.now += TICK; gh.pr.mergeStateStatus = 'DIRTY'; await watcher.tick();
  clock.now += TICK; gh.pr.mergeStateStatus = 'UNKNOWN'; await watcher.tick();
  clock.now += TICK; gh.pr.mergeStateStatus = 'DIRTY'; await watcher.tick();
  assert.deepEqual(events.map(e => e.event), ['conflict'], 'UNKNOWN flicker does not re-fire');
  assert.match(events[0].text, /merge conflicts with main/);
  assert.match(events[0].text, /Merge origin\/main into feat\/widgets/);

  clock.now += TICK; gh.pr.state = 'MERGED'; await watcher.tick();
  assert.deepEqual(events.map(e => e.event), ['conflict', 'merged']);
  const w = watcher.list()[0];
  assert.equal(w.finished, 'merged');
  assert.equal(w.next, 0);
  const before = gh.calls.length;
  for (let i = 0; i < 3; i++) { clock.now += TICK; assert.equal(await watcher.tick(), 0); }
  await watcher.pollNow(w.id);
  assert.equal(gh.calls.length, before, 'a finished watch is not polled');
  assert.equal(events.length, 2);
});

test('repo watch: baseline, then new PRs fire; drafts are skipped until ready', async t => {
  const {repo, clock, gh, watcher, events} = setup(t);
  const p = (number, isDraft = false) => ({number, title: `PR ${number}`, url: `https://github.com/o/r/pull/${number}`, headRefName: `b${number}`, author: {login: 'sai'}, isDraft, createdAt: '2026-11-24T09:00:00Z'});
  gh.list = [p(5), p(4, true)];
  const w = await watcher.add({kind: 'repo', workspace: repo, account: 'reviewer'});
  await watcher.tick();
  assert.equal(events.length, 0);
  clock.now += TICK;
  gh.list = [p(7, true), p(6), p(5), p(4, true)];
  await watcher.tick();
  assert.deepEqual(events.map(e => [e.event, e.pr.number]), [['new_pr', 6]]);
  assert.equal(events[0].kind, 'repo'); assert.equal(events[0].watch, w.id);
  assert.match(events[0].text, /^Review PR #6 \(PR 6\) by @sai, branch b6\./);
  assert.match(events[0].text, /gh pr diff 6/);
  assert.match(events[0].text, /file:line/);
  assert.match(events[0].text, /Do not edit files/);
  clock.now += TICK; await watcher.tick();
  assert.equal(events.length, 1, 'no repeat');
  clock.now += TICK; gh.list = [p(7), p(6), p(5), p(4, true)]; await watcher.tick();
  assert.deepEqual(events.map(e => e.pr.number), [6, 7], 'a skipped draft fires once it is ready');
  clock.now += TICK; gh.list = [p(7), p(6), p(5), p(4)]; await watcher.tick();
  assert.equal(events.length, 2, 'a draft from the baseline does not fire');
  await watcher.update(w.id, {includeDrafts: true});
  clock.now += TICK; gh.list = [p(8, true), p(7)]; await watcher.tick();
  assert.deepEqual(events.map(e => e.pr.number), [6, 7, 8]);
});

test('gh errors are recorded, back off after three failures, and do not stop other watches', async t => {
  const {repo, dir, clock, gh, watcher} = setup(t);
  const other = path.join(dir, 'other'); fs.mkdirSync(other);
  gh.pr = basePr();
  const a = await watcher.add({kind: 'pr', workspace: repo, number: 12, account: 'lead'});
  // Second watch whose exec throws outright.
  const realExec = watcher.exec;
  watcher.exec = async (args, opts) => { if (opts.cwd === other) throw new Error('spawn gh ENOENT'); return realExec(args, opts); };
  const b = await watcher.add({kind: 'repo', workspace: other, account: 'lead'});
  await watcher.tick();
  let [wa, wb] = watcher.list();
  assert.equal(wa.lastError, ''); assert.equal(wa.lastPoll, clock.now);
  assert.match(wb.lastError, /ENOENT/); assert.equal(wb.errors, 1);

  gh.fail = 'HTTP 502: Bad Gateway (https://api.github.com/graphql)\nmore';
  for (let i = 0; i < 2; i++) { clock.now += TICK; await watcher.tick(); }
  wa = watcher.list().find(w => w.id === a.id);
  assert.equal(wa.errors, 2);
  assert.equal(wa.lastError, 'gh pr view 12: HTTP 502: Bad Gateway (https://api.github.com/graphql)');
  clock.now += TICK; await watcher.tick();
  wa = watcher.list().find(w => w.id === a.id);
  assert.equal(wa.errors, 3);
  assert.equal(wa.next, wa.lastPoll + 5 * TICK, 'backs off to 5x the tick');
  const calls = gh.calls.length;
  for (let i = 0; i < 4; i++) { clock.now += TICK; await watcher.tick(); }
  assert.equal(gh.calls.length, calls, 'nothing polled during the back-off');
  gh.fail = null;
  clock.now += TICK; await watcher.tick();
  wa = watcher.list().find(w => w.id === a.id);
  assert.equal(wa.errors, 0); assert.equal(wa.lastError, '');
  wb = watcher.list().find(w => w.id === b.id);
  assert.ok(wb.errors >= 3, 'the throwing watch keeps its own error count');
});

test('two polls of the same watch never overlap', async t => {
  const {repo, gh, watcher} = setup(t);
  gh.pr = basePr();
  let release;
  const gate = new Promise(r => { release = r; });
  const realExec = watcher.exec;
  watcher.exec = async (args, opts) => { await gate; return realExec(args, opts); };
  const w = await watcher.add({kind: 'pr', workspace: repo, number: 12, account: 'lead'});
  const p1 = watcher.pollNow(w.id);
  const p2 = await watcher.pollNow(w.id);
  assert.equal(p2.skipped, true);
  assert.equal(await watcher.tick(), 0, 'tick skips a running watch');
  assert.equal(watcher.list()[0].running, true);
  release();
  const r1 = await p1;
  assert.equal(r1.skipped, false);
  assert.equal(gh.count(/^pr view/), 1);
});

test('input is validated', async t => {
  const {repo, dir, watcher} = setup(t);
  const bad = async (input, re) => assert.rejects(watcher.add(input), re);
  await bad({kind: 'issue', workspace: repo, account: 'lead'}, /Choose what to watch/);
  await bad({kind: 'pr', workspace: 'relative/path', number: 1, account: 'lead'}, /repo folder first/);
  await bad({kind: 'pr', workspace: path.join(dir, 'missing'), number: 1, account: 'lead'}, /does not exist/);
  fs.writeFileSync(path.join(dir, 'file.txt'), 'x');
  await bad({kind: 'pr', workspace: path.join(dir, 'file.txt'), number: 1, account: 'lead'}, /does not exist/);
  await bad({kind: 'pr', workspace: repo, number: 0, account: 'lead'}, /PR number/);
  await bad({kind: 'pr', workspace: repo, number: 1.5, account: 'lead'}, /PR number/);
  await bad({kind: 'pr', workspace: repo, number: '-3', account: 'lead'}, /PR number/);
  await bad({kind: 'pr', workspace: repo, number: 1, account: ''}, /Choose an account/);
  await bad({kind: 'pr', workspace: repo, number: 1, account: 'Has Spaces'}, /Choose an account/);
  await bad({kind: 'pr', workspace: repo, number: 1, account: 'a'.repeat(41)}, /Choose an account/);
  const w = await watcher.add({kind: 'pr', workspace: repo, number: '7', account: 'lead'});
  assert.equal(w.number, 7); assert.equal(w.allowPush, false); assert.equal(w.enabled, true);
  await bad({kind: 'pr', workspace: repo + path.sep, number: 7, account: 'other'}, /already watched/);
  await watcher.add({kind: 'repo', workspace: repo, account: 'lead'});
  await bad({kind: 'repo', workspace: repo, account: 'lead'}, /already watched/);
  await assert.rejects(watcher.update(w.id, {account: 'BAD NAME'}), /Choose an account/);
  await assert.rejects(watcher.update(w.id, {includeDrafts: true}), /Only repo watches/);
  await assert.rejects(watcher.update('nope', {enabled: false}), /gone/);
  await assert.rejects(watcher.remove('nope'), /gone/);
  for (let i = 100; watcher.list().length < 20; i++) await watcher.add({kind: 'pr', workspace: repo, number: i, account: 'lead'});
  await bad({kind: 'pr', workspace: repo, number: 999, account: 'lead'}, /At most 20/);
});

test('update, disable, remove and persistence round-trip through load()', async t => {
  const {repo, clock, gh, file, watcher, events, make} = setup(t);
  gh.pr = basePr({comments: [comment('c1', 'alice', 'old', '2026-11-24T09:00:00Z')]});
  const w = await watcher.add({kind: 'pr', workspace: repo, number: 12, account: 'lead'});
  await watcher.tick();
  const u = await watcher.update(w.id, {account: 'fixer', allowPush: true, enabled: false});
  assert.equal(u.account, 'fixer'); assert.equal(u.allowPush, true); assert.equal(u.enabled, false); assert.equal(u.next, 0);
  clock.now += TICK;
  assert.equal(await watcher.tick(), 0, 'disabled watches are not polled');
  await watcher.update(w.id, {enabled: true});
  assert.ok(fs.existsSync(file));
  assert.deepEqual(fs.readdirSync(path.dirname(file)), ['pr-watches.json'], 'no temp file left behind');

  // A fresh instance reloads the watch with its seen-state: the old comment stays seen.
  const again = make();
  const got = [];
  again.on('trigger', e => got.push(e));
  const listed = await again.load();
  assert.equal(listed.length, 1);
  assert.equal(listed[0].id, w.id); assert.equal(listed[0].account, 'fixer'); assert.equal(listed[0].allowPush, true);
  assert.equal(listed[0].pr.title, 'Add widgets');
  gh.pr.comments.push(comment('c2', 'bob', 'new one', '2026-11-24T10:20:00Z'));
  clock.now += TICK;
  await again.tick();
  assert.equal(got.length, 1);
  assert.match(got[0].text, /new one/); assert.doesNotMatch(got[0].text, /\bold\b/);
  assert.match(got[0].text, /push branch feat\/widgets/, 'allowPush survives the reload');
  assert.equal(events.length, 0);

  await again.remove(w.id);
  assert.deepEqual(await make().load(), []);
  fs.writeFileSync(file, '{not json');
  assert.deepEqual(await make().load(), [], 'a corrupt file loads as empty');
});

test('start and stop manage the timer', async t => {
  const {watcher} = setup(t);
  watcher.start(); watcher.start();
  assert.ok(watcher.timer);
  watcher.stop();
  assert.equal(watcher.timer, null);
});

test('helpers: check buckets and Actions ids', () => {
  const {failed, pending} = summarizeChecks([
    {__typename: 'CheckRun', name: 'a', status: 'COMPLETED', conclusion: 'FAILURE', completedAt: '2026-11-24T10:00:00Z'},
    {__typename: 'CheckRun', name: 'a', status: 'COMPLETED', conclusion: 'SUCCESS', completedAt: '2026-11-24T11:00:00Z'},
    {__typename: 'CheckRun', name: 'b', status: 'COMPLETED', conclusion: 'CANCELLED'},
    {__typename: 'CheckRun', name: 'c', status: 'COMPLETED', conclusion: 'TIMED_OUT'},
    {__typename: 'CheckRun', name: 'd', status: 'IN_PROGRESS', conclusion: ''},
    {__typename: 'StatusContext', context: 'e', state: 'ERROR'},
    {__typename: 'StatusContext', context: 'f', state: 'PENDING'},
  ]);
  assert.deepEqual(failed.map(c => c.name), ['c', 'e'], 'a re-run that passed replaces the failure; cancelled is not a failure');
  assert.deepEqual(pending.map(c => c.name), ['d', 'f']);
  assert.deepEqual(actionsIds('https://github.com/o/r/actions/runs/123/job/456'), {run: '123', job: '456'});
  assert.deepEqual(actionsIds('https://github.com/o/r/actions/runs/123'), {run: '123', job: ''});
  assert.equal(actionsIds('https://ci.example/build/1'), null);
});

test('failed logs show the lines around the errors, not the runner cleanup at the end', () => {
  const {focusLog} = require('../src/pr-watch.cjs');
  const noise = Array.from({length: 200}, (_, i) => `job\tUNKNOWN STEP\t[git-mirror] cleanup ${i}`);
  const log = ['job\tUNKNOWN STEP\tgo build ./...', 'job\tUNKNOWN STEP\t##[error]internal/a.go:3:1: undefined: x', 'job\tUNKNOWN STEP\t##[error]Process completed with exit code 1.', ...noise].join('\n');
  const out = focusLog(log, 6000);
  assert.match(out, /undefined: x/);
  assert.doesNotMatch(out, /cleanup 150/);
  assert.match(focusLog(noise.join('\n'), 300), /cleanup 199/, 'no error lines: the tail');
});
