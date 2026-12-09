'use strict';
// Minimal RFC 6455 client for extension hosts without a global WebSocket
// (Node < 22, i.e. older VS Code forks). Same shape as the standard API the
// extension uses: onopen, onmessage({data}), onclose({code, reason}), onerror,
// send(text), close(code, reason), readyState. Text frames only; answers pings;
// reassembles fragmented messages. No dependencies.
const crypto = require('node:crypto');
const http = require('node:http');

const GUID = '258EAFA5-E914-47DA-95CA-C5AB0DC85B11';
const MAX_MESSAGE = 256 * 1024 * 1024;

function frame(opcode, payload) {
  const len = payload.length;
  let header;
  if (len < 126) { header = Buffer.alloc(2); header[1] = 0x80 | len; }
  else if (len < 65536) { header = Buffer.alloc(4); header[1] = 0x80 | 126; header.writeUInt16BE(len, 2); }
  else { header = Buffer.alloc(10); header[1] = 0x80 | 127; header.writeBigUInt64BE(BigInt(len), 2); }
  header[0] = 0x80 | opcode;
  const mask = crypto.randomBytes(4);
  const body = Buffer.from(payload);
  for (let i = 0; i < body.length; i++) body[i] ^= mask[i & 3];
  return Buffer.concat([header, mask, body]);
}

class MiniWebSocket {
  constructor(url, protocols = [], options = {}) {
    this.url = url;
    this.readyState = 0; // CONNECTING
    this.protocol = '';
    this.onopen = null; this.onmessage = null; this.onclose = null; this.onerror = null;
    this.buffer = Buffer.alloc(0);
    this.parts = null;
    this.closedEmitted = false;
    const u = new URL(url);
    if (u.protocol !== 'ws:') throw new Error('Only ws:// URLs are supported.');
    this.key = crypto.randomBytes(16).toString('base64');
    const list = Array.isArray(protocols) ? protocols : [protocols].filter(Boolean);
    const headers = {Connection: 'Upgrade', Upgrade: 'websocket', 'Sec-WebSocket-Version': '13', 'Sec-WebSocket-Key': this.key, ...(options.headers || {})};
    if (list.length) headers['Sec-WebSocket-Protocol'] = list.join(', ');
    const req = http.request({host: u.hostname, port: u.port || 80, path: `${u.pathname}${u.search}`, headers, timeout: options.timeout || 10000});
    req.on('upgrade', (res, socket, head) => this.opened(res, socket, head, list));
    req.on('response', res => { res.resume(); this.failed(new Error(`Handshake refused (${res.statusCode}).`), res.statusCode === 401 ? 4001 : 1006); });
    req.on('timeout', () => { req.destroy(new Error('Handshake timed out.')); });
    req.on('error', error => this.failed(error, 1006));
    req.end();
    this.req = req;
  }

  opened(res, socket, head, list) {
    const expect = crypto.createHash('sha1').update(this.key + GUID).digest('base64');
    const proto = res.headers['sec-websocket-protocol'] || '';
    if (res.headers['sec-websocket-accept'] !== expect || (proto && !list.includes(proto))) {
      socket.destroy();
      return this.failed(new Error('Bad handshake.'), 1006);
    }
    this.socket = socket;
    this.protocol = proto;
    this.readyState = 1;
    socket.setNoDelay(true);
    socket.on('data', chunk => { this.buffer = Buffer.concat([this.buffer, chunk]); this.parse(); });
    socket.on('error', error => this.onerror?.({error, message: error.message}));
    socket.on('close', () => this.emitClose(1006, ''));
    this.onopen?.({});
    if (head && head.length) { this.buffer = Buffer.from(head); this.parse(); }
  }

  failed(error, code) {
    if (this.readyState === 3) return;
    this.onerror?.({error, message: error.message});
    this.emitClose(code, error.message);
  }

  parse() {
    for (;;) {
      const b = this.buffer;
      if (b.length < 2) return;
      const fin = (b[0] & 0x80) !== 0, opcode = b[0] & 0x0f;
      let len = b[1] & 0x7f, offset = 2;
      if (len === 126) { if (b.length < 4) return; len = b.readUInt16BE(2); offset = 4; }
      else if (len === 127) { if (b.length < 10) return; const big = b.readBigUInt64BE(2); if (big > BigInt(MAX_MESSAGE)) return this.close(1009); len = Number(big); offset = 10; }
      if (b.length < offset + len) return;
      const payload = b.subarray(offset, offset + len);
      this.buffer = b.subarray(offset + len);
      if (opcode === 9) { this.write(10, payload); continue; }
      if (opcode === 10) continue;
      if (opcode === 8) {
        const code = payload.length >= 2 ? payload.readUInt16BE(0) : 1005;
        const reason = payload.length > 2 ? payload.subarray(2).toString('utf8') : '';
        if (this.readyState === 1) this.write(8, payload.subarray(0, 2));
        this.readyState = 2;
        this.socket.end();
        return this.emitClose(code, reason);
      }
      if (opcode === 1) { if (fin) this.deliver(payload); else this.parts = [Buffer.from(payload)]; continue; }
      if (opcode === 0 && this.parts) {
        this.parts.push(Buffer.from(payload));
        if (fin) { const whole = Buffer.concat(this.parts); this.parts = null; this.deliver(whole); }
        continue;
      }
      return this.close(1002, 'Unexpected frame.');
    }
  }

  deliver(payload) { this.onmessage?.({data: payload.toString('utf8')}); }

  write(opcode, payload) {
    if (!this.socket || this.socket.destroyed) return;
    this.socket.write(frame(opcode, payload));
  }

  send(text) {
    if (this.readyState !== 1) throw new Error('WebSocket is not open.');
    this.write(1, Buffer.from(String(text), 'utf8'));
  }

  close(code = 1000, reason = '') {
    if (this.readyState >= 2) return;
    if (this.readyState === 0) { this.req.destroy(); return this.emitClose(code, reason); }
    const r = Buffer.from(String(reason), 'utf8').subarray(0, 123);
    const p = Buffer.alloc(2 + r.length); p.writeUInt16BE(code, 0); r.copy(p, 2);
    this.write(8, p);
    this.readyState = 2;
    const timer = setTimeout(() => this.socket?.destroy(), 1000);
    timer.unref?.();
  }

  emitClose(code, reason) {
    if (this.closedEmitted) return;
    this.closedEmitted = true;
    this.readyState = 3;
    this.onclose?.({code, reason, wasClean: code !== 1006});
  }
}

module.exports = {MiniWebSocket};
