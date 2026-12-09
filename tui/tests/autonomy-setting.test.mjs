import assert from 'node:assert/strict';
import test from 'node:test';
import React from 'react';
import { render } from 'ink';
import { PassThrough, Writable } from 'node:stream';
import { ConfigTab, AUTONOMY_LEVELS } from '../dist/components/settings/ConfigTab.js';

const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
async function waitFor(predicate) {
  const end = Date.now() + 10000;
  while (!predicate()) {
    if (Date.now() > end) throw new Error('Settings UI did not reach expected state');
    await pause(20);
  }
}

test('autonomy select offers only levels the backend config accepts', () => {
  // Must match validAutonomy in internal/config/validate.go.
  assert.deepEqual([...AUTONOMY_LEVELS].sort(), ['auto', 'full', 'readonly', 'safe', 'supervised', 'yolo']);
});

test('autonomy select shows labels and persists the next real level', async () => {
  const calls = [];
  const backend = { async call(method, params) {
    calls.push({ method, params });
    if (method === 'config.get') return {
      version: 1, agent: {}, ui: {}, thinking: { level: 'off' }, system_prompt: '',
      security: { autonomy_level: 'supervised', sandbox_enabled: false },
    };
    if (method === 'config.update') return {};
    throw new Error(`Unexpected call: ${method}`);
  }};
  const stdin = new PassThrough();
  stdin.isTTY = true; stdin.setRawMode = () => {}; stdin.ref = () => {}; stdin.unref = () => {};
  let output = '';
  const stdout = new Writable({ write(chunk, _encoding, done) { output += chunk.toString(); done(); } });
  stdout.columns = 160; stdout.rows = 70; stdout.isTTY = false;
  const app = render(React.createElement(ConfigTab, { backend, contentHeight: 60 }),
    { stdin, stdout, stderr: stdout, debug: true, patchConsole: false, exitOnCtrlC: false });
  await pause(250); // let Ink attach its stdin listener before the first key
  try {
    await waitFor(() => output.includes('Default — runs tools without asking'));
    assert.doesNotMatch(output, /acceptEdits/);
    stdin.write('autonomy'); await pause(40);
    stdin.write('\u001b[B'); await pause(40);
    stdin.write('\u001b[C'); await pause(80);
    const update = calls.find((call) => call.method === 'config.update');
    assert.ok(update, 'expected a config.update call');
    assert.deepEqual(update.params, { patch: { security: { autonomy_level: 'safe' } } });
  } finally { app.unmount(); stdin.end(); }
});
