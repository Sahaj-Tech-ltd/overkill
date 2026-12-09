'use strict';
// Offline voice input (wake word + dictation) and spoken replies.
// Windows: long-lived PowerShell helper (voice-sapi.ps1) using System.Speech,
// newline-delimited JSON on stdin/stdout. macOS: speak() falls back to `say`.
const childProcess = require('node:child_process');
const path = require('node:path');
const {EventEmitter} = require('node:events');

const UNSUPPORTED = 'Voice input needs Windows speech recognition on this build.';
const MAX_SPEAK_CHARS = 4000;
const READY_TIMEOUT_MS = 20000;
const WAKE_RE = /^[A-Za-z ]{2,40}$/;

function stripMarkdown(input) {
  let text = String(input == null ? '' : input);
  text = text.replace(/```[\s\S]*?(```|$)/g, ' ');           // fenced code (incl. unterminated)
  text = text.replace(/~~~[\s\S]*?(~~~|$)/g, ' ');
  text = text.replace(/`([^`\n]*)`/g, '$1');                  // inline code
  text = text.replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1');        // images
  text = text.replace(/\[([^\]]+)\]\([^)]*\)/g, '$1');         // links
  text = text.replace(/\[([^\]]+)\]\[[^\]]*\]/g, '$1');        // reference links
  text = text.replace(/<\/?[A-Za-z][^>]*>/g, ' ');             // html tags
  text = text.replace(/https?:\/\/\S+/g, ' ');                 // bare urls
  text = text.replace(/^\s{0,3}#{1,6}\s*/gm, '');              // headings
  text = text.replace(/^\s{0,3}>\s?/gm, '');                   // blockquotes
  text = text.replace(/^\s*(?:[-*+]|\d+[.)])\s+/gm, '');       // list markers
  text = text.replace(/^\s*(?:[-*_]\s*){3,}$/gm, ' ');         // horizontal rules
  text = text.replace(/^\s*\|?(?:\s*:?-+:?\s*\|)+\s*$/gm, ' '); // table separators
  text = text.replace(/[*_~#|]+/g, ' ');                       // emphasis / leftovers
  text = text.replace(/\s+/g, ' ').trim();
  if (text.length > MAX_SPEAK_CHARS) text = text.slice(0, MAX_SPEAK_CHARS).replace(/\s+\S*$/, '').trim();
  return text;
}

function normalizeWake(wake) {
  if (wake == null || wake === '') return 'hey overkill';
  const phrase = String(wake).trim().replace(/\s+/g, ' ');
  if (!WAKE_RE.test(phrase)) throw new Error('Wake phrase must be 2-40 letters or spaces.');
  return phrase.toLowerCase();
}

class Voice extends EventEmitter {
  constructor({spawnImpl = childProcess.spawn, script = path.join(__dirname, 'voice-sapi.ps1'), platform = process.platform, readyTimeoutMs = READY_TIMEOUT_MS} = {}) {
    super();
    this.spawnImpl = spawnImpl;
    this.script = script;
    this.platform = platform;
    this.readyTimeoutMs = readyTimeoutMs;
    this.child = null;
    this.starting = null;
    this.buffer = '';
    this.stderrTail = '';
    this.sayChild = null;
    this._state = {available: false, listening: false, mode: 'idle', speaking: false, lastError: platform === 'win32' ? null : UNSUPPORTED};
    this.voiceList = [];
  }

  state() { return {...this._state}; }

  start() {
    if (this.platform !== 'win32') {
      this._state.available = false;
      this._state.lastError = UNSUPPORTED;
      return Promise.resolve(this.state());
    }
    if (this.child && this.ready) return Promise.resolve(this.state());
    if (this.starting) return this.starting;
    this.starting = new Promise((resolve, reject) => {
      let settled = false;
      const finish = (err) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        this.off('_ready', onReady);
        this.starting = null;
        if (err) { this._state.lastError = err.message; reject(err); } else resolve(this.state());
      };
      const onReady = () => finish();
      const timer = setTimeout(() => {
        finish(new Error('Voice helper did not become ready in time.'));
        this._kill();
      }, this.readyTimeoutMs);
      this.on('_ready', onReady);
      let child;
      try {
        child = this.spawnImpl('powershell.exe', ['-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-File', this.script], {windowsHide: true, stdio: ['pipe', 'pipe', 'pipe']});
      } catch (err) {
        finish(new Error(`Voice helper failed to start: ${err.message}`));
        return;
      }
      this.child = child;
      this.ready = false;
      this.buffer = '';
      this.stderrTail = '';
      child.stdout.setEncoding('utf8');
      child.stdout.on('data', (chunk) => this._onData(chunk));
      if (child.stderr) {
        child.stderr.setEncoding('utf8');
        child.stderr.on('data', (chunk) => { this.stderrTail = (this.stderrTail + chunk).slice(-2000); });
      }
      child.stdin.on('error', () => {});
      child.on('error', (err) => {
        this._state.lastError = `Voice helper error: ${err.message}`;
        finish(new Error(this._state.lastError));
      });
      child.on('exit', (code, signal) => {
        if (this.child !== child) return;
        this.child = null;
        this.ready = false;
        this._state.available = false;
        this._state.listening = false;
        this._state.mode = 'idle';
        this._state.speaking = false;
        const tail = this.stderrTail.trim().split(/\r?\n/).filter(Boolean).pop();
        if (!settled) finish(new Error(`Voice helper exited before ready (code ${code})${tail ? `: ${tail}` : ''}`));
        this.emit('event', {event: 'exit', code, signal});
      });
    });
    return this.starting;
  }

  _onData(chunk) {
    this.buffer += chunk;
    let index;
    while ((index = this.buffer.indexOf('\n')) >= 0) {
      const line = this.buffer.slice(0, index).trim();
      this.buffer = this.buffer.slice(index + 1);
      if (!line) continue;
      let msg;
      try { msg = JSON.parse(line); } catch { continue; }
      if (!msg || typeof msg.event !== 'string') continue;
      this._apply(msg);
      this.emit('event', msg);
      if (msg.event === 'ready') { this.ready = true; this.emit('_ready', msg); }
    }
  }

  _apply(msg) {
    const s = this._state;
    switch (msg.event) {
      case 'ready':
        s.available = Boolean(msg.recognizer);
        if (Array.isArray(msg.voices)) this.voiceList = msg.voices.slice();
        if (!s.available) s.lastError = msg.message || 'No Windows speech recognizer is available.';
        else s.lastError = null;
        break;
      case 'listening': s.listening = true; s.mode = msg.mode === 'dictate' ? 'dictate' : 'wake'; break;
      case 'wake': s.mode = 'dictate'; break;
      case 'idle': s.listening = false; s.mode = 'idle'; break;
      case 'speaking': s.speaking = true; break;
      case 'spoken': s.speaking = false; break;
      case 'voices': if (Array.isArray(msg.voices)) this.voiceList = msg.voices.slice(); break;
      case 'error': s.lastError = String(msg.message || 'Voice error'); break;
      default: break;
    }
  }

  _send(obj) {
    if (!this.child || !this.child.stdin || this.child.stdin.destroyed) return false;
    this.child.stdin.write(`${JSON.stringify(obj)}\n`);
    return true;
  }

  async listen({mode = 'wake', wake} = {}) {
    if (mode !== 'wake' && mode !== 'dictate') throw new Error('Listen mode must be "wake" or "dictate".');
    const phrase = normalizeWake(wake);
    if (this.platform !== 'win32') throw new Error(UNSUPPORTED);
    await this.start();
    if (!this._state.available) throw new Error(this._state.lastError || UNSUPPORTED);
    this._send({cmd: 'listen', mode, wake: phrase});
    return this.state();
  }

  stop() {
    this._send({cmd: 'stop'});
    return this.state();
  }

  async speak(text, {rate = 0, voice} = {}) {
    const clean = stripMarkdown(text);
    if (!clean) return false;
    const r = Math.max(-10, Math.min(10, Math.round(Number(rate) || 0)));
    if (this.platform === 'darwin') {
      this.stopSpeaking();
      const child = this.spawnImpl('say', [clean], {stdio: 'ignore'});
      this.sayChild = child;
      this._state.speaking = true;
      this.emit('event', {event: 'speaking'});
      const done = () => {
        if (this.sayChild !== child) return;
        this.sayChild = null;
        this._state.speaking = false;
        this.emit('event', {event: 'spoken'});
      };
      child.on('exit', done);
      child.on('error', (err) => { this._state.lastError = `say failed: ${err.message}`; done(); });
      return true;
    }
    if (this.platform !== 'win32') return false;
    await this.start();
    const cmd = {cmd: 'speak', text: clean, rate: r};
    if (voice) cmd.voice = String(voice);
    return this._send(cmd);
  }

  stopSpeaking() {
    if (this.sayChild) {
      const child = this.sayChild;
      this.sayChild = null;
      try { child.kill(); } catch {}
      this._state.speaking = false;
      return true;
    }
    return this._send({cmd: 'stopSpeaking'});
  }

  async voices() {
    if (this.platform !== 'win32') return [];
    await this.start();
    return new Promise((resolve) => {
      const timer = setTimeout(() => { this.off('event', onEvent); resolve(this.voiceList.slice()); }, 3000);
      const onEvent = (msg) => {
        if (msg.event !== 'voices' && msg.event !== 'exit') return;
        clearTimeout(timer);
        this.off('event', onEvent);
        resolve(this.voiceList.slice());
      };
      this.on('event', onEvent);
      if (!this._send({cmd: 'voices'})) { clearTimeout(timer); this.off('event', onEvent); resolve(this.voiceList.slice()); }
    });
  }

  _kill() {
    const child = this.child;
    if (!child) return;
    try { child.kill(); } catch {}
  }

  close() {
    if (this.sayChild) this.stopSpeaking();
    const child = this.child;
    if (!child) return Promise.resolve();
    return new Promise((resolve) => {
      const timer = setTimeout(() => { try { child.kill(); } catch {} ; resolve(); }, 3000);
      child.once('exit', () => { clearTimeout(timer); resolve(); });
      if (!this._send({cmd: 'quit'})) { try { child.kill(); } catch {} }
      try { child.stdin.end(); } catch {}
    });
  }
}

module.exports = {Voice, stripMarkdown, normalizeWake, UNSUPPORTED_MESSAGE: UNSUPPORTED, MAX_SPEAK_CHARS};
