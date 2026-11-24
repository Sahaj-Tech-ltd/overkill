'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {GitPanel} = require('../src/git-panel.cjs');
const {git} = require('../src/worktrees.cjs');

async function repo(t) {
  const dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'ok-git-')));
  const remote = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'ok-git-remote-')));
  t.after(() => { for (const d of [dir, remote]) fs.rmSync(d, {recursive: true, force: true, maxRetries: 5, retryDelay: 100}); });
  await git(remote, ['init', '-q', '--bare', '-b', 'main']);
  await git(dir, ['init', '-q', '-b', 'main']);
  for (const [k, v] of [['core.autocrlf', 'false'], ['user.name', 'T'], ['user.email', 't@t']]) await git(dir, ['config', k, v]);
  fs.writeFileSync(path.join(dir, 'a.txt'), 'one\n');
  fs.writeFileSync(path.join(dir, 'b.txt'), 'bee\n');
  await git(dir, ['add', '-A']); await git(dir, ['commit', '-qm', 'init']);
  return {dir, remote, panel: new GitPanel()};
}

test('status, diffs, discard, commit and push', async t => {
  const {dir, remote, panel} = await repo(t);
  fs.writeFileSync(path.join(dir, 'a.txt'), 'one\ntwo\n');
  fs.writeFileSync(path.join(dir, 'new file.txt'), 'hello\n');
  fs.rmSync(path.join(dir, 'b.txt'));
  let st = await panel.status(dir);
  assert.equal(st.branch, 'main');
  assert.deepEqual(st.files.map(f => [f.path, f.status]).sort(), [['a.txt', 'modified'], ['b.txt', 'deleted'], ['new file.txt', 'added']]);
  assert.equal(st.recent[0].subject, 'init');
  assert.match((await panel.diff(dir, 'a.txt')).text, /^\+two$/m);
  assert.match((await panel.diff(dir, 'new file.txt')).text, /^\+hello$/m);
  assert.match((await panel.diff(dir)).text, /b\.txt/);
  await assert.rejects(panel.diff(dir, '../x'), /Invalid/);
  await panel.discard(dir, 'b.txt');
  assert.equal(fs.readFileSync(path.join(dir, 'b.txt'), 'utf8'), 'bee\n');
  await panel.discard(dir, 'new file.txt');
  assert.equal(fs.existsSync(path.join(dir, 'new file.txt')), false);
  await assert.rejects(panel.commit(dir, {message: '  '}), /commit message/);
  const c = await panel.commit(dir, {message: 'Add two\n\nBody line'});
  assert.match(c.hash, /^[0-9a-f]{7,}$/);
  assert.equal((await git(dir, ['log', '-1', '--format=%B'])).stdout.trim(), 'Add two\n\nBody line');
  await assert.rejects(panel.commit(dir, {message: 'again'}), /nothing to commit/);
  await assert.rejects(panel.push(dir), /no "origin"/);
  await git(dir, ['remote', 'add', 'origin', remote]);
  const p = await panel.push(dir);
  assert.equal(p.pushed, true);
  st = await panel.status(dir);
  assert.deepEqual([st.upstream, st.ahead, st.behind], ['origin/main', 0, 0]);
  assert.equal((await git(remote, ['log', '-1', '--format=%s', 'main'])).stdout.trim(), 'Add two');
});

test('a folder that is not a repository reports repo: false', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-git-plain-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  assert.deepEqual(await new GitPanel().status(dir), {repo: false});
});
