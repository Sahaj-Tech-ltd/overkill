const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {pathToFileURL} = require('node:url');
const {allowLocalFiles} = require('../src/local-files.cjs');
test('local request whitelist accepts exact existing files and rejects other resources and URL suffixes', t => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'Overkill Files '));
  t.after(() => fs.rmSync(root, {recursive:true, force:true}));
  const file = path.join(root, 'index.html'); fs.writeFileSync(file, 'fixture');
  const other = path.join(root, 'other.html'); fs.writeFileSync(other, 'other');
  const allow = allowLocalFiles([file]); const url = pathToFileURL(file).href;
  assert.equal(allow(url), true);
  for (const denied of [pathToFileURL(other).href,url+'?query',url+'#fragment','https://example.com/','file://example.com/index.html','not a URL']) assert.equal(allow(denied), false, denied);
});
test('Windows aliases use canonical file identity without permitting sibling files', () => {
  const original = path.resolve('App/index.html');
  const short = path.resolve('Short/index.html');
  const differentCase = path.resolve('Case/index.html');
  const allow = allowLocalFiles([original], {platform:'win32',realpath(file) {
    if (file === original || file === short) return 'C:/Long App/index.html';
    if (file === differentCase) return 'c:/long app/INDEX.HTML';
    return 'C:/Long App/other.html';
  }});
  assert.equal(allow(pathToFileURL(short).href), true);
  assert.equal(allow(pathToFileURL(differentCase).href), true);
  assert.equal(allow(pathToFileURL(path.resolve('Short/other.html')).href), false);
});
test('every local script and stylesheet index.html loads is on the main-process allowlist', () => {
  const dir = path.join(__dirname, '..', 'src');
  const html = fs.readFileSync(path.join(dir, 'index.html'), 'utf8');
  const main = fs.readFileSync(path.join(dir, 'main.cjs'), 'utf8');
  const list = main.match(/const isBundledURL = allowLocalFiles\(\[([^\]]*)\]/);
  assert.ok(list, 'isBundledURL allowlist not found in main.cjs');
  const allowed = new Set([...list[1].matchAll(/'([^']+)'/g)].map(m => m[1]));
  const loaded = [...html.matchAll(/<(?:script[^>]*\ssrc|link[^>]*\shref)="([^"]+)"/g)].map(m => m[1]).filter(ref => !/^[a-z][a-z0-9+.-]*:/i.test(ref));
  assert.ok(loaded.length > 10, 'expected index.html to load local assets');
  for (const ref of loaded) assert.ok(allowed.has(ref), ref + ' is loaded by index.html but blocked by main.cjs');
});
