'use strict';
// Overkill for VS Code (and forks such as Cursor or Windsurf).
// Finds the newest live Overkill desktop lock file in ~/.overkill/ide/, connects
// to its loopback WebSocket with the token, and then:
// - sends the editor selection (debounced), diagnostics and the open files;
// - opens files and shows proposed changes as diffs when the desktop asks,
//   answering Accept/Reject from a notification; the proposed side is
//   editable, and Accept sends back the text as it is in the editor;
// - reconnects when the desktop restarts; a status-bar item shows the state.
// Plain JavaScript, no build step, no dependencies.
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const vscode = require('vscode');
const {MiniWebSocket} = require('./ws-client.js');

const PROTOCOL = 'overkill-ide.v1';
const TOKEN_PREFIX = 'overkill-token.';
const DIFF_SCHEME = 'overkill-diff';
// The proposed side of a diff lives in a small writable in-memory file system,
// so edits made in the diff view are part of what Accept sends back.
const PROPOSED_SCHEME = 'overkill-proposed';
const MAX_SELECTION = 64 * 1024;
const MAX_DIAGNOSTICS = 500;
const MAX_DIAGNOSTIC_FILES = 200;
const SELECTION_DELAY = 300;
const BATCH_DELAY = 500;
const RETRY_MIN = 1000;
const RETRY_MAX = 15000;
const SEVERITY = ['error', 'warning', 'information', 'hint'];

function pidAlive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false;
  try { process.kill(pid, 0); return true; } catch (error) { return error.code === 'EPERM'; }
}

function norm(p) {
  let s = String(p || '').replace(/\\/g, '/');
  if (/^[A-Za-z]:/.test(s) || process.platform === 'win32') s = s.toLowerCase();
  return s.replace(/\/+$/, '');
}
function related(a, b) {
  const x = norm(a), y = norm(b);
  return !!x && !!y && (x === y || x.startsWith(`${y}/`) || y.startsWith(`${x}/`));
}

// Newest live lock file; desktops that share a folder with this window win.
function findLock(dir, folders) {
  let names = [];
  try { names = fs.readdirSync(dir); } catch { return null; }
  const found = [];
  for (const name of names) {
    if (!/^\d+\.json$/.test(name)) continue;
    const file = path.join(dir, name);
    try {
      const lock = JSON.parse(fs.readFileSync(file, 'utf8'));
      if (!Number.isInteger(lock.port) || typeof lock.token !== 'string' || !pidAlive(lock.pid)) continue;
      const overlap = (lock.workspaceFolders || []).some(f => folders.some(g => related(f, g)));
      found.push({lock, overlap, mtime: fs.statSync(file).mtimeMs});
    } catch {}
  }
  found.sort((a, b) => (b.overlap - a.overlap) || (b.mtime - a.mtime));
  return found.length ? found[0].lock : null;
}

// In-memory file system for the proposed side of open diffs. Only entries
// showDiff created exist; writes update them (Ctrl+S or the save before a
// diff tab closes), and nothing can be created, renamed or listed.
function proposedFileSystem(store) {
  const emitter = new vscode.EventEmitter();
  const entry = uri => {
    const e = store.get(uri.toString());
    if (!e) throw vscode.FileSystemError.FileNotFound(uri);
    return e;
  };
  return {
    onDidChangeFile: emitter.event,
    watch: () => ({dispose() {}}),
    stat(uri) { const e = entry(uri); return {type: vscode.FileType.File, ctime: e.ctime, mtime: e.mtime, size: e.bytes.length}; },
    readDirectory: () => [],
    createDirectory(uri) { throw vscode.FileSystemError.NoPermissions(uri); },
    readFile(uri) { return entry(uri).bytes; },
    writeFile(uri, content) {
      const e = store.get(uri.toString());
      if (!e) throw vscode.FileSystemError.NoPermissions(uri);
      e.bytes = Buffer.from(content); e.mtime = Date.now();
      emitter.fire([{type: vscode.FileChangeType.Changed, uri}]);
    },
    delete(uri) { store.delete(uri.toString()); },
    rename(uri) { throw vscode.FileSystemError.NoPermissions(uri); },
  };
}

const toRange = r => ({start: {line: r.start.line, character: r.start.character}, end: {line: r.end.line, character: r.end.character}});
const isFileDoc = doc => doc && doc.uri && doc.uri.scheme === 'file';

class OverkillClient {
  constructor(context) {
    this.context = context;
    this.ws = null;
    this.lock = null;
    this.connected = false;
    this.retryDelay = RETRY_MIN;
    this.retryTimer = null;
    this.timers = new Map();
    this.dirtyDiagnostics = new Set();
    this.diffs = new Map(); // id -> {path, original, proposed, answered}
    this.contents = new Map(); // virtual uri key -> text (original side)
    this.proposed = new Map(); // proposed uri key -> {bytes, ctime, mtime}
    this.disposed = false;
    this.watcher = null;
  }

  lockDir() {
    const configured = vscode.workspace.getConfiguration?.('overkill')?.get?.('lockDir');
    return process.env.OVERKILL_IDE_LOCK_DIR || configured || path.join(os.homedir(), '.overkill', 'ide');
  }
  folders() { return (vscode.workspace.workspaceFolders || []).map(f => f.uri.fsPath); }

  start() {
    const sub = d => this.context.subscriptions.push(d);
    this.status = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Right, 100);
    this.status.command = 'overkill.connect';
    sub(this.status);
    this.setStatus();
    this.status.show();

    const self = this;
    this.provider = {
      onDidChange: undefined,
      provideTextDocumentContent(uri) { return self.contents.get(uri.toString()) ?? ''; },
    };
    sub(vscode.workspace.registerTextDocumentContentProvider(DIFF_SCHEME, this.provider));
    sub(vscode.workspace.registerFileSystemProvider(PROPOSED_SCHEME, proposedFileSystem(this.proposed), {isCaseSensitive: true}));

    sub(vscode.commands.registerCommand('overkill.sendSelection', () => this.sendSelectionCommand()));
    sub(vscode.commands.registerCommand('overkill.askAboutFile', uri => this.askAboutFile(uri)));
    sub(vscode.commands.registerCommand('overkill.connect', () => this.connectCommand()));

    sub(vscode.window.onDidChangeTextEditorSelection(e => this.later('selection', SELECTION_DELAY, () => this.sendSelection(e.textEditor))));
    sub(vscode.window.onDidChangeActiveTextEditor(editor => { this.later('selection', SELECTION_DELAY, () => this.sendSelection(editor)); this.later('openFiles', BATCH_DELAY, () => this.sendOpenFiles()); }));
    if (vscode.window.onDidChangeVisibleTextEditors) sub(vscode.window.onDidChangeVisibleTextEditors(() => this.later('openFiles', BATCH_DELAY, () => this.sendOpenFiles())));
    if (vscode.window.tabGroups?.onDidChangeTabs) sub(vscode.window.tabGroups.onDidChangeTabs(() => this.later('openFiles', BATCH_DELAY, () => this.sendOpenFiles())));
    if (vscode.window.onDidChangeWindowState) sub(vscode.window.onDidChangeWindowState(s => { if (s.focused) this.send({type: 'focus'}); }));
    sub(vscode.languages.onDidChangeDiagnostics(e => {
      for (const uri of e.uris || []) if (uri.scheme === 'file') this.dirtyDiagnostics.add(uri);
      this.later('diagnostics', BATCH_DELAY, () => this.flushDiagnostics());
    }));
    if (vscode.workspace.onDidChangeWorkspaceFolders) sub(vscode.workspace.onDidChangeWorkspaceFolders(() => this.sendHello()));
    if (vscode.workspace.onDidChangeConfiguration) sub(vscode.workspace.onDidChangeConfiguration(e => { if (e.affectsConfiguration('overkill')) this.reconnect(); }));

    this.watch();
    sub({dispose: () => this.dispose()});
    this.connect();
  }

  // Desktop starting or restarting writes a lock file; connect without waiting
  // for the backoff timer.
  watch() {
    try { this.watcher?.close(); } catch {}
    this.watcher = null;
    const dir = this.lockDir();
    try {
      this.watcher = fs.watch(dir, () => { if (!this.connected && !this.ws) this.later('watch', 200, () => this.connect()); });
      this.watcher.on('error', () => {});
    } catch {}
  }

  later(key, ms, fn) {
    clearTimeout(this.timers.get(key));
    const t = setTimeout(() => { this.timers.delete(key); try { fn(); } catch {} }, ms);
    t.unref?.();
    this.timers.set(key, t);
  }

  setStatus() {
    if (!this.status) return;
    if (this.connected) {
      this.status.text = '$(plug) Overkill';
      this.status.tooltip = `Connected to the Overkill desktop (port ${this.lock?.port}). Selection and diagnostics are shared.`;
    } else {
      this.status.text = '$(debug-disconnect) Overkill';
      this.status.tooltip = 'Not connected to the Overkill desktop. Click to connect.';
    }
  }

  connect() {
    if (this.disposed || this.ws) return;
    clearTimeout(this.retryTimer); this.retryTimer = null;
    const lock = findLock(this.lockDir(), this.folders());
    if (!lock) { this.scheduleRetry(); return; }
    if (!this.watcher) this.watch();
    const Impl = typeof globalThis.WebSocket === 'function' && !process.env.OVERKILL_IDE_FORCE_MINI_WS ? globalThis.WebSocket : MiniWebSocket;
    let ws;
    try { ws = new Impl(`ws://127.0.0.1:${lock.port}/`, [PROTOCOL, `${TOKEN_PREFIX}${lock.token}`]); }
    catch { this.scheduleRetry(); return; }
    this.ws = ws;
    this.lock = lock;
    ws.onopen = () => {
      if (this.ws !== ws) return;
      this.connected = true;
      this.retryDelay = RETRY_MIN;
      this.setStatus();
      this.sendHello();
      this.sendSelection(vscode.window.activeTextEditor);
      this.sendOpenFiles();
      this.sendAllDiagnostics();
    };
    ws.onmessage = event => { if (this.ws === ws) this.onMessage(typeof event.data === 'string' ? event.data : String(event.data)); };
    ws.onerror = () => {};
    ws.onclose = () => {
      if (this.ws !== ws) return;
      this.ws = null;
      this.connected = false;
      this.setStatus();
      for (const [id, d] of this.diffs) if (!d.answered) this.dropDiff(id);
      this.scheduleRetry();
    };
  }

  scheduleRetry() {
    if (this.disposed || this.retryTimer) return;
    const delay = this.retryDelay;
    this.retryDelay = Math.min(RETRY_MAX, this.retryDelay * 2);
    this.retryTimer = setTimeout(() => { this.retryTimer = null; this.connect(); }, delay);
    this.retryTimer.unref?.();
  }

  reconnect() {
    const ws = this.ws;
    this.ws = null; this.connected = false;
    try { ws?.close(1000, 'Reconnecting'); } catch {}
    this.retryDelay = RETRY_MIN;
    clearTimeout(this.retryTimer); this.retryTimer = null;
    this.watch();
    this.setStatus();
    this.connect();
  }

  send(msg) {
    if (!this.connected || !this.ws) return false;
    try { this.ws.send(JSON.stringify(msg)); return true; } catch { return false; }
  }

  sendHello() {
    this.send({type: 'hello', ide: vscode.env?.appName || 'VS Code', version: vscode.version || '', workspaceFolders: this.folders()});
  }

  selectionPayload(editor) {
    if (!editor || !isFileDoc(editor.document)) return null;
    const sel = editor.selection;
    const raw = sel.isEmpty ? '' : editor.document.getText(sel);
    return {file: editor.document.uri.fsPath, range: toRange(sel), text: raw.slice(0, MAX_SELECTION), truncated: raw.length > MAX_SELECTION, language: editor.document.languageId || ''};
  }

  sendSelection(editor) {
    const p = this.selectionPayload(editor);
    if (p) this.send({type: 'selection', ...p});
  }

  sendOpenFiles() {
    let files = [];
    if (vscode.window.tabGroups?.all) {
      for (const g of vscode.window.tabGroups.all) for (const t of g.tabs) { const u = t.input?.uri; if (u?.scheme === 'file') files.push(u.fsPath); }
    } else {
      files = (vscode.window.visibleTextEditors || []).filter(e => isFileDoc(e.document)).map(e => e.document.uri.fsPath);
    }
    const active = vscode.window.activeTextEditor;
    this.send({type: 'openFiles', files: [...new Set(files)], active: isFileDoc(active?.document) ? active.document.uri.fsPath : ''});
  }

  diagnosticsFor(uri) {
    const list = vscode.languages.getDiagnostics(uri) || [];
    return list.slice(0, MAX_DIAGNOSTICS).map(d => ({
      severity: SEVERITY[d.severity] || 'error', message: String(d.message || '').slice(0, 2000), range: toRange(d.range),
      source: d.source || '', code: typeof d.code === 'object' && d.code ? String(d.code.value) : (d.code ?? ''),
    }));
  }

  flushDiagnostics() {
    const uris = [...this.dirtyDiagnostics].slice(0, MAX_DIAGNOSTIC_FILES);
    this.dirtyDiagnostics.clear();
    for (const uri of uris) this.send({type: 'diagnostics', file: uri.fsPath, items: this.diagnosticsFor(uri)});
  }

  sendAllDiagnostics() {
    const all = (vscode.languages.getDiagnostics() || []).filter(([uri, list]) => uri.scheme === 'file' && list.length).slice(0, MAX_DIAGNOSTIC_FILES);
    for (const [uri] of all) this.send({type: 'diagnostics', file: uri.fsPath, items: this.diagnosticsFor(uri)});
  }

  async onMessage(text) {
    let msg;
    try { msg = JSON.parse(text); } catch { return; }
    try {
      if (msg.type === 'openFile') await this.openFile(msg);
      else if (msg.type === 'showDiff') await this.showDiff(msg);
      else if (msg.type === 'closeDiffs') await this.closeDiffs(msg.ids);
    } catch (error) {
      vscode.window.showWarningMessage(`Overkill: ${error.message}`);
    }
  }

  async openFile(msg) {
    if (typeof msg.path !== 'string' || !msg.path) return;
    const doc = await vscode.workspace.openTextDocument(vscode.Uri.file(msg.path));
    const options = {preview: false};
    if (Number.isInteger(msg.line) && msg.line > 0) {
      const line = Math.min(msg.line - 1, Math.max(0, (doc.lineCount || 1) - 1));
      options.selection = new vscode.Range(line, 0, line, 0);
    }
    await vscode.window.showTextDocument(doc, options);
  }

  virtualUri(id, side, file, scheme = DIFF_SCHEME) {
    return vscode.Uri.from({scheme, path: `/${path.basename(file)}`, query: `id=${encodeURIComponent(id)}&side=${side}`});
  }

  async showDiff(msg) {
    const {id, path: file} = msg;
    if (typeof id !== 'string' || typeof file !== 'string' || typeof msg.proposed !== 'string') return;
    const right = this.virtualUri(id, 'proposed', file, PROPOSED_SCHEME);
    const now = Date.now();
    this.proposed.set(right.toString(), {bytes: Buffer.from(msg.proposed, 'utf8'), ctime: now, mtime: now});
    let left;
    if (typeof msg.original === 'string') {
      left = this.virtualUri(id, 'original', file);
      this.contents.set(left.toString(), msg.original);
    } else if (fs.existsSync(file)) {
      left = vscode.Uri.file(file);
    } else {
      left = this.virtualUri(id, 'original', file);
      this.contents.set(left.toString(), '');
    }
    const diff = {path: file, proposed: msg.proposed, answered: false, uris: [left, right], right};
    this.diffs.set(id, diff);
    const name = path.basename(file);
    await vscode.commands.executeCommand('vscode.diff', left, right, msg.title || `Overkill: ${name}`, {preview: false});
    const choice = await vscode.window.showInformationMessage(`Overkill proposes changes to ${name}. You can edit the right side before you accept.`, 'Accept', 'Reject');
    if (this.diffs.get(id) !== diff || diff.answered) return; // closed or answered meanwhile
    diff.answered = true;
    const accepted = choice === 'Accept';
    this.send(accepted ? {type: 'diffResult', id, accepted: true, text: this.proposedText(diff)} : {type: 'diffResult', id, accepted: false});
    await this.closeDiffTabs([id]);
    this.dropDiff(id);
  }

  // The proposed side as it is now: the open editor's text (unsaved edits
  // included), else what was last saved to the in-memory file.
  proposedText(diff) {
    const key = diff.right.toString();
    const doc = (vscode.workspace.textDocuments || []).find(d => d.uri.toString() === key);
    if (doc) return doc.getText();
    const e = this.proposed.get(key);
    return e ? Buffer.from(e.bytes).toString('utf8') : diff.proposed;
  }

  dropDiff(id) {
    const d = this.diffs.get(id);
    if (!d) return;
    this.diffs.delete(id);
    for (const u of d.uris) if (u.scheme === DIFF_SCHEME) this.contents.delete(u.toString());
    this.proposed.delete(d.right.toString());
  }

  async closeDiffTabs(ids) {
    const groups = vscode.window.tabGroups;
    if (!groups?.all || !groups.close) return;
    const want = new Set(ids.map(id => `id=${encodeURIComponent(id)}&`));
    const tabs = [];
    for (const g of groups.all) {
      for (const t of g.tabs) {
        const m = t.input?.modified;
        if (m?.scheme === PROPOSED_SCHEME && (!ids.length || [...want].some(w => `${m.query}&`.startsWith(w)))) tabs.push(t);
      }
    }
    // An edited proposed side is saved to the in-memory file first, so
    // closing its tab does not ask to save.
    for (const t of tabs) {
      const key = t.input.modified.toString();
      const doc = (vscode.workspace.textDocuments || []).find(d => d.uri.toString() === key);
      if (doc?.isDirty) { try { await doc.save(); } catch {} }
    }
    if (tabs.length) { try { await groups.close(tabs); } catch {} }
  }

  async closeDiffs(ids) {
    const list = Array.isArray(ids) ? ids : [...this.diffs.keys()];
    for (const id of list) { const d = this.diffs.get(id); if (d) d.answered = true; }
    await this.closeDiffTabs(Array.isArray(ids) ? ids : []);
    for (const id of list) this.dropDiff(id);
  }

  notConnected() {
    vscode.window.showWarningMessage('Overkill: the desktop app is not connected. Start Overkill, then run "Overkill: Connect".', 'Connect')
      .then(choice => { if (choice === 'Connect') this.connectCommand(); }, () => {});
  }

  sendSelectionCommand() {
    const editor = vscode.window.activeTextEditor;
    const p = this.selectionPayload(editor);
    if (!p) return vscode.window.showWarningMessage('Overkill: open a file and select some code first.');
    if (!this.connected) return this.notConnected();
    this.send({type: 'selection', ...p});
    this.send({type: 'ask', kind: 'selection', ...p});
    vscode.window.setStatusBarMessage?.('Sent to Overkill', 2000);
  }

  async askAboutFile(uri) {
    const target = uri?.fsPath ? uri : vscode.window.activeTextEditor?.document?.uri;
    if (!target || target.scheme !== 'file') return vscode.window.showWarningMessage('Overkill: open a file first.');
    if (!this.connected) return this.notConnected();
    const question = await vscode.window.showInputBox({prompt: `Ask Overkill about ${path.basename(target.fsPath)}`, placeHolder: 'What does this file do?'});
    if (question === undefined) return;
    this.send({type: 'ask', kind: 'file', file: target.fsPath, question});
  }

  connectCommand() {
    if (this.connected) {
      vscode.window.showInformationMessage(`Overkill: connected to the desktop (pid ${this.lock?.pid}, port ${this.lock?.port}).`);
      return;
    }
    this.reconnect();
    if (!this.ws) vscode.window.showWarningMessage(`Overkill: no running desktop found in ${this.lockDir()}. Start the Overkill app; this window connects when it does.`);
  }

  dispose() {
    if (this.disposed) return;
    this.disposed = true;
    clearTimeout(this.retryTimer);
    for (const t of this.timers.values()) clearTimeout(t);
    this.timers.clear();
    try { this.watcher?.close(); } catch {}
    const ws = this.ws;
    this.ws = null; this.connected = false;
    try { ws?.close(1000, 'Extension deactivated'); } catch {}
  }
}

let client = null;

function activate(context) {
  client = new OverkillClient(context);
  client.start();
  require('./git-blame.js').registerGitBlame(context);
  return {client};
}

function deactivate() {
  client?.dispose();
  client = null;
}

module.exports = {activate, deactivate, findLock, OverkillClient, proposedFileSystem, PROPOSED_SCHEME};
