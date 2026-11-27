'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {execFileSync} = require('node:child_process');
const {CodeIntelPanel, CODEINTEL_METHODS} = require('../src/codeintel-panel.cjs');

// A panel whose CLI is a recorder that answers with canned JSON.
function fakePanel(workspace = 'C:\\work\\repo', reply = () => ({})) {
  const calls = [];
  const panel = new CodeIntelPanel({workspace: () => workspace, run: async (args, options) => {
    calls.push({args, options});
    const out = reply(args);
    if (out instanceof Error) return {ok: false, stdout: '', stderr: `WRN noise\n${out.message}\n`};
    return {ok: true, stdout: `log line\n${JSON.stringify(out)}`, stderr: ''};
  }});
  return {panel, calls};
}

test('every method is exposed as a handler', () => {
  const {panel} = fakePanel();
  assert.deepEqual(Object.keys(panel.handlers()).sort(), [...CODEINTEL_METHODS].sort());
});

test('search builds the CLI call and ends flags before the query', async () => {
  const {panel, calls} = fakePanel('C:\\work\\repo', () => ({matches: [{path: 'a.go', line: 3}], files: 1}));
  const res = await panel.search({query: '-file:_test Serve', max: 20, context: 2, all: true});
  assert.equal(res.matches[0].path, 'a.go');
  assert.deepEqual(calls[0].args, ['search', '--json', '--workspace', 'C:\\work\\repo', '--max', '20', '--context', '2', '--all', '--', '-file:_test Serve']);
  await assert.rejects(panel.search({query: '  '}), /Invalid search/);
  await assert.rejects(panel.search({query: 'a\nb'}), /Invalid search/);
  await assert.rejects(panel.search({query: 'x', max: 9999}), /whole number/);
  await assert.rejects(panel.search({query: 'x'.repeat(2001)}), /Invalid search/);
});

test('navigation, slices and docs validate input', async () => {
  const {panel, calls} = fakePanel('/w', args => (args[0] === 'docs' && args[1] === 'resolve' ? [{id: '/local/w'}] : {ok: true}));
  await panel.nav('callers', {symbol: 'Server.Serve'});
  assert.deepEqual(calls.at(-1).args, ['search', 'callers', '--json', '--workspace', '/w', '--max', '200', '--', 'Server.Serve']);
  await panel.nav('symbol', {symbol: 'internal/x.go:12:4', all: true});
  assert.deepEqual(calls.at(-1).args.slice(-3), ['--all', '--', 'internal/x.go:12:4']);
  await assert.rejects(panel.nav('rm', {symbol: 'x'}), /Unknown navigation/);
  await panel.slice({path: 'internal/x.go', start: 10, end: 20});
  assert.deepEqual(calls.at(-1).args.slice(-4), ['--', 'internal/x.go', '10', '20']);
  for (const bad of ['../etc/passwd', '/etc/passwd', 'C:\\Windows\\x', 'a/../../b', '']) await assert.rejects(panel.slice({path: bad}), /Invalid file/, bad);
  await assert.rejects(panel.slice({path: 'a.go', start: 9, end: 3}), /comes before/);
  assert.deepEqual(await panel.docsResolve({name: 'cobra'}), [{id: '/local/w'}]);
  await panel.docsQuery({libraryId: '/go/github.com/spf13/cobra', query: 'persistent flags', tokens: 2000, version: 'v1.8.0'});
  assert.deepEqual(calls.at(-1).args, ['docs', 'query', '--json', '--workspace', '/w', '--tokens', '2000', '--version', 'v1.8.0', '--', '/go/github.com/spf13/cobra', 'persistent flags']);
  await assert.rejects(panel.docsQuery({libraryId: 'cobra', query: 'x'}), /start with \//);
});

test('reindex and status pick out the current repository', async () => {
  const {panel, calls} = fakePanel('C:\\Work\\Repo\\sub', args => args[1] === 'status'
    ? {dir: 'cache', repos: [{name: 'other', root: 'D:/other'}, {name: 'repo', root: 'C:\\work\\repo', indexed: true, files: 3}]}
    : {index: {files: 3}});
  const st = await panel.status();
  assert.equal(st.current.name, 'repo');
  assert.equal(st.repos.length, 2);
  await panel.reindex({force: true});
  assert.deepEqual(calls.at(-1).args, ['index', '--json', '--force', 'C:\\Work\\Repo\\sub']);
  assert.equal(calls.at(-1).options.timeoutMs, 600000);
});

test('errors from the CLI surface their last meaningful line', async () => {
  const {panel} = fakePanel('/w', () => new Error('branch "nope" is not indexed'));
  await assert.rejects(panel.search({query: 'branch:nope x'}), /branch "nope" is not indexed/);
});

test('no workspace means a clear message, not a CLI call', async () => {
  const {panel, calls} = fakePanel('');
  await assert.rejects(panel.search({query: 'x'}), /Choose a workspace/);
  await assert.rejects(panel.reindex(), /Choose a workspace/);
  assert.equal(calls.length, 0);
  const st = await panel.status();
  assert.equal(st.current, null);
});

// Optional end-to-end run against a real build: set OVERKILL_TEST_BINARY.
test('end to end against the overkill binary', {skip: !process.env.OVERKILL_TEST_BINARY && 'set OVERKILL_TEST_BINARY to run'}, async t => {
  const dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'ok-ci-')));
  const cache = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-ci-cache-'));
  t.after(() => { for (const d of [dir, cache]) fs.rmSync(d, {recursive: true, force: true, maxRetries: 5, retryDelay: 100}); });
  execFileSync('git', ['init', '-q', '-b', 'main'], {cwd: dir});
  fs.mkdirSync(path.join(dir, 'pkg'));
  fs.writeFileSync(path.join(dir, 'pkg', 'a.go'), 'package pkg\n\nfunc Hello() string { return "hi" }\n');
  fs.writeFileSync(path.join(dir, 'main.go'), 'package main\n\nimport "x/pkg"\n\nfunc main() { _ = pkg.Hello() }\n');
  fs.writeFileSync(path.join(dir, 'README.md'), '# Demo\n\n## Say hello\n\nCall Hello.\n\n```go\nfmt.Println(pkg.Hello())\n```\n');
  const {runOverkill} = require('../src/backend-tools.cjs');
  const panel = new CodeIntelPanel({workspace: () => dir, run: (args, options) => runOverkill(process.env.OVERKILL_TEST_BINARY, args, {cwd: dir, env: {OVERKILL_CODEINTEL_DIR: cache, OVERKILL_HOME: cache}, ...options})});
  const idx = await panel.reindex();
  assert.equal(idx.index.files, 3);
  const res = await panel.search({query: 'Hello'});
  assert.equal(res.matches[0].path, 'pkg/a.go');
  assert.equal(res.matches[0].symbol.name, 'Hello');
  const callers = await panel.nav('callers', {symbol: 'Hello'});
  assert.equal(callers.locations[0].caller, 'main');
  const sl = await panel.slice({path: 'pkg/a.go', start: 1, end: 3});
  assert.match(sl.text, /func Hello/);
  const libs = await panel.docsResolve({name: path.basename(dir)});
  assert.ok(libs.length >= 1);
  const docs = await panel.docsQuery({libraryId: libs[0].id, query: 'say hello'});
  assert.match(docs.text, /Hello/);
  const st = await panel.status();
  assert.equal(st.current.indexed, true);
});
