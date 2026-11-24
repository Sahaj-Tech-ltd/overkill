'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const {EventEmitter} = require('node:events');
const {Gateways, toToml} = require('../src/gateways.cjs');

class FakeHub extends EventEmitter {
  constructor() { super(); this.sessions = new Map(); this.sent = []; this.interrupted = []; this.n = 0; }
  async startSession({name, workspace}) { const id = `s${++this.n}`; this.sessions.set(id, {status: 'idle', name, workspace}); return {id}; }
  session(id) { const s = this.sessions.get(id); if (!s) throw new Error('gone'); return s; }
  interrupt(id) { this.interrupted.push(id); return {interrupting: true}; }
  async compact() { return {}; }
  async send({session, text}) {
    this.sent.push({session, text});
    setImmediate(() => {
      const ev = e => this.emit('event', {type: 'session_event', event: {session, ...e}});
      if (text === 'boom') { ev({kind: 'turn_end', ok: false, error: 'limit reached'}); return; }
      ev({kind: 'text_delta', text: 'Hi '});
      ev({kind: 'tool', status: 'running', name: 'Read'});
      ev({kind: 'text_delta', text: 'there'});
      ev({kind: 'turn_end', ok: true, text: 'Hi there'});
    });
    return {};
  }
}

const fakeEncryption = {isEncryptionAvailable: () => true, encryptString: s => Buffer.from(`x${s}`), decryptString: b => b.toString().slice(1)};

function setup(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-gw-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const hub = new FakeHub();
  const spawned = [];
  const spawnImpl = (cmd, args, opts) => {
    const child = new EventEmitter(); child.stdout = new EventEmitter(); child.stderr = new EventEmitter(); child.pid = 0;
    child.kill = () => setImmediate(() => child.emit('close', 0));
    spawned.push({cmd, args, opts, child});
    return child;
  };
  const gw = new Gateways({dir, hub, executable: process.execPath, encryption: fakeEncryption, spawnImpl});
  t.after(() => gw.close());
  return {dir, hub, gw, spawned};
}

function post(url, token, route, body) {
  return new Promise((resolve, reject) => {
    const req = http.request(url + route, {method: 'POST', headers: {authorization: `Bearer ${token}`, 'content-type': 'application/json'}}, res => {
      let data = ''; res.on('data', d => { data += d; }); res.on('end', () => resolve({status: res.statusCode, data}));
    });
    req.on('error', reject); req.end(JSON.stringify(body));
  });
}

test('saves channels with secrets sealed, never returns them, keeps blank secrets', async t => {
  const {dir, gw} = setup(t);
  await assert.rejects(gw.save({channels: {telegram: {enabled: true, values: {}}}}), /bot token/);
  let state = await gw.save({account: 'lead', workspace: dir, channels: {telegram: {enabled: true, values: {bot_token: '123:abc'}}}});
  assert.equal(state.channels.telegram.values.bot_token, '••••••••');
  assert.equal(state.channels.telegram.ready, true);
  const raw = fs.readFileSync(path.join(dir, 'gateways.json'), 'utf8');
  assert.doesNotMatch(raw, /123:abc/);
  state = await gw.save({channels: {telegram: {values: {bot_token: ''}}}});
  const again = new Gateways({dir, hub: new FakeHub(), executable: process.execPath, encryption: fakeEncryption});
  await again.loaded;
  assert.equal(again.config.channels.telegram.values.bot_token, '123:abc');
  assert.match(toToml(again.config.channels), /\[gateways\.telegram\]\nenabled = true\nbot_token = "123:abc"/);
  assert.doesNotMatch(toToml({discord: {enabled: false, values: {bot_token: 'x'}}}), /discord/);
});

test('start writes the gateway config and runs overkill gateway with the relay', async t => {
  const {dir, gw, spawned} = setup(t);
  await assert.rejects(gw.start(), /at least one gateway/);
  await gw.save({account: 'lead', workspace: dir, channels: {discord: {enabled: true, values: {bot_token: 'd-tok', require_mention: true}}}});
  const state = await gw.start();
  assert.equal(state.running, true);
  const {args, opts} = spawned[0];
  assert.deepEqual(args.slice(0, 2), ['gateway', '--relay']);
  assert.match(args[2], /^http:\/\/127\.0\.0\.1:\d+$/);
  assert.equal(opts.env.OVERKILL_HOME, path.join(dir, 'gateway-home'));
  assert.equal(opts.env.OVERKILL_GATEWAY_RELAY_TOKEN.length, 48);
  const toml = fs.readFileSync(path.join(dir, 'gateway-home', 'config.toml'), 'utf8');
  assert.match(toml, /\[gateways\.discord\]\nenabled = true\nbot_token = "d-tok"\nrequire_mention = true/);
  assert.equal((await gw.stop()).running, false);
});

test('relay answers a chat turn from an account session and reuses it per chat', async t => {
  const {dir, gw, hub} = setup(t);
  await gw.save({account: 'lead', workspace: dir, channels: {telegram: {enabled: true, values: {bot_token: 't'}}}});
  await gw.startRelay();
  const bad = await post(gw.relayUrl, 'nope', '/turn', {session: 'tg-1', text: 'hi'});
  assert.equal(bad.status, 401);
  const first = await post(gw.relayUrl, gw.token, '/turn', {session: 'tg-1', text: 'hello'});
  assert.equal(first.status, 200);
  const lines = first.data.trim().split('\n').map(l => JSON.parse(l));
  assert.deepEqual(lines, [{type: 'token', content: 'Hi '}, {type: 'tool', name: 'Read'}, {type: 'token', content: 'there'}, {type: 'done'}]);
  await post(gw.relayUrl, gw.token, '/turn', {session: 'tg-1', text: 'again'});
  await post(gw.relayUrl, gw.token, '/turn', {session: 'dc-9', text: 'other chat'});
  assert.deepEqual(hub.sent.map(s => s.session), ['s1', 's1', 's2']);
  const failed = await post(gw.relayUrl, gw.token, '/turn', {session: 'tg-1', text: 'boom'});
  assert.deepEqual(JSON.parse(failed.data.trim()), {type: 'error', content: 'limit reached'});
  const state = await gw.state();
  assert.deepEqual(state.traffic.map(x => x.dir), ['in', 'out', 'in', 'out', 'in', 'out', 'in', 'error']);
  await post(gw.relayUrl, gw.token, '/interrupt', {session: 'tg-1'});
  assert.deepEqual(hub.interrupted, ['s1']);
});

test('relay refuses turns until an account and workspace are chosen', async t => {
  const {gw} = setup(t);
  await gw.startRelay();
  const r = await post(gw.relayUrl, gw.token, '/turn', {session: 'x', text: 'hi'});
  assert.equal(r.status, 500);
  assert.match(JSON.parse(r.data).error, /No account/);
});
