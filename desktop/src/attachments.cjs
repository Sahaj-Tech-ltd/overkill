'use strict';
// Images pasted, dropped or picked in the composer. The bytes arrive from the
// renderer; the type is decided by the file's own signature, never by its name,
// and the file is written under a fresh random name in the attachments folder
// (the only place the agent hub accepts images from).
const crypto = require('node:crypto');
const fsp = require('node:fs/promises');
const path = require('node:path');

const MAX_BYTES = 10 * 1024 * 1024;
function imageType(bytes) {
  const b = bytes;
  if (b.length > 8 && b[0] === 0x89 && b[1] === 0x50 && b[2] === 0x4e && b[3] === 0x47 && b[4] === 0x0d && b[5] === 0x0a && b[6] === 0x1a && b[7] === 0x0a) return 'png';
  if (b.length > 3 && b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff) return 'jpg';
  if (b.length > 6 && b.subarray(0, 6).toString('latin1').match(/^GIF8[79]a$/)) return 'gif';
  if (b.length > 12 && b.subarray(0, 4).toString('latin1') === 'RIFF' && b.subarray(8, 12).toString('latin1') === 'WEBP') return 'webp';
  return null;
}
function toBuffer(data) {
  if (Buffer.isBuffer(data)) return data;
  if (data instanceof Uint8Array) return Buffer.from(data.buffer, data.byteOffset, data.byteLength);
  if (data instanceof ArrayBuffer) return Buffer.from(data);
  throw new Error('Invalid image data.');
}
async function saveImage(dir, input, {preview} = {}) {
  const bytes = toBuffer(input?.data);
  if (!bytes.length) throw new Error('That image is empty.');
  if (bytes.length > MAX_BYTES) throw new Error('Images must be under 10 MB.');
  const type = imageType(bytes);
  if (!type) throw new Error('Only PNG, JPEG, GIF and WebP images can be attached.');
  await fsp.mkdir(dir, {recursive: true, mode: 0o700});
  const file = path.join(dir, `paste-${Date.now()}-${crypto.randomBytes(6).toString('hex')}.${type}`);
  await fsp.writeFile(file, bytes, {mode: 0o600, flag: 'wx'});
  const name = String(input?.name || '').replace(/[\u0000-\u001f]/g, '').slice(0, 120) || `Image.${type}`;
  return {path: file, name, size: bytes.length, preview: preview ? preview(bytes) : ''};
}

module.exports = {saveImage, imageType, MAX_BYTES};
