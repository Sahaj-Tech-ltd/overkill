'use strict';
// Real agent turns on your signed-in Claude Code account, on Haiku. Opt in
// with OVERKILL_E2E_AGENT=1; they spend a little of your usage.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), path = require('node:path');
const {launch, agentEnabled, dialogError} = require('./helpers.cjs');
const skip = agentEnabled() ? false : 'set OVERKILL_E2E_AGENT=1 to run agent turns';

async function ask(page, text) {
  const panel = page.locator('.team-panel:not([hidden])');
  const before = await panel.getByText(/^Finished/).count();
  await panel.getByRole('textbox').fill(text);
  await panel.getByRole('textbox').press('Enter');
  for (let i = 0; i < 80; i++) {
    const allow = panel.getByRole('button', {name: /^Allow/});
    if (await allow.count()) await allow.first().click();
    if (await panel.getByText(/^Finished/).count() > before) break;
    await new Promise(r => setTimeout(r, 2000));
  }
  return panel.locator('.team-entry.assistant .answer').last().innerText();
}

test('a session reads Overkill memory over MCP, is journaled, and exports as HTML', {timeout: 600000, skip}, async t => {
  const {app, page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-agent'});
  await page.locator('#team-memory-open').click();
  await page.locator('#mem-tab-orders').click();
  await page.getByLabel('New standing order').fill('E2E: always say hi');
  await page.getByLabel('New standing order').press('Enter');
  await page.locator('#team-memory-panel .mem-title', {hasText: 'E2E: always say hi'}).waitFor({timeout: 90000});
  await page.locator('#team-memory-close').click();
  await page.getByRole('button', {name: 'Start a session as lead'}).click({timeout: 60000});
  const panel = page.locator('.team-panel:not([hidden])');
  await panel.getByLabel('Model').waitFor({state: 'visible', timeout: 60000});
  await panel.getByLabel('Model').selectOption('haiku');
  const answer = await ask(page, 'Call the overkill-tools MCP tool standing_order_list, then reply with only the text of the first standing order.');
  assert.match(answer, /always say hi/i);

  await page.locator('#team-memory-open').click();
  await page.locator('#mem-tab-journal').click();
  await page.locator('#team-memory-panel').getByRole('button', {name: /^Replay/}).first().click({timeout: 30000});
  await page.waitForFunction(() => /user_input/.test(document.querySelector('#team-memory-panel pre.mem-raw:not([hidden])')?.textContent || ''), null, {timeout: 60000});
  await page.locator('#team-memory-close').click();

  const file = path.join(dirs.ws, 'out.html');
  await app.evaluate(({dialog}, f) => { dialog.showSaveDialog = async () => ({canceled: false, filePath: f}); }, file);
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Export as a web page');
  await page.keyboard.press('Enter');
  await new Promise(r => setTimeout(r, 1500));
  const html = fs.readFileSync(file, 'utf8');
  assert.match(html, /Content-Security-Policy/); assert.doesNotMatch(html, /<script/i);
  assert.deepEqual(errors, []);
});

test('bots keep their persona and model; group chat passes @mentions on; Save as skill writes SKILL.md', {timeout: 900000, skip}, async t => {
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-bots'});
  await page.locator('#team-bots-open').click();
  for (const [name, persona] of [['scout', 'Always begin every reply with the word SCOUT in capitals. One sentence.'], ['critic', 'You are a sceptic. One sentence.']]) {
    await page.locator('#team-bot-name').fill(name); await page.locator('#team-bot-model').fill('haiku'); await page.locator('#team-bot-persona').fill(persona);
    await page.locator('#team-bots-form button[type=submit]').click(); await page.locator(`#team-bots-list li[data-name=${name}]`).waitFor();
  }
  await page.getByRole('button', {name: 'Start a session with scout'}).click();
  const panel = page.locator('.team-panel:not([hidden])');
  await panel.getByRole('textbox').waitFor({timeout: 60000});
  await page.waitForFunction(() => document.querySelector('.team-panel:not([hidden]) select[aria-label=Model]')?.value === 'haiku', null, {timeout: 60000});
  assert.match(await ask(page, 'What is 2+2?'), /^SCOUT/);

  await panel.getByRole('button', {name: 'Turn this work into a reusable skill'}).last().click();
  await page.waitForFunction(() => !document.getElementById('team-skill-save').disabled || !document.getElementById('team-skill-error').hidden, null, {timeout: 180000});
  assert.equal(await dialogError(page, 'team-skill-error'), '');
  await page.locator('#team-skill-scope').selectOption('workspace');
  await page.locator('#team-skill-save').click();
  await page.locator('#team-skill').waitFor({state: 'hidden'});
  const skill = fs.readdirSync(path.join(dirs.ws, '.claude', 'skills'))[0];
  assert.ok(fs.existsSync(path.join(dirs.ws, '.codex', 'skills', skill, 'SKILL.md')));

  await page.locator('#team-bots-open').click();
  await page.getByRole('button', {name: 'Start a session with critic'}).click();
  await new Promise(r => setTimeout(r, 5000));
  await page.locator('#team-bots-open').click();
  await page.locator('#team-bots-room').click();
  await page.locator('#team-room-setup button[type=submit]').click();
  await page.locator('#team-room-text').fill('@scout should we add tests? Then ask @critic for a view.');
  await page.locator('#team-room-say button[type=submit]').click();
  await page.waitForFunction(() => document.querySelectorAll('#team-room-log li').length >= 3 && !/replying/.test(document.getElementById('team-room-status').textContent), null, {timeout: 300000});
  const whos = await page.locator('#team-room-log .debate-who').allInnerTexts();
  assert.ok(whos.includes('@scout') && whos.includes('@critic'), 'both bots spoke');
  await page.locator('#team-room-stop').click();
  assert.deepEqual(errors, []);
});

test('goal mode: a Haiku session works until the judge says the goal is met; session limits save', {timeout: 900000, skip}, async t => {
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-goal'});
  await page.getByRole('button', {name: 'Start a session as lead'}).click({timeout: 60000});
  const panel = page.locator('.team-panel:not([hidden])');
  await panel.getByLabel('Model').waitFor({state: 'visible', timeout: 60000});
  await panel.getByLabel('Model').selectOption('haiku');

  // Session limits through the palette.
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Limits for this session');
  await page.keyboard.press('Enter');
  await page.locator('#team-limits[open]').waitFor();
  await page.locator('#team-limits-usd').fill('3');
  await page.locator('#team-limits-tools').fill('60');
  await page.locator('#team-limits-form button[type=submit]').click();
  await page.locator('#team-limits').waitFor({state: 'hidden'});

  // Goal mode hides the stop-word fields.
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Work toward a goal');
  await page.keyboard.press('Enter');
  await page.locator('#team-loop[open]').waitFor();
  assert.equal(await page.locator('#team-loop-until').isHidden(), true);
  await page.locator('#team-loop-prompt').fill('Create a file named done.txt in the current folder containing exactly the word ok, then show its contents to prove it.');
  await page.locator('#team-loop-max').fill('4');
  await page.locator('#team-loop-submit').click();
  for (let i = 0; i < 200; i++) {
    const allow = panel.getByRole('button', {name: /^Allow/});
    if (await allow.count()) await allow.first().click();
    if (await panel.getByText(/Loop ended after \d+ turns?:/).count()) break;
    await new Promise(r => setTimeout(r, 2000));
  }
  assert.match(await panel.getByText(/Loop ended after \d+ turns?:/).last().innerText(), /the judge says the goal is met/);
  assert.equal(fs.readFileSync(path.join(dirs.ws, 'done.txt'), 'utf8').trim(), 'ok');
  assert.deepEqual(errors, []);
});
