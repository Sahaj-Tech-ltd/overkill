'use strict';
// IDE bridge: lets VS Code (and forks such as Cursor or Windsurf) talk to the
// Overkill desktop. The desktop runs a loopback-only WebSocket server and writes
// a lock file ~/.overkill/ide/<pid>.json ({port, token, pid, workspaceFolders})
// with mode 0600, like Claude Code's IDE lock files. The extension in ide/vscode
// finds the newest live lock file and connects with the token.
//
// Why WebSocket rather than HTTP + Server-Sent Events: the traffic is
// bidirectional and request/response shaped (showDiff waits for the IDE's
// answer), one socket gives a clear connected/disconnected lifecycle for the
// status bar and for failing pending diffs, and messages stay in order. The
// server is a minimal RFC 6455 implementation on node:http 'upgrade' and
// node:crypto (text frames, client masking, fragmentation, ping/pong, close; no
// extensions, no binary). The extension uses the global WebSocket when the
// extension host has one (Node 22+) and its own small client otherwise, so older
// forks still connect.
//
// Security:
// - Binds 127.0.0.1 only; the Host header must name the loopback address and
//   port (blocks DNS rebinding); Origin headers from web pages are refused.
// - Every connection presents the token, compared in constant time, either as
//   the subprotocol "overkill-token.<token>" (works with the standard WebSocket
//   API, which cannot set headers) or as "x-overkill-ide-authorization: <token>"
//   / "Authorization: Bearer <token>".
// - The lock file is created 0600 in a 0700 directory and removed on stop.
// - Inbound messages are capped (maxMessage, default 4 MB) and malformed frames
//   close the connection.
//
// Protocol: one JSON object per text frame, {"type": ..., ...}.
// IDE -> desktop:
//   hello {ide, version, workspaceFolders[]}
//   selection {file, range:{start:{line,character},end:{line,character}}, text, language?}  (0-based, text capped at 64 KB)
//   diagnostics {file, items:[{severity, message, range, source?, code?}]}
//   openFiles {files[], active?}
//   focus {}                          window gained focus (used to pick the target window)
//   ask {kind:'selection'|'file', file, range?, text?, question?}   from the extension's commands
//   diffResult {id, accepted, text?}  answer to showDiff
// desktop -> IDE:
//   welcome {protocol, app}
//   openFile {path, line?}
//   showDiff {id, path, original, proposed, title}
//   closeDiffs {ids?}
//   error {message}
const crypto = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const {EventEmitter} = require('node:events');

const PROTOCOL = 'overkill-ide.v1';
const TOKEN_PREFIX = 'overkill-token.';
const WS_GUID = '258EAFA5-E914-47DA-95CA-C5AB0DC85B11';
const MAX_SELECTION = 64 * 1024;
const MAX_DIAGNOSTICS = 500;
const MAX_MESSAGE_TEXT = 2000;
const MAX_FILES = 500;
const DEFAULT_MAX_MESSAGE = 4 * 1024 * 1024;
const DEFAULT_DIFF_TIMEOUT = 30 * 60 * 1000;
const DEFAULT_PING = 30 * 1000;

const sha = value => crypto.createHash('sha256').update(String(value)).digest();
const safeEqual = (a, b) => typeof a === 'string' && typeof b === 'string' && crypto.timingSafeEqual(sha(a), sha(b)) && a.length === b.length;
const str = (value, max) => { const s = typeof value === 'string' ? value : ''; return s.length > max ? s.slice(0, max) : s; };
const num = value => (Number.isFinite(value) && value >= 0 ? Math.floor(value) : 0);

function defaultLockDir() { return path.join(os.homedir(), '.overkill', 'ide'); }

// Case-insensitive on Windows, separator-insensitive everywhere.
function normPath(p) {
  if (typeof p !== 'string' || !p) return '';
  let s = p.replace(/\\/g, '/');
  if (/^[A-Za-z]:/.test(s) || process.platform === 'win32') s = s.toLowerCase();
  return s.length > 1 ? s.replace(/\/+$/, '') : s;
}
function inside(file, folder) {
  const f = normPath(file), d = normPath(folder);
  return !!f && !!d && (f === d || f.startsWith(d.endsWith('/') ? d : `${d}/`));
}

function cleanRange(r) {
  const pos = p => ({line: num(p?.line), character: num(p?.character)});
  return {start: pos(r?.start), end: pos(r?.end ?? r?.start)};
}
function cleanFolders(list) {
  return Array.isArray(list) ? list.filter(f => typeof f === 'string' && f).slice(0, 50).map(f => f.slice(0, 4096)) : [];
}

function pidAlive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false;
  try { process.kill(pid, 0); return true; } catch (error) { return error.code === 'EPERM'; }
}

// ---- RFC 6455 framing (server side: receives masked frames, sends unmasked) ----

function encodeFrame(opcode, payload) {
  const len = payload.length;
  let header;
  if (len < 126) { header = Buffer.alloc(2); header[1] = len; }
  else if (len < 65536) { header = Buffer.alloc(4); header[1] = 126; header.writeUInt16BE(len, 2); }
  else { header = Buffer.alloc(10); header[1] = 127; header.writeBigUInt64BE(BigInt(len), 2); }
  header[0] = 0x80 | opcode;
  return Buffer.concat([header, payload]);
}

class Connection extends EventEmitter {
  constructor(socket, head, maxMessage) {
    super();
    this.socket = socket;
    this.maxMessage = maxMessage;
    this.buffer = head && head.length ? Buffer.from(head) : Buffer.alloc(0);
    this.parts = null; // fragmented message in progress
    this.partsLength = 0;
    this.closed = false;
    this.closeSent = false;
    this.alive = true;
    this.decoder = new TextDecoder('utf-8', {fatal: true});
    socket.setNoDelay(true);
    socket.on('data', chunk => { this.buffer = this.buffer.length ? Buffer.concat([this.buffer, chunk]) : chunk; this.parse(); });
    socket.on('error', () => {});
    socket.on('close', () => this.finish(1006, ''));
    if (this.buffer.length) setImmediate(() => this.parse());
  }

  parse() {
    while (!this.closed) {
      const b = this.buffer;
      if (b.length < 2) return;
      const fin = (b[0] & 0x80) !== 0, rsv = b[0] & 0x70, opcode = b[0] & 0x0f;
      const masked = (b[1] & 0x80) !== 0;
      let len = b[1] & 0x7f, offset = 2;
      if (len === 126) { if (b.length < 4) return; len = b.readUInt16BE(2); offset = 4; }
      else if (len === 127) {
        if (b.length < 10) return;
        const big = b.readBigUInt64BE(2);
        if (big > BigInt(this.maxMessage)) return this.fail(1009, 'Message too big.');
        len = Number(big); offset = 10;
      }
      if (rsv) return this.fail(1002, 'Extensions are not supported.');
      if (!masked) return this.fail(1002, 'Client frames must be masked.');
      const control = opcode >= 8;
      if (control && (!fin || len > 125)) return this.fail(1002, 'Bad control frame.');
      if (![0, 1, 2, 8, 9, 10].includes(opcode)) return this.fail(1002, 'Unknown opcode.');
      if (!control && (opcode === 0 ? this.partsLength : 0) + len > this.maxMessage) return this.fail(1009, 'Message too big.');
      if (b.length < offset + 4 + len) return;
      const mask = b.subarray(offset, offset + 4);
      const payload = Buffer.from(b.subarray(offset + 4, offset + 4 + len));
      for (let i = 0; i < payload.length; i++) payload[i] ^= mask[i & 3];
      this.buffer = b.subarray(offset + 4 + len);
      this.frame(fin, opcode, payload);
    }
  }

  frame(fin, opcode, payload) {
    if (opcode === 9) return this.write(10, payload);
    if (opcode === 10) { this.alive = true; return; }
    if (opcode === 8) {
      let code = 1000;
      if (payload.length >= 2) code = payload.readUInt16BE(0);
      else if (payload.length === 1) return this.fail(1002, 'Bad close frame.');
      if (!this.closeSent) this.write(8, payload.length >= 2 ? payload.subarray(0, 2) : Buffer.alloc(0));
      this.closeSent = true;
      this.socket.end();
      return this.finish(code, '');
    }
    if (opcode === 2) return this.fail(1003, 'Only text messages are accepted.');
    if (opcode === 1) {
      if (this.parts) return this.fail(1002, 'Expected a continuation frame.');
      if (fin) return this.text(payload);
      this.parts = [payload]; this.partsLength = payload.length; return;
    }
    // continuation
    if (!this.parts) return this.fail(1002, 'Unexpected continuation frame.');
    this.parts.push(payload); this.partsLength += payload.length;
    if (fin) { const whole = Buffer.concat(this.parts); this.parts = null; this.partsLength = 0; this.text(whole); }
  }

  text(payload) {
    let text;
    try { text = this.decoder.decode(payload); } catch { return this.fail(1007, 'Messages must be UTF-8.'); }
    this.emit('message', text);
  }

  write(opcode, payload) {
    if (this.closed || this.socket.destroyed) return false;
    this.socket.write(encodeFrame(opcode, payload));
    return true;
  }
  send(value) { return this.write(1, Buffer.from(typeof value === 'string' ? value : JSON.stringify(value), 'utf8')); }
  ping() { return this.write(9, Buffer.alloc(0)); }

  close(code = 1000, reason = '') {
    if (this.closed) return;
    if (!this.closeSent) {
      const r = Buffer.from(String(reason).slice(0, 100), 'utf8').subarray(0, 123);
      const p = Buffer.alloc(2 + r.length); p.writeUInt16BE(code, 0); r.copy(p, 2);
      this.write(8, p);
      this.closeSent = true;
    }
    this.socket.end();
    const timer = setTimeout(() => this.socket.destroy(), 1000);
    timer.unref?.();
    this.finish(code, reason);
  }
  fail(code, reason) { this.buffer = Buffer.alloc(0); this.close(code, reason); }
  terminate() { this.socket.destroy(); this.finish(1006, ''); }
  finish(code, reason) {
    if (this.closed) return;
    this.closed = true;
    this.emit('close', code, reason);
  }
}

// ---- the bridge ----

class IdeBridge extends EventEmitter {
  constructor(options = {}) {
    super();
    this.lockDir = options.lockDir || defaultLockDir();
    this.maxMessage = options.maxMessage || DEFAULT_MAX_MESSAGE;
    this.diffTimeout = options.diffTimeout || DEFAULT_DIFF_TIMEOUT;
    this.pingInterval = options.pingInterval || DEFAULT_PING;
    this.appVersion = options.version || '';
    this.workspaceFolders = cleanFolders(options.workspaceFolders);
    this.now = options.now || Date.now;
    this.server = null;
    this.port = 0;
    this.token = '';
    this.lockFile = '';
    this.conns = new Map(); // id -> {conn, info, selection, diagnostics: Map, openFiles}
    this.pending = new Map(); // diff id -> {resolve, reject, timer, client}
    this.nextClient = 1;
    this.pinger = null;
  }

  async start() {
    if (this.server) return {port: this.port, lockFile: this.lockFile};
    this.token = crypto.randomBytes(32).toString('base64url');
    const server = http.createServer((req, res) => { res.writeHead(404, {'Content-Type': 'text/plain'}); res.end('Not found'); });
    server.on('upgrade', (req, socket, head) => this.upgrade(req, socket, head));
    server.on('clientError', (_e, socket) => socket.destroy());
    await new Promise((resolve, reject) => {
      server.once('error', reject);
      server.listen(0, '127.0.0.1', () => { server.off('error', reject); resolve(); });
    });
    this.server = server;
    this.port = server.address().port;
    this.pruneLocks();
    this.writeLock();
    this.pinger = setInterval(() => this.heartbeat(), this.pingInterval);
    this.pinger.unref?.();
    return {port: this.port, lockFile: this.lockFile};
  }

  async stop() {
    if (!this.server) return;
    clearInterval(this.pinger); this.pinger = null;
    for (const [id, p] of this.pending) { clearTimeout(p.timer); p.reject(new Error('The IDE bridge stopped.')); this.pending.delete(id); }
    for (const c of this.conns.values()) c.conn.close(1001, 'Overkill is closing.');
    const server = this.server;
    this.server = null;
    this.removeLock();
    await new Promise(resolve => server.close(() => resolve()));
    for (const c of this.conns.values()) c.conn.terminate();
    this.conns.clear();
  }

  setWorkspaceFolders(folders) {
    this.workspaceFolders = cleanFolders(folders);
    if (this.server) this.writeLock();
  }

  // Lock files of desktops that died without cleaning up.
  pruneLocks() {
    let names = [];
    try { names = fs.readdirSync(this.lockDir); } catch { return; }
    for (const name of names) {
      const m = /^(\d+)\.json$/.exec(name);
      if (!m || Number(m[1]) === process.pid || pidAlive(Number(m[1]))) continue;
      try { fs.unlinkSync(path.join(this.lockDir, name)); } catch {}
    }
  }

  writeLock() {
    fs.mkdirSync(this.lockDir, {recursive: true, mode: 0o700});
    this.lockFile = path.join(this.lockDir, `${process.pid}.json`);
    const body = JSON.stringify({
      port: this.port, token: this.token, pid: process.pid, workspaceFolders: this.workspaceFolders,
      transport: 'ws', host: '127.0.0.1', protocol: PROTOCOL, app: 'overkill', version: this.appVersion,
    }, null, 2);
    const tmp = `${this.lockFile}.${crypto.randomBytes(4).toString('hex')}.tmp`;
    fs.writeFileSync(tmp, body, {mode: 0o600});
    try { fs.chmodSync(tmp, 0o600); } catch {}
    fs.renameSync(tmp, this.lockFile);
  }

  removeLock() {
    if (!this.lockFile) return;
    try { fs.unlinkSync(this.lockFile); } catch {}
  }

  authorized(req) {
    const header = req.headers['x-overkill-ide-authorization'];
    if (typeof header === 'string' && safeEqual(header.trim(), this.token)) return true;
    const auth = req.headers.authorization;
    if (typeof auth === 'string' && /^Bearer /i.test(auth) && safeEqual(auth.slice(7).trim(), this.token)) return true;
    for (const p of this.protocols(req)) if (p.startsWith(TOKEN_PREFIX) && safeEqual(p.slice(TOKEN_PREFIX.length), this.token)) return true;
    return false;
  }
  protocols(req) {
    const h = req.headers['sec-websocket-protocol'];
    return typeof h === 'string' ? h.split(',').map(s => s.trim()).filter(Boolean) : [];
  }

  upgrade(req, socket, head) {
    const reject = (status, text) => {
      if (socket.writable) socket.end(`HTTP/1.1 ${status} ${text}\r\nConnection: close\r\nContent-Length: 0\r\n\r\n`);
      else socket.destroy();
    };
    socket.on('error', () => {});
    const host = String(req.headers.host || '').toLowerCase();
    if (host !== `127.0.0.1:${this.port}` && host !== `localhost:${this.port}`) return reject(403, 'Forbidden');
    const origin = req.headers.origin;
    if (typeof origin === 'string' && /^https?:/i.test(origin)) return reject(403, 'Forbidden');
    const key = req.headers['sec-websocket-key'];
    if (req.method !== 'GET' || String(req.headers.upgrade || '').toLowerCase() !== 'websocket' || req.headers['sec-websocket-version'] !== '13'
      || typeof key !== 'string' || Buffer.from(key, 'base64').length !== 16) return reject(400, 'Bad Request');
    if (!this.authorized(req)) return reject(401, 'Unauthorized');
    const accept = crypto.createHash('sha1').update(key + WS_GUID).digest('base64');
    const lines = ['HTTP/1.1 101 Switching Protocols', 'Upgrade: websocket', 'Connection: Upgrade', `Sec-WebSocket-Accept: ${accept}`];
    if (this.protocols(req).includes(PROTOCOL)) lines.push(`Sec-WebSocket-Protocol: ${PROTOCOL}`);
    socket.write(`${lines.join('\r\n')}\r\n\r\n`);
    const conn = new Connection(socket, head, this.maxMessage);
    const id = `ide-${this.nextClient++}`;
    const at = this.now();
    const entry = {conn, info: {id, ide: '', version: '', workspaceFolders: [], connectedAt: at, lastActive: at, hello: false}, selection: null, diagnostics: new Map(), openFiles: null};
    this.conns.set(id, entry);
    conn.on('message', text => this.onMessage(entry, text));
    conn.on('close', () => this.onClose(entry));
    conn.send({type: 'welcome', protocol: PROTOCOL, app: 'overkill', version: this.appVersion, client: id});
    this.emit('connected', this.publicInfo(entry));
  }

  heartbeat() {
    for (const c of this.conns.values()) {
      if (!c.conn.alive) { c.conn.terminate(); continue; }
      c.conn.alive = false;
      c.conn.ping();
    }
  }

  onClose(entry) {
    if (!this.conns.has(entry.info.id)) return;
    this.conns.delete(entry.info.id);
    for (const [id, p] of this.pending) {
      if (p.client !== entry.info.id) continue;
      clearTimeout(p.timer); this.pending.delete(id);
      p.reject(new Error('The IDE disconnected before answering the diff.'));
    }
    this.emit('disconnected', this.publicInfo(entry));
  }

  onMessage(entry, text) {
    let msg;
    try { msg = JSON.parse(text); } catch { return entry.conn.send({type: 'error', message: 'Messages must be JSON.'}); }
    if (!msg || typeof msg !== 'object' || typeof msg.type !== 'string') return entry.conn.send({type: 'error', message: 'Messages need a type.'});
    const info = entry.info;
    const at = this.now();
    switch (msg.type) {
      case 'hello':
        info.ide = str(msg.ide, 100); info.version = str(msg.version, 50);
        info.workspaceFolders = cleanFolders(msg.workspaceFolders); info.hello = true; info.lastActive = at;
        this.emit('hello', this.publicInfo(entry));
        return;
      case 'focus':
        info.lastActive = at; return;
      case 'selection': {
        const file = str(msg.file, 4096);
        if (!file) return;
        const raw = typeof msg.text === 'string' ? msg.text : '';
        const sel = {file, range: cleanRange(msg.range), text: raw.slice(0, MAX_SELECTION), truncated: raw.length > MAX_SELECTION || msg.truncated === true,
          language: str(msg.language, 50), at, client: info.id, ide: info.ide};
        entry.selection = sel; info.lastActive = at;
        this.emit('selection', {...sel});
        return;
      }
      case 'diagnostics': {
        const file = str(msg.file, 4096);
        if (!file) return;
        const items = (Array.isArray(msg.items) ? msg.items : []).slice(0, MAX_DIAGNOSTICS).map(d => ({
          severity: ['error', 'warning', 'information', 'hint'].includes(d?.severity) ? d.severity : 'error',
          message: str(d?.message, MAX_MESSAGE_TEXT), range: cleanRange(d?.range), source: str(d?.source, 100),
          code: typeof d?.code === 'string' || typeof d?.code === 'number' ? String(d.code).slice(0, 100) : '',
        }));
        if (items.length) entry.diagnostics.set(normPath(file), {file, items, at});
        else entry.diagnostics.delete(normPath(file));
        if (entry.diagnostics.size > 2000) entry.diagnostics.delete(entry.diagnostics.keys().next().value);
        this.emit('diagnostics', {file, items, client: info.id});
        return;
      }
      case 'openFiles': {
        const files = (Array.isArray(msg.files) ? msg.files : []).filter(f => typeof f === 'string' && f).slice(0, MAX_FILES);
        entry.openFiles = {files, active: str(msg.active, 4096), at};
        this.emit('openFiles', {files, active: entry.openFiles.active, client: info.id});
        return;
      }
      case 'ask': {
        const file = str(msg.file, 4096);
        const raw = typeof msg.text === 'string' ? msg.text : '';
        info.lastActive = at;
        this.emit('ask', {kind: msg.kind === 'file' ? 'file' : 'selection', file, range: msg.range ? cleanRange(msg.range) : null,
          text: raw.slice(0, MAX_SELECTION), question: str(msg.question, 10000), language: str(msg.language, 50), client: info.id});
        return;
      }
      case 'diffResult': {
        const p = this.pending.get(msg.id);
        if (!p || p.client !== info.id) return;
        clearTimeout(p.timer); this.pending.delete(msg.id);
        const accepted = msg.accepted === true;
        p.resolve({accepted, text: accepted ? (typeof msg.text === 'string' ? msg.text : p.proposed) : null});
        return;
      }
      default:
        return entry.conn.send({type: 'error', message: `Unknown message type ${msg.type.slice(0, 40)}.`});
    }
  }

  publicInfo(entry) {
    const {id, ide, version, workspaceFolders, connectedAt, lastActive} = entry.info;
    return {id, ide, version, workspaceFolders: workspaceFolders.slice(), connectedAt, lastActive};
  }

  clients() { return [...this.conns.values()].map(e => this.publicInfo(e)); }

  // The window that should handle a file: an explicit client, else the most
  // recently active window whose workspace contains the file (or the workspace),
  // else the most recently active window.
  pickClient({client, path: file, workspace} = {}) {
    if (client) {
      const e = this.conns.get(client);
      if (!e) throw new Error('That IDE window is no longer connected.');
      return e;
    }
    const all = [...this.conns.values()].sort((a, b) => b.info.lastActive - a.info.lastActive);
    if (!all.length) throw new Error('No IDE is connected. Install the Overkill extension in VS Code and run "Overkill: Connect".');
    const owns = e => e.info.workspaceFolders.some(f => (file && inside(file, f)) || (workspace && (inside(workspace, f) || inside(f, workspace))));
    return all.find(owns) || all[0];
  }

  openFile(input = {}) {
    const file = typeof input === 'string' ? input : input.path;
    if (typeof file !== 'string' || !file) throw new Error('openFile needs a path.');
    const e = this.pickClient({...(typeof input === 'object' ? input : {}), path: file});
    const msg = {type: 'openFile', path: file};
    if (Number.isFinite(input.line) && input.line > 0) msg.line = Math.floor(input.line);
    e.conn.send(msg);
    return {client: e.info.id};
  }

  showDiff(input = {}) {
    const file = input.path;
    if (typeof file !== 'string' || !file) return Promise.reject(new Error('showDiff needs a path.'));
    if (typeof input.proposed !== 'string') return Promise.reject(new Error('showDiff needs the proposed text.'));
    let e;
    try { e = this.pickClient(input); } catch (error) { return Promise.reject(error); }
    const id = typeof input.id === 'string' && input.id ? input.id.slice(0, 200) : `diff-${crypto.randomBytes(8).toString('hex')}`;
    if (this.pending.has(id)) return Promise.reject(new Error('A diff with that id is already open.'));
    const timeout = input.timeout || this.diffTimeout;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        if (!this.pending.delete(id)) return;
        e.conn.send({type: 'closeDiffs', ids: [id]});
        reject(new Error('Timed out waiting for the IDE to accept or reject the diff.'));
      }, timeout);
      timer.unref?.();
      this.pending.set(id, {resolve, reject, timer, client: e.info.id, proposed: input.proposed});
      e.conn.send({type: 'showDiff', id, path: file, original: typeof input.original === 'string' ? input.original : null,
        proposed: input.proposed, title: str(input.title, 200) || `Overkill: ${path.basename(file)}`});
    });
  }

  // Close diff editors in every IDE (or only the given ids); pending promises
  // reject so the host can treat them as dismissed.
  closeDiffs(ids) {
    const list = Array.isArray(ids) ? ids : null;
    for (const [id, p] of this.pending) {
      if (list && !list.includes(id)) continue;
      clearTimeout(p.timer); this.pending.delete(id);
      p.reject(new Error('The diff was closed.'));
    }
    for (const c of this.conns.values()) c.conn.send(list ? {type: 'closeDiffs', ids: list} : {type: 'closeDiffs'});
  }

  latestSelection(workspace) {
    let best = null;
    for (const c of this.conns.values()) {
      const s = c.selection;
      if (!s || (workspace && !inside(s.file, workspace))) continue;
      if (!best || s.at > best.at) best = s;
    }
    return best ? {...best, range: cleanRange(best.range)} : null;
  }

  latestDiagnostics(workspace, file) {
    if (file) {
      const key = normPath(file);
      let best = null;
      for (const c of this.conns.values()) { const d = c.diagnostics.get(key); if (d && (!best || d.at > best.at)) best = d; }
      return best ? best.items.slice() : [];
    }
    const byFile = new Map();
    for (const c of this.conns.values()) {
      for (const [key, d] of c.diagnostics) {
        if (workspace && !inside(d.file, workspace)) continue;
        const prev = byFile.get(key);
        if (!prev || d.at > prev.at) byFile.set(key, d);
      }
    }
    return [...byFile.values()].map(d => ({file: d.file, items: d.items.slice()}));
  }

  openFilesFor(workspace) {
    let best = null;
    for (const c of this.conns.values()) {
      if (!c.openFiles) continue;
      if (workspace && !c.info.workspaceFolders.some(f => inside(f, workspace) || inside(workspace, f))) continue;
      if (!best || c.openFiles.at > best.at) best = c.openFiles;
    }
    return best ? {files: best.files.slice(), active: best.active} : null;
  }

  // "@selection" block for the host to prepend to a prompt; '' when there is no
  // non-empty selection in this workspace (or it is older than maxAgeMs).
  contextBlock(workspace, options = {}) {
    const s = this.latestSelection(workspace);
    if (!s || !s.text.trim()) return '';
    if (options.maxAgeMs && this.now() - s.at > options.maxAgeMs) return '';
    return renderSelection(s, workspace);
  }
}

function displayPath(file, workspace) {
  if (workspace && inside(file, workspace) && normPath(file) !== normPath(workspace)) {
    return file.replace(/\\/g, '/').slice(workspace.replace(/\\/g, '/').replace(/\/+$/, '').length + 1);
  }
  return file.replace(/\\/g, '/');
}

function renderSelection(s, workspace) {
  const {start, end} = s.range;
  // A selection ending at column 0 of the next line covers whole lines.
  const endLine = end.character === 0 && end.line > start.line ? end.line : end.line + 1;
  const lines = start.line + 1 === endLine ? `${start.line + 1}` : `${start.line + 1}-${endLine}`;
  const lang = s.language || path.extname(s.file).slice(1).toLowerCase();
  const runs = s.text.match(/`{3,}/g) || [];
  const fence = '`'.repeat(Math.max(3, ...runs.map(r => r.length + 1)));
  const body = s.text.endsWith('\n') ? s.text : `${s.text}\n`;
  const note = s.truncated ? ' (truncated)' : '';
  return `@selection ${displayPath(s.file, workspace)}:${lines}${note}\n${fence}${lang}\n${body}${fence}\n`;
}

module.exports = {IdeBridge, PROTOCOL, TOKEN_PREFIX, MAX_SELECTION, defaultLockDir, normPath, inside, renderSelection, encodeFrame, pidAlive};
