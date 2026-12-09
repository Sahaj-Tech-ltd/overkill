'use strict';
// DOOM in its own window, opened only when the person asks (Fun panel or /doom).
// The page is the backend's own /doom (internal/shadows: js-dos plus the
// bundled shareware WAD), served on the backend's private loopback address.
// The window gets an in-memory session partition of its own, no Node, an
// isolated sandboxed renderer, and may load nothing outside that one origin.

const PARTITION = 'overkill-doom'; // no "persist:" prefix: nothing is written to disk

function backendOrigin(backend) {
  const address = backend?.credentials?.address;
  if (!address) throw new Error('Connect a provider first. DOOM is served by the local backend.');
  const url = new URL(address);
  if (url.protocol !== 'http:' || url.hostname !== '127.0.0.1' || !url.port) throw new Error('The backend is not on a private loopback address.');
  return url.origin;
}
function sameOrigin(origin, value) {
  try { return new URL(value).origin === origin; } catch { return false; }
}

function createDoomLauncher({BrowserWindow, session, backend, icon}) {
  let win = null, winOrigin = '';
  const lockedSessions = new WeakSet();
  function lockSession(origin) {
    const doomSession = session.fromPartition(PARTITION);
    // Keyboard games want fullscreen and pointer lock; nothing else is granted.
    const allowed = new Set(['fullscreen', 'pointerLock']);
    doomSession.setPermissionRequestHandler((contents, permission, callback, details) => callback(allowed.has(permission) && sameOrigin(origin, details?.requestingUrl || contents?.getURL?.() || '')));
    doomSession.setPermissionCheckHandler((_contents, permission, requestingOrigin) => allowed.has(permission) && sameOrigin(origin, requestingOrigin || ''));
    // Every request (page, js-dos, wasm, game data) must stay on the backend origin.
    doomSession.webRequest.onBeforeRequest((details, callback) => callback({cancel: !sameOrigin(origin, details.url)}));
    if (!lockedSessions.has(doomSession)) { lockedSessions.add(doomSession); doomSession.on('will-download', event => event.preventDefault()); }
  }
  function open() {
    const origin = backendOrigin(backend);
    if (win && !win.isDestroyed()) {
      // A reconnect moves the backend to a new port: start over on the new one.
      if (winOrigin === origin) { if (win.isMinimized()) win.restore(); win.show(); win.focus(); return {opened: false, focused: true}; }
      win.close(); win = null;
    }
    lockSession(origin);
    win = new BrowserWindow({
      width: 960, height: 680, minWidth: 480, minHeight: 360, title: 'DOOM', backgroundColor: '#000000', autoHideMenuBar: true, show: true, ...(icon ? {icon} : {}),
      webPreferences: {partition: PARTITION, nodeIntegration: false, nodeIntegrationInWorker: false, nodeIntegrationInSubFrames: false, contextIsolation: true, sandbox: true, webSecurity: true, webviewTag: false, navigateOnDragDrop: false, spellcheck: false, safeDialogs: true},
    });
    winOrigin = origin;
    const contents = win.webContents;
    contents.setWindowOpenHandler(() => ({action: 'deny'}));
    const guard = (event, url) => { if (!sameOrigin(origin, url)) event.preventDefault(); };
    contents.on('will-navigate', guard);
    contents.on('will-redirect', guard);
    contents.on('will-attach-webview', event => event.preventDefault());
    const opened = win;
    win.on('closed', () => { if (win === opened) { win = null; winOrigin = ''; } });
    win.loadURL(`${origin}/doom`);
    return {opened: true, focused: true};
  }
  function close() { if (win && !win.isDestroyed()) win.close(); win = null; winOrigin = ''; }
  return {open, close, partition: PARTITION};
}

module.exports = {createDoomLauncher, backendOrigin, PARTITION};
