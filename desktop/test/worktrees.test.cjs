'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {Worktrees, git} = require('../src/worktrees.cjs');

async function repo(t) {
  const dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'ok-wt-repo-')));
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-wt-root-'));
  t.after(() => { for (const d of [dir, root]) fs.rmSync(d, {recursive: true, force: true, maxRetries: 5, retryDelay: 100}); });
  await git(dir, ['init', '-q', '-b', 'main']);
  await git(dir, ['config', 'core.autocrlf', 'false']);
  fs.writeFileSync(path.join(dir, 'a.txt'), 'one\n');
  await git(dir, ['add', '-A']);
  await git(dir, ['-c', 'user.name=t', '-c', 'user.email=t@t', 'commit', '-q', '-m', 'init']);
  return {dir, wts: new Worktrees({root})};
}

test('creates a worktree on its own branch, merges it back and removes it', async t => {
  const {dir, wts} = await repo(t);
  const wt = await wts.create({repo: dir, name: 'Lead Builder'});
  assert.match(wt.branch, /^overkill\/lead-builder-[0-9a-f]{6}$/);
  assert.equal(wt.from, 'main');
  assert.equal(fs.readFileSync(path.join(wt.path, 'a.txt'), 'utf8'), 'one\n');
  fs.writeFileSync(path.join(wt.path, 'b.txt'), 'two\n');
  let st = await wts.status(wt);
  assert.deepEqual([st.exists, st.dirty, st.ahead, st.target], [true, 1, 0, 'main']);
  assert.equal(fs.existsSync(path.join(dir, 'b.txt')), false, 'the main checkout is untouched');
  const r = await wts.merge(wt, {commitMessage: 'add b'});
  assert.deepEqual(r, {merged: true, into: 'main', commits: 1});
  assert.equal(fs.readFileSync(path.join(dir, 'b.txt'), 'utf8'), 'two\n');
  st = await wts.status(wt);
  assert.deepEqual([st.dirty, st.ahead, st.merged], [0, 1, true]);
  const removed = await wts.remove(wt);
  assert.deepEqual(removed, {removed: true, keptBranch: ''}, 'merged branch is deleted');
  assert.equal(fs.existsSync(wt.path), false);
});

test('merge refuses a dirty main checkout and aborts on conflicts; remove keeps unmerged work', async t => {
  const {dir, wts} = await repo(t);
  const wt = await wts.create({repo: dir, name: 'x'});
  fs.writeFileSync(path.join(wt.path, 'a.txt'), 'from worktree\n');
  fs.writeFileSync(path.join(dir, 'a.txt'), 'dirty main\n');
  await assert.rejects(wts.merge(wt), /uncommitted changes/);
  await git(dir, ['-c', 'user.name=t', '-c', 'user.email=t@t', 'commit', '-qam', 'main edit']);
  await assert.rejects(wts.merge(wt), /conflicts in a\.txt/);
  assert.equal(fs.readFileSync(path.join(dir, 'a.txt'), 'utf8'), 'dirty main\n', 'main checkout restored');
  assert.equal((await git(dir, ['status', '--porcelain'])).stdout.trim(), '');
  fs.writeFileSync(path.join(wt.path, 'c.txt'), 'new\n');
  await assert.rejects(wts.remove(wt), e => e.code === 'dirty');
  const removed = await wts.remove(wt, {force: true});
  assert.equal(removed.keptBranch, wt.branch, 'the branch with its commit stays');
});

test('refuses folders that are not repositories', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-wt-plain-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  await assert.rejects(new Worktrees({root: dir}).create({repo: dir, name: 'x'}), /not a Git repository/);
});
