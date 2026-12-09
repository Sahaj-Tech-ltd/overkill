'use strict';
// Line blame and file/line history for the Overkill extension.
// - Shows who last changed the current line, when, and the commit subject at
//   the end of the line and in the status bar. A hover adds the full commit,
//   its pull request on GitHub, and links to the commands below.
// - Overkill: File history / Line history pick a commit and diff it against
//   its parent. Overkill: Show commit opens `git show` as a read-only diff.
// Everything runs the local `git`; nothing leaves the machine.
// The pure helpers at the top load without `vscode`, so tests can use them.
const path = require('node:path');
const {execFile} = require('node:child_process');

let vscode = null;
try { vscode = require('vscode'); } catch { vscode = null; }

const SCHEME = 'overkill-git';
const MAX_FILE_BYTES = 1024 * 1024;
const SELECTION_DELAY = 150;
const EDIT_DELAY = 500;
const MAX_DECORATED_LINES = 20;
const MAX_SUMMARY = 72;
const FILE_HISTORY_LIMIT = 500;
const LINE_HISTORY_LIMIT = 200;
const HASH_RE = /^[0-9a-f]{7,64}$/;
const REV_RE = /^[0-9a-f]{7,64}\^?$/;
const ZERO_RE = /^0+$/;
// %x1e starts each record and %x1f separates fields. Anything after the last
// field (name-status lines, or the diff that `log -L` prints) is the tail.
const LOG_FORMAT = '%x1e%H%x1f%h%x1f%an%x1f%ae%x1f%at%x1f%s%x1f';
const OUR_COMMANDS = ['overkill.showCommit', 'overkill.fileHistory', 'overkill.lineHistory', 'overkill.copyCommitHash'];

// ---------- pure helpers ----------

// `git blame --porcelain` -> [{line, hash, short, author, email, time, summary,
// uncommitted, filename, previous, boundary}] sorted by final line (1-based).
function parseBlamePorcelain(text) {
  const commits = new Map();
  const out = [];
  let cur = null;
  for (const raw of String(text || '').split('\n')) {
    if (cur && raw.startsWith('\t')) {
      const c = commits.get(cur.hash);
      out.push({
        line: cur.line, hash: c.hash, short: c.hash.slice(0, 7), author: c.author || '', email: c.email || '',
        time: c.time || 0, summary: c.summary || '', uncommitted: ZERO_RE.test(c.hash),
        filename: c.filename || '', previous: c.previous || '', boundary: !!c.boundary,
      });
      cur = null;
      continue;
    }
    const line = raw.replace(/\r$/, '');
    if (!cur) {
      const m = /^([0-9a-f]{40,64}) (\d+) (\d+)(?: \d+)?$/.exec(line);
      if (!m) continue;
      cur = {hash: m[1], line: Number(m[3])};
      if (!commits.has(m[1])) commits.set(m[1], {hash: m[1]});
      continue;
    }
    const sp = line.indexOf(' ');
    const key = sp < 0 ? line : line.slice(0, sp);
    const value = sp < 0 ? '' : line.slice(sp + 1);
    const c = commits.get(cur.hash);
    if (key === 'author') c.author = value;
    else if (key === 'author-mail') c.email = value.replace(/^<|>$/g, '');
    else if (key === 'author-time') c.time = Number(value) || 0;
    else if (key === 'summary') c.summary = value;
    else if (key === 'filename') c.filename = value;
    else if (key === 'previous') c.previous = value.split(' ')[0];
    else if (key === 'boundary') c.boundary = true;
  }
  return out.sort((a, b) => a.line - b.line);
}

// Pull request number from a subject: "Fix parser (#42)" or
// "Merge pull request #42 from owner/branch". null when there is none.
function prFromSubject(subject) {
  const s = String(subject || '');
  let m = /\(#(\d+)\)\s*$/.exec(s);
  if (!m) m = /^Merge pull request #(\d+) from /.exec(s);
  return m ? Number(m[1]) : null;
}

const UNITS = [['year', 31536000], ['month', 2592000], ['week', 604800], ['day', 86400], ['hour', 3600], ['minute', 60]];

// "just now", "1 minute ago", "3 days ago", "2 years ago".
function relativeTime(unixSecs, nowMs = Date.now()) {
  const secs = Math.floor(nowMs / 1000 - Number(unixSecs));
  if (!Number.isFinite(secs)) return '';
  if (secs < 45) return 'just now';
  for (const [unit, size] of UNITS) {
    if (secs >= size || unit === 'minute') {
      const n = Math.max(1, Math.floor(secs / size));
      return `${n} ${unit}${n === 1 ? '' : 's'} ago`;
    }
  }
  return '';
}

function sameEmail(a, b) {
  return !!a && !!b && String(a).trim().toLowerCase() === String(b).trim().toLowerCase();
}

function shortSummary(summary, max = MAX_SUMMARY) {
  const s = String(summary || '').trim();
  if (s.length <= max) return s;
  const pr = prFromSubject(s);
  let cut = `${s.slice(0, max - 1).trimEnd()}…`;
  if (pr && !cut.includes(`#${pr}`)) cut += ` (#${pr})`;
  return cut;
}

// One line of blame text: "You, 3 days ago · Fix parser (#42)".
function formatBlameLine(info, nowMs = Date.now(), userEmail = '') {
  if (!info) return '';
  if (info.uncommitted) return 'You · Uncommitted changes';
  const who = sameEmail(info.email, userEmail) ? 'You' : (info.author || 'Unknown');
  const summary = shortSummary(info.summary) || '(no message)';
  return `${who}, ${relativeTime(info.time, nowMs)} · ${summary}`;
}

// Output of `git log --format=LOG_FORMAT [--name-status]` (or `log -L`) ->
// [{hash, short, author, email, time, subject, pr, status, path, oldPath}].
// path/oldPath come from name-status lines or from a diff's ---/+++ lines.
function parseLog(text) {
  const out = [];
  for (const chunk of String(text || '').split('\x1e')) {
    const fields = chunk.replace(/^\s+/, '').split('\x1f');
    const hash = (fields[0] || '').trim();
    if (!/^[0-9a-f]{40,64}$/.test(hash) || fields.length < 6) continue;
    const subject = (fields[5] || '').replace(/\r?\n[\s\S]*$/, '');
    const commit = {
      hash, short: (fields[1] || hash.slice(0, 7)).trim(), author: fields[2] || '', email: fields[3] || '',
      time: Number(fields[4]) || 0, subject, pr: prFromSubject(subject), status: '', path: '', oldPath: '',
    };
    const tail = fields.slice(6).join('\x1f');
    const ns = /^([ACDMRTUX])\d*\t([^\t\r\n]+)(?:\t([^\t\r\n]+))?\r?$/m.exec(tail);
    if (ns) {
      commit.status = ns[1];
      if (ns[3]) { commit.oldPath = ns[2]; commit.path = ns[3]; } else commit.path = ns[2];
    } else {
      const minus = /^--- (?:a\/(.+?)|\/dev\/null)\r?$/m.exec(tail);
      const plus = /^\+\+\+ (?:b\/(.+?)|\/dev\/null)\r?$/m.exec(tail);
      if (plus && plus[1]) commit.path = plus[1];
      if (minus && minus[1]) {
        if (!commit.path) commit.path = minus[1];
        else if (minus[1] !== commit.path) commit.oldPath = minus[1];
      }
    }
    out.push(commit);
  }
  return out;
}

// A repository-relative path we are willing to hand to git.
function validRelPath(p) {
  if (typeof p !== 'string' || !p || p.length > 4096) return false;
  if (/[\0\r\n]/.test(p)) return false;
  const s = p.replace(/\\/g, '/');
  if (s.startsWith('/') || /^[A-Za-z]:/.test(s)) return false;
  return s.split('/').every(seg => seg !== '' && seg !== '.' && seg !== '..');
}

// "https://github.com/owner/repo" for a github.com remote (https or ssh,
// credentials dropped), otherwise null.
function githubRepoUrl(remote) {
  const s = String(remote || '').trim();
  if (!s) return null;
  let owner, repo;
  const scp = /^(?:[^@/\s]+@)?(?:www\.)?github\.com:([^/\s]+)\/([^/\s]+?)(?:\.git)?\/?$/i.exec(s);
  if (scp) {
    [, owner, repo] = scp;
  } else {
    let u;
    try { u = new URL(s); } catch { return null; }
    if (!['https:', 'http:', 'ssh:', 'git:'].includes(u.protocol)) return null;
    if (!['github.com', 'www.github.com'].includes(u.hostname.toLowerCase())) return null;
    const parts = u.pathname.split('/').filter(Boolean);
    if (parts.length < 2) return null;
    owner = parts[0];
    repo = parts[1].replace(/\.git$/i, '');
  }
  const ok = x => /^[A-Za-z0-9_.-]+$/.test(x || '') && x !== '.' && x !== '..';
  if (!ok(owner) || !ok(repo)) return null;
  return `https://github.com/${owner}/${repo}`;
}

// Runs git without prompts or optional locks; resolves with stdout.
function runGit(cwd, args, opts = {}) {
  const {timeout = 15000, maxBuffer = 16 * 1024 * 1024, input} = opts;
  return new Promise((resolve, reject) => {
    const child = execFile('git', ['-c', 'core.quotepath=off', ...args], {
      cwd, timeout, maxBuffer, windowsHide: true, encoding: 'utf8',
      env: {...process.env, GIT_TERMINAL_PROMPT: '0', GIT_OPTIONAL_LOCKS: '0'},
    }, (error, stdout, stderr) => {
      if (error) {
        error.stderr = String(stderr || '');
        const first = error.stderr.trim().split(/\r?\n/)[0];
        if (first) error.message = first;
        reject(error);
      } else {
        resolve(String(stdout));
      }
    });
    if (child.stdin) {
      child.stdin.on('error', () => {});
      child.stdin.end(input === undefined ? undefined : input);
    }
  });
}

// ---------- VS Code side ----------

const isFileDoc = doc => !!doc && !!doc.uri && doc.uri.scheme === 'file';
const commandUri = (command, arg) => `command:${command}?${encodeURIComponent(JSON.stringify([arg]))}`;

class LineBlame {
  constructor(context) {
    this.context = context;
    this.cache = new Map(); // document uri -> {version, promise}
    this.repos = new Map(); // folder -> Promise<{root, prefix} | null>
    this.roots = new Set(); // repository roots seen; commands only run git in these
    this.tracked = new Map(); // root\0rel -> Promise<boolean>
    this.emails = new Map(); // root -> Promise<string>
    this.remotes = new Map(); // root -> Promise<string | null>
    this.messages = new Map(); // root\0hash -> Promise<string>
    this.timer = null;
    this.seq = 0;
    this.lastEditor = null;
    this.current = null; // {document, version, lines:Set<number>, blame}
    this.enabled = true;
  }

  start() {
    const sub = d => this.context.subscriptions.push(d);
    this.enabled = this.readEnabled();
    this.decoration = vscode.window.createTextEditorDecorationType({
      after: {margin: '0 0 0 3em', color: new vscode.ThemeColor('editorCodeLens.foreground'), fontStyle: 'italic'},
      rangeBehavior: vscode.DecorationRangeBehavior.ClosedOpen,
    });
    sub(this.decoration);
    this.status = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Right, 99);
    sub(this.status);

    const self = this;
    sub(vscode.workspace.registerTextDocumentContentProvider(SCHEME, {
      provideTextDocumentContent(uri) { return self.provideContent(uri); },
    }));
    sub(vscode.languages.registerHoverProvider({scheme: 'file'}, {
      provideHover(document, position) { return self.provideHover(document, position); },
    }));

    sub(vscode.commands.registerCommand('overkill.toggleLineBlame', () => this.toggle()));
    sub(vscode.commands.registerCommand('overkill.fileHistory', arg => this.guard(() => this.fileHistory(arg))));
    sub(vscode.commands.registerCommand('overkill.lineHistory', arg => this.guard(() => this.lineHistory(arg))));
    sub(vscode.commands.registerCommand('overkill.showCommit', arg => this.guard(() => this.showCommit(arg))));
    sub(vscode.commands.registerCommand('overkill.copyCommitHash', arg => this.guard(() => this.copyCommitHash(arg))));

    sub(vscode.window.onDidChangeTextEditorSelection(e => { if (e.textEditor === vscode.window.activeTextEditor) this.schedule(SELECTION_DELAY); }));
    sub(vscode.window.onDidChangeActiveTextEditor(() => this.schedule(SELECTION_DELAY)));
    sub(vscode.workspace.onDidChangeTextDocument(e => {
      if (e.document === vscode.window.activeTextEditor?.document && e.contentChanges.length) this.schedule(EDIT_DELAY);
    }));
    sub(vscode.workspace.onDidSaveTextDocument(doc => { this.cache.delete(doc.uri.toString()); this.schedule(SELECTION_DELAY); }));
    sub(vscode.workspace.onDidCloseTextDocument(doc => this.cache.delete(doc.uri.toString())));
    // Commits, checkouts or `git add` made outside the editor: start fresh
    // when the window gets focus back.
    if (vscode.window.onDidChangeWindowState) {
      sub(vscode.window.onDidChangeWindowState(s => {
        if (!s.focused) return;
        this.cache.clear(); this.tracked.clear(); this.emails.clear();
        this.schedule(SELECTION_DELAY);
      }));
    }
    sub(vscode.workspace.onDidChangeConfiguration(e => {
      if (!e.affectsConfiguration('overkill.lineBlame')) return;
      this.enabled = this.readEnabled();
      this.schedule(0);
    }));
    sub({dispose: () => this.dispose()});
    this.schedule(SELECTION_DELAY);
  }

  readEnabled() {
    return vscode.workspace.getConfiguration('overkill').get('lineBlame.enabled', true) !== false;
  }

  async toggle() {
    const config = vscode.workspace.getConfiguration('overkill');
    const info = config.inspect?.('lineBlame.enabled');
    const target = info?.workspaceValue !== undefined ? vscode.ConfigurationTarget.Workspace : vscode.ConfigurationTarget.Global;
    const next = !this.readEnabled();
    await config.update('lineBlame.enabled', next, target);
    vscode.window.setStatusBarMessage?.(`Overkill: line blame ${next ? 'on' : 'off'}`, 2000);
  }

  async guard(fn) {
    try { return await fn(); } catch (error) {
      vscode.window.showWarningMessage(`Overkill: ${error.message || error}`);
    }
  }

  schedule(ms) {
    clearTimeout(this.timer);
    this.timer = setTimeout(() => { this.timer = null; this.update().catch(() => this.clear()); }, ms);
    this.timer.unref?.();
  }

  blameable(doc) {
    return isFileDoc(doc) && vscode.workspace.isTrusted !== false;
  }

  // ---- git lookups (cached) ----

  async repoFor(fsPath) {
    const dir = path.dirname(fsPath);
    if (!this.repos.has(dir)) {
      this.repos.set(dir, runGit(dir, ['rev-parse', '--show-toplevel', '--show-prefix']).then(out => {
        const [root, prefix = ''] = out.split(/\r?\n/);
        return root ? {root, prefix} : null;
      }, () => null));
    }
    const repo = await this.repos.get(dir);
    if (!repo) return null;
    const rel = `${repo.prefix}${path.basename(fsPath)}`.replace(/\\/g, '/');
    if (!validRelPath(rel)) return null;
    this.roots.add(repo.root);
    return {root: repo.root, rel};
  }

  isTracked(root, rel) {
    const key = `${root}\0${rel}`;
    if (!this.tracked.has(key)) this.tracked.set(key, runGit(root, ['ls-files', '-z', '--', rel]).then(out => out.length > 0, () => false));
    return this.tracked.get(key);
  }

  userEmail(root) {
    if (!this.emails.has(root)) this.emails.set(root, runGit(root, ['config', 'user.email']).then(s => s.trim(), () => ''));
    return this.emails.get(root);
  }

  githubUrl(root) {
    if (!this.remotes.has(root)) this.remotes.set(root, runGit(root, ['remote', 'get-url', 'origin']).then(githubRepoUrl, () => null));
    return this.remotes.get(root);
  }

  commitMessage(root, hash) {
    const key = `${root}\0${hash}`;
    if (!this.messages.has(key)) {
      if (this.messages.size > 200) this.messages.clear();
      this.messages.set(key, runGit(root, ['show', '-s', '--no-color', '--format=%B', hash]).then(s => s.trim(), () => ''));
    }
    return this.messages.get(key);
  }

  blameFor(doc) {
    const key = doc.uri.toString();
    const hit = this.cache.get(key);
    if (hit && hit.version === doc.version) return hit.promise;
    const promise = this.computeBlame(doc).catch(() => null);
    this.cache.set(key, {version: doc.version, promise});
    return promise;
  }

  async computeBlame(doc) {
    if (!this.blameable(doc)) return null;
    const text = doc.getText();
    if (Buffer.byteLength(text, 'utf8') > MAX_FILE_BYTES) return null;
    const repo = await this.repoFor(doc.uri.fsPath);
    if (!repo || !(await this.isTracked(repo.root, repo.rel))) return null;
    const args = ['blame', '--porcelain'];
    const opts = {timeout: 20000, maxBuffer: 64 * 1024 * 1024};
    // Unsaved edits: blame the editor text so line numbers match.
    if (doc.isDirty) { args.push('--contents', '-'); opts.input = text; }
    args.push('--', repo.rel);
    const byLine = new Map();
    for (const entry of parseBlamePorcelain(await runGit(repo.root, args, opts))) byLine.set(entry.line, entry);
    return {root: repo.root, rel: repo.rel, byLine};
  }

  // ---- decoration, status bar, hover ----

  clear() {
    this.lastEditor?.setDecorations(this.decoration, []);
    this.lastEditor = null;
    this.current = null;
    this.status?.hide();
  }

  async update() {
    const seq = ++this.seq;
    const editor = vscode.window.activeTextEditor;
    if (!this.enabled || !editor || !this.blameable(editor.document)) { this.clear(); return; }
    const doc = editor.document;
    const version = doc.version;
    const blame = await this.blameFor(doc);
    const email = blame ? await this.userEmail(blame.root) : '';
    if (seq !== this.seq || vscode.window.activeTextEditor !== editor || doc.version !== version) return;
    if (!blame) { this.clear(); return; }

    const lines = [...new Set(editor.selections.map(s => s.active.line))].sort((a, b) => a - b).slice(0, MAX_DECORATED_LINES);
    const now = Date.now();
    const decorations = [];
    for (const l of lines) {
      const entry = blame.byLine.get(l + 1);
      if (!entry || l >= doc.lineCount) continue;
      const end = doc.lineAt(l).range.end;
      decorations.push({range: new vscode.Range(end, end), renderOptions: {after: {contentText: formatBlameLine(entry, now, email)}}});
    }
    if (this.lastEditor && this.lastEditor !== editor) this.lastEditor.setDecorations(this.decoration, []);
    editor.setDecorations(this.decoration, decorations);
    this.lastEditor = editor;
    this.current = {document: doc, version, lines: new Set(lines), blame};

    const primary = blame.byLine.get(editor.selection.active.line + 1);
    if (!primary) { this.status.hide(); return; }
    const text = formatBlameLine(primary, now, email).replace(/\$\(/g, '$ (');
    this.status.text = `$(git-commit) ${text}`;
    if (primary.uncommitted) {
      this.status.tooltip = 'This line has changes that are not committed yet.';
      this.status.command = undefined;
    } else {
      this.status.tooltip = `${primary.short} by ${primary.author}. Click to show the commit.`;
      this.status.command = {title: 'Show commit', command: 'overkill.showCommit', arguments: [{repo: blame.root, hash: primary.hash}]};
    }
    this.status.show();
  }

  async provideHover(document, position) {
    const cur = this.current;
    if (!this.enabled || !cur || cur.document !== document || document.version !== cur.version || !cur.lines.has(position.line)) return null;
    const entry = cur.blame.byLine.get(position.line + 1);
    if (!entry) return null;
    const {root} = cur.blame;
    const uri = document.uri.toString();
    const md = new vscode.MarkdownString('', true);
    md.isTrusted = {enabledCommands: OUR_COMMANDS};
    const historyLinks = `[File history](${commandUri('overkill.fileHistory', {uri})}) · [Line history](${commandUri('overkill.lineHistory', {uri, line: position.line + 1})})`;
    if (entry.uncommitted) {
      md.appendMarkdown('**Uncommitted changes**\n\nThis line has not been committed yet.\n\n');
      md.appendMarkdown(historyLinks);
      return new vscode.Hover(md);
    }
    const [message, email, web] = await Promise.all([this.commitMessage(root, entry.hash), this.userEmail(root), this.githubUrl(root)]);
    const who = sameEmail(entry.email, email) ? `${entry.author} (you)` : entry.author;
    md.appendMarkdown('$(git-commit) ');
    md.appendText(who || 'Unknown');
    if (entry.email) { md.appendText(' <'); md.appendText(entry.email); md.appendText('>'); }
    md.appendMarkdown(' · ');
    md.appendText(`${new Date(entry.time * 1000).toLocaleString()} (${relativeTime(entry.time)})`);
    md.appendMarkdown('\n\n**');
    const [subject, ...rest] = (message || entry.summary).split(/\r?\n/);
    md.appendText(subject || entry.summary || '(no message)');
    md.appendMarkdown('**\n\n');
    const body = rest.join('\n').trim();
    if (body) { md.appendText(body); md.appendMarkdown('\n\n'); }
    md.appendMarkdown(`Commit \`${entry.hash}\``);
    const pr = prFromSubject(subject || entry.summary);
    if (web) {
      if (pr) md.appendMarkdown(` · [Pull request #${pr}](${web}/pull/${pr})`);
      md.appendMarkdown(` · [Open on GitHub](${web}/commit/${entry.hash})`);
    } else if (pr) {
      md.appendMarkdown(` · Pull request #${pr}`);
    }
    md.appendMarkdown('\n\n---\n\n');
    md.appendMarkdown(`[Show commit](${commandUri('overkill.showCommit', {repo: root, hash: entry.hash})}) · ${historyLinks} · [Copy hash](${commandUri('overkill.copyCommitHash', {hash: entry.hash})})`);
    return new vscode.Hover(md);
  }

  // ---- virtual documents ----

  // Commands and virtual documents only run git in a repository this window
  // found itself, or one that holds or sits inside a workspace folder (diff
  // tabs restored after a reload).
  knownRoot(repo) {
    if (typeof repo !== 'string' || !repo) return false;
    if (this.roots.has(repo)) return true;
    const norm = p => String(p).replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase();
    const r = norm(repo);
    const ok = (vscode.workspace.workspaceFolders || []).some(f => {
      const w = norm(f.uri.fsPath);
      return w === r || w.startsWith(`${r}/`) || r.startsWith(`${w}/`);
    });
    if (ok) this.roots.add(repo);
    return ok;
  }

  revUri(root, rev, rel) {
    return vscode.Uri.from({scheme: SCHEME, path: `/${rel}`, query: new URLSearchParams({repo: root, rev, path: rel}).toString()});
  }

  async provideContent(uri) {
    const q = new URLSearchParams(uri.query);
    const repo = q.get('repo');
    if (!this.knownRoot(repo)) return '';
    const show = q.get('show');
    if (show) {
      if (!HASH_RE.test(show)) return '';
      return runGit(repo, ['show', '--no-color', '--stat', '--patch', '--format=fuller', show, '--'], {timeout: 30000, maxBuffer: 64 * 1024 * 1024})
        .catch(error => `git show failed: ${error.message}\n`);
    }
    const rev = q.get('rev') || '';
    const rel = q.get('path') || '';
    if (!REV_RE.test(rev) || !validRelPath(rel)) return '';
    // A missing side (added or deleted file, root commit) shows as empty.
    return runGit(repo, ['show', `${rev}:${rel}`], {timeout: 30000, maxBuffer: 64 * 1024 * 1024}).catch(() => '');
  }

  // ---- commands ----

  // File target from a command argument: a Uri (context menus), {uri} from a
  // hover link, or the active editor.
  targetUri(arg) {
    if (arg && typeof arg === 'object' && typeof arg.fsPath === 'string' && arg.scheme) return arg;
    if (arg && typeof arg.uri === 'string') { try { return vscode.Uri.parse(arg.uri); } catch { return null; } }
    return vscode.window.activeTextEditor?.document?.uri || null;
  }

  async repoForUri(uri) {
    if (!uri || uri.scheme !== 'file') throw new Error('open a file first.');
    if (vscode.workspace.isTrusted === false) throw new Error('git history is off in Restricted Mode.');
    const repo = await this.repoFor(uri.fsPath);
    if (!repo) throw new Error(`${path.basename(uri.fsPath)} is not in a git repository.`);
    return repo;
  }

  async pickCommit(root, commits, title) {
    const email = await this.userEmail(root);
    const now = Date.now();
    const items = commits.map(c => ({
      label: `$(git-commit) ${c.subject || '(no message)'}`,
      description: `${c.short} · ${sameEmail(c.email, email) ? 'You' : c.author}, ${relativeTime(c.time, now)}`,
      detail: c.pr ? `Pull request #${c.pr}` : undefined,
      commit: c,
    }));
    const pick = await vscode.window.showQuickPick(items, {title, placeHolder: 'Pick a commit to compare it with its parent', matchOnDescription: true, matchOnDetail: true});
    return pick?.commit || null;
  }

  async openCommitDiff(root, commit, rel) {
    const right = commit.path || rel;
    const left = commit.oldPath || right;
    const title = `${path.posix.basename(right)} (${commit.short}) ${shortSummary(commit.subject, 50)}`;
    await vscode.commands.executeCommand('vscode.diff', this.revUri(root, `${commit.hash}^`, left), this.revUri(root, commit.hash, right), title, {preview: true});
  }

  async fileHistory(arg) {
    const uri = this.targetUri(arg);
    const repo = await this.repoForUri(uri);
    const out = await runGit(repo.root, ['log', '--follow', '--no-color', `--max-count=${FILE_HISTORY_LIMIT}`, '--name-status', `--format=${LOG_FORMAT}`, '--', repo.rel], {timeout: 30000, maxBuffer: 32 * 1024 * 1024});
    const commits = parseLog(out);
    if (!commits.length) { vscode.window.showInformationMessage(`Overkill: ${path.basename(uri.fsPath)} has no committed history.`); return; }
    const commit = await this.pickCommit(repo.root, commits, `File history: ${repo.rel}`);
    if (commit) await this.openCommitDiff(repo.root, commit, repo.rel);
  }

  async lineHistory(arg) {
    const uri = this.targetUri(arg);
    const repo = await this.repoForUri(uri);
    let start, end;
    const editor = vscode.window.activeTextEditor;
    if (arg && Number.isInteger(arg.line) && arg.line > 0) {
      start = end = arg.line;
    } else if (editor && editor.document.uri.toString() === uri.toString()) {
      const sel = editor.selection;
      start = sel.start.line + 1;
      end = sel.end.line + 1;
      if (end > start && sel.end.character === 0) end -= 1;
    } else {
      throw new Error('select the lines in the editor first.');
    }
    const out = await runGit(repo.root, ['log', '--no-color', `--max-count=${LINE_HISTORY_LIMIT}`, `--format=${LOG_FORMAT}`, `-L${start},${end}:${repo.rel}`], {timeout: 30000, maxBuffer: 64 * 1024 * 1024});
    const commits = parseLog(out);
    const range = start === end ? `line ${start}` : `lines ${start}-${end}`;
    if (!commits.length) { vscode.window.showInformationMessage(`Overkill: no committed history for ${range}.`); return; }
    const dirty = vscode.workspace.textDocuments.find(d => d.uri.toString() === uri.toString())?.isDirty;
    const commit = await this.pickCommit(repo.root, commits, `Line history: ${repo.rel}, ${range}${dirty ? ' (saved version)' : ''}`);
    if (commit) await this.openCommitDiff(repo.root, commit, repo.rel);
  }

  // {repo, hash} from a link or the status bar, else the current line.
  async commitTarget(arg) {
    if (arg && typeof arg.hash === 'string' && HASH_RE.test(arg.hash) && !ZERO_RE.test(arg.hash)) {
      if (arg.repo === undefined) return {repo: null, hash: arg.hash};
      if (this.knownRoot(arg.repo)) return {repo: arg.repo, hash: arg.hash};
    }
    const editor = vscode.window.activeTextEditor;
    if (!editor || !this.blameable(editor.document)) throw new Error('open a file in a git repository first.');
    const blame = await this.blameFor(editor.document);
    const entry = blame?.byLine.get(editor.selection.active.line + 1);
    if (!entry) throw new Error('no blame for this line (untracked, too large, or outside a repository).');
    if (entry.uncommitted) throw new Error('this line is not committed yet.');
    return {repo: blame.root, hash: entry.hash};
  }

  async showCommit(arg) {
    const {repo, hash} = await this.commitTarget(arg);
    if (!repo) throw new Error('no repository for that commit.');
    const uri = vscode.Uri.from({scheme: SCHEME, path: `/commit-${hash.slice(0, 7)}.diff`, query: new URLSearchParams({repo, show: hash}).toString()});
    let doc = await vscode.workspace.openTextDocument(uri);
    if (doc.languageId !== 'diff') doc = await vscode.languages.setTextDocumentLanguage(doc, 'diff');
    await vscode.window.showTextDocument(doc, {preview: true});
  }

  async copyCommitHash(arg) {
    const {hash} = await this.commitTarget(arg);
    await vscode.env.clipboard.writeText(hash);
    vscode.window.setStatusBarMessage?.(`Copied ${hash.slice(0, 7)}`, 2000);
  }

  dispose() {
    clearTimeout(this.timer);
    this.timer = null;
    this.seq++;
  }
}

function registerGitBlame(context) {
  if (!vscode) return null;
  try {
    const blame = new LineBlame(context);
    blame.start();
    return blame;
  } catch (error) {
    console.error('Overkill: line blame failed to start', error);
    return null;
  }
}

module.exports = {
  parseBlamePorcelain, prFromSubject, relativeTime, formatBlameLine, parseLog, validRelPath, githubRepoUrl,
  shortSummary, runGit, registerGitBlame, LineBlame, LOG_FORMAT, SCHEME,
};
