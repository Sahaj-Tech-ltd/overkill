import assert from 'node:assert/strict';
import test from 'node:test';
import React from 'react';
import { render } from 'ink';
import { PassThrough, Writable } from 'node:stream';
import { ConfigTab } from '../dist/components/settings/ConfigTab.js';

const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
async function waitFor(predicate) {
  const end = Date.now() + 3000;
  while (!predicate()) {
    if (Date.now() > end) throw new Error('Settings UI did not reach expected state');
    await pause(20);
  }
}

function mount(backend) {
  const stdin = new PassThrough();
  stdin.isTTY = true; stdin.setRawMode = () => {}; stdin.ref = () => {}; stdin.unref = () => {};
  const out = { text: '' };
  const stdout = new Writable({ write(chunk, _encoding, done) { out.text += chunk.toString(); done(); } });
  stdout.columns = 160; stdout.rows = 70; stdout.isTTY = false;
  const app = render(React.createElement(ConfigTab, { backend, contentHeight: 60 }),
    { stdin, stdout, stderr: stdout, debug: true, patchConsole: false, exitOnCtrlC: false });
  return { app, stdin, out };
}

test('Enter on a typed row edits it and persists thinking.budget_tokens', async () => {
  const calls = [];
  const backend = { async call(method, params) {
    calls.push({ method, params });
    if (method === 'config.get') return {
      version: 1, agent: {}, ui: {}, system_prompt: '',
      thinking: { level: 'medium', budget_tokens: 4096, level_budget_tokens: 4096, budget_tokens_override: null },
    };
    if (method === 'config.update') return {};
    throw new Error(`Unexpected call: ${method}`);
  }};
  const { app, stdin, out } = mount(backend);
  await pause(60); // the pane claims focus in an effect after the first frame
  try {
    await waitFor(() => out.text.includes('default (4096 tokens)'));
    stdin.write('thinking budget'); await pause(40);
    stdin.write('\u001b[B'); await pause(40); // into the list
    stdin.write('\r'); await pause(40);       // open the editor
    stdin.write('12000'); await pause(40);
    stdin.write('\r'); await pause(80);       // save
    const update = calls.find((call) => call.method === 'config.update');
    assert.ok(update, 'expected a config.update call');
    assert.deepEqual(update.params, { patch: { thinking: { budget_tokens: 12000 } } });
  } finally { app.unmount(); stdin.end(); }
});

test('daily cost limit keeps cents and rejects junk', async () => {
  const calls = [];
  const backend = { async call(method, params) {
    calls.push({ method, params });
    if (method === 'config.get') return { version: 1, agent: {}, ui: {}, thinking: { level: 'off' }, system_prompt: '' };
    if (method === 'config.update') return {};
    throw new Error(`Unexpected call: ${method}`);
  }};
  const { app, stdin, out } = mount(backend);
  await pause(60); // the pane claims focus in an effect after the first frame
  try {
    await waitFor(() => out.text.includes('Daily cost limit'));
    stdin.write('daily cost'); await pause(40);
    stdin.write('\u001b[B'); await pause(40);
    stdin.write('\r'); await pause(40);
    stdin.write('abc'); await pause(40);
    stdin.write('\r'); await pause(60);
    assert.equal(calls.filter((c) => c.method === 'config.update').length, 0, 'junk must not be sent');
    stdin.write('\r'); await pause(40);
    stdin.write('$2.50'); await pause(40);
    stdin.write('\r'); await pause(80);
    const update = calls.find((call) => call.method === 'config.update');
    assert.deepEqual(update.params, { patch: { cost: { daily_limit: 2.5 } } });
  } finally { app.unmount(); stdin.end(); }
});
