'use strict';
// A small MCP client for `overkill tools-mcp`: the desktop's own panels
// (memory, standing orders, playbooks, journal, tasks…) call the same Overkill
// tools the agents get, one long-lived process per workspace.

const {spawn, execFile} = require('node:child_process');
const fs = require('node:fs');

// Extra environment for Overkill's own processes only (e.g. DATABASE_URL for
// the local database). Agent CLIs and their shells never get it.
const overkillEnv = {};

class ToolsClient {
  constructor({executable, workspace, session = 'desktop', env = {}, spawnImpl = spawn, timeoutMs = 60000}) {
    this.executable = executable; this.workspace = workspace; this.session = session; this.env = env; this.spawnImpl = spawnImpl; this.timeoutMs = timeoutMs;
    this.child = null; this.nextId = 0; this.pending = new Map(); this.buffer = ''; this.ready = null; this.toolList = null; this.stderr = '';
  }
  start() {
    if (this.ready) return this.ready;
    if (!this.executable || !fs.existsSync(this.executable)) return Promise.reject(new Error('The Overkill backend binary is missing from this build.'));
    const child = this.spawnImpl(this.executable, ['tools-mcp', '--workspace', this.workspace, '--session', this.session], {cwd: this.workspace, windowsHide: true, env: {...process.env, OVERKILL_NO_UPDATE_CHECK: '1', ...overkillEnv, ...this.env}});
    this.child = child;
    child.stdout.setEncoding?.('utf8');
    child.stdout.on('data', chunk => this.onData(String(chunk)));
    child.stderr?.on('data', chunk => { this.stderr = (this.stderr + chunk).slice(-4000); });
    const fail = error => {
      for (const {reject, timer} of this.pending.values()) { clearTimeout(timer); reject(error); }
      this.pending.clear();
      if (this.child === child) { this.child = null; this.ready = null; this.toolList = null; }
    };
    child.on('error', error => fail(new Error(`Could not start Overkill tools: ${error.message}`)));
    child.on('close', () => fail(new Error(`Overkill tools stopped.${this.stderr ? ` ${this.lastError()}` : ''}`)));
    this.ready = this.request('initialize', {protocolVersion: '2025-06-18', capabilities: {}, clientInfo: {name: 'overkill-desktop', version: '1'}})
      .then(() => { this.notify('notifications/initialized'); });
    return this.ready;
  }
  lastError() { return this.stderr.trim().split('\n').filter(l => !/WRN|warning/i.test(l)).pop() || ''; }
  onData(chunk) {
    this.buffer += chunk;
    let index;
    while ((index = this.buffer.indexOf('\n')) >= 0) {
      const line = this.buffer.slice(0, index).trim(); this.buffer = this.buffer.slice(index + 1);
      if (!line) continue;
      let msg; try { msg = JSON.parse(line); } catch { continue; }
      const waiter = this.pending.get(msg.id);
      if (!waiter) continue;
      this.pending.delete(msg.id); clearTimeout(waiter.timer);
      if (msg.error) waiter.reject(new Error(msg.error.message || 'Tool call failed.')); else waiter.resolve(msg.result);
    }
  }
  request(method, params) {
    if (!this.child) return Promise.reject(new Error('Overkill tools are not running.'));
    const id = ++this.nextId;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => { this.pending.delete(id); reject(new Error(`${method} timed out.`)); }, this.timeoutMs);
      this.pending.set(id, {resolve, reject, timer});
      this.child.stdin.write(JSON.stringify({jsonrpc: '2.0', id, method, params}) + '\n');
    });
  }
  notify(method, params) { this.child?.stdin.write(JSON.stringify({jsonrpc: '2.0', method, ...(params ? {params} : {})}) + '\n'); }
  async tools() {
    await this.start();
    if (!this.toolList) this.toolList = (await this.request('tools/list', {})).tools || [];
    return this.toolList;
  }
  // Returns parsed JSON when the tool answers with JSON, else the text.
  async call(name, args = {}) {
    await this.start();
    const result = await this.request('tools/call', {name, arguments: args});
    const text = (result?.content || []).map(c => c.text || '').join('\n');
    if (result?.isError) throw new Error(text || `${name} failed.`);
    try { return JSON.parse(text); } catch { return text; }
  }
  close() { const child = this.child; this.child = null; this.ready = null; if (child) { try { child.stdin.end(); } catch {} setTimeout(() => { try { child.kill(); } catch {} }, 2000).unref?.(); } }
}

// One client per workspace; the desktop's panels share it.
class ToolsPool {
  constructor(options) { this.options = options; this.clients = new Map(); }
  get(workspace) {
    if (typeof workspace !== 'string' || !workspace) throw new Error('Choose a workspace first.');
    let client = this.clients.get(workspace);
    if (!client) { client = new ToolsClient({...this.options, workspace}); this.clients.set(workspace, client); }
    return client;
  }
  closeAll() { for (const c of this.clients.values()) c.close(); this.clients.clear(); }
}

// Runs one `overkill` CLI command. Output is plain text unless the caller parses it.
function runOverkill(executable, args, {cwd, timeoutMs = 120000, env = {}, execFileImpl = execFile} = {}) {
  return new Promise((resolve, reject) => {
    if (!executable || !fs.existsSync(executable)) { reject(new Error('The Overkill backend binary is missing from this build.')); return; }
    execFileImpl(executable, args, {cwd, windowsHide: true, timeout: timeoutMs, maxBuffer: 16 << 20, env: {...process.env, OVERKILL_NO_UPDATE_CHECK: '1', NO_COLOR: '1', ...overkillEnv, ...env}}, (error, stdout, stderr) => {
      const clean = text => String(text || '').replace(/\x1b\[[0-9;]*m/g, '');
      if (error && !stdout) { reject(new Error(clean(stderr || error.message).trim().split('\n').filter(l => !/\bWRN\b/.test(l)).pop() || 'The command failed.')); return; }
      resolve({ok: !error, stdout: clean(stdout), stderr: clean(stderr)});
    });
  });
}

// The last JSON value printed (logs may come first).
function lastJSON(text) {
  const trimmed = String(text).trim();
  try { return JSON.parse(trimmed); } catch {}
  for (const open of ['[', '{']) {
    const i = trimmed.indexOf(open);
    if (i >= 0) { try { return JSON.parse(trimmed.slice(i)); } catch {} }
  }
  throw new Error('The backend did not return JSON.');
}

module.exports = {overkillEnv, ToolsClient, ToolsPool, runOverkill, lastJSON};
