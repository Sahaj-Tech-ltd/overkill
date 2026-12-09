'use strict';
// Import memories, persona, rules and skills from other agent harnesses
// (Hermes Agent, OpenClaw, Claude Code, Codex, Cursor) into Overkill.
//
// Sources are strictly read-only. Every write lands inside overkillHome,
// is staged as a temp file/dir and renamed into place, and never
// overwrites an existing imported file or skill.

const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const crypto = require('node:crypto');

const MAX_FILE_BYTES = 1024 * 1024; // per source file read
const MAX_SKILL_BYTES = 2 * 1024 * 1024;
const MAX_SKILL_FILES = 200;
const MAX_SKILL_DEPTH = 3; // how deep to look for SKILL.md under a skills dir
const PREVIEW_CHARS = 300;

function defaultOverkillHome(home) {
  if (process.env.OVERKILL_HOME) return path.resolve(process.env.OVERKILL_HOME);
  if (process.platform === 'win32' && process.env.LOCALAPPDATA) {
    return path.join(process.env.LOCALAPPDATA, 'overkill');
  }
  return path.join(home || os.homedir(), '.overkill');
}

function resolveOpts(opts = {}) {
  const home = path.resolve(opts.home || os.homedir());
  const overkillHome = path.resolve(opts.overkillHome || defaultOverkillHome(home));
  return { home, overkillHome };
}

// ---------- read helpers (source side, read-only) ----------

function statSafe(p, follow = true) {
  try { return follow ? fs.statSync(p) : fs.lstatSync(p); } catch { return null; }
}

function isFile(p) { const s = statSafe(p); return !!(s && s.isFile()); }
function isRealDir(p) { const s = statSafe(p, false); return !!(s && s.isDirectory()); }
function isDir(p) { const s = statSafe(p); return !!(s && s.isDirectory()); }

// Read a regular file, capped. Returns null if missing, not a file, or too large.
function readCapped(p, cap = MAX_FILE_BYTES) {
  const s = statSafe(p);
  if (!s || !s.isFile() || s.size > cap) return null;
  let fd;
  try {
    fd = fs.openSync(p, 'r');
    const buf = Buffer.alloc(Math.min(s.size, cap) + 1);
    const n = fs.readSync(fd, buf, 0, buf.length, 0);
    if (n > cap) return null;
    return buf.subarray(0, n).toString('utf8');
  } catch {
    return null;
  } finally {
    if (fd !== undefined) try { fs.closeSync(fd); } catch { /* ignore */ }
  }
}

function listDir(p) {
  try { return fs.readdirSync(p, { withFileTypes: true }); } catch { return []; }
}

// Walk a skill folder: regular files only, symlinks skipped, capped.
function walkSkill(dir) {
  const files = [];
  let bytes = 0;
  let symlinks = 0;
  let overLimit = false;
  const stack = [''];
  while (stack.length) {
    const rel = stack.pop();
    for (const ent of listDir(path.join(dir, rel))) {
      const r = rel ? path.join(rel, ent.name) : ent.name;
      const st = statSafe(path.join(dir, r), false);
      if (!st || st.isSymbolicLink()) { symlinks++; continue; }
      if (st.isDirectory()) { stack.push(r); continue; }
      if (!st.isFile()) continue;
      files.push({ rel: r, size: st.size });
      bytes += st.size;
      if (files.length > MAX_SKILL_FILES || bytes > MAX_SKILL_BYTES) { overLimit = true; }
    }
    if (overLimit) break;
  }
  return { files, bytes, symlinks, overLimit };
}

// Find skill folders (dirs containing SKILL.md) under a skills root.
function findSkills(skillsRoot) {
  const out = [];
  if (!isRealDir(skillsRoot)) return out;
  const visit = (dir, depth) => {
    for (const ent of listDir(dir)) {
      if (!ent.isDirectory() || ent.name.startsWith('.')) continue; // Dirent: symlinks are not isDirectory()
      const p = path.join(dir, ent.name);
      if (!isRealDir(p)) continue;
      const skillMd = path.join(p, 'SKILL.md');
      const st = statSafe(skillMd, false);
      if (st && st.isFile()) out.push(p);
      else if (depth < MAX_SKILL_DEPTH) visit(p, depth + 1);
    }
  };
  visit(skillsRoot, 1);
  return out;
}

function frontmatterName(text) {
  const m = /^---\r?\n([\s\S]*?)\r?\n---/.exec(text || '');
  if (!m) return '';
  const n = /^name:\s*["']?([^"'\r\n]+?)["']?\s*$/m.exec(m[1]);
  return n ? n[1].trim() : '';
}

function safeName(s) {
  const out = String(s || '').replace(/[^A-Za-z0-9._-]+/g, '-').replace(/^[.-]+|-+$/g, '');
  return out.slice(0, 100) || 'item';
}

function preview(text) { return String(text || '').slice(0, PREVIEW_CHARS); }

function relId(home, p) { return path.relative(home, p).split(path.sep).join('/'); }

// ---------- source definitions ----------

const SOURCE_DEFS = [
  {
    id: 'hermes',
    label: 'Hermes Agent',
    roots: ['.hermes'],
    files: [
      ['SOUL.md', 'persona'],
      ['memories/MEMORY.md', 'memory'],
      ['memories/USER.md', 'memory'],
      ['MEMORY.md', 'memory'],
      ['USER.md', 'memory'],
    ],
    skills: ['skills'],
  },
  {
    id: 'openclaw',
    label: 'OpenClaw',
    roots: ['.openclaw', '.clawdbot', '.moltbot'],
    files: [
      ['workspace/SOUL.md', 'persona'],
      ['workspace/USER.md', 'memory'],
      ['workspace/MEMORY.md', 'memory'],
      ['workspace/AGENTS.md', 'rules'],
      ['SOUL.md', 'persona'],
      ['USER.md', 'memory'],
      ['MEMORY.md', 'memory'],
      ['AGENTS.md', 'rules'],
    ],
    skills: ['workspace/skills', 'skills'],
  },
  {
    id: 'claude',
    label: 'Claude Code',
    roots: ['.claude'],
    files: [['CLAUDE.md', 'rules']],
    skills: ['skills'],
  },
  {
    id: 'codex',
    label: 'Codex',
    roots: ['.codex'],
    files: [['AGENTS.md', 'rules']],
    skills: ['skills'],
  },
  {
    id: 'cursor',
    label: 'Cursor',
    roots: ['.cursor'],
    files: [],
    rulesDirs: ['rules'],
    skills: [],
  },
];

// Prefix used in imported filenames: source id, or the legacy root name.
function tagFor(def, rootName) {
  const bare = rootName.replace(/^\./, '');
  return def.roots[0] === rootName ? def.id : bare;
}

function fileTarget(overkillHome, kind, tag, relInRoot) {
  if (kind === 'persona') return path.join(overkillHome, 'memories', 'soul.md');
  const parts = relInRoot.split('/').filter((s) => s && s !== 'workspace');
  let base = parts.join('-').replace(/\.mdc$/i, '.md');
  if (!/\.md$/i.test(base)) base += '.md';
  const name = kind === 'rules' ? `${tag}-rules-${base}` : `${tag}-${base}`;
  return path.join(overkillHome, 'memories', 'imported', safeName(name));
}

function soulContains(overkillHome, text) {
  const soul = readCapped(path.join(overkillHome, 'memories', 'soul.md'), 16 * MAX_FILE_BYTES);
  return !!(soul && text.trim() && soul.includes(text.trim()));
}

// ---------- scan ----------

function scanInternal(opts) {
  const { home, overkillHome } = resolveOpts(opts);
  const sources = [];
  const byId = new Map();

  for (const def of SOURCE_DEFS) {
    const items = [];
    let firstRoot = null;
    const seenPaths = new Set();
    const seenTargets = new Set();

    const addItem = (item, extra) => {
      if (byId.has(item.id)) return;
      items.push(item);
      byId.set(item.id, { ...extra, item, source: def });
    };

    for (const rootName of def.roots) {
      const root = path.join(home, rootName);
      if (!isDir(root)) continue;
      if (!firstRoot) firstRoot = root;
      const tag = tagFor(def, rootName);

      const fileEntries = def.files.map(([rel, kind]) => [rel, kind]);
      for (const rd of def.rulesDirs || []) {
        for (const ent of listDir(path.join(root, rd))) {
          if (/\.(mdc|md)$/i.test(ent.name)) fileEntries.push([`${rd}/${ent.name}`, 'rules']);
        }
      }

      for (const [rel, kind] of fileEntries) {
        const p = path.join(root, ...rel.split('/'));
        if (!isFile(p)) continue;
        let real = p;
        try { real = fs.realpathSync(p); } catch { /* keep p */ }
        if (seenPaths.has(real)) continue;
        const text = readCapped(p);
        if (text === null || !text.trim()) continue;
        seenPaths.add(real);
        let target = fileTarget(overkillHome, kind, tag, rel);
        if (kind !== 'persona' && seenTargets.has(target)) continue;
        seenTargets.add(target);
        const conflict = kind === 'persona'
          ? soulContains(overkillHome, text)
          : fs.existsSync(target);
        addItem({
          id: `${def.id}:${kind}:${relId(home, p)}`,
          kind,
          title: kind === 'persona' ? `${def.label} persona (${path.basename(p)})` : `${path.basename(p)}`,
          path: p,
          bytes: Buffer.byteLength(text),
          preview: preview(text),
          target,
          conflict,
        }, { text, tag });
      }

      for (const sr of def.skills) {
        for (const dir of findSkills(path.join(root, ...sr.split('/')))) {
          const md = readCapped(path.join(dir, 'SKILL.md')) || '';
          const name = safeName(path.basename(dir));
          const target = path.join(overkillHome, 'skills', name);
          const walk = walkSkill(dir);
          addItem({
            id: `${def.id}:skill:${relId(home, dir)}`,
            kind: 'skill',
            title: frontmatterName(md) || path.basename(dir),
            path: dir,
            bytes: walk.bytes,
            preview: preview(md),
            target,
            conflict: fs.existsSync(target),
          }, { tag, name });
        }
      }
    }

    if (firstRoot) sources.push({ id: def.id, label: def.label, root: firstRoot, items });
  }
  return { home, overkillHome, sources, byId };
}

function scan(opts = {}) {
  const { sources } = scanInternal(opts);
  return { sources };
}

// ---------- write helpers (Overkill side, confined) ----------

function isInside(root, p) {
  const rel = path.relative(root, p);
  return rel !== '' && !rel.startsWith('..') && !path.isAbsolute(rel);
}

// The resolved target must sit inside overkillHome, and the nearest existing
// ancestor must not escape it through a symlink/junction.
function assertConfined(overkillHome, target) {
  const abs = path.resolve(target);
  if (!isInside(overkillHome, abs)) throw new Error('target escapes overkill home');
  let realHome = overkillHome;
  try { realHome = fs.realpathSync(overkillHome); } catch { /* not created yet */ }
  let probe = path.dirname(abs);
  while (probe !== overkillHome && isInside(overkillHome, probe) && !fs.existsSync(probe)) {
    probe = path.dirname(probe);
  }
  if (fs.existsSync(probe)) {
    const real = fs.realpathSync(probe);
    if (real !== realHome && !isInside(realHome, real)) throw new Error('target escapes overkill home via link');
  }
  return abs;
}

function tmpName(p) {
  return `${p}.tmp-${process.pid}-${crypto.randomBytes(4).toString('hex')}`;
}

function atomicWrite(overkillHome, target, data) {
  const abs = assertConfined(overkillHome, target);
  fs.mkdirSync(path.dirname(abs), { recursive: true });
  assertConfined(overkillHome, abs);
  const tmp = tmpName(abs);
  try {
    fs.writeFileSync(tmp, data, { flag: 'wx' });
    fs.renameSync(tmp, abs);
  } catch (err) {
    try { fs.rmSync(tmp, { force: true }); } catch { /* ignore */ }
    throw err;
  }
}

function copySkill(overkillHome, srcDir, target) {
  const abs = assertConfined(overkillHome, target);
  if (fs.existsSync(abs)) return { skipped: 'skill already exists' };
  const walk = walkSkill(srcDir);
  if (walk.overLimit) return { skipped: `skill exceeds limits (${MAX_SKILL_FILES} files / ${MAX_SKILL_BYTES} bytes)` };
  fs.mkdirSync(path.dirname(abs), { recursive: true });
  const stage = assertConfined(overkillHome, path.join(path.dirname(abs), `.import-${path.basename(abs)}-${crypto.randomBytes(4).toString('hex')}`));
  try {
    fs.mkdirSync(stage);
    for (const f of walk.files) {
      const src = path.join(srcDir, f.rel);
      const st = statSafe(src, false);
      if (!st || !st.isFile()) continue; // changed underneath us: skip
      const dst = path.join(stage, f.rel);
      if (!isInside(stage, dst)) continue;
      fs.mkdirSync(path.dirname(dst), { recursive: true });
      fs.copyFileSync(src, dst, fs.constants.COPYFILE_EXCL);
    }
    if (fs.existsSync(abs)) throw Object.assign(new Error('exists'), { code: 'EEXIST' });
    fs.renameSync(stage, abs);
    return { files: walk.files.length, bytes: walk.bytes, symlinksSkipped: walk.symlinks };
  } catch (err) {
    try { fs.rmSync(stage, { recursive: true, force: true }); } catch { /* ignore */ }
    if (err.code === 'EEXIST' || err.code === 'ENOTEMPTY' || err.code === 'EPERM') return { skipped: 'skill already exists' };
    throw err;
  }
}

// ---------- apply ----------

function apply(opts = {}) {
  const ids = Array.isArray(opts.items) ? opts.items : [];
  const ctx = scanInternal(opts);
  const { overkillHome } = ctx;
  const imported = [];
  const skipped = [];

  for (const id of ids) {
    const entry = ctx.byId.get(id);
    if (!entry) { skipped.push({ id, reason: 'unknown item' }); continue; }
    const { item, source } = entry;
    try {
      if (item.kind === 'persona') {
        const text = entry.text.trim();
        const soulPath = path.join(overkillHome, 'memories', 'soul.md');
        const existing = fs.existsSync(soulPath) ? readCapped(soulPath, 16 * MAX_FILE_BYTES) : '';
        if (existing === null) { skipped.push({ id, reason: 'soul.md unreadable or too large' }); continue; }
        if (existing.includes(text)) { skipped.push({ id, reason: 'already present in soul.md' }); continue; }
        let out = existing;
        if (out && !out.endsWith('\n')) out += '\n';
        if (out && !out.endsWith('\n\n')) out += '\n';
        out += `## Imported from ${source.label}\n\n${text}\n`;
        atomicWrite(overkillHome, soulPath, out);
        imported.push({ id, kind: item.kind, target: soulPath });
      } else if (item.kind === 'memory' || item.kind === 'rules') {
        if (fs.existsSync(item.target)) {
          const cur = readCapped(item.target);
          skipped.push({ id, reason: cur === entry.text ? 'already imported' : 'target file already exists' });
          continue;
        }
        const header = `<!-- Imported from ${source.label}: ${item.path} -->\n\n`;
        atomicWrite(overkillHome, item.target, header + entry.text);
        imported.push({ id, kind: item.kind, target: item.target });
      } else if (item.kind === 'skill') {
        const r = copySkill(overkillHome, item.path, item.target);
        if (r.skipped) { skipped.push({ id, reason: r.skipped }); continue; }
        imported.push({ id, kind: item.kind, target: item.target, files: r.files, symlinksSkipped: r.symlinksSkipped });
      } else {
        skipped.push({ id, reason: 'unsupported kind' });
      }
    } catch (err) {
      skipped.push({ id, reason: `error: ${err && err.message ? err.message : String(err)}` });
    }
  }
  return { imported, skipped };
}

module.exports = {
  scan,
  apply,
  defaultOverkillHome,
  _internal: { assertConfined, findSkills, walkSkill, MAX_FILE_BYTES, MAX_SKILL_BYTES, MAX_SKILL_FILES },
};
