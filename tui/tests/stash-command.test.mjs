// Runs on the TypeScript source with Node's built-in type stripping (Node 22.18+ / 23.6+).
import assert from 'node:assert/strict';
import test from 'node:test';
import { parseStashCommand, runStashCommand, formatStashList, stashSave } from '../src/lib/stash-command.ts';

function fakeBackend() {
  const entries = [];
  const calls = [];
  return {
    calls,
    entries,
    async call(method, params) {
      calls.push([method, params]);
      if (method === 'stash.save') { const entry = { id: `id-${calls.length}`, text: params.text, saved_at: '2026-11-28T10:00:00Z' }; entries.unshift(entry); return { entry, count: entries.length, dropped: 0 }; }
      if (method === 'stash.list') return { entries: [...entries] };
      if (method === 'stash.pop') { const index = entries.findIndex((e) => e.id === params.id); const [entry] = entries.splice(index, 1); return { entry }; }
      throw new Error(`unknown method: ${method}`);
    },
  };
}

test('parseStashCommand recognises save, list, pop and errors', () => {
  assert.deepEqual(parseStashCommand('/stash fix it\nlater'), { action: 'save', text: 'fix it\nlater' });
  assert.deepEqual(parseStashCommand('/stash list'), { action: 'list' });
  assert.deepEqual(parseStashCommand('/stash pop'), { action: 'pop', index: 0 });
  assert.deepEqual(parseStashCommand('/stash pop 2'), { action: 'pop', index: 2 });
  assert.match(parseStashCommand('/stash pop two').error, /stash list/);
  assert.match(parseStashCommand('/stash').error, /Ctrl\+S/);
  assert.equal(parseStashCommand('/stashed'), null);
  assert.equal(parseStashCommand('hello'), null);
});

test('runStashCommand saves, lists and pops through stash.* RPCs', async () => {
  const backend = fakeBackend();
  assert.match((await stashSave(backend, 'first draft')).message, /1 in the stash/);
  await runStashCommand(backend, parseStashCommand('/stash second draft'));
  const list = await runStashCommand(backend, { action: 'list' });
  assert.match(list.message, /0\. second draft/);
  assert.match(list.message, /1\. first draft/);
  const popped = await runStashCommand(backend, { action: 'pop', index: 1 });
  assert.equal(popped.restore, 'first draft');
  assert.deepEqual(backend.entries.map((e) => e.text), ['second draft']);
  assert.match((await runStashCommand(backend, { action: 'pop', index: 5 })).message, /no draft 5/);
  assert.match(formatStashList([]), /empty/);
});
