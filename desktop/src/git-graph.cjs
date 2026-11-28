'use strict';
// History tools for the workspace's Git repository: a commit graph with
// branches, tags, stashes and worktrees laid out in lanes; commit details;
// blame and file/line history; branch, tag, cherry-pick, revert and stash
// actions; a visual interactive rebase; undo of the last Git action from the
// reflog; worktrees linked to agent sessions; patches shared without
// pushing; and AI explanations and PR drafts through the signed-in accounts.
//
// Every command runs `git` (or `gh`) with arguments, never a shell. Refs and
// paths from the renderer are validated so nothing can be read as an option.
// Nothing here pushes. Uploading a patch to a secret gist needs an explicit
// consent value from the person's confirmation dialog.
const {execFile} = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const fsp = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const {git, identity} = require('./worktrees.cjs');
const {validPath} = require('./git-panel.cjs');

const US = '\x1f', RS = '\x1e';
const MAX_GRAPH = 2000, MAX_PATCH = 400 * 1024, MAX_BLAME_LINES = 20000, MAX_AI_INPUT = 120000;
const GIST_CONSENT = 'upload-secret-gist';
const SAFE_REF = /^(?!-)(?!.*\.\.)(?!.*[\s~^:?*[\\\x00-\x1f\x7f])(?!.*@\{)[^\s]{1,250}$/;
const HASH = /^[0-9a-f]{4,64}$/i;
const samePath = (a, b) => !!a && !!b && (process.platform === 'win32' ? path.resolve(a).toLowerCase() === path.resolve(b).toLowerCase() : path.resolve(a) === path.resolve(b));
const lastLines = text => String(text || '').trim().split('\n').slice(-4).join(' ').slice(0, 500);

// A branch, tag or commit name the person picked. Rejects anything git could
// read as an option or a revision expression.
function validRef(ref) {
  return typeof ref === 'string' && (HASH.test(ref) || SAFE_REF.test(ref)) && !ref.endsWith('.lock') && !ref.endsWith('/') && !ref.endsWith('.');
}
function needRef(ref, what = 'commit') { if (!validRef(ref)) throw new Error(`Invalid ${what}.`); return ref; }
function needPath(file) { if (!validPath(file)) throw new Error('Invalid file.'); return file.replace(/\\/g, '/'); }
function int(value, fallback, min, max) { const n = Number(value); return Number.isSafeInteger(n) ? Math.min(max, Math.max(min, n)) : fallback; }

// "Fix parser (#42)" or "Merge pull request #42 from …" → 42.
function prFromSubject(subject) {
  const s = String(subject || '');
  const m = /^Merge pull request #(\d+)\b/.exec(s) || /\(#(\d+)\)\s*$/.exec(s);
  return m ? Number(m[1]) : 0;
}

function runGh(cwd, args, {timeout = 60000, input} = {}) {
  return new Promise(resolve => {
    const child = execFile('gh', args, {cwd, timeout, windowsHide: true, maxBuffer: 16 * 1024 * 1024, env: {...process.env, GH_PROMPT_DISABLED: '1', NO_COLOR: '1'}}, (error, stdout, stderr) => {
      resolve({ok: !error, missing: error?.code === 'ENOENT', stdout: String(stdout || ''), stderr: String(stderr || error?.message || '')});
    });
    child.stdin.on('error', () => {});
    if (input !== undefined) child.stdin.end(input); else child.stdin.end();
  });
}

// "HEAD -> main, origin/main, tag: v1.0, feature" → typed refs.
function parseRefs(decoration, remotes) {
  const out = [];
  for (let part of String(decoration || '').split(', ')) {
    part = part.trim();
    if (!part) continue;
    if (part.startsWith('HEAD -> ')) { out.push({type: 'head', name: 'HEAD'}); out.push({type: 'branch', name: part.slice(8), current: true}); }
    else if (part === 'HEAD') out.push({type: 'head', name: 'HEAD'});
    else if (part.startsWith('tag: ')) out.push({type: 'tag', name: part.slice(5)});
    else if (remotes.some(r => part.startsWith(`${r}/`))) { if (!part.endsWith('/HEAD')) out.push({type: 'remote', name: part}); }
    else out.push({type: 'branch', name: part});
  }
  return out;
}

// Lays commits (children before parents) out in lanes. Each row says which
// lanes pass straight through, which lanes end in its node from above, and
// which lanes leave its node downward to its parents. The renderer draws
// those three kinds of line; it needs no other graph logic.
function layoutLanes(commits) {
  const lanes = [];
  let width = 0;
  for (const c of commits) {
    const into = [];
    lanes.forEach((h, i) => { if (h === c.hash) into.push(i); });
    let col = into.length ? into[0] : lanes.indexOf(null);
    if (col < 0) col = lanes.length;
    const pass = [];
    lanes.forEach((h, i) => { if (h && h !== c.hash) pass.push(i); });
    for (const i of into) lanes[i] = null;
    const out = [];
    c.parents.forEach((p, n) => {
      if (n === 0) { lanes[col] = p; out.push(col); return; }
      let at = lanes.indexOf(p);
      if (at < 0) { at = lanes.indexOf(null); if (at < 0) at = lanes.length; lanes[at] = p; }
      out.push(at);
    });
    if (!c.parents.length && lanes[col] === undefined) lanes[col] = null;
    while (lanes.length && lanes[lanes.length - 1] == null) lanes.pop();
    c.col = col; c.into = into; c.pass = pass; c.out = out;
    width = Math.max(width, col + 1, ...pass.map(i => i + 1), ...out.map(i => i + 1));
  }
  return width;
}

class GitGraph {
  constructor({oneShot = null, gh = runGh, patchesDir = path.join(os.tmpdir(), 'overkill-patches'), worktreesDir = path.join(os.tmpdir(), 'overkill-worktrees'), helperDir = null, nodePath = process.execPath} = {}) {
    this.oneShot = oneShot; this.gh = gh; this.patchesDir = patchesDir; this.worktreesDir = worktreesDir;
    this.helperDir = helperDir || path.join(os.tmpdir(), 'overkill-git-helpers'); this.nodePath = nodePath;
  }
  async root(dir) {
    if (!dir) throw new Error('Choose a workspace first.');
    const r = await git(dir, ['rev-parse', '--show-toplevel'], {allowFail: true});
    if (!r.ok) throw new Error('The workspace is not a Git repository.');
    return path.resolve(r.stdout.trim());
  }
  async hasHead(top) { return (await git(top, ['rev-parse', '--verify', '-q', 'HEAD'], {allowFail: true})).ok; }
  async currentBranch(top) {
    const r = await git(top, ['symbolic-ref', '-q', '--short', 'HEAD'], {allowFail: true});
    return r.ok ? r.stdout.trim() : '';
  }
  async dirty(top, {untracked = false} = {}) {
    const r = await git(top, ['status', '--porcelain', `--untracked-files=${untracked ? 'all' : 'no'}`]);
    return r.stdout.split('\n').filter(Boolean).length;
  }
  async needClean(top, what) {
    const n = await this.dirty(top);
    if (n) throw new Error(`Commit or stash your ${n} uncommitted change${n === 1 ? '' : 's'} before ${what}.`);
  }
  async inProgress(top) {
    const gitDir = path.resolve(top, (await git(top, ['rev-parse', '--git-dir'])).stdout.trim());
    for (const [file, what] of [['rebase-merge', 'rebase'], ['rebase-apply', 'rebase'], ['MERGE_HEAD', 'merge'], ['CHERRY_PICK_HEAD', 'cherry-pick'], ['REVERT_HEAD', 'revert']]) {
      if (fs.existsSync(path.join(gitDir, file))) return what;
    }
    return '';
  }
  async conflicts(top) { return (await git(top, ['diff', '--name-only', '--diff-filter=U'], {allowFail: true})).stdout.split('\n').filter(Boolean); }

  // ------------------------------------------------------------ graph --
  async graph(dir, input = {}) {
    const top = await this.root(dir);
    const limit = int(input.limit, 300, 1, MAX_GRAPH);
    const empty = {root: top, head: {branch: await this.currentBranch(top), hash: '', detached: false}, commits: [], width: 0, worktrees: [], stashes: [], truncated: false, busy: await this.inProgress(top)};
    if (!(await this.hasHead(top))) return empty;
    const remotes = (await git(top, ['remote'], {allowFail: true})).stdout.split('\n').map(s => s.trim()).filter(Boolean);
    const scope = input.all === false ? ['HEAD'] : ['--exclude=refs/stash', '--exclude=refs/overkill/*', '--all'];
    const r = await git(top, ['log', '--date-order', `--max-count=${limit + 1}`, `--format=${['%H', '%P', '%an', '%ae', '%at', '%s', '%D'].join('%x1f')}%x1e`, ...scope]);
    const commits = r.stdout.split(RS).map(s => s.replace(/^\n/, '')).filter(Boolean).map(line => {
      const [hash, parents, author, email, time, subject, refs] = line.split(US);
      return {hash, short: hash.slice(0, 7), parents: parents ? parents.split(' ') : [], author, email, time: Number(time), subject, refs: parseRefs(refs, remotes), pr: prFromSubject(subject)};
    });
    const truncated = commits.length > limit;
    if (truncated) commits.length = limit;
    const byHash = new Map(commits.map(c => [c.hash, c]));
    const worktrees = await this.worktreeEntries(top);
    for (const w of worktrees) if (!w.current && w.head && byHash.has(w.head)) byHash.get(w.head).refs.push({type: 'worktree', name: path.basename(w.path), path: w.path});
    const stashes = await this.stashes(top);
    for (const s of stashes) if (byHash.has(s.base)) byHash.get(s.base).refs.push({type: 'stash', name: s.ref});
    const width = layoutLanes(commits);
    const head = (await git(top, ['rev-parse', 'HEAD'])).stdout.trim();
    const branch = await this.currentBranch(top);
    return {root: top, head: {branch, hash: head, detached: !branch}, commits, width, worktrees, stashes, truncated, busy: await this.inProgress(top)};
  }

  async show(dir, input = {}) {
    const top = await this.root(dir);
    const rev = needRef(input.hash);
    const meta = await git(top, ['show', '-s', `--format=${['%H', '%P', '%an', '%ae', '%at', '%cn', '%ct', '%D', '%B'].join('%x1f')}`, rev, '--'], {allowFail: true});
    if (!meta.ok) throw new Error('That commit is not in this repository.');
    const [hash, parents, author, email, time, committer, ctime, refs, ...body] = meta.stdout.split(US);
    const message = body.join(US).trim();
    const ps = parents ? parents.trim().split(' ').filter(Boolean) : [];
    const range = ps.length ? [ps[0], hash] : null;
    const diffArgs = rest => range ? ['diff', '-M', '--no-color', ...rest, range[0], range[1], '--'] : ['diff-tree', '-r', '--root', '-M', '--no-commit-id', '--no-color', ...rest, hash, '--'];
    const status = (await git(top, diffArgs(['--name-status']))).stdout.split('\n').filter(Boolean);
    const numstat = (await git(top, diffArgs(['--numstat']))).stdout.split('\n').filter(Boolean);
    const files = status.map((line, i) => {
      const f = line.split('\t'), n = (numstat[i] || '').split('\t');
      return {status: f[0][0], path: f[f.length - 1], from: f.length > 2 ? f[1] : '', added: n[0] === '-' ? null : Number(n[0]), deleted: n[1] === '-' ? null : Number(n[1])};
    });
    let patch = (await git(top, diffArgs(['-p', '--stat=120']))).stdout;
    const truncated = patch.length > MAX_PATCH;
    if (truncated) patch = patch.slice(0, MAX_PATCH);
    const subject = message.split('\n')[0];
    return {hash, short: hash.slice(0, 7), parents: ps, author, email, time: Number(time), committer, committerTime: Number(ctime), refs: refs.trim(), message, subject, pr: prFromSubject(subject), files, patch, truncated};
  }

  async fileHistory(dir, input = {}) {
    const top = await this.root(dir);
    const file = needPath(input.path);
    const limit = int(input.limit, 100, 1, 500);
    const start = int(input.start, 0, 0, 1e7), end = int(input.end, 0, 0, 1e7);
    const fmt = `--format=%x1e${['%H', '%an', '%ae', '%at', '%s'].join('%x1f')}%x1f`;
    const args = start && end ? ['log', `--max-count=${limit}`, fmt, `-L${Math.min(start, end)},${Math.max(start, end)}:${file}`] : ['log', '--follow', '-M', `--max-count=${limit}`, fmt, '--name-only', '--', file];
    const r = await git(top, args, {allowFail: true, timeout: 120000});
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Could not read the history of that file.');
    const commits = r.stdout.split(RS).filter(s => s.trim()).map(chunk => {
      const [hash, author, email, time, subject, rest = ''] = chunk.split(US);
      const pathThen = start && end ? file : (rest.split('\n').map(s => s.trim()).filter(Boolean)[0] || file);
      return {hash, short: hash.slice(0, 7), author, email, time: Number(time), subject, pr: prFromSubject(subject), path: pathThen};
    });
    return {root: top, path: file, start: start && end ? Math.min(start, end) : 0, end: start && end ? Math.max(start, end) : 0, commits};
  }

  async blame(dir, input = {}) {
    const top = await this.root(dir);
    const file = needPath(input.path);
    const rev = input.rev ? needRef(input.rev) : '';
    const r = await git(top, ['blame', '--porcelain', '-w', ...(rev ? [rev] : []), '--', file], {allowFail: true, timeout: 120000});
    if (!r.ok) throw new Error(/no such path|not exist|no such ref/i.test(r.stderr) ? 'That file is not committed yet, so it has no history.' : lastLines(r.stderr) || 'Blame failed.');
    const commits = {}, lines = [];
    const rows = r.stdout.split('\n');
    let cur = null;
    for (let i = 0; i < rows.length && lines.length < MAX_BLAME_LINES; i++) {
      const row = rows[i];
      const head = /^([0-9a-f]{40}) (\d+) (\d+)/.exec(row);
      if (head) {
        cur = head[1];
        if (!commits[cur]) commits[cur] = {hash: cur, short: cur.slice(0, 7), author: '', email: '', time: 0, summary: '', uncommitted: /^0+$/.test(cur)};
        const line = Number(head[3]);
        for (i++; i < rows.length && !rows[i].startsWith('\t'); i++) {
          const m = /^(\S+) ?(.*)$/.exec(rows[i]);
          if (!m) continue;
          const c = commits[cur];
          if (m[1] === 'author') c.author = m[2];
          else if (m[1] === 'author-mail') c.email = m[2].replace(/^<|>$/g, '');
          else if (m[1] === 'author-time') c.time = Number(m[2]);
          else if (m[1] === 'summary') { c.summary = m[2]; c.pr = prFromSubject(m[2]); }
        }
        lines.push({line, hash: cur, text: (rows[i] || '').slice(1)});
      }
    }
    return {root: top, path: file, rev, commits, lines, truncated: lines.length >= MAX_BLAME_LINES};
  }

  // The PRs GitHub links to a commit (through gh), falling back to the
  // number in the commit subject.
  async prForCommit(dir, input = {}) {
    const top = await this.root(dir);
    const hash = needRef(input.hash);
    if (!HASH.test(hash)) throw new Error('Invalid commit.');
    const full = (await git(top, ['rev-parse', '--verify', `${hash}^{commit}`])).stdout.trim();
    const r = await this.gh(top, ['api', `repos/{owner}/{repo}/commits/${full}/pulls`, '--jq', '[.[] | {number, title, url: .html_url, state, merged: (.merged_at != null)}]'], {timeout: 30000});
    if (r.ok) { try { const list = JSON.parse(r.stdout || '[]'); if (Array.isArray(list)) return {hash: full, prs: list.slice(0, 10), source: 'github'}; } catch {} }
    const subject = (await git(top, ['show', '-s', '--format=%s', full])).stdout.trim();
    const n = prFromSubject(subject);
    return {hash: full, prs: n ? [{number: n, title: '', url: '', state: ''}] : [], source: n ? 'subject' : 'none', error: r.ok ? '' : r.missing ? 'GitHub CLI (gh) is not installed.' : lastLines(r.stderr)};
  }

  // ---------------------------------------------------------- branches --
  async branches(dir) {
    const top = await this.root(dir);
    const r = await git(top, ['for-each-ref', `--format=${['%(refname)', '%(objectname)', '%(upstream:short)', '%(upstream:track)', '%(committerdate:unix)', '%(subject)', '%(HEAD)'].join('%1f')}`, 'refs/heads', 'refs/remotes', 'refs/tags']);
    const out = {local: [], remote: [], tags: []};
    for (const line of r.stdout.split('\n').filter(Boolean)) {
      const [ref, hash, upstream, track, time, subject, head] = line.split(US);
      const ahead = Number(/ahead (\d+)/.exec(track)?.[1] || 0), behind = Number(/behind (\d+)/.exec(track)?.[1] || 0);
      const item = {hash, short: hash.slice(0, 7), time: Number(time), subject};
      if (ref.startsWith('refs/heads/')) out.local.push({...item, name: ref.slice(11), upstream, ahead, behind, gone: /gone/.test(track), current: head === '*'});
      else if (ref.startsWith('refs/remotes/')) { if (!ref.endsWith('/HEAD')) out.remote.push({...item, name: ref.slice(13)}); }
      else out.tags.push({...item, name: ref.slice(10)});
    }
    out.local.sort((a, b) => b.current - a.current || b.time - a.time);
    out.remote.sort((a, b) => b.time - a.time);
    out.tags.sort((a, b) => b.time - a.time);
    return out;
  }
  async checkRefName(top, name, kind = 'branch') {
    if (typeof name !== 'string' || !name.trim() || name.startsWith('-')) throw new Error(`Name the ${kind}.`);
    const r = await git(top, ['check-ref-format', kind === 'branch' ? '--branch' : '--normalize', kind === 'branch' ? name : `refs/tags/${name}`], {allowFail: true});
    if (!r.ok) throw new Error(`"${name}" is not a valid ${kind} name.`);
    return name.trim();
  }
  async checkout(dir, input = {}) {
    const top = await this.root(dir);
    const name = needRef(input.branch, 'branch');
    const remote = input.remote === true;
    const local = remote ? name.replace(/^[^/]+\//, '') : name;
    const exists = (await git(top, ['show-ref', '--verify', '-q', `refs/heads/${local}`], {allowFail: true})).ok;
    const args = remote && !exists ? ['switch', '--track', '-c', local, name] : ['switch', local];
    const r = await git(top, args, {allowFail: true});
    if (!r.ok) throw new Error(lastLines(r.stderr) || `Could not switch to ${local}.`);
    return {branch: local};
  }
  async createBranch(dir, input = {}) {
    const top = await this.root(dir);
    const name = await this.checkRefName(top, input.name);
    const at = input.at ? needRef(input.at) : 'HEAD';
    const r = await git(top, input.checkout ? ['switch', '-c', name, at] : ['branch', name, at], {allowFail: true});
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Could not create the branch.');
    return {branch: name, checkedOut: !!input.checkout};
  }
  async deleteBranch(dir, input = {}) {
    const top = await this.root(dir);
    const name = needRef(input.name, 'branch');
    if (name === await this.currentBranch(top)) throw new Error('You cannot delete the branch you are on. Switch to another branch first.');
    const tip = (await git(top, ['rev-parse', '--verify', '-q', `refs/heads/${name}`], {allowFail: true})).stdout.trim();
    if (!tip) throw new Error(`There is no local branch ${name}.`);
    const r = await git(top, ['branch', input.force === true ? '-D' : '-d', name], {allowFail: true});
    if (!r.ok) {
      if (/not fully merged/.test(r.stderr)) { const e = new Error(`${name} has commits that are not merged anywhere. Delete it anyway to drop them (its tip ${tip.slice(0, 7)} stays recoverable from the reflog for a while).`); e.code = 'unmerged'; throw e; }
      throw new Error(lastLines(r.stderr));
    }
    return {deleted: name, tip};
  }
  async createTag(dir, input = {}) {
    const top = await this.root(dir);
    const name = await this.checkRefName(top, input.name, 'tag');
    const at = input.at ? needRef(input.at) : 'HEAD';
    const message = typeof input.message === 'string' ? input.message.trim().slice(0, 5000) : '';
    const r = await git(top, [...(message ? [...(await identity(top)), 'tag', '-a', name, '-F', '-', at] : ['tag', name, at])], {allowFail: true, input: message || undefined});
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Could not create the tag.');
    return {tag: name};
  }
  async deleteTag(dir, input = {}) {
    const top = await this.root(dir);
    const name = needRef(input.name, 'tag');
    const r = await git(top, ['tag', '-d', name], {allowFail: true});
    if (!r.ok) throw new Error(lastLines(r.stderr));
    return {deleted: name};
  }

  // Cherry-pick and revert run on a clean checkout and abort themselves on a
  // conflict, so a failed attempt leaves the repository exactly as it was.
  async cherryPick(dir, input = {}) {
    const top = await this.root(dir);
    const hashes = Array.isArray(input.hashes) ? input.hashes : [input.hash];
    if (!hashes.length || hashes.length > 50) throw new Error('Pick between 1 and 50 commits.');
    hashes.forEach(h => needRef(h));
    await this.needClean(top, 'cherry-picking');
    const busy = await this.inProgress(top);
    if (busy) throw new Error(`A ${busy} is in progress. Finish or abort it first.`);
    const merges = [];
    for (const h of hashes) if ((await git(top, ['rev-list', '--parents', '-n', '1', h])).stdout.trim().split(' ').length > 2) merges.push(h);
    const r = await git(top, [...(await identity(top)), 'cherry-pick', ...(merges.length ? ['-m', '1'] : []), ...hashes], {allowFail: true, timeout: 120000});
    if (!r.ok) {
      const files = await this.conflicts(top);
      await git(top, ['cherry-pick', '--abort'], {allowFail: true});
      if (files.length) { const e = new Error(`Cherry-pick stopped on conflicts in ${files.slice(0, 5).join(', ')}${files.length > 5 ? ' …' : ''}. Nothing was changed.`); e.code = 'conflict'; e.files = files; throw e; }
      throw new Error(lastLines(r.stderr) || 'Cherry-pick failed. Nothing was changed.');
    }
    return {picked: hashes.length, head: (await git(top, ['rev-parse', '--short', 'HEAD'])).stdout.trim()};
  }
  async revert(dir, input = {}) {
    const top = await this.root(dir);
    const hash = needRef(input.hash);
    await this.needClean(top, 'reverting');
    const merge = (await git(top, ['rev-list', '--parents', '-n', '1', hash])).stdout.trim().split(' ').length > 2;
    const r = await git(top, [...(await identity(top)), 'revert', '--no-edit', ...(merge ? ['-m', '1'] : []), hash], {allowFail: true, timeout: 120000});
    if (!r.ok) {
      const files = await this.conflicts(top);
      await git(top, ['revert', '--abort'], {allowFail: true});
      if (files.length) { const e = new Error(`Revert stopped on conflicts in ${files.slice(0, 5).join(', ')}. Nothing was changed.`); e.code = 'conflict'; e.files = files; throw e; }
      throw new Error(lastLines(r.stderr) || 'Revert failed. Nothing was changed.');
    }
    return {reverted: hash, head: (await git(top, ['rev-parse', '--short', 'HEAD'])).stdout.trim()};
  }
  // Soft, mixed and keep only: none of them can throw away uncommitted work.
  async reset(dir, input = {}) {
    const top = await this.root(dir);
    const to = needRef(input.to);
    const mode = ['soft', 'mixed', 'keep'].includes(input.mode) ? input.mode : 'keep';
    const r = await git(top, ['reset', `--${mode}`, to], {allowFail: true});
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Reset failed.');
    return {reset: to, mode};
  }

  // ------------------------------------------------------------ stashes --
  async stashes(dir) {
    const top = await this.root(dir);
    const r = await git(top, ['stash', 'list', `--format=${['%H', '%P', '%gd', '%gs', '%at'].join('%x1f')}`], {allowFail: true});
    return r.stdout.split('\n').filter(Boolean).map((line, index) => {
      const [hash, parents, ref, subject, time] = line.split(US);
      const branch = /^(?:WIP on|On) ([^:]+):/.exec(subject)?.[1] || '';
      return {index, ref, hash, base: parents.split(' ')[0], message: subject.replace(/^(?:WIP on|On) [^:]+: /, ''), branch, time: Number(time)};
    });
  }
  async stashPush(dir, input = {}) {
    const top = await this.root(dir);
    if (!(await this.dirty(top, {untracked: input.untracked === true}))) throw new Error('There is nothing to stash.');
    const message = typeof input.message === 'string' ? input.message.trim().replace(/\s+/g, ' ').slice(0, 200) : '';
    const paths = Array.isArray(input.paths) ? input.paths.map(needPath) : [];
    const r = await git(top, ['stash', 'push', ...(input.untracked === true ? ['--include-untracked'] : []), ...(message ? ['-m', message] : []), ...(paths.length ? ['--', ...paths] : [])], {allowFail: true});
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Could not stash.');
    return {stashed: true, stash: (await this.stashes(top))[0] || null};
  }
  async stashRef(top, input) {
    const index = int(input.index, -1, 0, 10000);
    const list = await this.stashes(top);
    const s = list[index];
    if (!s) throw new Error('That stash is gone.');
    if (input.hash && input.hash !== s.hash) throw new Error('The stash list changed. Refresh and try again.');
    return s;
  }
  async stashApply(dir, input = {}) {
    const top = await this.root(dir);
    const s = await this.stashRef(top, input);
    const r = await git(top, ['stash', input.pop === true ? 'pop' : 'apply', '--index', s.ref], {allowFail: true});
    if (!r.ok) {
      const files = await this.conflicts(top);
      if (files.length) return {applied: true, conflicts: files, kept: true, message: `Applied with conflicts in ${files.join(', ')}. The stash was kept.`};
      throw new Error(lastLines(r.stderr) || 'Could not apply the stash.');
    }
    return {applied: true, popped: input.pop === true, conflicts: []};
  }
  async stashDrop(dir, input = {}) {
    const top = await this.root(dir);
    const s = await this.stashRef(top, input);
    await git(top, ['stash', 'drop', s.ref]);
    return {dropped: s.ref, hash: s.hash, recover: `git stash apply ${s.hash}`};
  }
  async stashShow(dir, input = {}) {
    const top = await this.root(dir);
    const s = await this.stashRef(top, input);
    let text = (await git(top, ['stash', 'show', '-p', '--stat', '--include-untracked', s.ref], {allowFail: true})).stdout;
    if (!text) text = (await git(top, ['stash', 'show', '-p', '--stat', s.ref], {allowFail: true})).stdout;
    return {stash: s, patch: text.slice(0, MAX_PATCH), truncated: text.length > MAX_PATCH};
  }

  // --------------------------------------------------------------- undo --
  // The last thing Git did to HEAD or the current branch, read from the
  // reflog, and how it would be undone. Undoing a commit or an amend keeps
  // the changes staged; merges, cherry-picks, rebases, resets, pulls and
  // reverts go back with `reset --keep`, which refuses to touch uncommitted
  // work. Undo writes its own reflog entry, so undoing again redoes.
  async lastAction(dir) {
    const top = await this.root(dir);
    if (!(await this.hasHead(top))) return {available: false, reason: 'There are no commits yet.'};
    const busy = await this.inProgress(top);
    if (busy) return {available: false, reason: `A ${busy} is in progress. Finish or abort it first.`};
    const headLog = (await git(top, ['reflog', 'show', '-n', '1', `--format=%H${US}%gs`, 'HEAD', '--'], {allowFail: true})).stdout.trim();
    if (!headLog) return {available: false, reason: 'Git has no record of a recent action here.'};
    const [headHash, headSubject] = headLog.split(US);
    const co = /^checkout: moving from (.+) to (.+)$/.exec(headSubject);
    if (co) {
      const from = co[1];
      if (!validRef(from)) return {available: false, reason: 'The previous checkout cannot be undone from here.'};
      return {available: true, kind: 'checkout', description: `Switched from ${from} to ${co[2]}`, undo: `Switch back to ${from}`, target: from, expect: headHash, commits: []};
    }
    const branch = await this.currentBranch(top);
    const ref = branch ? `refs/heads/${branch}` : 'HEAD';
    const log = (await git(top, ['reflog', 'show', '-n', '2', `--format=%H${US}%gs`, ref, '--'], {allowFail: true})).stdout.split('\n').filter(Boolean).map(l => l.split(US));
    if (log.length < 2) return {available: false, reason: branch ? `${branch} has no earlier position to go back to.` : 'Nothing to undo.'};
    const [[now, subject], [before]] = log;
    if (now !== headHash) return {available: false, reason: 'The branch and HEAD disagree; refresh and try again.'};
    const kind = /^commit \(amend\)/.test(subject) ? 'amend' : /^commit \(initial\)/.test(subject) ? 'initial' : /^commit/.test(subject) ? 'commit'
      : /^merge/.test(subject) ? 'merge' : /^cherry-pick/.test(subject) ? 'cherry-pick' : /^rebase/.test(subject) ? 'rebase' : /^reset/.test(subject) ? 'reset'
      : /^pull/.test(subject) ? 'pull' : /^revert/.test(subject) ? 'revert' : /^branch:/.test(subject) ? 'branch' : 'other';
    if (kind === 'initial' || kind === 'branch') return {available: false, reason: kind === 'initial' ? 'The first commit cannot be undone this way.' : 'The branch was just created; there is nothing to undo on it.'};
    const mode = kind === 'commit' || kind === 'amend' ? 'soft' : 'keep';
    const commits = (await git(top, ['log', '--format=%h %s', '-n', '20', `${before}..${now}`], {allowFail: true})).stdout.split('\n').filter(Boolean);
    const what = {commit: 'Undo the commit and keep its changes staged', amend: 'Go back to the commit before the amend, keeping the amended changes staged', merge: 'Go back to before the merge', 'cherry-pick': 'Remove the cherry-picked commit', rebase: 'Go back to the branch as it was before the rebase', reset: 'Go back to where the branch was before the reset', pull: 'Go back to before the pull', revert: 'Remove the revert commit', other: 'Move the branch back one step in its reflog'}[kind];
    return {available: true, kind, description: subject, undo: what, target: before, expect: now, mode, branch, commits};
  }
  async undo(dir, input = {}) {
    const top = await this.root(dir);
    const last = await this.lastAction(top);
    if (!last.available) throw new Error(last.reason);
    if (input.expect && input.expect !== last.expect) throw new Error('Something else changed the repository since you looked. Check the last action again.');
    if (last.kind === 'checkout') {
      const r = await git(top, ['switch', last.target], {allowFail: true});
      if (!r.ok) {
        const d = await git(top, ['switch', '--detach', last.target], {allowFail: true});
        if (!d.ok) throw new Error(lastLines(r.stderr) || 'Could not switch back.');
      }
      return {undone: 'checkout', now: last.target};
    }
    const r = await git(top, ['reset', `--${last.mode}`, last.target], {allowFail: true});
    if (!r.ok) throw new Error(/would be overwritten|not uptodate|local changes/i.test(r.stderr) ? 'Undo would overwrite uncommitted changes. Commit or stash them first.' : lastLines(r.stderr) || 'Undo failed.');
    return {undone: last.kind, now: (await git(top, ['rev-parse', '--short', 'HEAD'])).stdout.trim(), mode: last.mode};
  }

  // ------------------------------------------------------------- rebase --
  async defaultBase(top) {
    const up = await git(top, ['rev-parse', '--abbrev-ref', '--symbolic-full-name', '@{upstream}'], {allowFail: true});
    if (up.ok && up.stdout.trim()) return up.stdout.trim();
    const originHead = await git(top, ['symbolic-ref', '-q', '--short', 'refs/remotes/origin/HEAD'], {allowFail: true});
    if (originHead.ok && originHead.stdout.trim()) return originHead.stdout.trim();
    const branch = await this.currentBranch(top);
    for (const b of ['main', 'master', 'origin/main', 'origin/master']) {
      if (b === branch) continue;
      if ((await git(top, ['rev-parse', '--verify', '-q', b], {allowFail: true})).ok) return b;
    }
    return '';
  }
  async rebasePlan(dir, input = {}) {
    const top = await this.root(dir);
    const base = input.base ? needRef(input.base, 'base') : await this.defaultBase(top);
    if (!base) throw new Error('Pick the branch or commit to rebase onto.');
    const mb = await git(top, ['merge-base', 'HEAD', base], {allowFail: true});
    if (!mb.ok) throw new Error(`HEAD and ${base} share no history.`);
    const r = await git(top, ['log', '--reverse', `--format=${['%H', '%P', '%an', '%at', '%s', '%B'].join('%x1f')}%x1e`, `${mb.stdout.trim()}..HEAD`]);
    const unpushed = new Set((await git(top, ['rev-list', `${mb.stdout.trim()}..HEAD`, '--not', '--remotes'], {allowFail: true})).stdout.split('\n').filter(Boolean));
    const hasRemotes = !!(await git(top, ['remote'], {allowFail: true})).stdout.trim();
    const commits = r.stdout.split(RS).map(s => s.replace(/^\n/, '')).filter(Boolean).map(line => {
      const [hash, parents, author, time, subject, ...body] = line.split(US);
      return {hash, short: hash.slice(0, 7), author, time: Number(time), subject, message: body.join(US).trim(), merge: parents.split(' ').length > 1, pushed: hasRemotes && !unpushed.has(hash)};
    });
    if (commits.length > 200) throw new Error('More than 200 commits to rebase; pick a closer base.');
    return {root: top, base, mergeBase: mb.stdout.trim(), branch: await this.currentBranch(top), commits};
  }
  async seqEditor() {
    await fsp.mkdir(this.helperDir, {recursive: true});
    const file = path.join(this.helperDir, 'rebase-todo-editor.cjs');
    const body = "'use strict';require('fs').copyFileSync(process.env.OVERKILL_REBASE_TODO, process.argv[process.argv.length - 1]);\n";
    if (!fs.existsSync(file) || fs.readFileSync(file, 'utf8') !== body) await fsp.writeFile(file, body);
    const q = p => `"${p.replace(/\\/g, '/')}"`;
    return `${q(this.nodePath)} ${q(file)}`;
  }
  // steps: [{hash, action: pick|reword|squash|fixup|drop, message?}] in the
  // new order. Squash and fixup fold into the step above; a message on a
  // squash or reword becomes the message of that combined commit.
  async rebaseApply(dir, input = {}) {
    const top = await this.root(dir);
    const plan = await this.rebasePlan(top, {base: input.base});
    if (!plan.branch) throw new Error('Check out a branch before rebasing.');
    const steps = Array.isArray(input.steps) ? input.steps : [];
    const known = new Map(plan.commits.map(c => [c.hash, c]));
    if (steps.length !== known.size || new Set(steps.map(s => s?.hash)).size !== steps.length || !steps.every(s => known.has(s?.hash))) throw new Error('The rebase plan is out of date. Reload it and try again.');
    if (plan.commits.some(c => c.merge)) throw new Error('This range has merge commits, which an interactive rebase would flatten. Pick a base after the last merge.');
    if (input.allowPushed !== true && steps.some(s => known.get(s.hash).pushed && (s.action !== 'pick' || steps.indexOf(s) !== plan.commits.indexOf(known.get(s.hash))))) {
      const e = new Error('Some of these commits are already pushed. Rewriting them means a force push for everyone who has them.'); e.code = 'pushed'; throw e;
    }
    for (const s of steps) {
      if (!['pick', 'reword', 'squash', 'fixup', 'drop'].includes(s.action)) throw new Error(`Unknown rebase action "${s.action}".`);
      if (s.message !== undefined && (typeof s.message !== 'string' || s.message.length > 20000)) throw new Error('Invalid commit message.');
      if (s.action === 'reword' && !String(s.message || '').trim()) throw new Error('Write the new message for each reworded commit.');
    }
    const kept = steps.filter(s => s.action !== 'drop');
    if (!kept.length) throw new Error('Keep at least one commit, or use reset instead.');
    if (kept[0].action === 'squash' || kept[0].action === 'fixup') throw new Error('The first kept commit cannot be squashed into one above it.');
    await this.needClean(top, 'rebasing');
    const busy = await this.inProgress(top);
    if (busy) throw new Error(`A ${busy} is in progress. Finish or abort it first.`);

    const tmp = await fsp.mkdtemp(path.join(os.tmpdir(), 'ok-rebase-'));
    try {
      const ident = await identity(top);
      const lines = [];
      let group = null, n = 0;
      const flush = async () => {
        if (!group) return;
        let msg = group.message;
        if (msg === null && group.squashed.length) msg = [group.head, ...group.squashed].join('\n\n');
        if (msg !== null) {
          const file = path.join(tmp, `msg-${n++}.txt`);
          await fsp.writeFile(file, msg.trim() + '\n');
          const quoted = [...ident.map(a => `'${a.replace(/'/g, `'\\''`)}'`), 'commit', '--amend', '-q', '--allow-empty', '--no-verify', '-F', `'${file.replace(/\\/g, '/')}'`].join(' ');
          lines.push(`exec git ${quoted}`);
        }
        group = null;
      };
      for (const s of steps) {
        const c = known.get(s.hash);
        if (s.action === 'drop') { lines.push(`drop ${c.hash}`); continue; }
        if (s.action === 'squash' || s.action === 'fixup') {
          lines.push(`fixup ${c.hash}`);
          if (s.action === 'squash') group.squashed.push(c.message);
          if (s.message && s.message.trim()) group.message = s.message;
          continue;
        }
        await flush();
        lines.push(`pick ${c.hash}`);
        group = {head: c.message, squashed: [], message: s.action === 'reword' ? s.message : null};
      }
      await flush();
      const todo = path.join(tmp, 'todo');
      await fsp.writeFile(todo, lines.join('\n') + '\n');
      const before = (await git(top, ['rev-parse', 'HEAD'])).stdout.trim();
      await git(top, ['update-ref', '-m', 'overkill: before rebase', 'refs/overkill/rebase-backup', before]);
      const env = {GIT_SEQUENCE_EDITOR: await this.seqEditor(), GIT_EDITOR: ':', OVERKILL_REBASE_TODO: todo, ELECTRON_RUN_AS_NODE: '1'};
      const r = await gitEnv(top, ['rebase', '-i', '--no-autosquash', '--no-update-refs', plan.mergeBase], env, 180000);
      if (!r.ok) {
        const files = await this.conflicts(top);
        if (await this.inProgress(top)) await git(top, ['rebase', '--abort'], {allowFail: true});
        const e = new Error(files.length ? `The rebase stopped on conflicts in ${files.slice(0, 5).join(', ')}. It was aborted; nothing changed.` : `The rebase failed and was aborted; nothing changed. ${lastLines(r.stderr || r.stdout)}`);
        e.code = files.length ? 'conflict' : 'failed'; e.files = files; throw e;
      }
      const after = (await git(top, ['rev-parse', 'HEAD'])).stdout.trim();
      return {rebased: true, before, after, branch: plan.branch, commits: (await git(top, ['rev-list', '--count', `${plan.mergeBase}..HEAD`])).stdout.trim() * 1};
    } finally { await fsp.rm(tmp, {recursive: true, force: true}).catch(() => {}); }
  }

  // ---------------------------------------------------------- worktrees --
  async worktreeEntries(top) {
    const r = await git(top, ['worktree', 'list', '--porcelain'], {allowFail: true});
    const list = [];
    let cur = null;
    for (const line of r.stdout.split('\n')) {
      if (line.startsWith('worktree ')) { cur = {path: path.resolve(line.slice(9)), head: '', branch: '', detached: false, locked: false, prunable: false, bare: false}; list.push(cur); }
      else if (!cur) continue;
      else if (line.startsWith('HEAD ')) cur.head = line.slice(5);
      else if (line.startsWith('branch ')) cur.branch = line.slice(7).replace(/^refs\/heads\//, '');
      else if (line === 'detached') cur.detached = true;
      else if (line.startsWith('locked')) cur.locked = true;
      else if (line.startsWith('prunable')) cur.prunable = true;
      else if (line === 'bare') cur.bare = true;
    }
    list.forEach((w, i) => { w.main = i === 0; w.current = samePath(w.path, top); });
    return list;
  }
  async worktrees(dir, {sessions = []} = {}) {
    const top = await this.root(dir);
    const list = await this.worktreeEntries(top);
    const same = samePath;
    const base = await this.defaultBase(top);
    for (const w of list) {
      w.sessions = sessions.filter(s => same(s.workspace, w.path) || same(s.worktree?.path, w.path)).map(s => ({id: s.id, account: s.account, status: s.status}));
      if (w.prunable || w.bare || !fs.existsSync(w.path)) { w.missing = !w.bare; w.changed = []; continue; }
      const st = await git(w.path, ['status', '--porcelain', '--untracked-files=all'], {allowFail: true});
      const files = st.stdout.split('\n').filter(Boolean).map(l => l.slice(3));
      w.dirty = files.length; w.changed = files.slice(0, 20);
      if (base && w.head) {
        const c = await git(top, ['rev-list', '--left-right', '--count', `${base}...${w.head}`], {allowFail: true});
        const [behind, ahead] = c.stdout.trim().split(/\s+/).map(Number);
        w.ahead = ahead || 0; w.behind = behind || 0; w.base = base;
      }
    }
    // Files changed in more than one worktree: a likely conflict later.
    const seen = new Map();
    for (const w of list) for (const f of w.changed || []) seen.set(f, [...(seen.get(f) || []), w.path]);
    const overlaps = [...seen].filter(([, ws]) => ws.length > 1).map(([file, ws]) => ({file, worktrees: ws}));
    return {root: top, worktrees: list, overlaps};
  }
  async worktreeFor(top, wtPath) {
    if (typeof wtPath !== 'string' || !path.isAbsolute(wtPath)) throw new Error('Invalid worktree.');
    const list = await this.worktreeEntries(top);
    const w = list.find(x => samePath(x.path, wtPath));
    if (!w) throw new Error('That folder is not a worktree of this repository.');
    return w;
  }
  async worktreeAdd(dir, input = {}) {
    const top = await this.root(dir);
    const existing = input.branch ? needRef(input.branch, 'branch') : '';
    const fresh = input.newBranch ? await this.checkRefName(top, input.newBranch) : '';
    if (!existing && !fresh) throw new Error('Pick a branch or name a new one.');
    const base = input.base ? needRef(input.base) : 'HEAD';
    const name = `${path.basename(top)}-${(fresh || existing).replace(/[^\w.-]+/g, '-').slice(0, 40)}-${crypto.randomBytes(2).toString('hex')}`;
    await fsp.mkdir(this.worktreesDir, {recursive: true});
    const target = path.join(this.worktreesDir, name);
    const r = await git(top, fresh ? ['worktree', 'add', '-b', fresh, target, base] : ['worktree', 'add', target, existing], {allowFail: true, timeout: 120000});
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Could not add the worktree.');
    return {path: target, branch: fresh || existing};
  }
  async worktreeRemove(dir, input = {}, {sessions = []} = {}) {
    const top = await this.root(dir);
    const w = await this.worktreeFor(top, input.path);
    if (w.main) throw new Error('That is the main checkout; it cannot be removed.');
    if (w.current) throw new Error('That is the folder you are working in.');
    const users = sessions.filter(s => s.status !== 'closed' && [s.workspace, s.worktree?.path].some(p => samePath(p, w.path)));
    if (users.length) throw new Error(`${users[0].account} has a session open in this worktree. End it first.`);
    if (!w.prunable && fs.existsSync(w.path)) {
      const dirty = (await git(w.path, ['status', '--porcelain', '--untracked-files=all'], {allowFail: true})).stdout.split('\n').filter(Boolean).length;
      if (dirty && input.force !== true) { const e = new Error(`That worktree has ${dirty} uncommitted change${dirty === 1 ? '' : 's'}.`); e.code = 'dirty'; throw e; }
    }
    const r = await git(top, ['worktree', 'remove', ...(input.force === true ? ['--force'] : []), w.path], {allowFail: true});
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Could not remove the worktree.');
    return {removed: w.path, branch: w.branch};
  }
  async worktreePrune(dir) {
    const top = await this.root(dir);
    const r = await git(top, ['worktree', 'prune', '-v'], {allowFail: true});
    return {pruned: r.stdout.split('\n').concat(r.stderr.split('\n')).filter(l => /Removing/i.test(l)).length};
  }

  // ------------------------------------------------------------ patches --
  // A patch is a plain file in Overkill's data folder. Nothing leaves this
  // computer unless the person shares it as a secret gist.
  async patchCreate(dir, input = {}) {
    const top = await this.root(dir);
    let text = '', label = '';
    if (input.source === 'commits') {
      const from = needRef(input.from), to = input.to ? needRef(input.to) : 'HEAD';
      text = (await git(top, ['format-patch', '--stdout', '--binary', `${from}..${to}`])).stdout;
      label = `${from.slice(0, 12)}..${to.slice(0, 12)}`;
    } else if (input.source === 'commit') {
      const hash = needRef(input.hash);
      text = (await git(top, ['format-patch', '--stdout', '--binary', '-1', hash])).stdout;
      label = hash.slice(0, 12);
    } else {
      // Working changes, including new files, without touching the index.
      const untracked = (await git(top, ['ls-files', '--others', '--exclude-standard', '-z'])).stdout.split('\0').filter(Boolean);
      const hasHead = await this.hasHead(top);
      text = (await git(top, ['diff', '--binary', ...(hasHead ? ['HEAD'] : ['--cached'])])).stdout;
      for (const f of untracked.slice(0, 500)) {
        const r = await git(top, ['diff', '--binary', '--no-index', '--', process.platform === 'win32' ? 'NUL' : '/dev/null', f], {allowFail: true});
        text += r.stdout.replace(/^diff --git a\/\S+ b\//m, `diff --git a/${f} b/`).replace(/^--- a\/(?:NUL|dev\/null)$/m, '--- /dev/null');
      }
      label = 'working';
    }
    if (!text.trim()) throw new Error('There is nothing to put in a patch.');
    if (text.length > 15 * 1024 * 1024) throw new Error('That patch is over 15 MB.');
    const name = String(input.name || '').replace(/[^\w.-]+/g, '-').replace(/^[-.]+/, '').slice(0, 60) || `${path.basename(top)}-${label}`.replace(/[^\w.-]+/g, '-');
    await fsp.mkdir(this.patchesDir, {recursive: true});
    const file = path.join(this.patchesDir, `${name}-${new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19)}.patch`);
    await fsp.writeFile(file, text, {mode: 0o600});
    const files = [...text.matchAll(/^diff --git a\/(.+?) b\//gm)].map(m => m[1]);
    return {file, name: path.basename(file), bytes: Buffer.byteLength(text), files: [...new Set(files)], preview: text.slice(0, 20000)};
  }
  async patchList() {
    await fsp.mkdir(this.patchesDir, {recursive: true});
    const names = (await fsp.readdir(this.patchesDir)).filter(n => n.endsWith('.patch'));
    const out = [];
    for (const name of names) { const st = await fsp.stat(path.join(this.patchesDir, name)); out.push({name, bytes: st.size, time: st.mtimeMs}); }
    return out.sort((a, b) => b.time - a.time).slice(0, 200);
  }
  patchFile(name) {
    if (typeof name !== 'string' || !/^[\w.-]{1,120}\.patch$/.test(name)) throw new Error('Invalid patch.');
    return path.join(this.patchesDir, name);
  }
  async patchRead(input = {}) {
    const file = this.patchFile(input.name);
    const text = await fsp.readFile(file, 'utf8').catch(() => { throw new Error('That patch is gone.'); });
    return {name: input.name, text: text.slice(0, MAX_PATCH), truncated: text.length > MAX_PATCH, file};
  }
  async patchApply(dir, input = {}) {
    const top = await this.root(dir);
    let file = '', cleanup = null;
    if (input.name) file = this.patchFile(input.name);
    else if (typeof input.text === 'string' && input.text.trim()) {
      if (input.text.length > 15 * 1024 * 1024) throw new Error('That patch is over 15 MB.');
      const tmp = await fsp.mkdtemp(path.join(os.tmpdir(), 'ok-patch-'));
      file = path.join(tmp, 'in.patch'); await fsp.writeFile(file, input.text.replace(/\r\n/g, '\n'));
      cleanup = () => fsp.rm(tmp, {recursive: true, force: true});
    } else throw new Error('Choose a patch or paste one.');
    try {
      const check = await git(top, ['apply', '--check', '--3way', '--whitespace=nowarn', file], {allowFail: true});
      if (!check.ok) return {applied: false, ok: false, problems: lastLines(check.stderr)};
      if (input.check === true) return {applied: false, ok: true};
      const r = await git(top, ['apply', '--3way', '--whitespace=nowarn', file], {allowFail: true});
      if (!r.ok) return {applied: false, ok: false, problems: lastLines(r.stderr), conflicts: await this.conflicts(top)};
      return {applied: true, ok: true, conflicts: await this.conflicts(top)};
    } finally { if (cleanup) await cleanup().catch(() => {}); }
  }
  async patchDelete(input = {}) {
    await fsp.rm(this.patchFile(input.name), {force: true});
    return {deleted: input.name};
  }
  // Uploads to a SECRET gist on the person's own GitHub account. The
  // renderer must pass the consent value from an explicit confirmation.
  async patchShare(dir, input = {}) {
    if (input.consent !== GIST_CONSENT) throw new Error('Sharing uploads the patch to GitHub. Confirm it first.');
    const top = await this.root(dir);
    const file = this.patchFile(input.name);
    if (!fs.existsSync(file)) throw new Error('That patch is gone.');
    const desc = String(input.description || `Patch for ${path.basename(top)}`).replace(/\s+/g, ' ').slice(0, 200);
    const r = await this.gh(top, ['gist', 'create', '--desc', desc, file], {timeout: 60000});
    if (r.missing) throw new Error('Sharing needs the GitHub CLI (gh). Install it and run gh auth login.');
    if (!r.ok) throw new Error(lastLines(r.stderr) || 'Could not create the gist.');
    const url = (r.stdout.match(/https:\/\/gist\.github\.com\/\S+/) || [''])[0];
    return {shared: true, url, secret: true};
  }

  // ----------------------------------------------------------------- AI --
  async ask(prompt, input) {
    if (typeof this.oneShot !== 'function') throw new Error('Add a signed-in Claude Code account first.');
    return this.oneShot({prompt, input: String(input).slice(0, MAX_AI_INPUT), timeout: 120000});
  }
  async explainCommit(dir, input = {}) {
    const c = await this.show(dir, input);
    const r = await this.ask('Explain this git commit for a teammate: what changed, why it likely changed, and anything risky or worth testing. Use short paragraphs or bullets, plain language, under 200 words. Reply with only the explanation.', `commit ${c.hash}\nAuthor: ${c.author}\n\n${c.message}\n\n${c.patch}`);
    return {...r, hash: c.hash};
  }
  async branchSummary(dir, input = {}) {
    const top = await this.root(dir);
    const base = input.base ? needRef(input.base, 'base') : await this.defaultBase(top);
    if (!base) throw new Error('Pick the branch to compare with.');
    const mb = (await git(top, ['merge-base', 'HEAD', base], {allowFail: true})).stdout.trim();
    if (!mb) throw new Error(`HEAD and ${base} share no history.`);
    const commits = (await git(top, ['log', '--reverse', '--format=%h %s', `${mb}..HEAD`])).stdout.trim();
    const stat = (await git(top, ['diff', '--stat=120', mb, 'HEAD'])).stdout;
    const diff = (await git(top, ['diff', '-M', '--no-color', mb, 'HEAD'])).stdout;
    return {root: top, base, mergeBase: mb, branch: await this.currentBranch(top), commits, stat, diff};
  }
  async explainBranch(dir, input = {}) {
    const b = await this.branchSummary(dir, input);
    if (!b.commits) throw new Error(`This branch has no commits beyond ${b.base}.`);
    const r = await this.ask(`Explain what this branch does compared with ${b.base}: the goal, the main changes grouped by area, and open risks. Plain language, bullets, under 250 words. Reply with only the explanation.`, `Commits:\n${b.commits}\n\n${b.stat}\n\n${b.diff}`);
    return {...r, base: b.base, branch: b.branch};
  }
  async draftPr(dir, input = {}) {
    const b = await this.branchSummary(dir, input);
    if (!b.commits) throw new Error(`This branch has no commits beyond ${b.base}.`);
    let template = '';
    for (const rel of ['.github/pull_request_template.md', '.github/PULL_REQUEST_TEMPLATE.md', 'docs/pull_request_template.md', 'pull_request_template.md']) {
      try { template = (await fsp.readFile(path.join(b.root, rel), 'utf8')).slice(0, 6000); break; } catch {}
    }
    const r = await this.ask(`Write a GitHub pull request for this branch against ${b.base}. First line: the title (imperative, at most 72 characters, no prefix like "Title:"). Then a blank line, then the description in Markdown: what changed and why, and how it was tested if the diff shows tests.${template ? ' Fill in the repository\'s PR template given after TEMPLATE.' : ''} No code fences around the reply.`, `${template ? `TEMPLATE:\n${template}\n\n` : ''}Commits:\n${b.commits}\n\n${b.stat}\n\n${b.diff}`);
    const text = r.text.replace(/^```(?:markdown|md)?\n([\s\S]*?)\n```$/m, '$1').trim();
    const [title, ...rest] = text.split('\n');
    return {title: title.replace(/^(?:title:\s*|#+\s*)/i, '').trim().slice(0, 250), body: rest.join('\n').trim(), account: r.account, base: b.base};
  }
  async draftStashMessage(dir) {
    const top = await this.root(dir);
    const diff = (await git(top, ['diff', 'HEAD', '--stat=100', '-p'], {allowFail: true})).stdout;
    if (!diff.trim()) throw new Error('There are no changes to describe.');
    const r = await this.ask('Write a short label (at most 8 words, no trailing period) for a git stash of the diff on stdin. Reply with only the label.', diff);
    return {text: r.text.split('\n')[0].replace(/^["']|["']$/g, '').slice(0, 120), account: r.account};
  }
}

function gitEnv(cwd, args, env, timeout) {
  return new Promise(resolve => {
    const child = execFile('git', ['-c', 'core.quotepath=off', ...args], {cwd, timeout, windowsHide: true, maxBuffer: 16 * 1024 * 1024, env: {...process.env, GIT_TERMINAL_PROMPT: '0', ...env}}, (error, stdout, stderr) => {
      resolve({ok: !error, stdout: String(stdout), stderr: String(stderr)});
    });
    child.stdin.end();
  });
}

module.exports = {GitGraph, layoutLanes, parseRefs, prFromSubject, validRef, runGh, GIST_CONSENT};
