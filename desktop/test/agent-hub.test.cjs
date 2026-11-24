'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {AgentHub, AccountStore, accountEnv, safeSignInURL} = require('../src/agent-hub.cjs');

const fixtures = path.join(__dirname, 'fixtures');
const binaries = provider => ({command: process.execPath, prefix: [path.join(fixtures, provider === 'claude' ? 'fake-claude.cjs' : 'fake-codex.cjs')]});
function setup(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-hub-'));
  const workspace = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-ws-'));
  const opened = [];
  const hub = new AgentHub({store: new AccountStore(root), binaries, openExternal: url => { opened.push(url); }, overkillExecutable: process.execPath});
  const events = [];
  hub.on('event', e => events.push(e));
  t.after(async () => { await hub.closeAll(); for (const dir of [root, workspace]) fs.rmSync(dir, {recursive: true, force: true, maxRetries: 10, retryDelay: 100}); });
  const waitFor = (predicate, label, ms = 8000) => new Promise((resolve, reject) => {
    const started = Date.now();
    const tick = () => { const hit = events.find(predicate); if (hit) return resolve(hit); if (Date.now() - started > ms) return reject(new Error(`timed out waiting for ${label}`)); setTimeout(tick, 15); };
    tick();
  });
  return {hub, root, workspace, events, opened, waitFor};
}
const sessionEvent = (kind, extra = () => true) => e => e.type === 'session_event' && e.event.kind === kind && extra(e.event);

test('account store enforces providers, roles and a single lead', async t => {
  const {hub, root} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await assert.rejects(hub.addAccount({name: 'lead2', provider: 'claude', role: 'main'}), /already a lead/);
  await assert.rejects(hub.addAccount({name: 'cx', provider: 'codex', role: 'main'}), /can be/);
  await assert.rejects(hub.addAccount({name: '../x', provider: 'claude', role: 'sub'}), /lowercase/);
  await hub.addAccount({name: 'cx', provider: 'codex', role: 'reviewer'});
  await hub.setRole({name: 'cx', role: 'operator'});
  const list = await hub.accounts();
  assert.deepEqual(list.map(a => [a.name, a.provider, a.role]), [['lead', 'claude', 'main'], ['cx', 'codex', 'operator']]);
  const saved = JSON.parse(fs.readFileSync(path.join(root, 'accounts.json'), 'utf8'));
  assert.ok(saved.every(a => a.config_dir.startsWith(root)), 'new accounts get their own profile folder');
  const removed = await hub.removeAccount('cx');
  assert.ok(fs.existsSync(removed.keptProfile), 'removing keeps the login folder');
});

test('account environment isolates credentials and nesting markers', () => {
  const env = accountEnv({provider: 'codex', config_dir: '/p'}, {PATH: 'x', OPENAI_API_KEY: 's', anthropic_api_key: 's', CLAUDECODE: '1', CODEX_HOME: '/old'});
  assert.deepEqual(env, {PATH: 'x', CODEX_HOME: '/p'});
});

test('only known https sign-in pages can be opened', () => {
  assert.ok(safeSignInURL('https://auth.openai.com/oauth/authorize?x=1'));
  assert.ok(safeSignInURL('https://claude.com/cai/oauth/authorize'));
  assert.equal(safeSignInURL('http://auth.openai.com/'), null);
  assert.equal(safeSignInURL('https://auth.openai.com.evil.test/'), null);
  assert.equal(safeSignInURL('file:///etc/passwd'), null);
});

test('claude sign-in shows the page and accepts a pasted code', async t => {
  const {hub, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  assert.equal((await hub.status('lead')).signedIn, false);
  await hub.login({name: 'lead'});
  const url = await waitFor(e => e.type === 'login' && e.state === 'url', 'login url');
  assert.equal(url.needsCode, true);
  assert.match(url.url, /^https:\/\/claude\.com\//);
  await assert.rejects(async () => hub.submitLoginCode({name: 'lead', code: 'has space'}), /exactly/);
  hub.submitLoginCode({name: 'lead', code: 'good-code'});
  const done = await waitFor(e => e.type === 'login' && e.state !== 'url', 'login result');
  assert.equal(done.state, 'done');
  assert.match(done.detail, /lead@example\.test/);
});

test('codex sign-in opens the ChatGPT page and completes', async t => {
  const {hub, waitFor, opened} = setup(t);
  await hub.addAccount({name: 'cx', provider: 'codex', role: 'reviewer'});
  await hub.login({name: 'cx'});
  const done = await waitFor(e => e.type === 'login' && (e.state === 'done' || e.state === 'failed'), 'codex login');
  assert.equal(done.state, 'done');
  assert.deepEqual(opened, ['https://auth.openai.com/oauth/authorize?x=1']);
  assert.equal((await hub.status('cx')).signedIn, true);
});

test('claude live session streams, asks for approval in-app and keeps going', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'helper', provider: 'claude', role: 'sub'});
  const info = await hub.startSession({name: 'lead', workspace});
  await waitFor(sessionEvent('info', e => /overkill-accounts/.test(e.text) || /MCP/.test(e.text)), 'lead connected with delegation server');
  await hub.send({session: info.id, text: 'say hello'});
  const end = await waitFor(sessionEvent('turn_end'), 'first turn');
  assert.equal(end.event.text, 'Hello');
  assert.equal(events.filter(sessionEvent('text_delta')).map(e => e.event.text).join(''), 'Hello');
  await hub.send({session: info.id, text: 'please edit a file'});
  const approval = await waitFor(sessionEvent('approval'), 'approval request');
  assert.match(approval.event.title, /Write/);
  hub.decide({session: info.id, requestId: approval.event.requestId, allow: true});
  const second = await waitFor(sessionEvent('turn_end', e => e.text === 'edited'), 'second turn');
  assert.equal(second.event.ok, true);
  const mcp = JSON.parse(fs.readFileSync(path.join(hub.store.root, 'lead-mcp.json'), 'utf8'));
  assert.deepEqual(mcp.mcpServers['overkill-accounts'].args, ['claude', 'mcp']);
});

test('codex review fails over to another reviewer when one hits its limit', async t => {
  const {hub, workspace, waitFor, root} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'cx1', provider: 'codex', role: 'reviewer'});
  await hub.addAccount({name: 'cx2', provider: 'codex', role: 'reviewer'});
  fs.writeFileSync(path.join(root, 'profiles', 'cx1', 'limited'), '');
  const lead = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: lead.id, text: 'say hello'});
  await waitFor(sessionEvent('turn_end'), 'lead turn');
  const first = await hub.review({lead: lead.id, mode: 'redteam'});
  assert.equal(first.account, 'cx1');
  await waitFor(e => e.type === 'notice' && /cx1 hit its usage limit/.test(e.text), 'failover notice');
  const ok = await waitFor(sessionEvent('turn_end', e => e.ok && /review of custom/.test(e.text)), 'review on cx2');
  const reviewer = hub.listSessions().find(s => s.id === ok.event.session);
  assert.equal(reviewer.account, 'cx2');
  await hub.sendFindings({reviewer: reviewer.id, lead: lead.id});
  await waitFor(sessionEvent('message', e => e.session === lead.id && /Findings from the Codex reviewer \(cx2\)/.test(e.text)), 'findings to lead');
});

test('codex command approvals round-trip through the app', async t => {
  const {hub, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  const info = await hub.startSession({name: 'op', workspace});
  await hub.send({session: info.id, text: 'run the tests'});
  const approval = await waitFor(sessionEvent('approval'), 'codex approval');
  assert.equal(approval.event.detail, 'npm test');
  hub.decide({session: info.id, requestId: approval.event.requestId, allow: false});
  const end = await waitFor(sessionEvent('turn_end'), 'codex turn end');
  assert.equal(end.event.text, 'skipped');
});
