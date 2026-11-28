'use strict';
// Every script and stylesheet index.html loads must be in main.cjs's
// isBundledURL allowlist, or the main window cancels the request and the
// feature behind it silently never loads (codeintel-panel.js did).
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

test('index.html assets are all in the bundled-file allowlist', () => {
  const src = path.join(__dirname, '..', 'src');
  const html = fs.readFileSync(path.join(src, 'index.html'), 'utf8');
  const main = fs.readFileSync(path.join(src, 'main.cjs'), 'utf8');
  const list = /const isBundledURL = allowLocalFiles\(\[([^\]]*)\]/.exec(main);
  assert.ok(list, 'isBundledURL allowlist found in main.cjs');
  const allowed = new Set([...list[1].matchAll(/'([^']+)'/g)].map(m => m[1]));
  const assets = [...html.matchAll(/(?:src|href)="([^":#?]+\.(?:js|css))"/g)].map(m => m[1]);
  assert.ok(assets.length > 10);
  for (const asset of assets) {
    assert.ok(allowed.has(asset), `${asset} is loaded by index.html but missing from isBundledURL`);
    assert.ok(fs.existsSync(path.join(src, asset)), `${asset} exists`);
  }
});
