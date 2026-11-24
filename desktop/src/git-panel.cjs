'use strict';
// The workspace's own Git repository: status, per-file diff, discard,
// commit, pull, push and pull requests (through the GitHub CLI). Pushes and
// PRs use the person's own credentials; nothing here ever stores them.
const {execFile} = require('node:child_process');
const fsp = require('node:fs/promises');
const path = require('node:path');
const {git, identity} = require('./worktrees.cjs');

const MAX_FILES = 2000, MAX_DIFF = 600 * 1024;
const validPath = file => typeof file === 'string' && file.length > 0 && file.length <= 4096 && !file.includes('\0') && !path.isAbsolute(file) && !file.split(/[\\/]/).includes('..');

function gh(cwd, args, timeout = 60000) {
  return new Promise(resolve => {
    execFile('gh', args, {cwd, timeout, windowsHide: true, env: {...process.env, GH_PROMPT_DISABLED: '1', NO_COLOR: '1'}}, (error, stdout, stderr) => {
      resolve({ok: !error, missing: error?.code === 'ENOENT', stdout: String(stdout || ''), stderr: String(stderr || error?.message || '')});
    });
  });
}
const lastLines = text => String(text).trim().split('\n').slice(-4).join(' ').slice(0, 500);

class GitPanel {
  async root(dir) {
    if (!dir) throw new Error('Choose a workspace first.');
    const r = await git(dir, ['rev-parse', '--show-toplevel'], {allowFail: true});
    if (!r.ok) return null;
    return path.resolve(r.stdout.trim());
  }
  async status(dir) {
    const top = await this.root(dir);
    if (!top) return {repo: false};
    const r = await git(top, ['status', '--porcelain=v2', '--branch', '-z', '--untracked-files=all']);
    const out = {repo: true, root: top, branch: '', upstream: '', ahead: 0, behind: 0, detached: false, files: [], truncated: false, remote: ''};
    const parts = r.stdout.split('\0');
    for (let i = 0; i < parts.length; i++) {
      const line = parts[i];
      if (!line) continue;
      if (line.startsWith('# branch.head ')) { out.branch = line.slice(14); out.detached = out.branch === '(detached)'; }
      else if (line.startsWith('# branch.upstream ')) out.upstream = line.slice(18);
      else if (line.startsWith('# branch.ab ')) { const m = /\+(\d+) -(\d+)/.exec(line); if (m) { out.ahead = Number(m[1]); out.behind = Number(m[2]); } }
      else if (line.startsWith('# ')) continue;
      else if (out.files.length >= MAX_FILES) out.truncated = true;
      else if (line[0] === '1') { const f = line.split(' '); out.files.push({path: f.slice(8).join(' '), index: f[1][0], tree: f[1][1]}); }
      else if (line[0] === '2') { const f = line.split(' '); out.files.push({path: f.slice(9).join(' '), from: parts[++i], index: f[1][0], tree: f[1][1]}); }
      else if (line[0] === 'u') { const f = line.split(' '); out.files.push({path: f.slice(10).join(' '), index: 'U', tree: 'U', conflict: true}); }
      else if (line[0] === '?') out.files.push({path: line.slice(2), index: '?', tree: '?', untracked: true});
    }
    for (const f of out.files) f.status = f.conflict ? 'conflict' : f.untracked || f.index === 'A' ? 'added' : f.index === 'D' || f.tree === 'D' ? 'deleted' : f.index === 'R' ? 'renamed' : 'modified';
    out.remote = (await git(top, ['remote', 'get-url', 'origin'], {allowFail: true})).stdout.trim().replace(/\/\/[^@/]+@/, '//');
    const log = await git(top, ['log', '-5', '--format=%h%x1f%s%x1f%cr'], {allowFail: true});
    out.recent = log.ok ? log.stdout.split('\n').filter(Boolean).map(l => { const [hash, subject, when] = l.split('\x1f'); return {hash, subject, when}; }) : [];
    return out;
  }
  async diff(dir, file) {
    const top = await this.root(dir);
    if (!top) throw new Error('The workspace is not a Git repository.');
    let text = '';
    if (file !== undefined) {
      if (!validPath(file)) throw new Error('Invalid file.');
      const tracked = (await git(top, ['ls-files', '--error-unmatch', '--', file], {allowFail: true})).ok;
      text = tracked
        ? (await git(top, ['diff', '--no-color', 'HEAD', '--', file], {allowFail: true})).stdout
        : (await git(top, ['diff', '--no-color', '--no-index', '--', process.platform === 'win32' ? 'NUL' : '/dev/null', file], {allowFail: true})).stdout.replace(/^diff --git a\/\S+ b\//m, `diff --git a/${file} b/`);
    } else {
      const hasHead = (await git(top, ['rev-parse', '--verify', 'HEAD'], {allowFail: true})).ok;
      text = (await git(top, ['diff', '--no-color', ...(hasHead ? ['HEAD'] : ['--cached'])], {allowFail: true})).stdout;
    }
    return text.length > MAX_DIFF ? {text: text.slice(0, MAX_DIFF), truncated: true} : {text, truncated: false};
  }
  async discard(dir, file) {
    const top = await this.root(dir);
    if (!top || !validPath(file)) throw new Error('Invalid file.');
    const tracked = (await git(top, ['ls-files', '--error-unmatch', '--', file], {allowFail: true})).ok;
    const inHead = (await git(top, ['cat-file', '-e', `HEAD:${file.replace(/\\/g, '/')}`], {allowFail: true})).ok;
    if (inHead) await git(top, ['restore', '--staged', '--worktree', '--source=HEAD', '--', file]);
    else {
      if (tracked) await git(top, ['rm', '--cached', '-q', '--', file]);
      const full = path.resolve(top, file);
      if (!full.startsWith(top + path.sep)) throw new Error('Invalid file.');
      await fsp.rm(full, {force: true});
    }
    return {discarded: file};
  }
  async commit(dir, {message, files} = {}) {
    const top = await this.root(dir);
    if (!top) throw new Error('The workspace is not a Git repository.');
    message = typeof message === 'string' ? message.trim() : '';
    if (!message) throw new Error('Write a commit message.');
    if (message.length > 20000) throw new Error('That commit message is too long.');
    if (Array.isArray(files) && files.length) {
      if (!files.every(validPath)) throw new Error('Invalid file.');
      await git(top, ['add', '-A', '--', ...files]);
    } else await git(top, ['add', '-A']);
    const r = await git(top, [...(await identity(top)), 'commit', '-q', '-F', '-'], {allowFail: true, input: message});
    if (!r.ok) throw new Error(/nothing to commit/.test(r.stdout + r.stderr) ? 'There is nothing to commit.' : lastLines(r.stderr || r.stdout));
    return {committed: true, hash: (await git(top, ['rev-parse', '--short', 'HEAD'])).stdout.trim()};
  }
  async pull(dir) {
    const top = await this.root(dir);
    const r = await git(top, ['pull', '--ff-only'], {allowFail: true, timeout: 120000});
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Pull failed.');
    return {pulled: true, output: lastLines(r.stdout || r.stderr)};
  }
  async push(dir) {
    const st = await this.status(dir);
    if (!st.repo) throw new Error('The workspace is not a Git repository.');
    if (st.detached) throw new Error('Check out a branch before pushing.');
    if (!st.remote) throw new Error('This repository has no "origin" remote to push to.');
    const r = await git(st.root, st.upstream ? ['push'] : ['push', '-u', 'origin', st.branch], {allowFail: true, timeout: 180000});
    if (!r.ok) {
      const why = lastLines(r.stderr);
      if (/403|denied|Authentication failed|could not read Username/i.test(why)) throw new Error(`GitHub refused the push with the sign-in Git uses on this computer. ${why}`);
      throw new Error(why || 'Push failed.');
    }
    return {pushed: true, branch: st.branch, output: lastLines(r.stderr || r.stdout)};
  }
  async createPr(dir, {title, body, draft} = {}) {
    const st = await this.status(dir);
    if (!st.repo) throw new Error('The workspace is not a Git repository.');
    title = typeof title === 'string' ? title.trim() : '';
    if (!title) throw new Error('Write a title for the pull request.');
    if (!st.upstream || st.ahead) throw new Error('Push the branch first.');
    const args = ['pr', 'create', '--title', title.slice(0, 250), '--body', typeof body === 'string' ? body.slice(0, 60000) : '', '--head', st.branch];
    if (draft) args.push('--draft');
    const r = await gh(st.root, args, 120000);
    if (r.missing) throw new Error('Creating pull requests needs the GitHub CLI (gh). Install it and run gh auth login.');
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Could not create the pull request.');
    const url = (r.stdout.match(/https:\/\/\S+/) || [''])[0];
    return {created: true, url};
  }
}

module.exports = {GitPanel, validPath};
