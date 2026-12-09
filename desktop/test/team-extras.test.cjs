'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {EventEmitter} = require('node:events');
const x = require('../src/team-extras.cjs');

const tmp = t => { const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-teamx-')); t.after(() => fs.rmSync(dir, {recursive: true, force: true})); return dir; };
const cobraUnknown = cmd => ({ok: false, code: 1, stdout: '', stderr: `Error: unknown command "${cmd}" for "overkill"\nRun 'overkill --help' for usage.\n`});
const cobraFlag = () => ({ok: false, code: 1, stdout: '', stderr: 'Error: unknown flag: --json\nUsage:\n  overkill routine list [flags]\n'});
// A fake CLI: a function from args to a result, recording every call.
function fakeRun(answer) { const calls = []; const run = async (args, options) => { calls.push({args, options}); return answer(args, options); }; run.calls = calls; return run; }
function extras(t, run, more = {}) {
  const dir = tmp(t);
  const chatHome = path.join(dir, 'chat'), teamHome = path.join(dir, 'team');
  return {dir, chatHome, teamHome, ...x.createTeamExtras({executable: process.execPath, workspace: () => more.workspace ?? dir, chatHome, teamHome, hub: more.hub || null, run, ...more})};
}

test('a command the bundled backend does not have yet fails with CLI_MISSING and a plain message', async t => {
  const run = fakeRun(args => cobraUnknown(args[0]));
  const {calls} = extras(t, run);
  await assert.rejects(calls.alerts(), error => error.code === 'CLI_MISSING' && /overkill alerts list` is not in this Overkill build yet/.test(error.message));
  await assert.rejects(calls.procedureAction({id: 'sop-1', action: 'pause'}), error => error.code === 'CLI_MISSING');
  await assert.rejects(calls.procedureAction({id: 'sop-1', action: 'explode'}), /Unknown action/);
});

test('other CLI failures show cobra’s error line, and a missing database points at Automation setup', async t => {
  const run = fakeRun(() => ({ok: false, code: 1, stdout: '', stderr: '12:00:01 WRN something noisy\nError: routine: DATABASE_URL must be set for Postgres backend\n'}));
  const {calls} = extras(t, run);
  await assert.rejects(calls.routines(), /Automation → Setup/);
  assert.equal(x.failure({stderr: 'Error: boom\nRun \'overkill --help\' for usage.', stdout: ''}), 'boom');
  assert.equal(x.failure({stderr: '10:00 WRN x\nplain failure', stdout: ''}), 'plain failure');
});

test('routines: JSON when the build has --json, the text listing otherwise', async t => {
  let json = true;
  const run = fakeRun(args => {
    if (args.includes('--json') && !json) return cobraFlag();
    if (args.join(' ') === 'routine list --json') return {ok: true, stdout: JSON.stringify([{id: 'r1', name: 'Notify', trigger: 'recovery', action: 'echo hi', cooldown: 300000000000, enabled: false, fire_count: 2, last_fired: '0001-01-01T00:00:00Z'}]), stderr: ''};
    if (args.join(' ') === 'routine list') return {ok: true, stdout: '  r2  [enabled]  tool_call_blocked → echo blocked\n    Security\n    cooldown=1m0s  fires=3  last=2026-11-20T10:00:00Z\n', stderr: ''};
    return {ok: true, stdout: '✓ done\n', stderr: ''};
  });
  const {calls} = extras(t, run);
  assert.deepEqual(await calls.routines(), [{id: 'r1', name: 'Notify', trigger: 'recovery', action: 'echo hi', cooldown: '5m', enabled: false, fireCount: 2, lastFired: ''}]);
  json = false;
  assert.deepEqual(await calls.routines(), [{id: 'r2', enabled: true, trigger: 'tool_call_blocked', action: 'echo blocked', name: 'Security', cooldown: '1m0s', fireCount: 3, lastFired: '2026-11-20T10:00:00Z'}]);
  const added = await calls.routineAdd({trigger: 'recovery', action: 'notify-send "back up"', cooldown: '10m', name: 'Back'});
  assert.equal(added.restartDaemon, true);
  const addCalls = run.calls.filter(c => c.args[1] === 'add');
  assert.deepEqual(addCalls.at(-1).args, ['routine', 'add', 'recovery', 'notify-send "back up"', '--cooldown', '10m', '--name', 'Back'], 'falls back to the plain command without --json');
  await calls.routineToggle({id: 'r2', enabled: false});
  assert.deepEqual(run.calls.at(-1).args, ['routine', 'disable', 'r2']);
  await calls.routineRemove('r2');
  assert.deepEqual(run.calls.at(-1).args, ['routine', 'remove', 'r2']);
  await assert.rejects(calls.routineAdd({trigger: 'x', action: '--evil'}), /cannot start with a dash/);
  await assert.rejects(calls.routineAdd({trigger: 'x', action: 'y', cooldown: 'soon'}), /30s, 10m or 1h/);
  await assert.rejects(calls.routineRemove('bad id'), /Invalid routine/);
});

test('procedures: create passes name, mode, steps; list falls back to the automation_list tool', async t => {
  const run = fakeRun(args => {
    if (args[1] === 'list') return cobraUnknown('procedure');
    if (args[1] === 'create') return {ok: true, stdout: JSON.stringify({id: 'sop-9', name: 'Release', mode: 1, status: 'active', steps: [{name: 'Build'}, {name: 'Ship', requires_approval: true, status: 'pending'}]}), stderr: ''};
    return {ok: true, stdout: JSON.stringify({id: args[2], name: 'Release', status: args[1] === 'pause' ? 'paused' : 'running', steps: []}), stderr: ''};
  });
  const tools = async name => (name === 'automation_list' ? {sops: [{id: 'a', name: 'Nightly', status: 'paused', mode: 0, steps: [{name: 's'}]}]} : null);
  const {calls} = extras(t, run, {tools});
  const listed = await calls.procedures();
  assert.equal(listed.source, 'tool');
  assert.match(listed.note, /not in this Overkill build yet/);
  assert.deepEqual(listed.items.map(p => [p.id, p.status, p.mode, p.stepCount]), [['a', 'paused', 'auto', 1]]);
  const made = await calls.procedureCreate({name: 'Release', description: 'Ship it', mode: 'supervised', steps: 'Build\n\nShip\n'});
  assert.deepEqual(run.calls.at(-1).args, ['procedure', 'create', '--name', 'Release', '--mode', 'supervised', '--description', 'Ship it', '--step', 'Build', '--step', 'Ship', '--json']);
  assert.equal(made.mode, 'supervised');
  assert.equal(made.waiting, true, 'a pending approval step means it waits for you');
  assert.equal((await calls.procedureAction({id: 'sop-9', action: 'pause'})).status, 'paused');
  await assert.rejects(calls.procedureCreate({name: 'x', steps: ''}), /at least one step/);
  await assert.rejects(calls.procedureCreate({name: 'x', steps: 'a', mode: 'yolo'}), /Unknown mode/);
});

test('alerts: newest first, ack by id', async t => {
  const run = fakeRun(args => (args[1] === 'list'
    ? {ok: true, stdout: 'log line\n' + JSON.stringify([{id: 'a1', type: 'pattern_detected', message: 'Loops', timestamp: '2026-11-25T10:00:00Z'}, {id: 'a2', type: 'task_completed', message: 'Done', timestamp: '2026-11-26T10:00:00Z', acknowledged: true}]), stderr: ''}
    : {ok: true, stdout: '{"acknowledged":true}', stderr: ''}));
  const {calls, chatHome} = extras(t, run);
  const list = await calls.alerts();
  // Both homes are read; alert ids are UUIDs, so the chat home's copies of
  // the same ids (this fake answers both homes alike) are listed once.
  assert.deepEqual(list.map(a => `${a.home}:${a.id}`), ['team:a2', 'team:a1']);
  assert.equal(list[1].type, 'pattern_detected');
  assert.deepEqual(run.calls.slice(0, 2).map(c => c.options.env), [undefined, {OVERKILL_HOME: chatHome}]);
  await calls.alertAck('a1');
  assert.deepEqual(run.calls.at(-1).args, ['alerts', 'ack', 'a1', '--json']);
  assert.equal(run.calls.at(-1).options.env, undefined);
  await calls.alertAck({id: 'a1', home: 'chat'});
  assert.deepEqual(run.calls.at(-1).options.env, {OVERKILL_HOME: chatHome});
  await calls.alerts({all: true});
  assert.deepEqual(run.calls.at(-1).args, ['alerts', 'list', '--all', '--json']);
});

test('alerts: a failing chat-home listing does not hide the CLI home alerts', async t => {
  const run = fakeRun((args, options) => (options.env?.OVERKILL_HOME
    ? {ok: false, code: 1, stdout: '', stderr: 'Error: alerts: read failed\n'}
    : {ok: true, stdout: JSON.stringify([{id: 'a1', type: 'intent_drift', message: 'drift', timestamp: '2026-11-25T10:00:00Z'}]), stderr: ''}));
  const {calls} = extras(t, run);
  assert.deepEqual((await calls.alerts()).map(a => [a.home, a.id]), [['team', 'a1']]);
});

test('driftCheck: runs overkill drift check on the workspace and keeps only plain fields', async t => {
  const report = {alerted: 1, report: {workspace: 'W', files: 12, deps: 3, git: true, baseline_at: '2026-11-28T00:00:00Z', note: '',
    sources: [{name: 'AGENTS.md', path: 'W/AGENTS.md'}],
    commitments: [{kind: 'forbid', source: 'AGENTS.md', line: 3, text: 'No SQLite.', terms: ['sqlite']}],
    divergences: [{rule: 'forbidden_present', term: 'sqlite', new: true, message: 'AGENTS.md:3 says "No SQLite." …', evidence: [{kind: 'dependency', path: 'go.mod', line: 7, detail: 'dependency modernc.org/sqlite (go.mod:7)', extra: {nested: true}}]}]}};
  const run = fakeRun(() => ({ok: true, stdout: ['WRN noise', JSON.stringify(report)].join('\n'), stderr: ''}));
  const {calls, dir, chatHome} = extras(t, run);
  const got = await calls.driftCheck();
  assert.deepEqual(run.calls.at(-1).args, ['drift', 'check', '--workspace', dir, '--alert', '--json']);
  // The chat backend's home: its standing orders, baseline and alerts.
  assert.deepEqual(run.calls.at(-1).options.env, {OVERKILL_HOME: chatHome});
  assert.equal(got.alerted, 1); assert.equal(got.files, 12); assert.equal(got.git, true);
  assert.deepEqual(got.commitments[0].terms, ['sqlite']);
  assert.deepEqual(got.divergences[0].evidence, [{kind: 'dependency', path: 'go.mod', line: 7, detail: 'dependency modernc.org/sqlite (go.mod:7)'}]);
  assert.equal(got.divergences[0].fresh, true);
  await calls.driftCheck({rebaseline: true});
  assert.deepEqual(run.calls.at(-1).args.slice(-1), ['--rebaseline']);
  const none = extras(t, run, {workspace: ''});
  await assert.rejects(none.calls.driftCheck(), /Choose a workspace folder first/);
  const old = extras(t, fakeRun(args => cobraUnknown(args[0])));
  await assert.rejects(old.calls.driftCheck(), error => error.code === 'CLI_MISSING');
});

test('worktrees: sub-agent trees from the CLI (text fallback) plus desktop session worktrees and leftovers', async t => {
  const run = fakeRun(args => {
    if (args.includes('--json')) return cobraFlag();
    if (args[1] === 'list') return {ok: true, stdout: '  task-1  2026-11-25T10:00:00Z\n    path:   /repo/.overkill/worktrees/task-1\n    branch: overkill/task-1\n  task-2  (reclaimed)\n    path:   /repo/.overkill/worktrees/task-2\n    branch: overkill/task-2\n', stderr: ''};
    return {ok: true, stdout: '✓ released task-1\n', stderr: ''};
  });
  const dir = tmp(t), root = path.join(dir, 'wts');
  fs.mkdirSync(path.join(root, 'live-one'), {recursive: true}); fs.mkdirSync(path.join(root, 'orphan'), {recursive: true});
  const hub = {worktrees: {root}, sessions: new Map([['s1', {id: 's1', status: 'idle', account: {name: 'claude1'}, worktree: {branch: 'overkill/a', path: path.join(root, 'live-one')}}], ['s2', {id: 's2', status: 'closed', account: {name: 'c2'}, worktree: {branch: 'b', path: path.join(root, 'orphan')}}]])};
  const {calls} = extras(t, run, {hub});
  const r = await calls.worktrees();
  assert.deepEqual(r.agents, [{taskId: 'task-1', created: '2026-11-25T10:00:00Z', path: '/repo/.overkill/worktrees/task-1', branch: 'overkill/task-1'}, {taskId: 'task-2', created: '', path: '/repo/.overkill/worktrees/task-2', branch: 'overkill/task-2'}]);
  assert.deepEqual(r.desktop.map(w => [w.session, w.account, w.branch]), [['s1', 'claude1', 'overkill/a']]);
  assert.deepEqual(r.leftover.map(w => w.name), ['orphan']);
  assert.match((await calls.worktreePrune({force: true})).text, /released task-1/);
  assert.deepEqual(run.calls.at(-1).args, ['worktree', 'prune', '--force']);
  assert.deepEqual(x.normalizeWorktree({TaskID: 't', Path: '/p', Branch: 'b', CreatedAt: '0001-01-01T00:00:00Z'}), {taskId: 't', path: '/p', branch: 'b', created: ''});
  const noWs = x.createTeamExtras({executable: process.execPath, workspace: () => '', chatHome: dir, teamHome: dir, hub, run});
  assert.match((await noWs.calls.worktrees()).agentsError, /Choose a workspace/);
  await assert.rejects(calls.openFolder(os.homedir()), /not one the app manages/);
});

test('feature flags and soul.md follow the chosen home; the chat backend home is separate', async t => {
  const {calls, chatHome, teamHome} = extras(t, fakeRun(() => ({ok: true, stdout: '', stderr: ''})));
  assert.deepEqual(calls.homes(), {chat: chatHome, team: teamHome});
  const flags = await calls.setFeature({home: 'chat', name: 'speculation', on: true});
  assert.equal(flags.find(f => f.name === 'speculation').on, true);
  assert.equal(fs.readFileSync(path.join(chatHome, 'features.toml'), 'utf8'), '[speculation]\ndefault = true\n');
  assert.equal((await calls.features({home: 'team'})).find(f => f.name === 'speculation').on, false, 'the other home is untouched');
  await calls.setFeature({home: 'chat', name: 'speculation', on: false});
  assert.match(fs.readFileSync(path.join(chatHome, 'features.toml'), 'utf8'), /default = false/);
  await assert.rejects(calls.setFeature({home: 'chat', name: 'Bad Name', on: true}), /Invalid feature/);
  await calls.soulWrite({home: 'team', text: 'I am careful.'});
  assert.equal((await calls.soulRead({home: 'team'})).text, 'I am careful.');
  assert.equal((await calls.soulRead({home: 'chat'})).text, '');
  await assert.rejects(calls.soulWrite({home: 'chat', text: 'x'.repeat(70000)}), /under 64 KB/);
});

test('config show/set run the CLI with OVERKILL_HOME set to the chosen home', async t => {
  const run = fakeRun(() => ({ok: true, stdout: 'ok\n', stderr: ''}));
  const {calls, chatHome, teamHome} = extras(t, run);
  await calls.configShow({home: 'chat'});
  assert.equal(run.calls.at(-1).options.env.OVERKILL_HOME, chatHome);
  await calls.configSet({home: 'team', key: 'cost.daily_limit_usd', value: '5'});
  assert.deepEqual(run.calls.at(-1).args, ['config', 'set', 'cost.daily_limit_usd', '5']);
  assert.equal(run.calls.at(-1).options.env.OVERKILL_HOME, teamHome);
  await assert.rejects(calls.configSet({home: 'team', key: '../x', value: '1'}), /Invalid setting/);
});

test('auto-memory reads facts.json from <home>/memory/<workspace hash>', async t => {
  const {calls, chatHome, teamHome, dir} = extras(t, fakeRun(() => ({ok: true, stdout: '', stderr: ''})));
  const hash = x.memoryHash(path.resolve(dir));
  assert.match(hash, /^[0-9a-f]{32}$/);
  fs.mkdirSync(path.join(chatHome, 'memory', hash), {recursive: true});
  fs.writeFileSync(path.join(chatHome, 'memory', hash, 'facts.json'), JSON.stringify([{content: 'Uses pnpm', category: 'project', saved_at: 1700000000}, {nope: true}]));
  const r = await calls.autoMemory();
  assert.equal(r.chat.exists, true);
  assert.deepEqual(r.chat.facts, [{content: 'Uses pnpm', category: 'project', savedAt: 1700000000}]);
  assert.equal(r.team.exists, false);
  assert.equal(r.team.dir, path.join(teamHome, 'memory', hash));
  if (process.platform === 'win32') assert.ok(x.workspaceVariants('c:\\Repo').includes('C:\\Repo'));
});

test('ACP token is copied, never returned; share returns the link; doctor restore needs a file', async t => {
  const copied = [];
  const run = fakeRun(args => {
    if (args[0] === 'acp') return {ok: true, stdout: 'tok-secret-123\n', stderr: ''};
    if (args[0] === 'share') return {ok: true, stdout: 'uploaded\nhttps://paste.example/abc\n', stderr: ''};
    return {ok: true, stdout: 'restored\n', stderr: ''};
  });
  const {calls} = extras(t, run, {copy: text => copied.push(text), pickFile: async () => ''});
  assert.deepEqual(await calls.acpToken(), {copied: true, length: 14});
  assert.deepEqual(copied, ['tok-secret-123']);
  assert.deepEqual(await calls.share('sess-1'), {url: 'https://paste.example/abc'});
  await assert.rejects(calls.share('bad id!'), /Invalid session ID/);
  assert.deepEqual(await calls.doctorRestore(), {restored: false});
});

test('the ACP server process starts once, reports its address and stops', async t => {
  const children = [];
  const spawnImpl = (exe, args) => { const c = new EventEmitter(); c.stdout = new EventEmitter(); c.stderr = new EventEmitter(); c.pid = 0; c.kill = () => c.emit('close', 0); c.args = args; children.push(c); return c; };
  const acp = new x.AcpServer({executable: process.execPath, spawnImpl});
  acp.start(); acp.start();
  assert.equal(children.length, 1);
  assert.deepEqual(children[0].args, ['acp', 'serve']);
  children[0].stdout.emit('data', 'ACP server listening on 127.0.0.1:7777\n');
  assert.deepEqual({running: acp.status().running, addr: acp.status().addr}, {running: true, addr: '127.0.0.1:7777'});
  if (process.platform !== 'win32') { acp.stop(); assert.equal(acp.status().running, false); }
});

test('security scan results are remembered for the dialog', async t => {
  const hub = {lastSecurityScan: {findings: [{tool: 'gitleaks'}], tools: []}};
  const {calls} = extras(t, fakeRun(() => ({ok: true, stdout: '', stderr: ''})), {hub});
  assert.equal(calls.securityLast().findings.length, 1);
});

// The chat backend's safety walls (loop detector, deploy-hours wall) write
// to the chat home: those alerts are listed too and acknowledged there.
test('alerts: the chat home is listed with the CLI home and acknowledged in its own home', async t => {
  const run = fakeRun((args, options) => {
    if (args[1] !== 'list') return {ok: true, stdout: '{"acknowledged":true}', stderr: ''};
    const chat = Boolean(options?.env?.OVERKILL_HOME);
    return {ok: true, stdout: JSON.stringify(chat
      ? [{id: 'c1', type: 'loop_detected', message: 'Loop detector: same failure 3 times', timestamp: '2026-11-27T10:00:00Z'}, {id: 'a1', type: 'pattern_detected', message: 'dup', timestamp: '2026-11-25T10:00:00Z'}]
      : [{id: 'a1', type: 'pattern_detected', message: 'Loops', timestamp: '2026-11-25T10:00:00Z'}]), stderr: ''};
  });
  const {calls, chatHome} = extras(t, run);
  const list = await calls.alerts();
  assert.deepEqual(list.map(a => [a.id, a.type, a.home]), [['c1', 'loop_detected', 'chat'], ['a1', 'pattern_detected', 'team']]);
  await calls.alertAck({id: 'c1', home: 'chat'});
  assert.deepEqual(run.calls.at(-1).args, ['alerts', 'ack', 'c1', '--json']);
  assert.equal(run.calls.at(-1).options.env.OVERKILL_HOME, chatHome);
  await calls.alertAck({id: 'a1', home: ''});
  assert.equal(run.calls.at(-1).options.env, undefined);
});
