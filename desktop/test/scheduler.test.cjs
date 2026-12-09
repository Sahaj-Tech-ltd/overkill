'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {Scheduler, nextRun} = require('../src/scheduler.cjs');

function setup(t, start = new Date(2026, 10, 24, 8, 0).getTime()) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-sched-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const clock = {now: start};
  const sched = new Scheduler({file: path.join(dir, 'schedules.json'), now: () => clock.now});
  const fired = [];
  sched.on('fire', async item => { fired.push(item.prompt); if (item.prompt === 'boom') throw new Error('no session'); return {text: 'sent'}; });
  return {dir, clock, sched, fired, ws: dir};
}
const MIN = 60000;

test('once, interval and daily schedules fire when due and persist', async t => {
  const {dir, clock, sched, fired, ws} = setup(t);
  const once = await sched.add({account: 'lead', prompt: 'once', workspace: ws, repeat: 'once', at: clock.now + 10 * MIN});
  await sched.add({account: 'lead', prompt: 'every', workspace: ws, repeat: 'interval', minutes: 30});
  await sched.add({account: 'lead', prompt: 'daily', workspace: ws, repeat: 'daily', time: '09:00'});
  assert.equal(await sched.tick(), 0);
  clock.now += 10 * MIN; await sched.tick();
  assert.deepEqual(fired, ['once']);
  assert.equal(sched.list().find(i => i.id === once.id).enabled, false, 'a one-off disables itself');
  clock.now += 20 * MIN; await sched.tick();
  assert.deepEqual(fired, ['once', 'every']);
  clock.now += 30 * MIN; await sched.tick();
  assert.deepEqual(fired.slice(2).sort(), ['daily', 'every'], '09:00 daily and the next interval');
  clock.now += 10 * MIN; await sched.tick();
  assert.equal(fired.length, 4, 'daily does not fire twice the same day');
  const daily = sched.list().find(i => i.prompt === 'daily');
  assert.equal(new Date(daily.next).getDate(), 25);
  assert.equal(daily.when, 'Daily at 09:00');
  assert.match(daily.lastResult, /^ok/);
  // Reload from disk.
  const again = new Scheduler({file: path.join(dir, 'schedules.json'), now: () => clock.now});
  assert.equal((await again.load()).length, 3);
});

test('errors are recorded, pause and resume, run now, remove', async t => {
  const {clock, sched, fired, ws} = setup(t);
  const bad = await sched.add({account: 'lead', prompt: 'boom', workspace: ws, repeat: 'interval', minutes: 5});
  const r = await sched.runNow(bad.id);
  assert.match(r.lastResult, /^error: no session/);
  await sched.setEnabled(bad.id, false);
  clock.now += 60 * MIN;
  assert.equal(await sched.tick(), 0, 'paused schedules do not fire');
  await sched.setEnabled(bad.id, true);
  assert.equal(await sched.tick(), 0, 'resuming does not fire immediately');
  clock.now += 5 * MIN;
  assert.equal(await sched.tick(), 1);
  await sched.remove(bad.id);
  assert.equal(sched.list().length, 0);
  assert.deepEqual(fired, ['boom', 'boom']);
});

test('input is validated', async t => {
  const {clock, sched, ws} = setup(t);
  await assert.rejects(sched.add({account: 'lead', prompt: '', workspace: ws, repeat: 'once', at: clock.now + MIN}), /prompt/);
  await assert.rejects(sched.add({account: 'Bad Name', prompt: 'x', workspace: ws, repeat: 'once', at: clock.now + MIN}), /account/);
  await assert.rejects(sched.add({account: 'lead', prompt: 'x', workspace: 'relative', repeat: 'once', at: clock.now + MIN}), /workspace/);
  await assert.rejects(sched.add({account: 'lead', prompt: 'x', workspace: ws, repeat: 'once', at: clock.now - 10 * MIN}), /future/);
  await assert.rejects(sched.add({account: 'lead', prompt: 'x', workspace: ws, repeat: 'interval', minutes: 1}), /5 minutes/);
  await assert.rejects(sched.add({account: 'lead', prompt: 'x', workspace: ws, repeat: 'daily', time: '25:00'}), /time of day/);
  await assert.rejects(sched.add({account: 'lead', prompt: 'x', workspace: ws, repeat: 'hourly'}), /how often/);
  assert.equal(nextRun({enabled: false}, 0), 0);
});
