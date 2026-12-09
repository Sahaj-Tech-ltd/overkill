'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const {EventEmitter} = require('node:events');
const {RemoteControl, decodeImage, ipv4Kind, headerValue} = require('../src/remote.cjs');

const PNG = Buffer.concat([Buffer.from('89504e470d0a1a0a0000000d49484452', 'hex'), Buffer.alloc(16)]);
const JPG = Buffer.concat([Buffer.from('ffd8ffe000104a464946', 'hex'), Buffer.alloc(16)]);

class FakeHub extends EventEmitter {
  constructor() {
    super();
    this.calls = [];
    this.list = [{id: 's1', account: 'claude-main', provider: 'claude', role: 'main', status: 'idle', workspace: 'C:\\code\\project-a'}];
  }
  listSessions() { return this.list.slice(); }
  session(id) { const s = this.list.find(x => x.id === id); if (!s) throw new Error('That session is not running.'); return s; }
  async send(input) { this.calls.push(['send', input]); return {sent: true}; }
  interrupt(id) { this.calls.push(['interrupt', id]); return {interrupting: true}; }
  decide(input) { this.calls.push(['decide', input]); return {decided: true}; }
  ev(event) { this.emit('event', {type: 'session_event', event: {session: 's1', ...event}}); }
}

function tmpdir() { return fs.mkdtempSync(path.join(os.tmpdir(), 'ok-remote-')); }

async function setup(options = {}) {
  const hub = new FakeHub();
  const pushes = [];
  const fetchImpl = async (url, init) => { pushes.push({url, init}); return {ok: true, status: 200}; };
  const saved = [];
  const saveImage = async input => { saved.push(input); return {path: `C:\\att\\photo-${saved.length}.jpg`}; };
  const dir = tmpdir();
  const rc = new RemoteControl({hub, dir, saveImage, fetchImpl, ...options});
  const state = await rc.start({port: 0, host: '127.0.0.1'});
  const base = `http://127.0.0.1:${state.port}`;
  return {hub, rc, base, pushes, saved, dir, close: async () => { await rc.dispose(); await rc.writing; fs.rmSync(dir, {recursive: true, force: true}); }};
}

function request(base, p, {method = 'GET', body, headers = {}} = {}) {
  return new Promise((resolve, reject) => {
    const data = body === undefined ? null : Buffer.from(typeof body === 'string' ? body : JSON.stringify(body));
    const req = http.request(`${base}${p}`, {method, headers: {...(data ? {'Content-Type': 'application/json', 'Content-Length': data.length} : {}), ...headers}}, res => {
      const chunks = [];
      res.on('data', c => chunks.push(c));
      res.on('end', () => {
        const text = Buffer.concat(chunks).toString('utf8');
        let json = null; try { json = JSON.parse(text); } catch {}
        resolve({status: res.statusCode, headers: res.headers, text, json});
      });
    });
    req.on('error', reject);
    if (data) req.write(data);
    req.end();
  });
}
async function pair(base, token) {
  const res = await request(base, '/api/pair', {method: 'POST', body: {token}});
  assert.equal(res.status, 200);
  const cookie = res.headers['set-cookie'][0];
  return {res, cookie: cookie.split(';')[0]};
}

test('pairing exchanges the token for an HttpOnly SameSite=Strict cookie', async () => {
  const t = await setup();
  try {
    const urls = t.rc.pairingUrls();
    assert.equal(urls.length, 1);
    assert.match(urls[0].url, new RegExp(`^http://127\\.0\\.0\\.1:${t.rc.port}/#t=${t.rc.token}$`));
    const links = t.rc.pairingLinks();
    assert.equal(links[0].url, urls[0].url);
    assert.ok(Array.isArray(links[0].qr) && links[0].qr.length >= 21 && links[0].qr.every(r => /^[01]+$/.test(r)), 'each link carries a QR code');
    const {res, cookie} = await pair(t.base, t.rc.token);
    const raw = res.headers['set-cookie'][0];
    assert.match(raw, /HttpOnly/); assert.match(raw, /SameSite=Strict/); assert.match(raw, /Path=\//);
    assert.ok(!raw.includes(t.rc.token), 'cookie is a device secret, not the pairing token');
    assert.equal(res.headers['access-control-allow-origin'], undefined);
    const list = await request(t.base, '/api/sessions', {headers: {cookie}});
    assert.equal(list.status, 200);
    const state = t.rc.state();
    assert.equal(state.running, true); assert.equal(state.tokenPresent, true); assert.equal(state.pairedDevices.length, 1);
    assert.ok(!JSON.stringify(state).includes(t.rc.token), 'state() does not leak the token');
    const saved = JSON.parse(fs.readFileSync(path.join(t.dir, 'remote.json'), 'utf8'));
    assert.ok(!JSON.stringify(saved.devices).includes(cookie.split('=')[1]), 'device secrets are stored hashed');
  } finally { await t.close(); }
});

test('API requires auth, accepts bearer token, refuses cross-origin POST, rate limits failures', async () => {
  const t = await setup();
  try {
    assert.equal((await request(t.base, '/api/sessions')).status, 401);
    assert.equal((await request(t.base, '/api/sessions', {headers: {authorization: `Bearer ${t.rc.token}`}})).status, 200);
    const cross = await request(t.base, '/api/sessions/s1/stop', {method: 'POST', body: {}, headers: {authorization: `Bearer ${t.rc.token}`, origin: 'http://evil.example'}});
    assert.equal(cross.status, 403);
    const wrongPair = await request(t.base, '/api/pair', {method: 'POST', body: {token: 'nope'}});
    assert.equal(wrongPair.status, 401);
    for (let i = 0; i < 8; i++) await request(t.base, '/api/sessions', {headers: {cookie: 'ok_remote=bogus'}});
    const limited = await request(t.base, '/api/sessions', {headers: {authorization: `Bearer ${t.rc.token}`}});
    assert.equal(limited.status, 429, 'even valid credentials wait out the lockout');
    assert.equal(limited.headers['retry-after'], '60');
  } finally { await t.close(); }
});

test('rate limit window expires', async () => {
  let now = 1_000_000;
  const t = await setup({now: () => now});
  try {
    for (let i = 0; i < 10; i++) await request(t.base, '/api/sessions');
    assert.equal((await request(t.base, '/api/sessions')).status, 429);
    now += 61_000;
    assert.equal((await request(t.base, '/api/sessions', {headers: {authorization: `Bearer ${t.rc.token}`}})).status, 200);
  } finally { await t.close(); }
});

test('sessions list shows status, workspace basename, last answer and pending approvals', async () => {
  const t = await setup();
  try {
    t.hub.ev({kind: 'approval', requestId: 'r1', title: 'Allow Bash?', detail: 'npm test'});
    t.hub.ev({kind: 'turn_end', ok: true, text: 'All tests pass.'});
    const res = await request(t.base, '/api/sessions', {headers: {authorization: `Bearer ${t.rc.token}`}});
    const [s] = res.json.sessions;
    assert.deepEqual({id: s.id, account: s.account, provider: s.provider, role: s.role, status: s.status, workspace: s.workspace, lastAnswer: s.lastAnswer, pendingApprovals: s.pendingApprovals},
      {id: 's1', account: 'claude-main', provider: 'claude', role: 'main', status: 'idle', workspace: 'project-a', lastAnswer: 'All tests pass.', pendingApprovals: 1});
    t.hub.ev({kind: 'approval_resolved', requestId: 'r1', decision: 'allowed'});
    assert.equal(t.rc.sessions()[0].pendingApprovals, 0);
  } finally { await t.close(); }
});

test('events are buffered per session with seq numbers, ?after filters, ring keeps the last 300', async () => {
  const t = await setup();
  const auth = {authorization: `Bearer ${t.rc.token}`};
  try {
    t.hub.ev({kind: 'message', role: 'user', text: 'hi'});
    t.hub.ev({kind: 'text_delta', text: 'Hel'});
    t.hub.ev({kind: 'text_final', text: 'Hello'});
    let res = await request(t.base, '/api/sessions/s1/events?after=0', {headers: auth});
    assert.equal(res.status, 200);
    assert.deepEqual(res.json.events.map(e => e.kind), ['message', 'text_final'], 'deltas are live-only');
    const first = res.json.events[0].seq;
    res = await request(t.base, `/api/sessions/s1/events?after=${first}`, {headers: auth});
    assert.deepEqual(res.json.events.map(e => e.text), ['Hello']);
    for (let i = 0; i < 320; i++) t.hub.ev({kind: 'info', text: `n${i}`});
    res = await request(t.base, '/api/sessions/s1/events', {headers: auth});
    assert.equal(res.json.events.length, 300);
    assert.equal(res.json.events.at(-1).text, 'n319');
    assert.equal((await request(t.base, '/api/sessions/nope/events', {headers: auth})).status, 404);
  } finally { await t.close(); }
});

test('long-poll returns when a new event arrives', async () => {
  const t = await setup();
  try {
    const pending = request(t.base, '/api/sessions/s1/events?after=0&wait=5', {headers: {authorization: `Bearer ${t.rc.token}`}});
    setTimeout(() => t.hub.ev({kind: 'info', text: 'later'}), 100);
    const res = await pending;
    assert.deepEqual(res.json.events.map(e => e.text), ['later']);
  } finally { await t.close(); }
});

test('send passes text, and a photo data URL is decoded and saved', async () => {
  const t = await setup();
  try {
    const {cookie} = await pair(t.base, t.rc.token);
    let res = await request(t.base, '/api/sessions/s1/send', {method: 'POST', body: {text: 'run the tests'}, headers: {cookie}});
    assert.equal(res.status, 200);
    assert.deepEqual(t.hub.calls.at(-1), ['send', {session: 's1', text: 'run the tests'}]);
    res = await request(t.base, '/api/sessions/s1/send', {method: 'POST', body: {text: 'what is this?', image: `data:image/jpeg;base64,${JPG.toString('base64')}`}, headers: {cookie}});
    assert.equal(res.status, 200);
    assert.equal(t.saved.length, 1);
    assert.ok(Buffer.isBuffer(t.saved[0].data) && t.saved[0].data.equals(JPG));
    assert.equal(t.saved[0].type, 'image/jpeg');
    assert.deepEqual(t.hub.calls.at(-1), ['send', {session: 's1', text: 'what is this?', images: ['C:\\att\\photo-1.jpg']}]);
    res = await request(t.base, '/api/sessions/s1/send', {method: 'POST', body: {image: `data:image/png;base64,${PNG.toString('base64')}`}, headers: {cookie}});
    assert.equal(res.status, 200);
    assert.equal(t.hub.calls.at(-1)[1].text, 'See the attached photo.');
    res = await request(t.base, '/api/sessions/s1/send', {method: 'POST', body: {text: 'x', image: `data:image/svg+xml;base64,${Buffer.from('<svg/>').toString('base64')}`}, headers: {cookie}});
    assert.equal(res.status, 400);
    res = await request(t.base, '/api/sessions/s1/send', {method: 'POST', body: {text: 'x', image: `data:image/png;base64,${Buffer.from('not a png at all').toString('base64')}`}, headers: {cookie}});
    assert.equal(res.status, 400, 'bytes are checked, not just the declared type');
    res = await request(t.base, '/api/sessions/s1/send', {method: 'POST', body: {text: '  '}, headers: {cookie}});
    assert.equal(res.status, 400);
    res = await request(t.base, '/api/sessions/s1/stop', {method: 'POST', body: {}, headers: {cookie}});
    assert.equal(res.status, 200);
    assert.deepEqual(t.hub.calls.at(-1), ['interrupt', 's1']);
  } finally { await t.close(); }
});

test('oversized bodies and photos are refused', async () => {
  const t = await setup();
  try {
    const big = Buffer.concat([JPG, Buffer.alloc(8 * 1024 * 1024)]);
    assert.throws(() => decodeImage(`data:image/jpeg;base64,${big.toString('base64')}`), e => e.status === 413);
    const res = await request(t.base, '/api/sessions/s1/send', {method: 'POST', body: 'x'.repeat(13 * 1024 * 1024), headers: {authorization: `Bearer ${t.rc.token}`}});
    assert.equal(res.status, 413);
  } finally { await t.close(); }
});

test('approve calls hub.decide', async () => {
  const t = await setup();
  try {
    const auth = {authorization: `Bearer ${t.rc.token}`};
    let res = await request(t.base, '/api/sessions/s1/approve', {method: 'POST', body: {requestId: 'r9', allow: false}, headers: auth});
    assert.equal(res.status, 200);
    assert.deepEqual(t.hub.calls.at(-1), ['decide', {session: 's1', requestId: 'r9', allow: false, always: false}]);
    res = await request(t.base, '/api/sessions/s1/approve', {method: 'POST', body: {requestId: 'r9', allow: 'yes'}, headers: auth});
    assert.equal(res.status, 400);
  } finally { await t.close(); }
});

test('SSE stream replays the backlog and delivers live events', async () => {
  const t = await setup();
  try {
    t.hub.ev({kind: 'message', role: 'user', text: 'before'});
    const got = await new Promise((resolve, reject) => {
      const req = http.get(`${t.base}/api/stream?after=0`, {headers: {authorization: `Bearer ${t.rc.token}`}}, res => {
        assert.equal(res.statusCode, 200);
        assert.match(res.headers['content-type'], /text\/event-stream/);
        let buf = '';
        res.on('data', chunk => {
          buf += chunk;
          if (buf.includes('event: event') && !buf.includes('"live"')) setImmediate(() => { t.hub.ev({kind: 'info', text: 'live'}); t.hub.ev({kind: 'text_delta', text: 'tok'}); });
          if (buf.includes('"live"') && buf.includes('event: delta')) { clearTimeout(timer); req.destroy(); resolve(buf); }
        });
      });
      req.on('error', e => { if (e.code !== 'ECONNRESET') reject(e); });
      const timer = setTimeout(() => reject(new Error('timeout')), 3000);
    });
    assert.match(got, /event: sessions/);
    assert.match(got, /"before"/);
    assert.match(got, /id: \d+\nevent: event\ndata: .*"live"/);
    assert.match(got, /event: delta\ndata: .*"tok"/);
  } finally { await t.close(); }
});

test('turn end and approval send ntfy pushes and notify events', async () => {
  const t = await setup();
  try {
    const notes = [];
    t.rc.on('notify', n => notes.push(n));
    t.hub.ev({kind: 'turn_end', ok: true, text: 'quiet'});
    assert.equal(t.pushes.length, 0, 'no push until a topic is set');
    assert.equal(notes.length, 1);
    await t.rc.setPush({ntfyTopic: 'overkill_test-123'});
    t.hub.ev({kind: 'turn_end', ok: true, text: 'x'.repeat(500)});
    t.hub.ev({kind: 'turn_end', ok: false, error: 'limit reached'});
    t.hub.ev({kind: 'approval', requestId: 'r2', title: 'Allow Bash?', detail: 'rm -rf build'});
    await new Promise(r => setImmediate(r));
    assert.equal(t.pushes.length, 3);
    const [done, failed, approval] = t.pushes;
    assert.equal(done.url, 'https://ntfy.sh/overkill_test-123');
    assert.equal(done.init.method, 'POST');
    assert.equal(done.init.headers.Title, 'claude-main');
    assert.equal(done.init.headers.Click, `http://127.0.0.1:${t.rc.port}/`);
    assert.ok(!JSON.stringify(t.pushes).includes(t.rc.token), 'push never carries the token');
    assert.equal(done.init.body.length, 200);
    assert.match(failed.init.body, /^Failed: limit reached/);
    assert.match(approval.init.headers.Title, /needs approval/);
    assert.match(approval.init.body, /Allow Bash\?/);
    assert.deepEqual(notes.map(n => n.kind), ['done', 'done', 'failed', 'approval']);
    await t.rc.setPush({enabled: false});
    t.hub.ev({kind: 'turn_end', ok: true, text: 'off'});
    await t.rc.testPush();
    assert.equal(t.pushes.length, 4, 'disabled push skips turns, testPush still sends');
    const saved = JSON.parse(fs.readFileSync(path.join(t.dir, 'remote.json'), 'utf8'));
    assert.deepEqual(saved.push, {enabled: false, ntfyTopic: 'overkill_test-123', ntfyServer: 'https://ntfy.sh'});
    assert.equal(headerValue('Café'), `=?UTF-8?B?${Buffer.from('Café').toString('base64')}?=`);
  } finally { await t.close(); }
});

test('topic and server validation', async () => {
  const t = await setup();
  try {
    for (const bad of ['short', 'has space here', 'a/b/c/d/e', 'x'.repeat(65), '../../etc']) await assert.rejects(t.rc.setPush({ntfyTopic: bad}), /topic/);
    await assert.rejects(t.rc.setPush({ntfyServer: 'ftp://example.com'}), /http/);
    await assert.rejects(t.rc.setPush({ntfyServer: 'https://u:p@example.com'}), /credentials/);
    assert.equal((await t.rc.setPush({ntfyTopic: 'Good_topic-1', ntfyServer: 'https://push.example.com/'})).ntfyServer, 'https://push.example.com');
    await assert.rejects(t.rc.testPush().then(() => t.rc.setPush({ntfyTopic: ''})).then(() => t.rc.testPush()), /topic first/);
  } finally { await t.close(); }
});

test('rotateToken revokes the old token and every paired cookie', async () => {
  const t = await setup();
  try {
    const old = t.rc.token;
    const {cookie} = await pair(t.base, old);
    assert.equal((await request(t.base, '/api/sessions', {headers: {cookie}})).status, 200);
    t.rc.rotateToken();
    assert.notEqual(t.rc.token, old);
    assert.equal((await request(t.base, '/api/sessions', {headers: {cookie}})).status, 401);
    assert.equal((await request(t.base, '/api/pair', {method: 'POST', body: {token: old}})).status, 401);
    assert.equal(t.rc.state().pairedDevices.length, 0);
    await pair(t.base, t.rc.token);
  } finally { await t.close(); }
});

test('token and devices persist across restarts', async () => {
  const t = await setup();
  const {cookie} = await pair(t.base, t.rc.token);
  await t.rc.persist();
  await t.rc.dispose();
  const rc2 = new RemoteControl({hub: new FakeHub(), dir: t.dir});
  const s = await rc2.start({port: 0, host: '127.0.0.1'});
  try {
    assert.equal((await request(`http://127.0.0.1:${s.port}`, '/api/sessions', {headers: {cookie}})).status, 200);
  } finally { await rc2.dispose(); await t.close(); }
});

test('page is served with a strict CSP and no inline script; unknown paths 404', async () => {
  const t = await setup();
  try {
    const res = await request(t.base, '/');
    assert.equal(res.status, 200);
    const csp = res.headers['content-security-policy'];
    assert.match(csp, /default-src 'self'/); assert.match(csp, /script-src 'self'/);
    assert.ok(!csp.includes('unsafe-inline'));
    assert.equal(res.headers['x-content-type-options'], 'nosniff');
    assert.equal(res.headers['referrer-policy'], 'no-referrer');
    assert.ok(!/<script(?![^>]*\bsrc=)[^>]*>/i.test(res.text), 'no inline scripts');
    assert.ok(!/\son[a-z]+=/i.test(res.text), 'no inline handlers');
    assert.match(res.text, /capture="environment"/);
    assert.equal((await request(t.base, '/app.js')).headers['content-type'], 'text/javascript; charset=utf-8');
    assert.equal((await request(t.base, '/style.css')).status, 200);
    assert.equal((await request(t.base, '/../remote.cjs')).status, 404);
    assert.equal((await request(t.base, '/%2e%2e/remote.cjs')).status, 404);
  } finally { await t.close(); }
});

test('address classification', () => {
  assert.equal(ipv4Kind('100.101.1.2'), 'tailscale');
  assert.equal(ipv4Kind('192.168.1.20'), 'lan');
  assert.equal(ipv4Kind('172.20.0.1'), 'lan');
  assert.equal(ipv4Kind('169.254.1.1'), null);
});
