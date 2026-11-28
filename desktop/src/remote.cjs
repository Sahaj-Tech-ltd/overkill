'use strict';
// Remote control from a phone: a small HTTP server (LAN / Tailscale) that lists
// the agent sessions, streams their events, and lets a paired device send
// messages, photos, stop a turn or answer approvals. Also pushes "turn finished"
// and "needs approval" notifications through ntfy.
//
// Security model:
// - A random 32-byte pairing token is shown once inside a URL fragment
//   (http://ip:port/#t=TOKEN). The page exchanges it via POST /api/pair for a
//   per-device secret stored in an HttpOnly SameSite=Strict cookie.
// - Every /api call needs that cookie or "Authorization: Bearer <token|device>".
//   Secrets are compared in constant time (hash + timingSafeEqual); device
//   secrets are only stored hashed.
// - Failed auth is rate limited per IP (10/min -> 429). rotateToken() revokes
//   the token and every paired device.
// - No CORS headers; cross-origin POSTs (Origin mismatch) are refused.
// - The page is static, served with a strict CSP (no inline script).
const crypto = require('node:crypto');
const fs = require('node:fs');
const fsp = require('node:fs/promises');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const {EventEmitter} = require('node:events');
const {rows: qrRows} = require('./qr.cjs');

const MAX_BODY = 12 * 1024 * 1024;
const MAX_IMAGE = 8 * 1024 * 1024;
const RING = 300;
const FAIL_LIMIT = 10, FAIL_WINDOW = 60 * 1000;
const COOKIE = 'ok_remote';
const COOKIE_AGE = 30 * 24 * 3600;
const TOPIC = /^[A-Za-z0-9_-]{6,64}$/;
const SESSION_ID = /^[A-Za-z0-9_.:-]{1,100}$/;
const PAGE_DIR = path.join(__dirname, 'remote-page');
const PAGE_FILES = {'/': ['index.html', 'text/html; charset=utf-8'], '/index.html': ['index.html', 'text/html; charset=utf-8'], '/app.js': ['app.js', 'text/javascript; charset=utf-8'], '/style.css': ['style.css', 'text/css; charset=utf-8']};
const CSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'";
// Event kinds kept in the per-session ring buffer (text_delta is streamed live only).
const KEEP = new Set(['message', 'text_final', 'tool', 'approval', 'approval_resolved', 'turn_end', 'status', 'error', 'info', 'queue']);

const sha = value => crypto.createHash('sha256').update(String(value)).digest();
const safeEqual = (a, b) => typeof a === 'string' && typeof b === 'string' && crypto.timingSafeEqual(sha(a), sha(b)) && a.length === b.length;
const clip = (value, n) => { const s = String(value ?? ''); return s.length > n ? `${s.slice(0, n - 1)}…` : s; };
const newSecret = () => crypto.randomBytes(32).toString('base64url');

function httpError(status, message) { const e = new Error(message); e.status = status; return e; }

function imageType(b) {
  if (b.length > 8 && b.subarray(0, 8).equals(Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]))) return 'png';
  if (b.length > 3 && b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff) return 'jpg';
  return null;
}
function decodeImage(dataUrl) {
  const m = /^data:image\/(jpeg|jpg|png);base64,([A-Za-z0-9+/=\s]+)$/.exec(typeof dataUrl === 'string' ? dataUrl : '');
  if (!m) throw httpError(400, 'Photos must be JPEG or PNG.');
  const data = Buffer.from(m[2], 'base64');
  if (!data.length) throw httpError(400, 'That photo is empty.');
  if (data.length > MAX_IMAGE) throw httpError(413, 'Photos must be under 8 MB.');
  const type = imageType(data);
  if (!type) throw httpError(400, 'Photos must be JPEG or PNG.');
  return {data, type, mime: type === 'png' ? 'image/png' : 'image/jpeg'};
}

function ipv4Kind(address) {
  const [a, b] = address.split('.').map(Number);
  if (a === 100 && b >= 64 && b <= 127) return 'tailscale';
  if (a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168)) return 'lan';
  if (a === 169 && b === 254) return null; // link-local, not reachable usefully
  return 'other';
}
function addresses(host) {
  if (host === '127.0.0.1' || host === 'localhost') return [{kind: 'local', address: '127.0.0.1'}];
  const out = [];
  for (const [name, list] of Object.entries(os.networkInterfaces())) {
    for (const item of list || []) {
      if (item.internal || (item.family !== 'IPv4' && item.family !== 4)) continue;
      const kind = ipv4Kind(item.address);
      if (kind) out.push({kind, address: item.address, interface: name});
    }
  }
  const rank = {tailscale: 0, lan: 1, other: 2};
  return out.sort((x, y) => rank[x.kind] - rank[y.kind]);
}
// Non-ASCII header values (ntfy Title) as RFC 2047 encoded words.
function headerValue(text) {
  const s = String(text).replace(/[\r\n]+/g, ' ');
  return /^[\x20-\x7e]*$/.test(s) ? s : `=?UTF-8?B?${Buffer.from(s, 'utf8').toString('base64')}?=`;
}
function parseCookies(header) {
  const out = {};
  for (const part of String(header || '').split(';')) {
    const i = part.indexOf('=');
    if (i > 0) out[part.slice(0, i).trim()] = part.slice(i + 1).trim();
  }
  return out;
}

class RemoteControl extends EventEmitter {
  constructor({hub, dir = '', saveImage = null, fetchImpl = globalThis.fetch, now = Date.now} = {}) {
    super();
    if (!hub) throw new Error('RemoteControl needs the agent hub.');
    this.hub = hub; this.dir = dir; this.saveImage = saveImage; this.fetchImpl = fetchImpl; this.now = now;
    this.server = null; this.port = 0; this.host = '127.0.0.1';
    this.buffers = new Map();   // session id -> [event]
    this.infos = new Map();     // session id -> info
    this.extra = new Map();     // session id -> {lastAnswer, pending:Set}
    this.seq = 0;
    this.clients = new Set();   // SSE responses
    this.waiters = new Set();   // long-poll resolvers
    this.failures = new Map();  // ip -> [timestamps]
    this.writing = Promise.resolve();
    const saved = this.load();
    this.token = typeof saved.token === 'string' && saved.token.length >= 32 ? saved.token : newSecret();
    this.devices = Array.isArray(saved.devices) ? saved.devices.filter(d => d && typeof d.hash === 'string') : [];
    const push = saved.push || {};
    let server = 'https://ntfy.sh';
    try { server = this.cleanServer(push.ntfyServer || server); } catch {}
    const topic = TOPIC.test(push.ntfyTopic || '') ? push.ntfyTopic : '';
    this.push = {enabled: push.enabled !== false && !!topic, ntfyTopic: topic, ntfyServer: server};
    if (!saved.token) this.persist();
    this.onHubEvent = this.onHubEvent.bind(this);
    hub.on('event', this.onHubEvent);
  }

  // ------------------------------------------------------------ settings --
  file() { return this.dir ? path.join(this.dir, 'remote.json') : ''; }
  load() {
    if (!this.file()) return {};
    try { const v = JSON.parse(fs.readFileSync(this.file(), 'utf8')); return v && typeof v === 'object' ? v : {}; } catch { return {}; }
  }
  persist() {
    if (!this.file()) return this.writing;
    const data = JSON.stringify({token: this.token, devices: this.devices, push: this.push}, null, 2);
    const file = this.file(), tmp = `${file}.${process.pid}.${crypto.randomBytes(4).toString('hex')}.tmp`;
    this.writing = this.writing.then(async () => {
      await fsp.mkdir(this.dir, {recursive: true});
      await fsp.writeFile(tmp, data, {mode: 0o600});
      await fsp.rename(tmp, file);
    }).catch(error => { this.emit('error-log', error); });
    return this.writing;
  }
  cleanServer(value) {
    let url;
    try { url = new URL(String(value || '')); } catch { throw httpError(400, 'Enter a valid ntfy server address.'); }
    if (url.protocol !== 'https:' && url.protocol !== 'http:') throw httpError(400, 'The ntfy server must be an http(s) address.');
    if (url.username || url.password || url.search || url.hash) throw httpError(400, 'The ntfy server address must not contain credentials or a query.');
    return url.origin + url.pathname.replace(/\/+$/, '');
  }
  async setPush(input = {}) {
    const next = {...this.push};
    if (input.ntfyTopic !== undefined) {
      const topic = String(input.ntfyTopic || '').trim();
      if (topic && !TOPIC.test(topic)) throw httpError(400, 'The ntfy topic must be 6–64 letters, digits, "-" or "_".');
      next.ntfyTopic = topic;
    }
    if (input.ntfyServer !== undefined) next.ntfyServer = this.cleanServer(input.ntfyServer || 'https://ntfy.sh');
    if (input.enabled !== undefined) next.enabled = input.enabled === true;
    else if (input.ntfyTopic) next.enabled = true;
    if (!next.ntfyTopic) next.enabled = false;
    this.push = next;
    await this.persist();
    return this.pushSettings();
  }
  pushSettings() { return {...this.push}; }
  async testPush() {
    if (!this.push.ntfyTopic) throw httpError(400, 'Set an ntfy topic first.');
    return this.sendPush({title: 'Overkill', body: 'Test notification from Overkill remote control.', tags: 'white_check_mark'}, true);
  }
  async sendPush({title, body, tags = '', priority = ''}, force = false) {
    const p = this.push;
    if (!p.ntfyTopic || (!p.enabled && !force) || typeof this.fetchImpl !== 'function') return {sent: false};
    const headers = {'Title': headerValue(clip(title, 120)), 'Content-Type': 'text/plain; charset=utf-8'};
    const click = this.publicUrl();
    if (click) headers.Click = click;
    if (tags) headers.Tags = tags;
    if (priority) headers.Priority = priority;
    const controller = typeof AbortController === 'function' ? new AbortController() : null;
    const timer = controller ? setTimeout(() => controller.abort(), 10000) : null;
    try {
      const res = await this.fetchImpl(`${p.ntfyServer}/${p.ntfyTopic}`, {method: 'POST', headers, body: clip(body, 200), signal: controller?.signal});
      if (res && res.ok === false) throw new Error(`ntfy answered ${res.status}`);
      return {sent: true};
    } finally { if (timer) clearTimeout(timer); }
  }

  // --------------------------------------------------------- hub events --
  account(id) { return this.infos.get(id)?.account || 'Agent'; }
  state_(id) { let x = this.extra.get(id); if (!x) { x = {lastAnswer: '', pending: new Map()}; this.extra.set(id, x); } return x; }
  onHubEvent(value) {
    if (!value || typeof value !== 'object') return;
    if (value.type === 'session' && value.session?.id) {
      this.infos.set(value.session.id, value.session);
      this.broadcast('sessions', this.sessions());
      return;
    }
    if (value.type !== 'session_event' || !value.event?.session) return;
    const e = value.event, id = String(e.session);
    if (e.kind === 'text_delta') { this.broadcast('delta', {session: id, text: clip(e.text, 4000)}); return; }
    if (e.kind === 'history' && Array.isArray(e.entries)) {
      for (const entry of e.entries.slice(-40)) this.record(id, {kind: 'message', role: entry.role === 'user' ? 'user' : 'assistant', text: clip(entry.text, 8000), history: true});
      return;
    }
    if (!KEEP.has(e.kind)) return;
    const x = this.state_(id);
    if (e.kind === 'status') {
      const info = this.infos.get(id);
      if (info) this.infos.set(id, {...info, status: e.status});
      if (e.status === 'closed') x.pending.clear();
    }
    if (e.kind === 'approval') x.pending.set(String(e.requestId), true);
    if (e.kind === 'approval_resolved') x.pending.delete(String(e.requestId));
    if (e.kind === 'turn_end' && e.text) x.lastAnswer = String(e.text);
    this.record(id, this.slim(e));
    if (['status', 'approval', 'approval_resolved', 'turn_end'].includes(e.kind)) this.broadcast('sessions', this.sessions());
    if (e.kind === 'turn_end') this.notify(id, e.ok === false ? 'failed' : 'done', e.ok === false ? `Failed: ${e.error || 'the turn did not finish'}` : (e.text || 'Finished.'));
    if (e.kind === 'approval') this.notify(id, 'approval', `Needs approval: ${e.title || 'tool use'}${e.detail ? ` — ${e.detail}` : ''}`);
  }
  slim(e) {
    const out = {kind: e.kind};
    for (const key of ['role', 'text', 'name', 'input', 'output', 'status', 'id', 'requestId', 'title', 'detail', 'decision', 'ok', 'error', 'message', 'images', 'steered']) {
      if (e[key] === undefined) continue;
      out[key] = typeof e[key] === 'string' ? clip(e[key], key === 'text' ? 16000 : 4000) : (typeof e[key] === 'number' || typeof e[key] === 'boolean' ? e[key] : undefined);
    }
    if (e.kind === 'queue') out.count = Array.isArray(e.items) ? e.items.length : 0;
    return out;
  }
  record(id, event) {
    const entry = {seq: ++this.seq, session: id, at: this.now(), ...event};
    let list = this.buffers.get(id);
    if (!list) { list = []; this.buffers.set(id, list); }
    list.push(entry);
    if (list.length > RING) list.splice(0, list.length - RING);
    this.broadcast('event', entry, entry.seq);
    for (const w of [...this.waiters]) w(id);
  }
  notify(id, kind, text) {
    const title = this.account(id);
    const body = clip(String(text).replace(/\s+/g, ' ').trim(), 200);
    this.emit('notify', {session: id, kind, title, body});
    if (this.push.enabled && this.push.ntfyTopic) {
      this.sendPush({title: kind === 'approval' ? `${title} needs approval` : title, body, tags: kind === 'approval' ? 'warning' : kind === 'failed' ? 'x' : 'robot', priority: kind === 'approval' ? 'high' : ''})
        .catch(error => this.emit('push-error', error));
    }
  }

  // ------------------------------------------------------------ queries --
  listInfos() {
    const h = this.hub;
    let list = [];
    try {
      if (typeof h.listSessions === 'function') list = h.listSessions();
      else if (typeof h.sessions === 'function') list = h.sessions();
      else if (h.sessions instanceof Map) list = [...h.sessions.values()].map(s => (typeof s.info === 'function' ? s.info() : s));
    } catch { list = []; }
    for (const info of list || []) if (info?.id) this.infos.set(info.id, info);
    return (list || []).filter(info => info?.id);
  }
  sessions() {
    return this.listInfos().map(info => {
      const x = this.state_(info.id);
      const ws = String(info.workspace || '');
      return {id: info.id, account: info.account || '', provider: info.provider || '', role: info.role || '', status: info.status || '', workspace: ws ? path.win32.basename(ws) : '', lastAnswer: clip(x.lastAnswer, 280), pendingApprovals: x.pending.size, lastSeq: (this.buffers.get(info.id) || []).at(-1)?.seq || 0};
    });
  }
  events(id, after = 0) { return (this.buffers.get(id) || []).filter(e => e.seq > after); }
  requireSession(id) {
    if (!SESSION_ID.test(id || '')) throw httpError(404, 'That session is not running.');
    try { if (typeof this.hub.session === 'function') this.hub.session(id); }
    catch { throw httpError(404, 'That session is not running.'); }
    if (typeof this.hub.session !== 'function' && !this.listInfos().some(s => s.id === id)) throw httpError(404, 'That session is not running.');
  }

  // --------------------------------------------------------------- auth --
  rotateToken() {
    this.token = newSecret();
    this.devices = [];
    for (const res of this.clients) { try { res.end(); } catch {} }
    this.clients.clear();
    this.persist();
    return {rotated: true};
  }
  revokeDevice(id) { const n = this.devices.length; this.devices = this.devices.filter(d => d.id !== id); this.persist(); return {revoked: n !== this.devices.length}; }
  pairingUrls() { return this.addressList().map(a => ({...a, url: `http://${a.address}:${this.port}/#t=${this.token}`})); }
  // The pairing links with a QR code of each (rows of "1" dark / "0" light,
  // null when a link is too long for one), for the Phone & push panel.
  pairingLinks() { return this.pairingUrls().map(l => ({...l, qr: qrRows(l.url)})); }
  addressList() { return this.server ? addresses(this.host) : []; }
  publicUrl() { const a = this.addressList()[0]; return a ? `http://${a.address}:${this.port}/` : ''; }
  limited(ip) {
    const now = this.now(), list = (this.failures.get(ip) || []).filter(t => now - t < FAIL_WINDOW);
    if (list.length) this.failures.set(ip, list); else this.failures.delete(ip);
    return list.length >= FAIL_LIMIT;
  }
  fail(ip) { const list = this.failures.get(ip) || []; list.push(this.now()); this.failures.set(ip, list); }
  device(secret) {
    if (typeof secret !== 'string' || !secret) return null;
    const hash = sha(secret).toString('hex');
    let found = null;
    for (const d of this.devices) if (safeEqual(d.hash, hash)) found = d;
    return found;
  }
  authorized(req) {
    const cookie = parseCookies(req.headers.cookie)[COOKIE];
    const d = this.device(cookie);
    if (d) { d.lastSeen = this.now(); return true; }
    const m = /^Bearer\s+(\S+)$/i.exec(String(req.headers.authorization || ''));
    if (m) {
      if (safeEqual(m[1], this.token)) return true;
      const bd = this.device(m[1]);
      if (bd) { bd.lastSeen = this.now(); return true; }
    }
    return false;
  }
  async pair(req, res, body) {
    if (!safeEqual(String(body?.token || ''), this.token)) { this.fail(req.ip); throw httpError(401, 'That pairing link is not valid any more. Open the newest link from the desktop app.'); }
    const secret = newSecret();
    const device = {id: crypto.randomBytes(6).toString('hex'), hash: sha(secret).toString('hex'), name: clip(String(req.headers['user-agent'] || 'Device').replace(/[\u0000-\u001f]/g, ''), 120), created: this.now(), lastSeen: this.now()};
    this.devices.push(device);
    if (this.devices.length > 20) this.devices.splice(0, this.devices.length - 20);
    await this.persist();
    res.setHeader('Set-Cookie', `${COOKIE}=${secret}; HttpOnly; SameSite=Strict; Path=/; Max-Age=${COOKIE_AGE}`);
    this.emit('paired', {id: device.id, name: device.name});
    return {paired: true, device: device.id};
  }

  // ------------------------------------------------------------- server --
  state() {
    return {
      running: !!this.server, host: this.host, port: this.port,
      urls: this.addressList().map(a => ({...a, url: `http://${a.address}:${this.port}/`})),
      tokenPresent: !!this.token,
      pairedDevices: this.devices.map(d => ({id: d.id, name: d.name, created: d.created, lastSeen: d.lastSeen})),
      push: this.pushSettings(),
    };
  }
  start({port = 0, host = '0.0.0.0'} = {}) {
    if (this.server) return Promise.resolve(this.state());
    if (host !== '0.0.0.0' && host !== '127.0.0.1') throw new Error('Host must be 0.0.0.0 or 127.0.0.1.');
    const server = http.createServer((req, res) => this.handle(req, res));
    server.headersTimeout = 20000; server.requestTimeout = 120000;
    return new Promise((resolve, reject) => {
      server.once('error', reject);
      server.listen(port, host, () => {
        server.off('error', reject);
        this.server = server; this.host = host; this.port = server.address().port;
        this.heartbeat = setInterval(() => { for (const res of this.clients) { try { res.write(': ping\n\n'); } catch {} } }, 25000);
        this.heartbeat.unref?.();
        resolve(this.state());
      });
    });
  }
  stop() {
    const server = this.server;
    this.server = null;
    clearInterval(this.heartbeat);
    for (const res of this.clients) { try { res.end(); } catch {} }
    this.clients.clear();
    for (const w of [...this.waiters]) w(null);
    if (!server) return Promise.resolve();
    return new Promise(resolve => { server.close(() => resolve()); server.closeAllConnections?.(); });
  }
  dispose() { this.hub.off?.('event', this.onHubEvent); return this.stop(); }

  broadcast(name, data, id) {
    if (!this.clients.size) return;
    const chunk = `${id ? `id: ${id}\n` : ''}event: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
    for (const res of this.clients) { try { res.write(chunk); } catch {} }
  }
  security(res) {
    res.setHeader('X-Content-Type-Options', 'nosniff');
    res.setHeader('Referrer-Policy', 'no-referrer');
    res.setHeader('X-Frame-Options', 'DENY');
    res.setHeader('Cache-Control', 'no-store');
    res.setHeader('Cross-Origin-Resource-Policy', 'same-origin');
  }
  json(res, status, value) {
    const body = JSON.stringify(value);
    res.writeHead(status, {'Content-Type': 'application/json; charset=utf-8', 'Content-Length': Buffer.byteLength(body)});
    res.end(body);
  }
  readBody(req) {
    return new Promise((resolve, reject) => {
      const declared = Number(req.headers['content-length'] || 0);
      if (declared > MAX_BODY) { reject(httpError(413, 'That request is too large (12 MB at most).')); return; }
      const chunks = []; let size = 0, done = false;
      req.on('data', chunk => {
        if (done) return;
        size += chunk.length;
        if (size > MAX_BODY) { done = true; reject(httpError(413, 'That request is too large (12 MB at most).')); req.resume(); return; }
        chunks.push(chunk);
      });
      req.on('end', () => {
        if (done) return; done = true;
        const text = Buffer.concat(chunks).toString('utf8');
        if (!text) { resolve({}); return; }
        try { const v = JSON.parse(text); resolve(v && typeof v === 'object' ? v : {}); } catch { reject(httpError(400, 'The request body must be JSON.')); }
      });
      req.on('error', error => { if (!done) { done = true; reject(error); } });
    });
  }
  async handle(req, res) {
    req.ip = req.socket.remoteAddress || '';
    this.security(res);
    try {
      const url = new URL(req.url, 'http://remote.invalid');
      const p = url.pathname;
      if (!p.startsWith('/api/')) return this.page(req, res, p);
      if (req.method === 'OPTIONS') throw httpError(405, 'Not allowed.');
      if (req.method !== 'GET' && req.method !== 'HEAD') {
        const origin = req.headers.origin;
        if (origin && origin !== 'null') { let host = ''; try { host = new URL(origin).host; } catch {} if (host !== req.headers.host) throw httpError(403, 'Cross-origin requests are not allowed.'); }
        else if (origin === 'null') throw httpError(403, 'Cross-origin requests are not allowed.');
      }
      if (this.limited(req.ip)) { res.setHeader('Retry-After', '60'); throw httpError(429, 'Too many failed attempts. Wait a minute.'); }
      if (p === '/api/pair' && req.method === 'POST') return this.json(res, 200, await this.pair(req, res, await this.readBody(req)));
      if (!this.authorized(req)) { this.fail(req.ip); throw httpError(401, 'Pair this device first: open the link shown in the desktop app.'); }
      return await this.api(req, res, url);
    } catch (error) {
      const status = error.status || 400;
      if (!res.headersSent) this.json(res, status, {error: status >= 500 ? 'Something went wrong.' : error.message});
      else try { res.end(); } catch {}
    }
  }
  async page(req, res, p) {
    const entry = PAGE_FILES[p];
    if (!entry || (req.method !== 'GET' && req.method !== 'HEAD')) { res.writeHead(404, {'Content-Type': 'text/plain; charset=utf-8'}); res.end('Not found'); return; }
    const body = await fsp.readFile(path.join(PAGE_DIR, entry[0]));
    res.writeHead(200, {'Content-Type': entry[1], 'Content-Length': body.length, 'Content-Security-Policy': CSP});
    res.end(req.method === 'HEAD' ? undefined : body);
  }
  async api(req, res, url) {
    const p = url.pathname, method = req.method;
    if (p === '/api/sessions' && method === 'GET') return this.json(res, 200, {sessions: this.sessions(), seq: this.seq});
    if (p === '/api/stream' && method === 'GET') return this.stream(req, res, url);
    if (p === '/api/unpair' && method === 'POST') {
      const d = this.device(parseCookies(req.headers.cookie)[COOKIE]);
      if (d) this.revokeDevice(d.id);
      res.setHeader('Set-Cookie', `${COOKIE}=; HttpOnly; SameSite=Strict; Path=/; Max-Age=0`);
      return this.json(res, 200, {unpaired: !!d});
    }
    const m = /^\/api\/sessions\/([^/]+)\/(events|send|stop|approve)$/.exec(p);
    if (!m) throw httpError(404, 'Not found.');
    const id = decodeURIComponent(m[1]), action = m[2];
    this.requireSession(id);
    if (action === 'events' && method === 'GET') {
      const after = Math.max(0, Number(url.searchParams.get('after')) || 0);
      const wait = Math.min(30, Math.max(0, Number(url.searchParams.get('wait')) || 0));
      let list = this.events(id, after);
      if (!list.length && wait) {
        await new Promise(resolve => {
          const timer = setTimeout(() => done(), wait * 1000);
          const done = () => { clearTimeout(timer); this.waiters.delete(w); resolve(); };
          const w = sid => { if (sid === null || sid === id) done(); };
          this.waiters.add(w);
          req.on('close', done);
        });
        list = this.events(id, after);
      }
      return this.json(res, 200, {events: list, seq: this.seq});
    }
    if (method !== 'POST') throw httpError(405, 'Not allowed.');
    const body = await this.readBody(req);
    if (action === 'send') {
      let text = typeof body.text === 'string' ? body.text : '';
      const images = [];
      if (body.image) {
        if (typeof this.saveImage !== 'function') throw httpError(400, 'Photos are not available.');
        const img = decodeImage(body.image);
        const saved = await this.saveImage({data: img.data, type: img.mime, name: `phone-photo.${img.type}`});
        const file = typeof saved === 'string' ? saved : saved?.path;
        if (!file) throw httpError(500, 'The photo could not be saved.');
        images.push(file);
        if (!text.trim()) text = 'See the attached photo.';
      }
      if (!text.trim()) throw httpError(400, 'Enter a message.');
      if (text.length > 64000) throw httpError(400, 'Messages can be at most 64,000 characters.');
      const result = await this.hub.send({session: id, text, ...(images.length ? {images} : {})});
      return this.json(res, 200, result || {sent: true});
    }
    if (action === 'stop') return this.json(res, 200, (await this.hub.interrupt(id)) || {interrupting: true});
    if (action === 'approve') {
      const requestId = String(body.requestId || '');
      if (!requestId || requestId.length > 200) throw httpError(400, 'Missing approval id.');
      if (typeof body.allow !== 'boolean') throw httpError(400, 'Say whether to allow or deny.');
      return this.json(res, 200, (await this.hub.decide({session: id, requestId, allow: body.allow, always: body.always === true})) || {decided: true});
    }
    throw httpError(404, 'Not found.');
  }
  stream(req, res, url) {
    const after = Math.max(0, Number(req.headers['last-event-id'] || url.searchParams.get('after')) || 0);
    res.writeHead(200, {'Content-Type': 'text/event-stream; charset=utf-8', 'Cache-Control': 'no-store', 'Connection': 'keep-alive', 'X-Accel-Buffering': 'no'});
    res.write('retry: 3000\n\n');
    res.write(`event: sessions\ndata: ${JSON.stringify(this.sessions())}\n\n`);
    const backlog = [];
    for (const list of this.buffers.values()) for (const e of list) if (e.seq > after) backlog.push(e);
    backlog.sort((a, b) => a.seq - b.seq);
    for (const e of backlog) res.write(`id: ${e.seq}\nevent: event\ndata: ${JSON.stringify(e)}\n\n`);
    this.clients.add(res);
    const drop = () => this.clients.delete(res);
    req.on('close', drop); res.on('close', drop);
  }
}

module.exports = {RemoteControl, decodeImage, ipv4Kind, headerValue, TOPIC};
