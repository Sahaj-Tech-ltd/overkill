'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {PromptLibrary, expand} = require('../src/prompts.cjs');

test('save, rename, list, remove and reload saved prompts', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-prompts-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const file = path.join(dir, 'prompts.json');
  const lib = new PromptLibrary({file});
  await lib.save({name: 'Review-PR', description: 'Review', text: 'Review PR $ARGUMENTS carefully.'});
  await lib.save({name: 'tests', text: 'Run the tests.'});
  assert.deepEqual((await lib.list()).map(p => p.name), ['review-pr', 'tests']);
  await assert.rejects(lib.save({name: 'tests', text: 'x'}), /already/);
  await assert.rejects(lib.save({name: 'fork', text: 'x'}), /built-in/);
  await assert.rejects(lib.save({name: 'bad name', text: 'x'}), /lowercase/);
  await assert.rejects(lib.save({name: 'empty', text: ' '}), /prompt text/);
  await lib.save({previous: 'tests', name: 'run-tests', text: 'Run all the tests.'});
  assert.deepEqual((await lib.list()).map(p => p.name), ['review-pr', 'run-tests']);
  await lib.remove('review-pr');
  await assert.rejects(lib.remove('review-pr'), /gone/);
  const again = new PromptLibrary({file});
  assert.deepEqual((await again.list()).map(p => [p.name, p.text]), [['run-tests', 'Run all the tests.']]);
});

test('arguments fill $ARGUMENTS or are appended', () => {
  assert.equal(expand('Review PR $ARGUMENTS now. ($ARGUMENTS)', ' 42 '), 'Review PR 42 now. (42)');
  assert.equal(expand('Run the tests.', 'only unit'), 'Run the tests.\n\nonly unit');
  assert.equal(expand('Run the tests.', ''), 'Run the tests.');
});
