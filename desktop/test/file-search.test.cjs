'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {execFileSync} = require('node:child_process');
const {searchFiles, score} = require('../src/file-search.cjs');

function tree(files) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-files-'));
  for (const f of files) { fs.mkdirSync(path.join(dir, path.dirname(f)), {recursive: true}); fs.writeFileSync(path.join(dir, f), 'x'); }
  return dir;
}

test('file mentions rank names first and skip generated folders', async t => {
  const dir = tree(['src/app.js', 'src/components/AppHeader.tsx', 'docs/apple.md', 'node_modules/app/index.js', 'README.md']);
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const hits = await searchFiles(dir, 'app');
  assert.equal(hits[0], 'src/app.js');
  assert.ok(hits.includes('src/components/AppHeader.tsx'));
  assert.ok(!hits.some(h => h.startsWith('node_modules/')), 'generated folders are skipped');
  assert.deepEqual(await searchFiles(dir, 'readme'), ['README.md']);
  assert.deepEqual(await searchFiles(dir, 'zzz'), []);
  assert.ok(score('src/app.js', 'sapp') > 0, 'subsequence matches');
});

test('in a git repository the list honours .gitignore', async t => {
  const dir = tree(['keep.js', 'secret.env', 'lib/util.js']);
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  try { execFileSync('git', ['init', '-q'], {cwd: dir}); } catch { t.skip('git not installed'); return; }
  fs.writeFileSync(path.join(dir, '.gitignore'), 'secret.env\n');
  const all = await searchFiles(dir, '', 50);
  assert.ok(all.includes('keep.js') && all.includes('lib/util.js'));
  assert.ok(!all.includes('secret.env'), 'ignored files stay out');
});
