'use strict';
// Git worktrees so a session can work on its own branch in its own folder,
// in parallel with the main checkout. Overkill keeps them under its data
// folder and never pushes. Merge back is a local `git merge` that refuses
// to start on a dirty checkout and aborts itself on conflicts.
const {execFile} = require('node:child_process');
const crypto = require('node:crypto');
const fsp = require('node:fs/promises');
const path = require('node:path');

function git(cwd, args, {allowFail = false, timeout = 60000, input} = {}) {
  return new Promise((resolve, reject) => {
    const child = execFile('git', ['-c', 'core.quotepath=off', ...args], {cwd, timeout, windowsHide: true, maxBuffer: 16 * 1024 * 1024, env: {...process.env, GIT_TERMINAL_PROMPT: '0', GIT_OPTIONAL_LOCKS: '0'}}, (error, stdout, stderr) => {
      if (error && !allowFail) return reject(new Error((stderr || error.message).trim().split('\n').slice(-3).join(' ')));
      resolve({ok: !error, code: error ? error.code : 0, stdout: String(stdout), stderr: String(stderr)});
    });
    child.stdin.on('error', () => {});
    if (input !== undefined) child.stdin.end(input); else child.stdin.end();
  });
}
// The person's own Git identity; a neutral fallback only when none is set.
async function identity(cwd) {
  const email = (await git(cwd, ['config', 'user.email'], {allowFail: true})).stdout.trim();
  const name = (await git(cwd, ['config', 'user.name'], {allowFail: true})).stdout.trim();
  return [...(name ? [] : ['-c', 'user.name=Overkill']), ...(email ? [] : ['-c', 'user.email=overkill@localhost'])];
}
const slug = text => String(text || 'session').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 24) || 'session';

class Worktrees {
  constructor({root}) { this.root = root; }
  async repoRoot(dir) {
    const r = await git(dir, ['rev-parse', '--show-toplevel'], {allowFail: true});
    if (!r.ok) throw new Error('The workspace is not a Git repository, so it cannot have worktrees. Run git init there first.');
    const head = await git(dir, ['rev-parse', '--verify', 'HEAD'], {allowFail: true});
    if (!head.ok) throw new Error('The repository has no commits yet. Make a first commit, then start a worktree session.');
    return path.resolve(r.stdout.trim());
  }
  async create({repo, name}) {
    const top = await this.repoRoot(repo);
    const base = (await git(top, ['rev-parse', 'HEAD'])).stdout.trim();
    const from = (await git(top, ['rev-parse', '--abbrev-ref', 'HEAD'])).stdout.trim();
    const tag = crypto.randomBytes(3).toString('hex');
    const branch = `overkill/${slug(name)}-${tag}`;
    await fsp.mkdir(this.root, {recursive: true, mode: 0o700});
    const dir = path.join(this.root, `${slug(path.basename(top))}-${slug(name)}-${tag}`);
    await git(top, ['worktree', 'add', '-b', branch, dir, base]);
    return {path: dir, branch, base, from: from === 'HEAD' ? base.slice(0, 7) : from, repo: top};
  }
  async status(wt) {
    const [porcelain, ahead, current] = await Promise.all([
      git(wt.path, ['status', '--porcelain'], {allowFail: true}),
      git(wt.path, ['rev-list', '--count', `${wt.base}..HEAD`], {allowFail: true}),
      git(wt.repo, ['rev-parse', '--abbrev-ref', 'HEAD'], {allowFail: true}),
    ]);
    if (!porcelain.ok) return {...wt, exists: false, dirty: 0, ahead: 0, target: current.stdout.trim()};
    const count = Number(ahead.stdout.trim()) || 0, target = current.stdout.trim();
    const merged = count > 0 && (await git(wt.repo, ['merge-base', '--is-ancestor', wt.branch, 'HEAD'], {allowFail: true})).ok;
    return {...wt, exists: true, dirty: porcelain.stdout.split('\n').filter(Boolean).length, ahead: count, merged, target};
  }
  async commitAll(wt, message) {
    await git(wt.path, ['add', '-A']);
    const r = await git(wt.path, [...(await identity(wt.path)), 'commit', '-q', '-m', message], {allowFail: true});
    if (!r.ok && !/nothing to commit/.test(r.stdout + r.stderr)) throw new Error((r.stderr || r.stdout).trim());
  }
  // Merge the worktree's branch into whatever the main checkout has checked out.
  async merge(wt, {commitMessage} = {}) {
    const state = await this.status(wt);
    if (!state.exists) throw new Error('That worktree folder is gone.');
    if (state.target === 'HEAD') throw new Error('The main checkout is on a detached HEAD. Check out a branch there first.');
    const mainDirty = (await git(wt.repo, ['status', '--porcelain', '--untracked-files=no'])).stdout.trim();
    if (mainDirty) throw new Error(`The main checkout has uncommitted changes. Commit or stash them before merging ${wt.branch}.`);
    if (state.dirty) await this.commitAll(wt, commitMessage || `Changes from ${wt.branch}`);
    const merged = await git(wt.repo, [...(await identity(wt.repo)), 'merge', '--no-ff', '--no-edit', '-m', `Merge ${wt.branch}`, wt.branch], {allowFail: true});
    if (!merged.ok) {
      const conflicts = (await git(wt.repo, ['diff', '--name-only', '--diff-filter=U'], {allowFail: true})).stdout.split('\n').filter(Boolean);
      await git(wt.repo, ['merge', '--abort'], {allowFail: true});
      if (conflicts.length) throw new Error(`Merging ${wt.branch} conflicts in ${conflicts.slice(0, 5).join(', ')}${conflicts.length > 5 ? '…' : ''}. Nothing was changed; ask the session to rebase onto ${state.target} first.`);
      throw new Error((merged.stderr || merged.stdout).trim() || 'The merge did not finish.');
    }
    return {merged: true, into: state.target, commits: state.ahead + (state.dirty ? 1 : 0)};
  }
  async remove(wt, {force = false} = {}) {
    const state = await this.status(wt);
    if (state.exists && state.dirty && !force) { const error = new Error(`${wt.branch} has ${state.dirty} uncommitted change${state.dirty === 1 ? '' : 's'}.`); error.code = 'dirty'; throw error; }
    if (state.exists) await git(wt.repo, ['worktree', 'remove', ...(force ? ['--force'] : []), wt.path]);
    else await git(wt.repo, ['worktree', 'prune'], {allowFail: true});
    // Keep the branch when it has work on it, so nothing is lost.
    const merged = (await git(wt.repo, ['branch', '--merged', state.target || 'HEAD', '--list', wt.branch], {allowFail: true})).stdout.trim();
    const keep = state.ahead > 0 && !merged;
    if (!keep) await git(wt.repo, ['branch', '-D', wt.branch], {allowFail: true});
    return {removed: true, keptBranch: keep ? wt.branch : ''};
  }
}

module.exports = {Worktrees, git, identity};
