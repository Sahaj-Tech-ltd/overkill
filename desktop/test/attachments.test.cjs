'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {saveImage, imageType} = require('../src/attachments.cjs');

const PNG = Buffer.from('89504e470d0a1a0a0000000d49484452', 'hex');
test('image type comes from the bytes, not the name', () => {
  assert.equal(imageType(PNG), 'png');
  assert.equal(imageType(Buffer.from('ffd8ffe000104a46', 'hex')), 'jpg');
  assert.equal(imageType(Buffer.from('GIF89a......', 'latin1')), 'gif');
  assert.equal(imageType(Buffer.concat([Buffer.from('RIFF'), Buffer.alloc(4), Buffer.from('WEBPVP8 ')])), 'webp');
  assert.equal(imageType(Buffer.from('<svg onload=alert(1)>')), null);
  assert.equal(imageType(Buffer.from('MZ\x90\x00')), null);
});

test('saved images get a fresh name in the attachments folder', async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-attach-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const saved = await saveImage(dir, {name: '../../evil.exe', data: new Uint8Array(PNG)}, {preview: () => 'data:image/png;base64,x'});
  assert.equal(path.dirname(saved.path), dir);
  assert.match(path.basename(saved.path), /^paste-\d+-[0-9a-f]{12}\.png$/);
  assert.deepEqual(fs.readFileSync(saved.path), PNG);
  assert.equal(saved.name, '../../evil.exe', 'the name is only a label');
  assert.equal(saved.preview, 'data:image/png;base64,x');
  await assert.rejects(saveImage(dir, {name: 'x.png', data: Buffer.from('not an image')}), /Only PNG, JPEG, GIF and WebP/);
  await assert.rejects(saveImage(dir, {name: 'x.png', data: Buffer.alloc(0)}), /empty/);
  await assert.rejects(saveImage(dir, {name: 'x.png', data: Buffer.concat([PNG, Buffer.alloc(10 * 1024 * 1024)])}), /under 10 MB/);
  await assert.rejects(saveImage(dir, {name: 'x.png', data: 'iVBORw0KGgo='}), /Invalid image data/);
});
