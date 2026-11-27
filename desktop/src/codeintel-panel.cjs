'use strict';
// Main-process side of the "Code search & docs" panel: validates renderer
// input and runs `overkill index|search|docs … --json` for the chosen
// workspace. The index itself lives in the Overkill cache, shared with the
// Claude Code / Codex sessions that use the same tools through tools-mcp.
const {runOverkill, lastJSON} = require('./backend-tools.cjs');

const MAX_QUERY = 2000;

function text(value, what, {max = MAX_QUERY, min = 1} = {}) {
  const v = String(value ?? '').trim();
  if (v.length < min || v.length > max || /[\x00-\x08\x0a-\x1f]/.test(v)) throw new Error(`Invalid ${what}.`);
  return v;
}

function int(value, lo, hi, fallback) {
  if (value === undefined || value === null || value === '') return fallback;
  const n = Number(value);
  if (!Number.isInteger(n) || n < lo || n > hi) throw new Error(`Give a whole number from ${lo} to ${hi}.`);
  return n;
}

const validRel = p => typeof p === 'string' && p.length > 0 && p.length <= 4096 && !p.includes('\0') && !/^([a-zA-Z]:)?[\\/]/.test(p) && !p.split(/[\\/]/).includes('..');

class CodeIntelPanel {
  // run(args, options) → {ok, stdout, stderr}; workspace() → current folder or ''.
  constructor({run, workspace}) {
    this.run = run;
    this.workspace = workspace;
  }

  static forExecutable(executable, workspace, env) {
    return new CodeIntelPanel({workspace, run: (args, options = {}) => runOverkill(executable(), args, {cwd: workspace() || undefined, env, ...options})});
  }

  folder() {
    const ws = this.workspace();
    if (!ws) throw new Error('Choose a workspace folder first.');
    return ws;
  }

  async json(args, timeoutMs = 120000) {
    const r = await this.run(args, {timeoutMs});
    if (!r.ok) throw new Error((r.stderr || r.stdout).trim().split('\n').filter(l => !/\bWRN\b/.test(l)).pop() || 'The command failed.');
    return lastJSON(r.stdout);
  }

  async status() {
    const ws = this.workspace();
    const res = await this.json(['index', 'status', '--json'], 30000);
    const repos = Array.isArray(res?.repos) ? res.repos : [];
    const norm = p => String(p || '').replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase();
    const current = ws ? repos.find(r => norm(ws) === norm(r.root) || norm(ws).startsWith(norm(r.root) + '/')) || null : null;
    return {dir: res?.dir || '', repos, current, workspace: ws || ''};
  }

  async reindex(input = {}) {
    const args = ['index', '--json'];
    if (input.force === true) args.push('--force');
    args.push(this.folder());
    return this.json(args, 600000);
  }

  async search(input = {}) {
    const query = text(input.query, 'search');
    const args = ['search', '--json', '--workspace', this.folder(), '--max', String(int(input.max, 1, 500, 100)), '--context', String(int(input.context, 0, 5, 0))];
    if (input.all === true) args.push('--all');
    args.push('--', query);
    return this.json(args, 300000);
  }

  async nav(kind, input = {}) {
    if (!['symbol', 'refs', 'callers'].includes(kind)) throw new Error('Unknown navigation.');
    const symbol = text(input.symbol, 'symbol', {max: 1000});
    const args = ['search', kind, '--json', '--workspace', this.folder(), '--max', String(int(input.max, 1, 1000, 200))];
    if (input.all === true && kind === 'symbol') args.push('--all');
    args.push('--', symbol);
    return this.json(args, 300000);
  }

  async slice(input = {}) {
    const file = String(input.path ?? '');
    if (!validRel(file)) throw new Error('Invalid file.');
    const start = int(input.start, 1, 10_000_000, 1);
    const end = int(input.end, 1, 10_000_000, start + 79);
    if (end < start) throw new Error('The end line comes before the start.');
    return this.json(['search', 'slice', '--json', '--workspace', this.folder(), '--', file, String(start), String(end)], 60000);
  }

  async docsResolve(input = {}) {
    const name = text(input.name, 'library name', {max: 300});
    return this.json(['docs', 'resolve', '--json', '--workspace', this.folder(), '--', name], 300000);
  }

  async docsQuery(input = {}) {
    const id = text(input.libraryId, 'library id', {max: 500});
    if (!id.startsWith('/')) throw new Error('Library ids start with /.');
    const query = text(input.query, 'question');
    const args = ['docs', 'query', '--json', '--workspace', this.folder(), '--tokens', String(int(input.tokens, 256, 50000, 5000))];
    if (input.version) args.push('--version', text(input.version, 'version', {max: 200}));
    args.push('--', id, query);
    return this.json(args, 300000);
  }

  // IPC handlers, registered as desktop:codeintel:<name>.
  handlers() {
    return {
      status: () => this.status(),
      reindex: input => this.reindex(input || {}),
      search: input => this.search(input || {}),
      symbol: input => this.nav('symbol', input || {}),
      refs: input => this.nav('refs', input || {}),
      callers: input => this.nav('callers', input || {}),
      slice: input => this.slice(input || {}),
      docsResolve: input => this.docsResolve(input || {}),
      docsQuery: input => this.docsQuery(input || {}),
    };
  }
}

const CODEINTEL_METHODS = Object.freeze(['status', 'reindex', 'search', 'symbol', 'refs', 'callers', 'slice', 'docsResolve', 'docsQuery']);

module.exports = {CodeIntelPanel, CODEINTEL_METHODS};
