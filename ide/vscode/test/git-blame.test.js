'use strict';
// Run from the repository root: node --test "ide/vscode/test/*.test.js"
// (Node 22+ reads the argument as a glob, not a folder), or npm test here.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {
  parseBlamePorcelain, prFromSubject, relativeTime, formatBlameLine, parseLog, validRelPath, githubRepoUrl,
  shortSummary, runGit, registerGitBlame, LOG_FORMAT,
} = require('../git-blame.js');

const H1 = 'a'.repeat(40);
const H2 = 'b'.repeat(40);
const ZERO = '0'.repeat(40);
const NOW = Date.UTC(2026, 10, 26, 12, 0, 0);
const NOW_S = NOW / 1000;

test('loads without vscode and registerGitBlame is a no-op', () => {
  assert.equal(registerGitBlame({subscriptions: []}), null);
});

test('parseBlamePorcelain reads headers once per commit and every line', () => {
  const text = [
    `${H1} 1 1 2`,
    'author Alice Smith',
    'author-mail <alice@example.com>',
    'author-time 1700000000',
    'author-tz +0000',
    'committer Alice Smith',
    'committer-mail <alice@example.com>',
    'committer-time 1700000000',
    'committer-tz +0000',
    'summary Initial commit',
    'boundary',
    'filename src/a.js',
    '\tconst a = 1;',
    `${H1} 2 2`,
    '\t',
    `${H2} 3 3 1`,
    'author Bob',
    'author-mail <bob@example.com>',
    'author-time 1700086400',
    'summary Fix parser (#42)',
    `previous ${H1} src/a.js`,
    'filename src/a.js',
    '\tconst b = 2; // with\ttab',
    `${ZERO} 4 4 1`,
    'author Not Committed Yet',
    'author-mail <not.committed.yet>',
    'author-time 1700090000',
    'summary Version of src/a.js from src/a.js',
    'filename src/a.js',
    '\tnew line',
    '',
  ].join('\r\n');
  const rows = parseBlamePorcelain(text);
  assert.equal(rows.length, 4);
  assert.deepEqual(rows.map(r => r.line), [1, 2, 3, 4]);
  assert.deepEqual(rows[0], {
    line: 1, hash: H1, short: 'aaaaaaa', author: 'Alice Smith', email: 'alice@example.com', time: 1700000000,
    summary: 'Initial commit', uncommitted: false, filename: 'src/a.js', previous: '', boundary: true,
  });
  assert.equal(rows[1].hash, H1);
  assert.equal(rows[1].author, 'Alice Smith');
  assert.equal(rows[2].summary, 'Fix parser (#42)');
  assert.equal(rows[2].previous, H1);
  assert.equal(rows[2].uncommitted, false);
  assert.equal(rows[3].uncommitted, true);
  assert.deepEqual(parseBlamePorcelain(''), []);
  assert.deepEqual(parseBlamePorcelain('garbage\nmore'), []);
});

test('parseBlamePorcelain sorts by final line', () => {
  const text = `${H2} 9 3 1\nauthor B\nsummary s2\n\tc\n${H1} 1 1 2\nauthor A\nsummary s1\n\ta\n${H1} 2 2\n\tb\n`;
  const rows = parseBlamePorcelain(text);
  assert.deepEqual(rows.map(r => [r.line, r.author]), [[1, 'A'], [2, 'A'], [3, 'B']]);
});

test('prFromSubject', () => {
  assert.equal(prFromSubject('Fix parser (#42)'), 42);
  assert.equal(prFromSubject('Fix parser (#42)  '), 42);
  assert.equal(prFromSubject('Merge pull request #123 from owner/branch'), 123);
  assert.equal(prFromSubject('Refs #42 in the middle'), null);
  assert.equal(prFromSubject('Fix (#42) then more'), null);
  assert.equal(prFromSubject('Merge branch main'), null);
  assert.equal(prFromSubject(''), null);
  assert.equal(prFromSubject(undefined), null);
});

test('relativeTime', () => {
  assert.equal(relativeTime(NOW_S, NOW), 'just now');
  assert.equal(relativeTime(NOW_S - 44, NOW), 'just now');
  assert.equal(relativeTime(NOW_S + 300, NOW), 'just now');
  assert.equal(relativeTime(NOW_S - 50, NOW), '1 minute ago');
  assert.equal(relativeTime(NOW_S - 5 * 60, NOW), '5 minutes ago');
  assert.equal(relativeTime(NOW_S - 3600, NOW), '1 hour ago');
  assert.equal(relativeTime(NOW_S - 5 * 3600, NOW), '5 hours ago');
  assert.equal(relativeTime(NOW_S - 86400, NOW), '1 day ago');
  assert.equal(relativeTime(NOW_S - 3 * 86400, NOW), '3 days ago');
  assert.equal(relativeTime(NOW_S - 14 * 86400, NOW), '2 weeks ago');
  assert.equal(relativeTime(NOW_S - 60 * 86400, NOW), '2 months ago');
  assert.equal(relativeTime(NOW_S - 365 * 86400, NOW), '1 year ago');
  assert.equal(relativeTime(NOW_S - 3 * 365 * 86400, NOW), '3 years ago');
  assert.equal(relativeTime('nope', NOW), '');
});

test('formatBlameLine', () => {
  const info = {author: 'Alice', email: 'Alice@Example.com', time: NOW_S - 3 * 86400, summary: 'Fix parser (#42)', uncommitted: false};
  assert.equal(formatBlameLine(info, NOW, 'alice@example.com'), 'You, 3 days ago · Fix parser (#42)');
  assert.equal(formatBlameLine(info, NOW, 'bob@example.com'), 'Alice, 3 days ago · Fix parser (#42)');
  assert.equal(formatBlameLine(info, NOW, ''), 'Alice, 3 days ago · Fix parser (#42)');
  assert.equal(formatBlameLine({...info, uncommitted: true}, NOW, ''), 'You · Uncommitted changes');
  assert.equal(formatBlameLine({...info, summary: ''}, NOW, ''), 'Alice, 3 days ago · (no message)');
  assert.equal(formatBlameLine(null, NOW, ''), '');
  const long = `${'word '.repeat(30)}(#7)`;
  const line = formatBlameLine({...info, summary: long}, NOW, '');
  assert.match(line, /… \(#7\)$/);
  assert.ok(line.length < 100);
});

test('shortSummary keeps short text and the PR number', () => {
  assert.equal(shortSummary('short'), 'short');
  assert.equal(shortSummary('x'.repeat(100), 10), `${'x'.repeat(9)}…`);
  assert.equal(shortSummary(`${'y'.repeat(100)} (#12)`, 20), `${'y'.repeat(19)}… (#12)`);
});

test('parseLog with name-status, renames and -L diffs', () => {
  const rec = (h, subject, tail) => `\x1e${h}\x1f${h.slice(0, 7)}\x1fAlice\x1falice@example.com\x1f1700000000\x1f${subject}\x1f${tail}`;
  const text = [
    rec(H2, 'Rename (#9)', '\n\nR087\told/a.js\tnew/a.js\n'),
    rec(H1, 'Merge pull request #5 from x/y', '\n\nM\told/a.js\n'),
    rec('c'.repeat(40), 'Line change', '\n\ndiff --git a/old/a.js b/new/a.js\n--- a/old/a.js\n+++ b/new/a.js\n@@ -1,1 +1,1 @@\n-x\n+y\n'),
    rec('d'.repeat(40), 'Created', '\n\ndiff --git a/n.js b/n.js\n--- /dev/null\n+++ b/n.js\n@@ -0,0 +1 @@\n+z\n'),
    '\x1enot-a-hash\x1fbad',
  ].join('');
  const commits = parseLog(text);
  assert.equal(commits.length, 4);
  assert.deepEqual(commits[0], {
    hash: H2, short: 'bbbbbbb', author: 'Alice', email: 'alice@example.com', time: 1700000000,
    subject: 'Rename (#9)', pr: 9, status: 'R', path: 'new/a.js', oldPath: 'old/a.js',
  });
  assert.equal(commits[1].pr, 5);
  assert.equal(commits[1].status, 'M');
  assert.equal(commits[1].path, 'old/a.js');
  assert.equal(commits[1].oldPath, '');
  assert.equal(commits[2].path, 'new/a.js');
  assert.equal(commits[2].oldPath, 'old/a.js');
  assert.equal(commits[3].path, 'n.js');
  assert.equal(commits[3].oldPath, '');
  // Trailing-separator style without a tail.
  const plain = parseLog(`${H1}\x1fabc1234\x1fA\x1fa@x\x1f1\x1fSubject\x1e\n${H2}\x1fbbb1234\x1fB\x1fb@x\x1f2\x1fOther (#3)\x1e`);
  assert.deepEqual(plain.map(c => [c.short, c.subject, c.pr]), [['abc1234', 'Subject', null], ['bbb1234', 'Other (#3)', 3]]);
  assert.deepEqual(parseLog(''), []);
});

test('validRelPath', () => {
  for (const ok of ['a.js', 'src/a.js', 'src\\a.js', 'dir with space/ü.txt', '-dash.js', '.github/x.yml']) assert.equal(validRelPath(ok), true, ok);
  for (const bad of ['', '/abs', 'C:/x', 'c:\\x', '../up', 'a/../b', 'a/./b', 'a//b', 'a/', 'nul\0', 'line\nbreak', null, 5, 'x'.repeat(5000)]) {
    assert.equal(validRelPath(bad), false, String(bad));
  }
});

test('githubRepoUrl', () => {
  assert.equal(githubRepoUrl('https://github.com/owner/repo.git'), 'https://github.com/owner/repo');
  assert.equal(githubRepoUrl('https://github.com/owner/repo'), 'https://github.com/owner/repo');
  assert.equal(githubRepoUrl('https://user:secret@github.com/owner/repo.git\n'), 'https://github.com/owner/repo');
  assert.equal(githubRepoUrl('git@github.com:owner/repo.git'), 'https://github.com/owner/repo');
  assert.equal(githubRepoUrl('github.com:owner/repo'), 'https://github.com/owner/repo');
  assert.equal(githubRepoUrl('ssh://git@github.com/owner/repo.git'), 'https://github.com/owner/repo');
  assert.equal(githubRepoUrl('ssh://git@github.com:22/owner/repo'), 'https://github.com/owner/repo');
  assert.equal(githubRepoUrl('https://GitHub.com/Owner/Re.po/'), 'https://github.com/Owner/Re.po');
  assert.equal(githubRepoUrl('https://gitlab.com/owner/repo.git'), null);
  assert.equal(githubRepoUrl('https://github.com.evil.com/owner/repo'), null);
  assert.equal(githubRepoUrl('https://github.com/owner'), null);
  assert.equal(githubRepoUrl('https://github.com/own er/repo'), null);
  assert.equal(githubRepoUrl('file:///tmp/repo'), null);
  assert.equal(githubRepoUrl('C:/repos/x'), null);
  assert.equal(githubRepoUrl(''), null);
});

test('LOG_FORMAT uses the record and field separators', () => {
  assert.ok(LOG_FORMAT.startsWith('%x1e%H%x1f'));
  assert.equal(LOG_FORMAT.split('%x1f').length, 7);
});

test('runGit against a real repository', {timeout: 60000}, async t => {
  try { await runGit(os.tmpdir(), ['--version']); } catch { t.skip('git is not installed'); return; }
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'overkill-blame-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  // Keep the caller's identity, hooks and global config out of the test repo.
  const saved = {...process.env};
  t.after(() => { for (const k of Object.keys(process.env)) if (!(k in saved)) delete process.env[k]; Object.assign(process.env, saved); });
  for (const k of Object.keys(process.env)) if (/^GIT_(AUTHOR|COMMITTER)_|^GIT_(DIR|WORK_TREE|INDEX_FILE|CONFIG.*)$/.test(k)) delete process.env[k];
  const emptyConfig = path.join(dir, '..', `${path.basename(dir)}.gitconfig`);
  fs.writeFileSync(emptyConfig, '');
  t.after(() => fs.rmSync(emptyConfig, {force: true}));
  process.env.GIT_CONFIG_GLOBAL = emptyConfig;
  process.env.GIT_CONFIG_NOSYSTEM = '1';
  const git = (args, opts) => runGit(dir, args, opts);
  const commit = (msg, who) => git([
    '-c', `user.name=${who[0]}`, '-c', `user.email=${who[1]}`, '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=',
    'commit', '-q', '--no-verify', '-m', msg,
  ]);
  const alice = ['Alice', 'alice@example.com'];
  const me = ['Tester', 'tester@example.com'];

  await git(['init', '-q']);
  await git(['config', 'user.name', me[0]]);
  await git(['config', 'user.email', me[1]]);
  await git(['config', 'core.autocrlf', 'false']);
  fs.writeFileSync(path.join(dir, 'a.txt'), 'one\ntwo\n');
  await git(['add', 'a.txt']);
  await commit('Initial commit', alice);
  fs.writeFileSync(path.join(dir, 'a.txt'), 'one\ntwo\nthree\n');
  await git(['add', 'a.txt']);
  await commit('Add three (#7)', me);
  const [h2, h1] = (await git(['log', '--format=%H'])).trim().split(/\r?\n/);
  const userEmail = (await git(['config', 'user.email'])).trim();
  assert.equal(userEmail, me[1]);

  // Committed blame.
  const rows = parseBlamePorcelain(await git(['blame', '--porcelain', '--', 'a.txt']));
  assert.equal(rows.length, 3);
  assert.deepEqual(rows.map(r => r.hash), [h1, h1, h2]);
  assert.equal(rows[0].author, 'Alice');
  assert.equal(rows[0].email, 'alice@example.com');
  assert.equal(rows[0].summary, 'Initial commit');
  assert.ok(Math.abs(rows[0].time - Date.now() / 1000) < 600);
  assert.equal(rows[2].summary, 'Add three (#7)');
  assert.equal(prFromSubject(rows[2].summary), 7);
  assert.equal(rows.some(r => r.uncommitted), false);
  assert.match(formatBlameLine(rows[2], Date.now(), userEmail), /^You, (just now|\d+ minutes? ago) · Add three \(#7\)$/);
  assert.match(formatBlameLine(rows[0], Date.now(), userEmail), /^Alice, .* · Initial commit$/);

  // Unsaved editor text through --contents - : the new line is uncommitted.
  const edited = parseBlamePorcelain(await git(['blame', '--porcelain', '--contents', '-', '--', 'a.txt'], {input: 'one\ntwo\nthree\nfour\n'}));
  assert.equal(edited.length, 4);
  assert.deepEqual(edited.slice(0, 3).map(r => r.hash), [h1, h1, h2]);
  assert.equal(edited[3].uncommitted, true);
  assert.equal(formatBlameLine(edited[3], Date.now(), userEmail), 'You · Uncommitted changes');

  // Rename, then file history follows it.
  await git(['mv', 'a.txt', 'b.txt']);
  await commit('Rename a to b', alice);
  const history = parseLog(await git(['log', '--follow', '--no-color', '--name-status', `--format=${LOG_FORMAT}`, '--', 'b.txt']));
  assert.deepEqual(history.map(c => c.subject), ['Rename a to b', 'Add three (#7)', 'Initial commit']);
  assert.equal(history[0].status, 'R');
  assert.equal(history[0].oldPath, 'a.txt');
  assert.equal(history[0].path, 'b.txt');
  assert.equal(history[1].hash, h2);
  assert.equal(history[1].short, h2.slice(0, history[1].short.length));
  assert.equal(history[1].pr, 7);
  assert.equal(history[1].path, 'a.txt');
  assert.equal(history[1].author, 'Tester');
  assert.equal(history[1].email, me[1]);
  assert.equal(history[2].status, 'A');

  // Line history for line 3 (added in the #7 commit).
  const lineHistory = parseLog(await git(['log', '--no-color', `--format=${LOG_FORMAT}`, '-L3,3:b.txt']));
  assert.ok(lineHistory.length >= 1);
  assert.ok(lineHistory.some(c => c.hash === h2 && c.pr === 7));
  assert.equal(lineHistory.find(c => c.hash === h2).path, 'a.txt');

  // What the read-only diff provider serves for each side.
  assert.equal(await git(['show', `${h2}^:a.txt`]), 'one\ntwo\n');
  assert.equal(await git(['show', `${h2}:a.txt`]), 'one\ntwo\nthree\n');
  await assert.rejects(git(['show', `${h1}^:a.txt`]));
  const shown = await git(['show', '--no-color', '--stat', '--patch', '--format=fuller', h2, '--']);
  assert.match(shown, /Add three \(#7\)/);
  assert.match(shown, /\+three/);
  assert.match(shown, /1 file changed/);

  // Not a repository and untracked files.
  fs.writeFileSync(path.join(dir, 'new.txt'), 'x\n');
  assert.equal(await git(['ls-files', '-z', '--', 'new.txt']), '');
  assert.notEqual(await git(['ls-files', '-z', '--', 'b.txt']), '');
  await assert.rejects(git(['blame', '--porcelain', '--', 'new.txt']));
});

// A small stand-in for the `vscode` API, enough to drive LineBlame.
function fakeVscode(state) {
  const event = () => () => ({dispose() {}});
  class Uri {
    constructor(o) { Object.assign(this, {scheme: o.scheme, path: o.path || '', query: o.query || '', fsPath: o.fsPath || ''}); }
    static from(o) { return new Uri(o); }
    static file(p) { return new Uri({scheme: 'file', path: p.replace(/\\/g, '/'), fsPath: p}); }
    static parse(s) { const u = state.uris.get(s); if (!u) throw new Error(`unknown uri ${s}`); return u; }
    toString() { const s = `${this.scheme}:${this.path}${this.query ? `?${this.query}` : ''}`; state.uris.set(s, this); return s; }
  }
  class Position { constructor(line, character) { this.line = line; this.character = character; } }
  class Range { constructor(a, b) { this.start = a; this.end = b; } }
  class MarkdownString {
    constructor(v = '', icons = false) { this.value = v; this.supportThemeIcons = icons; }
    appendMarkdown(s) { this.value += s; return this; }
    appendText(s) { this.value += s.replace(/[\\`*_{}[\]()#+\-.!<>]/g, '\\$&'); return this; }
  }
  const commands = new Map();
  return {
    Uri, Position, Range, MarkdownString,
    Hover: class { constructor(c) { this.contents = c; } },
    ThemeColor: class { constructor(id) { this.id = id; } },
    StatusBarAlignment: {Left: 1, Right: 2},
    DecorationRangeBehavior: {ClosedOpen: 2},
    ConfigurationTarget: {Global: 1, Workspace: 2},
    window: {
      activeTextEditor: null,
      createTextEditorDecorationType: o => ({options: o, dispose() {}}),
      createStatusBarItem: () => (state.status = {text: '', show() { this.visible = true; }, hide() { this.visible = false; }, dispose() {}}),
      onDidChangeTextEditorSelection: event(), onDidChangeActiveTextEditor: event(), onDidChangeWindowState: event(),
      showQuickPick: async items => { state.picked = items; return items[state.pickIndex || 0]; },
      showTextDocument: async doc => { state.shown = doc; },
      showWarningMessage: m => { state.warnings.push(m); },
      showInformationMessage: m => { state.infos.push(m); },
      setStatusBarMessage: () => {},
    },
    workspace: {
      isTrusted: true, workspaceFolders: [], textDocuments: [],
      registerTextDocumentContentProvider: (scheme, p) => { state.providers[scheme] = p; return {dispose() {}}; },
      getConfiguration: () => ({get: (k, d) => (k in state.config ? state.config[k] : d), inspect: () => ({}), update: async (k, v) => { state.config[k] = v; }}),
      onDidChangeTextDocument: event(), onDidSaveTextDocument: event(), onDidCloseTextDocument: event(), onDidChangeConfiguration: event(),
      openTextDocument: async uri => ({uri, languageId: 'diff', text: await state.providers[uri.scheme].provideTextDocumentContent(uri)}),
    },
    languages: {
      registerHoverProvider: (sel, p) => { state.hover = p; return {dispose() {}}; },
      setTextDocumentLanguage: async (doc, id) => ({...doc, languageId: id}),
    },
    commands: {
      registerCommand: (id, fn) => { commands.set(id, fn); return {dispose() {}}; },
      executeCommand: async (id, ...args) => { if (commands.has(id)) return commands.get(id)(...args); state.executed.push([id, ...args]); },
    },
    env: {clipboard: {writeText: async s => { state.clipboard = s; }}},
  };
}

function fakeEditor(vs, fsPath, text, line, version = 1, dirty = false) {
  const lines = text.split('\n');
  if (lines[lines.length - 1] === '') lines.pop();
  const document = {
    uri: vs.Uri.file(fsPath), version, isDirty: dirty, languageId: 'plaintext', lineCount: lines.length,
    getText: () => text,
    lineAt: l => ({range: {end: new vs.Position(l, lines[l].length)}}),
  };
  const selection = {active: new vs.Position(line, 0), start: new vs.Position(line, 0), end: new vs.Position(line, 0)};
  const editor = {document, selection, selections: [selection], decorations: [], setDecorations(type, list) { this.decorations = list; }};
  vs.window.activeTextEditor = editor;
  vs.workspace.textDocuments = [document];
  return editor;
}

test('LineBlame with a stand-in vscode API', {timeout: 60000}, async t => {
  try { await runGit(os.tmpdir(), ['--version']); } catch { t.skip('git is not installed'); return; }
  const Module = require('node:module');
  const state = {uris: new Map(), providers: {}, config: {}, warnings: [], infos: [], executed: []};
  const vs = fakeVscode(state);
  const load = Module._load;
  const modPath = require.resolve('../git-blame.js');
  delete require.cache[modPath];
  Module._load = function (request, ...rest) { return request === 'vscode' ? vs : load.call(this, request, ...rest); };
  let mod;
  try { mod = require('../git-blame.js'); } finally { Module._load = load; delete require.cache[modPath]; }

  const saved = {...process.env};
  t.after(() => { for (const k of Object.keys(process.env)) if (!(k in saved)) delete process.env[k]; Object.assign(process.env, saved); });
  for (const k of Object.keys(process.env)) if (/^GIT_(AUTHOR|COMMITTER)_|^GIT_(DIR|WORK_TREE|INDEX_FILE|CONFIG.*)$/.test(k)) delete process.env[k];
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'overkill-blame-vs-'));
  const emptyConfig = `${dir}.gitconfig`;
  fs.writeFileSync(emptyConfig, '');
  t.after(() => { fs.rmSync(dir, {recursive: true, force: true}); fs.rmSync(emptyConfig, {force: true}); });
  process.env.GIT_CONFIG_GLOBAL = emptyConfig;
  process.env.GIT_CONFIG_NOSYSTEM = '1';
  const git = args => runGit(dir, args);
  await git(['init', '-q']);
  await git(['config', 'user.name', 'Tester']);
  await git(['config', 'user.email', 'tester@example.com']);
  await git(['config', 'core.autocrlf', 'false']);
  await git(['remote', 'add', 'origin', 'https://token@github.com/acme/widgets.git']);
  fs.mkdirSync(path.join(dir, 'src'));
  const file = path.join(dir, 'src', 'a.txt');
  fs.writeFileSync(file, 'one\ntwo\n');
  await git(['add', '.']);
  await git(['-c', 'user.name=Alice', '-c', 'user.email=alice@example.com', '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=', 'commit', '-q', '--no-verify', '-m', 'Initial commit']);
  fs.writeFileSync(file, 'one\ntwo\nthree\n');
  await git(['-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=', 'commit', '-q', '--no-verify', '-am', 'Add three (#7)', '-m', 'Longer body.']);
  const [h2] = (await git(['log', '--format=%H'])).trim().split(/\r?\n/);

  const blame = mod.registerGitBlame({subscriptions: []});
  assert.ok(blame);
  blame.dispose(); // stop the start-up timer; the test drives update() itself
  assert.equal(blame.decoration.options.after.color.id, 'editorCodeLens.foreground');

  // Line 3 (index 2) was added by "me" in #7.
  const editor = fakeEditor(vs, file, 'one\ntwo\nthree\n', 2);
  await blame.update();
  assert.equal(editor.decorations.length, 1);
  assert.match(editor.decorations[0].renderOptions.after.contentText, /^You, .* · Add three \(#7\)$/);
  assert.equal(editor.decorations[0].range.start.character, 5);
  assert.match(state.status.text, /^\$\(git-commit\) You, /);
  assert.equal(state.status.visible, true);
  assert.deepEqual(state.status.command.arguments, [{repo: blame.current.blame.root, hash: h2}]);

  // Hover: full hash, PR and commit links on github.com, our command links only.
  const md = (await blame.provideHover(editor.document, new vs.Position(2, 0))).contents;
  assert.deepEqual(md.isTrusted, {enabledCommands: ['overkill.showCommit', 'overkill.fileHistory', 'overkill.lineHistory', 'overkill.copyCommitHash']});
  assert.ok(md.value.includes(h2));
  assert.ok(md.value.includes('(https://github.com/acme/widgets/pull/7)'));
  assert.ok(md.value.includes(`(https://github.com/acme/widgets/commit/${h2})`));
  assert.ok(!md.value.includes('token'));
  assert.ok(md.value.includes('Longer body'));
  assert.ok(md.value.includes('command:overkill.showCommit?'));
  assert.equal(await blame.provideHover(editor.document, new vs.Position(0, 0)), null);

  // Dirty editor: the extra line is uncommitted.
  const dirty = fakeEditor(vs, file, 'one\ntwo\nthree\nfour\n', 3, 2, true);
  await blame.update();
  assert.equal(dirty.decorations[0].renderOptions.after.contentText, 'You · Uncommitted changes');
  assert.equal(state.status.command, undefined);

  // Show commit opens the patch as a diff document.
  fakeEditor(vs, file, 'one\ntwo\nthree\n', 2, 3);
  await vs.commands.executeCommand('overkill.showCommit');
  assert.equal(state.shown.languageId, 'diff');
  assert.match(state.shown.text, /Add three \(#7\)/);
  assert.match(state.shown.text, /\+three/);

  await vs.commands.executeCommand('overkill.copyCommitHash');
  assert.equal(state.clipboard, h2);

  // File history: the picked commit is diffed against its parent.
  state.pickIndex = 0;
  await vs.commands.executeCommand('overkill.fileHistory');
  assert.equal(state.picked.length, 2);
  assert.match(state.picked[0].description, /· You, /);
  assert.equal(state.picked[0].detail, 'Pull request #7');
  const [cmd, left, right] = state.executed.pop();
  assert.equal(cmd, 'vscode.diff');
  assert.equal(await state.providers['overkill-git'].provideTextDocumentContent(left), 'one\ntwo\n');
  assert.equal(await state.providers['overkill-git'].provideTextDocumentContent(right), 'one\ntwo\nthree\n');

  // Line history for the selected line.
  await vs.commands.executeCommand('overkill.lineHistory');
  assert.ok(state.picked.some(i => i.commit.hash === h2));

  // Untracked files and a repository this window never saw get nothing.
  const untracked = path.join(dir, 'src', 'new.txt');
  fs.writeFileSync(untracked, 'x\n');
  const ed2 = fakeEditor(vs, untracked, 'x\n', 0, 1);
  await blame.update();
  assert.equal(ed2.decorations.length, 0);
  assert.equal(state.status.visible, false);
  const foreign = vs.Uri.from({scheme: 'overkill-git', path: '/x', query: new URLSearchParams({repo: os.tmpdir(), rev: h2, path: 'src/a.txt'}).toString()});
  assert.equal(await state.providers['overkill-git'].provideTextDocumentContent(foreign), '');

  // Toggling off clears the decoration.
  await vs.commands.executeCommand('overkill.toggleLineBlame');
  assert.equal(state.config['lineBlame.enabled'], false);
  blame.enabled = blame.readEnabled();
  const ed3 = fakeEditor(vs, file, 'one\ntwo\nthree\n', 2, 4);
  await blame.update();
  assert.equal(ed3.decorations.length, 0);
  assert.deepEqual(state.warnings, []);
});
