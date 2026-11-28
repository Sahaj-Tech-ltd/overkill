'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const view = require('../src/diff-view.js');

const DIFF = [
  'diff --git a/src/a.go b/src/a.go',
  'index 1111111..2222222 100644',
  '--- a/src/a.go',
  '+++ b/src/a.go',
  '@@ -1,4 +1,5 @@ func main',
  ' package a',
  '-old one',
  '-old two',
  '+new one',
  '+new two',
  '+new three',
  ' tail',
  '\\ No newline at end of file',
  'diff --git a/new.txt b/new.txt',
  'new file mode 100644',
  '--- /dev/null',
  '+++ b/new.txt',
  '@@ -0,0 +1 @@',
  '+fresh',
  'diff --git a/img.png b/img.png',
  'Binary files a/img.png and b/img.png differ',
  '',
].join('\n');

test('line kinds colour the unified view', () => {
  assert.equal(view.lineKind('+added'), 'add');
  assert.equal(view.lineKind('-gone'), 'del');
  assert.equal(view.lineKind('+++ b/x'), 'meta');
  assert.equal(view.lineKind('--- a/x'), 'meta');
  assert.equal(view.lineKind('@@ -1 +1 @@'), 'hunk');
  assert.equal(view.lineKind('diff --git a/x b/x'), 'meta');
  assert.equal(view.lineKind(' same'), 'context');
});

test('side-by-side pairs removals with additions and keeps line numbers', () => {
  const files = view.sideBySide(DIFF);
  assert.deepEqual(files.map(file => file.file), ['src/a.go', 'new.txt', 'img.png']);
  const rows = files[0].rows;
  assert.equal(rows[0].type, 'hunk');
  assert.deepEqual(rows[1], {type: 'pair', left: {num: 1, text: 'package a', kind: 'context'}, right: {num: 1, text: 'package a', kind: 'context'}});
  assert.deepEqual(rows.slice(2, 5).map(row => [row.left?.text ?? null, row.right?.text ?? null]), [['old one', 'new one'], ['old two', 'new two'], [null, 'new three']]);
  assert.deepEqual([rows[2].left.num, rows[2].right.num, rows[4].right.num], [2, 2, 4]);
  assert.deepEqual([rows[5].left.num, rows[5].right.num, rows[5].left.text], [4, 5, 'tail']);
  assert.equal(rows.length, 6, 'the "No newline" note is not a row');
  assert.deepEqual(files[1].rows[1], {type: 'pair', left: null, right: {num: 1, text: 'fresh', kind: 'add'}});
  assert.deepEqual(files[2].rows, [{type: 'meta', text: 'Binary files a/img.png and b/img.png differ'}]);
  assert.deepEqual(view.sideBySide(''), []);
  assert.deepEqual(view.sideBySide('just text\n'), []);
});
