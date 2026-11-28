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

test('the email gateway saves ports as numbers and security as a fixed choice', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-gw-email-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const gw = new Gateways({dir, hub: null, executable: process.execPath});
  const email = gw.channels().find(c => c.name === 'email');
  assert.ok(email, 'email is offered');
  await assert.rejects(gw.save({channels: {email: {enabled: true, values: {username: 'a@x.org', password: 'pw', imap_host: 'imap.x.org', smtp_host: 'smtp.x.org'}}}}), /only answer these senders first/i);
  await assert.rejects(gw.save({channels: {email: {values: {imap_port: '99999'}}}}), /whole number from 1 to 65535/);
  await assert.rejects(gw.save({channels: {email: {values: {imap_tls: 'none'}}}}), /choose a imap security/i);
  const st = await gw.save({channels: {email: {enabled: true, values: {username: 'a@x.org', password: 'pw', imap_host: 'imap.x.org', imap_port: '993', smtp_host: 'smtp.x.org', smtp_port: '465', smtp_tls: 'tls', allowed_senders: 'me@x.org, @x.org', poll_seconds: '', require_auth: true}}}});
  assert.equal(st.channels.email.ready, true);
  assert.equal(st.channels.email.values.password, '••••••••');
  const toml = toToml(gw.config.channels);
  assert.match(toml, /\[gateways\.email\]\nenabled = true\nusername = "a@x\.org"\npassword = "pw"\nimap_host = "imap\.x\.org"\nimap_port = 993\nsmtp_host = "smtp\.x\.org"\nsmtp_port = 465\nsmtp_tls = "tls"\nallowed_senders = "me@x\.org, @x\.org"\nrequire_auth = true/);
  assert.doesNotMatch(toml, /poll_seconds/);
});

test('WhatsApp: Cloud API fields go under [gateways.whatsapp.cloud], the allowlist is an array, whatsmeow gets a store in the gateway home', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-gw-wa-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const gw = new Gateways({dir, hub: null, executable: process.execPath});
  const wa = gw.channels().find(c => c.name === 'whatsapp');
  assert.equal(wa.pair, 'whatsmeow');
  await assert.rejects(gw.save({channels: {whatsapp: {enabled: true, values: {backend: 'cloud', allowed_from: '15551234567'}}}}), /phone number id/i);
  await assert.rejects(gw.save({channels: {whatsapp: {enabled: true, values: {backend: 'whatsmeow'}}}}), /only answer these numbers/i);
  // The Go gateway refuses to start Cloud API without the app secret (webhook signatures).
  await assert.rejects(gw.save({channels: {whatsapp: {enabled: true, values: {backend: 'cloud', phone_number_id: '1098', access_token: 'EAAG-secret', verify_token: 'v-tok', allowed_from: '15551234567'}}}}), /app secret/i);
  const st = await gw.save({channels: {whatsapp: {enabled: true, values: {backend: 'cloud', phone_number_id: '1098', access_token: 'EAAG-secret', app_secret: 'app-sec', verify_token: 'v-tok', allowed_from: ' 15551234567 ,447700900123,'}}}});
  assert.equal(st.channels.whatsapp.ready, true);
  assert.equal(st.channels.whatsapp.values.access_token, '••••••••');
  assert.equal(st.channels.whatsapp.values.allowed_from, '15551234567, 447700900123');
  const toml = toToml(gw.config.channels, {home: path.join(dir, 'gateway-home')});
  assert.match(toml, /\[gateways\.whatsapp\]\nenabled = true\nbackend = "cloud"\nallowed_from = \["15551234567", "447700900123"\]\n\n\[gateways\.whatsapp\.cloud\]\nphone_number_id = "1098"\naccess_token = "EAAG-secret"\nverify_token = "v-tok"\napp_secret = "app-sec"\n\n\[gateways\.whatsapp\.whatsmeow\]\nstore_path = ".*whatsapp\.db"/);
  const ready = await gw.save({channels: {whatsapp: {values: {backend: 'whatsmeow'}}}});
  assert.equal(ready.channels.whatsapp.ready, true, 'whatsmeow needs no Cloud API fields');
  assert.doesNotMatch(toToml({telegram: {enabled: true, values: {bot_token: 'x'}}}, {home: dir}), /whatsmeow/);
});

test('WhatsApp pairing runs `overkill whatsapp pair` in the gateway home and streams the QR text', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-gw-pair-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const spawned = [];
  const spawnImpl = (exe, args, options) => { const c = new EventEmitter(); c.stdout = new EventEmitter(); c.stderr = new EventEmitter(); c.kill = () => c.emit('close', 0); spawned.push({args, options, c}); return c; };
  const gw = new Gateways({dir, hub: null, executable: process.execPath, spawnImpl});
  await assert.rejects(gw.pairWhatsApp(), /Personal number/);
  await gw.save({channels: {whatsapp: {values: {backend: 'whatsmeow', allowed_from: '15551234567'}}}});
  const events = []; gw.on('event', e => { if (e.kind === 'whatsapp_pair') events.push(e); });
  await gw.pairWhatsApp();
  await gw.pairWhatsApp();
  assert.equal(spawned.length, 1, 'one pairing at a time');
  assert.deepEqual(spawned[0].args, ['whatsapp', 'pair']);
  assert.equal(spawned[0].options.env.OVERKILL_HOME, path.join(dir, 'gateway-home'));
  assert.match(fs.readFileSync(path.join(dir, 'gateway-home', 'config.toml'), 'utf8'), /backend = "whatsmeow"[\s\S]*store_path = /);
  spawned[0].c.stdout.emit('data', 'open WhatsApp → Settings → Linked Devices → Link a Device → scan this:\n\n▀▄ old\n');
  spawned[0].c.stdout.emit('data', 'open WhatsApp → Settings → Linked Devices → Link a Device → scan this:\n\n▄▀ new\n');
  assert.doesNotMatch(events.at(-1).text, /old/, 'only the newest QR code is kept');
  assert.match(events.at(-1).text, /new/);
  spawned[0].c.emit('close', 0);
  assert.equal(events.at(-1).done, true);
  assert.equal(events.at(-1).ok, true);
});

test('pairing is on per gateway unless unticked, and the photo key goes to [vision] sealed', async t => {
  const {dir, gw, spawned} = setup(t);
  const tg = gw.channels().find(c => c.name === 'telegram');
  assert.ok(tg.fields.some(f => f.key === 'require_pairing' && f.type === 'bool' && f.value === true), 'every gateway offers the pairing switch');
  let state = await gw.save({account: 'lead', workspace: dir, vision: {api_key: 'sk-ant-photo', model: 'claude-opus-4-5'},
    channels: {telegram: {enabled: true, values: {bot_token: 't'}}, discord: {enabled: true, values: {bot_token: 'd', require_pairing: false}}}});
  assert.equal(state.channels.telegram.values.require_pairing, true);
  assert.equal(state.channels.discord.values.require_pairing, false);
  assert.deepEqual(state.vision, {configured: true, api_key: '••••••••', model: 'claude-opus-4-5'});
  assert.doesNotMatch(fs.readFileSync(path.join(dir, 'gateways.json'), 'utf8'), /sk-ant-photo/);
  await gw.start();
  const toml = fs.readFileSync(path.join(dir, 'gateway-home', 'config.toml'), 'utf8');
  assert.match(toml, /\[gateways\.telegram\]\nenabled = true\nbot_token = "t"\n\n/);
  assert.match(toml, /\[gateways\.pairing\]\nenabled = true\n\n\[gateways\.pairing\.channels\]\ntelegram = "pairing"\ndiscord = "open"\n/);
  assert.match(toml, /\[vision\]\nenabled = true\nprovider = "anthropic"\napi_key = "sk-ant-photo"\nmodel = "claude-opus-4-5"/);
  assert.equal(spawned.length, 1);
  await gw.stop();
  state = await gw.save({vision: {api_key: ''}});
  assert.equal(state.vision.configured, true, 'a blank key keeps the saved one');
  state = await gw.save({vision: {clear: true}});
  assert.equal(state.vision.configured, false);
  await assert.rejects(gw.save({vision: {model: 'bad model"'}}), /valid model/);
});

test('deny, remove and unblock run the matching pairing commands', async t => {
  const {gw} = setup(t);
  const ran = [];
  gw.cli = async args => { ran.push(args); return JSON.stringify({pending: [], known: [], blocked: []}); };
  await gw.deny({channel: 'telegram', id: 'u-1'});
  await gw.remove({channel: 'telegram', id: 'u-2'});
  await gw.unblock({channel: 'signal', id: '+1555'});
  assert.deepEqual(ran.filter(a => a[1] !== 'list'), [['pairing', 'deny', 'telegram', 'u-1'], ['pairing', 'remove', 'telegram', 'u-2'], ['pairing', 'unblock', 'signal', '+1555']]);
  await assert.rejects(gw.deny({channel: 'telegram', id: '--all'}), /Invalid sender/);
  await assert.rejects(gw.unblock({channel: 'Tele gram', id: 'x'}), /Invalid channel/);
});
