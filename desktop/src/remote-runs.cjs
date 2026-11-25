'use strict';
// Remote runs: Claude Code or Codex started headless and detached on an SSH
// host or a cloud sandbox (Daytona, E2B), so the run keeps going while this
// computer sleeps or is off. Each run lives in ~/.overkill-runs/<id> on the
// remote: out.jsonl (the CLI's JSON events), err.log, pid, cli.pid, exit.
// The app polls out.jsonl by byte offset and turns new lines into the same
// events agent-hub sessions emit (text_final, tool, plan, stats, turn_end...).
//
// Credentials are never copied: the remote must already be signed in to the
// CLI (or the sandbox template must carry the sign-in). Cloud API keys are
// passed in and held in memory only; runs.json stores names, never keys.
//
// Modal is not supported: its sandboxes (Sandbox.create, sb.exec) are only
// reachable through Modal's Python/JS/Go SDKs over gRPC; modal.com/docs/guide/sandboxes
// documents no public REST endpoint to call from here.
const {spawn} = require('node:child_process');
const {EventEmitter} = require('node:events');
const crypto = require('node:crypto');
const fsp = require('node:fs/promises');
const path = require('node:path');
const {ClaudeSession, checkRuntime, findBinary, validName} = require('./agent-hub.cjs');

const MAX_RUNS = 100, MAX_PROMPT = 60000, READ_CHUNK = 1024 * 1024, HISTORY_BYTES = 4 * 1024 * 1024;
const CLOUD = ['daytona', 'e2b'];
const LIVE = ['starting', 'running'];
const CLAUDE_MODES = ['default', 'acceptEdits', 'plan', 'auto', 'bypassPermissions', 'dontAsk'];
const CODEX_MODES = {'read-only': ['-s', 'read-only'], auto: ['-s', 'workspace-write'], full: ['--dangerously-bypass-approvals-and-sandbox']};
const DEFAULT_MODE = {claude: 'acceptEdits', codex: 'auto'};
const LABEL = {claude: 'Claude Code', codex: 'Codex'};
const ENV_DROP = new Set(['CLAUDE_CONFIG_DIR', 'CODEX_HOME', 'ANTHROPIC_API_KEY', 'ANTHROPIC_AUTH_TOKEN', 'CLAUDE_CODE_OAUTH_TOKEN', 'OPENAI_API_KEY', 'CODEX_API_KEY', 'CLAUDECODE', 'CLAUDE_CODE_ENTRYPOINT', 'ELECTRON_RUN_AS_NODE']);
const NOT_SIGNED_IN = /not logged in|please run \/login|run `?claude`? (auth )?login|invalid api key|oauth token (has )?expired|authentication_error|codex login|please (log|sign) ?in|401 unauthorized/i;

// Single-quotes a value for a POSIX shell: 'it'\''s'.
const shq = value => `'${String(value).replace(/'/g, `'\\''`)}'`;
const clip = (text, max) => { text = String(text || ''); return text.length > max ? `${text.slice(0, max - 1).trimEnd()}…` : text; };
const tail = (text, max = 1500) => { text = String(text || '').trim(); return text.length > max ? `…${text.slice(-max)}` : text; };
const emptyStats = () => ({turns: 0, costUsd: 0, input: 0, output: 0, cacheRead: 0, cacheWrite: 0, durationMs: 0});
const cleanEnv = (base = process.env) => Object.fromEntries(Object.entries(base).filter(([k]) => !ENV_DROP.has(k.toUpperCase())));
const runDir = id => `"$HOME/.overkill-runs/${id}"`;

// "~" and "~/x" expand on the remote; everything else is quoted literally.
function remotePath(p) {
  if (p === '~') return '"$HOME"';
  if (p.startsWith('~/')) return `"$HOME"/${shq(p.slice(2))}`;
  return shq(p);
}
function validRemotePath(value) {
  const p = String(value || '').trim();
  if (!/^[^\0\r\n]{1,400}$/.test(p) || !(p.startsWith('/') || p === '~' || p.startsWith('~/'))) throw new Error('Give the folder on the remote as an absolute path or ~/path.');
  return p;
}
function validPrompt(value) {
  if (typeof value !== 'string' || !value.trim()) throw new Error('Write the prompt to run.');
  if (value.length > MAX_PROMPT) throw new Error('That prompt is too long for a remote run (60,000 characters at most).');
  if (value.includes('\0')) throw new Error('The prompt cannot contain NUL characters.');
  return value;
}
function validModel(value) {
  const model = String(value || '').trim();
  if (model && !/^[\w.:[\]-]{1,80}$/.test(model)) throw new Error('That model name is not valid.');
  return model;
}
function validMode(provider, value) {
  const mode = String(value || DEFAULT_MODE[provider]);
  const ok = provider === 'claude' ? CLAUDE_MODES.includes(mode) : Object.hasOwn(CODEX_MODES, mode);
  if (!ok) throw new Error(`Unknown permission mode for ${LABEL[provider]}.`);
  return mode;
}

// Runtime entries: SSH ones come from agent-hub's runtimes store; cloud ones
// carry an API key that is used here and never written to runs.json.
function checkTarget(input) {
  const type = String(input?.type || '');
  if (type === 'ssh') return checkRuntime(input);
  if (!CLOUD.includes(type)) throw new Error('Remote runs need an SSH host, a Daytona sandbox or an E2B sandbox.');
  const field = (key, re, message, required) => {
    const v = input?.[key] === undefined || input?.[key] === null ? '' : String(input[key]).trim();
    if ((required && !v) || (v && !re.test(v))) throw new Error(message);
    return v;
  };
  const rt = {name: validName(input?.name), type};
  rt.apiKey = field('apiKey', /^[^\s]{8,500}$/, `Give the ${type === 'e2b' ? 'E2B' : 'Daytona'} API key.`, true);
  rt.apiUrl = field('apiUrl', /^https?:\/\/[^\s'"]{1,300}$/, 'The API URL must start with https://.', false).replace(/\/+$/, '');
  rt.cli = field('cli', /^[\w./-]{1,200}$/, 'The CLI command can only hold letters, digits, dots, slashes and hyphens.', false);
  rt.path = field('path', /^[^\0\r\n'"`$;&|<>]{1,400}$/, 'That folder path is not valid.', false);
  rt.user = field('user', /^[a-z_][\w-]{0,31}$/, 'That user name is not valid.', false);
  if (type === 'daytona') {
    rt.snapshot = field('snapshot', /^[\w][\w./:@-]{0,300}$/, 'That snapshot name is not valid.', false);
    rt.image = field('image', /^[\w][\w./:@-]{0,300}$/, 'That image name is not valid.', false);
    rt.organizationId = field('organizationId', /^[\w-]{1,100}$/, 'That organization id is not valid.', false);
  } else {
    rt.template = field('template', /^[\w][\w./:@-]{0,200}$/, 'Give the E2B template that has the CLI installed.', true);
    rt.domain = field('domain', /^[a-z0-9.-]{1,200}$/, 'That sandbox domain is not valid.', false);
    rt.envdUrl = field('envdUrl', /^https?:\/\/[^\s'"]{1,300}$/, 'That sandbox URL is not valid.', false).replace(/\/+$/, '');
    const timeout = Number(input?.timeoutSec || 0);
    if (timeout && (!Number.isInteger(timeout) || timeout < 60 || timeout > 30 * 86400)) throw new Error('The sandbox timeout must be 60 seconds to 30 days.');
    if (timeout) rt.timeoutSec = timeout;
  }
  if (input?.env !== undefined && input?.env !== null) {
    if (typeof input.env !== 'object' || Array.isArray(input.env)) throw new Error('Sandbox environment must be NAME: value pairs.');
    const env = {};
    for (const [k, v] of Object.entries(input.env)) {
      if (!/^[A-Za-z_][A-Za-z0-9_]{0,100}$/.test(k) || typeof v !== 'string' || v.length > 10000) throw new Error(`Sandbox environment variable ${clip(k, 40)} is not valid.`);
      env[k] = v;
    }
    if (Object.keys(env).length) rt.env = env;
  }
  for (const key of Object.keys(rt)) if (rt[key] === '') delete rt[key];
  return rt;
}
// What runs.json keeps about a runtime: no key, no environment values.
function publicRuntime(rt) {
  const {apiKey, env, ...rest} = rt;
  return rest;
}

// ----------------------------------------------------------- scripts --
function cliArgv(run, prompt, resume) {
  // A prompt that starts with "-" would be read as an option; a leading space is harmless.
  const text = prompt.startsWith('-') ? ` ${prompt}` : prompt;
  const cli = run.runtime.cli || run.provider;
  if (run.provider === 'claude') {
    return [cli, '-p', text, '--output-format', 'stream-json', '--verbose', '--permission-mode', run.permissionMode,
      ...(run.model ? ['--model', run.model] : []), ...(resume ? ['--resume', run.sessionId] : [])];
  }
  const sandbox = CODEX_MODES[run.permissionMode];
  const common = ['--json', '--skip-git-repo-check', ...(run.model ? ['-m', run.model] : [])];
  // `codex exec resume` takes the sandbox from before the subcommand (developers.openai.com/codex/noninteractive).
  return resume ? [cli, 'exec', ...sandbox, 'resume', ...common, run.sessionId, text] : [cli, 'exec', ...sandbox, ...common, text];
}
// The segment script runs detached; it records the CLI's pid and exit code.
function segmentScript(run, argv) {
  const d = runDir(run.id);
  return [
    'PATH="$HOME/.local/bin:$HOME/.npm-global/bin:$HOME/bin:/usr/local/bin:$PATH"; export PATH',
    `cd ${remotePath(run.workspace)} || exit 97`,
    `${argv.map(shq).join(' ')} &`,
    `echo $! > ${d}/cli.pid`,
    'wait $!',
    `echo $? > ${d}/exit`,
  ].join('\n');
}
// Writes the segment script and starts it with nohup (and setsid when the
// remote has it) so it outlives the SSH connection or exec call.
function launchScript(run, n, argv) {
  const d = runDir(run.id), seg = `${d}/seg-${n}.sh`;
  const start = prefix => `  nohup ${prefix}sh ${seg} >> ${d}/out.jsonl 2>> ${d}/err.log < /dev/null &`;
  return [
    `mkdir -p ${d} || exit 1`,
    `printf '%s\\n' ${shq(segmentScript(run, argv))} > ${seg} || exit 1`,
    `rm -f ${d}/exit ${d}/pid ${d}/cli.pid`,
    `: > ${d}/err.log`,
    `touch ${d}/out.jsonl`,
    'if command -v setsid >/dev/null 2>&1; then',
    start('setsid '),
    'else',
    start(''),
    'fi',
    `echo $! > ${d}/pid`,
    'printf \'started %s\\n\' "$!"',
  ].join('\n');
}
// Liveness first, then new output: once the wrapper is gone the file is complete.
function pollScript(run, marker, max) {
  const d = runDir(run.id);
  return [
    `if [ -s ${d}/pid ] && kill -0 "$(cat ${d}/pid)" 2>/dev/null; then echo alive; else echo dead; fi`,
    `cat ${d}/exit 2>/dev/null || echo none`,
    `wc -c 2>/dev/null < ${d}/out.jsonl || echo 0`,
    `printf '%s\\n' ${shq(marker)}`,
    `tail -c +${run.offset + 1} ${d}/out.jsonl 2>/dev/null | head -c ${max}`,
    `printf '\\n%s\\n' ${shq(marker)}`,
    `tail -c 3000 ${d}/err.log 2>/dev/null`,
    'true',
  ].join('\n');
}
// TERM the process group (setsid made the wrapper its leader) or the pids, then KILL stragglers.
function stopScript(run) {
  const d = runDir(run.id);
  return [
    `for f in pid cli.pid; do p=$(cat ${d}/$f 2>/dev/null) || continue; [ -n "$p" ] || continue; kill -TERM -"$p" 2>/dev/null || kill -TERM "$p" 2>/dev/null; done`,
    'sleep 1',
    `for f in pid cli.pid; do p=$(cat ${d}/$f 2>/dev/null) || continue; [ -n "$p" ] || continue; if kill -0 "$p" 2>/dev/null; then kill -KILL -"$p" 2>/dev/null || kill -KILL "$p" 2>/dev/null; fi; done`,
    `echo stopped > ${d}/stopped`,
    'echo stopped',
  ].join('\n');
}
function parsePoll(buf, marker) {
  const open = Buffer.from(`${marker}\n`), close = Buffer.from(`\n${marker}\n`);
  const i1 = buf.indexOf(open);
  if (i1 < 0) throw new Error('The remote answered in an unexpected way.');
  const i2 = buf.indexOf(close, i1 + open.length);
  if (i2 < 0) throw new Error('The remote answer was cut short.');
  const [alive, exit, size] = buf.slice(0, i1).toString('utf8').split('\n').map(s => s.trim());
  return {alive: alive === 'alive', exit: exit === 'none' ? null : Number(exit), size: Number(size) || 0, out: buf.slice(i1 + open.length, i2), err: buf.slice(i2 + close.length).toString('utf8')};
}

// ----------------------------------------------------------- parsers --
// Claude Code's stream-json is what agent-hub's ClaudeSession already reads,
// so a ClaudeSession that never starts a process does the parsing.
function claudeParser(run, emit) {
  const s = new ClaudeSession({name: run.account, provider: 'claude', role: 'main'}, {workspace: run.workspace, resumeId: run.sessionId || ''});
  s.write = () => {};
  s.on('event', ({session, ...event}) => emit(event));
  return m => {
    if (m.type === 'system' && m.subtype === 'init' && m.session_id) run.sessionId = String(m.session_id);
    s.handle(m);
  };
}
// `codex exec --json` events (developers.openai.com/codex/noninteractive):
// thread.started, turn.started/completed/failed, item.started/updated/completed, error.
function codexParser(run, emit) {
  let text = '', lastError = '', started = 0;
  const status = (item, phase) => phase === 'completed' ? (item.status === 'failed' || item.exit_code ? 'failed' : 'completed') : 'running';
  const item = (it, phase) => {
    if (!it) return;
    switch (it.type) {
      case 'agent_message': if (phase === 'completed') { text = String(it.text || ''); emit({kind: 'text_final', text}); } break;
      case 'reasoning': if (phase === 'completed' && it.text) emit({kind: 'reasoning_delta', text: String(it.text)}); break;
      case 'command_execution': emit({kind: 'tool', id: it.id, name: 'Command', input: String(it.command || ''), output: phase === 'completed' ? tail(it.aggregated_output, 4000) : undefined, status: status(it, phase)}); break;
      case 'file_change': emit({kind: 'tool', id: it.id, name: 'Edit files', input: (it.changes || []).map(c => c.path).filter(Boolean).join(', '), status: status(it, phase)}); break;
      case 'mcp_tool_call': emit({kind: 'tool', id: it.id, name: `${it.server || 'tool'} · ${it.tool || ''}`, input: '', status: status(it, phase)}); break;
      case 'web_search': emit({kind: 'tool', id: it.id, name: 'Web search', input: String(it.query || ''), status: phase === 'completed' ? 'completed' : 'running'}); break;
      case 'todo_list': emit({kind: 'plan', items: (it.items || []).slice(0, 50).map(t => ({text: clip(String(t.text || ''), 500), status: t.completed ? 'completed' : 'pending'})).filter(t => t.text)}); break;
      case 'error': if (it.message) emit({kind: 'error', message: String(it.message)}); break;
    }
  };
  return m => {
    switch (m.type) {
      case 'thread.started': run.sessionId = String(m.thread_id || run.sessionId); if (run.segments.length <= 1) emit({kind: 'info', text: 'Connected · Codex'}); break;
      case 'turn.started': started = Date.now(); text = ''; break;
      case 'item.started': item(m.item, 'running'); break;
      case 'item.updated': if (m.item?.type === 'todo_list') item(m.item, 'running'); break;
      case 'item.completed': item(m.item, 'completed'); break;
      case 'error': lastError = String(m.message || 'Codex reported an error.'); emit({kind: 'error', message: lastError}); break;
      case 'turn.completed':
      case 'turn.failed': {
        const u = m.usage || {}, ok = m.type === 'turn.completed';
        const turn = {costUsd: 0, input: Math.max(0, (u.input_tokens || 0) - (u.cached_input_tokens || 0)), output: u.output_tokens || 0, cacheRead: u.cached_input_tokens || 0, cacheWrite: 0, durationMs: started ? Date.now() - started : 0};
        emit({kind: 'stats', turn});
        const error = ok ? '' : String(m.error?.message || lastError || 'The turn failed.');
        emit({kind: 'turn_end', ok, text, error, limit: !ok && /usage limit|rate limit|429/i.test(error), costUsd: 0});
        lastError = '';
        break;
      }
    }
  };
}

// ---------------------------------------------------------- backends --
// One small interface for every place a run can live:
//   createSandbox()  make (or find) the machine; SSH hosts already exist
//   exec(script)     run a POSIX sh script there -> {code, stdout: Buffer, stderr}
//   readFile(file, offset, max)  bytes from offset (via exec + tail -c)
//   destroy()        delete the machine (SSH: nothing to delete)
//   idle()/wake()    park a sandbox between segments and bring it back
//   keepAlive()      push out a sandbox's expiry while the app is open
class Backend {
  async createSandbox() {}
  async destroy() {}
  async idle() {}
  async wake() {}
  async keepAlive() {}
  async readFile(file, offset = 0, max = READ_CHUNK) {
    const r = await this.exec(`tail -c +${Math.max(0, offset) + 1} ${file} 2>/dev/null | head -c ${max}; true`);
    return r.stdout;
  }
}
class SshBackend extends Backend {
  constructor(rt, {binaries, timeoutMs}) { super(); this.rt = rt; this.binaries = binaries; this.timeoutMs = timeoutMs; }
  get label() { return this.rt.host; }
  // The script goes over stdin to `sh -s`, so no command line limits apply.
  exec(script, {timeoutMs = this.timeoutMs} = {}) {
    return new Promise((resolve, reject) => {
      let bin;
      try { bin = this.binaries('ssh'); } catch (error) { reject(error); return; }
      const args = [...bin.prefix, '-T', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=20', ...(this.rt.port ? ['-p', String(this.rt.port)] : []), this.rt.host, 'sh -s'];
      const child = spawn(bin.command, args, {windowsHide: true, stdio: ['pipe', 'pipe', 'pipe'], env: cleanEnv()});
      const out = [], err = [];
      let done = false;
      const timer = setTimeout(() => { if (done) return; done = true; try { child.kill(); } catch {} reject(new Error(`${this.rt.host} did not answer in time.`)); }, timeoutMs);
      child.stdout.on('data', d => out.push(d)); child.stderr.on('data', d => err.push(d));
      child.on('error', error => { if (done) return; done = true; clearTimeout(timer); reject(error); });
      child.on('close', code => { if (done) return; done = true; clearTimeout(timer); resolve({code, stdout: Buffer.concat(out), stderr: Buffer.concat(err).toString('utf8')}); });
      child.stdin.on('error', () => {});
      child.stdin.end(script);
    });
  }
}
// Shared HTTP plumbing; API keys are redacted from anything that could be shown.
class HttpBackend extends Backend {
  constructor(rt, run, {fetch, waitMs, timeoutMs}) {
    super(); this.rt = rt; this.run = run; this.fetch = fetch; this.waitMs = waitMs; this.timeoutMs = timeoutMs;
    if (typeof fetch !== 'function') throw new Error('This app has no HTTP client for cloud sandboxes.');
  }
  redact(text) { let s = String(text || ''); for (const secret of [this.rt.apiKey, this.token].filter(Boolean)) s = s.split(secret).join('***'); return s; }
  async request(method, url, {headers = {}, body, ok = []} = {}) {
    let res;
    try {
      res = await this.fetch(url, {method, headers: {...this.authHeaders(), ...(body !== undefined ? {'Content-Type': 'application/json'} : {}), ...headers}, body: body !== undefined ? JSON.stringify(body) : undefined, signal: AbortSignal.timeout(this.timeoutMs)});
    } catch (error) { throw new Error(`${this.label}: ${this.redact(error.message)}`); }
    const text = await res.text().catch(() => '');
    if (!res.ok && !ok.includes(res.status)) {
      const error = new Error(`${this.label} ${method} ${new URL(url).pathname} failed (${res.status}): ${clip(this.redact(text), 300)}`);
      error.status = res.status;
      throw error;
    }
    try { return text ? JSON.parse(text) : {}; } catch { return {}; }
  }
  sleep() { return new Promise(resolve => setTimeout(resolve, this.waitMs)); }
}
// Daytona REST API (www.daytona.io/docs/openapi.json, toolbox-openapi.json):
// POST /sandbox, GET /sandbox/{id}, POST /sandbox/{id}/stop|start, DELETE /sandbox/{id};
// toolbox at {toolboxProxyUrl}/{id}: POST /process/execute {command, timeout} -> {exitCode, result}.
class DaytonaBackend extends HttpBackend {
  get label() { return 'Daytona'; }
  get api() { return this.rt.apiUrl || 'https://app.daytona.io/api'; }
  authHeaders() { return {Authorization: `Bearer ${this.rt.apiKey}`, ...(this.rt.organizationId ? {'X-Daytona-Organization-ID': this.rt.organizationId} : {})}; }
  get id() { return this.run.sandbox?.id; }
  async createSandbox() {
    if (this.id) return;
    const body = {labels: {'overkill-run': this.run.id}, autoStopInterval: 0};
    if (this.rt.snapshot) body.snapshot = this.rt.snapshot;
    else if (this.rt.image) body.buildInfo = {dockerfileContent: `FROM ${this.rt.image}\n`};
    if (this.rt.user) body.user = this.rt.user;
    if (this.rt.env) body.env = this.rt.env;
    const sb = await this.request('POST', `${this.api}/sandbox`, {body});
    if (!sb.id) throw new Error('Daytona did not return a sandbox id.');
    this.run.sandbox = {id: String(sb.id), toolboxUrl: String(sb.toolboxProxyUrl || '')};
    await this.waitStarted(sb);
  }
  async waitStarted(sb) {
    const deadline = Date.now() + 10 * 60 * 1000;
    for (;;) {
      if (sb.toolboxProxyUrl) this.run.sandbox.toolboxUrl = String(sb.toolboxProxyUrl);
      if (sb.state === 'started') return;
      if (['error', 'build_failed', 'destroyed', 'destroying'].includes(sb.state)) throw new Error(`The Daytona sandbox did not start (${sb.state}${sb.errorReason ? `: ${clip(sb.errorReason, 300)}` : ''}).`);
      if (Date.now() > deadline) throw new Error('The Daytona sandbox took more than 10 minutes to start.');
      await this.sleep();
      sb = await this.request('GET', `${this.api}/sandbox/${encodeURIComponent(this.id)}`);
    }
  }
  toolbox() { return `${(this.run.sandbox?.toolboxUrl || 'https://proxy.app.daytona.io/toolbox').replace(/\/+$/, '')}/${encodeURIComponent(this.id)}`; }
  async exec(script, {timeoutMs = this.timeoutMs} = {}) {
    if (!this.id) throw new Error('This run has no Daytona sandbox.');
    const r = await this.request('POST', `${this.toolbox()}/process/execute`, {body: {command: `bash -lc ${shq(script)}`, timeout: Math.ceil(timeoutMs / 1000)}});
    return {code: Number.isInteger(r.exitCode) ? r.exitCode : 0, stdout: Buffer.from(String(r.result || ''), 'utf8'), stderr: ''};
  }
  async idle() { if (this.id) await this.request('POST', `${this.api}/sandbox/${encodeURIComponent(this.id)}/stop`); }
  async wake() {
    const sb = await this.request('GET', `${this.api}/sandbox/${encodeURIComponent(this.id)}`);
    if (sb.state === 'started') return this.waitStarted(sb);
    await this.request('POST', `${this.api}/sandbox/${encodeURIComponent(this.id)}/start`);
    return this.waitStarted(await this.request('GET', `${this.api}/sandbox/${encodeURIComponent(this.id)}`));
  }
  async destroy() { if (this.id) await this.request('DELETE', `${this.api}/sandbox/${encodeURIComponent(this.id)}`, {ok: [404]}); }
}
// E2B (github.com/e2b-dev/E2B spec/openapi.yml, spec/envd): control plane at
// api.e2b.app with X-API-Key: POST /v2/sandboxes, GET|DELETE /sandboxes/{id},
// POST /sandboxes/{id}/timeout|pause|connect. Commands go to envd on port
// 49983 as the Connect RPC process.Process/Start (server stream, JSON codec).
class E2BBackend extends HttpBackend {
  get label() { return 'E2B'; }
  get api() { return this.rt.apiUrl || 'https://api.e2b.app'; }
  authHeaders() { return {'X-API-Key': this.rt.apiKey}; }
  get id() { return this.run.sandbox?.id; }
  get timeoutSec() { return this.rt.timeoutSec || 3600; }
  envdUrl() { return this.rt.envdUrl || `https://49983-${this.id}.${this.run.sandbox?.domain || this.rt.domain || 'e2b.app'}`; }
  adopt(sb) {
    if (sb.envdAccessToken) this.token = String(sb.envdAccessToken);
    if (sb.domain) this.run.sandbox.domain = String(sb.domain);
  }
  async createSandbox() {
    if (this.id) return;
    const body = {templateID: this.rt.template, timeout: this.timeoutSec, metadata: {'overkill-run': this.run.id}};
    if (this.rt.env) body.envVars = this.rt.env;
    let sb;
    try { sb = await this.request('POST', `${this.api}/v2/sandboxes`, {body}); }
    catch (error) { if (error.status !== 404) throw error; sb = await this.request('POST', `${this.api}/sandboxes`, {body}); }
    if (!sb.sandboxID) throw new Error('E2B did not return a sandbox id.');
    this.run.sandbox = {id: String(sb.sandboxID), domain: ''};
    this.adopt(sb);
    this.lastKeepAlive = Date.now();
  }
  async ensureToken() { if (!this.token) this.adopt(await this.request('GET', `${this.api}/sandboxes/${encodeURIComponent(this.id)}`)); }
  async exec(script, {timeoutMs = this.timeoutMs} = {}) {
    if (!this.id) throw new Error('This run has no E2B sandbox.');
    await this.ensureToken();
    const json = Buffer.from(JSON.stringify({process: {cmd: '/bin/bash', args: ['-l', '-c', script], envs: {}}, stdin: false}));
    const frame = Buffer.alloc(5 + json.length); frame.writeUInt8(0, 0); frame.writeUInt32BE(json.length, 1); json.copy(frame, 5);
    const user = this.rt.user || 'user';
    const headers = {'Content-Type': 'application/connect+json', 'Connect-Protocol-Version': '1', 'E2b-Sandbox-Id': this.id, 'E2b-Sandbox-Port': '49983', Authorization: `Basic ${Buffer.from(`${user}:`).toString('base64')}`, ...(this.token ? {'X-Access-Token': this.token} : {})};
    let res;
    try { res = await this.fetch(`${this.envdUrl()}/process.Process/Start`, {method: 'POST', headers, body: frame, signal: AbortSignal.timeout(timeoutMs)}); }
    catch (error) { throw new Error(`E2B: ${this.redact(error.message)}`); }
    const buf = Buffer.from(await res.arrayBuffer());
    if (!res.ok) throw new Error(`E2B sandbox command failed (${res.status}): ${clip(this.redact(buf.toString('utf8')), 300)}`);
    const stdout = [], stderr = [];
    let code = null;
    for (let at = 0; at + 5 <= buf.length;) {
      const flags = buf.readUInt8(at), len = buf.readUInt32BE(at + 1);
      const msg = JSON.parse(buf.slice(at + 5, at + 5 + len).toString('utf8') || '{}');
      at += 5 + len;
      if (flags & 0x02) { if (msg.error) throw new Error(`E2B sandbox command failed: ${clip(this.redact(msg.error.message || msg.error.code), 300)}`); continue; }
      const ev = msg.event || {};
      if (ev.data?.stdout) stdout.push(Buffer.from(ev.data.stdout, 'base64'));
      if (ev.data?.stderr) stderr.push(Buffer.from(ev.data.stderr, 'base64'));
      if (ev.end) code = Number(ev.end.exitCode || 0);
    }
    return {code: code === null ? -1 : code, stdout: Buffer.concat(stdout), stderr: Buffer.concat(stderr).toString('utf8')};
  }
  // Each call restarts the sandbox's expiry clock; once the app is closed the
  // sandbox lives timeoutSec more (E2B caps this by plan).
  async keepAlive() {
    if (!this.id || (this.lastKeepAlive && Date.now() - this.lastKeepAlive < 60000)) return;
    this.lastKeepAlive = Date.now();
    await this.request('POST', `${this.api}/sandboxes/${encodeURIComponent(this.id)}/timeout`, {body: {timeout: this.timeoutSec}});
  }
  async idle() { if (this.id) await this.request('POST', `${this.api}/sandboxes/${encodeURIComponent(this.id)}/pause`, {ok: [409]}); }
  async wake() { this.adopt(await this.request('POST', `${this.api}/sandboxes/${encodeURIComponent(this.id)}/connect`, {body: {timeout: this.timeoutSec}})); this.lastKeepAlive = Date.now(); }
  async destroy() { if (this.id) await this.request('DELETE', `${this.api}/sandboxes/${encodeURIComponent(this.id)}`, {ok: [404]}); }
}

// -------------------------------------------------------------- runs --
class RemoteRuns extends EventEmitter {
  constructor({file, binaries = findBinary, fetch = globalThis.fetch, now = () => Date.now(), tickMs = 5000, resolveRuntime = null, readChunk = READ_CHUNK, execTimeoutMs = 60000, waitMs = 2000, idleCloud = true} = {}) {
    super();
    this.file = file; this.binaries = binaries; this.fetch = fetch; this.now = now; this.tickMs = tickMs;
    this.resolveRuntime = resolveRuntime; this.readChunk = readChunk; this.execTimeoutMs = execTimeoutMs; this.waitMs = waitMs; this.idleCloud = idleCloud;
    this.runs = []; this.timer = null; this.locks = new Map(); this.secrets = new Map(); this.backends = new Map(); this.parsers = new Map();
    this.marker = `@@overkill-${crypto.randomBytes(8).toString('hex')}@@`;
    this.saving = Promise.resolve();
  }
  async load() {
    try { const data = JSON.parse(await fsp.readFile(this.file, 'utf8')); this.runs = Array.isArray(data) ? data.filter(r => r && typeof r.id === 'string' && r.runtime).slice(0, MAX_RUNS) : []; }
    catch { this.runs = []; }
    for (const run of this.runs) {
      if (run.status === 'starting' && !run.segments?.length) { run.status = 'failed'; run.error = 'The app closed while this run was starting. Start it again.'; }
    }
    // Runs that were going when the app closed pick up from their saved offset.
    if (this.runs.some(r => LIVE.includes(r.status))) this.startPolling();
    return this.list();
  }
  save() {
    const write = async () => {
      await fsp.mkdir(path.dirname(this.file), {recursive: true, mode: 0o700});
      const temp = `${this.file}.${process.pid}.tmp`;
      await fsp.writeFile(temp, JSON.stringify(this.runs, null, 2), {mode: 0o600});
      await fsp.rename(temp, this.file);
    };
    this.saving = this.saving.then(write, write);
    return this.saving.then(() => { this.emit('change', this.list()); });
  }
  where(run) { return run.runtime.type === 'ssh' ? run.runtime.host : `${run.runtime.type === 'e2b' ? 'E2B' : 'Daytona'} sandbox${run.sandbox?.id ? ` ${run.sandbox.id}` : ''}`; }
  view(run) {
    return {
      id: run.id, runtime: run.runtime.name, runtimeType: run.runtime.type, where: this.where(run), account: run.account, provider: run.provider,
      model: run.model, permissionMode: run.permissionMode, workspace: run.workspace, prompt: clip(run.prompt, 300), status: run.status,
      startedAt: run.startedAt, lastEventAt: run.lastEventAt, costUsd: Math.round((run.stats?.costUsd || 0) * 1e6) / 1e6, stats: {...run.stats},
      lastAnswer: clip(run.lastAnswer, 4000), sessionId: run.sessionId, error: run.error, needsLogin: !!run.needsLogin, unreachable: run.unreachable || '',
      sandboxId: run.sandbox?.id || '',
      segments: run.segments.map(s => ({n: s.n, prompt: clip(s.prompt, 300), status: s.status, startedAt: s.startedAt, endedAt: s.endedAt, costUsd: s.costUsd, error: s.error})),
    };
  }
  list() { return this.runs.map(r => this.view(r)); }
  find(id) { const run = this.runs.find(r => r.id === id); if (!run) throw new Error('That remote run is gone.'); return run; }
  get(id) { return this.view(this.find(id)); }
  // One operation per run at a time (start, poll, continue, stop, remove).
  lock(id, fn) {
    const prev = this.locks.get(id) || Promise.resolve();
    const next = prev.then(fn, fn);
    const held = next.catch(() => {});
    this.locks.set(id, held);
    held.then(() => { if (this.locks.get(id) === held) this.locks.delete(id); });
    return next;
  }
  out(run, event) { run.lastEventAt = this.now(); this.emit('event', {run: run.id, ...event}); }
  setStatus(run, status) { if (run.status === status) return; run.status = status; this.out(run, {kind: 'status', status}); }
  async backend(run) {
    if (this.backends.has(run.id)) return this.backends.get(run.id);
    let rt = this.secrets.get(run.id);
    if (!rt && CLOUD.includes(run.runtime.type)) {
      const found = this.resolveRuntime ? await this.resolveRuntime(run.runtime.name) : null;
      if (!found?.apiKey) throw new Error(`The API key for ${run.runtime.name} is not available. Save it in that runtime's settings again.`);
      rt = checkTarget({...run.runtime, ...found, name: run.runtime.name, type: run.runtime.type});
      this.secrets.set(run.id, rt);
    }
    rt = rt || run.runtime;
    const opts = {binaries: this.binaries, fetch: this.fetch, waitMs: this.waitMs, timeoutMs: this.execTimeoutMs};
    const b = rt.type === 'ssh' ? new SshBackend(rt, opts) : rt.type === 'daytona' ? new DaytonaBackend(rt, run, opts) : new E2BBackend(rt, run, opts);
    this.backends.set(run.id, b);
    return b;
  }
  parser(run) {
    let p = this.parsers.get(run.id);
    if (!p) {
      const emit = event => this.onEvent(run, event);
      p = run.provider === 'claude' ? claudeParser(run, emit) : codexParser(run, emit);
      this.parsers.set(run.id, p);
    }
    return p;
  }
  onEvent(run, event) {
    if (['status', 'options', 'mcp', 'context'].includes(event.kind)) return;
    const seg = run.segments[run.segments.length - 1];
    if (event.kind === 'stats') {
      const turn = event.turn || {};
      run.stats = run.stats || emptyStats();
      run.stats.turns += 1;
      for (const key of ['costUsd', 'input', 'output', 'cacheRead', 'cacheWrite', 'durationMs']) run.stats[key] += Number(turn[key]) || 0;
      if (seg) seg.costUsd = Math.round((seg.costUsd + (Number(turn.costUsd) || 0)) * 1e6) / 1e6;
      this.out(run, {kind: 'stats', stats: {...run.stats}, turn});
      return;
    }
    if (event.kind === 'turn_end') {
      run.lastAnswer = clip(event.text || run.lastAnswer, 20000);
      if (seg) seg.result = {ok: !!event.ok, error: String(event.error || '')};
      this.out(run, {...event, totalCostUsd: run.stats.costUsd});
      return;
    }
    this.out(run, event);
  }
  async start(input) {
    if (this.runs.length >= MAX_RUNS) throw new Error(`At most ${MAX_RUNS} remote runs. Remove finished ones first.`);
    const provider = String(input?.provider || 'claude');
    if (!LABEL[provider]) throw new Error('Choose Claude Code or Codex.');
    const rt = checkTarget(input?.runtime);
    const account = validName(String(input?.account || ''));
    const workspace = validRemotePath(input?.workspace || rt.path || '~');
    const prompt = validPrompt(input?.prompt);
    const now = this.now();
    const run = {
      id: `r${crypto.randomBytes(6).toString('hex')}`, runtime: publicRuntime(rt), account, provider, model: validModel(input?.model),
      permissionMode: validMode(provider, input?.permissionMode), workspace, prompt: clip(prompt, 8000), status: 'starting', startedAt: now, lastEventAt: now,
      stats: emptyStats(), lastAnswer: '', sessionId: '', segments: [], offset: 0, error: '', needsLogin: false, sandbox: null,
    };
    this.runs.push(run);
    this.secrets.set(run.id, rt);
    await this.save();
    try { await this.lock(run.id, () => this.launch(run, prompt)); }
    catch (error) {
      run.status = 'failed'; run.error = error.message;
      this.out(run, {kind: 'error', message: error.message});
      this.out(run, {kind: 'status', status: 'failed'});
      await this.save();
      throw error;
    }
    return this.view(run);
  }
  async launch(run, prompt) {
    const b = await this.backend(run);
    if (CLOUD.includes(run.runtime.type)) {
      if (!run.sandbox?.id) {
        this.out(run, {kind: 'info', text: `Creating a ${b.label} sandbox…`});
        try { await b.createSandbox(); } finally { await this.save(); }
      } else if (run.sandbox.idle) {
        this.out(run, {kind: 'info', text: `Waking the ${b.label} sandbox…`});
        await b.wake(); run.sandbox.idle = false;
      }
    }
    const n = run.segments.length + 1;
    const res = await b.exec(launchScript(run, n, cliArgv(run, prompt, n > 1)));
    const stdout = res.stdout.toString('utf8');
    if (res.code !== 0 || !/started \d+/.test(stdout)) throw new Error(`Could not start the run on ${this.where(run)}: ${tail(res.stderr || stdout, 600) || `exit ${res.code}`}`);
    run.segments.push({n, prompt: clip(prompt, 2000), startedAt: this.now(), endedAt: 0, status: 'running', costUsd: 0, error: ''});
    run.error = ''; run.needsLogin = false; run.unreachable = '';
    this.parsers.delete(run.id);
    this.setStatus(run, 'running');
    this.out(run, {kind: 'message', role: 'user', text: prompt});
    await this.save();
    this.startPolling();
  }
  // Resume the same conversation as a new detached segment of this run.
  async continue(id, prompt) {
    const run = this.find(id);
    validPrompt(prompt);
    return this.lock(id, async () => {
      if (LIVE.includes(run.status)) throw new Error('Wait for the run to finish, or stop it first.');
      if (!run.sessionId) throw new Error('This run never started a conversation, so there is nothing to continue. Start a new run.');
      try { await this.launch(run, prompt); }
      catch (error) { this.out(run, {kind: 'error', message: error.message}); throw error; }
      return this.view(run);
    });
  }
  async stop(id) {
    const run = this.find(id);
    return this.lock(id, async () => {
      if (!LIVE.includes(run.status)) return this.view(run);
      const b = await this.backend(run);
      let res;
      try { res = await b.exec(stopScript(run)); }
      catch (error) { throw new Error(`Could not reach ${this.where(run)} to stop the run: ${error.message}`); }
      if (res.code !== 0) throw new Error(`Could not stop the run on ${this.where(run)}: ${tail(res.stderr, 400)}`);
      const seg = run.segments[run.segments.length - 1];
      if (seg) { seg.status = 'stopped'; seg.endedAt = this.now(); }
      this.setStatus(run, 'stopped');
      await this.parkSandbox(run, b);
      await this.save();
      return this.view(run);
    });
  }
  // Stops the run, deletes its remote folder (or the whole sandbox) and forgets it.
  async remove(id, {force = false} = {}) {
    const run = this.find(id);
    await this.lock(id, async () => {
      try {
        const b = await this.backend(run);
        if (LIVE.includes(run.status)) await b.exec(stopScript(run));
        if (CLOUD.includes(run.runtime.type)) await b.destroy();
        else await b.exec(`rm -rf ${runDir(run.id)}; true`);
      } catch (error) {
        if (!force) throw new Error(`Could not clean up on ${this.where(run)}: ${error.message}`);
      }
      this.runs = this.runs.filter(r => r.id !== id);
      for (const map of [this.secrets, this.backends, this.parsers]) map.delete(id);
      await this.save();
    });
    return {removed: true};
  }
  // Re-reads the run's output from the start (last 4 MB) for a transcript view; emits nothing.
  async history(id) {
    const run = this.find(id);
    const b = await this.backend(run);
    const buf = await b.readFile(`${runDir(run.id)}/out.jsonl`, Math.max(0, run.offset - HISTORY_BYTES), HISTORY_BYTES);
    const events = [], shadow = {...run, segments: [], sessionId: '', stats: emptyStats()};
    let parse = null, seg = 0;
    const collect = event => { if (!['status', 'options', 'mcp', 'context', 'stats'].includes(event.kind)) events.push(event); };
    for (const line of buf.toString('utf8').split('\n')) {
      let m; try { m = JSON.parse(line); } catch { continue; }
      const fresh = (m.type === 'system' && m.subtype === 'init') || m.type === 'thread.started';
      if (fresh || !parse) {
        if (fresh) { shadow.segments.push({}); const s = run.segments[seg++]; if (s) events.push({kind: 'message', role: 'user', text: s.prompt}); }
        shadow.sessionId = shadow.segments.length > 1 ? run.sessionId : '';
        parse = run.provider === 'claude' ? claudeParser(shadow, collect) : codexParser(shadow, collect);
      }
      parse(m);
    }
    return events;
  }
  async pollRun(run) {
    const b = await this.backend(run);
    if (CLOUD.includes(run.runtime.type)) await b.keepAlive().catch(() => {});
    let res;
    try {
      res = await b.exec(pollScript(run, this.marker, this.readChunk));
      if (res.code !== 0) throw new Error(tail(res.stderr || res.stdout.toString('utf8'), 400) || `exit ${res.code}`);
    } catch (error) {
      const message = `Cannot reach ${this.where(run)} right now (the run keeps going there): ${error.message}`;
      if (run.unreachable !== message) { run.unreachable = message; this.out(run, {kind: 'info', text: message}); await this.save(); }
      return;
    }
    const poll = parsePoll(res.stdout, this.marker);
    const changed = !!run.unreachable;
    run.unreachable = '';
    let chunk = poll.out;
    const end = chunk.lastIndexOf(0x0a);
    const whole = run.offset + chunk.length >= poll.size;
    // A last line without a newline is only taken once the process has exited.
    // A single line longer than a whole read is skipped rather than stalling the run.
    const take = (!poll.alive && whole) || (end < 0 && chunk.length >= this.readChunk) ? chunk.length : end + 1;
    chunk = chunk.slice(0, take);
    run.offset += take;
    const parse = this.parser(run);
    for (const line of chunk.toString('utf8').split('\n')) {
      if (!line.trim()) continue;
      let m; try { m = JSON.parse(line); } catch { continue; }
      try { parse(m); } catch {}
    }
    if (!poll.alive && run.offset >= poll.size) await this.finish(run, b, poll);
    else if (take || changed) await this.save();
  }
  async finish(run, b, poll) {
    const seg = run.segments[run.segments.length - 1];
    const result = seg?.result;
    let status, error = '';
    if (result) { status = result.ok ? 'finished' : 'failed'; error = result.ok ? '' : result.error; }
    else {
      status = 'failed';
      const err = tail(poll.err, 1500);
      error = `${LABEL[run.provider]} on ${this.where(run)} ended${poll.exit !== null ? ` (exit ${poll.exit})` : ''} without finishing.${err ? `\n${err}` : ''}`;
    }
    if (status === 'failed' && (NOT_SIGNED_IN.test(error) || NOT_SIGNED_IN.test(poll.err))) {
      run.needsLogin = true;
      error = `${LABEL[run.provider]} on ${this.where(run)} is not signed in. Sign in there first (${run.provider === 'claude' ? 'run `claude` and use /login' : 'run `codex login`'}), then start the run again. ${tail(error, 400)}`;
    }
    if (seg) { seg.status = status; seg.endedAt = this.now(); seg.error = error; delete seg.result; }
    run.error = error;
    if (status === 'failed' && !result) this.out(run, {kind: 'error', message: error});
    this.setStatus(run, status);
    this.parsers.delete(run.id);
    await this.parkSandbox(run, b);
    await this.save();
  }
  // Between segments a sandbox is stopped (Daytona) or paused (E2B); continue() wakes it.
  async parkSandbox(run, b) {
    if (!this.idleCloud || !CLOUD.includes(run.runtime.type) || !run.sandbox?.id) return;
    try { await b.idle(); run.sandbox.idle = true; } catch (error) { this.out(run, {kind: 'info', text: `Could not park the sandbox: ${error.message}`}); }
  }
  async tick() {
    const due = this.runs.filter(r => LIVE.includes(r.status) && r.segments.length && !this.locks.has(r.id));
    await Promise.all(due.map(run => this.lock(run.id, () => this.pollRun(run)).catch(error => this.out(run, {kind: 'info', text: `Polling failed: ${error.message}`}))));
    return due.length;
  }
  startPolling() {
    if (this.timer) return;
    this.timer = setInterval(() => { if (!this.ticking) { this.ticking = true; this.tick().finally(() => { this.ticking = false; }); } }, this.tickMs);
    this.timer.unref?.();
  }
  stopPolling() { clearInterval(this.timer); this.timer = null; }
  // Stops polling and waits for in-flight work; remote runs keep going.
  async close() { this.stopPolling(); await Promise.all([...this.locks.values()]); await this.saving.catch(() => {}); }
}

module.exports = {RemoteRuns, checkTarget, publicRuntime, cliArgv, segmentScript, launchScript, pollScript, stopScript, parsePoll, shq, remotePath, SshBackend, DaytonaBackend, E2BBackend};
