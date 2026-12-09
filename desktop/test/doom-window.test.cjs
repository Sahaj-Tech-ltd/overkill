const {test} = require('node:test');
const assert = require('node:assert/strict');
const {createDoomLauncher, backendOrigin, PARTITION} = require('../src/doom-window.cjs');

// Fake Electron pieces: record options, handlers and what each window loads.
function fakeElectron() {
  const windows = [];
  const doomSession = {handlers: {}, events: {}, webRequest: {onBeforeRequest(fn) { doomSession.handlers.request = fn; }},
    setPermissionRequestHandler(fn) { this.handlers.permission = fn; }, setPermissionCheckHandler(fn) { this.handlers.check = fn; },
    on(name, fn) { this.events[name] = (this.events[name] || []).concat(fn); }};
  const partitions = [];
  const session = {fromPartition(name) { partitions.push(name); return doomSession; }};
  class BrowserWindow {
    constructor(options) {
      this.options = options; this.destroyed = false; this.events = {}; this.loaded = []; this.focused = 0; this.closed = false;
      this.webContents = {events: {}, on(name, fn) { this.events[name] = fn; }, setWindowOpenHandler(fn) { this.openHandler = fn; }};
      windows.push(this);
    }
    on(name, fn) { this.events[name] = fn; }
    loadURL(url) { this.loaded.push(url); }
    isDestroyed() { return this.destroyed; }
    isMinimized() { return false; }
    restore() {}
    show() {}
    focus() { this.focused++; }
    close() { this.closed = true; this.destroyed = true; this.events.closed?.(); }
  }
  return {BrowserWindow, session, doomSession, windows, partitions};
}

test('DOOM opens only on request, in a locked-down window on the backend origin', () => {
  const electron = fakeElectron();
  const backend = {credentials: {address: 'http://127.0.0.1:43123', token: 'secret-token'}};
  const doom = createDoomLauncher({BrowserWindow: electron.BrowserWindow, session: electron.session, backend});
  assert.equal(electron.windows.length, 0, 'nothing opens until asked');
  assert.deepEqual(doom.open(), {opened: true, focused: true});
  const [win] = electron.windows;
  assert.deepEqual(win.loaded, ['http://127.0.0.1:43123/doom']);
  const prefs = win.options.webPreferences;
  assert.equal(prefs.partition, PARTITION);
  assert.ok(!PARTITION.startsWith('persist:'), 'in-memory partition');
  assert.equal(prefs.nodeIntegration, false); assert.equal(prefs.contextIsolation, true); assert.equal(prefs.sandbox, true);
  assert.equal(prefs.webSecurity, true); assert.equal(prefs.webviewTag, false); assert.equal(prefs.preload, undefined);
  assert.deepEqual(electron.partitions, [PARTITION]);
  // New windows are denied; navigation and redirects stay on the backend origin.
  assert.deepEqual(win.webContents.openHandler({url: 'https://example.com'}), {action: 'deny'});
  for (const [url, blocked] of [['http://127.0.0.1:43123/doom', false], ['http://127.0.0.1:43123/shadows/doom.jsdos', false], ['https://example.com/', true], ['http://127.0.0.1:9999/doom', true], ['file:///etc/passwd', true], ['not a url', true]]) {
    let prevented = false; win.webContents.events['will-navigate']({preventDefault() { prevented = true; }}, url);
    assert.equal(prevented, blocked, url);
    prevented = false; win.webContents.events['will-redirect']({preventDefault() { prevented = true; }}, url);
    assert.equal(prevented, blocked, `redirect ${url}`);
  }
  let attached = false; win.webContents.events['will-attach-webview']({preventDefault() { attached = true; }}); assert.ok(attached);
  // Requests: only the backend origin; the backend token is never sent.
  const decide = url => { let out; electron.doomSession.handlers.request({url}, value => { out = value; }); return out.cancel; };
  assert.equal(decide('http://127.0.0.1:43123/shadows/wdosbox.wasm'), false);
  assert.equal(decide('https://cdn.example.com/js-dos.js'), true);
  assert.equal(decide('http://localhost:43123/doom'), true);
  assert.ok(!JSON.stringify(win.options).includes('secret-token'));
  // Permissions: fullscreen and pointer lock for the game origin, nothing else.
  const ask = (permission, requestingUrl) => { let out; electron.doomSession.handlers.permission({}, permission, value => { out = value; }, {requestingUrl}); return out; };
  assert.equal(ask('fullscreen', 'http://127.0.0.1:43123/doom'), true);
  assert.equal(ask('pointerLock', 'http://127.0.0.1:43123/doom'), true);
  assert.equal(ask('media', 'http://127.0.0.1:43123/doom'), false);
  assert.equal(ask('fullscreen', 'https://example.com/'), false);
  assert.equal(electron.doomSession.handlers.check({}, 'notifications', 'http://127.0.0.1:43123'), false);
  let downloadBlocked = false; electron.doomSession.events['will-download'][0]({preventDefault() { downloadBlocked = true; }}); assert.ok(downloadBlocked);
  // A second request focuses the open window instead of opening another.
  assert.deepEqual(doom.open(), {opened: false, focused: true});
  assert.equal(electron.windows.length, 1); assert.equal(win.focused, 1);
  // After a reconnect the backend has a new port: the old window closes and a new one loads it.
  backend.credentials = {address: 'http://127.0.0.1:50000', token: 'next'};
  doom.open();
  assert.equal(win.closed, true); assert.equal(electron.windows.length, 2);
  assert.deepEqual(electron.windows[1].loaded, ['http://127.0.0.1:50000/doom']);
  assert.equal(electron.doomSession.events['will-download'].length, 1, 'download guard added once');
  doom.close(); assert.equal(electron.windows[1].closed, true);
});

test('DOOM refuses without a connected loopback backend', () => {
  const electron = fakeElectron();
  assert.throws(() => createDoomLauncher({BrowserWindow: electron.BrowserWindow, session: electron.session, backend: {credentials: null}}).open(), /Connect a provider first/);
  assert.throws(() => backendOrigin({credentials: {address: 'http://example.com:80'}}), /loopback/);
  assert.throws(() => backendOrigin({credentials: {address: 'https://127.0.0.1:443'}}), /loopback/);
  assert.equal(backendOrigin({credentials: {address: 'http://127.0.0.1:8080'}}), 'http://127.0.0.1:8080');
  assert.equal(electron.windows.length, 0);
});
