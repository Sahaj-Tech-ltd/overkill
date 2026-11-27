'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const {spawn} = require('node:child_process');
const {AgentHub, AccountStore} = require('../src/agent-hub.cjs');

const fixtures = path.join(__dirname, 'fixtures');
const binaries = provider => ({command: process.execPath, prefix: [path.join(fixtures, provider === 'claude' ? 'fake-claude.cjs' : 'fake-codex.cjs')]});
function setup(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-team-'));
  const workspace = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-teamws-'));
  const hub = new AgentHub({store: new AccountStore(root), binaries, openExternal: () => {}, overkillExecutable: process.execPath});
  hub.setOverkillTools(false);
  const events = [];
  hub.on('event', e => events.push(e));
  t.after(async () => { await hub.closeAll(); for (const dir of [root, workspace]) fs.rmSync(dir, {recursive: true, force: true, maxRetries: 10, retryDelay: 100}); });
  const waitFor = (predicate, label, ms = 8000) => new Promise((resolve, reject) => {
    const started = Date.now();
    const tick = () => { const hit = events.find(predicate); if (hit) return resolve(hit); if (Date.now() - started > ms) return reject(new Error(`timed out waiting for ${label}`)); setTimeout(tick, 15); };
    tick();
  });
  return {hub, root, workspace, events, waitFor};
}
const call = async (hub, teamId, name, args = {}) => {
  const r = await hub.teamRpc(teamId, 'tools/call', {name, arguments: args});
  const text = r.content.map(c => c.text).join('');
  if (r.isError) throw new Error(text);
  try { return JSON.parse(text); } catch { return text; }
};
const post = (url, token, body) => new Promise((resolve, reject) => {
  const req = http.request(url, {method: 'POST', headers: {'content-type': 'application/json', ...(token ? {authorization: `Bearer ${token}`} : {})}}, res => { let d = ''; res.on('data', c => { d += c; }); res.on('end', () => resolve({status: res.statusCode, body: d})); });
  req.on('error', reject); req.end(JSON.stringify(body));
});

test('accounts need no role, and new sessions start in the default mode you pick', async t => {
  const {hub, workspace} = setup(t);
  await hub.addAccount({name: 'c1', provider: 'claude'});
  await hub.addAccount({name: 'cx', provider: 'codex'});
  assert.deepEqual((await hub.accounts()).map(a => [a.name, a.role, a.roleLabel]), [['c1', '', 'Any job'], ['cx', '', 'Any job']]);
  await assert.rejects(hub.setDefaultModes({claude: 'nonsense'}), /Unknown/);
  assert.deepEqual(await hub.setDefaultModes({claude: 'bypassPermissions', codex: 'full'}), {claude: 'bypassPermissions', codex: 'full'});
  const saved = JSON.parse(fs.readFileSync(path.join(hub.store.root, 'policies.json'), 'utf8'));
  assert.equal(saved.defaultModes.claude, 'bypassPermissions');
  const a = await hub.startSession({name: 'c1', workspace});
  assert.equal(hub.session(a.id).permissionMode, 'bypassPermissions');
  const b = await hub.startSession({name: 'cx', workspace});
  assert.equal(hub.session(b.id).settings.mode, 'full');
  assert.equal(hub.session(b.id).turnSettings().approvalPolicy, 'never');
  assert.deepEqual(await hub.setDefaultModes({claude: '', codex: ''}), {});
  const c = await hub.startSession({name: 'c1', workspace});
  assert.equal(hub.session(c.id).permissionMode, 'default');
  // A role-less Claude account is offered the other role-less Claude accounts as helpers, never itself.
  await hub.addAccount({name: 'c2', provider: 'claude'});
  const lead = await hub.leadOptions('c1');
  assert.match(lead.systemPrompt, /Helper accounts: c2\./);
  assert.equal(lead.servers['overkill-accounts'].env.OVERKILL_DELEGATE_EXCLUDE, 'c1');
});

test('a Codex orchestrator starts Claude workers, decides their approvals and gets their reports', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'cx', provider: 'codex'});
  await hub.addAccount({name: 'c1', provider: 'claude'});
  await hub.addAccount({name: 'c2', provider: 'claude'});
  const {team, session} = await hub.startTeam({orchestrator: 'cx', workspace, approvals: 'orchestrator'});
  assert.equal(session.team.as, 'orchestrator');
  assert.deepEqual(team.accounts.sort(), ['c1', 'c2', 'cx']);
  const orch = hub.session(session.id);
  const server = orch.mcpServers['overkill-team'];
  assert.deepEqual(server.args, ['mcp-bridge']);
  assert.match(server.env.OVERKILL_BRIDGE_URL, /^http:\/\/127\.0\.0\.1:\d+\/mcp$/);
  assert.match(orch.instructions, /orchestrator of a team/);
  assert.match(orch.instructions, /c1 \(Claude Code\)/);

  // The loopback bridge: wrong or missing tokens are refused; the right one lists the tools.
  assert.equal((await post(server.env.OVERKILL_BRIDGE_URL, 'nope', {jsonrpc: '2.0', id: 1, method: 'tools/list'})).status, 401);
  assert.equal((await post(server.env.OVERKILL_BRIDGE_URL, '', {jsonrpc: '2.0', id: 1, method: 'tools/list'})).status, 401);
  const listed = JSON.parse((await post(server.env.OVERKILL_BRIDGE_URL, server.env.OVERKILL_BRIDGE_TOKEN, {jsonrpc: '2.0', id: 1, method: 'tools/list'})).body);
  assert.ok(listed.result.tools.some(x => x.name === 'start_worker'));

  const listing = await call(hub, team.id, 'list_team');
  assert.deepEqual(listing.accounts.map(a => a.name).sort(), ['c1', 'c2', 'cx']);
  await assert.rejects(call(hub, team.id, 'start_worker', {account: 'ghost', task: 'x'}), /not on this team/);

  // Worker 1 wants to run a tool: in autopilot it starts in acceptEdits and the ask goes to the orchestrator.
  const w1 = await call(hub, team.id, 'start_worker', {account: 'c1', task: 'please edit a file', name: 'api'});
  assert.equal(w1.worker, 'api-1');
  const ws1 = hub.session(w1.session_tab);
  assert.equal(ws1.permissionMode, 'acceptEdits');
  assert.equal(ws1.team.lead, 'cx');
  assert.match(ws1.systemPrompt, /worker "api-1"/);
  const first = await call(hub, team.id, 'wait_for_reports', {timeout_seconds: 10});
  assert.equal(first.decisions.length, 1);
  assert.equal(first.decisions[0].kind, 'approval');
  assert.match(first.decisions[0].title, /Write/);
  assert.equal(first.workers[0].status, 'needs_decision');
  await call(hub, team.id, 'answer_worker', {worker: 'api-1', request_id: first.decisions[0].request_id, decision: 'allow'});
  const second = await call(hub, team.id, 'wait_for_reports', {timeout_seconds: 10});
  assert.deepEqual(second.reports.map(r => [r.worker, r.report]), [['api-1', 'edited']]);

  // Worker 2 answers; a deny with a reason reaches Claude Code as the denial message.
  const w2 = await call(hub, team.id, 'start_worker', {account: 'c2', task: 'please edit a file'});
  const d = await call(hub, team.id, 'wait_for_reports', {workers: [w2.worker], timeout_seconds: 10});
  await call(hub, team.id, 'answer_worker', {worker: w2.worker, request_id: d.decisions[0].request_id, decision: 'deny', reason: 'not that file'});
  await waitFor(e => e.type === 'session_event' && e.event.kind === 'approval_resolved' && e.event.decision === 'denied', 'denied');
  await assert.rejects(call(hub, team.id, 'answer_worker', {worker: w2.worker, request_id: d.decisions[0].request_id, decision: 'allow'}), /no longer pending/);

  // With no wait open, a finished report is delivered to the idle orchestrator as a message.
  await call(hub, team.id, 'message_worker', {worker: 'api-1', text: 'say hello'});
  await waitFor(e => e.type === 'session_event' && e.event.kind === 'message' && e.event.role === 'user' && /Team update:/.test(e.event.text) && /Report from api-1/.test(e.event.text), 'report delivered to orchestrator', 10000);

  const status = await call(hub, team.id, 'worker_status');
  assert.equal(status.workers.length, 2);
  await call(hub, team.id, 'stop_worker', {worker: 'api-1'});
  assert.equal(hub.sessions.has(w1.session_tab), false);
  assert.ok(events.some(e => e.type === 'team' && e.team.workers.some(w => w.id === 'api-1' && w.status === 'ended')));

  await hub.stopTeam(team.id);
  await assert.rejects(hub.teamRpc(team.id, 'tools/list', {}), /ended/);
  assert.equal((await post(server.env.OVERKILL_BRIDGE_URL, server.env.OVERKILL_BRIDGE_TOKEN, {jsonrpc: '2.0', id: 2, method: 'tools/list'})).status, 401);
});

test('full-access teams run workers with no approvals', async t => {
  const {hub, workspace} = setup(t);
  await hub.addAccount({name: 'cx', provider: 'codex'});
  await hub.addAccount({name: 'c1', provider: 'claude'});
  const {team, session} = await hub.startTeam({orchestrator: 'cx', workspace, approvals: 'full'});
  assert.equal(hub.session(session.id).settings.mode, 'full');
  const w = await call(hub, team.id, 'start_worker', {account: 'c1', task: 'say hello'});
  assert.equal(hub.session(w.session_tab).permissionMode, 'bypassPermissions');
  const r = await call(hub, team.id, 'wait_for_reports', {timeout_seconds: 10});
  assert.equal(r.reports[0].report, 'Hello');
  const cxw = await call(hub, team.id, 'start_worker', {account: 'cx', task: 'say hello', read_only: true});
  assert.equal(hub.session(cxw.session_tab).settings.mode, 'read-only');
});

// The real `overkill mcp-bridge` relay, when the backend binary has been built.
const built = path.join(__dirname, '..', '..', '.cache', 'desktop-resources', 'bin', process.platform === 'win32' ? 'overkill.exe' : 'overkill');
test('overkill mcp-bridge relays MCP lines to the team bridge', {skip: !fs.existsSync(built) && 'backend binary not built'}, async t => {
  const {hub, workspace} = setup(t);
  await hub.addAccount({name: 'cx', provider: 'codex'});
  await hub.addAccount({name: 'c1', provider: 'claude'});
  const {session} = await hub.startTeam({orchestrator: 'cx', workspace});
  const env = hub.session(session.id).mcpServers['overkill-team'].env;
  const child = spawn(built, ['mcp-bridge'], {env: {...process.env, ...env}, windowsHide: true});
  t.after(() => child.kill());
  let out = '';
  child.stdout.on('data', d => { out += d; });
  child.stdin.write(JSON.stringify({jsonrpc: '2.0', id: 1, method: 'initialize', params: {protocolVersion: '2025-06-18'}}) + '\n');
  child.stdin.write(JSON.stringify({jsonrpc: '2.0', method: 'notifications/initialized'}) + '\n');
  child.stdin.write(JSON.stringify({jsonrpc: '2.0', id: 2, method: 'tools/call', params: {name: 'list_team', arguments: {}}}) + '\n');
  const started = Date.now();
  while (out.trim().split('\n').length < 2 && Date.now() - started < 15000) await new Promise(r => setTimeout(r, 50));
  const lines = out.trim().split('\n').map(l => JSON.parse(l)).sort((a, b) => a.id - b.id);
  assert.equal(lines[0].result.serverInfo.name, 'overkill-team');
  assert.match(lines[1].result.content[0].text, /"c1"/);
});
