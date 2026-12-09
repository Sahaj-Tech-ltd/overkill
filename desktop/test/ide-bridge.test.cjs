'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const Module = require('node:module');
const os = require('node:os');
const path = require('node:path');
const {spawnSync} = require('node:child_process');
const {IdeBridge, PROTOCOL, TOKEN_PREFIX, MAX_SELECTION, renderSelection} = require('../src/ide-bridge.cjs');

const EXT_DIR = path.join(__dirname, '..', '..', 'ide', 'vscode');
const {MiniWebSocket} = require(path.join(EXT_DIR, 'ws-client.js'));
const WS = path.join(os.tmpdir(), 'ok-ide-ws');

const tmpdir = () => fs.mkdtempSync(path.join(os.tmpdir(), 'ok-ide-'));
const delay = ms => new Promise(r => setTimeout(r, ms));
async function waitFor(fn, ms = 3000, what = 'condition') {
  const end = Date.now() + ms;
  for (;;) {
    const v = fn();
    if (v) return v;
    if (Date.now() > end) throw new Error(`Timed out waiting for ${what}`);
    await delay(10);
  }
}
const nextEvent = (emitter, name, ms = 3000) => new Promise((resolve, reject) => {
  const t = setTimeout(() => reject(new Error(`no ${name} event`)), ms);
  emitter.once(name, v => { clearTimeout(t); resolve(v); });
});

async function setup(options = {}) {
  const dir = tmpdir();
  const bridge = new IdeBridge({lockDir: path.join(dir, 'ide'), ...options});
  const started = await bridge.start();
  const clients = [];
  return {
    dir, bridge, started,
    // A client on the standard WebSocket API (Node's built-in, an implementation
    // independent of the bridge) or on the extension's fallback client.
    async connect({token = bridge.token, Impl = WebSocket, hello} = {}) {
      const ws = new Impl(`ws://127.0.0.1:${bridge.port}/`, [PROTOCOL, `${TOKEN_PREFIX}${token}`]);
      const inbox = [];
      const c = {ws, inbox, closed: null,
        send: m => ws.send(JSON.stringify(m)),
        next: (type, ms = 3000) => waitFor(() => { const i = inbox.findIndex(m => m.type === type); return i >= 0 ? inbox.splice(i, 1)[0] : null; }, ms, type)};
      ws.onmessage = e => inbox.push(JSON.parse(e.data));
      ws.onerror = () => {};
      await new Promise((resolve, reject) => {
        ws.onopen = resolve;
        // A refused handshake (401) surfaces as 'error' on some runtimes and as
        // 'error' then 'close' on others; without this a caller waiting for
        // 'close' alone hangs forever.
        ws.onerror = () => reject(Object.assign(new Error('closed'), {cause: 'handshake refused'}));
        ws.onclose = e => { c.closed = e; reject(Object.assign(new Error('closed'), {code: e.code})); };
      });
      ws.onclose = e => { c.closed = e; };
      clients.push(c);
      await c.next('welcome');
      if (hello) { c.send({type: 'hello', ...hello}); await waitFor(() => bridge.clients().find(x => x.ide === hello.ide), 3000, 'hello'); }
      return c;
    },
    async close() {
      for (const c of clients) { try { c.ws.close(); } catch {} }
      await bridge.stop();
      fs.rmSync(dir, {recursive: true, force: true});
    },
  };
}

// Raw upgrade request; resolves with {status} on refusal or {socket} on 101.
function rawUpgrade(port, headers = {}) {
  return new Promise((resolve, reject) => {
    const req = http.request({host: '127.0.0.1', port, path: '/', headers: {
      Connection: 'Upgrade', Upgrade: 'websocket', 'Sec-WebSocket-Version': '13', 'Sec-WebSocket-Key': crypto.randomBytes(16).toString('base64'), ...headers}});
    req.on('upgrade', (res, socket, head) => { if (head.length) socket.unshift(head); resolve({status: 101, socket, headers: res.headers}); });
    req.on('response', res => { res.resume(); resolve({status: res.statusCode}); });
    req.on('error', reject);
    req.end();
  });
}

function clientFrame(opcode, payload, {fin = true, mask = true} = {}) {
  const body = Buffer.from(payload);
  const header = [((fin ? 0x80 : 0) | opcode), (mask ? 0x80 : 0) | body.length];
  if (body.length > 125) throw new Error('test frames stay small');
  if (!mask) return Buffer.concat([Buffer.from(header), body]);
  const key = crypto.randomBytes(4);
  for (let i = 0; i < body.length; i++) body[i] ^= key[i & 3];
  return Buffer.concat([Buffer.from(header), key, body]);
}

// Reads unmasked server frames from a raw socket.
function frameReader(socket) {
  let buf = Buffer.alloc(0);
  const frames = [];
  let ended = false;
  socket.on('data', d => {
    buf = Buffer.concat([buf, d]);
    for (;;) {
      if (buf.length < 2) break;
      let len = buf[1] & 0x7f, off = 2;
      if (len === 126) { if (buf.length < 4) break; len = buf.readUInt16BE(2); off = 4; }
      if (buf.length < off + len) break;
      frames.push({opcode: buf[0] & 0x0f, payload: buf.subarray(off, off + len)});
      buf = buf.subarray(off + len);
    }
  });
  socket.on('close', () => { ended = true; });
  socket.on('error', () => {});
  return {frames, get ended() { return ended; }};
}

const auth = bridge => ({'Sec-WebSocket-Protocol': `${PROTOCOL}, ${TOKEN_PREFIX}${bridge.token}`});

test('lock file holds port, token, pid and folders with mode 0600 and goes away on stop', async () => {
  const dir = tmpdir();
  const lockDir = path.join(dir, 'ide');
  // A stale lock left by a desktop that died.
  fs.mkdirSync(lockDir, {recursive: true});
  const dead = spawnSync(process.execPath, ['-e', '0']).pid;
  fs.writeFileSync(path.join(lockDir, `${dead}.json`), '{}');
  const bridge = new IdeBridge({lockDir, workspaceFolders: [WS]});
  try {
    const {port, lockFile} = await bridge.start();
    assert.equal(lockFile, path.join(lockDir, `${process.pid}.json`));
    const lock = JSON.parse(fs.readFileSync(lockFile, 'utf8'));
    assert.equal(lock.port, port);
    assert.equal(lock.pid, process.pid);
    assert.deepEqual(lock.workspaceFolders, [WS]);
    assert.match(lock.token, /^[A-Za-z0-9_-]{43}$/);
    assert.equal(lock.transport, 'ws');
    if (process.platform !== 'win32') assert.equal(fs.statSync(lockFile).mode & 0o777, 0o600);
    assert.equal(fs.existsSync(path.join(lockDir, `${dead}.json`)), false, 'stale lock pruned');
    assert.deepEqual(fs.readdirSync(lockDir), [`${process.pid}.json`], 'no temp files left');
    bridge.setWorkspaceFolders([WS, `${WS}-2`]);
    assert.deepEqual(JSON.parse(fs.readFileSync(lockFile, 'utf8')).workspaceFolders, [WS, `${WS}-2`]);
    await bridge.stop();
    assert.equal(fs.existsSync(lockFile), false);
  } finally {
    await bridge.stop();
    fs.rmSync(dir, {recursive: true, force: true});
  }
});

test('connections without the right token, from web origins or foreign hosts are refused', async () => {
  const t = await setup();
  try {
    await assert.rejects(t.connect({token: 'wrong'}), /closed/);
    assert.equal((await rawUpgrade(t.bridge.port)).status, 401);
    assert.equal((await rawUpgrade(t.bridge.port, {'Sec-WebSocket-Protocol': `${PROTOCOL}, ${TOKEN_PREFIX}${t.bridge.token}x`})).status, 401);
    assert.equal((await rawUpgrade(t.bridge.port, {...auth(t.bridge), Origin: 'https://evil.example'})).status, 403);
    assert.equal((await rawUpgrade(t.bridge.port, {...auth(t.bridge), Host: 'evil.example'})).status, 403);
    assert.equal((await rawUpgrade(t.bridge.port, {...auth(t.bridge), 'Sec-WebSocket-Version': '8'})).status, 400);
    const plain = await new Promise(r => http.get(`http://127.0.0.1:${t.bridge.port}/`, res => { res.resume(); r(res.statusCode); }));
    assert.equal(plain, 404);
    assert.equal(t.bridge.clients().length, 0);
    // Header auth works too, and the subprotocol is echoed only when asked for.
    const ok = await rawUpgrade(t.bridge.port, {'x-overkill-ide-authorization': t.bridge.token});
    assert.equal(ok.status, 101);
    assert.equal(ok.headers['sec-websocket-protocol'], undefined);
    ok.socket.destroy();
    const bearer = await rawUpgrade(t.bridge.port, {Authorization: `Bearer ${t.bridge.token}`});
    assert.equal(bearer.status, 101);
    bearer.socket.destroy();
  } finally { await t.close(); }
});

test('hello, selection, diagnostics and openFiles are stored per workspace and rendered as @selection', async () => {
  const t = await setup();
  try {
    const connected = nextEvent(t.bridge, 'connected');
    const c = await t.connect({hello: {ide: 'Visual Studio Code', version: '1.99.0', workspaceFolders: [WS]}});
    assert.match((await connected).id, /^ide-/);
    const [info] = t.bridge.clients();
    assert.equal(info.ide, 'Visual Studio Code');
    assert.deepEqual(info.workspaceFolders, [WS]);

    const file = path.join(WS, 'src', 'app.js');
    const sel = nextEvent(t.bridge, 'selection');
    c.send({type: 'selection', file, range: {start: {line: 9, character: 0}, end: {line: 11, character: 4}}, text: 'const a = 1;\nconst b = 2;\nfoo', language: 'javascript'});
    const ev = await sel;
    assert.equal(ev.file, file);
    assert.equal(ev.client, info.id);
    assert.equal(t.bridge.latestSelection(WS).text, 'const a = 1;\nconst b = 2;\nfoo');
    assert.equal(t.bridge.latestSelection(path.join(os.tmpdir(), 'elsewhere')), null);
    assert.equal(t.bridge.latestSelection(WS.toUpperCase().replace(/\\/g, '/')) !== null, process.platform === 'win32');
    assert.equal(t.bridge.contextBlock(WS), '@selection src/app.js:10-12\n```javascript\nconst a = 1;\nconst b = 2;\nfoo\n```\n');
    assert.equal(t.bridge.contextBlock(path.join(os.tmpdir(), 'elsewhere')), '');

    const diag = nextEvent(t.bridge, 'diagnostics');
    c.send({type: 'diagnostics', file, items: [{severity: 'warning', message: 'unused b', range: {start: {line: 10, character: 6}, end: {line: 10, character: 7}}, source: 'eslint', code: 'no-unused-vars'}, {severity: 'bogus', message: 'x'}]});
    await diag;
    const items = t.bridge.latestDiagnostics(WS, file);
    assert.equal(items.length, 2);
    assert.deepEqual(items[0], {severity: 'warning', message: 'unused b', range: {start: {line: 10, character: 6}, end: {line: 10, character: 7}}, source: 'eslint', code: 'no-unused-vars'});
    assert.equal(items[1].severity, 'error');
    assert.deepEqual(t.bridge.latestDiagnostics(WS).map(d => d.file), [file]);
    assert.deepEqual(t.bridge.latestDiagnostics(path.join(os.tmpdir(), 'elsewhere')), []);
    c.send({type: 'diagnostics', file, items: []});
    await nextEvent(t.bridge, 'diagnostics');
    assert.deepEqual(t.bridge.latestDiagnostics(WS, file), []);

    c.send({type: 'openFiles', files: [file, 42], active: file});
    await nextEvent(t.bridge, 'openFiles');
    assert.deepEqual(t.bridge.openFilesFor(WS), {files: [file], active: file});

    const ask = nextEvent(t.bridge, 'ask');
    c.send({type: 'ask', kind: 'file', file, question: 'What does this do?'});
    assert.equal((await ask).question, 'What does this do?');

    c.send({type: 'nope'});
    assert.match((await c.next('error')).message, /Unknown message type/);
    c.ws.send('not json');
    assert.match((await c.next('error')).message, /JSON/);

    const gone = nextEvent(t.bridge, 'disconnected');
    c.ws.close();
    assert.equal((await gone).id, info.id);
    assert.equal(t.bridge.clients().length, 0);
    assert.equal(t.bridge.latestSelection(WS), null);
  } finally { await t.close(); }
});

test('selections over 64 KB are cut and marked truncated', async () => {
  const t = await setup();
  try {
    const c = await t.connect({hello: {ide: 'Code', workspaceFolders: [WS]}});
    c.send({type: 'selection', file: path.join(WS, 'big.txt'), range: {start: {line: 0, character: 0}, end: {line: 0, character: 70000}}, text: 'x'.repeat(70000)});
    const s = await nextEvent(t.bridge, 'selection');
    assert.equal(s.text.length, MAX_SELECTION);
    assert.equal(s.truncated, true);
    assert.match(t.bridge.contextBlock(WS), /^@selection big\.txt:1 \(truncated\)\n```txt\n/);
  } finally { await t.close(); }
});

test('renderSelection picks a fence longer than any backtick run and treats a column-0 end as whole lines', () => {
  const out = renderSelection({file: path.join(WS, 'README.md'), range: {start: {line: 0, character: 0}, end: {line: 2, character: 0}}, text: 'a\n```js\nb\n```\n', language: 'markdown'}, WS);
  assert.equal(out, '@selection README.md:1-2\n````markdown\na\n```js\nb\n```\n````\n');
});

test('showDiff round trips: accept returns the text, reject returns null, timeout and disconnect reject', async () => {
  const t = await setup();
  try {
    const c = await t.connect({hello: {ide: 'Code', workspaceFolders: [WS]}});
    const file = path.join(WS, 'a.js');

    const accepted = t.bridge.showDiff({path: file, original: 'old\n', proposed: 'new\n', title: 'Fix a.js'});
    const req = await c.next('showDiff');
    assert.equal(req.path, file);
    assert.equal(req.original, 'old\n');
    assert.equal(req.proposed, 'new\n');
    assert.equal(req.title, 'Fix a.js');
    c.send({type: 'diffResult', id: 'someone-else', accepted: true});
    c.send({type: 'diffResult', id: req.id, accepted: true, text: 'new, edited\n'});
    assert.deepEqual(await accepted, {accepted: true, text: 'new, edited\n'});

    const rejected = t.bridge.showDiff({id: 'd2', path: file, original: 'old\n', proposed: 'new\n'});
    assert.equal((await c.next('showDiff')).id, 'd2');
    await assert.rejects(t.bridge.showDiff({id: 'd2', path: file, proposed: 'x'}), /already open/);
    c.send({type: 'diffResult', id: 'd2', accepted: false});
    assert.deepEqual(await rejected, {accepted: false, text: null});

    const slow = t.bridge.showDiff({id: 'd3', path: file, original: '', proposed: 'x', timeout: 80});
    await c.next('showDiff');
    await assert.rejects(slow, /Timed out/);
    assert.deepEqual((await c.next('closeDiffs')).ids, ['d3']);
    c.send({type: 'diffResult', id: 'd3', accepted: true}); // late answer is ignored

    const closed = t.bridge.showDiff({id: 'd4', path: file, proposed: 'y'});
    await c.next('showDiff');
    t.bridge.closeDiffs(['d4']);
    await assert.rejects(closed, /closed/);
    assert.deepEqual((await c.next('closeDiffs')).ids, ['d4']);

    const orphan = t.bridge.showDiff({id: 'd5', path: file, proposed: 'z'});
    await c.next('showDiff');
    c.ws.close();
    await assert.rejects(orphan, /disconnected/);
    await assert.rejects(t.bridge.showDiff({path: file, proposed: 'z'}), /No IDE is connected/);
    assert.throws(() => t.bridge.openFile({path: file}), /No IDE is connected/);
  } finally { await t.close(); }
});

test('multiple clients: requests go to the window that owns the file; selection is the newest in the workspace', async () => {
  const t = await setup();
  const other = path.join(os.tmpdir(), 'ok-ide-other');
  try {
    const a = await t.connect({hello: {ide: 'Code', workspaceFolders: [WS]}});
    const b = await t.connect({hello: {ide: 'Cursor', workspaceFolders: [other]}});
    assert.deepEqual(t.bridge.clients().map(x => x.ide).sort(), ['Code', 'Cursor']);
    const [ia, ib] = ['Code', 'Cursor'].map(n => t.bridge.clients().find(x => x.ide === n));

    assert.deepEqual(t.bridge.openFile({path: path.join(other, 'x.go'), line: 7}), {client: ib.id});
    assert.deepEqual(await b.next('openFile'), {type: 'openFile', path: path.join(other, 'x.go'), line: 7});
    assert.deepEqual(t.bridge.openFile({path: path.join(WS, 'y.go')}), {client: ia.id});
    assert.equal((await a.next('openFile')).path, path.join(WS, 'y.go'));
    assert.deepEqual(t.bridge.openFile({path: path.join(WS, 'z.go'), client: ib.id}), {client: ib.id});
    await b.next('openFile');

    const p = t.bridge.showDiff({path: path.join(other, 'x.go'), original: 'a', proposed: 'b'});
    const req = await b.next('showDiff');
    a.send({type: 'diffResult', id: req.id, accepted: true, text: 'hijack'}); // wrong window: ignored
    b.send({type: 'diffResult', id: req.id, accepted: true});
    assert.deepEqual(await p, {accepted: true, text: 'b'}, 'no text means the proposed text');

    a.send({type: 'selection', file: path.join(WS, 'one.js'), range: {start: {line: 0, character: 0}, end: {line: 0, character: 3}}, text: 'one'});
    await nextEvent(t.bridge, 'selection');
    await delay(5);
    b.send({type: 'selection', file: path.join(other, 'two.js'), range: {start: {line: 0, character: 0}, end: {line: 0, character: 3}}, text: 'two'});
    await nextEvent(t.bridge, 'selection');
    assert.equal(t.bridge.latestSelection(WS).text, 'one');
    assert.equal(t.bridge.latestSelection(other).text, 'two');
    assert.equal(t.bridge.latestSelection().text, 'two');
    // With no owning window, the most recently active one gets the request.
    a.send({type: 'focus'});
    await delay(30);
    t.bridge.openFile({path: path.join(os.tmpdir(), 'nowhere.txt')});
    await a.next('openFile');
  } finally { await t.close(); }
});

test('oversized messages close the connection with 1009; unmasked and binary frames are refused', async () => {
  const t = await setup({maxMessage: 1024});
  try {
    const c = await t.connect();
    c.send({type: 'selection', file: 'f', text: 'x'.repeat(2000)});
    await waitFor(() => c.closed, 3000, 'close');
    assert.equal(c.closed.code, 1009);
    await waitFor(() => t.bridge.clients().length === 0, 3000, 'removal');

    const raw = await rawUpgrade(t.bridge.port, auth(t.bridge));
    const r = frameReader(raw.socket);
    raw.socket.write(clientFrame(1, '{"type":"focus"}', {mask: false}));
    await waitFor(() => r.frames.find(f => f.opcode === 8), 3000, 'close frame');
    assert.equal(r.frames.find(f => f.opcode === 8).payload.readUInt16BE(0), 1002);

    const raw2 = await rawUpgrade(t.bridge.port, auth(t.bridge));
    const r2 = frameReader(raw2.socket);
    raw2.socket.write(clientFrame(2, 'bin'));
    await waitFor(() => r2.frames.find(f => f.opcode === 8), 3000, 'close frame');
    assert.equal(r2.frames.find(f => f.opcode === 8).payload.readUInt16BE(0), 1003);
    raw.socket.destroy(); raw2.socket.destroy();
  } finally { await t.close(); }
});

test('raw frames: fragmented messages are reassembled, ping gets pong, close is echoed', async () => {
  const t = await setup();
  try {
    const raw = await rawUpgrade(t.bridge.port, auth(t.bridge));
    const r = frameReader(raw.socket);
    await waitFor(() => r.frames.length, 3000, 'welcome');
    assert.equal(JSON.parse(r.frames[0].payload).type, 'welcome');
    const hello = JSON.stringify({type: 'hello', ide: 'Raw', workspaceFolders: [WS]});
    raw.socket.write(Buffer.concat([
      clientFrame(1, hello.slice(0, 10), {fin: false}),
      clientFrame(9, 'hi'), // control frames may arrive between fragments
      clientFrame(0, hello.slice(10, 20), {fin: false}),
      clientFrame(0, hello.slice(20)),
    ]));
    await waitFor(() => t.bridge.clients().find(c => c.ide === 'Raw'), 3000, 'fragmented hello');
    const pong = await waitFor(() => r.frames.find(f => f.opcode === 10), 3000, 'pong');
    assert.equal(pong.payload.toString(), 'hi');
    const close = Buffer.alloc(2); close.writeUInt16BE(1000, 0);
    raw.socket.write(clientFrame(8, close));
    await waitFor(() => r.frames.find(f => f.opcode === 8), 3000, 'close echo');
    await waitFor(() => t.bridge.clients().length === 0, 3000, 'removal');
  } finally { await t.close(); }
});

test('the extension fallback client (ws-client.js) talks to the bridge', async () => {
  const t = await setup();
  try {
    const c = await t.connect({Impl: MiniWebSocket, hello: {ide: 'Old fork', workspaceFolders: [WS]}});
    const big = 'é'.repeat(40000); // > 64 KB in bytes: 64-bit length frames both ways
    const p = t.bridge.showDiff({path: path.join(WS, 'a.txt'), original: big, proposed: `${big}!`});
    const req = await c.next('showDiff');
    assert.equal(req.original, big);
    c.send({type: 'diffResult', id: req.id, accepted: true, text: `${big}?`});
    assert.deepEqual(await p, {accepted: true, text: `${big}?`});
    await assert.rejects(t.connect({Impl: MiniWebSocket, token: 'bad'}), /closed/);
  } finally { await t.close(); }
});

test('heartbeat drops a client that stops answering pings', async () => {
  const t = await setup({pingInterval: 40});
  try {
    const raw = await rawUpgrade(t.bridge.port, auth(t.bridge));
    raw.socket.on('error', () => {});
    raw.socket.pause(); // never reads, never pongs
    await waitFor(() => t.bridge.clients().length === 1, 3000, 'client');
    await waitFor(() => t.bridge.clients().length === 0, 3000, 'drop');
    raw.socket.destroy();
  } finally { await t.close(); }
});

// ---- the VS Code extension against a stubbed vscode module ----

function makeVscode(workspace) {
  class Emitter {
    constructor() { this.listeners = []; this.event = fn => { this.listeners.push(fn); return {dispose: () => { this.listeners = this.listeners.filter(f => f !== fn); }}; }; }
    fire(v) { for (const f of this.listeners.slice()) f(v); }
  }
  class Uri {
    constructor(scheme, p, query = '', fsPath = '') { this.scheme = scheme; this.path = p; this.query = query; this.fsPath = fsPath; }
    toString() { return `${this.scheme}:${this.path}${this.query ? `?${this.query}` : ''}`; }
    static file(p) { return new Uri('file', p.replace(/\\/g, '/'), '', p); }
    static from({scheme, path: p = '', query = ''}) { return new Uri(scheme, p, query); }
  }
  class Position { constructor(line, character) { this.line = line; this.character = character; } }
  class Range {
    constructor(a, b, c, d) { if (a instanceof Position) { this.start = a; this.end = b; } else { this.start = new Position(a, b); this.end = new Position(c, d); } }
    get isEmpty() { return this.start.line === this.end.line && this.start.character === this.end.character; }
  }
  class Selection extends Range {}
  const lines = text => text.split('\n');
  const doc = (file, text, languageId = 'javascript') => ({
    uri: Uri.file(file), languageId, lineCount: lines(text).length,
    getText(range) {
      if (!range) return text;
      const ls = lines(text);
      const out = [];
      for (let l = range.start.line; l <= range.end.line; l++) {
        const s = l === range.start.line ? range.start.character : 0;
        const e = l === range.end.line ? range.end.character : ls[l].length;
        out.push(ls[l].slice(s, e));
      }
      return out.join('\n');
    },
  });
  const ev = {selection: new Emitter(), active: new Emitter(), visible: new Emitter(), windowState: new Emitter(), diagnostics: new Emitter(), folders: new Emitter(), config: new Emitter()};
  const calls = {commands: new Map(), executed: [], info: [], warn: [], shown: [], providers: new Map(), fsProviders: new Map(), statusItems: []};
  const diagnostics = new Map();
  const vscode = {
    version: '1.99.0',
    env: {appName: 'Visual Studio Code'},
    Uri, Position, Range, Selection,
    StatusBarAlignment: {Left: 1, Right: 2},
    EventEmitter: Emitter,
    FileType: {File: 1},
    FileChangeType: {Changed: 1},
    FileSystemError: {FileNotFound: u => Object.assign(new Error(`not found ${u}`), {code: 'FileNotFound'}), NoPermissions: u => Object.assign(new Error(`no permission ${u}`), {code: 'NoPermissions'})},
    DiagnosticSeverity: {Error: 0, Warning: 1, Information: 2, Hint: 3},
    infoAnswer: 'Accept',
    window: {
      activeTextEditor: undefined, visibleTextEditors: [],
      createStatusBarItem() { const item = {text: '', tooltip: '', command: '', show() {}, dispose() {}}; calls.statusItems.push(item); return item; },
      onDidChangeTextEditorSelection: ev.selection.event, onDidChangeActiveTextEditor: ev.active.event,
      onDidChangeVisibleTextEditors: ev.visible.event, onDidChangeWindowState: ev.windowState.event,
      async showInformationMessage(message, ...items) { calls.info.push({message, items}); return items.length ? vscode.infoAnswer : undefined; },
      async showWarningMessage(message, ...items) { calls.warn.push({message, items}); return undefined; },
      async showTextDocument(d, options) { calls.shown.push({doc: d, options}); return {document: d}; },
      async showInputBox() { return 'What is this?'; },
      setStatusBarMessage() {},
    },
    workspace: {
      workspaceFolders: [{uri: Uri.file(workspace)}],
      getConfiguration() { return {get() { return undefined; }}; },
      registerTextDocumentContentProvider(scheme, provider) { calls.providers.set(scheme, provider); return {dispose() {}}; },
      registerFileSystemProvider(scheme, provider) { calls.fsProviders.set(scheme, provider); return {dispose() {}}; },
      textDocuments: [],
      async openTextDocument(uri) { return doc(uri.fsPath, 'l1\nl2\nl3\nl4\n'); },
      onDidChangeWorkspaceFolders: ev.folders.event, onDidChangeConfiguration: ev.config.event,
    },
    languages: {
      getDiagnostics(uri) { if (uri) return diagnostics.get(uri.fsPath) || []; return [...diagnostics].map(([f, list]) => [Uri.file(f), list]); },
      onDidChangeDiagnostics: ev.diagnostics.event,
    },
    commands: {
      registerCommand(id, fn) { calls.commands.set(id, fn); return {dispose() {}}; },
      async executeCommand(id, ...args) { calls.executed.push({id, args}); },
    },
  };
  return {vscode, ev, calls, doc, diagnostics};
}

async function withExtension(t, {forceMini = false} = {}, body) {
  const stub = makeVscode(WS);
  const original = Module._load;
  Module._load = function load(request, ...rest) { return request === 'vscode' ? stub.vscode : original.call(this, request, ...rest); };
  const extPath = require.resolve(path.join(EXT_DIR, 'extension.js'));
  delete require.cache[extPath];
  const saved = {dir: process.env.OVERKILL_IDE_LOCK_DIR, mini: process.env.OVERKILL_IDE_FORCE_MINI_WS};
  process.env.OVERKILL_IDE_LOCK_DIR = t.bridge.lockDir;
  if (forceMini) process.env.OVERKILL_IDE_FORCE_MINI_WS = '1'; else delete process.env.OVERKILL_IDE_FORCE_MINI_WS;
  const ext = require(extPath);
  const context = {subscriptions: []};
  try {
    ext.activate(context);
    await body({...stub, ext, context});
  } finally {
    ext.deactivate();
    for (const d of context.subscriptions) { try { d.dispose(); } catch {} }
    Module._load = original;
    delete require.cache[extPath];
    for (const [k, v] of [['OVERKILL_IDE_LOCK_DIR', saved.dir], ['OVERKILL_IDE_FORCE_MINI_WS', saved.mini]]) { if (v === undefined) delete process.env[k]; else process.env[k] = v; }
  }
}

for (const forceMini of [false, true]) {
  test(`extension.js connects, sends selection and diagnostics, opens files and answers showDiff (${forceMini ? 'fallback client' : 'global WebSocket'})`, async () => {
    const t = await setup();
    try {
      await withExtension(t, {forceMini}, async ({vscode, ev, calls, doc, diagnostics}) => {
        const file = path.join(WS, 'src', 'main.js');
        const editor = {document: doc(file, 'const x = 1;\nconsole.log(x);\n'), selection: new vscode.Selection(0, 6, 0, 11)};
        vscode.window.activeTextEditor = editor;
        vscode.window.visibleTextEditors = [editor];
        diagnostics.set(file, [{severity: 1, message: 'x is boring', range: new vscode.Range(0, 6, 0, 7), source: 'lint', code: {value: 'boring'}}]);

        const hello = await waitFor(() => t.bridge.clients().find(c => c.ide === 'Visual Studio Code'), 5000, 'extension hello');
        assert.deepEqual(hello.workspaceFolders, [WS]);
        assert.equal(hello.version, '1.99.0');
        await waitFor(() => calls.statusItems[0].text.includes('$(plug)'), 3000, 'status connected');
        // On connect it sends the current selection, open files and diagnostics.
        await waitFor(() => t.bridge.latestSelection(WS)?.text === 'x = 1', 3000, 'initial selection');
        await waitFor(() => t.bridge.latestDiagnostics(WS, file).length === 1, 3000, 'initial diagnostics');
        assert.deepEqual(t.bridge.latestDiagnostics(WS, file)[0], {severity: 'warning', message: 'x is boring', range: {start: {line: 0, character: 6}, end: {line: 0, character: 7}}, source: 'lint', code: 'boring'});
        await waitFor(() => t.bridge.openFilesFor(WS)?.active === file, 3000, 'open files');

        // A selection change is debounced and sent.
        editor.selection = new vscode.Selection(1, 0, 1, 15);
        ev.selection.fire({textEditor: editor});
        await waitFor(() => t.bridge.latestSelection(WS)?.text === 'console.log(x);', 3000, 'changed selection');
        assert.equal(t.bridge.contextBlock(WS), '@selection src/main.js:2\n```javascript\nconsole.log(x);\n```\n');

        // Diagnostics changes are batched per file.
        diagnostics.set(file, []);
        ev.diagnostics.fire({uris: [vscode.Uri.file(file)]});
        await waitFor(() => t.bridge.latestDiagnostics(WS, file).length === 0, 3000, 'cleared diagnostics');

        // Commands.
        const ask = nextEvent(t.bridge, 'ask');
        calls.commands.get('overkill.sendSelection')();
        assert.deepEqual(await ask.then(a => [a.kind, a.text]), ['selection', 'console.log(x);']);
        const ask2 = nextEvent(t.bridge, 'ask');
        await calls.commands.get('overkill.askAboutFile')();
        assert.deepEqual(await ask2.then(a => [a.kind, a.file, a.question]), ['file', file, 'What is this?']);

        // openFile from the desktop.
        t.bridge.openFile({path: file, line: 3});
        const shown = await waitFor(() => calls.shown[0], 3000, 'showTextDocument');
        assert.equal(shown.doc.uri.fsPath, file);
        assert.deepEqual([shown.options.selection.start.line, shown.options.preview], [2, false]);

        // showDiff: accept.
        const accepted = await t.bridge.showDiff({id: 'e1', path: file, original: 'const x = 1;\n', proposed: 'const x = 2;\n', title: 'Bump x'});
        assert.deepEqual(accepted, {accepted: true, text: 'const x = 2;\n'});
        const diffCall = calls.executed.find(c => c.id === 'vscode.diff');
        const [left, right, title] = diffCall.args;
        assert.equal(title, 'Bump x');
        assert.equal(left.scheme, 'overkill-diff');
        assert.equal(right.scheme, 'overkill-proposed');
        assert.match(right.query, /^id=e1&side=proposed$/);
        assert.equal(calls.info.at(-1).items.join(','), 'Accept,Reject');
        // Answered diffs drop their virtual documents.
        assert.equal(calls.providers.get('overkill-diff').provideTextDocumentContent(left), '');
        assert.throws(() => calls.fsProviders.get('overkill-proposed').readFile(right), /not found/);

        // showDiff: reject; the provider serves both sides while the diff is open.
        vscode.infoAnswer = 'Reject';
        let served = null;
        const origInfo = vscode.window.showInformationMessage;
        vscode.window.showInformationMessage = async (...args) => {
          const [l, r] = calls.executed.at(-1).args;
          served = [calls.providers.get('overkill-diff').provideTextDocumentContent(l), Buffer.from(calls.fsProviders.get('overkill-proposed').readFile(r)).toString()];
          return origInfo(...args);
        };
        const rejected = await t.bridge.showDiff({id: 'e2', path: file, original: 'a\n', proposed: 'b\n'});
        assert.deepEqual(rejected, {accepted: false, text: null});
        assert.deepEqual(served, ['a\n', 'b\n']);
        vscode.window.showInformationMessage = origInfo;

        // showDiff: the user edits the proposed side in the diff view, then
        // accepts; the edited text is what the desktop gets back.
        vscode.infoAnswer = 'Accept';
        vscode.window.showInformationMessage = async (...args) => {
          const r = calls.executed.at(-1).args[1];
          vscode.workspace.textDocuments.push({uri: r, isDirty: true, getText: () => 'const x = 3; // edited\n', async save() { this.isDirty = false; }});
          return origInfo(...args);
        };
        const edited = await t.bridge.showDiff({id: 'e3', path: file, original: 'const x = 1;\n', proposed: 'const x = 2;\n'});
        assert.deepEqual(edited, {accepted: true, text: 'const x = 3; // edited\n'});
        vscode.window.showInformationMessage = origInfo;
        vscode.workspace.textDocuments.length = 0;

        // Desktop restart: the extension reconnects to the new lock file.
        const lockDir = t.bridge.lockDir;
        await t.bridge.stop();
        await waitFor(() => calls.statusItems[0].text.includes('$(debug-disconnect)'), 3000, 'status disconnected');
        const again = new IdeBridge({lockDir});
        await again.start();
        try {
          await waitFor(() => again.clients().find(c => c.ide === 'Visual Studio Code'), 8000, 'reconnect');
          await waitFor(() => again.latestSelection(WS)?.text === 'console.log(x);', 3000, 'selection after reconnect');
        } finally { await again.stop(); }
      });
    } finally { await t.close(); }
  });
}

test('extension findLock skips dead pids and bad files and prefers a desktop with this folder open', () => {
  const stub = makeVscode(WS);
  const original = Module._load;
  Module._load = function load(request, ...rest) { return request === 'vscode' ? stub.vscode : original.call(this, request, ...rest); };
  const extPath = require.resolve(path.join(EXT_DIR, 'extension.js'));
  delete require.cache[extPath];
  const dir = tmpdir();
  try {
    const {findLock} = require(extPath);
    assert.equal(findLock(path.join(dir, 'missing'), [WS]), null);
    const dead = spawnSync(process.execPath, ['-e', '0']).pid;
    const write = (pid, body, age) => { const f = path.join(dir, `${pid}.json`); fs.writeFileSync(f, JSON.stringify(body)); const t = new Date(Date.now() - age); fs.utimesSync(f, t, t); };
    write(dead, {port: 1, token: 'dead', pid: dead, workspaceFolders: [WS]}, 0);
    fs.writeFileSync(path.join(dir, '12.json'), 'not json');
    fs.writeFileSync(path.join(dir, 'notes.txt'), 'x');
    // Both "live" locks use this process's pid under different file names.
    write(process.pid, {port: 2, token: 'mine', pid: process.pid, workspaceFolders: [WS]}, 60000);
    write(process.pid + 100000, {port: 3, token: 'newer', pid: process.pid, workspaceFolders: [path.join(os.tmpdir(), 'other')]}, 0);
    assert.equal(findLock(dir, [path.join(WS, 'sub')]).token, 'mine');
    assert.equal(findLock(dir, [path.join(os.tmpdir(), 'unrelated')]).token, 'newer');
  } finally {
    Module._load = original;
    delete require.cache[extPath];
    fs.rmSync(dir, {recursive: true, force: true});
  }
});

test('extension package.json declares the commands, activation and engine', () => {
  const pkg = JSON.parse(fs.readFileSync(path.join(EXT_DIR, 'package.json'), 'utf8'));
  assert.equal(pkg.main, './extension.js');
  assert.deepEqual(pkg.activationEvents, ['onStartupFinished']);
  assert.match(pkg.engines.vscode, /^\^1\./);
  assert.equal(pkg.dependencies, undefined);
  const titles = pkg.contributes.commands.map(c => `${c.category}: ${c.title}`);
  assert.deepEqual(titles, ['Overkill: Send selection to session', 'Overkill: Ask about this file', 'Overkill: Connect',
    'Overkill: Toggle line blame', 'Overkill: File history', 'Overkill: Line history', 'Overkill: Show commit', 'Overkill: Copy commit hash']);
});
