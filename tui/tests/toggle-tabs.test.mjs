import assert from 'node:assert/strict';
import test from 'node:test';
import React from 'react';
import { render } from 'ink';
import { PassThrough, Writable } from 'node:stream';
import { FeaturesTab, ExtensionsTab } from '../dist/components/settings/ToggleListTab.js';

const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
async function waitFor(predicate) {
  const end = Date.now() + 10000;
  while (!predicate()) {
    if (Date.now() > end) throw new Error('Toggle tab did not reach expected state');
    await pause(20);
  }
}
function mount(component, backend) {
  const stdin = new PassThrough();
  stdin.isTTY = true; stdin.setRawMode = () => {}; stdin.ref = () => {}; stdin.unref = () => {};
  const out = { text: '' };
  const stdout = new Writable({ write(chunk, _e, done) { out.text += chunk.toString(); done(); } });
  stdout.columns = 160; stdout.rows = 40; stdout.isTTY = false;
  const app = render(React.createElement(component, { backend, contentHeight: 20 }),
    { stdin, stdout, stderr: stdout, debug: true, patchConsole: false, exitOnCtrlC: false });
  return { app, stdin, out };
}

test('Features tab lists flags and toggles one through features.set', async () => {
  const calls = [];
  const backend = { async call(method, params) {
    calls.push({ method, params });
    if (method === 'features.list') return { flags: [
      { name: 'speculation', enabled: false, default: false, tags: { description: 'Predict the next action' } },
      { name: 'blast_radius', enabled: true, default: true },
    ] };
    if (method === 'features.set') return { persisted: true, flag: {} };
    throw new Error(`Unexpected call: ${method}`);
  }};
  const { app, stdin, out } = mount(FeaturesTab, backend);
  await pause(250); // let Ink attach its stdin listener before the first key
  try {
    await waitFor(() => out.text.includes('Predict the next action'));
    stdin.write(' ');
    await waitFor(() => calls.some((c) => c.method === 'features.set'));
    const set = calls.find((c) => c.method === 'features.set');
    assert.deepEqual(set.params, { name: 'speculation', enabled: true });
    await waitFor(() => out.text.includes('saved to features.toml'));
  } finally { app.unmount(); stdin.end(); }
});

test('Extensions tab toggles by kind and id and explains fixed rows', async () => {
  const calls = [];
  const backend = { async call(method, params) {
    calls.push({ method, params });
    if (method === 'extensions.list') return { extensions: [
      { kind: 'mcp', id: 'fs', name: 'fs', description: 'files', source: 'user', enabled: true, can_toggle: true },
      { kind: 'skill', id: 'core', name: 'core', description: '', source: 'bundled', enabled: true, can_toggle: false, unsupported_reason: 'Bundled skills stay on.' },
    ] };
    if (method === 'extensions.toggle') return { extension: {} };
    throw new Error(`Unexpected call: ${method}`);
  }};
  const { app, stdin, out } = mount(ExtensionsTab, backend);
  await pause(250); // let Ink attach its stdin listener before the first key
  try {
    await waitFor(() => out.text.includes('mcp/fs'));
    stdin.write(' ');
    await waitFor(() => calls.some((c) => c.method === 'extensions.toggle'));
    assert.deepEqual(calls.find((c) => c.method === 'extensions.toggle').params, { kind: 'mcp', id: 'fs', enabled: false });
    stdin.write('\u001b[B'); await pause(40);
    stdin.write(' '); await pause(80);
    await waitFor(() => out.text.includes('Bundled skills stay on.'));
    assert.equal(calls.filter((c) => c.method === 'extensions.toggle').length, 1);
  } finally { app.unmount(); stdin.end(); }
});
