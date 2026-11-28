'use strict';
// Loads src/canvas-panel.js against a tiny fake DOM to check the Clear canvas
// button reaches canvas.reset through window.overkill.resetCanvas.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), path = require('node:path'), vm = require('node:vm');

function element(id) {
  return {id, hidden: false, disabled: false, textContent: '', value: '', children: [], handlers: {}, attrs: {},
    addEventListener(name, fn) { (this.handlers[name] ||= []).push(fn); },
    replaceChildren(...c) { this.children = c; }, append(c) { this.children.push(c); if (!this.value && c.value) this.value = c.value; },
    setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; },
    click() { return Promise.all((this.handlers.click || []).map(fn => fn({}))); }};
}

function load({confirm = () => true, reset}) {
  const ids = ['canvas-panel', 'canvas-toggle', 'canvas-surface', 'canvas-content', 'canvas-status', 'canvas-export-status', 'canvas-error', 'canvas-save', 'canvas-clear', 'canvas-refresh'];
  const els = Object.fromEntries(ids.map(id => [id, element(id)]));
  const document = {hidden: false, getElementById: id => els[id], createElement: tag => ({tag, value: '', textContent: ''})};
  const state = {sessionId: 's1', revision: 3, surfaces: [{surfaceId: 'main', rendering: true}]};
  const calls = [];
  const api = {
    canvasState: async input => { calls.push(['state', input]); return {state}; },
    saveCanvasSnapshot: async () => ({}),
    resetCanvas: async input => { calls.push(['reset', input]); return reset ? reset(input) : {state: {sessionId: 's1', revision: 4, surfaces: []}}; },
  };
  const window = {confirm, addEventListener() {}, OverkillCanvas: {render() {}}};
  const sandbox = {window, setInterval: () => 0, clearInterval() {}, Symbol, Map, Promise, Error};
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../src/canvas-panel.js'), 'utf8'), sandbox);
  const panel = window.createCanvasPanel({api, getSession: () => ({id: 's1'}), isReady: () => true, document, render() {}});
  return {panel, els, calls};
}

const settle = () => new Promise(resolve => setImmediate(resolve));

test('Clear canvas resets the selected chat canvas after confirmation', async () => {
  const {panel, els, calls} = load({});
  await panel.refresh(); await settle();
  assert.equal(els['canvas-clear'].disabled, false, 'enabled once surfaces exist');
  await els['canvas-clear'].click(); await settle();
  assert.equal(JSON.stringify(calls.find(c => c[0] === 'reset')), JSON.stringify(['reset', {sessionID: 's1'}]));
  assert.equal(els['canvas-status'].textContent, 'Revision 4');
  assert.equal(els['canvas-clear'].disabled, true, 'nothing left to clear');
});

test('Clear canvas does nothing when the user cancels', async () => {
  const {panel, els, calls} = load({confirm: () => false});
  await panel.refresh(); await settle();
  await els['canvas-clear'].click(); await settle();
  assert.equal(calls.filter(c => c[0] === 'reset').length, 0);
});

test('Clear canvas shows the backend error', async () => {
  const {panel, els} = load({reset: () => { throw new Error('Session is busy'); }});
  await panel.refresh(); await settle();
  await els['canvas-clear'].click(); await settle();
  assert.equal(els['canvas-error'].hidden, false);
  assert.match(els['canvas-error'].textContent, /Could not clear canvas: Session is busy/);
});

test('main process registers desktop:canvas:reset and preload exposes it', () => {
  const main = fs.readFileSync(path.join(__dirname, '../src/main.cjs'), 'utf8');
  const preload = fs.readFileSync(path.join(__dirname, '../src/preload.cjs'), 'utf8');
  const html = fs.readFileSync(path.join(__dirname, '../src/index.html'), 'utf8');
  assert.match(main, /register\('desktop:canvas:reset'[\s\S]{0,200}backend\.call\('canvas\.reset'/);
  assert.match(preload, /resetCanvas: input => ipcRenderer\.invoke\('desktop:canvas:reset',input\)/);
  assert.match(html, /id="canvas-clear"/);
});
