'use strict';
// Workspace file list for @-mentions. In a Git repository the list comes from
// `git ls-files` (tracked plus untracked, honouring .gitignore; read-only, no
// index locks); elsewhere a bounded walk that skips generated folders.
const {execFile} = require('node:child_process');
const fsp = require('node:fs/promises');
const fs = require('node:fs');
const path = require('node:path');

const SKIP = new Set(['.git', 'node_modules', '.venv', 'venv', '__pycache__', '.next', '.nuxt', '.turbo', '.cache', '.parcel-cache', '.gradle', 'target', 'dist', 'build', '.idea', '.vs', 'coverage']);
const MAX_FILES = 25000, CACHE_MS = 15000;
const cache = new Map();

function gitList(workspace) {
  return new Promise(resolve => {
    execFile('git', ['-c', 'core.quotepath=false', 'ls-files', '-z', '--cached', '--others', '--exclude-standard'], {cwd: workspace, windowsHide: true, maxBuffer: 64 * 1024 * 1024, env: {...process.env, GIT_OPTIONAL_LOCKS: '0'}},
      (error, stdout) => resolve(error ? null : [...new Set(String(stdout).split('\0').filter(Boolean))].slice(0, MAX_FILES)));
  });
}
async function walk(workspace) {
  const out = [], queue = [''];
  while (queue.length && out.length < MAX_FILES) {
    const rel = queue.shift();
    let entries;
    try { entries = await fsp.readdir(path.join(workspace, rel), {withFileTypes: true}); } catch { continue; }
    for (const entry of entries) {
      const child = rel ? `${rel}/${entry.name}` : entry.name;
      if (entry.isDirectory()) { if (!SKIP.has(entry.name) && child.split('/').length < 14) queue.push(child); }
      else if (entry.isFile()) out.push(child);
      if (out.length >= MAX_FILES) break;
    }
  }
  return out;
}
async function listFiles(workspace) {
  const key = path.resolve(workspace).toLowerCase(), hit = cache.get(key);
  if (hit && Date.now() - hit.at < CACHE_MS) return hit.files;
  const files = (fs.existsSync(path.join(workspace, '.git')) && await gitList(workspace)) || await walk(workspace);
  cache.set(key, {at: Date.now(), files});
  return files;
}
// Subsequence match with bonuses for the file name, word starts and runs.
function score(file, query) {
  if (!query) return 1;
  const p = file.toLowerCase(), q = query.toLowerCase();
  const base = p.slice(p.lastIndexOf('/') + 1);
  if (base === q) return 1000;
  let s = 0, i = 0, run = 0, last = -2;
  for (let j = 0; j < p.length && i < q.length; j++) {
    if (p[j] !== q[i]) { run = 0; continue; }
    run = last === j - 1 ? run + 1 : 1;
    s += 1 + run * 2 + (j === 0 || '/._-'.includes(p[j - 1]) ? 6 : 0) + (j > p.length - base.length - 1 ? 3 : 0);
    last = j; i++;
  }
  if (i < q.length) return 0;
  if (base.startsWith(q)) s += 40; else if (base.includes(q)) s += 20; else if (p.includes(q)) s += 10;
  return s - p.length * 0.05;
}
async function searchFiles(workspace, query, limit = 15) {
  const q = String(query || '').replace(/\\/g, '/').slice(0, 200);
  const files = await listFiles(workspace);
  return files.map(f => [f, score(f, q)]).filter(([, s]) => s > 0).sort((a, b) => b[1] - a[1] || a[0].length - b[0].length).slice(0, limit).map(([f]) => f);
}

module.exports = {searchFiles, listFiles, score};
