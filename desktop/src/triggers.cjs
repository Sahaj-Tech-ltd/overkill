'use strict';
// Webhook triggers: a loopback HTTP server that starts a workflow or sends a
// prompt when something POSTs JSON to a trigger's secret URL:
//
//   POST http://127.0.0.1:<port>/hook/<id>/<token>
//
// The token in the path is the credential (compared in constant time). When a
// trigger also has a secret, the request must carry GitHub's
// X-Hub-Signature-256: sha256=<hex HMAC-SHA256 of the raw body>.
// Responses are 202 as soon as the request is accepted; the work runs after.
// Bodies over 1 MB are refused, each trigger has a rate limit, and nothing a
// response says repeats a token or secret.
//
// The server listens on 127.0.0.1 only. To receive webhooks from the internet
// (GitHub, CI), put a tunnel in front of it (for example cloudflared or
// ngrok) that forwards to this port; anyone with the full URL can fire the
// trigger, so set a secret for public hooks and rotate the token if it leaks.
const {EventEmitter} = require('node:events');
const crypto = require('node:crypto');
const fsp = require('node:fs/promises');
const http = require('node:http');
const path = require('node:path');
const {render} = require('./workflows.cjs');

const MAX_TRIGGERS = 50, MAX_BODY = 1024 * 1024, MAX_PROMPT = 20000, MAX_VALUE = 20000;
const NAME = /^[a-z0-9][a-z0-9-]{0,63}$/;
const ACCOUNT = /^[a-z0-9_][a-z0-9_-]{0,31}$/;
const INPUT_NAME = /^[A-Za-z_][A-Za-z0-9_]{0,39}$/;
const PAYLOAD_PATH = /^[A-Za-z0-9_$-]+(\.[A-Za-z0-9_$-]+)*$/;

function payloadValue(payload, dotted) {
  let value = payload;
  for (const key of String(dotted).replace(/^payload\./, '').split('.')) {
    if (value === null || typeof value !== 'object' || !Object.prototype.hasOwnProperty.call(value, key)) return '';
    value = value[key];
  }
  if (value === null || value === undefined) return '';
  const text = typeof value === 'object' ? JSON.stringify(value) : String(value);
  return text.length > MAX_VALUE ? text.slice(0, MAX_VALUE) : text;
}
// Same-length digests make the comparison constant-time whatever the inputs.
function safeEqual(a, b) {
  const x = crypto.createHash('sha256').update(String(a)).digest(), y = crypto.createHash('sha256').update(String(b)).digest();
  return crypto.timingSafeEqual(x, y) && String(a).length === String(b).length;
}
function newToken() { return crypto.randomBytes(24).toString('base64url'); }

function validTarget(target) {
  if (!target || typeof target !== 'object') throw new Error('Choose what the trigger runs: a workflow or a prompt.');
  if (target.type === 'workflow') {
    for (const key of Object.keys(target)) if (!['type', 'name', 'inputs', 'workspace', 'allowShell'].includes(key)) throw new Error(`"${key}" is not a field of a workflow target.`);
    if (typeof target.name !== 'string' || !NAME.test(target.name)) throw new Error('Name the workflow to run.');
    const inputs = {};
    if (target.inputs !== undefined) {
      if (!target.inputs || typeof target.inputs !== 'object' || Array.isArray(target.inputs)) throw new Error('Inputs map each workflow input to a payload path.');
      const entries = Object.entries(target.inputs);
      if (entries.length > 30) throw new Error('At most 30 mapped inputs.');
      for (const [name, p] of entries) {
        if (!INPUT_NAME.test(name)) throw new Error(`"${name}" is not an input name.`);
        if (typeof p !== 'string' || p.length > 200 || !PAYLOAD_PATH.test(p)) throw new Error(`Input "${name}": give a payload path like pull_request.title.`);
        inputs[name] = p;
      }
    }
    if (target.workspace !== undefined && (typeof target.workspace !== 'string' || !path.isAbsolute(target.workspace))) throw new Error('The workspace must be a full folder path.');
    if (target.allowShell !== undefined && typeof target.allowShell !== 'boolean') throw new Error('allowShell must be true or false.');
    return {type: 'workflow', name: target.name, inputs, ...(target.workspace ? {workspace: target.workspace} : {}), ...(target.allowShell ? {allowShell: true} : {})};
  }
  if (target.type === 'prompt') {
    for (const key of Object.keys(target)) if (!['type', 'account', 'prompt', 'workspace'].includes(key)) throw new Error(`"${key}" is not a field of a prompt target.`);
    if (typeof target.account !== 'string' || !ACCOUNT.test(target.account)) throw new Error('Choose the account that gets the prompt.');
    if (typeof target.prompt !== 'string' || !target.prompt.trim() || target.prompt.length > MAX_PROMPT) throw new Error(`Write the prompt (at most ${MAX_PROMPT.toLocaleString()} characters).`);
    for (const m of target.prompt.matchAll(/\{\{\s*([^{}]*?)\s*\}\}/g)) if (!/^payload(\.[A-Za-z0-9_$-]+)+$/.test(m[1])) throw new Error(`{{${m[1]}}}: prompts can use {{payload.some.path}} only.`);
    if (target.workspace !== undefined && (typeof target.workspace !== 'string' || !path.isAbsolute(target.workspace))) throw new Error('The workspace must be a full folder path.');
    return {type: 'prompt', account: target.account, prompt: target.prompt, ...(target.workspace ? {workspace: target.workspace} : {})};
  }
  throw new Error('A trigger runs a workflow or a prompt.');
}

class Triggers extends EventEmitter {
  constructor({file, port = 0, host = '127.0.0.1', runWorkflow, runPrompt, now = () => Date.now(), rateLimit = {count: 10, windowMs: 60000}, maxBody = MAX_BODY} = {}) {
    super();
    if (host !== '127.0.0.1' && host !== '::1' && host !== 'localhost') throw new Error('Triggers listen on this computer only.');
    this.file = file; this.port = port; this.host = host; this.runWorkflow = runWorkflow; this.runPrompt = runPrompt; this.now = now;
    this.rateLimit = rateLimit; this.maxBody = maxBody;
    this.items = []; this.hits = new Map(); this.server = null; this.actualPort = 0;
  }
  async load() {
    try { const data = JSON.parse(await fsp.readFile(this.file, 'utf8')); this.items = Array.isArray(data) ? data.filter(t => t && typeof t.id === 'string' && typeof t.token === 'string').slice(0, MAX_TRIGGERS) : []; }
    catch { this.items = []; }
    return this.list();
  }
  // Saves run one at a time (a fire's lastResult can land during an edit), each from the latest state.
  save() {
    const run = async () => {
      await fsp.mkdir(path.dirname(this.file), {recursive: true, mode: 0o700});
      const temp = `${this.file}.${process.pid}.${crypto.randomBytes(4).toString('hex')}.tmp`;
      await fsp.writeFile(temp, JSON.stringify(this.items, null, 2), {mode: 0o600});
      await fsp.rename(temp, this.file);
      this.emit('change', this.list());
    };
    this.saving = (this.saving || Promise.resolve()).catch(() => {}).then(run);
    return this.saving;
  }
  url(t) { return this.actualPort ? `http://${this.host === '::1' ? '[::1]' : '127.0.0.1'}:${this.actualPort}/hook/${t.id}/${t.token}` : ''; }
  // For the host's own UI: includes the URL (with its token) but never the secret.
  view(t) { return {id: t.id, name: t.name, target: JSON.parse(JSON.stringify(t.target)), enabled: t.enabled, hasSecret: !!t.secret, url: this.url(t), created: t.created, lastFired: t.lastFired || 0, lastResult: t.lastResult || ''}; }
  list() { return this.items.map(t => this.view(t)); }
  find(id) { const t = this.items.find(i => i.id === id); if (!t) throw new Error('That trigger is gone.'); return t; }
  validName(name) { name = typeof name === 'string' ? name.trim() : ''; if (!name || name.length > 80) throw new Error('Name the trigger (at most 80 characters).'); return name; }
  validSecret(secret) { if (secret === undefined || secret === null || secret === '') return ''; if (typeof secret !== 'string' || secret.length < 8 || secret.length > 256) throw new Error('A secret is 8–256 characters.'); return secret; }
  async add(input = {}) {
    if (this.items.length >= MAX_TRIGGERS) throw new Error(`At most ${MAX_TRIGGERS} triggers.`);
    const t = {id: `t${crypto.randomBytes(5).toString('hex')}`, name: this.validName(input.name), target: validTarget(input.target), enabled: input.enabled !== false, token: newToken(), secret: this.validSecret(input.secret), created: this.now(), lastFired: 0, lastResult: ''};
    this.items.push(t);
    await this.save();
    return this.view(t);
  }
  async update(id, patch = {}) {
    const t = this.find(id);
    const next = {...t};
    if (patch.name !== undefined) next.name = this.validName(patch.name);
    if (patch.target !== undefined) next.target = validTarget(patch.target);
    if (patch.enabled !== undefined) next.enabled = patch.enabled === true;
    if (patch.secret !== undefined) next.secret = this.validSecret(patch.secret);
    Object.assign(t, next);
    await this.save();
    return this.view(t);
  }
  async remove(id) { this.find(id); this.items = this.items.filter(t => t.id !== id); this.hits.delete(id); await this.save(); return {removed: true}; }
  async rotateToken(id) { const t = this.find(id); t.token = newToken(); await this.save(); return this.view(t); }

  async start() {
    if (this.server) return {port: this.actualPort};
    const server = http.createServer((req, res) => { this.handle(req, res).catch(() => { if (!res.headersSent) this.reply(res, 500, {error: 'internal error'}); }); });
    server.requestTimeout = 15000; server.headersTimeout = 10000;
    await new Promise((resolve, reject) => { server.once('error', reject); server.listen(this.port, this.host, () => { server.off('error', reject); resolve(); }); });
    this.server = server; this.actualPort = server.address().port;
    this.emit('change', this.list());
    return {port: this.actualPort};
  }
  async stop() {
    const server = this.server; this.server = null; this.actualPort = 0;
    if (server) await new Promise(resolve => { server.close(() => resolve()); server.closeAllConnections?.(); });
  }
  reply(res, status, body, headers = {}) {
    res.writeHead(status, {'content-type': 'application/json', 'cache-control': 'no-store', 'x-content-type-options': 'nosniff', ...headers});
    res.end(JSON.stringify(body));
  }
  // Answers 413 and drops the connection once the answer is out, without reading the rest.
  tooLarge(req, res) {
    res.on('finish', () => setTimeout(() => req.destroy(), 50).unref?.());
    this.reply(res, 413, {error: 'body too large (1 MB at most)'}, {connection: 'close'});
  }
  limited(id) {
    const now = this.now(), windowMs = this.rateLimit.windowMs;
    const hits = (this.hits.get(id) || []).filter(at => now - at < windowMs);
    if (hits.length >= this.rateLimit.count) { this.hits.set(id, hits); return Math.max(1, Math.ceil((windowMs - (now - hits[0])) / 1000)); }
    hits.push(now); this.hits.set(id, hits);
    return 0;
  }
  async handle(req, res) {
    const m = /^\/hook\/([A-Za-z0-9]{1,40})\/([A-Za-z0-9_-]{1,100})\/?$/.exec(new URL(req.url, 'http://x').pathname);
    if (!m) { req.resume(); return this.reply(res, 404, {error: 'not found'}); }
    if (req.method !== 'POST') { req.resume(); return this.reply(res, 405, {error: 'use POST'}, {allow: 'POST'}); }
    // Unknown id and wrong token look the same; the token is still compared in constant time.
    const t = this.items.find(i => i.id === m[1]);
    if (!safeEqual(m[2], t ? t.token : newToken()) || !t) { req.resume(); return this.reply(res, 404, {error: 'not found'}); }
    const declared = Number(req.headers['content-length']);
    if (Number.isFinite(declared) && declared > this.maxBody) return this.tooLarge(req, res);
    const chunks = []; let size = 0, tooBig = false;
    await new Promise((resolve, reject) => {
      req.on('data', chunk => {
        size += chunk.length;
        if (size > this.maxBody) { tooBig = true; req.pause(); resolve(); return; }
        chunks.push(chunk);
      });
      req.on('end', resolve); req.on('error', reject);
    });
    if (tooBig) return this.tooLarge(req, res);
    const raw = Buffer.concat(chunks);
    if (t.secret) {
      const given = String(req.headers['x-hub-signature-256'] || '');
      const want = `sha256=${crypto.createHmac('sha256', t.secret).update(raw).digest('hex')}`;
      if (!safeEqual(given, want)) return this.reply(res, 401, {error: 'signature does not match'});
    }
    if (!t.enabled) return this.reply(res, 403, {error: 'this trigger is turned off'});
    if (String(req.headers['x-github-event'] || '') === 'ping') return this.reply(res, 200, {pong: true});
    let payload = {};
    if (raw.length) {
      try { payload = JSON.parse(raw.toString('utf8')); } catch { return this.reply(res, 400, {error: 'the body is not JSON'}); }
    }
    const wait = this.limited(t.id);
    if (wait) return this.reply(res, 429, {error: 'too many requests'}, {'retry-after': String(wait)});
    const fireId = `f${crypto.randomBytes(5).toString('hex')}`;
    this.reply(res, 202, {accepted: true, id: fireId});
    setImmediate(() => { this.fire(t, payload, fireId).catch(() => {}); });
  }
  // Maps the payload onto the target and calls the host's callback.
  async fire(t, payload, fireId = `f${crypto.randomBytes(5).toString('hex')}`) {
    const target = t.target, at = this.now();
    const event = {id: fireId, trigger: t.id, name: t.name, type: target.type, at, ok: false, error: '', result: null};
    try {
      let result;
      if (target.type === 'workflow') {
        if (typeof this.runWorkflow !== 'function') throw new Error('Nothing runs workflows.');
        const inputs = {};
        for (const [name, p] of Object.entries(target.inputs || {})) inputs[name] = payloadValue(payload, p);
        result = await this.runWorkflow({name: target.name, inputs, workspace: target.workspace || '', allowShell: target.allowShell === true, trigger: {id: t.id, name: t.name, fire: fireId}});
      } else {
        if (typeof this.runPrompt !== 'function') throw new Error('Nothing sends prompts.');
        const prompt = render(target.prompt, {payload: payload && typeof payload === 'object' ? payload : {}});
        result = await this.runPrompt({account: target.account, prompt: prompt.slice(0, 64000), workspace: target.workspace || '', trigger: {id: t.id, name: t.name, fire: fireId}});
      }
      event.ok = true; event.result = result && typeof result === 'object' ? {id: result.id || '', status: result.status || ''} : null;
      t.lastResult = `ok${result?.id ? `: ${result.id}` : ''}`;
    } catch (error) {
      event.error = String(error?.message || error).slice(0, 500);
      t.lastResult = `error: ${event.error.slice(0, 300)}`;
    }
    t.lastFired = at;
    this.emit('fire', event);
    if (this.items.includes(t)) await this.save().catch(() => {});
    return event;
  }
}

module.exports = {Triggers, payloadValue, validTarget, safeEqual};
