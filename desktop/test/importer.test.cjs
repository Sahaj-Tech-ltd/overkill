'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { scan, apply, _internal } = require('../src/importer.cjs');

function tmp(t) {
  const d = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-importer-'));
  t.after(() => fs.rmSync(d, { recursive: true, force: true }));
  return d;
}

function put(p, text) {
  fs.mkdirSync(path.dirname(p), { recursive: true });
  fs.writeFileSync(p, text);
}

function skill(dir, name, body = 'Do the thing.') {
  put(path.join(dir, 'SKILL.md'), `---\nname: ${name}\ndescription: test\n---\n${body}\n`);
}

function buildHome(root) {
  const home = path.join(root, 'home');
  // Hermes
  put(path.join(home, '.hermes', 'SOUL.md'), 'I am Hermes, calm and precise.');
  put(path.join(home, '.hermes', 'memories', 'MEMORY.md'), '- user prefers tabs');
  put(path.join(home, '.hermes', 'memories', 'USER.md'), 'Name: Test User');
  skill(path.join(home, '.hermes', 'skills', 'social', 'video-to-tweet'), 'video-to-tweet');
  // OpenClaw (+ legacy)
  put(path.join(home, '.openclaw', 'workspace', 'SOUL.md'), 'Claw persona: playful.');
  put(path.join(home, '.openclaw', 'workspace', 'AGENTS.md'), 'Always run tests.');
  put(path.join(home, '.openclaw', 'workspace', 'MEMORY.md'), 'Long-term claw memory.');
  skill(path.join(home, '.openclaw', 'workspace', 'skills', 'claw-skill'), 'claw-skill');
  put(path.join(home, '.clawdbot', 'USER.md'), 'Legacy user file.');
  // Claude Code
  put(path.join(home, '.claude', 'CLAUDE.md'), 'Global claude rules.');
  skill(path.join(home, '.claude', 'skills', 'shared-skill'), 'shared-skill');
  put(path.join(home, '.claude', 'skills', 'shared-skill', 'scripts', 'run.sh'), 'echo hi');
  // Codex
  put(path.join(home, '.codex', 'AGENTS.md'), 'Codex agent rules.');
  skill(path.join(home, '.codex', 'skills', 'codex-skill'), 'codex-skill');
  // Cursor
  put(path.join(home, '.cursor', 'rules', 'style.mdc'), '---\nalwaysApply: true\n---\nUse 2 spaces.');
  put(path.join(home, '.cursor', 'rules', 'ignore.txt'), 'not a rule');
  return home;
}

function allItems(res) { return res.sources.flatMap((s) => s.items.map((i) => ({ ...i, source: s.id }))); }

function listFiles(dir) {
  const out = [];
  const walk = (d) => {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) walk(p); else out.push(p);
    }
  };
  walk(dir);
  return out.sort();
}

test('scan detects every source with kinds and targets', (t) => {
  const root = tmp(t);
  const home = buildHome(root);
  const ok = path.join(root, 'overkill');
  const res = scan({ home, overkillHome: ok });
  assert.deepEqual(res.sources.map((s) => s.id).sort(), ['claude', 'codex', 'cursor', 'hermes', 'openclaw']);
  const items = allItems(res);
  const find = (src, kind, base) => items.find((i) => i.source === src && i.kind === kind && path.basename(i.path) === base);

  const hp = find('hermes', 'persona', 'SOUL.md');
  assert.ok(hp);
  assert.equal(hp.target, path.join(ok, 'memories', 'soul.md'));
  assert.equal(hp.conflict, false);
  assert.match(hp.preview, /Hermes/);

  assert.equal(find('hermes', 'memory', 'MEMORY.md').target, path.join(ok, 'memories', 'imported', 'hermes-memories-MEMORY.md'));
  assert.ok(find('hermes', 'memory', 'USER.md'));
  const hs = find('hermes', 'skill', 'video-to-tweet');
  assert.equal(hs.target, path.join(ok, 'skills', 'video-to-tweet'));
  assert.equal(hs.title, 'video-to-tweet');

  assert.ok(find('openclaw', 'persona', 'SOUL.md'));
  assert.equal(find('openclaw', 'rules', 'AGENTS.md').target, path.join(ok, 'memories', 'imported', 'openclaw-rules-AGENTS.md'));
  assert.equal(find('openclaw', 'memory', 'USER.md').target, path.join(ok, 'memories', 'imported', 'clawdbot-USER.md'));
  assert.ok(find('openclaw', 'skill', 'claw-skill'));

  assert.equal(find('claude', 'rules', 'CLAUDE.md').target, path.join(ok, 'memories', 'imported', 'claude-rules-CLAUDE.md'));
  assert.ok(find('claude', 'skill', 'shared-skill').bytes > 0);
  assert.equal(find('codex', 'rules', 'AGENTS.md').target, path.join(ok, 'memories', 'imported', 'codex-rules-AGENTS.md'));
  assert.ok(find('codex', 'skill', 'codex-skill'));

  const cursorItems = items.filter((i) => i.source === 'cursor');
  assert.equal(cursorItems.length, 1);
  assert.equal(cursorItems[0].target, path.join(ok, 'memories', 'imported', 'cursor-rules-rules-style.md'));

  // ids are stable across scans
  const again = allItems(scan({ home, overkillHome: ok })).map((i) => i.id).sort();
  assert.deepEqual(again, items.map((i) => i.id).sort());
  // scan never writes
  assert.equal(fs.existsSync(ok), false);
});

test('scan tolerates an empty home', (t) => {
  const root = tmp(t);
  const res = scan({ home: path.join(root, 'nohome'), overkillHome: path.join(root, 'ok') });
  assert.deepEqual(res.sources, []);
});

test('apply imports, appends persona once, refuses overwrite, flags conflicts', (t) => {
  const root = tmp(t);
  const home = buildHome(root);
  const ok = path.join(root, 'overkill');
  put(path.join(ok, 'memories', 'soul.md'), '# My Soul\nExisting content.');
  put(path.join(ok, 'skills', 'codex-skill', 'SKILL.md'), 'mine');

  const before = scan({ home, overkillHome: ok });
  const items = allItems(before);
  const codexSkill = items.find((i) => i.source === 'codex' && i.kind === 'skill');
  assert.equal(codexSkill.conflict, true);

  const ids = items.map((i) => i.id);
  const r1 = apply({ items: [...ids, 'bogus:id'], home, overkillHome: ok });

  const soul = fs.readFileSync(path.join(ok, 'memories', 'soul.md'), 'utf8');
  assert.ok(soul.startsWith('# My Soul\nExisting content.'));
  assert.match(soul, /## Imported from Hermes Agent\n\nI am Hermes, calm and precise\./);
  assert.match(soul, /## Imported from OpenClaw\n\nClaw persona: playful\./);

  assert.ok(fs.existsSync(path.join(ok, 'skills', 'video-to-tweet', 'SKILL.md')));
  assert.equal(fs.readFileSync(path.join(ok, 'skills', 'shared-skill', 'scripts', 'run.sh'), 'utf8'), 'echo hi');
  assert.equal(fs.readFileSync(path.join(ok, 'skills', 'codex-skill', 'SKILL.md'), 'utf8'), 'mine');
  assert.ok(r1.skipped.some((s) => s.id === codexSkill.id && /exists/.test(s.reason)));
  assert.ok(r1.skipped.some((s) => s.id === 'bogus:id' && s.reason === 'unknown item'));

  const rules = fs.readFileSync(path.join(ok, 'memories', 'imported', 'claude-rules-CLAUDE.md'), 'utf8');
  assert.match(rules, /Global claude rules\./);

  // second apply: nothing new, persona not duplicated
  const r2 = apply({ items: ids, home, overkillHome: ok });
  assert.equal(r2.imported.length, 0);
  const soul2 = fs.readFileSync(path.join(ok, 'memories', 'soul.md'), 'utf8');
  assert.equal(soul2, soul);
  assert.equal(soul2.split('## Imported from Hermes Agent').length, 2);

  // scan now reports conflicts for already-imported things
  const after = allItems(scan({ home, overkillHome: ok }));
  for (const i of after) assert.equal(i.conflict, true, `${i.id} should be conflict`);

  // no temp files left behind, and every written file lives in overkillHome
  for (const f of listFiles(ok)) {
    assert.ok(!/\.tmp-|\.import-/.test(f), `leftover ${f}`);
    assert.ok(path.relative(ok, f).split(path.sep)[0] !== '..');
  }
  // sources untouched
  assert.equal(fs.readFileSync(path.join(home, '.hermes', 'SOUL.md'), 'utf8'), 'I am Hermes, calm and precise.');
});

test('apply never writes outside overkillHome', (t) => {
  const root = tmp(t);
  const home = buildHome(root);
  const ok = path.join(root, 'overkill');
  const snapshot = listFiles(root);
  apply({ items: allItems(scan({ home, overkillHome: ok })).map((i) => i.id), home, overkillHome: ok });
  const added = listFiles(root).filter((f) => !snapshot.includes(f));
  assert.ok(added.length > 0);
  for (const f of added) assert.ok(f.startsWith(ok + path.sep), `wrote outside: ${f}`);
  assert.throws(() => _internal.assertConfined(ok, path.join(ok, '..', 'evil.md')));
  assert.throws(() => _internal.assertConfined(ok, ok));
});

test('oversize skill is skipped; oversize files are not listed', (t) => {
  const root = tmp(t);
  const home = path.join(root, 'home');
  const ok = path.join(root, 'overkill');
  const big = path.join(home, '.claude', 'skills', 'big');
  skill(big, 'big');
  for (let i = 0; i < 205; i++) put(path.join(big, 'f', `${i}.txt`), 'x');
  put(path.join(home, '.claude', 'CLAUDE.md'), 'x'.repeat(_internal.MAX_FILE_BYTES + 10));
  const items = allItems(scan({ home, overkillHome: ok }));
  assert.equal(items.filter((i) => i.kind === 'rules').length, 0);
  const s = items.find((i) => i.kind === 'skill');
  const r = apply({ items: [s.id], home, overkillHome: ok });
  assert.equal(r.imported.length, 0);
  assert.match(r.skipped[0].reason, /exceeds limits/);
  assert.equal(fs.existsSync(path.join(ok, 'skills', 'big')), false);
});

test('directory links (junctions) inside skills are ignored', (t) => {
  const root = tmp(t);
  const home = path.join(root, 'home');
  const ok = path.join(root, 'overkill');
  const dir = path.join(home, '.claude', 'skills', 'junky');
  skill(dir, 'junky');
  const outside = path.join(root, 'outside');
  put(path.join(outside, 'secret.txt'), 'top secret');
  try {
    fs.symlinkSync(outside, path.join(dir, 'linked'), 'junction');
  } catch (err) {
    if (err.code === 'EPERM' || err.code === 'EACCES') { t.skip('links not permitted'); return; }
    throw err;
  }
  const s = allItems(scan({ home, overkillHome: ok })).find((i) => i.kind === 'skill');
  const r = apply({ items: [s.id], home, overkillHome: ok });
  assert.equal(r.imported.length, 1);
  assert.equal(r.imported[0].symlinksSkipped, 1);
  assert.equal(fs.existsSync(path.join(ok, 'skills', 'junky', 'linked')), false);
});

test('symlinks inside skills are ignored', (t) => {
  const root = tmp(t);
  const home = path.join(root, 'home');
  const ok = path.join(root, 'overkill');
  const dir = path.join(home, '.claude', 'skills', 'linky');
  skill(dir, 'linky');
  const secret = path.join(root, 'secret.txt');
  put(secret, 'top secret');
  try {
    fs.symlinkSync(secret, path.join(dir, 'leak.txt'), 'file');
  } catch (err) {
    if (err.code === 'EPERM' || err.code === 'EACCES') { t.skip('symlinks not permitted'); return; }
    throw err;
  }
  const s = allItems(scan({ home, overkillHome: ok })).find((i) => i.kind === 'skill');
  const r = apply({ items: [s.id], home, overkillHome: ok });
  assert.equal(r.imported.length, 1);
  assert.equal(r.imported[0].symlinksSkipped, 1);
  assert.ok(fs.existsSync(path.join(ok, 'skills', 'linky', 'SKILL.md')));
  assert.equal(fs.existsSync(path.join(ok, 'skills', 'linky', 'leak.txt')), false);
});
