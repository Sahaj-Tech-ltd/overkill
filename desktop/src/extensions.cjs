'use strict';
// Desktop extensions. An extension is a folder with extension.json in
// <userData>/extensions/<name>/ or, once the person trusts the workspace,
// <workspace>/.overkill/extensions/<name>/. It can contribute commands (a
// prompt template or a handler in main.js), slash commands (prompt templates)
// and panels (HTML shown in a sandboxed iframe, served by the overkill-ext:
// protocol). main.js runs in its own Node process; its `overkill` API calls
// are JSON-RPC over the IPC channel and each is checked against the
// permissions in extension.json. Where Node's permission model is available
// the process can only read its own folder and cannot spawn programs, load
// native addons or start workers (it can still use the network).
const {EventEmitter} = require('node:events');
const {fork} = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const fsp = require('node:fs/promises');
const path = require('node:path');

const RUNTIME = path.join(__dirname, 'extension-runtime.cjs');
const PANEL_API = path.join(__dirname, 'extension-panel-api.js');
const PERMISSIONS = ['sessions.read', 'sessions.send', 'notify', 'storage'];
const NAME = /^[a-z0-9][a-z0-9-]{0,39}$/;
const LOCAL_ID = /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/;
const SLASH = /^[a-z][a-z0-9-]{0,31}$/;
const VERSION = /^\d{1,6}\.\d{1,6}\.\d{1,6}(?:-[0-9A-Za-z.-]{1,40})?$/;
const PLACEHOLDERS = ['input', 'workspace', 'account', 'date', 'session'];
const MANIFEST_MAX = 64 * 1024, FILE_MAX = 5 * 1024 * 1024, PROMPT_MAX = 8000, TEXT_MAX = 20000;
const MIME = {'.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8', '.mjs': 'text/javascript; charset=utf-8', '.css': 'text/css; charset=utf-8', '.json': 'application/json; charset=utf-8', '.svg': 'image/svg+xml', '.png': 'image/png', '.jpg': 'image/jpeg', '.jpeg': 'image/jpeg', '.gif': 'image/gif', '.webp': 'image/webp', '.ico': 'image/x-icon', '.woff': 'font/woff', '.woff2': 'font/woff2', '.txt': 'text/plain; charset=utf-8'};
const ERR = {PARSE: -32700, INVALID: -32600, METHOD: -32601, PARAMS: -32602, DENIED: -32001, TIMEOUT: -32002, UNAVAILABLE: -32003, LIMIT: -32004};

class RpcError extends Error { constructor(code, message) { super(message); this.code = code; } }
const clip = (s, n) => { const t = String(s ?? ''); return t.length > n ? `${t.slice(0, n)}…` : t; };

// ---------------------------------------------------------- manifest --
// A relative path inside the extension folder: forward slashes, no '..',
// no hidden segments, no drive letters.
function relativePathError(rel) {
  if (typeof rel !== 'string' || !rel || rel.length > 200) return 'must be a relative path inside the extension folder';
  if (rel.includes('\\') || rel.includes('\0') || rel.startsWith('/') || /^[A-Za-z]:/.test(rel)) return 'must be a relative path with forward slashes';
  if (rel.split('/').some(seg => !seg || seg === '.' || seg === '..' || seg.startsWith('.'))) return 'must not contain empty, "." , ".." or hidden segments';
  if (rel.split('/')[0] === '__overkill') return 'must not start with the reserved folder __overkill';
  return '';
}
function within(root, target) {
  const rel = path.relative(root, target);
  return rel === '' || (!rel.startsWith('..') && !path.isAbsolute(rel));
}
function fileInside(dir, rel) {
  const full = path.join(dir, ...rel.split('/'));
  try {
    const real = fs.realpathSync.native(full), realDir = fs.realpathSync.native(dir);
    if (!within(realDir, real)) return {error: 'points outside the extension folder'};
    if (!fs.statSync(real).isFile()) return {error: 'is not a file'};
    return {file: real};
  } catch { return {error: 'does not exist'}; }
}

function validateManifest(raw, {dir = '', folder = ''} = {}) {
  const errors = [];
  const fail = (where, what) => errors.push(`${where}: ${what}.`);
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {errors: ['extension.json must contain a JSON object.']};
  const allowedTop = new Set(['$schema', 'name', 'version', 'description', 'contributes', 'main', 'permissions']);
  for (const key of Object.keys(raw)) if (!allowedTop.has(key)) fail(key, 'is not a known extension.json field');
  if (typeof raw.name !== 'string' || !NAME.test(raw.name)) fail('name', 'must be 1-40 lowercase letters, digits or dashes, starting with a letter or digit');
  else if (folder && raw.name !== folder) fail('name', `must match the folder name "${folder}"`);
  if (typeof raw.version !== 'string' || !VERSION.test(raw.version)) fail('version', 'must be a version like 1.0.0');
  if (raw.description !== undefined && (typeof raw.description !== 'string' || raw.description.length > 300)) fail('description', 'must be text of at most 300 characters');
  const permissions = raw.permissions === undefined ? [] : raw.permissions;
  if (!Array.isArray(permissions)) fail('permissions', `must be a list drawn from ${PERMISSIONS.join(', ')}`);
  else {
    permissions.forEach((p, i) => { if (!PERMISSIONS.includes(p)) fail(`permissions[${i}]`, `"${p}" is not a permission; use ${PERMISSIONS.join(', ')}`); });
    if (new Set(permissions).size !== permissions.length) fail('permissions', 'lists a permission twice');
  }
  if (raw.main !== undefined) {
    const bad = relativePathError(raw.main);
    if (bad) fail('main', bad);
    else if (!/\.c?js$/.test(raw.main)) fail('main', 'must be a .js or .cjs file');
    else if (dir) { const r = fileInside(dir, raw.main); if (r.error) fail('main', `${raw.main} ${r.error}`); }
  }
  const template = (where, value, required) => {
    if (value === undefined && !required) return;
    if (typeof value !== 'string' || !value.trim() || value.length > PROMPT_MAX) { fail(where, `must be text of 1-${PROMPT_MAX} characters`); return; }
    for (const m of value.matchAll(/\{\{\s*([^}]*?)\s*\}\}/g)) if (!PLACEHOLDERS.includes(m[1])) fail(where, `uses {{${m[1]}}}; only ${PLACEHOLDERS.map(p => `{{${p}}}`).join(', ')} are filled in`);
  };
  const c = raw.contributes === undefined ? {} : raw.contributes;
  const out = {commands: [], slashCommands: [], panels: []};
  if (!c || typeof c !== 'object' || Array.isArray(c)) fail('contributes', 'must be an object');
  else {
    for (const key of Object.keys(c)) if (!(key in out)) fail(`contributes.${key}`, 'is not a known contribution (commands, slashCommands, panels)');
    const list = (key, max, check) => {
      if (c[key] === undefined) return;
      if (!Array.isArray(c[key]) || c[key].length > max) { fail(`contributes.${key}`, `must be a list of at most ${max}`); return; }
      const seen = new Set();
      c[key].forEach((item, i) => {
        const where = `contributes.${key}[${i}]`;
        if (!item || typeof item !== 'object' || Array.isArray(item)) { fail(where, 'must be an object'); return; }
        const r = check(item, where);
        if (r && seen.has(r)) fail(where, `"${r}" is used twice`);
        if (r) seen.add(r);
      });
    };
    list('commands', 50, (cmd, where) => {
      for (const key of Object.keys(cmd)) if (!['id', 'title', 'prompt'].includes(key)) fail(`${where}.${key}`, 'is not a known command field');
      if (typeof cmd.id !== 'string' || !LOCAL_ID.test(cmd.id)) fail(`${where}.id`, 'must be 1-64 letters, digits, dashes or underscores');
      if (typeof cmd.title !== 'string' || !cmd.title.trim() || cmd.title.length > 80) fail(`${where}.title`, 'must be text of 1-80 characters');
      template(`${where}.prompt`, cmd.prompt, false);
      if (cmd.prompt === undefined && raw.main === undefined) fail(where, 'needs a prompt, or a main.js that registers its handler');
      return cmd.id;
    });
    list('slashCommands', 50, (cmd, where) => {
      for (const key of Object.keys(cmd)) if (!['name', 'description', 'prompt'].includes(key)) fail(`${where}.${key}`, 'is not a known slash command field');
      if (typeof cmd.name !== 'string' || !SLASH.test(cmd.name)) fail(`${where}.name`, 'must be 1-32 lowercase letters, digits or dashes, starting with a letter (no leading /)');
      if (typeof cmd.description !== 'string' || !cmd.description.trim() || cmd.description.length > 200) fail(`${where}.description`, 'must be text of 1-200 characters');
      template(`${where}.prompt`, cmd.prompt, true);
      return cmd.name;
    });
    list('panels', 10, (panel, where) => {
      for (const key of Object.keys(panel)) if (!['id', 'title', 'html'].includes(key)) fail(`${where}.${key}`, 'is not a known panel field');
      if (typeof panel.id !== 'string' || !LOCAL_ID.test(panel.id)) fail(`${where}.id`, 'must be 1-64 letters, digits, dashes or underscores');
      if (typeof panel.title !== 'string' || !panel.title.trim() || panel.title.length > 60) fail(`${where}.title`, 'must be text of 1-60 characters');
      const bad = relativePathError(panel.html);
      if (bad) fail(`${where}.html`, bad);
      else if (!/\.html$/.test(panel.html)) fail(`${where}.html`, 'must be an .html file');
      else if (dir) { const r = fileInside(dir, panel.html); if (r.error) fail(`${where}.html`, `${panel.html} ${r.error}`); }
      return panel.id;
    });
  }
  if (errors.length) return {errors};
  return {errors: [], manifest: {
    name: raw.name, version: raw.version, description: raw.description || '', main: raw.main || '', permissions: permissions.slice(),
    contributes: {
      commands: (c.commands || []).map(x => ({id: x.id, title: x.title, ...(x.prompt !== undefined ? {prompt: x.prompt} : {})})),
      slashCommands: (c.slashCommands || []).map(x => ({name: x.name, description: x.description, prompt: x.prompt})),
      panels: (c.panels || []).map(x => ({id: x.id, title: x.title, html: x.html})),
    },
  }};
}

function readManifest(dir, folder) {
  const file = path.join(dir, 'extension.json');
  let text;
  try {
    const st = fs.statSync(file);
    if (!st.isFile()) return {errors: ['extension.json is not a file.']};
    if (st.size > MANIFEST_MAX) return {errors: [`extension.json is larger than ${MANIFEST_MAX / 1024} KB.`]};
    text = fs.readFileSync(file, 'utf8');
  } catch { return {errors: ['extension.json is missing.']}; }
  let raw;
  try { raw = JSON.parse(text.replace(/^﻿/, '')); } catch (error) { return {errors: [`extension.json is not valid JSON: ${error.message}`]}; }
  return validateManifest(raw, {dir, folder});
}

function expand(template, ctx) {
  return template.replace(/\{\{\s*(input|workspace|account|date|session)\s*\}\}/g, (_, key) => String(ctx[key] ?? ''));
}
function publicSession(s) {
  return s && {id: s.id, account: s.account, provider: s.provider, role: s.role, status: s.status, workspace: s.workspace, bot: s.bot || ''};
}
// What extensions see of the hub's events: session lifecycle and turns, never
// approvals, deltas, tool input/output or file changes.
function filterEvent(value) {
  if (!value || typeof value !== 'object') return null;
  if (value.type === 'session' && value.session) return {type: 'session', session: publicSession(value.session)};
  if (value.type !== 'session_event' || !value.event) return null;
  const e = value.event, session = e.session;
  switch (e.kind) {
    case 'status': return {type: 'status', session, status: e.status};
    case 'message': return e.role === 'user' ? {type: 'message', session, role: 'user', text: clip(e.text, 4000)} : null;
    case 'turn_end': return {type: 'turn_end', session, ok: e.ok === true, text: clip(e.text, 4000), error: clip(e.error, 500), costUsd: Number(e.costUsd) || 0, durationMs: Number(e.durationMs) || 0, model: String(e.model || '')};
    case 'tool': return {type: 'tool', session, name: String(e.name || ''), status: String(e.status || '')};
    default: return null;
  }
}
// Rate limiter: at most `n` calls per `ms`.
function limiter(n, ms, now) {
  const hits = [];
  return () => { const t = now(); while (hits.length && hits[0] <= t - ms) hits.shift(); if (hits.length >= n) return false; hits.push(t); return true; };
}
const sandboxAvailable = () => { try { return process.allowedNodeEnvironmentFlags.has('--permission'); } catch { return false; } };
// The runtime main.js is forked with, for the "sandbox not active" notice.
const runtimeLabel = () => (process.versions.electron ? `Electron ${process.versions.electron} (Node ${process.versions.node})` : `Node ${process.versions.node}`);

// -------------------------------------------------------------- host --
class ExtensionHost extends EventEmitter {
  constructor({userDir, stateDir, hub = null, policy = null, workspace = '', timeoutMs = 10000, activationTimeoutMs = 30000, restartBaseMs = 1000, maxRestarts = 3, stableMs = 60000, storageMaxBytes = 256 * 1024, sandbox = 'auto', now = () => Date.now(), log = () => {}} = {}) {
    super();
    if (!userDir || !stateDir) throw new Error('ExtensionHost needs userDir and stateDir.');
    Object.assign(this, {userDir, stateDir, hub, policy, timeoutMs, activationTimeoutMs, restartBaseMs, maxRestarts, stableMs, storageMaxBytes, now, log});
    this.workspace = workspace ? path.resolve(workspace) : '';
    this.sandbox = sandbox === 'auto' ? sandboxAvailable() : sandbox === true;
    this.extensions = new Map(); this.state = {disabled: [], trustedWorkspaces: []}; this.stateLoaded = false;
    this.panelSubscribers = new Set(); this.storageQueue = new Map(); this.blocked = ''; this.disposed = false;
    this.onHubEvent = value => this.forwardEvent(value);
    if (hub) hub.on('event', this.onHubEvent);
  }

  // ------------------------------------------------------- state --
  stateFile() { return path.join(this.stateDir, 'extensions.json'); }
  async loadState() {
    try {
      const d = JSON.parse(await fsp.readFile(this.stateFile(), 'utf8'));
      this.state = {disabled: Array.isArray(d?.disabled) ? d.disabled.filter(x => typeof x === 'string') : [], trustedWorkspaces: Array.isArray(d?.trustedWorkspaces) ? d.trustedWorkspaces.filter(x => typeof x === 'string') : []};
    } catch { this.state = {disabled: [], trustedWorkspaces: []}; }
    this.stateLoaded = true;
  }
  async saveState() {
    await fsp.mkdir(this.stateDir, {recursive: true, mode: 0o700});
    const temp = `${this.stateFile()}.${process.pid}.${crypto.randomBytes(3).toString('hex')}.tmp`;
    await fsp.writeFile(temp, JSON.stringify(this.state, null, 2), {mode: 0o600});
    await fsp.rename(temp, this.stateFile());
  }
  key(ext) { return ext.source === 'user' ? ext.name : `${ext.workspace}#${ext.name}`; }
  sameDir(a, b) { const n = p => (process.platform === 'win32' ? path.resolve(p).toLowerCase() : path.resolve(p)); return n(a) === n(b); }
  isTrusted(dir) { return !!dir && this.state.trustedWorkspaces.some(d => this.sameDir(d, dir)); }

  // ----------------------------------------------------- discovery --
  async load() {
    if (this.disposed) throw new Error('The extension host was disposed.');
    if (!this.stateLoaded) await this.loadState();
    await Promise.all([...this.extensions.values()].map(ext => this.stopChild(ext)));
    this.extensions.clear();
    this.blocked = this.policy?.disabled?.('extensions') ? 'Extensions are turned off by your administrator.' : '';
    if (!this.blocked) {
      this.discover(this.userDir, 'user');
      if (this.workspace && this.isTrusted(this.workspace)) this.discover(path.join(this.workspace, '.overkill', 'extensions'), 'workspace');
      for (const ext of this.extensions.values()) if (this.runnable(ext) && ext.manifest.main) this.startChild(ext);
    }
    this.changed();
    return this.list();
  }
  discover(root, source) {
    let entries = [];
    try { entries = fs.readdirSync(root, {withFileTypes: true}); } catch { return; }
    for (const entry of entries.filter(e => e.isDirectory() && !e.name.startsWith('.')).sort((a, b) => a.name.localeCompare(b.name)).slice(0, 100)) {
      const dir = path.join(root, entry.name);
      const {manifest, errors} = readManifest(dir, entry.name);
      const name = manifest?.name || entry.name;
      const ext = {name, source, dir, workspace: source === 'workspace' ? this.workspace : '', manifest: manifest || null, errors: errors.slice(), child: null, status: 'stopped', handlers: new Set(), subscribed: false, restarts: 0, lastError: '', logs: [], pending: new Map(), sandboxed: false, timers: new Set(), sendLimit: limiter(20, 60000, this.now), notifyLimit: limiter(10, 60000, this.now)};
      if (this.extensions.has(name)) { ext.errors.push(`Another extension is already called "${name}" (${this.extensions.get(name).source}); this one is not loaded.`); this.extensions.set(`${source}:${name}`, ext); continue; }
      if (manifest && this.policy?.allows && !this.policy.allows('extension', name)) ext.errors.push('Your administrator has not allowed this extension.');
      if (manifest) this.checkConflicts(ext);
      this.extensions.set(name, ext);
    }
  }
  checkConflicts(ext) {
    const taken = new Set();
    for (const other of this.extensions.values()) for (const s of other.manifest?.contributes.slashCommands || []) taken.add(s.name);
    for (const s of ext.manifest.contributes.slashCommands) if (taken.has(s.name)) ext.errors.push(`The slash command /${s.name} is already used by another extension.`);
  }
  enabled(ext) { return !this.state.disabled.includes(this.key(ext)); }
  runnable(ext) { return !!ext.manifest && !ext.errors.length && this.enabled(ext) && !this.blocked && !this.disposed; }
  get(name) {
    const ext = this.extensions.get(name);
    if (typeof name !== 'string' || !ext) throw new Error(`There is no extension called ${name}.`);
    return ext;
  }
  view(ext) {
    const m = ext.manifest;
    return {
      name: ext.name, version: m?.version || '', description: m?.description || '', source: ext.source, dir: ext.dir,
      enabled: this.enabled(ext), status: ext.errors.length ? 'invalid' : !this.enabled(ext) ? 'disabled' : m?.main ? ext.status : 'ready',
      errors: ext.errors.slice(), permissions: m?.permissions || [], hasMain: !!m?.main, sandboxed: ext.sandboxed, restarts: ext.restarts, lastError: ext.lastError, logs: ext.logs.slice(-20),
      commands: (m?.contributes.commands || []).map(c => ({id: `${ext.name}.${c.id}`, title: c.title, kind: ext.handlers.has(c.id) ? 'handler' : c.prompt !== undefined ? 'prompt' : 'pending'})),
      slashCommands: (m?.contributes.slashCommands || []).map(s => ({name: s.name, description: s.description})),
      panels: (m?.contributes.panels || []).map(p => ({id: p.id, title: p.title})),
    };
  }
  list() { return [...this.extensions.values()].map(ext => this.view(ext)); }
  status() { return {blocked: this.blocked, workspace: this.workspace, workspaceTrusted: this.isTrusted(this.workspace), sandbox: this.sandbox, sandboxRuntime: runtimeLabel(), extensions: this.list()}; }
  changed() { if (!this.disposed) this.emit('change', this.list()); }

  async enable(name) { return this.setEnabled(name, true); }
  async disable(name) { return this.setEnabled(name, false); }
  async setEnabled(name, on) {
    if (this.blocked) throw new Error(this.blocked);
    const ext = this.get(name), key = this.key(ext);
    this.state.disabled = this.state.disabled.filter(k => k !== key);
    if (!on) this.state.disabled.push(key);
    await this.saveState();
    if (!on) { await this.stopChild(ext); ext.restarts = 0; ext.lastError = ''; this.panelSubscribers.delete(name); }
    else if (this.runnable(ext) && ext.manifest.main && !ext.child) { ext.restarts = 0; this.startChild(ext); }
    this.changed();
    return this.view(ext);
  }
  async setWorkspace(dir) { this.workspace = dir ? path.resolve(dir) : ''; return this.load(); }
  async trustWorkspace(dir) {
    if (typeof dir !== 'string' || !path.isAbsolute(dir) || !(await fsp.stat(dir).catch(() => null))?.isDirectory()) throw new Error('Choose a workspace folder to trust.');
    if (this.policy?.workspaceAllowed && !this.policy.workspaceAllowed(dir)) throw new Error('Your administrator does not allow this workspace.');
    if (!this.stateLoaded) await this.loadState();
    if (!this.isTrusted(dir)) { this.state.trustedWorkspaces.push(path.resolve(dir)); await this.saveState(); }
    if (!this.workspace || this.sameDir(this.workspace, dir)) { this.workspace = path.resolve(dir); return this.load(); }
    return this.list();
  }
  async untrustWorkspace(dir) {
    if (!this.stateLoaded) await this.loadState();
    this.state.trustedWorkspaces = this.state.trustedWorkspaces.filter(d => !this.sameDir(d, String(dir || '')));
    await this.saveState();
    return this.load();
  }

  // ------------------------------------------------------ processes --
  startChild(ext) {
    if (ext.child || this.disposed) return;
    const permissions = ext.manifest.permissions;
    // Use the real directory everywhere: with Node's permission model the
    // first realpath of the module path must stay inside the allowed roots, and
    // a symlinked temp root (/var -> /private/var on macOS) otherwise resolves
    // to an ancestor like /var and the require is refused.
    let dir = ext.dir;
    try { dir = fs.realpathSync.native(ext.dir); } catch {}
    const env = {OVERKILL_EXTENSION: ext.name, OVERKILL_EXTENSION_MAIN: path.join(dir, ...ext.manifest.main.split('/')), OVERKILL_EXTENSION_PERMISSIONS: permissions.join(','), NODE_ENV: 'production'};
    // Only what a Node process needs to run; never the app's secrets or tokens.
    for (const k of ['PATH', 'Path', 'SystemRoot', 'SYSTEMROOT', 'TEMP', 'TMP', 'TMPDIR', 'HOME', 'USERPROFILE', 'LANG', 'LC_ALL', 'TZ']) if (process.env[k] !== undefined) env[k] = process.env[k];
    if (process.versions.electron) env.ELECTRON_RUN_AS_NODE = '1';
    // No fallback to an unsandboxed run on failure: an extension could fake the
    // failure to get out of the sandbox. Support is decided up front instead.
    const sandbox = this.sandbox;
    const execArgv = sandbox ? ['--permission', `--allow-fs-read=${RUNTIME}`, `--allow-fs-read=${dir}`] : [];
    let child;
    try { child = fork(RUNTIME, [], {cwd: dir, env, execArgv, silent: true, serialization: 'json', windowsHide: true}); }
    catch (error) { ext.lastError = `Could not start: ${error.message}`; ext.status = 'crashed'; return; }
    ext.child = child; ext.status = 'starting'; ext.sandboxed = sandbox; ext.killReason = null; ext.startedAt = this.now(); ext.handlers = new Set(); ext.subscribed = false; ext.stopping = false; ext.stderr = '';
    const capture = stream => {
      let partial = '';
      stream?.setEncoding('utf8');
      stream?.on('data', chunk => {
        if (stream === child.stderr && ext.stderr.length < 4000) ext.stderr += chunk;
        const lines = (partial + chunk).split(/\r?\n/); partial = lines.pop();
        for (const line of lines) if (line.trim()) { ext.logs.push(clip(line, 500)); if (ext.logs.length > 100) ext.logs.shift(); }
      });
    };
    capture(child.stdout); capture(child.stderr);
    child.on('message', m => { if (ext.child === child) this.onChildMessage(ext, child, m); });
    child.on('error', error => { if (ext.child === child) ext.lastError = clip(error.message, 500); });
    child.on('exit', (code, signal) => this.onChildExit(ext, child, code, signal));
    ext.activation = this.timer(ext, () => {
      if (ext.child !== child || ext.status !== 'starting') return;
      ext.killReason = `main.js did not finish starting within ${Math.round(this.activationTimeoutMs / 1000)} s; it was stopped.`;
      child.kill('SIGKILL');
    }, this.activationTimeoutMs);
  }
  timer(ext, fn, ms) { const t = setTimeout(() => { ext.timers.delete(t); fn(); }, ms); t.unref?.(); ext.timers.add(t); return t; }
  stopChild(ext) {
    for (const t of ext.timers) clearTimeout(t);
    ext.timers.clear();
    const child = ext.child;
    let exited = Promise.resolve();
    if (child) {
      ext.stopping = true;
      exited = child.exitCode !== null || child.signalCode !== null ? exited : new Promise(resolve => child.once('exit', () => resolve()));
      try { child.kill('SIGKILL'); } catch {}
    }
    ext.child = null; ext.status = 'stopped'; ext.handlers = new Set(); ext.subscribed = false;
    this.rejectPending(ext, new RpcError(ERR.UNAVAILABLE, `${ext.name} was stopped.`));
    return exited;
  }
  rejectPending(ext, error) { for (const p of ext.pending.values()) { clearTimeout(p.timer); p.reject(error); } ext.pending.clear(); }
  onChildExit(ext, child, code, signal) {
    if (ext.child !== child) return;
    ext.child = null; ext.handlers = new Set(); ext.subscribed = false;
    clearTimeout(ext.activation);
    this.rejectPending(ext, new RpcError(ERR.UNAVAILABLE, `${ext.name} stopped (${signal || `exit ${code}`}).`));
    if (ext.stopping || this.disposed) { ext.status = 'stopped'; this.changed(); return; }
    if (ext.status === 'running' && this.now() - (ext.readyAt || ext.startedAt) >= this.stableMs) ext.restarts = 0;
    ext.restarts++;
    const tail = (ext.stderr || '').trim().split(/\r?\n/).slice(-3).join(' ');
    ext.lastError = ext.killReason || clip(`Stopped unexpectedly (${signal || `exit ${code}`})${tail ? `: ${tail}` : ''}`, 600);
    ext.killReason = null;
    if (ext.restarts > this.maxRestarts) {
      ext.status = 'crashed';
      ext.lastError = `${ext.lastError} Not restarted after ${this.maxRestarts} restarts; turn it off and on to try again.`;
    } else {
      ext.status = 'restarting';
      this.timer(ext, () => { if (this.runnable(ext) && !ext.child) this.startChild(ext); this.changed(); }, this.restartBaseMs * 2 ** (ext.restarts - 1));
    }
    this.changed();
  }
  reply(child, id, result, error) {
    if (!child.connected) return;
    try { child.send(error ? {jsonrpc: '2.0', id, error: {code: error.code || ERR.INVALID, message: clip(error.message, 1000)}} : {jsonrpc: '2.0', id, result: result === undefined ? null : result}); } catch {}
  }
  async onChildMessage(ext, child, m) {
    if (!m || typeof m !== 'object' || m.jsonrpc !== '2.0') return;
    if (m.method === 'ready') { clearTimeout(ext.activation); ext.status = 'running'; ext.readyAt = this.now(); this.changed(); return; }
    if (m.method === 'activateFailed') { ext.killReason = clip(`main.js failed to start: ${m.params?.message || ''}`, 1000); return; }
    if (m.method === undefined) {
      const p = ext.pending.get(m.id);
      if (!p) return;
      ext.pending.delete(m.id); clearTimeout(p.timer);
      if (m.error) p.reject(new RpcError(Number(m.error.code) || ERR.INVALID, clip(m.error.message, 1000))); else p.resolve(m.result);
      return;
    }
    if (typeof m.method !== 'string' || m.id === undefined) return;
    try { this.reply(child, m.id, await this.call(ext, m.method, m.params, 'main')); }
    catch (error) { this.reply(child, m.id, undefined, error instanceof RpcError ? error : new RpcError(ERR.INVALID, error.message)); }
  }
  callChild(ext, method, params) {
    const child = ext.child;
    if (!child || !child.connected || !['running', 'starting'].includes(ext.status)) return Promise.reject(new RpcError(ERR.UNAVAILABLE, `${ext.name} is not running (${ext.status}).`));
    ext.nextId = (ext.nextId || 0) + 1;
    const id = ext.nextId;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        ext.pending.delete(id);
        ext.killReason = `${method} did not answer within ${Math.round(this.timeoutMs / 1000)} s; the extension was stopped.`;
        reject(new RpcError(ERR.TIMEOUT, ext.killReason));
        try { child.kill('SIGKILL'); } catch {}
      }, this.timeoutMs);
      timer.unref?.();
      ext.pending.set(id, {resolve, reject, timer});
      try { child.send({jsonrpc: '2.0', id, method, params}); } catch (error) { clearTimeout(timer); ext.pending.delete(id); reject(new RpcError(ERR.UNAVAILABLE, error.message)); }
    });
  }

  // ------------------------------------------------------- the API --
  need(ext, permission, method) {
    if (!ext.manifest.permissions.includes(permission)) throw new RpcError(ERR.DENIED, `${ext.name}: ${method} needs the "${permission}" permission, which extension.json does not ask for.`);
  }
  sessions() { return (this.hub?.listSessions?.() || []).map(publicSession); }
  findSession(id) {
    const s = typeof id === 'string' ? this.sessions().find(x => x.id === id) : null;
    if (!s) throw new RpcError(ERR.PARAMS, 'That session is not running.');
    return s;
  }
  // One permission-checked API for main.js processes and panels.
  async call(ext, method, params, origin) {
    if (!this.runnable(ext)) throw new RpcError(ERR.UNAVAILABLE, `${ext.name} is turned off.`);
    const p = params && typeof params === 'object' ? params : {};
    switch (method) {
      case 'sessions.list': this.need(ext, 'sessions.read', method); return this.sessions();
      case 'sessions.subscribe':
        this.need(ext, 'sessions.read', 'sessions.onEvent');
        if (origin === 'panel') this.panelSubscribers.add(ext.name); else ext.subscribed = true;
        return {subscribed: true};
      case 'sessions.unsubscribe':
        if (origin === 'panel') this.panelSubscribers.delete(ext.name); else ext.subscribed = false;
        return {subscribed: false};
      case 'sessions.send': {
        this.need(ext, 'sessions.send', method);
        if (typeof p.text !== 'string' || !p.text.trim() || p.text.length > TEXT_MAX) throw new RpcError(ERR.PARAMS, `sessions.send needs text of 1-${TEXT_MAX} characters.`);
        if (!ext.sendLimit()) throw new RpcError(ERR.LIMIT, `${ext.name} sent too many messages; at most 20 a minute.`);
        return this.sendFrom(ext, p.session, p.text, origin);
      }
      case 'ui.notify': {
        this.need(ext, 'notify', method);
        if (typeof p.text !== 'string' || !p.text.trim()) throw new RpcError(ERR.PARAMS, 'ui.notify needs text.');
        if (!ext.notifyLimit()) throw new RpcError(ERR.LIMIT, `${ext.name} sent too many notifications; at most 10 a minute.`);
        this.emit('notify', {extension: ext.name, text: clip(p.text.replace(/\s+/g, ' ').trim(), 300)});
        return {shown: true};
      }
      case 'storage.get': this.need(ext, 'storage', method); return this.storageGet(ext, p.key);
      case 'storage.set': this.need(ext, 'storage', method); return this.storageSet(ext, p.key, p.value);
      case 'commands.register': {
        if (origin !== 'main') throw new RpcError(ERR.METHOD, 'Panels cannot register commands.');
        if (!ext.manifest.contributes.commands.some(c => c.id === p.id)) throw new RpcError(ERR.PARAMS, `${ext.name}: command "${p.id}" is not declared in extension.json contributes.commands.`);
        ext.handlers.add(p.id); this.changed();
        return {registered: `${ext.name}.${p.id}`};
      }
      default: throw new RpcError(ERR.METHOD, `Unknown method ${clip(method, 80)}.`);
    }
  }
  async sendFrom(ext, sessionId, text, origin) {
    const s = this.findSession(sessionId);
    if (!this.hub?.send) throw new RpcError(ERR.UNAVAILABLE, 'Sessions are not available.');
    const r = await this.hub.send({session: s.id, text});
    this.emit('send', {extension: ext.name, session: s.id, text: clip(text, 300), origin});
    return {session: s.id, ...(r && typeof r === 'object' ? r : {})};
  }
  forwardEvent(value) {
    const event = filterEvent(value);
    if (!event) return;
    for (const ext of this.extensions.values()) {
      if (ext.subscribed && ext.child?.connected && ext.status === 'running' && this.runnable(ext)) { try { ext.child.send({jsonrpc: '2.0', method: 'sessions.event', params: event}); } catch {} }
    }
    for (const name of this.panelSubscribers) { const ext = this.extensions.get(name); if (ext && this.runnable(ext)) this.emit('panel-event', {extension: name, event}); }
  }

  // ------------------------------------------------------- storage --
  storageFile(ext) {
    const folder = ext.source === 'user' ? 'user' : `ws-${crypto.createHash('sha256').update(ext.workspace.toLowerCase()).digest('hex').slice(0, 16)}`;
    return path.join(this.stateDir, 'extension-storage', folder, `${ext.name}.json`);
  }
  async storageRead(ext) { try { const d = JSON.parse(await fsp.readFile(this.storageFile(ext), 'utf8')); return d && typeof d === 'object' && !Array.isArray(d) ? d : {}; } catch { return {}; } }
  checkKey(key) { if (typeof key !== 'string' || !/^[\w.:-]{1,128}$/.test(key)) throw new RpcError(ERR.PARAMS, 'Storage keys are 1-128 letters, digits, dots, colons, dashes or underscores.'); }
  async storageGet(ext, key) { this.checkKey(key); const data = await this.storageRead(ext); return Object.prototype.hasOwnProperty.call(data, key) ? data[key] : null; }
  storageSet(ext, key, value) {
    this.checkKey(key);
    // One write at a time per extension, so concurrent sets do not lose updates.
    const file = this.storageFile(ext);
    const run = (this.storageQueue.get(file) || Promise.resolve()).catch(() => {}).then(async () => {
      const data = await this.storageRead(ext);
      if (value === null || value === undefined) delete data[key];
      else { let copy; try { copy = JSON.parse(JSON.stringify(value)); } catch { throw new RpcError(ERR.PARAMS, 'Storage values must be JSON.'); } data[key] = copy; }
      const text = JSON.stringify(data);
      if (Buffer.byteLength(text) > this.storageMaxBytes) throw new RpcError(ERR.LIMIT, `${ext.name}'s storage would exceed ${Math.round(this.storageMaxBytes / 1024)} KB.`);
      await fsp.mkdir(path.dirname(file), {recursive: true, mode: 0o700});
      const temp = `${file}.${process.pid}.${crypto.randomBytes(3).toString('hex')}.tmp`;
      await fsp.writeFile(temp, text, {mode: 0o600});
      await fsp.rename(temp, file);
      return {saved: true, bytes: Buffer.byteLength(text)};
    });
    this.storageQueue.set(file, run);
    return run;
  }

  // ------------------------------------------------- contributions --
  context(input = {}) {
    const ctx = {input: typeof input.input === 'string' ? clip(input.input, PROMPT_MAX) : '', date: new Date(this.now()).toISOString().slice(0, 10), workspace: this.workspace, account: '', session: ''};
    if (input.session !== undefined && input.session !== null && input.session !== '') {
      const s = this.findSession(input.session);
      Object.assign(ctx, {session: s.id, account: s.account || '', workspace: s.workspace || ctx.workspace});
    }
    return ctx;
  }
  commands() {
    return [...this.extensions.values()].filter(e => this.runnable(e)).flatMap(e => e.manifest.contributes.commands.map(c => ({id: `${e.name}.${c.id}`, title: c.title, extension: e.name, needsSession: c.prompt !== undefined && !e.handlers.has(c.id)})));
  }
  // Run a command: main.js's handler when it registered one, else the
  // command's prompt is sent to the selected session. Both start from a
  // person's click, so a prompt command does not need "sessions.send".
  async runCommand(id, context = {}) {
    const dot = typeof id === 'string' ? id.indexOf('.') : -1;
    if (dot < 1) throw new Error('Unknown command.');
    const ext = this.get(id.slice(0, dot)), local = id.slice(dot + 1);
    if (!this.runnable(ext)) throw new Error(`${ext.name} is turned off or has errors.`);
    const cmd = ext.manifest.contributes.commands.find(c => c.id === local);
    if (!cmd) throw new Error(`${ext.name} has no command ${local}.`);
    const ctx = this.context(context);
    if (ext.handlers.has(local)) {
      // Account and workspace only for extensions that may read sessions.
      const shared = ext.manifest.permissions.includes('sessions.read') ? ctx : {input: ctx.input, date: ctx.date, session: ctx.session};
      return {result: await this.callChild(ext, 'commands.run', {id: local, context: shared})};
    }
    if (cmd.prompt === undefined) throw new Error(`${cmd.title} is not ready yet (${ext.name} is ${ext.status}).`);
    if (!ctx.session) throw new Error('Select a session first.');
    const text = expand(cmd.prompt, ctx).trim();
    return {sent: true, text, ...(await this.sendFrom(ext, ctx.session, text, 'command'))};
  }
  slashCommands() {
    return [...this.extensions.values()].filter(e => this.runnable(e)).flatMap(e => e.manifest.contributes.slashCommands.map(s => ({name: s.name, description: s.description, extension: e.name})));
  }
  // Expand without sending (for a preview in the composer).
  expandSlash(name, context = {}) {
    const ext = [...this.extensions.values()].find(e => this.runnable(e) && e.manifest.contributes.slashCommands.some(s => s.name === name));
    if (!ext) throw new Error(`There is no slash command /${name}.`);
    const cmd = ext.manifest.contributes.slashCommands.find(s => s.name === name);
    return {ext, text: expand(cmd.prompt, this.context(context)).trim()};
  }
  async runSlash(name, context = {}) {
    const {ext, text} = this.expandSlash(String(name || '').replace(/^\//, ''), context);
    if (!context.session) throw new Error('Select a session first.');
    return {sent: true, text, ...(await this.sendFrom(ext, context.session, text, 'slash'))};
  }
  panels() {
    return [...this.extensions.values()].filter(e => this.runnable(e)).flatMap(e => e.manifest.contributes.panels.map(p => ({extension: e.name, id: p.id, title: p.title, url: `overkill-ext://${e.name}/${p.html}`})));
  }
  // A message a panel iframe posted. The renderer passes the extension name
  // of the iframe that sent it (never a name taken from the message).
  async handlePanelMessage(name, msg) {
    const id = msg && (typeof msg.id === 'number' || (typeof msg.id === 'string' && msg.id.length <= 64)) ? msg.id : null;
    const respond = (result, error) => ({type: 'overkill:response', id, ...(error ? {error: {code: error.code || ERR.INVALID, message: clip(error.message, 1000)}} : {result: result === undefined ? null : result})});
    try {
      if (!msg || typeof msg !== 'object' || msg.type !== 'overkill:request' || id === null || typeof msg.method !== 'string') throw new RpcError(ERR.INVALID, 'Not an overkill request.');
      const ext = this.extensions.get(name);
      if (typeof name !== 'string' || !ext || !ext.manifest) throw new RpcError(ERR.UNAVAILABLE, 'That extension is not loaded.');
      return respond(await this.call(ext, msg.method, msg.params, 'panel'));
    } catch (error) { return respond(undefined, error instanceof RpcError ? error : new RpcError(ERR.INVALID, error.message)); }
  }
  // Resolve overkill-ext://<name>/<path> to a file, or an error status.
  resolveFile(name, pathname) {
    const ext = this.extensions.get(name);
    if (!ext || !this.runnable(ext)) return {status: 404};
    let rel;
    try { rel = decodeURIComponent(String(pathname || '').replace(/^\/+/, '')); } catch { return {status: 400}; }
    if (rel === '__overkill/panel-api.js') return {file: PANEL_API, type: MIME['.js']};
    if (relativePathError(rel)) return {status: 403};
    if (rel === 'extension.json') return {status: 403};
    const type = MIME[path.extname(rel).toLowerCase()];
    if (!type) return {status: 403};
    const r = fileInside(ext.dir, rel);
    if (r.error) return {status: r.error === 'does not exist' || r.error === 'is not a file' ? 404 : 403};
    return {file: r.file, type};
  }

  // Stops every extension process; the promise settles when they have exited.
  dispose() {
    if (this.disposed) return this.disposing || Promise.resolve();
    this.disposed = true;
    this.hub?.off?.('event', this.onHubEvent);
    const exits = [...this.extensions.values()].map(ext => this.stopChild(ext));
    this.panelSubscribers.clear();
    this.removeAllListeners('panel-event');
    this.disposing = Promise.all(exits).then(() => {});
    return this.disposing;
  }
}

function panelCSP(name) {
  const self = `'self' overkill-ext://${name}`;
  return [`default-src 'none'`, `script-src ${self}`, `style-src ${self}`, `img-src ${self} data:`, `font-src ${self}`, `connect-src 'none'`, `media-src 'none'`, `frame-src 'none'`, `worker-src 'none'`, `object-src 'none'`, `base-uri 'none'`, `form-action 'none'`, `sandbox allow-scripts`].join('; ');
}
// For main.cjs: protocol.handle('overkill-ext', createProtocolHandler(host)).
function createProtocolHandler(host) {
  return async request => {
    const text = (status, body) => new Response(body, {status, headers: {'Content-Type': 'text/plain; charset=utf-8', 'X-Content-Type-Options': 'nosniff', 'Cache-Control': 'no-store'}});
    let url;
    try { url = new URL(request.url); } catch { return text(400, 'Bad request'); }
    if (url.protocol !== 'overkill-ext:' || !NAME.test(url.hostname) || url.username || url.password || url.port) return text(400, 'Bad request');
    if (request.method !== 'GET' && request.method !== 'HEAD') return text(405, 'Method not allowed');
    const r = host.resolveFile(url.hostname, url.pathname);
    if (!r.file) return text(r.status, r.status === 404 ? 'Not found' : r.status === 400 ? 'Bad request' : 'Forbidden');
    let body;
    try {
      const st = await fsp.stat(r.file);
      if (st.size > FILE_MAX) return text(403, 'File too large');
      body = request.method === 'HEAD' ? null : await fsp.readFile(r.file);
    } catch { return text(404, 'Not found'); }
    return new Response(body, {status: 200, headers: {'Content-Type': r.type, 'Content-Security-Policy': panelCSP(url.hostname), 'X-Content-Type-Options': 'nosniff', 'Cache-Control': 'no-store', 'Referrer-Policy': 'no-referrer'}});
  };
}

module.exports = {ExtensionHost, validateManifest, readManifest, createProtocolHandler, panelCSP, filterEvent, expand, PERMISSIONS, RpcError, ERR, RUNTIME, PANEL_API};
