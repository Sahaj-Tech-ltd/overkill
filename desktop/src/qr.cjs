'use strict';
// A small QR code encoder (ISO/IEC 18004) for the phone pairing link: byte
// mode, error correction level M, versions 1-20 (up to 666 bytes), automatic
// mask choice. No dependencies; the output is a square matrix of booleans
// (true = dark) that the renderer draws as SVG.

// Versions 1-20 at level M: total codewords, error-correction blocks,
// error-correction codewords per block.
const VERSIONS = [null,
  [26, 1, 10], [44, 1, 16], [70, 1, 26], [100, 2, 18], [134, 2, 24],
  [172, 4, 16], [196, 4, 18], [242, 4, 22], [292, 5, 22], [346, 5, 26],
  [404, 5, 30], [466, 8, 22], [532, 9, 22], [581, 9, 24], [655, 10, 24],
  [733, 10, 28], [815, 11, 28], [901, 13, 26], [991, 14, 26], [1085, 16, 26]];
const MAX_VERSION = VERSIONS.length - 1;
// Level M in the format information.
const LEVEL_M_BITS = 0;

// ---------------------------------------------------------------- GF(256) --
const EXP = new Uint8Array(512), LOG = new Uint8Array(256);
{
  let x = 1;
  for (let i = 0; i < 255; i++) { EXP[i] = x; LOG[x] = i; x <<= 1; if (x & 0x100) x ^= 0x11d; }
  for (let i = 255; i < 512; i++) EXP[i] = EXP[i - 255];
}
const mul = (a, b) => (a && b ? EXP[LOG[a] + LOG[b]] : 0);

function generator(degree) {
  let poly = [1];
  for (let i = 0; i < degree; i++) {
    const next = new Array(poly.length + 1).fill(0);
    for (let j = 0; j < poly.length; j++) { next[j] ^= poly[j]; next[j + 1] ^= mul(poly[j], EXP[i]); }
    poly = next;
  }
  return poly;
}

function ecc(data, degree) {
  const gen = generator(degree), rem = new Array(degree).fill(0);
  for (const byte of data) {
    const factor = byte ^ rem[0];
    rem.shift(); rem.push(0);
    for (let i = 0; i < degree; i++) rem[i] ^= mul(gen[i + 1], factor);
  }
  return rem;
}

// ------------------------------------------------------------- codewords --
function dataCapacity(version) { const [total, blocks, check] = VERSIONS[version]; return total - blocks * check; }

function codewords(bytes, version) {
  const capacity = dataCapacity(version);
  const bits = [];
  const put = (value, n) => { for (let i = n - 1; i >= 0; i--) bits.push((value >>> i) & 1); };
  put(0b0100, 4);
  put(bytes.length, version <= 9 ? 8 : 16);
  for (const b of bytes) put(b, 8);
  put(0, Math.min(4, capacity * 8 - bits.length));
  while (bits.length % 8) bits.push(0);
  const data = [];
  for (let i = 0; i < bits.length; i += 8) data.push(bits.slice(i, i + 8).reduce((a, b) => (a << 1) | b, 0));
  for (let pad = 0xec; data.length < capacity; pad ^= 0xec ^ 0x11) data.push(pad);

  const [, blocks, check] = VERSIONS[version];
  const short = Math.floor(capacity / blocks), longBlocks = capacity % blocks;
  const dataBlocks = [], eccBlocks = [];
  for (let b = 0, at = 0; b < blocks; b++) {
    const len = short + (b >= blocks - longBlocks ? 1 : 0);
    const block = data.slice(at, at + len); at += len;
    dataBlocks.push(block); eccBlocks.push(ecc(block, check));
  }
  const out = [];
  for (let i = 0; i <= short; i++) for (const block of dataBlocks) if (i < block.length) out.push(block[i]);
  for (let i = 0; i < check; i++) for (const block of eccBlocks) out.push(block[i]);
  return out;
}

// ---------------------------------------------------------------- matrix --
function alignmentPositions(version) {
  if (version === 1) return [];
  const count = Math.floor(version / 7) + 2, size = version * 4 + 17;
  const step = version === 32 ? 26 : Math.ceil((size - 13) / (count * 2 - 2)) * 2;
  const out = [6];
  for (let pos = size - 7; out.length < count; pos -= step) out.splice(1, 0, pos);
  return out;
}

function bch(value, poly, polyBits) {
  let rem = value << (polyBits - 1);
  for (let bit = 31; bit >= polyBits - 1; bit--) if ((rem >>> bit) & 1) rem ^= poly << (bit - polyBits + 1);
  return rem;
}

function blank(version) {
  const size = version * 4 + 17;
  const modules = Array.from({length: size}, () => new Array(size).fill(false));
  const fixed = Array.from({length: size}, () => new Array(size).fill(false));
  const set = (x, y, dark) => { modules[y][x] = dark; fixed[y][x] = true; };
  for (let i = 0; i < size; i++) { set(6, i, i % 2 === 0); set(i, 6, i % 2 === 0); }
  const finder = (cx, cy) => {
    for (let dy = -4; dy <= 4; dy++) for (let dx = -4; dx <= 4; dx++) {
      const x = cx + dx, y = cy + dy;
      if (x < 0 || y < 0 || x >= size || y >= size) continue;
      const d = Math.max(Math.abs(dx), Math.abs(dy));
      set(x, y, d !== 2 && d !== 4);
    }
  };
  finder(3, 3); finder(size - 4, 3); finder(3, size - 4);
  const align = alignmentPositions(version), last = align.length - 1;
  for (let i = 0; i < align.length; i++) for (let j = 0; j < align.length; j++) {
    if ((i === 0 && j === 0) || (i === 0 && j === last) || (i === last && j === 0)) continue;
    for (let dy = -2; dy <= 2; dy++) for (let dx = -2; dx <= 2; dx++) set(align[i] + dx, align[j] + dy, Math.max(Math.abs(dx), Math.abs(dy)) !== 1);
  }
  // Reserve the format areas (drawn per mask) and the dark module.
  for (let i = 0; i < 9; i++) { fixed[8][i] = true; fixed[i][8] = true; }
  for (let i = 0; i < 8; i++) { fixed[8][size - 1 - i] = true; fixed[size - 1 - i][8] = true; }
  set(8, size - 8, true);
  if (version >= 7) {
    const bits = (version << 12) | bch(version, 0x1f25, 13);
    for (let i = 0; i < 18; i++) {
      const dark = ((bits >>> i) & 1) === 1, a = size - 11 + (i % 3), b = Math.floor(i / 3);
      set(a, b, dark); set(b, a, dark);
    }
  }
  return {size, modules, fixed};
}

function placeData(m, data) {
  let bit = 0;
  for (let right = m.size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5;
    const upward = ((right + 1) & 2) === 0;
    for (let vert = 0; vert < m.size; vert++) {
      const y = upward ? m.size - 1 - vert : vert;
      for (let j = 0; j < 2; j++) {
        const x = right - j;
        if (m.fixed[y][x]) continue;
        m.modules[y][x] = bit < data.length * 8 && ((data[bit >>> 3] >>> (7 - (bit & 7))) & 1) === 1;
        bit++;
      }
    }
  }
}

const MASKS = [
  (x, y) => (x + y) % 2 === 0,
  (x, y) => y % 2 === 0,
  x => x % 3 === 0,
  (x, y) => (x + y) % 3 === 0,
  (x, y) => (Math.floor(x / 3) + Math.floor(y / 2)) % 2 === 0,
  (x, y) => ((x * y) % 2) + ((x * y) % 3) === 0,
  (x, y) => (((x * y) % 2) + ((x * y) % 3)) % 2 === 0,
  (x, y) => (((x + y) % 2) + ((x * y) % 3)) % 2 === 0,
];

function masked(m, mask) {
  const out = m.modules.map((row, y) => row.map((dark, x) => (m.fixed[y][x] ? dark : dark !== MASKS[mask](x, y))));
  const data = (LEVEL_M_BITS << 3) | mask;
  const bits = ((data << 10) | bch(data, 0x537, 11)) ^ 0x5412;
  const bitAt = i => ((bits >>> i) & 1) === 1, size = m.size;
  for (let i = 0; i <= 5; i++) out[i][8] = bitAt(i);
  out[7][8] = bitAt(6); out[8][8] = bitAt(7); out[8][7] = bitAt(8);
  for (let i = 9; i < 15; i++) out[8][14 - i] = bitAt(i);
  for (let i = 0; i < 8; i++) out[8][size - 1 - i] = bitAt(i);
  for (let i = 8; i < 15; i++) out[size - 15 + i][8] = bitAt(i);
  out[size - 8][8] = true;
  return out;
}

// The standard penalty score (N1 runs, N2 blocks, N3 finder-like patterns,
// N4 dark balance); the lowest-scoring mask is used.
function penalty(grid) {
  const size = grid.length;
  let score = 0, dark = 0;
  const lines = [];
  for (let i = 0; i < size; i++) { lines.push(grid[i]); lines.push(grid.map(row => row[i])); }
  for (const line of lines) {
    let run = 1;
    for (let i = 1; i <= size; i++) {
      if (i < size && line[i] === line[i - 1]) { run++; continue; }
      if (run >= 5) score += run - 2;
      run = 1;
    }
    const text = line.map(v => (v ? '1' : '0')).join('');
    for (let at = text.indexOf('1011101'); at >= 0; at = text.indexOf('1011101', at + 1)) {
      const before = text.slice(Math.max(0, at - 4), at), after = text.slice(at + 7, at + 11);
      if ((at >= 4 && before === '0000') || (at + 11 <= size && after === '0000')) score += 40;
    }
  }
  for (let y = 0; y < size; y++) for (let x = 0; x < size; x++) {
    if (grid[y][x]) dark++;
    if (x < size - 1 && y < size - 1 && grid[y][x] === grid[y][x + 1] && grid[y][x] === grid[y + 1][x] && grid[y][x] === grid[y + 1][x + 1]) score += 3;
  }
  return score + Math.floor(Math.abs(dark * 20 - size * size * 10) / (size * size)) * 10;
}

// encode(text) → {version, mask, size, modules} or null when the text is
// longer than version 20 holds. options.mask forces a mask (tests).
function encode(text, options = {}) {
  const bytes = [...Buffer.from(String(text), 'utf8')];
  let version = 1;
  while (version <= MAX_VERSION && 4 + (version <= 9 ? 8 : 16) + bytes.length * 8 > dataCapacity(version) * 8) version++;
  if (version > MAX_VERSION) return null;
  const m = blank(version);
  placeData(m, codewords(bytes, version));
  let best = null;
  for (let mask = 0; mask < 8; mask++) {
    if (options.mask !== undefined && mask !== options.mask) continue;
    const grid = masked(m, mask), score = penalty(grid);
    if (!best || score < best.score) best = {mask, score, grid};
  }
  return {version, mask: best.mask, size: m.size, modules: best.grid};
}

// rows(text) → the matrix as strings of "1" (dark) and "0", for IPC.
function rows(text) {
  const code = encode(text);
  return code ? code.modules.map(row => row.map(v => (v ? '1' : '0')).join('')) : null;
}

module.exports = {encode, rows, MAX_VERSION};
