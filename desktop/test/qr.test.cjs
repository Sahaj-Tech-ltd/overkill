'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const qr = require('../src/qr.cjs');

// The matrix as rsc.io/qr prints it: rows of 1/0, each ended by "|".
const flat = code => code.modules.map(row => row.map(v => (v ? '1' : '0')).join('')).join('|') + '|';
const sha = text => crypto.createHash('sha256').update(text).digest('hex');

test('matches rsc.io/qr bit for bit (level M, fixed mask)', () => {
  // Expected hashes were produced by rsc.io/qr/coding (NewPlan(v, M, mask).Encode)
  // for the same text, version and mask.
  const hi = qr.encode('hi', {mask: 2});
  assert.equal(hi.version, 1);
  assert.equal(sha(flat(hi)), '28621a5c44f71cb506b6fdf5d8c47399af887ad3cfc875b26bafaac7294d6e30');
  const link = qr.encode('http://192.168.1.44:47823/#t=Zx9aB_cD-eF0gH1iJ2kL3mN4oP5qR6sT7uV8wX9yZ0a', {mask: 6});
  assert.equal(link.version, 5);
  assert.equal(sha(flat(link)), '49dc4904f8655803d22cff9ffd4bcc138c9fbefe6fe38bc10a74e33b1cb8521f');
});

test('finder patterns, timing, size and the dark module are where the standard puts them', () => {
  for (const text of ['x', 'y'.repeat(120), 'z'.repeat(400)]) {
    const c = qr.encode(text);
    assert.equal(c.size, c.version * 4 + 17);
    assert.equal(c.modules.length, c.size);
    for (const [cx, cy] of [[3, 3], [c.size - 4, 3], [3, c.size - 4]]) {
      assert.equal(c.modules[cy][cx], true, 'finder centre');
      assert.equal(c.modules[cy - 2][cx], false, 'finder light ring');
      assert.equal(c.modules[cy - 3][cx], true, 'finder dark ring');
    }
    for (let i = 8; i < c.size - 8; i++) assert.equal(c.modules[6][i], i % 2 === 0, 'timing row');
    assert.equal(c.modules[c.size - 8][8], true, 'dark module');
  }
});

test('picks the smallest version that fits, refuses what does not, rows() is IPC-safe', () => {
  assert.equal(qr.encode('a'.repeat(14)).version, 1);
  assert.equal(qr.encode('a'.repeat(15)).version, 2);
  assert.equal(qr.encode('a'.repeat(666)).version, 20);
  assert.equal(qr.encode('a'.repeat(667)), null);
  assert.equal(qr.rows('a'.repeat(667)), null);
  const rows = qr.rows('http://127.0.0.1:1/#t=abc');
  assert.ok(rows.every(r => /^[01]+$/.test(r) && r.length === rows.length));
});
