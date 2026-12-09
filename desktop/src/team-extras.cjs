'use strict';
// Main-process calls for the team view ("AI accounts & team") that sit on top
// of the Overkill CLI and files: routines, procedures (SOPs), alerts,
// sub-agent worktrees, automatic memory facts, which Overkill home a config
// editor writes to, the ACP server, doctor backup/restore and share links.
//
// Some CLI commands land in the bundled backend later than this code. When the
// binary does not know a command or flag, the call fails with a message that
// says so (code CLI_MISSING) instead of a raw cobra usage dump.

const {execFile, spawn} = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const fsp = require('node:fs/promises');
const path = require('node:path');
const {overkillEnv, lastJSON} = require('./backend-tools.cjs');

const UNKNOWN_COMMAND = /unknown command/i;
const UNKNOWN_FLAG = /unknown (shorthand )?flag/i;
const clean = text => String(text || '').replace(/\x1b\[[0-9;]*m/g, '');

// One `overkill` run. Resolves with the exit status and output; rejects only
// when the binary is missing.
function runCli(executable, args, {cwd, env = {}, timeoutMs = 60000, execFileImpl = execFile, exists = fs.existsSync} = {}) {
  return new Promise((resolve, reject) => {
    if (!executable || !exists(executable)) { reject(new Error('The Overkill backend binary is missing from this build.')); return; }
    execFileImpl(executable, args, {cwd: cwd || undefined, windowsHide: true, timeout: timeoutMs, maxBuffer: 16 << 20, env: {...process.env, OVERKILL_NO_UPDATE_CHECK: '1', NO_COLOR: '1', ...overkillEnv, ...env}}, (error, stdout, stderr) => {
      resolve({ok: !error, code: error ? (typeof error.code === 'number' ? error.code : 1) : 0, stdout: clean(stdout), stderr: clean(stderr), timedOut: !!error?.killed});
    });
  });
}

function missingError(args) {
  const cmd = args.filter(a => !a.startsWith('-')).slice(0, 2).join(' ');
  const error = new Error(`\`overkill ${cmd}\` is not in this Overkill build yet. It arrives with a backend update; until then, use the CLI once it is available.`);
  error.code = 'CLI_MISSING';
  return error;
}
// The meaningful line of a failed run: cobra's "Error: …", else the last line
// that is not a log warning or usage hint.
function failure(r, fallback = 'The command failed.') {
  const lines = `${r.stderr}\n${r.stdout}`.split(/\r?\n/).map(l => l.trim()).filter(Boolean);
  const err = lines.find(l => /^Error:/.test(l));
  if (err) return err.replace(/^Error:\s*/, '');
  const rest = lines.filter(l => !/\bWRN\b|^Run '.*--help'|^Usage:|^Flags:|^\s*-/.test(l));
  return rest.pop() || (r.timedOut ? 'The command took too long and was stopped.' : fallback);
}
// Friendlier wording for the failures people hit first.
function explain(message) {
  if (/DATABASE_URL must be set/i.test(message)) return 'This needs Overkill’s database. Set it up in Automation → Setup first.';
  return message;
}

// Feature flags in <home>/features.toml (internal/features).
// Built-in flags (internal/features/builtin.go Builtins) plus any in features.toml.
const FEATURE_INFO = {speculation: 'Predict the next action after each turn of Overkill’s own agent (one extra model call per turn).', impossible_probe: 'The daemon runs honesty probes against the configured model every 15 minutes.', blast_radius: 'Before a plan, list the call sites of the symbols it changes; after edits, warn about references left unedited (Claude Code sessions).'};
async function readFeatures(dir) {
  let text = ''; try { text = await fsp.readFile(path.join(dir, 'features.toml'), 'utf8'); } catch {}
  const found = {}; let current = '';
  for (const line of text.split(/\r?\n/)) {
    const section = /^\s*\[([a-z][a-z0-9_]*)\]\s*$/.exec(line); if (section) { current = section[1]; found[current] = found[current] || false; continue; }
    const d = /^\s*default\s*=\s*(true|false)\s*$/.exec(line); if (current && d) found[current] = d[1] === 'true';
  }
  const names = [...new Set([...Object.keys(FEATURE_INFO), ...Object.keys(found)])];
  return names.map(name => ({name, on: !!found[name], description: FEATURE_INFO[name] || ''}));
}
async function writeFeature(dir, name, on) {
  if (!/^[a-z][a-z0-9_]{0,63}$/.test(String(name || ''))) throw new Error('Invalid feature.');
  const file = path.join(dir, 'features.toml');
  let text = ''; try { text = await fsp.readFile(file, 'utf8'); } catch {}
  const lines = text ? text.split(/\r?\n/) : []; const at = lines.findIndex(l => l.trim() === `[${name}]`);
  if (at < 0) { if (lines.length && lines[lines.length - 1] !== '') lines.push(''); lines.push(`[${name}]`, `default = ${on === true}`); }
  else {
    let end = at + 1; while (end < lines.length && !/^\s*\[/.test(lines[end])) end++;
    const d = lines.slice(at + 1, end).findIndex(l => /^\s*default\s*=/.test(l));
    if (d >= 0) lines[at + 1 + d] = `default = ${on === true}`; else lines.splice(at + 1, 0, `default = ${on === true}`);
  }
  await fsp.mkdir(dir, {recursive: true});
  await fsp.writeFile(file, lines.join('\n').replace(/\n*$/, '\n'), 'utf8');
  return readFeatures(dir);
}

// Automatic memory (internal/automemory): <home>/memory/<first 16 bytes of
// sha256(canonical workspace) as hex>/facts.json. Go canonicalises with
// filepath.Abs + EvalSymlinks, so the drive-letter case can differ from Node's.
function workspaceVariants(workspace) {
  const abs = path.resolve(workspace);
  const out = new Set([abs]);
  if (/^[a-zA-Z]:/.test(abs)) { out.add(abs[0].toUpperCase() + abs.slice(1)); out.add(abs[0].toLowerCase() + abs.slice(1)); }
  return [...out];
}
const memoryHash = text => crypto.createHash('sha256').update(text).digest('hex').slice(0, 32);
async function readAutoMemory(home, workspace) {
  const dirs = workspaceVariants(workspace).map(w => path.join(home, 'memory', memoryHash(w)));
  for (const dir of dirs) {
    let raw; try { raw = await fsp.readFile(path.join(dir, 'facts.json'), 'utf8'); } catch { continue; }
    let facts = []; try { const parsed = JSON.parse(raw); facts = Array.isArray(parsed) ? parsed : Array.isArray(parsed?.facts) ? parsed.facts : []; } catch { return {dir, exists: true, facts: [], error: 'facts.json is not valid JSON.'}; }
    return {dir, exists: true, facts: facts.filter(f => f && typeof f.content === 'string').slice(-200).map(f => ({content: f.content, category: String(f.category || 'general'), savedAt: Number(f.saved_at) || 0}))};
  }
  return {dir: dirs[0], exists: false, facts: []};
}

// `overkill routine list` text output from builds without --json.
function parseRoutineText(text) {
  const out = []; let current = null;
  for (const line of clean(text).split(/\r?\n/)) {
    const head = /^\s{2}(\S+)\s+\[(enabled|disabled)\]\s+(.+?)\s+→\s+(.*)$/.exec(line);
    if (head) { current = {id: head[1], enabled: head[2] === 'enabled', trigger: head[3], action: head[4].trim(), name: '', cooldown: '', fireCount: 0, lastFired: ''}; out.push(current); continue; }
    if (!current) continue;
    const meta = /^\s{4}cooldown=(\S+)\s+fires=(\d+)(?:\s+last=(\S+))?/.exec(line);
    if (meta) { current.cooldown = meta[1]; current.fireCount = Number(meta[2]); current.lastFired = meta[3] || ''; continue; }
    if (/^\s{4}\S/.test(line) && !current.name) current.name = line.trim();
  }
  return out;
}
const durationText = value => {
  if (typeof value === 'string') return value;
  const ns = Number(value); if (!Number.isFinite(ns) || ns <= 0) return '';
  const s = Math.round(ns / 1e9); return s % 3600 === 0 ? `${s / 3600}h` : s % 60 === 0 ? `${s / 60}m` : `${s}s`;
};
function normalizeRoutine(r) {
  return {id: String(r.id ?? r.ID ?? ''), name: String(r.name ?? r.Name ?? ''), trigger: String(r.trigger ?? r.Trigger ?? ''), action: String(r.action ?? r.Action ?? ''),
    cooldown: durationText(r.cooldown ?? r.Cooldown), enabled: (r.enabled ?? r.Enabled) !== false, fireCount: Number(r.fire_count ?? r.fireCount ?? r.FireCount ?? 0) || 0,
    lastFired: (() => { const v = r.last_fired ?? r.lastFired ?? r.LastFired ?? ''; return /^0001-/.test(String(v)) ? '' : String(v || ''); })()};
}

// `overkill worktree list` text output from builds without --json.
function parseWorktreeText(text) {
  const out = []; let current = null;
  for (const line of clean(text).split(/\r?\n/)) {
    const head = /^\s{2}(\S+)\s+(\S.*)$/.exec(line);
    const kv = /^\s{4}(path|branch):\s+(.*)$/.exec(line);
    if (kv && current) { current[kv[1]] = kv[2].trim(); continue; }
    if (head && !/^\s{4}/.test(line)) { current = {taskId: head[1], created: head[2].trim() === '(reclaimed)' ? '' : head[2].trim(), path: '', branch: ''}; out.push(current); }
  }
  return out;
}
function normalizeWorktree(t) {
  return {taskId: String(t.task_id ?? t.taskId ?? t.TaskID ?? t.id ?? ''), path: String(t.path ?? t.Path ?? ''), branch: String(t.branch ?? t.Branch ?? ''), created: (() => { const v = String(t.created_at ?? t.createdAt ?? t.CreatedAt ?? t.created ?? ''); return /^0001-/.test(v) ? '' : v; })()};
}
function listOf(value, keys) {
  if (Array.isArray(value)) return value;
  for (const k of keys) if (Array.isArray(value?.[k])) return value[k];
  return [];
}
const PROCEDURE_MODES = ['auto', 'supervised', 'step_by_step', 'priority', 'deterministic'];
function normalizeProcedure(p) {
  const steps = Array.isArray(p.steps) ? p.steps : [];
  const mode = typeof p.mode === 'number' ? PROCEDURE_MODES[p.mode] || String(p.mode) : String(p.mode ?? '');
  return {id: String(p.id ?? ''), name: String(p.name ?? p.id ?? ''), description: String(p.description ?? ''), mode, status: String(p.status ?? ''), currentStep: Number(p.current_step ?? p.currentStep ?? 0) || 0,
    stepCount: Number(p.step_count ?? p.steps_count ?? steps.length) || steps.length, steps: steps.slice(0, 50).map(s => ({name: String(s.name ?? s.action ?? ''), status: String(s.status ?? ''), requiresApproval: s.requires_approval === true || s.requiresApproval === true})),
    waiting: steps.some(s => (s.requires_approval === true || s.requiresApproval === true) && /pending|waiting|awaiting/i.test(String(s.status ?? ''))) || /awaiting|waiting/i.test(String(p.status ?? '')),
    error: String(p.persistence_error ?? p.error ?? '')};
}
function normalizeAlert(a, home = 'team') {
  return {id: String(a.id ?? a.ID ?? ''), type: String(a.type ?? a.Type ?? 'alert'), message: String(a.message ?? a.Message ?? ''), session: String(a.session_id ?? a.sessionId ?? ''), at: String(a.timestamp ?? a.at ?? ''), acknowledged: (a.acknowledged ?? a.Acknowledged) === true, source: String(a.source ?? ''), home: home === 'chat' ? 'chat' : 'team'};
}

// `overkill drift check --json` → plain strings and numbers only.
function normalizeDriftReport(raw) {
  const r = raw?.report && typeof raw.report === 'object' ? raw.report : {};
  const str = v => String(v ?? '');
  const list = v => (Array.isArray(v) ? v : []);
  return {
    workspace: str(r.workspace), note: str(r.note), baselineAt: str(r.baseline_at), files: Number(r.files) || 0, deps: Number(r.deps) || 0, git: r.git === true, truncated: r.truncated === true,
    alerted: Number(raw?.alerted) || 0,
    sources: list(r.sources).map(s => ({name: str(s?.name), path: str(s?.path)})),
    commitments: list(r.commitments).map(c => ({kind: str(c?.kind), source: str(c?.source), line: Number(c?.line) || 0, text: str(c?.text), terms: list(c?.terms).map(str)})),
    divergences: list(r.divergences).map(d => ({rule: str(d?.rule), term: str(d?.term), message: str(d?.message), fresh: d?.new === true,
      evidence: list(d?.evidence).map(e => ({kind: str(e?.kind), path: str(e?.path), line: Number(e?.line) || 0, detail: str(e?.detail)}))})),
  };
}

const ID = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/;
const oneLine = (value, what, max = 2000) => { const v = String(value ?? '').trim(); if (!v || v.length > max || /[\r\n\0]/.test(v)) throw new Error(`Give a one-line ${what}${max < 2000 ? ` (at most ${max} characters)` : ''}.`); return v; };
const id = (value, what = 'id') => { const v = String(value ?? '').trim(); if (!ID.test(v)) throw new Error(`Invalid ${what}.`); return v; };

// The ACP server (`overkill acp serve`), started and stopped from the app.
class AcpServer {
  constructor({executable, env = () => ({}), cwd = () => undefined, spawnImpl = spawn, exists = fs.existsSync}) { Object.assign(this, {executable, env, cwd, spawnImpl, exists}); this.child = null; this.log = ''; this.addr = ''; }
  status() { return {running: !!this.child, addr: this.addr, log: this.log.slice(-4000)}; }
  start() {
    if (this.child) return this.status();
    if (!this.executable || !this.exists(this.executable)) throw new Error('The Overkill backend binary is missing from this build.');
    this.log = ''; this.addr = '';
    const child = this.spawnImpl(this.executable, ['acp', 'serve'], {cwd: this.cwd(), windowsHide: true, env: {...process.env, OVERKILL_NO_UPDATE_CHECK: '1', NO_COLOR: '1', ...overkillEnv, ...this.env()}});
    this.child = child;
    const note = chunk => { this.log = (this.log + clean(chunk)).slice(-20000); const m = /listening on (\S+)/i.exec(this.log); if (m) this.addr = m[1]; };
    child.stdout?.on('data', note); child.stderr?.on('data', note);
    child.on('error', error => note(`\nCould not start: ${error.message}\n`));
    child.on('close', code => { if (this.child === child) this.child = null; note(`\nACP server stopped${code ? ` (exit ${code})` : ''}.\n`); });
    return this.status();
  }
  stop() {
    const child = this.child; if (!child) return this.status();
    this.child = null;
    if (process.platform === 'win32' && child.pid) execFile('taskkill', ['/pid', String(child.pid), '/T', '/F'], () => {});
    else child.kill('SIGTERM');
    return this.status();
  }
}

// deps: executable, workspace() → current folder, chatHome (the chat backend's
// OVERKILL_HOME), teamHome (the CLI default home), hub, tools(name, args),
// copy(text), pickFile(options), openPath(dir), run (for tests).
function createTeamExtras(deps) {
  const {executable, chatHome, teamHome, hub} = deps;
  const workspace = () => (typeof deps.workspace === 'function' ? deps.workspace() : deps.workspace) || '';
  const run = deps.run || ((args, options = {}) => runCli(executable, args, {cwd: workspace() || undefined, ...options}));
  const ORDER_ID = /^[0-9a-f-]{8,64}$/i;
  const homeDir = which => (which === 'team' ? teamHome : chatHome);
  const homeEnv = which => ({OVERKILL_HOME: homeDir(which)});
  const needWorkspace = () => { const w = workspace(); if (!w) throw new Error('Choose a workspace folder first.'); return w; };

  // Runs a command; a missing command or flag becomes CLI_MISSING.
  async function cli(args, options) {
    const r = await run(args, options);
    if (!r.ok) {
      const all = `${r.stderr}\n${r.stdout}`;
      if (UNKNOWN_COMMAND.test(all) || UNKNOWN_FLAG.test(all)) throw missingError(args);
      throw new Error(explain(failure(r)));
    }
    return r;
  }
  // --json first; builds without the flag get the plain command (text result).
  async function cliMaybeJSON(args, options) {
    const r = await run([...args, '--json'], options);
    if (r.ok) { try { return {json: lastJSON(r.stdout), text: r.stdout}; } catch { return {json: null, text: r.stdout}; } }
    const all = `${r.stderr}\n${r.stdout}`;
    if (UNKNOWN_COMMAND.test(all)) throw missingError(args);
    if (UNKNOWN_FLAG.test(all)) { const plain = await cli(args, options); return {json: null, text: plain.stdout}; }
    throw new Error(explain(failure(r)));
  }

  const acp = deps.acp || new AcpServer({executable, env: () => homeEnv('team'), cwd: () => workspace() || undefined});

  const calls = {
    homes: () => ({chat: chatHome, team: teamHome}),
    // ---------------------------------------------- config home switch --
    features: input => readFeatures(homeDir(input?.home)),
    setFeature: input => writeFeature(homeDir(input?.home), input?.name, input?.on === true),
    soulRead: async input => { const file = path.join(homeDir(input?.home), 'memories', 'soul.md'); try { return {text: await fsp.readFile(file, 'utf8'), path: file}; } catch { return {text: '', path: file}; } },
    soulWrite: async input => {
      const text = input?.text;
      if (typeof text !== 'string' || text.length > 65536) throw new Error('soul.md must be text under 64 KB.');
      const file = path.join(homeDir(input?.home), 'memories', 'soul.md');
      await fsp.mkdir(path.dirname(file), {recursive: true});
      await fsp.writeFile(file, text, 'utf8');
      return {ok: true, path: file};
    },
    // Standing orders for either home (`overkill orders`): the chat agent's
    // orders live in the chat backend home, the CLI/daemon/tools ones in the
    // team home. Every runtime injects the enabled ones into its prompts.
    ordersList: async input => {
      const r = await cliMaybeJSON(['orders', 'list'], {env: homeEnv(input?.home), timeoutMs: 30000});
      return {home: homeDir(input?.home), orders: Array.isArray(r.json) ? r.json.slice(0, 500).map(o => ({id: String(o?.id || ''), text: String(o?.text || '').slice(0, 2000), enabled: o?.enabled !== false})).filter(o => o.id) : []};
    },
    ordersAdd: async input => {
      const text = typeof input?.text === 'string' ? input.text.trim() : '';
      if (!text || text.length > 2000 || /[\r\n\0]/.test(text)) throw new Error('A standing order is one line of text, under 2,000 characters.');
      await cli(['orders', 'add', '--', text], {env: homeEnv(input?.home), timeoutMs: 30000});
      return {ok: true};
    },
    ordersSet: async input => {
      const id = String(input?.id || '');
      if (!ORDER_ID.test(id)) throw new Error('Invalid standing order.');
      await cli(['orders', 'set', id, input?.enabled === true ? 'on' : 'off'], {env: homeEnv(input?.home), timeoutMs: 30000});
      return {ok: true};
    },
    ordersRemove: async input => {
      const id = String(input?.id || '');
      if (!ORDER_ID.test(id)) throw new Error('Invalid standing order.');
      await cli(['orders', 'rm', id], {env: homeEnv(input?.home), timeoutMs: 30000});
      return {ok: true};
    },
    configShow: async input => (await cli(['config', 'show'], {env: homeEnv(input?.home), timeoutMs: 30000})).stdout,
    configSet: async input => {
      const key = String(input?.key || '').trim();
      if (!/^[a-z][a-z0-9_]*(\.[a-z0-9_]+){0,6}$/.test(key)) throw new Error('Invalid setting.');
      const value = String(input?.value ?? '');
      if (value.length > 4000 || /[\r\n]/.test(value)) throw new Error('Keep the value on one line, under 4,000 characters.');
      const r = await cli(['config', 'set', key, value], {env: homeEnv(input?.home), timeoutMs: 30000});
      return (r.stdout + r.stderr).trim() || `Set ${key}.`;
    },
    // ---------------------------------------------------------- routines --
    routines: async () => {
      const r = await cliMaybeJSON(['routine', 'list'], {timeoutMs: 30000});
      return r.json ? listOf(r.json, ['routines', 'items']).map(normalizeRoutine) : parseRoutineText(r.text);
    },
    routineAdd: async input => {
      const trigger = oneLine(input?.trigger, 'trigger', 120), action = oneLine(input?.action, 'action');
      if (/^-/.test(trigger) || /^-/.test(action)) throw new Error('The trigger and action cannot start with a dash.');
      const args = ['routine', 'add', trigger, action];
      const cooldown = String(input?.cooldown || '').trim();
      if (cooldown) { if (!/^\d+(ms|s|m|h)(\d+(ms|s|m|h))*$/.test(cooldown)) throw new Error('Give the cooldown like 30s, 10m or 1h.'); args.push('--cooldown', cooldown); }
      const name = String(input?.name || '').trim();
      if (name) args.push('--name', oneLine(name, 'name', 80));
      const r = await cliMaybeJSON(args, {timeoutMs: 30000});
      return {text: r.text.trim(), restartDaemon: true};
    },
    routineToggle: async input => { const r = await cliMaybeJSON(['routine', input?.enabled === true ? 'enable' : 'disable', id(input?.id, 'routine')], {timeoutMs: 30000}); return {text: r.text.trim()}; },
    routineRemove: async value => { const r = await cliMaybeJSON(['routine', 'remove', id(value?.id ?? value, 'routine')], {timeoutMs: 30000}); return {text: r.text.trim()}; },
    // -------------------------------------------------------- procedures --
    procedures: async () => {
      try {
        const r = await cli(['procedure', 'list', '--json'], {timeoutMs: 30000});
        return {source: 'cli', items: listOf(lastJSON(r.stdout), ['procedures', 'sops', 'items']).map(normalizeProcedure)};
      } catch (error) {
        if (error.code !== 'CLI_MISSING' || !deps.tools) throw error;
        const listed = await deps.tools('automation_list', {});
        if (listed && typeof listed === 'object' && !Array.isArray(listed) && typeof listed.error === 'string') throw new Error(listed.error);
        return {source: 'tool', note: error.message, items: listOf(listed, ['sops', 'procedures', 'items']).map(normalizeProcedure)};
      }
    },
    procedureCreate: async input => {
      const name = oneLine(input?.name, 'name', 120);
      const steps = (Array.isArray(input?.steps) ? input.steps : String(input?.steps || '').split(/\r?\n/)).map(s => String(s).trim()).filter(Boolean);
      if (!steps.length) throw new Error('Add at least one step, one per line.');
      if (steps.length > 50) throw new Error('At most 50 steps.');
      const mode = String(input?.mode || 'supervised');
      if (!PROCEDURE_MODES.includes(mode)) throw new Error('Unknown mode.');
      const args = ['procedure', 'create', '--name', name, '--mode', mode];
      const description = String(input?.description || '').trim();
      if (description) args.push('--description', oneLine(description, 'description', 1000));
      for (const step of steps) args.push('--step', oneLine(step, 'step'));
      args.push('--json');
      const r = await cli(args, {timeoutMs: 30000});
      try { return normalizeProcedure(lastJSON(r.stdout)); } catch { return {text: r.stdout.trim()}; }
    },
    procedureAction: async input => {
      const action = String(input?.action || '');
      if (!['approve', 'pause', 'resume', 'cancel'].includes(action)) throw new Error('Unknown action.');
      const r = await cli(['procedure', action, id(input?.id, 'procedure'), '--json'], {timeoutMs: 30000});
      try { return normalizeProcedure(lastJSON(r.stdout)); } catch { return {text: r.stdout.trim()}; }
    },
    // ------------------------------------------------------------ alerts --
    // The daemon writes alerts to the CLI home; the chat backend writes its
    // own (per-turn plan drift, Check plan drift) to the chat home. Both are
    // listed, each tagged with its home so Acknowledge reaches the right store.
    alerts: async input => {
      const args = ['alerts', 'list', '--json'];
      if (input?.all === true) args.splice(2, 0, '--all');
      // An alert both homes report (same id) is listed once, from the CLI home.
      const seen = new Set();
      const listed = async (home, env) => listOf(lastJSON((await cli(args, {timeoutMs: 30000, ...(env ? {env} : {})})).stdout), ['alerts', 'items']).map(a => normalizeAlert(a, home)).filter(a => !seen.has(a.id) && seen.add(a.id));
      const out = await listed('team');
      if (chatHome && chatHome !== teamHome) {
        // A chat home without alerts yet, or an unreadable one, adds nothing.
        try { out.push(...await listed('chat', homeEnv('chat'))); } catch {}
      }
      return out.sort((a, b) => String(b.at).localeCompare(String(a.at)));
    },
    alertAck: async value => {
      const home = value?.home === 'chat' ? 'chat' : 'team';
      await cli(['alerts', 'ack', id(value?.id ?? value, 'alert'), '--json'], {timeoutMs: 30000, ...(home === 'chat' ? {env: homeEnv('chat')} : {})});
      return {acknowledged: true};
    },
    // Plan-versus-codebase drift (`overkill drift check`) for the open
    // workspace, in the chat backend's home: the same standing orders, config,
    // baseline and alerted set as the per-turn check, so a divergence is
    // alerted once whichever finds it. New divergences become intent_drift
    // alerts there, which alerts() lists.
    driftCheck: async input => {
      const args = ['drift', 'check', '--workspace', needWorkspace(), '--alert', '--json'];
      if (input?.rebaseline === true) args.push('--rebaseline');
      const r = await cli(args, {timeoutMs: 180000, env: homeEnv('chat')});
      return normalizeDriftReport(lastJSON(r.stdout));
    },
    // --------------------------------------------------------- worktrees --
    worktrees: async () => {
      const ws = workspace();
      let agents = [], agentsError = '';
      if (ws) {
        try {
          const r = await cliMaybeJSON(['worktree', 'list'], {timeoutMs: 60000});
          agents = r.json ? listOf(r.json, ['worktrees', 'items']).map(normalizeWorktree) : parseWorktreeText(r.text);
        } catch (error) { agentsError = error.message; }
      } else agentsError = 'Choose a workspace folder to see its sub-agent worktrees.';
      const live = [];
      for (const s of hub?.sessions?.values?.() || []) if (s.worktree && s.status !== 'closed') live.push({session: s.id, account: s.account?.name || '', branch: s.worktree.branch || '', path: s.worktree.path || '', status: s.status || ''});
      const known = new Set(live.map(w => path.resolve(w.path)));
      let leftover = [];
      const root = hub?.worktrees?.root;
      if (root) { try { leftover = (await fsp.readdir(root, {withFileTypes: true})).filter(d => d.isDirectory()).map(d => path.join(root, d.name)).filter(p => !known.has(path.resolve(p))).slice(0, 200).map(p => ({path: p, name: path.basename(p)})); } catch {} }
      return {workspace: ws, agents, agentsError, desktop: live, leftover, root: root || ''};
    },
    worktreePrune: async input => {
      needWorkspace();
      const args = ['worktree', 'prune'];
      if (input?.force === true) args.push('--force');
      const r = await cliMaybeJSON(args, {timeoutMs: 180000});
      return {text: (r.text || '').trim() || 'Nothing to prune.'};
    },
    openFolder: async value => {
      const target = path.resolve(String(value?.path ?? value ?? ''));
      const roots = [hub?.worktrees?.root, chatHome, teamHome].filter(Boolean).map(r => path.resolve(r));
      if (!roots.some(r => target === r || target.startsWith(r + path.sep))) throw new Error('That folder is not one the app manages.');
      if (!deps.openPath) throw new Error('Opening folders is not available.');
      const r = await deps.openPath(target); if (r) throw new Error(r);
      return {opened: target};
    },
    // ------------------------------------------------------- auto-memory --
    autoMemory: async () => {
      const ws = needWorkspace();
      const [chat, team] = await Promise.all([readAutoMemory(chatHome, ws), readAutoMemory(teamHome, ws)]);
      return {workspace: ws, chat, team};
    },
    // --------------------------------------------------- security scans --
    securityLast: () => hub?.lastSecurityScan || null,
    // ---------------------------------------------------------- ACP server --
    acpStatus: () => acp.status(),
    acpStart: () => acp.start(),
    acpStop: () => acp.stop(),
    acpToken: async () => {
      const r = await cli(['acp', 'token'], {env: homeEnv('team'), timeoutMs: 30000});
      const token = r.stdout.trim().split(/\r?\n/).pop() || '';
      if (!token) throw new Error('The backend did not print a token.');
      if (!deps.copy) throw new Error('Copying is not available.');
      await deps.copy(token);
      return {copied: true, length: token.length};
    },
    // ------------------------------------------------- doctor, share --
    doctorBackup: async () => { const r = await cli(['doctor', '--backup'], {timeoutMs: 600000}); return (r.stdout + r.stderr).trim() || 'Backup written.'; },
    doctorRestore: async () => {
      if (!deps.pickFile) throw new Error('Choosing a file is not available.');
      const file = await deps.pickFile({title: 'Restore Overkill’s database from a backup', filters: [{name: 'Backups', extensions: ['sql', 'dump', 'gz', 'backup']}, {name: 'All files', extensions: ['*']}]});
      if (!file) return {restored: false};
      const r = await cli(['doctor', '--restore', file], {timeoutMs: 600000});
      return {restored: true, text: (r.stdout + r.stderr).trim()};
    },
    share: async value => {
      const sessionId = id(value?.session ?? value, 'session ID');
      const r = await cli(['share', sessionId], {timeoutMs: 120000});
      const url = r.stdout.split(/\s+/).find(w => /^https:\/\/\S+$/.test(w)) || '';
      if (!url) throw new Error('The backend did not return a link.');
      return {url};
    },
  };
  return {calls, acp};
}

module.exports = {createTeamExtras, runCli, failure, readFeatures, writeFeature, readAutoMemory, memoryHash, workspaceVariants, parseRoutineText, parseWorktreeText, normalizeRoutine, normalizeWorktree, normalizeProcedure, normalizeAlert, normalizeDriftReport, AcpServer};
