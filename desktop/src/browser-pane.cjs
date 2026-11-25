'use strict';
// Built-in browser pane: a WebContentsView laid over the team view, on its own
// session partition so the app's locked-down default session is untouched.
// Pages get no preload, no Node, no permissions and no downloads; only http and
// https pages load, and pop-ups open in the same pane.
const {WebContentsView, session: electronSession} = require('electron');
const path = require('node:path');
const fs = require('node:fs/promises');
const crypto = require('node:crypto');

const PARTITION = 'persist:overkill-browser';
const LOCAL = /^(localhost|127(?:\.\d{1,3}){3}|\[::1\]|[\w-]+\.localhost|[\w-]+\.test)(:\d{1,5})?(\/|$)/i;
const web = url => { try { const u = new URL(url); return u.protocol === 'http:' || u.protocol === 'https:'; } catch { return false; } };

// Turn what the person typed into an address: "localhost:3000" or
// "example.com/docs" become URLs; anything else is rejected rather than sent
// to a search engine.
function normalizeAddress(input) {
  const text = String(input ?? '').trim();
  if (!text || text.length > 4096 || /\s/.test(text)) throw new Error('Enter a web address, such as localhost:3000.');
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(text)) {
    if (!web(text)) throw new Error('Only http and https pages can open here.');
    return new URL(text).href;
  }
  if (/^[a-z][a-z0-9+.-]*:/i.test(text) && !/^[\w.-]+:\d/.test(text)) throw new Error('Only http and https pages can open here.');
  const url = (LOCAL.test(text) ? 'http://' : 'https://') + text;
  if (!web(url) || !new URL(url).hostname.includes('.') && !LOCAL.test(text)) throw new Error('Enter a web address, such as localhost:3000.');
  return new URL(url).href;
}

class BrowserPane {
  constructor({window, emit, captureDir}) {
    this.window = window; this.emit = emit; this.captureDir = captureDir;
    this.view = null; this.visible = false; this.bounds = {x: 0, y: 0, width: 0, height: 0};
  }
  ensure() {
    if (this.view && !this.view.webContents.isDestroyed()) return this.view;
    const ses = electronSession.fromPartition(PARTITION);
    ses.setPermissionRequestHandler((_contents, _permission, callback) => callback(false));
    ses.setPermissionCheckHandler(() => false);
    ses.on('will-download', event => event.preventDefault());
    this.view = new WebContentsView({webPreferences: {partition: PARTITION, sandbox: true, contextIsolation: true, nodeIntegration: false, webSecurity: true, webviewTag: false, safeDialogs: true}});
    const contents = this.view.webContents;
    contents.setWindowOpenHandler(({url}) => { if (web(url)) contents.loadURL(url).catch(() => {}); return {action: 'deny'}; });
    contents.on('will-navigate', event => { if (!web(event.url)) event.preventDefault(); });
    contents.on('will-redirect', event => { if (!web(event.url)) event.preventDefault(); });
    contents.on('will-attach-webview', event => event.preventDefault());
    const state = () => this.state();
    for (const name of ['did-start-loading', 'did-stop-loading', 'did-navigate', 'did-navigate-in-page', 'page-title-updated']) contents.on(name, state);
    contents.on('did-fail-load', (_event, code, description, url, mainFrame) => {
      if (mainFrame && code !== -3) this.emit({type: 'error', message: `Could not open ${url || 'the page'}: ${description || 'load failed'}.`});
      this.state();
    });
    contents.on('render-process-gone', () => this.emit({type: 'error', message: 'The page stopped responding. Reload to try again.'}));
    this.window.contentView.addChildView(this.view);
    this.view.setVisible(false);
    return this.view;
  }
  state() {
    if (!this.view || this.view.webContents.isDestroyed()) return this.emit({type: 'state', open: false});
    const c = this.view.webContents, history = c.navigationHistory;
    this.emit({type: 'state', open: true, url: c.getURL(), title: c.getTitle(), loading: c.isLoading(), canGoBack: history.canGoBack(), canGoForward: history.canGoForward()});
  }
  setBounds(input) {
    const [width, height] = this.window.getContentSize();
    // The page measures in CSS pixels; with page zoom the view needs window pixels.
    const zoom = this.window.webContents.getZoomFactor?.() || 1;
    const n = (v, max) => Math.max(0, Math.min(max, Math.round((Number(v) || 0) * zoom)));
    const x = n(input?.x, width), y = n(input?.y, height);
    this.bounds = {x, y, width: n(input?.width, width - x), height: n(input?.height, height - y)};
    this.visible = input?.visible === true && this.bounds.width > 40 && this.bounds.height > 40;
    if (this.view && !this.view.webContents.isDestroyed()) { this.view.setBounds(this.bounds); this.view.setVisible(this.visible); }
    return {visible: this.visible};
  }
  async navigate(address) {
    const url = normalizeAddress(address);
    const view = this.ensure();
    view.setBounds(this.bounds); view.setVisible(this.visible);
    view.webContents.loadURL(url).catch(() => {}); // failures arrive as did-fail-load
    return {url};
  }
  go(action) {
    const c = this.view?.webContents;
    if (!c || c.isDestroyed()) return {ok: false};
    if (action === 'back' && c.navigationHistory.canGoBack()) c.navigationHistory.goBack();
    else if (action === 'forward' && c.navigationHistory.canGoForward()) c.navigationHistory.goForward();
    else if (action === 'reload') c.reload();
    else if (action === 'stop') c.stop();
    return {ok: true};
  }
  close() {
    if (this.view) {
      try { this.window.contentView.removeChildView(this.view); } catch {}
      if (!this.view.webContents.isDestroyed()) this.view.webContents.close();
      this.view = null;
    }
    this.visible = false;
    this.emit({type: 'state', open: false});
    return {closed: true};
  }
  // Dev server check: load the page, then report console errors, failed loads
  // and 4xx/5xx responses, plus a screenshot. Used after an agent changes files.
  async check(address, {settleMs = 1500, timeoutMs = 20000} = {}) {
    const url = normalizeAddress(address);
    const view = this.ensure();
    view.setBounds(this.bounds); view.setVisible(this.visible);
    const c = view.webContents, problems = [];
    const add = text => { if (problems.length < 40) problems.push(String(text).slice(0, 500)); };
    const onConsole = (...args) => {
      // Electron 35+ passes one details object; older versions pass (event, level, message, line, source).
      const d = args[0] && typeof args[0] === 'object' && 'message' in args[0] ? args[0] : {level: args[1], message: args[2], lineNumber: args[3], sourceId: args[4]};
      const level = typeof d.level === 'number' ? ['verbose', 'info', 'warning', 'error'][d.level] : String(d.level);
      if (level === 'error') add(`console error: ${d.message}${d.sourceId ? ` (${String(d.sourceId).split('/').pop()}:${d.lineNumber || 0})` : ''}`);
    };
    const onFail = (_e, code, description, failedUrl, mainFrame) => { if (code !== -3) add(`${mainFrame ? 'page' : 'resource'} failed to load: ${failedUrl} (${description})`); };
    const onGone = () => add('the page crashed');
    const filter = {urls: ['http://*/*', 'https://*/*']};
    const requests = c.session.webRequest;
    requests.onCompleted(filter, details => { if (details.webContentsId === c.id && details.statusCode >= 400) add(`HTTP ${details.statusCode}: ${details.method} ${details.url}`); });
    c.on('console-message', onConsole); c.on('did-fail-load', onFail); c.on('render-process-gone', onGone);
    try {
      await new Promise(resolve => {
        const timer = setTimeout(() => { add(`the page did not finish loading within ${Math.round(timeoutMs / 1000)} s`); resolve(); }, timeoutMs);
        const done = () => { clearTimeout(timer); c.removeListener('did-finish-load', done); c.removeListener('did-fail-load', done); resolve(); };
        c.once('did-finish-load', done); c.once('did-fail-load', done);
        c.loadURL(url).catch(() => {});
      });
      await new Promise(resolve => setTimeout(resolve, settleMs)); // let scripts run and log
      let shot = null;
      try { shot = await this.capture(); } catch {}
      return {url, title: c.getTitle(), ok: problems.length === 0, problems, screenshot: shot?.path || '', preview: shot?.preview || '', at: Date.now()};
    } finally {
      c.removeListener('console-message', onConsole); c.removeListener('did-fail-load', onFail); c.removeListener('render-process-gone', onGone);
      requests.onCompleted(filter, null);
      this.state();
    }
  }
  // Screenshot of the visible page, saved where the agent hub accepts
  // attachments. Returns the file path plus a small preview for the chip.
  async capture() {
    const c = this.view?.webContents;
    if (!c || c.isDestroyed() || !c.getURL()) throw new Error('Open a page in the browser first.');
    const image = await c.capturePage();
    if (image.isEmpty()) throw new Error('The page is not visible yet. Try again once it has loaded.');
    await fs.mkdir(this.captureDir, {recursive: true, mode: 0o700});
    const file = path.join(this.captureDir, `browser-${Date.now()}-${crypto.randomBytes(4).toString('hex')}.png`);
    await fs.writeFile(file, image.toPNG(), {mode: 0o600});
    const size = image.getSize();
    const preview = image.resize({width: Math.min(240, size.width)}).toDataURL();
    return {path: file, url: c.getURL(), title: c.getTitle(), preview};
  }
}

// Remove screenshots and pasted images older than a day.
async function pruneCaptures(dir, maxAgeMs = 24 * 60 * 60 * 1000) {
  let names = [];
  try { names = await fs.readdir(dir); } catch { return; }
  const cutoff = Date.now() - maxAgeMs;
  await Promise.all(names.map(async name => {
    const file = path.join(dir, name);
    try { if ((await fs.stat(file)).mtimeMs < cutoff) await fs.rm(file, {force: true}); } catch {}
  }));
}

module.exports = {BrowserPane, normalizeAddress, pruneCaptures};
