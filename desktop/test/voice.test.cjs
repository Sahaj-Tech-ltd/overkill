'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const fs = require('node:fs');
const {spawn} = require('node:child_process');
const {Voice: RealVoice, stripMarkdown, normalizeWake, UNSUPPORTED_MESSAGE} = require('../src/voice.cjs');

// Track every instance so a failing test never leaves a helper process running.
const instances = [];
class Voice extends RealVoice { constructor(o) { super(o); instances.push(this); } }
test.after(async () => { await Promise.all(instances.map((v) => v.close().catch(() => {}))); });

// Fake helper that speaks the voice-sapi.ps1 protocol.
const FAKE_HELPER = String.raw`
const mode = process.env.FAKE_VOICE_MODE || 'ok';
const out = (o) => process.stdout.write(JSON.stringify(o) + '\n');
if (mode === 'crash') { process.stderr.write('boom: no speech\n'); process.exit(3); }
if (mode === 'silent') { setInterval(() => {}, 1000); }
else out({event: 'ready', recognizer: mode !== 'norecognizer', microphone: true, voices: ['Fake Zira']});
if (mode === 'norecognizer') out({event: 'error', message: 'No speech recognizer is installed for this Windows language.'});
let buf = '';
let session = null;
process.stdin.setEncoding('utf8');
process.stdin.on('data', (c) => {
  buf += c;
  let i;
  while ((i = buf.indexOf('\n')) >= 0) {
    const line = buf.slice(0, i); buf = buf.slice(i + 1);
    if (!line.trim()) continue;
    const m = JSON.parse(line);
    out({event: 'debug', received: m});
    if (m.cmd === 'listen') {
      if (mode === 'nomic') { out({event: 'error', message: 'No microphone available: no device'}); out({event: 'idle'}); continue; }
      session = m.mode;
      out({event: 'listening', mode: m.mode});
      if (m.mode === 'wake') {
        setTimeout(() => {
          out({event: 'wake', text: m.wake, confidence: 0.91});
          out({event: 'listening', mode: 'dictate'});
          out({event: 'partial', text: 'open the'});
          out({event: 'final', text: 'open the settings'});
          out({event: 'utterance', text: 'open the settings'});
          if (session === 'wake') out({event: 'listening', mode: 'wake'});
        }, 20);
      }
    } else if (m.cmd === 'stop') { session = null; out({event: 'idle'}); }
    else if (m.cmd === 'speak') { out({event: 'speaking', text: m.text, rate: m.rate}); setTimeout(() => out({event: 'spoken'}), 10); }
    else if (m.cmd === 'stopSpeaking') out({event: 'spoken', cancelled: true});
    else if (m.cmd === 'voices') out({event: 'voices', voices: ['Fake Zira', 'Fake David']});
    else if (m.cmd === 'quit') { out({event: 'bye'}); process.exit(0); }
  }
});
process.stdin.on('end', () => process.exit(0));
`;

function fakeSpawn(mode = 'ok', calls = []) {
  return (cmd, args, opts) => {
    calls.push({cmd, args, opts});
    return spawn(process.execPath, ['-e', FAKE_HELPER], {env: {...process.env, FAKE_VOICE_MODE: mode}, stdio: ['pipe', 'pipe', 'pipe']});
  };
}

function waitFor(voice, predicate, ms = 5000) {
  return new Promise((resolve, reject) => {
    const seen = [];
    const timer = setTimeout(() => { voice.off('event', on); reject(new Error(`timeout; saw ${JSON.stringify(seen)}`)); }, ms);
    const on = (e) => { seen.push(e); if (predicate(e)) { clearTimeout(timer); voice.off('event', on); resolve(e); } };
    voice.on('event', on);
  });
}

test('start spawns powershell helper and resolves on ready', async () => {
  const calls = [];
  const voice = new Voice({spawnImpl: fakeSpawn('ok', calls), platform: 'win32'});
  const state = await voice.start();
  assert.equal(calls.length, 1);
  assert.equal(calls[0].cmd, 'powershell.exe');
  assert.ok(calls[0].args.includes('-File'));
  assert.ok(calls[0].args.some((a) => a.endsWith('voice-sapi.ps1')));
  assert.deepEqual(state, {available: true, listening: false, mode: 'idle', speaking: false, lastError: null});
  await voice.start(); // second start reuses process
  assert.equal(calls.length, 1);
  assert.deepEqual(await voice.voices(), ['Fake Zira', 'Fake David']);
  await voice.close();
});

test('listen wake -> wake event -> utterance, then back to wake', async () => {
  const voice = new Voice({spawnImpl: fakeSpawn(), platform: 'win32'});
  const events = [];
  voice.on('event', (e) => events.push(e));
  const utterance = waitFor(voice, (e) => e.event === 'utterance');
  const backToWake = waitFor(voice, (e) => e.event === 'listening' && e.mode === 'wake' && events.some((x) => x.event === 'utterance'));
  await voice.listen({mode: 'wake', wake: '  Hey   Overkill '});
  const u = await utterance;
  assert.equal(u.text, 'open the settings');
  assert.deepEqual(events.find((e) => e.event === 'debug' && e.received.cmd === 'listen').received, {cmd: 'listen', mode: 'wake', wake: 'hey overkill'});
  const wake = events.find((e) => e.event === 'wake');
  assert.equal(wake.text, 'hey overkill');
  await backToWake;
  assert.equal(voice.state().mode, 'wake');
  assert.equal(voice.state().listening, true);
  voice.stop();
  await waitFor(voice, (e) => e.event === 'idle');
  assert.equal(voice.state().listening, false);
  assert.equal(voice.state().mode, 'idle');
  await voice.close();
});

test('listen validates mode and wake phrase', async () => {
  const voice = new Voice({spawnImpl: () => { throw new Error('should not spawn'); }, platform: 'win32'});
  await assert.rejects(voice.listen({mode: 'shout'}), /mode/);
  await assert.rejects(voice.listen({wake: 'x'}), /Wake phrase/);
  await assert.rejects(voice.listen({wake: 'hey 0verkill!'}), /Wake phrase/);
  await assert.rejects(voice.listen({wake: 'a'.repeat(41)}), /Wake phrase/);
  assert.equal(normalizeWake('Computer'), 'computer');
  assert.equal(normalizeWake(undefined), 'hey overkill');
});

test('speak strips markdown and caps length before sending', async () => {
  const voice = new Voice({spawnImpl: fakeSpawn(), platform: 'win32'});
  const speaking = waitFor(voice, (e) => e.event === 'speaking');
  const md = '# Title\n\nSome **bold** and _italic_ with `code` and [a link](https://x.test/y).\n\n```js\nconsole.log(1)\n```\n- item one\n> quoted';
  assert.equal(await voice.speak(md, {rate: 25}), true);
  const ev = await speaking;
  assert.equal(ev.text, 'Title Some bold and italic with code and a link. item one quoted');
  assert.equal(ev.rate, 10);
  assert.equal(voice.state().speaking, true);
  await waitFor(voice, (e) => e.event === 'spoken');
  assert.equal(voice.state().speaking, false);
  assert.equal(await voice.speak('```\nonly code\n```'), false);
  await voice.close();
  const long = stripMarkdown('word '.repeat(2000));
  assert.ok(long.length <= 4000 && long.length > 3900);
});

test('errors propagate: helper reports no recognizer / no mic', async () => {
  const voice = new Voice({spawnImpl: fakeSpawn('norecognizer'), platform: 'win32'});
  const state = await voice.start();
  assert.equal(state.available, false);
  await new Promise((r) => setTimeout(r, 50));
  assert.match(voice.state().lastError, /No speech recognizer/);
  await assert.rejects(voice.listen({mode: 'dictate'}), /No speech recognizer/);
  await voice.close();

  const mic = new Voice({spawnImpl: fakeSpawn('nomic'), platform: 'win32'});
  const err = waitFor(mic, (e) => e.event === 'error');
  await mic.listen({mode: 'wake'});
  assert.match((await err).message, /microphone/);
  assert.match(mic.state().lastError, /microphone/);
  await mic.close();
});

test('start rejects when helper exits early or never becomes ready', async () => {
  const voice = new Voice({spawnImpl: fakeSpawn('crash'), platform: 'win32'});
  await assert.rejects(voice.start(), /exited before ready \(code 3\): boom: no speech/);
  assert.match(voice.state().lastError, /exited before ready/);

  const slow = new Voice({spawnImpl: fakeSpawn('silent'), platform: 'win32', readyTimeoutMs: 300});
  await assert.rejects(slow.start(), /did not become ready/);
  await slow.close();
});

test('close quits the helper and next start respawns', async () => {
  const calls = [];
  const voice = new Voice({spawnImpl: fakeSpawn('ok', calls), platform: 'win32'});
  await voice.start();
  const exit = waitFor(voice, (e) => e.event === 'exit');
  await voice.close();
  assert.equal((await exit).code, 0);
  assert.equal(voice.state().available, false);
  await voice.start();
  assert.equal(calls.length, 2);
  await voice.close();
});

test('non-Windows: voice input unavailable, macOS speak uses say', async () => {
  const linux = new Voice({spawnImpl: () => { throw new Error('no spawn'); }, platform: 'linux'});
  assert.deepEqual(await linux.start(), {available: false, listening: false, mode: 'idle', speaking: false, lastError: UNSUPPORTED_MESSAGE});
  await assert.rejects(linux.listen({mode: 'wake'}), /needs Windows speech recognition/);
  assert.equal(await linux.speak('hi'), false);

  const calls = [];
  const mac = new Voice({platform: 'darwin', spawnImpl: (cmd, args) => { calls.push({cmd, args}); return spawn(process.execPath, ['-e', '']); }});
  const spoken = waitFor(mac, (e) => e.event === 'spoken');
  assert.equal(await mac.speak('**Hello** there'), true);
  assert.deepEqual(calls, [{cmd: 'say', args: ['Hello there']}]);
  await spoken;
  assert.equal(mac.state().speaking, false);
});

const realScript = path.join(__dirname, '..', 'src', 'voice-sapi.ps1');
test('real SAPI helper: ready, voices, quit (Windows only, no speech output)', {skip: process.platform !== 'win32' || !fs.existsSync(realScript), timeout: 40000}, async () => {
  const voice = new Voice({platform: 'win32'});
  const events = [];
  voice.on('event', (e) => events.push(e));
  const started = Date.now();
  const state = await voice.start();
  assert.ok(Date.now() - started < 20000);
  const ready = events.find((e) => e.event === 'ready');
  assert.equal(typeof ready.recognizer, 'boolean');
  assert.ok(Array.isArray(ready.voices));
  assert.equal(state.available, ready.recognizer);
  const voices = await voice.voices();
  assert.ok(Array.isArray(voices));
  assert.ok(events.some((e) => e.event === 'voices'));
  const exit = waitFor(voice, (e) => e.event === 'exit', 10000);
  await voice.close();
  assert.equal((await exit).code, 0);
  assert.ok(events.some((e) => e.event === 'bye'));
  test.diagnostic?.(`recognizer=${ready.recognizer} microphone=${ready.microphone} voices=${ready.voices.join(', ')}`);
});
