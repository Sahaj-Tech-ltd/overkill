'use strict';
// Per-turn file changes. Each workspace gets a private Git directory inside
// Overkill's data folder whose work tree is the workspace; snapshots are tree
// objects written there. The workspace's own .git is never read or written
// (Git skips it), its .gitignore files are respected, and folders that are
// usually generated are excluded. Works the same for Claude Code and Codex,
// in Git repositories and plain folders.
const {execFile} = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const fsp = require('node:fs/promises');
const path = require('node:path');

const EXCLUDE = ['node_modules/', '.venv/', 'venv/', '__pycache__/', '.next/', '.nuxt/', '.turbo/', '.cache/', '.parcel-cache/', '.gradle/', 'target/', '*.pyc', '.DS_Store', 'Thumbs.db'];
const MAX_PATCH = 400 * 1024;

class Snapshots {
  constructor({root, git = 'git'}) {
    this.root = root; this.git = git; this.queues = new Map(); this.available = null;
  }
  dir(workspace) { return path.join(this.root, crypto.createHash('sha256').update(path.resolve(workspace).toLowerCase()).digest('hex').slice(0, 24)); }
  run(workspace, args, {input, maxBuffer = 64 * 1024 * 1024} = {}) {
    const dir = this.dir(workspace);
    const env = {...process.env, GIT_DIR: dir, GIT_WORK_TREE: workspace, GIT_TERMINAL_PROMPT: '0', GIT_OPTIONAL_LOCKS: '0', GIT_LITERAL_PATHSPECS: '1'};
    for (const key of ['GIT_INDEX_FILE', 'GIT_OBJECT_DIRECTORY', 'GIT_ALTERNATE_OBJECT_DIRECTORIES', 'GIT_CEILING_DIRECTORIES']) delete env[key];
    const full = ['-c', 'core.autocrlf=false', '-c', 'core.safecrlf=false', '-c', 'core.quotepath=false', '-c', 'core.longpaths=true', '-c', 'core.fsmonitor=false', '-c', 'core.hooksPath=', '-c', 'advice.addEmbeddedRepo=false', ...args];
    return new Promise((resolve, reject) => {
      const child = execFile(this.git, full, {cwd: workspace, env, maxBuffer, windowsHide: true, encoding: 'buffer'}, (error, stdout, stderr) => {
        if (error) { error.message = `${error.message}\n${String(stderr || '').slice(0, 400)}`; reject(error); } else resolve(stdout);
      });
      if (input !== undefined) child.stdin.end(input);
    });
  }
  // One Git operation per workspace at a time (they share an index).
  serial(workspace, fn) {
    const key = path.resolve(workspace).toLowerCase();
    const next = (this.queues.get(key) || Promise.resolve()).catch(() => {}).then(fn);
    this.queues.set(key, next.finally(() => { if (this.queues.get(key) === next) this.queues.delete(key); }));
    return next;
  }
  async check() {
    if (this.available === null) this.available = await new Promise(resolve => execFile(this.git, ['--version'], {windowsHide: true}, error => resolve(!error)));
    return this.available;
  }
  async ensure(workspace) {
    const dir = this.dir(workspace);
    if (fs.existsSync(path.join(dir, 'HEAD'))) return;
    await fsp.mkdir(dir, {recursive: true, mode: 0o700});
    await new Promise((resolve, reject) => execFile(this.git, ['init', '-q', '--bare', dir], {windowsHide: true}, e => (e ? reject(e) : resolve())));
    await this.run(workspace, ['config', 'core.bare', 'false']);
    await fsp.mkdir(path.join(dir, 'info'), {recursive: true});
    await fsp.writeFile(path.join(dir, 'info', 'exclude'), EXCLUDE.join('\n') + '\n');
    await fsp.writeFile(path.join(dir, 'overkill-workspace.txt'), path.resolve(workspace));
  }
  // Tree id of the workspace as it is now.
  snapshot(workspace) {
    return this.serial(workspace, async () => {
      if (!(await this.check())) throw new Error('Git is not installed, so file changes cannot be tracked.');
      await this.ensure(workspace);
      await this.run(workspace, ['add', '-A', '--ignore-errors', '--', '.']).catch(async error => {
        // A file locked or vanishing mid-scan should not lose the snapshot.
        if (!/unable to|could not|Permission denied|failed to/i.test(error.message)) throw error;
      });
      return String(await this.run(workspace, ['write-tree'])).trim();
    });
  }
  // Files that differ between two snapshots, with line counts.
  async files(workspace, before, after) {
    if (before === after) return [];
    const [status, numstat] = await this.serial(workspace, () => Promise.all([
      this.run(workspace, ['diff-tree', '-r', '-z', '--no-renames', '--name-status', before, after]),
      this.run(workspace, ['diff-tree', '-r', '-z', '--no-renames', '--numstat', before, after]),
    ]));
    const counts = new Map();
    const n = String(numstat).split('\0');
    for (let i = 0; i + 1 < n.length; i++) {
      const m = /^(-|\d+)\t(-|\d+)\t(.*)$/s.exec(n[i]);
      if (m) counts.set(m[3], {added: m[1] === '-' ? null : Number(m[1]), removed: m[2] === '-' ? null : Number(m[2])});
    }
    const s = String(status).split('\0').filter(Boolean), out = [];
    for (let i = 0; i + 1 < s.length; i += 2) {
      const file = s[i + 1], c = counts.get(file) || {added: null, removed: null};
      out.push({path: file, status: {A: 'added', D: 'deleted'}[s[i][0]] || 'modified', added: c.added, removed: c.removed, binary: c.added === null});
    }
    return out;
  }
  // One file's text in a snapshot ('' when it did not exist there).
  async show(workspace, rev, file) {
    try { return (await this.serial(workspace, () => this.run(workspace, ['show', `${rev}:${file}`], {maxBuffer: 16 * 1024 * 1024}))).toString('utf8'); }
    catch { return ''; }
  }
  async patch(workspace, before, after, file) {
    const args = ['diff-tree', '-p', '--no-renames', '--no-color', '--unified=3', before, after];
    if (file) args.push('--', file);
    const out = await this.serial(workspace, () => this.run(workspace, args, {maxBuffer: 32 * 1024 * 1024}));
    const text = out.toString('utf8');
    return text.length > MAX_PATCH ? {text: text.slice(0, MAX_PATCH), truncated: true} : {text, truncated: false};
  }
  // Put the files a turn changed back the way they were before it. Files that
  // were edited again since the turn are reported unless force is set.
  async revert(workspace, before, after, {force = false, only = null, skip = null} = {}) {
    let changed = await this.files(workspace, before, after);
    if (only !== null) changed = changed.filter(f => f.path === only);
    if (skip) changed = changed.filter(f => !skip.has(f.path));
    if (!changed.length) return {restored: [], conflicts: []};
    const current = await this.snapshot(workspace);
    const paths = changed.map(f => f.path);
    const blobs = async tree => {
      const out = await this.serial(workspace, () => this.run(workspace, ['ls-tree', '-r', '-z', tree, '--', ...paths]));
      const map = new Map();
      for (const entry of String(out).split('\0').filter(Boolean)) { const m = /^\d+ \w+ ([0-9a-f]+)\t(.*)$/s.exec(entry); if (m) map.set(m[2], m[1]); }
      return map;
    };
    const [then, now, was] = await Promise.all([blobs(after), blobs(current), blobs(before)]);
    const conflicts = paths.filter(p => then.get(p) !== now.get(p));
    if (conflicts.length && !force) return {restored: [], conflicts};
    const restore = paths.filter(p => was.has(p)), remove = paths.filter(p => !was.has(p));
    await this.serial(workspace, async () => {
      for (let i = 0; i < restore.length; i += 200) await this.run(workspace, ['checkout', before, '--', ...restore.slice(i, i + 200)]);
    });
    const root = path.resolve(workspace);
    for (const file of remove) {
      const full = path.resolve(root, file);
      if (!full.startsWith(root + path.sep)) continue;
      await fsp.rm(full, {force: true});
    }
    return {restored: paths, conflicts};
  }
}

module.exports = {Snapshots};
