'use strict';
// Needs Docker and the postgres:16 image (and a node image for runtimes); skips otherwise. Never pulls.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), path = require('node:path');
const {execFileSync} = require('node:child_process');
const {launch, dockerReady, dockerImage, dialogError} = require('./helpers.cjs');
const NODE_IMAGE = process.env.OVERKILL_E2E_NODE_IMAGE || 'node:22';

test('automation: local database, daemon, alarms and scheduled jobs', {timeout: 420000, skip: !dockerReady() || !dockerImage('postgres:16') ? 'needs Docker and the postgres:16 image' : false}, async t => {
  const container = `ok-e2e-pg-${process.pid}`;
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-auto', env: {OVERKILL_DESKTOP_DB_CONTAINER: container}});
  t.after(() => {
    let volume = ''; try { volume = JSON.parse(fs.readFileSync(path.join(dirs.data, 'database.json'), 'utf8')).volume; } catch {}
    try { execFileSync('docker', ['rm', '-f', container], {stdio: 'ignore'}); } catch {}
    if (volume) try { execFileSync('docker', ['volume', 'rm', volume], {stdio: 'ignore'}); } catch {}
  });
  await page.locator('#team-auto-open').click();
  await page.getByRole('button', {name: /Set up database|Start database/}).click({timeout: 60000});
  await page.getByRole('button', {name: 'Start daemon'}).waitFor({timeout: 120000});
  await page.getByRole('button', {name: 'Start daemon'}).click();
  await page.getByRole('button', {name: 'Stop daemon'}).waitFor({timeout: 30000});
  await page.waitForFunction(() => /RPC socket/.test(document.querySelector('.auto-log')?.textContent || ''), null, {timeout: 60000});
  assert.match(await page.locator('.auto-log').innerText(), /automation engine started/, 'the alarm store migrates on a fresh database');

  await page.locator('#auto-tab-alarms').click();
  await page.getByLabel('When', {exact: true}).fill('in 2h');
  await page.getByLabel('Alarm prompt').fill('E2E check the deploy');
  await page.getByRole('button', {name: 'Set alarm'}).click();
  await page.locator('#team-auto-panel li', {hasText: 'state: pending'}).waitFor({timeout: 60000});
  await page.locator('#team-auto-panel li').getByRole('button', {name: 'Cancel'}).first().click();
  await page.locator('#team-auto-panel li', {hasText: 'state: cancelled'}).waitFor({timeout: 30000});

  await page.locator('#auto-tab-cron').click();
  await page.getByLabel('Schedule (five cron fields)').fill('0 9 * * 1-5');
  await page.locator('#team-auto-panel').getByLabel('Command', {exact: true}).fill('echo good morning');
  await page.getByLabel('Job name').fill('e2e morning');
  await page.getByRole('button', {name: 'Add job'}).click();
  await page.getByRole('button', {name: 'Pause e2e morning'}).click({timeout: 30000});
  await page.getByRole('button', {name: 'Resume e2e morning'}).waitFor({timeout: 15000});
  await page.getByRole('button', {name: 'Delete e2e morning'}).click();
  await page.getByRole('button', {name: 'Delete', exact: true}).last().click();
  await page.locator('#team-auto-panel .side-empty', {hasText: 'No scheduled jobs'}).waitFor({timeout: 15000});
  assert.equal(await dialogError(page, 'team-auto-error'), '');

  await page.locator('#auto-tab-setup').click();
  await page.getByRole('button', {name: 'Stop daemon'}).click();
  await page.getByRole('button', {name: 'Start daemon'}).waitFor({timeout: 30000});
  assert.deepEqual(errors, []);
});

test('runtimes: fresh container and running container answer', {timeout: 300000, skip: !dockerReady() || !dockerImage(NODE_IMAGE) ? `needs Docker and ${NODE_IMAGE}` : false}, async t => {
  const box = `ok-e2e-rt-${process.pid}`;
  execFileSync('docker', ['run', '-d', '--rm', '--pull', 'never', '--name', box, NODE_IMAGE, 'sleep', '600']);
  t.after(() => { try { execFileSync('docker', ['rm', '-f', box], {stdio: 'ignore'}); } catch {} });
  const {page, errors} = await launch(t, {prefix: 'ok-e2e-rt'});
  await page.locator('#team-runtimes-open').click();
  const add = async fields => {
    for (const [k, v] of Object.entries(fields)) { if (k === 'type') await page.locator('#team-rt-type').selectOption(v); else await page.locator(`#team-rt-${k}`).fill(v); }
    await page.locator('#team-runtimes-form button[type=submit]').click();
    await page.locator(`#team-runtimes-list li[data-name=${fields.name}]`).waitFor();
  };
  const check = async name => {
    await page.locator('#team-runtimes-status').evaluate(n => { n.textContent = ''; });
    await page.getByRole('button', {name: `Test ${name}`}).click();
    await page.waitForFunction(() => /^[✓✗]/.test(document.getElementById('team-runtimes-status').textContent), null, {timeout: 120000});
    return page.locator('#team-runtimes-status').innerText();
  };
  await add({name: 'jail', type: 'docker-run', image: NODE_IMAGE, cli: 'node'});
  await add({name: 'box', type: 'docker-exec', container: box, path: '/', cli: 'node'});
  assert.match(await check('jail'), /^✓ jail: v\d+/);
  assert.match(await check('box'), /^✓ box: v\d+/);
  assert.deepEqual(errors, []);
});
