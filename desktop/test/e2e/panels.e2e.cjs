'use strict';
// Panels that need no model and no Docker.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), path = require('node:path');
const {launch, dialogError} = require('./helpers.cjs');

test('memory: standing orders and lessons round-trip through the Overkill tools', {timeout: 240000}, async t => {
  const {page, errors} = await launch(t, {prefix: 'ok-e2e-mem'});
  await page.locator('#team-memory-open').click();
  await page.locator('#mem-tab-orders').click();
  await page.getByLabel('New standing order').fill('E2E: always say hi');
  await page.getByLabel('New standing order').press('Enter');
  await page.locator('#team-memory-panel .mem-title', {hasText: 'E2E: always say hi'}).waitFor({timeout: 90000});
  await page.locator('#mem-tab-learnings').click();
  await page.getByLabel('New lesson').fill('E2E lesson: the mock server must run');
  await page.getByLabel('New lesson').press('Enter');
  await page.locator('#team-memory-panel .mem-title', {hasText: 'E2E lesson'}).waitFor({timeout: 60000});
  await page.locator('#mem-tab-soul').click();
  await page.locator('#team-memory-panel .mem-soul').waitFor();
  assert.equal(await dialogError(page, 'team-memory-error'), '');
  await page.locator('#team-memory-import').click();
  await page.locator('#team-import[open]').waitFor();
  await page.waitForFunction(() => !/Looking/.test(document.getElementById('team-import-list').innerText), null, {timeout: 30000});
  await page.locator('#team-import-close').click();
  assert.deepEqual(errors, []);
});

test('backend settings: feature flags write features.toml and config set applies', {timeout: 180000}, async t => {
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-set'});
  await page.locator('#team-ext-open').click();
  await page.locator('#ext-tab-settings').click();
  await page.locator('#flag-speculation').waitFor({timeout: 30000});
  await page.locator('#flag-speculation').check();
  await page.waitForFunction(() => true);
  await new Promise(r => setTimeout(r, 1000));
  assert.equal(fs.readFileSync(path.join(dirs.home, 'features.toml'), 'utf8'), '[speculation]\ndefault = true\n');
  await page.getByLabel('Setting', {exact: true}).fill('cost.daily_limit_usd');
  await page.getByLabel('Value', {exact: true}).fill('7.5');
  await page.getByRole('button', {name: 'Set', exact: true}).click();
  await page.waitForFunction(() => /daily_limit_usd\s*=\s*7\.5/.test(document.querySelector('pre[aria-label^="Overkill configuration"]')?.textContent || ''), null, {timeout: 30000});
  assert.equal(await dialogError(page, 'team-ext-error'), '');
  // Switching tabs quickly must not let a slower tab paint over this one.
  await page.locator('#ext-tab-installed').click();
  await page.locator('#ext-tab-settings').click();
  await new Promise(r => setTimeout(r, 4000));
  assert.ok(await page.locator('#flag-speculation').count(), 'the settings tab stays on screen');
  assert.deepEqual(errors, []);
});

test('bots and runtimes save, list and delete', {timeout: 120000}, async t => {
  const {page, errors} = await launch(t, {prefix: 'ok-e2e-bot'});
  await page.locator('#team-bots-open').click();
  await page.locator('#team-bot-name').fill('scout');
  await page.locator('#team-bot-model').fill('haiku');
  await page.locator('#team-bot-persona').fill('Be brief.');
  await page.locator('#team-bots-form button[type=submit]').click();
  await page.locator('#team-bots-list li[data-name=scout]').waitFor();
  assert.match(await page.locator('#team-bots-list li[data-name=scout]').innerText(), /on lead · haiku/);
  await page.locator('#team-bots-close').click();
  await page.locator('#team-runtimes-open').click();
  await page.locator('#team-rt-name').fill('far');
  await page.locator('#team-rt-host').fill('nobody@127.0.0.1');
  await page.locator('#team-rt-port').fill('1');
  await page.locator('#team-runtimes-form button[type=submit]').click();
  await page.locator('#team-runtimes-list li[data-name=far]').waitFor();
  await page.getByRole('button', {name: 'Test far'}).click();
  await page.waitForFunction(() => /^[✓✗]/.test(document.getElementById('team-runtimes-status').textContent), null, {timeout: 60000});
  assert.match(await page.locator('#team-runtimes-status').innerText(), /^✗ far:/, 'a refused SSH host fails cleanly');
  await page.locator('#team-rt-name').fill('-bad');
  await page.locator('#team-rt-host').fill('-oProxyCommand=calc');
  await page.locator('#team-runtimes-form button[type=submit]').click();
  assert.equal(await page.locator('#team-runtimes-list li').count(), 1, 'invalid runtimes are refused');
  await page.getByRole('button', {name: 'Delete far'}).click();
  await page.locator('#team-runtimes-list .side-empty').waitFor();
  assert.deepEqual(errors, []);
});

test('session limits, goal mode and best of N dialogs (no model turns)', {timeout: 180000}, async t => {
  const {page, errors} = await launch(t, {prefix: 'ok-e2e-goalui'});
  // Best of N needs two builder accounts; with one it says so.
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Best of N');
  await page.keyboard.press('Enter');
  await page.getByText('Add at least two builder accounts first').waitFor({timeout: 10000});

  await page.getByRole('button', {name: 'Start a session as lead'}).click({timeout: 60000});
  const panel = page.locator('.team-panel:not([hidden])');
  await panel.getByRole('textbox').waitFor({timeout: 60000});
  await panel.getByRole('textbox').click();

  await page.keyboard.press('Control+K');
  await page.keyboard.type('Limits for this session');
  await page.keyboard.press('Enter');
  await page.locator('#team-limits[open]').waitFor();
  assert.match(await page.locator('#team-limits-used').innerText(), /Used so far: \$0\.00 and 0 tool calls\./);
  await page.locator('#team-limits-usd').fill('3');
  await page.locator('#team-limits-tools').fill('60');
  await page.locator('#team-limits-form button[type=submit]').click();
  await page.locator('#team-limits').waitFor({state: 'hidden'});
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Limits for this session');
  await page.keyboard.press('Enter');
  await page.locator('#team-limits[open]').waitFor();
  assert.deepEqual([await page.locator('#team-limits-usd').inputValue(), await page.locator('#team-limits-tools').inputValue()], ['3', '60'], 'saved limits come back');
  await page.locator('#team-limits-cancel').click();

  await page.keyboard.press('Control+K');
  await page.keyboard.type('Work toward a goal');
  await page.keyboard.press('Enter');
  await page.locator('#team-loop[open]').waitFor();
  assert.equal(await page.locator('#team-loop-until').isHidden(), true, 'judge mode hides the stop word');
  assert.equal(await page.locator('#team-loop-prompt-label').innerText(), 'Goal');
  await page.locator('#team-loop-mode').selectOption('word');
  assert.equal(await page.locator('#team-loop-until').isVisible(), true);
  await page.locator('#team-loop-cancel').click();
  assert.deepEqual(errors, []);
});
