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
  // Feature flags default to the chat agent's own home (<userData>/backend).
  assert.equal(fs.readFileSync(path.join(dirs.data, 'backend', 'features.toml'), 'utf8'), '[speculation]\ndefault = true\n');
  assert.ok(!fs.existsSync(path.join(dirs.home, 'features.toml')), 'the CLI home is untouched');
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
  await page.locator('#team-error').getByText('Add at least two builder accounts first').waitFor({timeout: 10000});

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

test('question and plan cards, the resume bar, fan-out and auto-resume settings (no model turns)', {timeout: 180000}, async t => {
  const {app, page, errors} = await launch(t, {prefix: 'ok-e2e-ask'});
  await page.getByRole('button', {name: 'Start a session as lead'}).click({timeout: 60000});
  const panel = page.locator('.team-panel:not([hidden])');
  await panel.getByRole('textbox').waitFor({timeout: 60000});
  const [s] = await page.evaluate(() => window.overkill.hub.sessions());
  const emit = event => app.evaluate(({BrowserWindow}, value) => BrowserWindow.getAllWindows()[0].webContents.send('desktop:hub-event', value), event);

  // The events the hub sends when Claude Code calls AskUserQuestion and ExitPlanMode.
  await emit({type: 'session_event', event: {session: s.id, kind: 'question', requestId: 'ask-x', questions: [
    {id: '0', header: 'Database', question: 'Which database?', multi: false, other: true, secret: false, options: [{label: 'Postgres', description: 'relational'}, {label: 'SQLite', description: ''}]},
    {id: '1', header: 'Extras', question: 'Which extras?', multi: true, other: true, secret: false, options: [{label: 'Tests', description: ''}, {label: 'Docs', description: ''}]}]}});
  const card = panel.locator('.question-card');
  await card.waitFor();
  assert.equal(await card.locator('input[type=radio]').count(), 2);
  assert.equal(await card.locator('input[type=checkbox]').count(), 2);
  await card.getByRole('button', {name: 'Answer'}).click();
  await page.locator('#team-error').getByText('Pick an answer, type one, or dismiss the question.').waitFor();
  await card.getByLabel('Postgres').check();
  await card.getByLabel('Docs').check();
  await card.getByRole('button', {name: 'Answer'}).click();
  // The real session has no such pending question, so the hub refuses; this proves the call reaches it.
  await page.locator('#team-error').getByText('That question is no longer waiting for an answer.').waitFor();
  await emit({type: 'session_event', event: {session: s.id, kind: 'approval_resolved', requestId: 'ask-x', decision: 'answered'}});
  await card.waitFor({state: 'detached'});
  await panel.getByText('Answered: question: 2 questions').waitFor();

  await emit({type: 'session_event', event: {session: s.id, kind: 'plan_review', requestId: 'plan-x', plan: '## Steps\n\n1. Add the table\n2. Write tests'}});
  const plan = panel.locator('.plan-card');
  await plan.waitFor();
  await plan.getByRole('heading', {name: 'Steps'}).waitFor();
  for (const name of ['Approve, ask before edits', 'Approve, accept edits', 'Keep planning']) await plan.getByRole('button', {name}).waitFor();
  await emit({type: 'session_event', event: {session: s.id, kind: 'approval_resolved', requestId: 'plan-x', decision: 'revise'}});
  await panel.getByText('Sent back for changes: the plan').waitFor();

  await emit({type: 'session_event', event: {session: s.id, kind: 'resume', at: Date.now() + 3600000, known: true}});
  await panel.locator('.resume-bar').getByText(/Carrying on automatically at/).waitFor();
  await panel.locator('.resume-bar').getByRole('button', {name: 'Do not resume automatically'}).waitFor();
  await emit({type: 'session_event', event: {session: s.id, kind: 'resume', at: 0, reason: 'cancelled'}});
  await panel.locator('.resume-bar').waitFor({state: 'hidden'});
  await panel.getByText('Automatic resume cancelled.').waitFor();

  await page.keyboard.press('Control+K');
  await page.keyboard.type('Fan out');
  await page.keyboard.press('Enter');
  await page.locator('#team-fanout[open]').waitFor();
  await page.locator('#team-fanout-prompt').fill('Summarise the file');
  await page.locator('#team-fanout-items').fill('a.txt');
  await page.locator('#team-fanout-setup button[type=submit]').click();
  assert.match(await page.locator('#team-fanout-error').innerText(), /Put \{\{item\}\} in the prompt/);
  await page.locator('#team-fanout-close').click();

  await page.keyboard.press('Control+K');
  await page.keyboard.type('PR agent');
  await page.keyboard.press('Enter');
  await page.locator('#team-prwatch[open]').waitFor();
  await page.getByText('Nothing watched yet.').waitFor();
  await page.locator('#team-prwatch-kind').selectOption('repo');
  assert.equal(await page.locator('#team-prwatch-number').isHidden(), true, 'a repository watch has no PR number');
  await page.locator('#team-prwatch-kind').selectOption('pr');
  await page.locator('#team-prwatch-number').fill('');
  await page.locator('#team-prwatch-form button[type=submit]').click();
  await page.locator('#team-prwatch-error').waitFor();
  assert.match(await page.locator('#team-prwatch-error').innerText(), /number/i);
  await page.locator('#team-prwatch-close').click();

  await page.locator('#team-gateways-open').click();
  await page.locator('#gw-email-imap_tls').waitFor();
  assert.equal(await page.locator('#gw-email-imap_tls').inputValue(), 'tls');
  assert.equal(await page.locator('#gw-email-smtp_tls').inputValue(), 'starttls');
  assert.equal(await page.locator('#gw-email-imap_port').getAttribute('type'), 'number');
  assert.equal(await page.locator('#gw-email-password').getAttribute('type'), 'password');
  await page.keyboard.press('Escape');

  assert.equal((await page.evaluate(() => window.overkill.hub.policies())).autoResume, true);
  await page.evaluate(() => window.overkill.hub.setAutoResume(false));
  assert.equal((await page.evaluate(() => window.overkill.hub.policies())).autoResume, false);
  assert.deepEqual(errors, []);
});

test('dev server check finds console errors and failed requests in the browser pane', {timeout: 180000}, async t => {
  const http = require('node:http');
  const server = http.createServer((req, res) => {
    if (req.url === '/') { res.writeHead(200, {'content-type': 'text/html'}); res.end('<title>dev</title><script>console.error("boom from the app")</script><img src="/missing.png">'); return; }
    if (req.url === '/ok') { res.writeHead(200, {'content-type': 'text/html'}); res.end('<title>fine</title><p>all good</p>'); return; }
    res.writeHead(404); res.end('nope');
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => server.close());
  const base = `127.0.0.1:${server.address().port}`;
  const {page, errors} = await launch(t, {prefix: 'ok-e2e-dev'});
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Dev server check');
  await page.keyboard.press('Enter');
  await page.locator('#team-devcheck[open]').waitFor();
  await page.locator('#team-devcheck-url').fill(`${base}/`);
  await page.locator('#team-devcheck-run').click();
  await page.locator('#team-devcheck-status').getByText(/problem/).waitFor({timeout: 60000});
  const problems = await page.locator('#team-devcheck-problems li').allInnerTexts();
  assert.ok(problems.some(p => /console error: boom from the app/.test(p)), problems.join('\n'));
  assert.ok(problems.some(p => /HTTP 404: GET .*\/missing\.png/.test(p)), problems.join('\n'));
  await page.locator('#team-devcheck-url').fill(`${base}/ok`);
  await page.locator('#team-devcheck-run').click();
  await page.locator('#team-devcheck-status').getByText(/No problems found/).waitFor({timeout: 60000});
  await page.locator('#team-devcheck-auto').check();
  await page.locator('#team-devcheck-form button[type=submit]').click();
  assert.deepEqual(await page.evaluate(() => window.overkill.devCheck.get()), {url: `${base}/ok`, auto: true});
  await page.locator('#team-devcheck-close').click();
  assert.deepEqual(errors, []);
});

test('security scan finds a committed key with gitleaks; plugins panel lists the account marketplaces', {timeout: 240000}, async t => {
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-sec'});
  fs.writeFileSync(path.join(dirs.ws, 'settings.py'), 'AWS_KEY = "AKIA' + 'Z7Q3XPLM4RTY2WNB"\n');
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Security scan');
  await page.keyboard.press('Enter');
  await page.locator('#team-security[open]').waitFor();
  await page.locator('#team-security-form button[type=submit]').click();
  await page.locator('#team-security-status').getByText(/finding/).waitFor({timeout: 120000});
  const tools = await page.locator('#team-security-tools li').allInnerTexts();
  const findings = await page.locator('#team-security-findings li').allInnerTexts();
  if (tools.some(x => /^gitleaks: Not installed/.test(x))) t.diagnostic('gitleaks is not installed; skipped the finding check');
  else assert.ok(findings.some(f => /settings\.py:1 · gitleaks aws-access-token/.test(f)), findings.join('\n'));
  assert.equal(await dialogError(page, 'team-security-error'), '');
  await page.locator('#team-security-close').click();
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Claude Code plugins');
  await page.keyboard.press('Enter');
  await page.locator('#team-plugins[open]').waitFor();
  await page.waitForFunction(() => document.getElementById('team-plugins-installed').children.length > 0 || !document.getElementById('team-plugins-error').hidden, null, {timeout: 90000});
  assert.equal(await dialogError(page, 'team-plugins-error'), '');
  assert.equal(await page.locator('#team-plugins-account').inputValue(), 'lead');
  await page.locator('#team-plugins-filter').fill('zzzz-no-such-plugin');
  await page.locator('#team-plugins-available').getByText(/No plugins match|Nothing available/).waitFor();
  await page.locator('#team-plugins-close').click();
  assert.deepEqual(errors, []);
});

test('remote runs: cloud sandbox targets are saved with the key encrypted; a run on an unreachable host reports why', {timeout: 240000}, async t => {
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-rr'});
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Remote runs');
  await page.keyboard.press('Enter');
  await page.locator('#team-remoteruns[open]').waitFor();
  await page.locator('#team-remoteruns-list').getByText('No remote runs yet.').waitFor();
  await page.locator('#team-remoteruns-cloud summary').click();
  await page.locator('#team-cloud-name').fill('sandbox');
  await page.locator('#team-cloud-type').selectOption('e2b');
  await page.locator('#team-cloud-key').fill('e2b_fake_key_for_e2e_12345');
  await page.locator('#team-cloud-image').fill('claude-code');
  await page.locator('#team-remoteruns-target-form button[type=submit]').click();
  await page.locator('#team-remoteruns-targets').getByText('E2B template claude-code').waitFor();
  const saved = fs.readFileSync(path.join(dirs.data, 'cloud-targets.json'), 'utf8');
  assert.doesNotMatch(saved, /e2b_fake_key_for_e2e/, 'the API key is not stored in the clear');
  assert.match(saved, /"apiKeyEnc"/);
  // An SSH runtime that points nowhere: starting fails with a readable error and no run is left going.
  await page.evaluate(() => window.overkill.hub.saveRuntime({name: 'nowhere', type: 'ssh', host: 'nobody@127.0.0.1', port: 1}));
  await page.locator('#team-remoteruns-close').click();
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Remote runs');
  await page.keyboard.press('Enter');
  await page.locator('#team-remoteruns-target').selectOption('nowhere');
  await page.locator('#team-remoteruns-prompt').fill('say hi');
  await page.locator('#team-remoteruns-form button[type=submit]').click();
  await page.locator('#team-remoteruns-error').waitFor({state: 'visible', timeout: 90000});
  assert.match(await page.locator('#team-remoteruns-error').innerText(), /Could not start the run on|ssh|connect/i);
  const runs = await page.evaluate(() => window.overkill.remoteRuns.list());
  assert.deepEqual(runs.map(r => r.status), ['failed']);
  await page.locator('#team-remoteruns-list button', {hasText: 'Remove'}).click({trial: true});
  await page.evaluate(id => window.overkill.remoteRuns.remove({id, force: true}), runs[0].id);
  await page.evaluate(() => window.overkill.remoteRuns.removeTarget('sandbox'));
  assert.deepEqual(errors, []);
});

test('desktop extensions run sandboxed with a working panel; machine policy shows and blocks gateways; telemetry headers are encrypted', {timeout: 300000}, async t => {
  const policyDir = fs.mkdtempSync(path.join(require('node:os').tmpdir(), 'ok-e2e-pol-'));
  t.after(() => fs.rmSync(policyDir, {recursive: true, force: true}));
  const policyFile = path.join(policyDir, 'policy.json');
  fs.writeFileSync(policyFile, JSON.stringify({disableGateways: true, maxSessionUsd: 5}));
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-ext', env: {OVERKILL_POLICY_FILE: policyFile}});
  fs.cpSync(path.join(__dirname, '..', '..', 'examples', 'extensions', 'standup'), path.join(dirs.data, 'extensions', 'standup'), {recursive: true});
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Desktop extensions');
  await page.keyboard.press('Enter');
  await page.locator('#team-extensions[open]').waitFor();
  await page.locator('#team-extensions-reload').click();
  await page.locator('#team-extensions-list').getByText('standup', {exact: true}).waitFor({timeout: 30000});
  assert.match(await page.locator('#team-extensions-policy').innerText(), /Spend cap per session: \$5\.00.*Gateways off/);
  // Extensions you put in your own folder start on; turning one back on shows its permissions first.
  await page.locator('#team-extensions-list button', {hasText: 'Turn off'}).click();
  let asked = '';
  page.once('dialog', d => { asked = d.message(); d.accept(); });
  await page.locator('#team-extensions-list button', {hasText: 'Turn on'}).click();
  await page.locator('#team-extensions-list button', {hasText: 'Turn off'}).waitFor();
  assert.match(asked, /sessions\.read, notify, storage/);
  await page.locator('#team-extensions-commands').getByText('Standup: turns finished today').waitFor({timeout: 60000});
  let state = '';
  for (let i = 0; i < 60 && state !== 'running'; i++) { state = (await page.evaluate(() => window.overkill.extensions.status())).extensions.find(x => x.name === 'standup')?.status; if (state !== 'running') await new Promise(r => setTimeout(r, 500)); }
  assert.equal(state, 'running', JSON.stringify((await page.evaluate(() => window.overkill.extensions.status())).extensions));
  const ran = await page.evaluate(() => window.overkill.extensions.run({id: 'standup.turns'}).catch(e => ({error: e.message})));
  assert.deepEqual(ran, {result: {count: 0, sessions: 0}}, JSON.stringify(ran));
  await page.locator('#team-extensions-commands li', {hasText: 'turns finished today'}).locator('button').click();
  assert.equal(await dialogError(page, 'team-extensions-error'), '');
  const status = await page.evaluate(() => window.overkill.extensions.status());
  const ext = status.extensions.find(x => x.name === 'standup');
  assert.equal(ext.status, 'running');
  if (!ext.sandboxed) t.diagnostic('the extension process is not sandboxed on this Node/Electron');
  const panel = page.frameLocator('iframe.ext-frame');
  await panel.locator('#empty').waitFor({state: 'visible', timeout: 30000});
  assert.equal(await panel.locator('#error').isVisible(), false, 'the panel reached the app through the bridge');
  assert.equal(await dialogError(page, 'team-extensions-error'), '');
  await page.locator('#team-extensions-close').click();
  await assert.rejects(page.evaluate(() => window.overkill.gateways.start()), /turns gateways off/);
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Telemetry export');
  await page.keyboard.press('Enter');
  await page.locator('#team-telemetry[open]').waitFor();
  await page.locator('#team-telemetry-enabled').check();
  await page.locator('#team-telemetry-endpoint').fill('http://127.0.0.1:9');
  await page.locator('#team-telemetry-headers').fill('x-api-key: secret-header-value-123');
  await page.locator('#team-telemetry-form button[type=submit]').click();
  await page.locator('#team-telemetry-headers[placeholder*="Saved: x-api-key"]').waitFor();
  assert.doesNotMatch(fs.readFileSync(path.join(dirs.data, 'telemetry.json'), 'utf8'), /secret-header-value/);
  assert.equal(await dialogError(page, 'team-telemetry-error'), '');
  await page.locator('#team-telemetry-close').click();
  assert.deepEqual(errors, []);
});

test('workflows: built-ins listed, a saved shell workflow runs from the panel and from a webhook trigger', {timeout: 300000}, async t => {
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-wf'});
  await page.keyboard.press('Control+K');
  await page.keyboard.type('Workflows and webhook');
  await page.keyboard.press('Enter');
  await page.locator('#team-workflows[open]').waitFor();
  await page.locator('#team-workflows-list').getByText('implement-test-fix', {exact: true}).waitFor({timeout: 30000});
  await page.locator('#team-workflows-editor summary').click();
  await page.locator('#team-workflows-json').fill(JSON.stringify({name: 'say-hello', description: 'echo a greeting', inputs: [{name: 'who', label: 'Who', default: 'world'}], steps: [{id: 'greet', type: 'shell', command: 'node -e "console.log(\'hello \' + process.env.WF_INPUT_WHO)"'}]}));
  await page.locator('#team-workflows-save').click();
  await page.locator('#team-workflows-list').getByText('say-hello', {exact: true}).waitFor();
  assert.ok(fs.existsSync(path.join(dirs.ws, '.overkill', 'workflows', 'say-hello.json')));
  await page.locator('#team-workflows-list li', {hasText: 'say-hello'}).locator('button', {hasText: 'Run'}).click();
  await page.locator('#team-wf-in-who').fill('e2e');
  await page.locator('#team-workflows-shell').check();
  await page.locator('#team-workflows-run button[type=submit]').click();
  await page.locator('#team-workflows-runs').getByText('say-hello · done').waitFor({timeout: 60000});
  const runs = await page.evaluate(() => window.overkill.workflows.runs());
  assert.match(runs[0].steps[0].text, /hello e2e/);
  // Webhook: POST JSON to the trigger URL; the payload fills the input.
  const trigger = await page.evaluate(() => window.overkill.triggers.add({name: 'hook', target: {type: 'workflow', name: 'say-hello', inputs: {who: 'sender.login'}, allowShell: true}}));
  assert.match(trigger.url, /^http:\/\/127\.0\.0\.1:\d+\/hook\//);
  const res = await fetch(trigger.url, {method: 'POST', headers: {'content-type': 'application/json'}, body: JSON.stringify({sender: {login: 'octocat'}})});
  assert.equal(res.status, 202);
  const bad = await fetch(trigger.url.replace(/[^/]+$/, 'wrong-token'), {method: 'POST', body: '{}'});
  assert.equal(bad.status, 404);
  await page.waitForFunction(async () => (await window.overkill.workflows.runs()).some(r => r.status === 'done' && /hello octocat/.test(r.steps[0].text)), null, {timeout: 60000, polling: 500});
  await page.evaluate(id => window.overkill.triggers.remove(id), trigger.id);
  assert.equal(await dialogError(page, 'team-workflows-error'), '');
  await page.locator('#team-workflows-close').click();
  assert.deepEqual(errors, []);
});

test('IDE bridge: an editor connects with the lock-file token, shares its selection and receives openFile', {timeout: 240000}, async t => {
  const lockDir = fs.mkdtempSync(path.join(require('node:os').tmpdir(), 'ok-e2e-ide-'));
  t.after(() => fs.rmSync(lockDir, {recursive: true, force: true}));
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-ide', env: {OVERKILL_IDE_LOCK_DIR: lockDir}});
  let lock = null;
  for (let i = 0; i < 40 && !lock; i++) { const f = fs.readdirSync(lockDir).find(n => n.endsWith('.json')); if (f) lock = JSON.parse(fs.readFileSync(path.join(lockDir, f), 'utf8')); else await new Promise(r => setTimeout(r, 250)); }
  assert.ok(lock?.port && lock?.token, 'the app wrote a lock file');
  await assert.rejects(new Promise((resolve, reject) => { const bad = new WebSocket(`ws://127.0.0.1:${lock.port}/`, ['overkill-ide.v1', 'overkill-token.wrong']); bad.onopen = resolve; bad.onerror = () => reject(new Error('refused')); }), /refused/);
  const ws = new WebSocket(`ws://127.0.0.1:${lock.port}/`, ['overkill-ide.v1', `overkill-token.${lock.token}`]);
  const got = [];
  ws.onmessage = m => got.push(JSON.parse(m.data));
  await new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = reject; });
  t.after(() => ws.close());
  const file = path.join(dirs.ws, 'app.js');
  fs.writeFileSync(file, 'const a = 1;\nconst b = 2;\n');
  ws.send(JSON.stringify({type: 'hello', ide: 'vscode-test', version: '1.0', workspaceFolders: [dirs.ws]}));
  ws.send(JSON.stringify({type: 'selection', file, range: {start: {line: 1, character: 0}, end: {line: 1, character: 12}}, text: 'const b = 2;', language: 'javascript'}));
  await page.waitForFunction(async () => (await window.overkill.ide.clients()).length === 1, null, {timeout: 30000, polling: 250});
  let block = '';
  for (let i = 0; i < 40 && !block; i++) { block = await page.evaluate(() => window.overkill.ide.context()); if (!block) await new Promise(r => setTimeout(r, 250)); }
  assert.match(block, /@selection app\.js:2/);
  assert.match(block, /const b = 2;/);
  await page.evaluate(p => window.overkill.ide.openFile({path: p, line: 2}), file);
  for (let i = 0; i < 40 && !got.some(m => m.type === 'openFile'); i++) await new Promise(r => setTimeout(r, 100));
  const open = got.find(m => m.type === 'openFile');
  assert.ok(open, JSON.stringify(got));
  assert.equal(path.resolve(open.path), path.resolve(file));
  assert.deepEqual(errors, []);
});

test('roles are optional, default modes (yolo) persist, and the orchestrate dialog lists the accounts', {timeout: 180000}, async t => {
  const {page, dirs, errors} = await launch(t, {prefix: 'ok-e2e-orch', account: true});
  await page.locator('#team-account-list .acct', {hasText: 'lead'}).waitFor({timeout: 30000});
  assert.match(await page.locator('#sub-lead').innerText(), /Claude Code/);
  await page.locator('#team-mode-claude option[value=bypassPermissions]').waitFor({state: 'attached', timeout: 30000});
  await page.locator('#team-mode-claude').selectOption('bypassPermissions');
  await page.locator('#team-confirm-ok').click();
  await page.waitForFunction(() => document.getElementById('team-mode-claude').dataset.yolo === 'true', null, {timeout: 15000});
  const policies = JSON.parse(fs.readFileSync(path.join(dirs.root, 'policies.json'), 'utf8'));
  assert.equal(policies.defaultModes.claude, 'bypassPermissions');
  await page.locator('#team-safety-hooks').waitFor();
  assert.equal(await page.locator('#team-safety-hooks').isChecked(), true);
  await page.locator('#team-orch-open').click();
  await page.locator('#team-orch[open]').waitFor();
  assert.deepEqual(await page.locator('#team-orch-lead option').allInnerTexts(), ['lead · Claude Code']);
  assert.equal(await page.locator('#team-orch-workers input:checked').count(), 1);
  await page.locator('#team-orch-cancel').click();
  await page.locator('#team-palette-open').click();
  await page.getByRole('option', {name: /Orchestrate a team/}).first().waitFor({timeout: 10000});
  assert.deepEqual(errors, []);
});

test('sidebar: every panel is listed in folding groups that remember their state; alerts and worktrees open', {timeout: 180000}, async t => {
  const {page, errors} = await launch(t, {prefix: 'ok-e2e-side'});
  for (const id of ['team-debate-open', 'team-bestof-open', 'team-fanout-open', 'team-workflows-open', 'team-remoteruns-open', 'team-prwatch-open', 'team-security-open', 'team-devcheck-open', 'team-telemetry-open', 'team-deskext-open', 'team-ccplugins-open', 'team-usage-open', 'team-worktrees-open', 'team-alerts-open'])
    assert.equal(await page.locator(`#${id}`).count(), 1, id);
  await page.locator('#side-head-connect').click();
  assert.equal(await page.locator('#side-grp-connect').isHidden(), true);
  await page.reload();
  await page.waitForSelector('#team-view:not([hidden])', {timeout: 30000});
  assert.equal(await page.locator('#side-head-connect').getAttribute('aria-expanded'), 'false', 'the folded group stays folded and the team view reopens');
  await page.locator('#side-head-connect').click();
  await page.locator('#team-alerts-open').click();
  await page.locator('#team-alerts[open]').waitFor();
  await page.waitForFunction(() => !/Loading/.test(document.getElementById('team-alerts-status').textContent), null, {timeout: 60000});
  await page.locator('#team-alerts-close').click();
  await page.locator('#team-worktrees-open').click();
  await page.locator('#team-worktrees[open]').waitFor();
  await page.locator('#team-worktrees-close').click();
  assert.deepEqual(errors, []);
});
