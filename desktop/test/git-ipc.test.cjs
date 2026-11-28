'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {PrInbox, bucket, parsePrUrl, repoFromRemote} = require('../src/pr-inbox.cjs');
const {gitHandlers, registerGitTools} = require('../src/git-ipc.cjs');
const {GitGraph} = require('../src/git-graph.cjs');
const {git} = require('../src/worktrees.cjs');

for (const k of Object.keys(process.env)) if (/^GIT_(AUTHOR|COMMITTER)_|^GIT_CONFIG_(COUNT|KEY_|VALUE_)/.test(k)) delete process.env[k];
const tmp = t => { const d = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'ok-gi-'))); t.after(() => fs.rmSync(d, {recursive: true, force: true, maxRetries: 5, retryDelay: 100})); return d; };

const pr = (n, extra = {}) => ({number: n, title: `PR ${n}`, url: `https://github.com/o/r/pull/${n}`, isDraft: false, updatedAt: `2026-11-2${n % 10}T00:00:00Z`, repository: {nameWithOwner: 'o/r'}, author: {login: 'me'}, reviewDecision: 'REVIEW_REQUIRED', mergeable: 'MERGEABLE', commits: {nodes: [{commit: {statusCheckRollup: {state: 'PENDING'}}}]}, ...extra});
const roll = state => ({commits: {nodes: [{commit: {statusCheckRollup: {state}}}]}});
const DATA = {
  viewer: {login: 'me'},
  review: {nodes: [pr(1, {author: {login: 'sam'}})]},
  mine: {nodes: [
    pr(2, roll('FAILURE')), pr(3, {reviewDecision: 'CHANGES_REQUESTED'}), pr(4, {mergeable: 'CONFLICTING'}),
    pr(5, {reviewDecision: 'APPROVED', ...roll('SUCCESS')}), pr(6), pr(7, {isDraft: true, ...roll('FAILURE')}),
  ]},
  assigned: {nodes: [pr(1), pr(8, {author: {login: 'kim'}})]},
};

test('bucket sorts each PR into one group', () => {
  const groups = bucket(DATA);
  const by = Object.fromEntries(groups.map(g => [g.key, g.items.map(i => i.number)]));
  assert.deepEqual(by, {needs_review: [1], ci_failing: [2], changes_requested: [3], conflicts: [4], ready_to_merge: [5], waiting: [6], drafts: [7], assigned: [8]});
  assert.equal(groups[1].items[0].checks, 'FAILURE');
  assert.equal(groups[0].items[0].repo, 'o/r');
});

test('url helpers', () => {
  assert.deepEqual(parsePrUrl('https://github.com/o/r.x/pull/12'), {repo: 'o/r.x', number: 12});
  assert.equal(parsePrUrl('https://evil.com/o/r/pull/1'), null);
  assert.equal(repoFromRemote('git@github.com:o/r.git'), 'o/r');
  assert.equal(repoFromRemote('https://github.com/o/r'), 'o/r');
  assert.equal(repoFromRemote('https://gitlab.com/o/r'), '');
});

test('inbox caches, pins, snoozes, and explains gh problems', async t => {
  const dir = tmp(t);
  let calls = 0, now = 1_000_000;
  const gh = async (cwd, args) => { calls++; assert.equal(args[0], 'api'); assert.equal(args[1], 'graphql'); assert.match(args[3], /review-requested:@me/); return {ok: true, stdout: JSON.stringify({data: DATA})}; };
  const inbox = new PrInbox({file: path.join(dir, 'inbox.json'), gh, now: () => now});
  let r = await inbox.list(dir);
  assert.equal(r.login, 'me'); assert.equal(r.total, 8); assert.equal(calls, 1);
  await inbox.list(dir); assert.equal(calls, 1);
  await inbox.list(dir, {refresh: true}); assert.equal(calls, 2);
  await inbox.pin({url: 'https://github.com/o/r/pull/6'});
  await inbox.snooze({url: 'https://github.com/o/r/pull/2', hours: 2});
  await assert.rejects(inbox.snooze({url: 'https://github.com/o/r/pull/2', hours: 99999}), /90 days/);
  await assert.rejects(inbox.pin({url: 'javascript:alert(1)'}), /Invalid/);
  r = await inbox.list(dir);
  assert.equal(r.groups.find(g => g.key === 'ci_failing').items.length, 0);
  assert.deepEqual(r.snoozed.map(i => i.number), [2]);
  assert.equal(r.groups.find(g => g.key === 'waiting').items[0].pinned, true);
  // Marks persist; snoozes expire.
  const again = new PrInbox({file: path.join(dir, 'inbox.json'), gh, now: () => now + 3 * 3600000});
  r = await again.list(dir);
  assert.equal(r.groups.find(g => g.key === 'ci_failing').items.length, 1);
  assert.equal(r.groups.find(g => g.key === 'waiting').items[0].pinned, true);

  const missing = new PrInbox({file: path.join(dir, 'x.json'), gh: async () => ({ok: false, missing: true})});
  await assert.rejects(missing.list(dir), /needs the GitHub CLI/);
  const signedOut = new PrInbox({file: path.join(dir, 'x.json'), gh: async () => ({ok: false, stderr: 'To get started with GitHub CLI, please run:  gh auth login'})});
  await assert.rejects(signedOut.list(dir), /gh auth login/);
  const bad = new PrInbox({file: path.join(dir, 'x.json'), gh: async () => ({ok: true, stdout: '{"errors":[{"message":"rate limited"}]}'})});
  await assert.rejects(bad.list(dir), /rate limited/);
});

async function repo(t) {
  const dir = tmp(t);
  await git(dir, ['init', '-q', '-b', 'main']);
  for (const [k, v] of [['user.name', 'T'], ['user.email', 't@t'], ['commit.gpgsign', 'false'], ['core.autocrlf', 'false']]) await git(dir, ['config', k, v]);
  fs.writeFileSync(path.join(dir, 'a.txt'), 'a\n');
  await git(dir, ['add', '-A']); await git(dir, ['commit', '-qm', 'init']);
  await git(dir, ['remote', 'add', 'origin', 'https://github.com/o/r.git']);
  return dir;
}

test('handlers: scoping, worktree sessions, PR agent hand-off, link opening', async t => {
  const dir = await repo(t), data = tmp(t);
  const started = [], sent = [], watched = [], opened = [];
  const hub = {
    sessions: [],
    listSessions() { return this.sessions; },
    async startSession(input) { started.push(input); return {id: 's9', ...input}; },
    async send(input) { sent.push(input); },
  };
  const graph = new GitGraph({patchesDir: path.join(data, 'p'), worktreesDir: path.join(data, 'wt'), helperDir: path.join(data, 'h')});
  const inbox = new PrInbox({file: path.join(data, 'i.json'), gh: async () => ({ok: true, stdout: JSON.stringify({data: DATA})})});
  const h = gitHandlers({graph, inbox, gitDir: input => (input?.session ? '/nope' : dir), hub, prWatcher: () => ({add: async input => { watched.push(input); return {id: 'w1'}; }}), openExternal: async url => opened.push(url)});

  const g = await h.graph({});
  assert.equal(g.commits.length, 1);
  assert.deepEqual((await h.files({})).files, ['a.txt']);
  const wt = await h.worktreeAdd({newBranch: 'agent-x'});
  // Another worktree of the same repo can be the scope; an unrelated folder cannot.
  const gw = await h.graph({worktree: wt.path});
  assert.equal(gw.head.branch, 'agent-x');
  await assert.rejects(h.graph({worktree: data}), /not a worktree/);
  await assert.rejects(h.worktreeSession({path: wt.path, account: '../x'}), /Choose an account/);
  const info = await h.worktreeSession({path: wt.path, account: 'lead', prompt: 'Build it'});
  assert.equal(info.id, 's9');
  assert.equal(path.resolve(started[0].workspace), path.resolve(wt.path));
  assert.deepEqual(sent[0], {session: 's9', text: 'Build it'});
  hub.sessions = [{id: 's9', account: 'lead', status: 'idle', workspace: wt.path}];
  const list = await h.worktrees({});
  assert.deepEqual(list.worktrees.find(w => w.branch === 'agent-x').sessions.map(s => s.id), ['s9']);
  await assert.rejects(h.worktreeRemove({path: wt.path}), /lead has a session/);

  assert.equal((await h.inbox({})).total, 8);
  await h.inboxWatch({url: 'https://github.com/o/r/pull/3', account: 'lead'});
  assert.deepEqual(watched[0], {kind: 'pr', workspace: dir, account: 'lead', number: 3, allowPush: false});
  await assert.rejects(h.inboxWatch({url: 'https://github.com/other/repo/pull/3', account: 'lead'}), /Open other\/repo as the workspace/);
  await h.inboxAgent({url: 'https://github.com/o/r/pull/1', account: 'lead'});
  assert.match(sent.at(-1).text, /^Review pull request https:\/\/github\.com\/o\/r\/pull\/1/);
  assert.match(sent.at(-1).text, /Do not post anything to GitHub/);
  await h.inboxAgent({url: 'https://github.com/o/r/pull/2', account: 'lead', task: 'fix'});
  assert.match(sent.at(-1).text, /Do not push/);

  await h.open({url: 'https://github.com/o/r/pull/2'});
  await h.open({url: 'https://gist.github.com/me/abc123'});
  assert.equal(opened.length, 2);
  for (const url of ['https://evil.com', 'file:///c:/x', 'https://github.com.evil.com/x/y']) await assert.rejects(h.open({url}), /Only GitHub/);
});

test('registerGitTools registers every name preload exposes', () => {
  const channels = [];
  registerGitTools({register: name => channels.push(name), gitDir: () => '', hub: {oneShot: async () => ({})}, home: os.tmpdir(), prWatcher: () => null, openExternal: () => {}});
  const preload = fs.readFileSync(path.join(__dirname, '../src/preload.cjs'), 'utf8');
  const m = /gitx: Object\.freeze\(Object\.fromEntries\(\[([^\]]+)\]/.exec(preload);
  assert.ok(m, 'preload exposes gitx');
  const exposed = [...m[1].matchAll(/'(\w+)'/g)].map(x => `desktop:gitx:${x[1]}`).sort();
  assert.deepEqual(exposed, channels.slice().sort());
  const main = fs.readFileSync(path.join(__dirname, '../src/main.cjs'), 'utf8');
  assert.match(main, /require\('\.\/git-ipc\.cjs'\)\.registerGitTools\(/);
});
