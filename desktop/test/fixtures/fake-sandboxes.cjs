'use strict';
// Fake Daytona and E2B HTTP APIs for remote-run tests. Commands sent to a
// sandbox run with bash in a remote-home.cjs temp home.
const http = require('node:http');

const unshq = s => { if (!/^'.*'$/s.test(s)) throw new Error(`not single-quoted: ${s.slice(0, 40)}`); return s.slice(1, -1).split(`'\\''`).join(`'`); };
function listen(handler) {
  return new Promise(resolve => {
    const requests = [];
    const server = http.createServer((req, res) => {
      const chunks = [];
      req.on('data', d => chunks.push(d));
      req.on('end', async () => {
        const raw = Buffer.concat(chunks);
        const entry = {method: req.method, path: req.url, headers: req.headers, raw};
        try { entry.body = raw.length && /json/.test(req.headers['content-type'] || '') && !/connect/.test(req.headers['content-type']) ? JSON.parse(raw) : undefined; } catch {}
        requests.push(entry);
        const send = (status, body, type = 'application/json') => { res.writeHead(status, {'Content-Type': type}); res.end(body === undefined ? '' : Buffer.isBuffer(body) ? body : JSON.stringify(body)); };
        try { await handler(entry, send); } catch (error) { send(500, {message: error.message}); }
      });
    });
    server.listen(0, '127.0.0.1', () => resolve({server, requests, url: `http://127.0.0.1:${server.address().port}`, close: () => new Promise(r => { server.closeAllConnections?.(); server.close(() => r()); })}));
  });
}

async function startDaytona(remote, {key}) {
  const sandboxes = new Map();
  let base = '';
  const api = await listen(async (req, send) => {
    if (req.headers.authorization !== `Bearer ${key}`) return send(401, {message: 'bad key'});
    const url = new URL(req.path, base);
    let m;
    if (req.method === 'POST' && url.pathname === '/api/sandbox') {
      const sb = {id: `dt-sb-${sandboxes.size + 1}`, state: 'creating', gets: 0, toolboxProxyUrl: `${base}/toolbox`};
      sandboxes.set(sb.id, sb);
      return send(200, {id: sb.id, state: sb.state, toolboxProxyUrl: sb.toolboxProxyUrl});
    }
    if ((m = /^\/api\/sandbox\/([^/]+)(?:\/(stop|start))?$/.exec(url.pathname))) {
      const sb = sandboxes.get(decodeURIComponent(m[1]));
      if (!sb || sb.deleted) return send(404, {message: 'no sandbox'});
      if (req.method === 'DELETE') { sb.deleted = true; return send(200, {}); }
      if (req.method === 'POST' && m[2] === 'stop') { sb.state = 'stopped'; return send(200, {}); }
      if (req.method === 'POST' && m[2] === 'start') { sb.state = 'starting'; return send(200, {}); }
      if (req.method === 'GET') { if (sb.state === 'creating' || sb.state === 'starting') sb.state = sb.gets++ ? 'started' : sb.state; return send(200, {id: sb.id, state: sb.state, toolboxProxyUrl: sb.toolboxProxyUrl}); }
    }
    if (req.method === 'POST' && (m = /^\/toolbox\/([^/]+)\/process\/execute$/.exec(url.pathname))) {
      const sb = sandboxes.get(decodeURIComponent(m[1]));
      if (!sb || sb.deleted || sb.state !== 'started') return send(400, {message: `sandbox is ${sb?.state || 'missing'}`});
      const command = String(req.body?.command || '');
      if (!command.startsWith('bash -lc ')) return send(400, {message: 'expected bash -lc'});
      const r = await remote.runScript(unshq(command.slice('bash -lc '.length)));
      return send(200, {exitCode: r.code, result: Buffer.concat([r.stdout, Buffer.from(r.stderr)]).toString('utf8')});
    }
    send(404, {message: `no route ${req.method} ${url.pathname}`});
  });
  base = api.url;
  return {...api, sandboxes};
}

function frame(obj, flags = 0) { const json = Buffer.from(JSON.stringify(obj)); const b = Buffer.alloc(5 + json.length); b.writeUInt8(flags, 0); b.writeUInt32BE(json.length, 1); json.copy(b, 5); return b; }
async function startE2B(remote, {key}) {
  const sandboxes = new Map();
  let base = '';
  const info = sb => ({templateID: sb.template, sandboxID: sb.id, clientID: 'fake', envdVersion: '0.2.0', envdAccessToken: sb.token, domain: null});
  const api = await listen(async (req, send) => {
    const url = new URL(req.path, base);
    let m;
    if (url.pathname === '/process.Process/Start') {
      const sb = sandboxes.get(req.headers['e2b-sandbox-id']);
      if (!sb || sb.deleted) return send(502, {message: 'sandbox not found'});
      if (req.headers['x-access-token'] !== sb.token) return send(401, {message: 'bad envd token'});
      if (sb.paused) return send(502, {message: 'sandbox is paused'});
      if (req.headers['content-type'] !== 'application/connect+json') return send(415, {message: 'want connect+json'});
      const len = req.raw.readUInt32BE(1), msg = JSON.parse(req.raw.slice(5, 5 + len).toString('utf8'));
      if (msg.process.cmd !== '/bin/bash' || msg.process.args[0] !== '-l' || msg.process.args[1] !== '-c') return send(400, {message: 'unexpected process'});
      const r = await remote.runScript(msg.process.args[2]);
      const frames = [frame({event: {start: {pid: 4242}}})];
      for (let i = 0; i < r.stdout.length; i += 65536) frames.push(frame({event: {data: {stdout: r.stdout.slice(i, i + 65536).toString('base64')}}}));
      if (r.stderr) frames.push(frame({event: {data: {stderr: Buffer.from(r.stderr).toString('base64')}}}));
      frames.push(frame({event: {end: {...(r.code ? {exitCode: r.code} : {}), exited: true, status: `exit status ${r.code}`}}}), frame({}, 2));
      return send(200, Buffer.concat(frames), 'application/connect+json');
    }
    if (req.headers['x-api-key'] !== key) return send(401, {message: 'bad key'});
    if (req.method === 'POST' && url.pathname === '/v2/sandboxes') {
      const sb = {id: `e2b-sb-${sandboxes.size + 1}`, template: req.body.templateID, token: `envd-token-${sandboxes.size + 1}`, paused: false};
      sandboxes.set(sb.id, sb);
      return send(201, info(sb));
    }
    if ((m = /^\/sandboxes\/([^/]+)(?:\/(timeout|pause|connect))?$/.exec(url.pathname))) {
      const sb = sandboxes.get(decodeURIComponent(m[1]));
      if (!sb || sb.deleted) return send(404, {message: 'no sandbox'});
      if (req.method === 'DELETE') { sb.deleted = true; return send(204); }
      if (req.method === 'GET' && !m[2]) return send(200, {...info(sb), state: sb.paused ? 'paused' : 'running'});
      if (req.method === 'POST' && m[2] === 'timeout') return send(204);
      if (req.method === 'POST' && m[2] === 'pause') { sb.paused = true; return send(204); }
      if (req.method === 'POST' && m[2] === 'connect') { const was = sb.paused; sb.paused = false; return send(was ? 201 : 200, info(sb)); }
    }
    send(404, {message: `no route ${req.method} ${url.pathname}`});
  });
  base = api.url;
  return {...api, sandboxes};
}

module.exports = {startDaytona, startE2B, unshq};
