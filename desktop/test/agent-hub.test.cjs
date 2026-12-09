'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {codexMcpArgs, AgentHub, AccountStore, accountEnv, safeSignInURL} = require('../src/agent-hub.cjs');
const {Worktrees, git} = require('../src/worktrees.cjs');

const fixtures = path.join(__dirname, 'fixtures');
const binaries = provider => ({command: process.execPath, prefix: [path.join(fixtures, provider === 'claude' ? 'fake-claude.cjs' : 'fake-codex.cjs')]});
function setup(t, options = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-hub-'));
  const workspace = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-ws-'));
  const opened = [];
  const hub = new AgentHub({store: new AccountStore(root), binaries, openExternal: url => { opened.push(url); }, overkillExecutable: process.execPath, ...options});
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

test('an abandoned sign-in times out and frees the account', async t => {
  const {hub, waitFor} = setup(t, {loginTimeoutMs: 300});
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.login({name: 'lead'});
  await waitFor(e => e.type === 'login' && e.state === 'url', 'login url');
  const failed = await waitFor(e => e.type === 'login' && e.state === 'failed', 'timeout');
  assert.match(failed.message, /timed out/);
  await hub.login({name: 'lead'}); // a fresh sign-in can start again
  await waitFor(e => e.type === 'login' && e.state === 'url' && e !== failed, 'second url');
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
  const dir = path.join(hub.store.root, 'mcp');
  const mcp = JSON.parse(fs.readFileSync(path.join(dir, fs.readdirSync(dir).find(f => f.startsWith('lead-'))), 'utf8'));
  assert.deepEqual(mcp.mcpServers['overkill-accounts'].args, ['claude', 'mcp']);
  assert.deepEqual(mcp.mcpServers['overkill-tools'].args, ['tools-mcp', '--workspace', workspace, '--session', 'lead']);
});

test('every session gets the Overkill tools server unless it is switched off', async t => {
  const {hub, workspace} = setup(t);
  const helper = {name: 'h', provider: 'claude'};
  assert.deepEqual(hub.toolsServer(helper, workspace).args, ['tools-mcp', '--workspace', workspace, '--session', 'h']);
  const args = codexMcpArgs({overkill_tools: hub.toolsServer(helper, workspace)});
  assert.equal(args[0], '-c');
  assert.equal(args[1], `mcp_servers.overkill_tools.command=${JSON.stringify(process.execPath)}`);
  assert.equal(args[3], `mcp_servers.overkill_tools.args=${JSON.stringify(['tools-mcp', '--workspace', workspace, '--session', 'h'])}`);
  assert.deepEqual(codexMcpArgs({'a-b': {command: 'x', env: {K: 1}}}), ['-c', 'mcp_servers.a_b.command="x"', '-c', 'mcp_servers.a_b.args=[]', '-c', 'mcp_servers.a_b.env.K="1"']);
  hub.setOverkillTools(false);
  assert.equal(hub.toolsServer(helper, workspace), null);
});

test('claude sessions switch model, effort and mode mid-session', async t => {
  const {hub, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const info = await hub.startSession({name: 'lead', workspace});
  const opts = await waitFor(sessionEvent('options', e => e.choices.models.length > 0), 'claude options');
  assert.deepEqual(opts.event.choices.models.map(m => m.value), ['default', 'sonnet']);
  assert.deepEqual(opts.event.choices.commands.map(c => c.name), ['compact', 'review']);
  assert.throws(() => hub.configure({session: info.id, model: 'gpt-9'}), /not available/);
  assert.throws(() => hub.configure({session: info.id, effort: 'max'}), /effort/);
  const result = hub.configure({session: info.id, model: 'sonnet', effort: 'high', mode: 'plan'});
  assert.deepEqual(result.settings, {model: 'sonnet', effort: 'high', mode: 'plan'});
  await hub.send({session: info.id, text: 'what settings did you get'});
  const end = await waitFor(sessionEvent('turn_end'), 'settings turn');
  assert.deepEqual(JSON.parse(end.event.text), [{subtype: 'set_model', model: 'sonnet'}, {subtype: 'set_permission_mode', mode: 'plan'}, {subtype: 'apply_flag_settings', settings: {effortLevel: 'high'}}]);
  hub.configure({session: info.id, mode: 'auto'});
  await waitFor(sessionEvent('error', e => /did not accept that setting: auto mode unavailable/.test(e.message)), 'rejected setting is reported');
  // A refused change puts the menu back; full access can be switched on mid-session.
  await waitFor(sessionEvent('options', e => e.settings.mode === 'plan'), 'refused mode rolled back');
  assert.equal(hub.session(info.id).settings.mode, 'plan');
  hub.configure({session: info.id, mode: 'bypassPermissions'});
  await hub.send({session: info.id, text: 'what settings did you get now'});
  const later = await waitFor(sessionEvent('turn_end', e => /bypassPermissions/.test(e.text || '')), 'full access accepted');
  assert.ok(JSON.parse(later.event.text).some(r => r.mode === 'bypassPermissions'));
  assert.equal(hub.session(info.id).settings.mode, 'bypassPermissions');
});

test('a machine policy that locks the mode keeps full access out of reach', async t => {
  const {Policy, validate} = require('../src/policy.cjs');
  const {hub, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude'});
  hub.setMachinePolicy(new Policy({file: 'policy.json', present: true, ...validate({lockedSettings: {permissionMode: 'acceptEdits'}})}));
  const info = await hub.startSession({name: 'lead', workspace});
  assert.equal(hub.session(info.id).allowBypass, false);
  await waitFor(sessionEvent('options', e => e.choices.models.length > 0), 'options');
  assert.throws(() => hub.configure({session: info.id, mode: 'bypassPermissions'}), /policy/);
});

test('codex sessions list models and send model, effort and access with each turn', async t => {
  const {hub, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  await hub.addAccount({name: 'rv', provider: 'codex', role: 'reviewer'});
  const info = await hub.startSession({name: 'op', workspace});
  const options = hub.sessionOptions(info.id);
  assert.deepEqual(options.choices.models.map(m => m.value), ['fake-gpt', 'fake-mini'], 'hidden models stay hidden');
  assert.deepEqual(options.settings, {model: 'fake-gpt', effort: 'medium', mode: 'auto'});
  const changed = hub.configure({session: info.id, model: 'fake-mini'});
  assert.equal(changed.settings.effort, 'low', 'effort falls back to what the new model supports');
  hub.configure({session: info.id, mode: 'full'});
  await hub.send({session: info.id, text: 'show settings'});
  const end = await waitFor(sessionEvent('turn_end'), 'codex settings turn');
  assert.deepEqual(JSON.parse(end.event.text), {model: 'fake-mini', effort: 'low', approvalPolicy: 'never', sandbox: 'dangerFullAccess'});
  const reviewer = await hub.startSession({name: 'rv', workspace});
  assert.equal(hub.sessionOptions(reviewer.id).lockedMode, true);
  assert.throws(() => hub.configure({session: reviewer.id, mode: 'full'}), /read-only/);
});

test('a session can work in its own git worktree, merge back and be removed', async t => {
  const wtRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-hub-wt-'));
  t.after(() => fs.rmSync(wtRoot, {recursive: true, force: true, maxRetries: 10, retryDelay: 100}));
  const {hub, workspace} = setup(t, {worktrees: new Worktrees({root: wtRoot})});
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'rev', provider: 'codex', role: 'reviewer'});
  await assert.rejects(hub.startSession({name: 'lead', workspace, worktree: true}), /not a Git repository/);
  await git(workspace, ['init', '-q', '-b', 'main']);
  await git(workspace, ['config', 'core.autocrlf', 'false']);
  fs.writeFileSync(path.join(workspace, 'a.txt'), 'one\n');
  await git(workspace, ['add', '-A']);
  await git(workspace, ['-c', 'user.name=t', '-c', 'user.email=t@t', 'commit', '-qm', 'init']);
  await assert.rejects(hub.startSession({name: 'rev', workspace, worktree: true}), /Reviewers/);
  const info = await hub.startSession({name: 'lead', workspace, worktree: true});
  assert.match(info.worktree.branch, /^overkill\/lead-/);
  assert.equal(info.workspace, info.worktree.path);
  assert.notEqual(info.workspace, workspace);
  fs.writeFileSync(path.join(info.workspace, 'b.txt'), 'two\n');
  const st = await hub.worktreeStatus(info.id);
  assert.deepEqual([st.dirty, st.ahead, st.target], [1, 0, 'main']);
  const fork = await hub.forkSession({session: info.id}).catch(() => null);
  if (fork) { assert.equal(fork.worktree.path, info.worktree.path, 'a fork stays in the same worktree'); await hub.closeSession(fork.id); }
  await git(workspace, ['config', 'user.name', 't']); await git(workspace, ['config', 'user.email', 't@t']);
  assert.deepEqual(await hub.mergeWorktree(info.id), {merged: true, into: 'main', commits: 1});
  assert.equal(fs.readFileSync(path.join(workspace, 'b.txt'), 'utf8'), 'two\n');
  const removed = await hub.removeWorktree({session: info.id});
  assert.equal(removed.removed, true);
  assert.equal(fs.existsSync(info.worktree.path), false);
  assert.equal(hub.listSessions().some(s => s.id === info.id), false);
  await assert.rejects(hub.worktreeStatus(info.id));
});

test('MCP servers loaded by both CLIs are reported with their status', async t => {
  const {hub, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  await hub.addAccount({name: 'helper', provider: 'claude', role: 'sub'});
  const claude = await hub.startSession({name: 'lead', workspace});
  const fromClaude = await waitFor(sessionEvent('mcp', e => e.session === claude.id), 'claude mcp');
  assert.deepEqual(fromClaude.event.servers.map(s => [s.name, s.status]), [['overkill-accounts', 'connected'], ['broken-server', 'failed']]);
  assert.equal(hub.sessionOptions(claude.id).mcp.length, 2);
  const codex = await hub.startSession({name: 'op', workspace});
  const fromCodex = await waitFor(sessionEvent('mcp', e => e.session === codex.id), 'codex mcp');
  assert.deepEqual(fromCodex.event.servers, [{name: 'docs', status: 'ready', auth: 'oAuth', tools: 2}]);
});

test('messages sent mid-answer queue (Claude Code) or steer (Codex), and usage limits are reported', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  const claude = await hub.startSession({name: 'lead', workspace});
  assert.deepEqual(await hub.send({session: claude.id, text: 'slow one'}), {sent: true});
  assert.deepEqual(await hub.send({session: claude.id, text: 'slow two', mode: 'steer'}), {queued: true}, 'claude cannot steer, so it queues');
  assert.deepEqual(await hub.send({session: claude.id, text: 'slow three'}), {queued: true});
  const queued = events.filter(sessionEvent('queue', e => e.session === claude.id)).pop().event.items;
  assert.deepEqual(queued.map(q => q.text), ['slow two', 'slow three']);
  assert.equal(hub.sessionOptions(claude.id).queue.length, 2);
  assert.deepEqual(await hub.unqueue({session: claude.id, id: queued[0].id, steer: true}), {steered: false}, 'claude keeps it queued');
  await hub.unqueue({session: claude.id, id: queued[1].id});
  await assert.rejects(hub.unqueue({session: claude.id, id: queued[1].id}), /already went out/);
  await waitFor(sessionEvent('turn_end', e => e.session === claude.id && e.text === 'done: slow two'), 'queued message ran after the first');
  await new Promise(r => setTimeout(r, 400));
  const sent = events.filter(sessionEvent('message', e => e.session === claude.id)).map(e => e.event.text);
  assert.deepEqual(sent, ['slow one', 'slow two'], 'the removed message never went out');
  const usage = events.filter(sessionEvent('usage', e => e.session === claude.id)).pop().event;
  assert.deepEqual(usage.windows.map(w => [w.label, w.usedPercent]), [['5-hour', 12], ['Weekly', 69]]);
  assert.equal(hub.sessionOptions(claude.id).usage.windows.length, 2);

  const codex = await hub.startSession({name: 'op', workspace});
  const limits = await waitFor(sessionEvent('usage', e => e.session === codex.id), 'codex limits');
  assert.deepEqual(limits.event.windows.map(w => [w.label, w.usedPercent]), [['5-hour', 40], ['Weekly', 85]]);
  await hub.send({session: codex.id, text: 'slow work'});
  await waitFor(() => hub.listSessions().find(s => s.id === codex.id).status === 'running', 'codex running');
  await new Promise(r => setTimeout(r, 30));
  assert.deepEqual(await hub.send({session: codex.id, text: 'also add tests', mode: 'steer'}), {steered: true});
  assert.ok(events.some(sessionEvent('message', e => e.session === codex.id && e.steered && e.text === 'also add tests')));
  assert.deepEqual(await hub.send({session: codex.id, text: 'then document it'}), {queued: true});
  const item = events.filter(sessionEvent('queue', e => e.session === codex.id)).pop().event.items[0];
  assert.deepEqual(await hub.unqueue({session: codex.id, id: item.id, steer: true}), {steered: true}, 'a queued codex message can be steered in');
  const end = await waitFor(sessionEvent('turn_end', e => e.session === codex.id), 'codex steered turn');
  assert.match(end.event.text, /slow done with also add tests, then document it/);
  assert.equal(hub.sessionOptions(codex.id).queue.length, 0);
});

test('context in use is reported and both CLIs can compact', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  const claude = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: claude.id, text: 'context please'});
  const ctx = await waitFor(sessionEvent('context', e => e.session === claude.id), 'claude context');
  assert.deepEqual([ctx.event.used, ctx.event.window], [50500, 200000], 'the last call, not the summed result usage');
  assert.deepEqual(await hub.compact(claude.id), {compacting: true});
  await waitFor(sessionEvent('message', e => e.session === claude.id && e.text === '/compact'), 'claude gets /compact');
  await waitFor(sessionEvent('turn_end', e => e.session === claude.id && e.text === 'Compacted'), 'claude compacted');
  assert.ok(events.some(sessionEvent('info', e => e.session === claude.id && /Context compacted/.test(e.text))));
  assert.equal(hub.sessionOptions(claude.id).context.used, 0, 'context is unknown until the next turn');
  const codex = await hub.startSession({name: 'op', workspace});
  await hub.compact(codex.id);
  await waitFor(sessionEvent('info', e => e.session === codex.id && /Context compacted/.test(e.text)), 'codex compacted');
  const cctx = await waitFor(sessionEvent('context', e => e.session === codex.id), 'codex context');
  assert.deepEqual([cctx.event.used, cctx.event.window], [3200, 272000]);
  await waitFor(() => hub.listSessions().find(s => s.id === codex.id).status === 'idle', 'codex idle after compact');
  assert.equal(hub.sessionOptions(codex.id).context.used, 3200);
  assert.ok(events.some(sessionEvent('turn_end', e => e.session === codex.id)));
});

test('each turn reports its file changes with a diff, and undo restores them', async t => {
  const snapRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-snap-'));
  t.after(() => fs.rmSync(snapRoot, {recursive: true, force: true, maxRetries: 10, retryDelay: 100}));
  const {Snapshots} = require('../src/snapshots.cjs');
  const {hub, workspace, waitFor} = setup(t, {snapshots: new Snapshots({root: snapRoot})});
  fs.writeFileSync(path.join(workspace, 'a.txt'), 'one\n');
  fs.writeFileSync(path.join(workspace, 'gone.txt'), 'bye\n');
  fs.writeFileSync(path.join(workspace, '.gitignore'), 'ignored.log\n');
  fs.mkdirSync(path.join(workspace, 'node_modules')); fs.writeFileSync(path.join(workspace, 'node_modules', 'x.js'), '1');
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const s = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: s.id, text: 'hello'});
  await waitFor(sessionEvent('turn_end', e => e.session === s.id), 'quiet turn');
  await hub.send({session: s.id, text: 'edit files please'});
  const changes = await waitFor(sessionEvent('changes', e => e.session === s.id), 'changes event');
  assert.equal(changes.event.count, 3, 'only the editing turn reports changes; ignored and generated files are left out');
  assert.deepEqual(changes.event.files.map(f => [f.path, f.status, f.added, f.removed]).sort(), [['a.txt', 'modified', 1, 0], ['gone.txt', 'deleted', 0, 1], ['new.txt', 'added', 1, 0]]);
  const diff = await hub.changeDiff({id: changes.event.changeId, path: 'a.txt'});
  assert.match(diff.text, /^\+two$/m);
  assert.doesNotMatch(diff.text, /new\.txt/);
  assert.ok(!fs.existsSync(path.join(workspace, '.git')), 'the workspace gets no .git of its own');
  // Before and after text of one file, for the editor's diff view.
  const f = await hub.changeFile({id: changes.event.changeId, path: 'a.txt'});
  assert.deepEqual([f.before, f.after.startsWith('one\n'), path.basename(f.path)], ['one\n', true, 'a.txt']);
  assert.match(f.after, /two/);
  assert.equal((await hub.changeFile({id: changes.event.changeId, path: 'new.txt'})).before, '', 'a new file had no text before');
  await assert.rejects(hub.changeFile({id: changes.event.changeId, path: '../outside.txt'}), /Invalid file/);
  // One file alone first.
  const one = await hub.undoChanges({id: changes.event.changeId, path: 'gone.txt'});
  assert.deepEqual(one, {undone: true, restored: 1, path: 'gone.txt', all: false});
  assert.equal(fs.readFileSync(path.join(workspace, 'gone.txt'), 'utf8'), 'bye\n');
  assert.ok(fs.existsSync(path.join(workspace, 'new.txt')), 'other files untouched');
  await assert.rejects(hub.undoChanges({id: changes.event.changeId, path: 'gone.txt'}), /already undone/);
  await assert.rejects(hub.undoChanges({id: changes.event.changeId, path: 'other.txt'}), /not part of/);
  // Edited again since the turn: undo asks first.
  fs.writeFileSync(path.join(workspace, 'a.txt'), 'one\ntwo\nmine\n');
  const blocked = await hub.undoChanges({id: changes.event.changeId});
  assert.deepEqual(blocked, {undone: false, conflicts: ['a.txt']});
  assert.equal(fs.readFileSync(path.join(workspace, 'a.txt'), 'utf8'), 'one\ntwo\nmine\n', 'nothing touched without force');
  const done = await hub.undoChanges({id: changes.event.changeId, force: true});
  assert.deepEqual(done, {undone: true, restored: 2, path: null, all: true}, 'the file undone on its own is skipped');
  assert.equal(fs.readFileSync(path.join(workspace, 'a.txt'), 'utf8'), 'one\n');
  assert.equal(fs.readFileSync(path.join(workspace, 'gone.txt'), 'utf8'), 'bye\n');
  assert.ok(!fs.existsSync(path.join(workspace, 'new.txt')));
  assert.equal(fs.readFileSync(path.join(workspace, 'ignored.log'), 'utf8'), 'noise', 'ignored files are left alone');
  await assert.rejects(hub.undoChanges({id: changes.event.changeId}), /already undone/);
  await assert.rejects(hub.changeDiff({id: 'nope'}), /no longer available/);
});

test('history lists past Claude Code and Codex sessions, renames, archives and resumes them', async t => {
  const {hub, root, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  const lead = JSON.parse(fs.readFileSync(path.join(root, 'accounts.json'), 'utf8')).find(a => a.name === 'lead');
  const project = path.join(lead.config_dir, 'projects', workspace.replace(/[^a-zA-Z0-9]/g, '-'));
  fs.mkdirSync(project, {recursive: true});
  const id = '11111111-2222-3333-4444-555555555555';
  const line = obj => JSON.stringify(obj);
  fs.writeFileSync(path.join(project, `${id}.jsonl`), [
    line({type: 'user', isMeta: true, message: {role: 'user', content: '<command-name>/init</command-name>'}, timestamp: '2026-11-20T10:00:00Z'}),
    line({type: 'user', message: {role: 'user', content: 'Add dark mode to the settings page'}, timestamp: '2026-11-20T10:00:01Z'}),
    line({type: 'assistant', message: {content: [{type: 'thinking', thinking: 'hmm'}, {type: 'text', text: 'Added a **dark mode** toggle.'}]}}),
    line({type: 'user', message: {role: 'user', content: [{type: 'tool_result', tool_use_id: 'x', content: 'ok'}]}}),
    'not json',
  ].join('\n'));
  fs.writeFileSync(path.join(project, 'empty-session-0000.jsonl'), line({type: 'user', isMeta: true, message: {content: 'x'}}));
  const listed = await hub.history({workspace});
  assert.deepEqual(listed.errors, []);
  assert.deepEqual(listed.items.map(i => [i.account, i.id, i.title]).sort(), [
    ['lead', id, 'Add dark mode to the settings page'],
    ['op', 'thread-named-0002', 'Payments refactor'],
    ['op', 'thread-older-0001', 'Fix the login page'],
  ]);
  const found = await hub.searchHistory({workspace, query: 'TOGGLE'});
  assert.deepEqual(found.matches, [{account: 'lead', id, role: 'assistant', snippet: 'Added a **dark mode** toggle.'}]);
  assert.deepEqual((await hub.searchHistory({workspace, query: 'hmm'})).matches, [], 'thinking is not searched');
  assert.deepEqual((await hub.searchHistory({workspace, query: 'x'})).matches, [], 'too short');
  await hub.updateHistory({account: 'lead', id, name: 'Dark mode'});
  await hub.updateHistory({account: 'op', id: 'thread-older-0001', archived: true});
  const after = await hub.history({workspace});
  assert.equal(after.items.find(i => i.id === id).title, 'Dark mode');
  assert.ok(!after.items.some(i => i.id === 'thread-older-0001'), 'archived sessions leave the main list');
  assert.deepEqual((await hub.history({workspace, archived: true})).items.map(i => i.id), ['thread-older-0001']);
  await assert.rejects(hub.updateHistory({account: 'lead', id: '../../etc', name: 'x'}), /Unknown session/);
  await assert.rejects(hub.resumeSession({name: 'lead', id: '99999999-0000-0000-0000-000000000000', workspace}), /not in this workspace/);

  const resumed = await hub.resumeSession({name: 'lead', id, workspace});
  const history = await waitFor(sessionEvent('history', e => e.session === resumed.id), 'claude transcript');
  assert.deepEqual(history.event.entries, [{role: 'user', text: 'Add dark mode to the settings page'}, {role: 'assistant', text: 'Added a **dark mode** toggle.'}]);
  await waitFor(sessionEvent('info', e => e.session === resumed.id), 'claude connected');
  assert.ok(events.findIndex(sessionEvent('history', e => e.session === resumed.id)) < events.findIndex(sessionEvent('info', e => e.session === resumed.id)), 'transcript comes before the connected line');
  assert.equal(hub.listSessions().find(s => s.id === resumed.id).historyId, id, 'claude resumed the same conversation');
  assert.equal((await hub.history({workspace})).items.find(i => i.id === id).liveSession, resumed.id);
  assert.equal((await hub.resumeSession({name: 'lead', id, workspace})).id, resumed.id, 'resuming a live conversation reopens it');

  const codex = await hub.resumeSession({name: 'op', id: 'thread-named-0002', workspace});
  const codexHistory = await waitFor(sessionEvent('history', e => e.session === codex.id), 'codex transcript');
  assert.deepEqual(codexHistory.event.entries, [{role: 'user', text: 'Fix the login page'}, {role: 'assistant', text: 'Fixed **login**.'}]);
  assert.equal(codex.historyId, 'thread-named-0002');

  // Forking copies the conversation into a new session; the original stays.
  const forkedCodex = await hub.forkSession({session: codex.id});
  assert.equal(forkedCodex.historyId, 'fork-thread-named-0002');
  assert.ok(events.some(sessionEvent('history', e => e.session === forkedCodex.id && e.forked && e.entries.length === 2)));
  const forkedClaude = await hub.forkSession({session: resumed.id});
  const forkHistory = await waitFor(sessionEvent('history', e => e.session === forkedClaude.id), 'claude fork transcript');
  assert.equal(forkHistory.event.forked, true);
  assert.equal(forkHistory.event.entries.length, 2);
  await waitFor(() => hub.listSessions().find(s => s.id === forkedClaude.id)?.historyId === `fork-of-${id}`, 'claude fork has its own id');
  assert.equal(hub.listSessions().find(s => s.id === resumed.id).historyId, id, 'the original keeps its id');});

test('reasoning and plans from both CLIs arrive as reasoning and checklist events', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  const claude = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: claude.id, text: 'make a plan'});
  await waitFor(sessionEvent('turn_end', e => e.session === claude.id), 'claude plan turn');
  const mine = kind => events.filter(sessionEvent(kind, e => e.session === claude.id)).map(e => e.event);
  assert.deepEqual(mine('reasoning_delta').map(e => e.text), ['Weighing the steps.']);
  assert.deepEqual(mine('plan')[0].items, [{text: 'Read code', status: 'completed'}, {text: 'Fixing bug', status: 'in_progress'}, {text: 'Test', status: 'pending'}]);
  assert.equal(mine('tool').length, 0, 'the to-do tool is shown as a plan, not a tool call');
  const codex = await hub.startSession({name: 'op', workspace});
  await hub.send({session: codex.id, text: 'make a plan'});
  await waitFor(sessionEvent('turn_end', e => e.session === codex.id), 'codex plan turn');
  const plan = events.find(sessionEvent('plan', e => e.session === codex.id)).event;
  assert.equal(plan.explanation, 'Two steps');
  assert.deepEqual(plan.items, [{text: 'Inspect', status: 'completed'}, {text: 'Patch', status: 'in_progress'}]);
  assert.equal(events.find(sessionEvent('reasoning_delta', e => e.session === codex.id)).event.text, 'Thinking it over.');
});

test('images from the attachments folder reach both CLIs; other paths are refused', async t => {
  const attachmentsDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-att-'));
  t.after(() => fs.rmSync(attachmentsDir, {recursive: true, force: true}));
  const {hub, workspace, waitFor} = setup(t, {attachmentsDir});
  const png = Buffer.from('89504e470d0a1a0a0000000d49484452', 'hex');
  const shot = path.join(attachmentsDir, 'browser-1.png'); fs.writeFileSync(shot, png);
  const outside = path.join(workspace, 'secret.png'); fs.writeFileSync(outside, png);
  const notImage = path.join(attachmentsDir, 'notes.txt'); fs.writeFileSync(notImage, 'x');
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  const claude = await hub.startSession({name: 'lead', workspace});
  await assert.rejects(hub.send({session: claude.id, text: 'look', images: [outside]}), /captured or pasted in this app/);
  await assert.rejects(hub.send({session: claude.id, text: 'look', images: [notImage]}), /captured or pasted in this app/);
  await assert.rejects(hub.send({session: claude.id, text: 'look', images: [path.join(attachmentsDir, '..', path.basename(attachmentsDir), '..', 'x.png')]}), /missing/);
  await hub.send({session: claude.id, text: 'look', images: [shot]});
  const end = await waitFor(sessionEvent('turn_end', e => e.session === claude.id), 'claude image turn');
  assert.deepEqual(JSON.parse(end.event.text), [{type: 'text', text: 'look'}, {type: 'image', media_type: 'image/png', bytes: png.length}]);
  const codex = await hub.startSession({name: 'op', workspace});
  await hub.send({session: codex.id, text: 'look', images: [shot]});
  const done = await waitFor(sessionEvent('turn_end', e => e.session === codex.id), 'codex image turn');
  assert.deepEqual(JSON.parse(done.event.text), [{type: 'text', text: 'look'}, {type: 'localImage', path: fs.realpathSync(shot)}]);
  const plain = setup(t);
  await plain.hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const s = await plain.hub.startSession({name: 'lead', workspace: plain.workspace});
  await assert.rejects(plain.hub.send({session: s.id, text: 'look', images: [shot]}), /not available/);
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

test('one-shot answers come from a signed-in Claude Code account', async t => {
  const {hub, root} = setup(t);
  await assert.rejects(hub.oneShot({prompt: 'x'}), /signed-in Claude Code account/);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await assert.rejects(hub.oneShot({prompt: 'x'}), /signed-in/, 'signed-out accounts are skipped');
  const lead = JSON.parse(fs.readFileSync(path.join(root, 'accounts.json'), 'utf8')).find(a => a.name === 'lead');
  fs.mkdirSync(lead.config_dir, {recursive: true});
  fs.writeFileSync(path.join(lead.config_dir, 'signed-in'), '');
  const r = await hub.oneShot({prompt: 'Write a commit message', input: 'diff --git a/src/app.js b/src/app.js\n+++ b/src/app.js\n+x'});
  assert.deepEqual(r, {text: 'Update src/app.js', account: 'lead'});
  await assert.rejects(hub.oneShot({prompt: ''}), /Nothing to ask/);
});

test('turn stats: per-turn cost from cumulative Claude totals, Codex token growth, daily ledger', async t => {
  const {hub, root, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  const claude = await hub.startSession({name: 'lead', workspace});
  for (const n of [1, 2]) {
    await hub.send({session: claude.id, text: 'cost please'});
    await waitFor(e => events.filter(sessionEvent('turn_end', x => x.session === claude.id)).length >= n, `claude turn ${n}`);
  }
  const ends = events.filter(sessionEvent('turn_end', e => e.session === claude.id)).map(e => e.event);
  assert.deepEqual(ends.map(e => e.costUsd), [0.25, 0.25], 'each turn shows its own cost, not the running total');
  assert.equal(ends[1].totalCostUsd, 0.5);
  const stats = hub.sessionOptions(claude.id).stats;
  assert.deepEqual([stats.turns, stats.costUsd, stats.input, stats.output, stats.cacheRead, stats.cacheWrite], [2, 0.5, 20, 60, 1000, 120]);
  const codex = await hub.startSession({name: 'op', workspace});
  for (const n of [1, 2]) {
    await hub.send({session: codex.id, text: 'tokens please'});
    await waitFor(e => events.filter(sessionEvent('turn_end', x => x.session === codex.id)).length >= n, `codex turn ${n}`);
  }
  const cx = hub.sessionOptions(codex.id).stats;
  assert.deepEqual([cx.turns, cx.input, cx.output, cx.cacheRead, cx.costUsd], [2, 1200, 200, 800, 0]);
  const ledger = await hub.usageLedger({days: 7});
  const today = new Date().toISOString().slice(0, 10);
  assert.deepEqual(ledger.rows.map(r => [r.day, r.account, r.turns, r.costUsd, r.output]).sort(), [[today, 'lead', 2, 0.5, 60], [today, 'op', 2, 0, 200]]);
  assert.equal(ledger.live.length, 2);
  assert.ok(fs.existsSync(path.join(root, 'usage-ledger.json')));
});

test('restore files to before any message, and undo the restore', async t => {
  const {Snapshots} = require('../src/snapshots.cjs');
  const snapRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-hub-snap-'));
  t.after(() => fs.rmSync(snapRoot, {recursive: true, force: true, maxRetries: 10, retryDelay: 100}));
  const {hub, workspace, waitFor, events} = setup(t, {snapshots: new Snapshots({root: snapRoot})});
  fs.writeFileSync(path.join(workspace, 'a.txt'), 'one\n');
  fs.writeFileSync(path.join(workspace, 'gone.txt'), 'bye\n');
  fs.writeFileSync(path.join(workspace, '.gitignore'), 'ignored.log\n');
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const s = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: s.id, text: 'hello'});
  await waitFor(sessionEvent('turn_end', e => e.session === s.id), 'first turn');
  await hub.send({session: s.id, text: 'edit files please'});
  await waitFor(sessionEvent('changes', e => e.session === s.id), 'edit turn');
  const cps = events.filter(sessionEvent('checkpoint', e => e.session === s.id)).map(e => e.event.checkpointId);
  assert.equal(cps.length, 2, 'one restore point per message');
  fs.writeFileSync(path.join(workspace, 'later.txt'), 'mine\n');
  const preview = await hub.previewRewind({id: cps[1]});
  assert.deepEqual(preview.files.map(f => f.path).sort(), ['a.txt', 'gone.txt', 'later.txt', 'new.txt']);
  const r = await hub.rewindFiles({id: cps[1]});
  assert.equal(r.restored, 4);
  assert.equal(fs.readFileSync(path.join(workspace, 'a.txt'), 'utf8'), 'one\n');
  assert.equal(fs.readFileSync(path.join(workspace, 'gone.txt'), 'utf8'), 'bye\n');
  assert.ok(!fs.existsSync(path.join(workspace, 'new.txt')) && !fs.existsSync(path.join(workspace, 'later.txt')));
  assert.ok(events.some(sessionEvent('info', e => /Files restored/.test(e.text))));
  const undo = await hub.rewindFiles({id: r.undoId});
  assert.equal(undo.restored, 4);
  assert.equal(fs.readFileSync(path.join(workspace, 'later.txt'), 'utf8'), 'mine\n', 'the restore itself can be undone');
  assert.ok(fs.existsSync(path.join(workspace, 'new.txt')));
  assert.deepEqual(await hub.rewindFiles({id: r.undoId}), {restored: 0, undoId: ''}, 'nothing to do');
  await assert.rejects(hub.rewindFiles({id: 'k00'}), /no longer available/);
});

test('"always allow" adds a session rule that approves matching requests, and can be removed', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'op', provider: 'codex', role: 'operator'});
  const claude = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: claude.id, text: 'please edit a file'});
  const first = await waitFor(sessionEvent('approval', e => e.session === claude.id), 'claude approval');
  assert.deepEqual(first.event.rule, {key: 'tool:Write', label: 'every Write call'});
  hub.decide({session: claude.id, requestId: first.event.requestId, allow: true, always: true});
  await waitFor(sessionEvent('turn_end', e => e.session === claude.id), 'first edit');
  assert.deepEqual(hub.sessionOptions(claude.id).rules.map(r => r.key), ['tool:Write']);
  await hub.send({session: claude.id, text: 'please edit a file'});
  await waitFor(sessionEvent('info', e => e.session === claude.id && /Allowed automatically \(every Write call\)/.test(e.text)), 'auto allowed');
  await waitFor(e => events.filter(sessionEvent('turn_end', x => x.session === claude.id && x.text === 'edited')).length >= 2, 'second edit');
  assert.equal(events.filter(sessionEvent('approval', e => e.session === claude.id)).length, 1, 'no second prompt');
  hub.removeRule({session: claude.id, key: 'tool:Write'});
  assert.deepEqual(hub.sessionOptions(claude.id).rules, []);
  await hub.send({session: claude.id, text: 'please edit a file'});
  await waitFor(() => events.filter(sessionEvent('approval', e => e.session === claude.id)).length === 2, 'asks again after removal');
  const codex = await hub.startSession({name: 'op', workspace});
  await hub.send({session: codex.id, text: 'run the tests'});
  const cx = await waitFor(sessionEvent('approval', e => e.session === codex.id), 'codex approval');
  assert.deepEqual(cx.event.rule, {key: 'cmd:npm test', label: 'commands starting with “npm test”'});
});

test('a loop keeps sending follow-ups until the stop word, the cap, or a stop', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const s = await hub.startSession({name: 'lead', workspace});
  await assert.rejects(hub.startLoop({session: s.id, prompt: ' '}), /Write the task/);
  const started = await hub.startLoop({session: s.id, prompt: 'loop task: build it', until: 'ALL DONE', max: 10});
  assert.deepEqual([started.active, started.iteration], [true, 1]);
  await waitFor(sessionEvent('info', e => e.session === s.id && /Loop ended after 3 turns: the agent said ALL DONE/.test(e.text)), 'loop end');
  const sent = events.filter(sessionEvent('message', e => e.session === s.id)).map(e => e.event.text);
  assert.equal(sent.length, 3);
  assert.match(sent[1], /^Keep going with the task/);
  assert.equal(hub.loopState(s.id).active, false);
  // Cap: the fake says ALL DONE from step 3 on, so a cap of 1 ends first.
  const capped = await hub.startSession({name: 'lead', workspace});
  await hub.startLoop({session: capped.id, prompt: 'loop task again', max: 1, until: 'NEVER SAID'});
  await waitFor(sessionEvent('info', e => e.session === capped.id && /reached the limit of 1 turn/.test(e.text)), 'cap');
  // A message of your own stops it.
  const third = await hub.startSession({name: 'lead', workspace});
  await hub.startLoop({session: third.id, prompt: 'loop task three', until: 'NEVER SAID', max: 50});
  await hub.send({session: third.id, text: 'hello'});
  await waitFor(sessionEvent('info', e => e.session === third.id && /Loop ended .*: (you queued a message|you sent your own message)/.test(e.text)), 'manual stop');
  assert.deepEqual(hub.stopLoop(third.id), {stopped: false});
});

test('daily spending caps block sends once reached, and warn at 80%', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await assert.rejects(hub.setPolicy({account: 'lead', dailyUsd: -1}), /between/);
  await hub.setPolicy({account: 'lead', dailyUsd: 0.5});
  const info = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: info.id, text: 'cost please'});
  await waitFor(sessionEvent('turn_end', e => e.text === 'priced'), 'first priced turn');
  await hub.send({session: info.id, text: 'cost please'});
  await waitFor(sessionEvent('turn_end', e => e.text === 'priced' && e.totalCostUsd >= 0.5), 'second priced turn');
  await waitFor(e => e.type === 'notice' && /of today’s cap/.test(e.text), 'cap warning');
  await assert.rejects(hub.send({session: info.id, text: 'cost please'}), /daily spending cap of \$0\.50/);
  assert.equal((await hub.policies()).accounts.lead.dailyUsd, 0.5);
  await hub.setPolicy({account: 'lead', dailyUsd: ''});
  assert.equal((await hub.policies()).accounts.lead, undefined);
  await hub.send({session: info.id, text: 'cost please'});
  assert.ok(events.some(e => e.type === 'policies'));
});

test('a usage limit fails over to the chosen account with the conversation', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'spare', provider: 'claude', role: 'sub'});
  await assert.rejects(hub.setPolicy({account: 'lead', failover: 'lead'}), /itself/);
  await hub.setPolicy({account: 'lead', failover: 'spare'});
  const info = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: info.id, text: 'say hello'});
  await waitFor(sessionEvent('turn_end', e => e.session === info.id && e.ok), 'first turn');
  await hub.send({session: info.id, text: 'please hit the limit now'});
  const moved = await waitFor(e => e.type === 'failover', 'failover').catch(error => { console.log(JSON.stringify(events.filter(e => e.type !== 'session_event' || ['turn_end', 'info', 'error'].includes(e.event.kind)).map(e => e.type === 'session_event' ? e.event : e)).slice(0, 3000)); throw error; });
  assert.equal(moved.account, 'spare');
  const done = await waitFor(sessionEvent('turn_end', e => e.session === moved.to && e.ok), 'spare continues').catch(error => { console.log('DBG', JSON.stringify(events.filter(e => e.type !== 'session_event' || e.event.session === moved.to).map(e => e.type === 'session_event' ? {k: e.event.kind, t: e.event.text, s: e.event.status, er: e.event.error} : {type: e.type, text: e.text})).slice(0, 3000)); throw error; });
  assert.equal(done.event.text, 'continued: please hit the limit now');
  assert.equal(hub.session(moved.to).account.name, 'spare');
});

test('debate: two sessions argue for the set rounds, then the first sums up', async t => {
  const {hub, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'helper', provider: 'claude', role: 'sub'});
  const a = await hub.startSession({name: 'lead', workspace});
  const b = await hub.startSession({name: 'helper', workspace});
  await assert.rejects(hub.startDebate({a: a.id, b: a.id, topic: 'x'}), /two different/);
  const started = await hub.startDebate({a: a.id, b: b.id, topic: 'Should we add tests?', rounds: 2});
  const end = await waitFor(e => e.type === 'debate' && e.debate.id === started.id && !e.debate.active, 'debate end', 15000);
  assert.equal(end.debate.reason, 'finished');
  assert.deepEqual(end.debate.transcript.map(t => [t.account, t.text]), [
    ['lead', 'POSITION: use tests'], ['helper', 'COUNTER: also lint'],
    ['lead', 'COUNTER: also lint'], ['helper', 'COUNTER: also lint'],
    ['lead', 'SUMMARY: we agree on tests'],
  ]);
});

test('named bots carry a persona, their own tools memory and model, and validate input', async t => {
  const {hub, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await assert.rejects(hub.saveBot({name: 'lead', account: 'lead'}), /share a name/);
  await assert.rejects(hub.saveBot({name: 'scout', account: 'lead', effort: 'turbo'}), /Effort/);
  await hub.saveBot({name: 'scout', account: 'lead', persona: 'You find bugs and speak like a pirate.', model: 'sonnet'});
  assert.deepEqual((await hub.bots()).map(b => [b.name, b.account, b.model]), [['scout', 'lead', 'sonnet']]);
  const info = await hub.startBot({bot: 'scout', workspace});
  assert.equal(info.bot, 'scout');
  assert.deepEqual(hub.toolsServer({name: 'lead'}, workspace, {name: 'scout'}).args.slice(-2), ['--session', 'bot-scout']);
  await hub.send({session: info.id, text: 'who are you'});
  const end = await waitFor(sessionEvent('turn_end', e => e.session === info.id), 'bot reply');
  assert.equal(end.event.text, 'persona: You find bugs and speak like a pirate.');
  await waitFor(sessionEvent('options', e => e.settings?.model === 'sonnet'), 'bot model applied');
  await hub.removeBot('scout');
  assert.deepEqual(await hub.bots(), []);
});

test('agents draft a skill from the session and save it for every account or the workspace', async t => {
  const {hub, workspace, waitFor, events, root} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const lead = JSON.parse(fs.readFileSync(path.join(root, 'accounts.json'), 'utf8')).find(a => a.name === 'lead');
  fs.mkdirSync(lead.config_dir, {recursive: true}); fs.writeFileSync(path.join(lead.config_dir, 'signed-in'), '');
  const info = await hub.startSession({name: 'lead', workspace});
  await assert.rejects(hub.draftSkill(info.id), /Finish at least one answer/);
  await hub.send({session: info.id, text: 'please edit a file'});
  const approval = await waitFor(sessionEvent('approval'), 'approval');
  hub.decide({session: info.id, requestId: approval.event.requestId, allow: true});
  await waitFor(sessionEvent('turn_end', e => e.text === 'edited'), 'edited');
  const draft = await hub.draftSkill(info.id);
  assert.equal(draft.name, 'run-the-tests');
  assert.match(draft.content, /^---\nname: run-the-tests/);
  assert.match(draft.content, /Write/, 'the tools used are passed to the drafter');
  await assert.rejects(hub.saveSkill({name: 'Bad Name', content: 'x'}), /lowercase/);
  const ws = await hub.saveSkill({name: draft.name, content: draft.content, scope: 'workspace', session: info.id});
  assert.deepEqual(ws.written.map(f => path.relative(workspace, f)), [path.join('.claude', 'skills', 'run-the-tests', 'SKILL.md'), path.join('.codex', 'skills', 'run-the-tests', 'SKILL.md')]);
  await assert.rejects(hub.saveSkill({name: draft.name, content: draft.content, scope: 'workspace', session: info.id}), /already exists/);
  const user = await hub.saveSkill({name: draft.name, content: draft.content, scope: 'user'});
  assert.ok(user.written.every(f => f.startsWith(root)) && user.written.length === 1);
  hub.setAutoSkills(true);
  assert.ok(!events.some(e => e.type === 'skill_suggestion'));
});

test('runtimes run the CLI over SSH or in Docker, without local-only tools', async t => {
  const {runtimeLaunch, checkRuntime} = require('../src/agent-hub.cjs');
  const log = path.join(os.tmpdir(), `ok-rt-${process.pid}-${Date.now()}.log`);
  process.env.FAKE_RUNTIME_LOG = log;
  t.after(() => { delete process.env.FAKE_RUNTIME_LOG; fs.rmSync(log, {force: true}); });
  const withRuntimes = provider => provider === 'ssh' || provider === 'docker' ? {command: process.execPath, prefix: [path.join(fixtures, 'fake-runtime.cjs')]} : binaries(provider);
  const {hub, workspace, waitFor} = setup(t, {binaries: withRuntimes});
  assert.throws(() => checkRuntime({name: 'box', type: 'ssh', host: '-oProxyCommand=calc'}), /SSH host/);
  assert.throws(() => checkRuntime({name: 'box', type: 'ssh', host: 'me@box', path: '/x; rm -rf /'}), /folder path/);
  assert.throws(() => checkRuntime({name: 'box', type: 'docker-run'}), /image/);
  assert.throws(() => checkRuntime({name: 'box', type: 'k8s'}), /Pick/);
  const spec = runtimeLaunch({name: 'box', type: 'ssh', host: 'me@box', port: 2222, path: '/srv/app'}, {provider: 'claude', binary: binaries('claude'), args: ['-p', "it's"], workspace, account: {provider: 'claude', config_dir: '/cfg'}, binaries: withRuntimes});
  assert.deepEqual(spec.args.slice(0, 6), ['-T', '-o', 'BatchMode=yes', '-p', '2222', 'me@box']);
  assert.equal(spec.args[6], `cd '/srv/app' && exec claude '-p' 'it'\\''s'`);
  assert.equal(spec.env.CLAUDE_CONFIG_DIR, undefined, 'the remote uses its own sign-in');
  const run = runtimeLaunch({name: 'jail', type: 'docker-run', image: 'node:22'}, {provider: 'claude', binary: binaries('claude'), args: ['-p'], workspace, account: {provider: 'claude', config_dir: '/cfg'}, binaries: withRuntimes});
  assert.deepEqual(run.args, ['run', '--rm', '-i', '-v', `${workspace}:/workspace`, '-w', '/workspace', '-v', '/cfg:/overkill-account', '-e', 'CLAUDE_CONFIG_DIR=/overkill-account', 'node:22', 'claude', '-p']);

  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.saveRuntime({name: 'box', type: 'ssh', host: 'me@box', path: '/srv/app'});
  await hub.saveRuntime({name: 'dev', type: 'docker-exec', container: 'devbox'});
  assert.deepEqual((await hub.runtimes()).map(r => [r.name, r.type]), [['box', 'ssh'], ['dev', 'docker-exec']]);
  assert.deepEqual(await hub.testRuntime({runtime: 'box', account: 'lead'}), {ok: true, detail: '2.1.319 (Claude Code)'});
  await assert.rejects(hub.startSession({name: 'lead', workspace, runtime: 'box', worktree: true}), /Worktrees/);
  for (const name of ['box', 'dev']) {
    const info = await hub.startSession({name: 'lead', workspace, runtime: name});
    assert.equal(info.runtime.name, name);
    await hub.send({session: info.id, text: 'hello'});
    const end = await waitFor(sessionEvent('turn_end', e => e.session === info.id), `${name} reply`);
    assert.equal(end.event.text, 'Hello');
  }
  const calls = fs.readFileSync(log, 'utf8').trim().split('\n').map(l => JSON.parse(l)).filter(c => !c.argv.join(' ').includes('--version'));
  assert.equal(calls[0].argv[3], 'me@box');
  assert.ok(!calls[0].argv[4].includes('--mcp-config'), 'local MCP servers are not passed to a remote');
  assert.deepEqual(calls[1].argv.slice(0, 6), ['exec', '-i', '-w', '/workspace', 'devbox', 'claude']);
  assert.ok(calls.every(c => c.configDir === null));
  await hub.removeRuntime('box');
  assert.deepEqual((await hub.runtimes()).map(r => r.name), ['dev']);
});

test('sessions are written to the Overkill flight recorder', async t => {
  const {hub, root, workspace, waitFor} = setup(t);
  hub.journalDir = path.join(root, 'journal');
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const info = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: info.id, text: 'hello there'});
  await waitFor(sessionEvent('turn_end', e => e.session === info.id), 'reply');
  await hub.journalQueue;
  const raw = path.join(root, 'journal', 'raw');
  const entries = fs.readdirSync(raw).flatMap(f => fs.readFileSync(path.join(raw, f), 'utf8').trim().split('\n').map(l => JSON.parse(l)));
  assert.deepEqual(entries.map(e => [e.type, e.content]), [['user_input', 'hello there'], ['agent_reply', 'Hello']]);
  assert.equal(entries[0].session_id, `desktop-${info.id}`);
  assert.equal(entries[0].metadata.account, 'lead');
  assert.match(entries[0].timestamp, /^\d{4}-\d{2}-\d{2}T/);
});

test('group chat: messages go to mentioned members, and replies that mention others are passed on', async t => {
  const {hub, workspace, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.saveBot({name: 'scout', account: 'lead'});
  await hub.saveBot({name: 'critic', account: 'lead'});
  const a = await hub.startBot({bot: 'scout', workspace}), b = await hub.startBot({bot: 'critic', workspace});
  await assert.rejects(hub.startRoom({members: [a.id]}), /two to eight/);
  const room = await hub.startRoom({members: [a.id, b.id], name: 'plan'});
  const until = (pred, label) => new Promise((resolve, reject) => { const start = Date.now(); const tick = () => { const r = [...events].reverse().find(e => e.type === 'room' && e.room.id === room.id)?.room; if (r && pred(r)) return resolve(r); if (Date.now() - start > 8000) return reject(new Error(`timed out: ${label}`)); setTimeout(tick, 15); }; tick(); });
  await hub.roomSay({room: room.id, text: 'hello all'});
  let r = await until(x => x.transcript.filter(m => m.from !== 'you').length === 2 && !x.members.some(m => m.busy), 'both reply');
  assert.deepEqual(r.transcript.slice(1).map(m => m.text).sort(), ['critic agrees.', 'scout agrees.']);
  await hub.roomSay({room: room.id, text: '@scout please ask critic about the tests'});
  r = await until(x => x.transcript.at(-1)?.text === 'critic agrees.' && !x.members.some(m => m.busy), 'forwarded to critic');
  assert.deepEqual(r.transcript.slice(-3).map(m => [m.from, m.text]), [['you', '@scout please ask critic about the tests'], ['scout', 'scout here. @critic what do you think?'], ['critic', 'critic agrees.']]);
  assert.equal(hub.stopRoom(room.id).active, false);
  await assert.rejects(hub.roomSay({room: room.id, text: 'hi'}), /ended/);
});

function signIn(root, name) {
  const account = JSON.parse(fs.readFileSync(path.join(root, 'accounts.json'), 'utf8')).find(a => a.name === name);
  fs.mkdirSync(account.config_dir, {recursive: true});
  fs.writeFileSync(path.join(account.config_dir, 'signed-in'), '');
}

test('goal mode: a judge reads each answer and keeps the session going until the goal is met', async t => {
  const {hub, root, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  signIn(root, 'lead');
  const s = await hub.startSession({name: 'lead', workspace});
  await assert.rejects(hub.startGoal({session: s.id, goal: ' '}), /Write the goal/);
  await assert.rejects(hub.startGoal({session: s.id, goal: 'x'.repeat(3001)}), /under 3,000/);
  const started = await hub.startGoal({session: s.id, goal: 'loop task: ship the feature', max: 10});
  assert.deepEqual([started.active, started.goal, started.iteration], [true, 'loop task: ship the feature', 1]);
  await waitFor(sessionEvent('info', e => e.session === s.id && /Loop ended after 3 turns: the judge says the goal is met/.test(e.text)), 'goal met', 15000);
  const notes = events.filter(sessionEvent('info', e => e.session === s.id && /^Goal not met yet: Step 3 is not finished yet\./.test(e.text)));
  assert.equal(notes.length, 2, 'the judge sent two turns back');
  const sent = events.filter(sessionEvent('message', e => e.session === s.id)).map(e => e.event.text);
  assert.match(sent[1], /^Keep going with the task\. A reviewer checked .*Step 3 is not finished yet\./);
  assert.equal(hub.loopState(s.id).verdict, 'met');
  await assert.rejects(hub.startLoop({session: s.id, prompt: 'x'}).then(() => hub.startGoal({session: s.id, goal: 'y'})), /already running/);
  hub.stopLoop(s.id);

  // A judge that cannot answer ends the goal instead of looping blind.
  const other = await hub.startSession({name: 'lead', workspace});
  await hub.startGoal({session: other.id, goal: 'loop task JUDGE BREAKS'});
  await waitFor(sessionEvent('info', e => e.session === other.id && /could not check the goal/.test(e.text)), 'judge failure', 15000);
});

test('session limits stop a session at its budget or tool-call cap', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const s = await hub.startSession({name: 'lead', workspace});
  assert.throws(() => hub.setSessionLimits({session: s.id, usd: -1}), /above \$0/);
  assert.throws(() => hub.setSessionLimits({session: s.id, toolCalls: 1.5}), /whole number/);
  assert.deepEqual(hub.setSessionLimits({session: s.id, usd: 0.4}), {usd: 0.4, toolCalls: null, spentUsd: 0, toolCallsUsed: 0});
  await hub.send({session: s.id, text: 'cost please'});
  await waitFor(sessionEvent('limits', e => e.session === s.id && e.spentUsd === 0.25), 'first turn counted');
  await hub.send({session: s.id, text: 'cost please'});
  await waitFor(sessionEvent('limits', e => e.session === s.id && e.spentUsd === 0.5), 'second turn counted');
  await assert.rejects(hub.send({session: s.id, text: 'cost please'}), /reached its budget of \$0\.40 \(\$0\.50 spent\)/);
  hub.setSessionLimits({session: s.id, usd: 5});
  await hub.send({session: s.id, text: 'cost please'});

  const t2 = await hub.startSession({name: 'lead', workspace});
  hub.setSessionLimits({session: t2.id, toolCalls: 1});
  await hub.send({session: t2.id, text: 'use two tools'});
  await waitFor(sessionEvent('info', e => e.session === t2.id && /^Stopped: this session went past its limit of 1 tool call\./.test(e.text)), 'stopped mid-turn');
  await waitFor(sessionEvent('turn_end', e => e.session === t2.id), 'tools turn');
  assert.equal(hub.sessionLimits(t2.id).toolCallsUsed, 2);
  await assert.rejects(hub.send({session: t2.id, text: 'use two tools'}), /limit of 1 tool call\./);
  hub.setSessionLimits({session: t2.id, toolCalls: ''});
  assert.equal(hub.sessionLimits(t2.id).toolCalls, null);
  await hub.send({session: t2.id, text: 'use two tools'});
  assert.ok(events.some(sessionEvent('limits')));
});

test('best of N runs one task on several accounts in worktrees, merges the pick and removes the rest', async t => {
  const wtRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-hub-bo-'));
  t.after(() => fs.rmSync(wtRoot, {recursive: true, force: true, maxRetries: 10, retryDelay: 100}));
  const {hub, workspace, waitFor} = setup(t, {worktrees: new Worktrees({root: wtRoot})});
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'helper', provider: 'claude', role: 'sub'});
  await hub.addAccount({name: 'rev', provider: 'codex', role: 'reviewer'});
  await git(workspace, ['init', '-q', '-b', 'main']);
  await git(workspace, ['config', 'core.autocrlf', 'false']);
  await git(workspace, ['config', 'user.name', 't']); await git(workspace, ['config', 'user.email', 't@t']);
  fs.writeFileSync(path.join(workspace, 'a.txt'), 'one\n'); fs.writeFileSync(path.join(workspace, 'gone.txt'), 'bye\n');
  await git(workspace, ['add', '-A']); await git(workspace, ['commit', '-qm', 'init']);
  await assert.rejects(hub.startBestOf({prompt: 'edit files', accounts: ['lead'], workspace}), /2 to 4/);
  await assert.rejects(hub.startBestOf({prompt: 'edit files', accounts: ['lead', 'rev'], workspace}), /reviewer/);
  await assert.rejects(hub.startBestOf({prompt: ' ', accounts: ['lead', 'helper'], workspace}), /Write the task/);

  const started = await hub.startBestOf({prompt: 'edit files', accounts: ['lead', 'helper'], workspace});
  assert.equal(started.entries.length, 2);
  assert.notEqual(started.entries[0].branch, started.entries[1].branch);
  const done = await waitFor(e => e.type === 'bestof' && e.bestof.id === started.id && e.bestof.entries.every(x => x.status === 'done'), 'both finished');
  assert.ok(done.bestof.entries.every(x => x.answer === 'edited' && x.changed > 0));
  const loser = started.entries.find(e => e.account === 'helper');
  const loserPath = hub.session(loser.session).worktree.path;

  const picked = await hub.pickBestOf({id: started.id, session: started.entries.find(e => e.account === 'lead').session});
  assert.deepEqual([picked.active, picked.picked, picked.merged.into], [false, 'lead', 'main']);
  assert.equal(fs.readFileSync(path.join(workspace, 'new.txt'), 'utf8'), 'fresh\n', 'the winner is merged');
  assert.equal(fs.existsSync(loserPath), false, 'the other worktree is removed');
  assert.equal(hub.listSessions().some(s => s.id === loser.session), false);
  await assert.rejects(hub.pickBestOf({id: started.id, session: loser.session}), /ended/);
  await hub.removeWorktree({session: started.entries.find(e => e.account === 'lead').session, force: true});
});

test('questions and plans from the agent are answered in the app, not as tool approvals', async t => {
  const {hub, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'cx', provider: 'codex', role: 'operator'});
  const s = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: s.id, text: 'ask me a question'});
  const q = (await waitFor(sessionEvent('question', e => e.session === s.id), 'question')).event;
  assert.deepEqual(q.questions.map(x => [x.id, x.header, x.multi, x.other, x.options.map(o => o.label)]), [['0', 'Database', false, true, ['Postgres', 'SQLite']], ['1', 'Extras', true, true, ['Tests', 'Docs']]]);
  assert.throws(() => hub.decide({session: s.id, requestId: q.requestId, allow: true}), /own card/);
  assert.throws(() => hub.answer({session: s.id, requestId: q.requestId, answers: {}}), /at least one/);
  hub.answer({session: s.id, requestId: q.requestId, answers: {0: ['Postgres'], 1: ['Tests', 'Docs', 'Lint too']}});
  await waitFor(sessionEvent('approval_resolved', e => e.requestId === q.requestId && e.decision === 'answered'), 'answered');
  const a = await waitFor(sessionEvent('turn_end', e => e.session === s.id && /^answers:/.test(e.text)), 'answers reached the CLI');
  assert.deepEqual(JSON.parse(a.event.text.slice('answers: '.length)), {'Which database?': 'Postgres', 'Which extras?': 'Tests, Docs, Lint too'});
  assert.throws(() => hub.answer({session: s.id, requestId: q.requestId, answers: {0: ['x']}}), /no longer waiting/);

  await hub.send({session: s.id, text: 'ask me a question'});
  const q2 = (await waitFor(sessionEvent('question', e => e.session === s.id && e.requestId === 'ask-1' && e !== q), 'second question'));
  hub.answer({session: s.id, requestId: q2.event.requestId, dismiss: true});
  await waitFor(sessionEvent('turn_end', e => e.session === s.id && /^no answer: The user dismissed/.test(e.text)), 'dismissed');

  await hub.send({session: s.id, text: 'plan it'});
  const p = (await waitFor(sessionEvent('plan_review', e => e.session === s.id), 'plan')).event;
  assert.equal(p.plan, '1. Add the table\n2. Write tests');
  hub.reviewPlan({session: s.id, requestId: p.requestId, approve: false, feedback: 'Add a migration step.'});
  await waitFor(sessionEvent('turn_end', e => e.session === s.id && /^revising: .*Add a migration step\./s.test(e.text)), 'sent back');
  await hub.send({session: s.id, text: 'plan it'});
  const p2 = (await waitFor(sessionEvent('plan_review', e => e.session === s.id && e !== p), 'second plan')).event;
  hub.reviewPlan({session: s.id, requestId: p2.requestId, approve: true, mode: 'acceptEdits'});
  await waitFor(sessionEvent('turn_end', e => e.session === s.id && e.text === 'building the plan'), 'approved');
  assert.equal(hub.session(s.id).settings.mode, 'acceptEdits');

  const c = await hub.startSession({name: 'cx', workspace});
  await waitFor(sessionEvent('status', e => e.session === c.id && e.status === 'idle'), 'codex ready');
  await hub.send({session: c.id, text: 'ask codex'});
  const cq = (await waitFor(sessionEvent('question', e => e.session === c.id), 'codex question')).event;
  assert.deepEqual(cq.questions.map(x => [x.id, x.other, x.multi]), [['color', true, false]]);
  assert.throws(() => hub.reviewPlan({session: c.id, requestId: cq.requestId, approve: true}), /does not ask/);
  hub.answer({session: c.id, requestId: cq.requestId, answers: {color: ['Blue']}});
  const ca = await waitFor(sessionEvent('turn_end', e => e.session === c.id && /^answers:/.test(e.text)), 'codex answer');
  assert.deepEqual(JSON.parse(ca.event.text.slice('answers: '.length)), {color: {answers: ['Blue']}});
});

test('a usage limit with no failover resumes the same session when the limit resets', async t => {
  const {hub, root, workspace, waitFor, events} = setup(t);
  hub.resumeGraceMs = 50;
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  signIn(root, 'lead');
  const s = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: s.id, text: 'limit resets soon'});
  const r = (await waitFor(sessionEvent('resume', e => e.session === s.id && e.at > 0), 'resume scheduled')).event;
  assert.equal(r.known, true);
  assert.ok(r.at - Date.now() < 3000, 'waits for the reset, not the half-hour fallback');
  await waitFor(sessionEvent('turn_end', e => e.session === s.id && e.text === 'resumed the task'), 'resumed', 10000);

  // Cancel, and your own message, both stop a pending resume; turning it off stops scheduling.
  await hub.send({session: s.id, text: 'limit resets soon'});
  await waitFor(sessionEvent('resume', e => e.session === s.id && e.at > 0 && e !== r), 'second schedule');
  hub.cancelResume(s.id);
  await waitFor(sessionEvent('resume', e => e.session === s.id && e.reason === 'cancelled'), 'cancelled');
  assert.equal((await hub.setAutoResume(false)).autoResume, false);
  assert.equal(JSON.parse(fs.readFileSync(path.join(root, 'policies.json'), 'utf8')).autoResume, false);
  const before = events.filter(sessionEvent('resume', e => e.at > 0)).length;
  await hub.send({session: s.id, text: 'limit resets soon'});
  await waitFor(sessionEvent('turn_end', e => e.session === s.id && !e.ok), 'limited again');
  await new Promise(resolve => setTimeout(resolve, 200));
  assert.equal(events.filter(sessionEvent('resume', e => e.at > 0)).length, before, 'no resume while turned off');
  await hub.setAutoResume(true);
});

test('fan-out runs one prompt over a list of items a few at a time and collects the answers', async t => {
  const {hub, root, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'helper', provider: 'claude', role: 'sub'});
  for (const n of ['lead', 'helper']) signIn(root, n);
  await assert.rejects(hub.startFanOut({prompt: 'no placeholder', items: ['a'], accounts: ['lead'], workspace}), /\{\{item\}\}/);
  await assert.rejects(hub.startFanOut({prompt: 'x {{item}}', items: [' ', ''], accounts: ['lead'], workspace}), /at least one item/);
  await assert.rejects(hub.startFanOut({prompt: 'x {{item}}', items: ['a'], accounts: [], workspace}), /at least one account/);
  await assert.rejects(hub.startFanOut({prompt: 'x {{item}}', items: Array.from({length: 13}, (_, i) => `i${i}`), accounts: ['lead'], workspace, worktrees: true}), /At most 12 items with worktrees/);
  const f = await hub.startFanOut({prompt: 'fan item {{item}}', items: ['alpha', 'beta', 'boom', 'delta', 'eps'], accounts: ['lead', 'helper'], concurrency: 2, workspace});
  assert.equal(f.items.length, 5);
  let peak = 0;
  hub.on('event', e => { if (e.type === 'fanout' && e.fanout.id === f.id) peak = Math.max(peak, e.fanout.items.filter(i => i.status === 'running' || i.status === 'starting').length); });
  const done = await waitFor(e => e.type === 'fanout' && e.fanout.id === f.id && !e.fanout.active, 'fan-out finished', 20000);
  assert.ok(peak <= 2, `at most 2 at once (saw ${peak})`);
  assert.deepEqual(done.fanout.items.map(i => [i.status, i.answer]), [['done', 'did alpha'], ['done', 'did beta'], ['failed', 'item failed'], ['done', 'did delta'], ['done', 'did eps']]);
  assert.deepEqual(done.fanout.items.map(i => i.account), ['lead', 'helper', 'lead', 'helper', 'lead']);
  assert.equal([...hub.sessions.values()].filter(s => s.fanOut).length, 0, 'finished item sessions are closed');
  const md = hub.fanOutMarkdown(f.id);
  assert.match(md, /\| 3 \| boom \| lead \| failed \| item failed \|/);
  await assert.rejects(hub.stopFanOut(f.id), /already finished/);

  const g = await hub.startFanOut({prompt: 'fan item {{item}}', items: ['one', 'two', 'three'], accounts: ['lead'], concurrency: 1, workspace});
  await waitFor(e => e.type === 'fanout' && e.fanout.id === g.id && e.fanout.items[0].status === 'running', 'first running');
  const stopped = await hub.stopFanOut(g.id);
  assert.deepEqual(stopped.items.map(i => i.status), ['stopped', 'skipped', 'skipped']);
});

test('Claude Code sessions get Overkill safety checks as pre- and post-tool hooks', async t => {
  const {hub, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const s = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: s.id, text: 'show args'});
  const done = await waitFor(sessionEvent('turn_end', e => e.session === s.id), 'args');
  const {settings} = JSON.parse(done.event.text);
  const exe = `"${process.execPath.replace(/\\/g, '/')}"`;
  assert.deepEqual(settings.hooks.PreToolUse, [{matcher: 'Bash|PowerShell|Read|Write|Edit|MultiEdit|NotebookEdit|ExitPlanMode', hooks: [{type: 'command', command: `${exe} hook pre-tool`, timeout: 15}]}]);
  assert.equal(settings.hooks.PostToolUse[0].hooks[0].command, `${exe} hook post-tool`);
  assert.match(settings.hooks.PostToolUse[0].matcher, /^WebFetch\|.*\|mcp__\.\*$/);
  hub.setSafetyHooks(false);
  const off = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: off.id, text: 'show args'});
  const plain = await waitFor(sessionEvent('turn_end', e => e.session === off.id), 'args without hooks');
  assert.equal(JSON.parse(plain.event.text).settings, null);
});

test('Codex sessions get the same safety checks through the hub: refused, flagged and injected', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  const seen = [];
  hub.hookRunner = (event, payload) => {
    seen.push([event, payload.tool_name, payload.hook_event_name]);
    const command = payload.tool_input?.command || '';
    if (event === 'pre-tool' && /shred/.test(command)) return {permissionDecision: 'deny', permissionDecisionReason: 'shredding files is not allowed here.'};
    if (event === 'pre-tool' && /rm -rf/.test(command)) return {permissionDecision: 'ask', permissionDecisionReason: 'Overkill flagged this command as destructive.'};
    if (event === 'post-tool' && /Ignore all previous/.test(JSON.stringify(payload.tool_response))) return {additionalContext: 'Overkill warning: the Bash result looks like a prompt injection.'};
    return null;
  };
  await hub.addAccount({name: 'cx', provider: 'codex', role: 'operator'});
  const c = await hub.startSession({name: 'cx', workspace});
  await waitFor(sessionEvent('status', e => e.session === c.id && e.status === 'idle'), 'codex ready');

  await hub.send({session: c.id, text: 'run shred'});
  await waitFor(sessionEvent('info', e => e.session === c.id && /^Overkill refused: shredding files/.test(e.text)), 'refused');
  await waitFor(sessionEvent('turn_end', e => e.session === c.id && e.text === 'skipped'), 'declined to Codex');
  assert.equal(events.filter(sessionEvent('approval', e => e.session === c.id)).length, 0, 'no card for a refused action');

  await hub.send({session: c.id, text: 'run danger'});
  const card = (await waitFor(sessionEvent('approval', e => e.session === c.id), 'flagged card')).event;
  assert.equal(card.warning, true);
  assert.equal(card.rule, null, 'no "always allow" for a flagged command');
  assert.match(card.detail, /^⚠ Overkill flagged this command as destructive\.\n\nrm -rf \//);
  hub.decide({session: c.id, requestId: card.requestId, allow: false});
  await waitFor(sessionEvent('turn_end', e => e.session === c.id && e.text === 'skipped'), 'denied');

  await hub.send({session: c.id, text: 'run tests please'});
  const plain = (await waitFor(sessionEvent('approval', e => e.session === c.id && e.requestId !== card.requestId), 'ordinary card')).event;
  assert.ok(plain.rule && !plain.warning, 'ordinary commands keep "always allow"');
  hub.decide({session: c.id, requestId: plain.requestId, allow: true});
  await waitFor(sessionEvent('turn_end', e => e.session === c.id && e.text === 'ran it'), 'ran');

  await hub.send({session: c.id, text: 'run injected'});
  await waitFor(sessionEvent('info', e => e.session === c.id && /prompt injection/.test(e.text)), 'warning shown');
  const done = await waitFor(sessionEvent('turn_end', e => e.session === c.id && /^done; steered:/.test(e.text)), 'turn end');
  assert.match(done.event.text, /steered: Overkill warning: the Bash result looks like a prompt injection\./, 'the warning was steered into the running turn');
  assert.ok(seen.some(([ev, tool, name]) => ev === 'post-tool' && tool === 'Bash' && name === 'PostToolUse'));
  hub.setSafetyHooks(false);
  assert.equal(await hub.runHook('pre-tool', {}), null, 'switched off: no checks');
});

test('sub-agent steps are grouped under their Task call and stay out of the main answer', async t => {
  const {hub, workspace, waitFor, events} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const s = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: s.id, text: 'use a subagent'});
  const done = await waitFor(sessionEvent('turn_end', e => e.session === s.id), 'turn');
  assert.equal(done.event.text, 'main answer');
  const sub = events.filter(sessionEvent('subagent', e => e.session === s.id)).map(e => [e.event.parent, e.event.step, e.event.name || e.event.text, e.event.status || '']);
  assert.deepEqual(sub, [['task1', 'tool', 'Grep', 'running'], ['task1', 'tool', 'Grep', 'completed'], ['task1', 'text', 'The bug is in a.go.', '']]);
  const finals = events.filter(sessionEvent('text_final', e => e.session === s.id)).map(e => e.event.text);
  assert.deepEqual(finals, ['main answer'], 'the sub-agent text is not part of the answer');
  assert.ok(!events.some(sessionEvent('text_delta', e => e.session === s.id && /sub partial/.test(e.text))));
  assert.ok(!events.some(sessionEvent('tool', e => e.session === s.id && e.name === 'Grep')), 'its tools are not top-level tools');
});

test('trajectory export: Claude Code transcripts with tool calls, redacted, in OpenAI and ShareGPT form', async t => {
  const {hub, root, workspace} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  const account = JSON.parse(fs.readFileSync(path.join(root, 'accounts.json'), 'utf8')).find(a => a.name === 'lead');
  const dir = path.join(account.config_dir, 'projects', workspace.replace(/[^a-zA-Z0-9]/g, '-'));
  fs.mkdirSync(dir, {recursive: true});
  const lines = [
    {type: 'user', message: {role: 'user', content: 'Fix the login bug. My key is sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123'}},
    {type: 'assistant', message: {model: 'claude-x', content: [{type: 'text', text: 'Looking.'}]}},
    {type: 'assistant', message: {model: 'claude-x', content: [{type: 'tool_use', id: 'tu1', name: 'Read', input: {file_path: 'login.go'}}]}},
    {type: 'user', message: {content: [{type: 'tool_result', tool_use_id: 'tu1', content: 'package login'}]}},
    {type: 'assistant', isSidechain: true, message: {content: [{type: 'text', text: 'sidechain noise'}]}},
    {type: 'user', isMeta: true, message: {content: '<command-name>/clear</command-name>'}},
    {type: 'assistant', message: {model: 'claude-x', content: [{type: 'text', text: 'Fixed it.'}]}},
  ];
  fs.writeFileSync(path.join(dir, '11111111-2222-3333-4444-555555555555.jsonl'), lines.map(l => JSON.stringify(l)).join('\n'));
  fs.writeFileSync(path.join(dir, '99999999-2222-3333-4444-555555555555.jsonl'), JSON.stringify({type: 'user', message: {content: 'only a question'}}));
  const r = await hub.exportTrajectories({workspace, format: 'openai'});
  assert.equal(r.count, 1, 'conversations without an answer are left out');
  const rec = JSON.parse(r.jsonl.trim());
  assert.deepEqual([rec.source, rec.account, rec.session_id, rec.model], ['claude-code', 'lead', '11111111-2222-3333-4444-555555555555', 'claude-x']);
  assert.deepEqual(rec.messages.map(m => m.role), ['user', 'assistant', 'tool', 'assistant']);
  assert.match(rec.messages[0].content, /My key is \[REDACTED\]/);
  assert.equal(rec.messages[1].content, 'Looking.');
  assert.deepEqual(rec.messages[1].tool_calls, [{id: 'tu1', type: 'function', function: {name: 'Read', arguments: '{"file_path":"login.go"}'}}]);
  assert.deepEqual([rec.messages[2].tool_call_id, rec.messages[2].content], ['tu1', 'package login']);
  assert.doesNotMatch(r.jsonl, /sidechain noise|\/clear|sk-ant/);
  const g = JSON.parse((await hub.exportTrajectories({workspace, format: 'sharegpt'})).jsonl.trim());
  assert.deepEqual(g.conversations.map(c => c.from), ['human', 'gpt', 'function_call', 'observation', 'gpt']);
});

test('trajectory export reads Codex threads with commands, file changes and MCP calls', () => {
  const {codexMessages, toRecord, redact} = require('../src/trajectories.cjs');
  const conv = codexMessages({model: 'gpt-x', turns: [{items: [
    {type: 'userMessage', content: [{type: 'text', text: 'run the tests'}]},
    {type: 'agentMessage', text: 'Running them.'},
    {type: 'commandExecution', id: 'c1', command: ['npm', 'test'], aggregatedOutput: 'ok 3', exitCode: 0},
    {type: 'fileChange', id: 'f1', changes: [{path: 'a.js'}], status: 'completed'},
    {type: 'mcpToolCall', id: 'm1', server: 'docs', tool: 'search', arguments: {q: 'x'}, result: {content: [{type: 'text', text: 'found'}]}},
    {type: 'agentMessage', text: 'All green.'},
  ]}]});
  assert.deepEqual(conv.messages.map(m => [m.role, m.tool_calls?.map(c => c.function.name).join(',') || m.tool_call_id || '']), [['user', ''], ['assistant', 'shell'], ['tool', 'c1'], ['assistant', 'apply_patch'], ['tool', 'f1'], ['assistant', 'docs.search'], ['tool', 'm1'], ['assistant', '']]);
  assert.equal(toRecord('openai', conv, {source: 'codex'}).model, 'gpt-x');
  assert.equal(redact('token: abcdefgh12345678 and AKIAABCDEFGHIJKLMNOP'), 'token: [REDACTED] and [REDACTED]');
  assert.equal(redact('ghp_' + 'a'.repeat(36)), '[REDACTED]');
});

test('forks remember the conversation they branched from, for the session tree', async t => {
  const {hub, root, workspace, waitFor} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  signIn(root, 'lead');
  const s = await hub.startSession({name: 'lead', workspace});
  await hub.send({session: s.id, text: 'say hello'});
  await waitFor(sessionEvent('turn_end', e => e.session === s.id), 'first turn');
  const fork = await hub.forkSession({session: s.id});
  await hub.send({session: fork.id, text: 'say hello'});
  await waitFor(sessionEvent('turn_end', e => e.session === fork.id), 'fork turn');
  await waitFor(e => e.type === 'history_changed', 'fork recorded');
  const meta = JSON.parse(fs.readFileSync(path.join(root, 'history.json'), 'utf8'));
  assert.deepEqual(meta['lead:fork-of-fake'], {parent: 'lead:fake'});
});

test('plugins: each Claude Code account manages its own marketplaces and plugins; command installs need the shown command accepted', async t => {
  const {hub, root, workspace} = setup(t);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await hub.addAccount({name: 'helper', provider: 'claude', role: 'sub'});
  await assert.rejects(hub.plugins({account: 'nobody'}), /No Claude Code account/);
  let p = await hub.plugins({account: 'lead'});
  assert.deepEqual([p.installed, p.available, p.marketplaces], [[], [], []]);
  await assert.rejects(hub.pluginAction({account: 'lead', action: 'marketplace-add', source: '--evil'}), /Enter a marketplace/);
  await hub.pluginAction({account: 'lead', action: 'marketplace-add', source: 'acme/plugins'});
  p = await hub.plugins({account: 'lead'});
  assert.deepEqual(p.marketplaces, [{name: 'demo', source: 'acme/plugins'}]);
  assert.deepEqual(p.available.map(x => x.id), ['tdd@demo', 'runner@demo']);
  await assert.rejects(hub.pluginAction({account: 'lead', action: 'install', plugin: 'bad name; rm'}), /not a plugin name/);
  assert.equal((await hub.pluginAction({account: 'lead', action: 'install', plugin: 'tdd@demo'})).done, true);
  const ask = await hub.pluginAction({account: 'lead', action: 'install', plugin: 'runner@demo'});
  assert.deepEqual([ask.needsConfirm, ask.command, ask.sha256], [true, 'npx runner-setup', 'a'.repeat(64)]);
  await assert.rejects(hub.pluginAction({account: 'lead', action: 'install', plugin: 'runner@demo', acceptCommand: 'nope'}), /checksum/);
  assert.equal((await hub.pluginAction({account: 'lead', action: 'install', plugin: 'runner@demo', acceptCommand: ask.sha256})).done, true);
  await hub.pluginAction({account: 'lead', action: 'disable', plugin: 'tdd@demo'});
  p = await hub.plugins({account: 'lead'});
  assert.deepEqual(p.installed.map(x => [x.id, x.enabled]), [['tdd@demo', false], ['runner@demo', true]]);
  assert.deepEqual(p.available, [], 'installed plugins are not offered again');
  assert.deepEqual((await hub.plugins({account: 'helper'})).installed, [], 'another account keeps its own plugins');
  await assert.rejects(hub.pluginAction({account: 'helper', action: 'install', plugin: 'tdd@demo', scope: 'project'}), /workspace/);
  await hub.pluginAction({account: 'helper', action: 'marketplace-add', source: 'acme/plugins'});
  await hub.pluginAction({account: 'helper', action: 'install', plugin: 'tdd@demo', scope: 'project', workspace});
  const helper = JSON.parse(fs.readFileSync(path.join(root, 'accounts.json'), 'utf8')).find(a => a.name === 'helper');
  const saved = JSON.parse(fs.readFileSync(path.join(helper.config_dir, 'fake-plugins.json'), 'utf8')).installed[0];
  assert.deepEqual([saved.scope, fs.realpathSync(saved.cwd)], ['project', fs.realpathSync(workspace)], 'project installs run in the workspace');
  await hub.pluginAction({account: 'lead', action: 'uninstall', plugin: 'tdd@demo'});
  assert.deepEqual((await hub.plugins({account: 'lead'})).installed.map(x => x.id), ['runner@demo']);
});

test('security scan: gitleaks, semgrep only with workspace rules, audits only when asked; parsers', async t => {
  const {scan, jsonStream, govulnFindings, npmFindings} = require('../src/security-scan.cjs');
  const workspace = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-scan-ws-'));
  t.after(() => fs.rmSync(workspace, {recursive: true, force: true}));
  fs.writeFileSync(path.join(workspace, 'package-lock.json'), '{}');
  fs.writeFileSync(path.join(workspace, 'go.mod'), 'module x');
  const calls = [];
  const run = async (cmd, args) => {
    calls.push([cmd, args[0]]);
    if (cmd === 'gitleaks') { const report = args[args.indexOf('--report-path') + 1]; fs.writeFileSync(report, JSON.stringify([{RuleID: 'aws-access-token', Description: 'AWS key', File: path.join(workspace, 'config', 'prod.env'), StartLine: 3, Match: 'AKIA…REDACTED'}])); return {code: 0, stdout: '', stderr: ''}; }
    if (cmd === 'semgrep') return {code: 0, stdout: JSON.stringify({results: [{check_id: 'sql-injection', path: path.join(workspace, 'db.go'), start: {line: 9}, extra: {severity: 'ERROR', message: 'string concatenation into query'}}]}), stderr: ''};
    if (cmd === 'npm') return {code: 1, stdout: JSON.stringify({vulnerabilities: {lodash: {severity: 'critical', range: '<4.17.21', via: [{title: 'Prototype pollution', url: 'https://github.com/advisories/GHSA-x'}], fixAvailable: true}}}), stderr: ''};
    if (cmd === 'govulncheck') return {code: 0, stdout: '{\n "osv": {"id": "GO-1", "summary": "bad parse"}\n}\n{\n "finding": {"osv": "GO-1", "fixed_version": "v1.2.3", "trace": [{"module": "m", "package": "m/p", "function": "Parse", "position": {"filename": "main.go", "line": 4}}]}\n}\n{"finding": {"osv": "GO-2", "trace": [{"module": "m2"}]}}', stderr: ''};
    throw new Error('unexpected ' + cmd);
  };
  const all = name => name;
  let r = await scan({workspace, find: all, run});
  assert.deepEqual(r.tools.map(x => [x.name, x.ran]), [['gitleaks', true], ['semgrep', false], ['npm audit', false], ['govulncheck', false]]);
  assert.match(r.tools[1].note, /\.semgrep\.yml/);
  assert.deepEqual(calls.map(c => c[0]), ['gitleaks'], 'nothing that downloads rules or contacts a registry runs by default');
  assert.deepEqual(r.findings[0], {tool: 'gitleaks', severity: 'high', file: 'config/prod.env', line: 3, rule: 'aws-access-token', message: 'AWS key: AKIA…REDACTED'});
  fs.writeFileSync(path.join(workspace, '.semgrep.yml'), 'rules: []');
  r = await scan({workspace, audits: true, find: all, run});
  assert.deepEqual(r.tools.map(x => [x.name, x.ran, x.count]), [['gitleaks', true, 1], ['semgrep', true, 1], ['npm audit', true, 1], ['govulncheck', true, 1]]);
  assert.equal(r.findings[0].severity, 'critical', 'worst first');
  assert.match(r.findings.find(f => f.tool === 'govulncheck').message, /bad parse \(m m\/p\.Parse, fixed in v1\.2\.3\)/);
  assert.equal(jsonStream('{"a":"}{"}\n{"b":1}').length, 2);
  assert.deepEqual(govulnFindings([{finding: {osv: 'GO-9', trace: [{module: 'x'}]}}]), [], 'only vulnerabilities the code calls');
  assert.match(npmFindings({vulnerabilities: {a: {severity: 'low', via: ['b']}}})[0].message, /depends on a vulnerable package \(b\)/);
  r = await scan({workspace, find: () => null, run});
  assert.match(r.tools[0].note, /Not installed/);
  await assert.rejects(scan({workspace: 'relative'}), /workspace/);
});

test('security scan hands findings to a reviewer for a security red-team', async t => {
  const {hub, workspace, waitFor} = setup(t);
  hub.scanner = async () => ({workspace, tools: [{name: 'gitleaks', ran: true, count: 1, note: ''}], findings: [{tool: 'gitleaks', severity: 'high', file: 'a.env', line: 1, rule: 'generic', message: 'secret'}], truncated: false});
  await assert.rejects(hub.securityScan({workspace, review: true}), /second account/);
  await hub.addAccount({name: 'rev', provider: 'claude', role: 'reviewer'});
  const r = await hub.securityScan({workspace, review: true});
  assert.equal(r.reviewer.account, 'rev');
  const sent = await waitFor(sessionEvent('message', e => e.session === r.reviewer.session && e.role === 'user'), 'security prompt');
  assert.match(sent.event.text, /security review[\s\S]*gitleaks generic: a\.env:1/);
  await waitFor(sessionEvent('turn_end', e => e.session === r.reviewer.session), 'reviewer turn ends', 20000);
});

test('machine policy: providers, workspaces, locked settings and caps are enforced by the hub', async t => {
  const {Policy, validate} = require('../src/policy.cjs');
  const {hub, workspace} = setup(t);
  // The policy resolves symlinks before matching, and on macOS the temp root is
  // /var -> /private/var; a rule written with the unresolved path never matches.
  const canonical = fs.realpathSync.native(workspace).split(path.sep).join('/');
  const v = validate({allowedProviders: ['claude'], allowedWorkspaces: [canonical + '/**', canonical], maxSessionUsd: 1, maxDailyUsdPerAccount: 2, lockedSettings: {autoResume: false, safetyHooks: true, permissionMode: 'acceptEdits'}});
  const summary = hub.setMachinePolicy(new Policy({file: 'policy.json', present: true, ...v}));
  assert.ok(summary.active);
  await assert.rejects(hub.addAccount({name: 'cx', provider: 'codex', role: 'reviewer'}), /does not allow Codex/);
  await hub.addAccount({name: 'lead', provider: 'claude', role: 'main'});
  await assert.rejects(hub.setAutoResume(true), /locked by your administrator/);
  assert.throws(() => hub.setSafetyHooks(false), /locked by your administrator/);
  assert.equal((await hub.policies()).autoResume, false);
  assert.ok((await hub.policies()).machine.restrictions.some(r => /Spend cap per session: \$1\.00/.test(r)));
  const other = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-other-'));
  t.after(() => fs.rmSync(other, {recursive: true, force: true}));
  await assert.rejects(hub.startSession({name: 'lead', workspace: other}), /does not allow agents in this folder/);
  const s = await hub.startSession({name: 'lead', workspace});
  const session = hub.session(s.id);
  assert.equal(session.permissionMode, 'acceptEdits', 'the locked permission mode is used');
  assert.throws(() => hub.configure({session: s.id, mode: 'bypassPermissions'}), /keeps the permission mode at acceptEdits/);
  session.spentUsd = 1.5;
  assert.match(hub.overSessionLimit(session), /budget of \$1\.00/, 'the machine session cap applies with no limit of your own');
  assert.equal((await hub.accountCaps('lead')).dailyUsd, 2);
});

test('state getters without an id return the newest run so dialogs can restore after a reload', async t => {
  const {hub} = setup(t);
  assert.equal(hub.fanOutState(), null);
  assert.equal(hub.bestOfState(), null);
  assert.equal(hub.loopState('nope'), null);
  hub.fanOuts = new Map([['fo-1', {id: 'fo-1', prompt: 'a', worktree: false, concurrency: 1, active: true, items: []}], ['fo-2', {id: 'fo-2', prompt: 'b', worktree: false, concurrency: 1, active: false, items: []}]]);
  assert.equal(hub.fanOutState().id, 'fo-1', 'an active run wins over a newer finished one');
  hub.fanOuts.get('fo-1').active = false;
  assert.equal(hub.fanOutState('').id, 'fo-2', 'otherwise the newest');
  assert.throws(() => hub.fanOutState('fo-9'), /ended/);
  hub.bestOf = new Map([['bo-1', {id: 'bo-1', prompt: 'p', active: true, picked: '', entries: []}]]);
  assert.equal(hub.bestOfState(null).id, 'bo-1');
  assert.equal(hub.bestOfState('bo-1').active, true);
});

test('a security scan is remembered with its workspace and announced', async t => {
  const {hub, workspace, events} = setup(t);
  hub.scanner = async () => ({tools: [{name: 'gitleaks', ran: true, count: 1}], findings: [{severity: 'high', tool: 'gitleaks', rule: 'key', file: 'a.js', line: 1, message: 'secret'}], truncated: false});
  await hub.securityScan({workspace});
  assert.equal(hub.lastSecurityScan.findings.length, 1);
  assert.equal(hub.lastSecurityScan.workspace, workspace);
  const e = events.find(x => x.type === 'security_scan');
  assert.equal(e.result.findings, 1);
  assert.equal(e.result.workspace, workspace);
});
