'use strict';
// Security scan: runs the scanners that are installed on this computer over a
// workspace and returns their findings in one shape. gitleaks (secrets) always
// runs when installed. semgrep runs only with a rules file in the workspace, so
// no rules are downloaded. Dependency audits (npm audit, govulncheck) contact
// the npm registry or the Go vulnerability database, so they run only when asked.

const fs = require('node:fs'), fsp = require('node:fs/promises'), path = require('node:path'), os = require('node:os');
const {spawn} = require('node:child_process');

const MAX_FINDINGS = 300;

function isFile(file) { try { return fs.statSync(file).isFile(); } catch { return false; } }
function onPath(name, env = process.env) {
  const exts = process.platform === 'win32' ? String(env.PATHEXT || '.EXE;.CMD;.BAT').split(';').filter(Boolean).map(e => e.toLowerCase()) : [''];
  for (const dir of String(env.PATH || env.Path || '').split(path.delimiter).filter(Boolean)) {
    for (const ext of exts) { const candidate = path.join(dir, name + ext); if (isFile(candidate)) return candidate; }
  }
  return null;
}

function exec(command, args, {cwd, timeout = 300000, env = process.env} = {}) {
  return new Promise(resolve => {
    // .cmd/.bat shims (npm on Windows) need cmd.exe; the arguments here are fixed, never user text.
    const shim = process.platform === 'win32' && /\.(cmd|bat)$/i.test(command);
    const child = shim
      ? spawn(process.env.ComSpec || 'cmd.exe', ['/d', '/s', '/c', [command, ...args].map(a => (/[\s"]/.test(a) ? `"${a}"` : a)).join(' ')], {cwd, env, windowsHide: true, windowsVerbatimArguments: true})
      : spawn(command, args, {cwd, env, windowsHide: true});
    let stdout = '', stderr = '';
    child.stdout.on('data', d => { if (stdout.length < 64 * 1024 * 1024) stdout += d; });
    child.stderr.on('data', d => { if (stderr.length < 1024 * 1024) stderr += d; });
    const timer = setTimeout(() => { try { child.kill(); } catch {} stderr += `\ntimed out after ${Math.round(timeout / 1000)} s`; }, timeout);
    child.on('error', error => { clearTimeout(timer); resolve({code: -1, stdout, stderr: error.message}); });
    child.on('close', code => { clearTimeout(timer); resolve({code, stdout, stderr}); });
    child.stdin.end();
  });
}

const rel = (workspace, file) => { const r = path.relative(workspace, path.resolve(workspace, String(file || ''))); return r.startsWith('..') ? String(file || '') : r.split(path.sep).join('/'); };
const clip = (text, n) => { text = String(text ?? '').replace(/\s+/g, ' ').trim(); return text.length > n ? `${text.slice(0, n - 1)}…` : text; };

// govulncheck -format json prints a stream of pretty-printed objects.
function jsonStream(text) {
  const out = [];
  let depth = 0, start = -1, inString = false, escaped = false;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (inString) { if (escaped) escaped = false; else if (c === '\\') escaped = true; else if (c === '"') inString = false; continue; }
    if (c === '"') inString = true;
    else if (c === '{') { if (depth++ === 0) start = i; }
    else if (c === '}' && depth > 0 && --depth === 0) { try { out.push(JSON.parse(text.slice(start, i + 1))); } catch {} }
  }
  return out;
}

function gitleaksFindings(report, workspace) {
  return (Array.isArray(report) ? report : []).map(f => ({tool: 'gitleaks', severity: 'high', file: rel(workspace, f.File), line: Number(f.StartLine) || 0, rule: String(f.RuleID || 'secret'), message: clip(`${f.Description || 'Possible secret'}${f.Match ? `: ${f.Match}` : ''}`, 300)}));
}
function semgrepFindings(report, workspace) {
  return (report?.results || []).map(r => ({tool: 'semgrep', severity: String(r.extra?.severity || 'warning').toLowerCase(), file: rel(workspace, r.path), line: Number(r.start?.line) || 0, rule: String(r.check_id || 'rule'), message: clip(r.extra?.message, 300)}));
}
function npmFindings(report) {
  return Object.entries(report?.vulnerabilities || {}).map(([name, v]) => {
    const advisory = (v.via || []).find(x => x && typeof x === 'object');
    return {tool: 'npm audit', severity: String(v.severity || 'moderate'), file: 'package-lock.json', line: 0, rule: advisory?.url ? String(advisory.url).split('/').pop() : name, message: clip(`${name}${v.range ? ` ${v.range}` : ''}: ${advisory?.title || `depends on a vulnerable package (${(v.via || []).filter(x => typeof x === 'string').join(', ')})`}${v.fixAvailable ? ' (fix available)' : ''}`, 300)};
  });
}
function govulnFindings(stream) {
  const osv = new Map(), seen = new Map();
  for (const o of stream) if (o.osv?.id) osv.set(o.osv.id, o.osv);
  for (const o of stream) {
    const f = o.finding, top = f?.trace?.[0];
    if (!f?.osv || !top?.function || seen.has(f.osv)) continue; // only vulnerabilities the code actually calls
    seen.set(f.osv, {tool: 'govulncheck', severity: 'high', file: top.position?.filename || 'go.mod', line: Number(top.position?.line) || 0, rule: f.osv, message: clip(`${osv.get(f.osv)?.summary || f.osv} (${top.module}${top.package ? ` ${top.package}` : ''}.${top.function}${f.fixed_version ? `, fixed in ${f.fixed_version}` : ''})`, 300)});
  }
  return [...seen.values()];
}

const SEMGREP_CONFIGS = ['.semgrep.yml', '.semgrep.yaml', '.semgrep'];

async function scan({workspace, audits = false, env = process.env, find = name => onPath(name, env), run = exec} = {}) {
  if (typeof workspace !== 'string' || !path.isAbsolute(workspace) || !fs.existsSync(workspace)) throw new Error('Choose a workspace folder first.');
  const tools = [], findings = [];
  const record = (name, ran, list, note) => { tools.push({name, ran, count: list.length, note: note || ''}); findings.push(...list); };

  const gitleaks = find('gitleaks');
  if (!gitleaks) record('gitleaks', false, [], 'Not installed. Install gitleaks to scan for committed secrets.');
  else {
    const dir = await fsp.mkdtemp(path.join(os.tmpdir(), 'ok-scan-')), report = path.join(dir, 'gitleaks.json');
    try {
      let r = await run(gitleaks, ['dir', workspace, '--report-format', 'json', '--report-path', report, '--redact', '--no-banner', '--exit-code', '0', '--log-level', 'error'], {cwd: workspace, env});
      if (r.code !== 0 && /unknown command/i.test(r.stderr)) r = await run(gitleaks, ['detect', '--no-git', '--source', workspace, '--report-format', 'json', '--report-path', report, '--redact', '--no-banner', '--exit-code', '0', '--log-level', 'error'], {cwd: workspace, env});
      let parsed = null;
      try { parsed = JSON.parse(await fsp.readFile(report, 'utf8')); } catch {}
      if (r.code !== 0 && !parsed) record('gitleaks', false, [], `Failed: ${clip(r.stderr, 300)}`);
      else record('gitleaks', true, gitleaksFindings(parsed, workspace));
    } finally { await fsp.rm(dir, {recursive: true, force: true}).catch(() => {}); }
  }

  const semgrep = find('semgrep'), config = SEMGREP_CONFIGS.find(c => fs.existsSync(path.join(workspace, c)));
  if (!semgrep) record('semgrep', false, [], 'Not installed.');
  else if (!config) record('semgrep', false, [], 'Skipped: add a .semgrep.yml to this workspace to run your own rules (no rules are downloaded).');
  else {
    const r = await run(semgrep, ['scan', '--config', path.join(workspace, config), '--json', '--metrics', 'off', '--quiet', workspace], {cwd: workspace, env});
    let parsed = null;
    try { parsed = JSON.parse(r.stdout); } catch {}
    if (!parsed) record('semgrep', false, [], `Failed: ${clip(r.stderr, 300)}`);
    else record('semgrep', true, semgrepFindings(parsed, workspace));
  }

  const npm = find('npm');
  if (!fs.existsSync(path.join(workspace, 'package-lock.json'))) {} // not a Node project with a lockfile
  else if (!audits) record('npm audit', false, [], 'Skipped: dependency audits contact the npm registry. Turn them on to run.');
  else if (!npm) record('npm audit', false, [], 'npm is not installed.');
  else {
    const r = await run(npm, ['audit', '--json'], {cwd: workspace, env});
    let parsed = null;
    try { parsed = JSON.parse(r.stdout); } catch {}
    if (!parsed || parsed.error) record('npm audit', false, [], `Failed: ${clip(parsed?.error?.summary || r.stderr, 300)}`);
    else record('npm audit', true, npmFindings(parsed));
  }

  if (fs.existsSync(path.join(workspace, 'go.mod'))) {
    const gov = find('govulncheck');
    if (!audits) record('govulncheck', false, [], 'Skipped: dependency audits contact the Go vulnerability database. Turn them on to run.');
    else if (!gov) record('govulncheck', false, [], 'Not installed (go install golang.org/x/vuln/cmd/govulncheck@latest).');
    else {
      const r = await run(gov, ['-format', 'json', './...'], {cwd: workspace, env});
      const stream = jsonStream(r.stdout);
      if (!stream.length) record('govulncheck', false, [], `Failed: ${clip(r.stderr, 300)}`);
      else record('govulncheck', true, govulnFindings(stream));
    }
  }

  const order = {critical: 0, high: 1, error: 1, moderate: 2, medium: 2, warning: 2, low: 3, info: 4};
  findings.sort((a, b) => (order[a.severity] ?? 3) - (order[b.severity] ?? 3));
  return {workspace, tools, findings: findings.slice(0, MAX_FINDINGS), truncated: findings.length > MAX_FINDINGS, at: Date.now()};
}

function findingsMarkdown(result) {
  const lines = result.findings.map(f => `- [${f.severity}] ${f.tool} ${f.rule}: ${f.file}${f.line ? `:${f.line}` : ''} — ${f.message}`);
  const ran = result.tools.filter(t => t.ran).map(t => t.name).join(', ') || 'none';
  return `Scanners run: ${ran}.\n${lines.length ? lines.join('\n') : 'No findings.'}${result.truncated ? '\n(more findings were cut off)' : ''}`;
}

const SECURITY_REVIEW_INSTRUCTIONS = `Do a security review of this workspace. Think like an attacker: look for injection (SQL, shell, path traversal, templates), missing authentication or access checks, secrets in code or logs, unsafe deserialization, SSRF, missing validation where untrusted input enters, and risky dependencies. Local scanners reported the findings below; confirm or reject each one, then look past them. Report only real issues, each with file:line, how it would be exploited, and the fix. Do not modify files.`;

module.exports = {scan, findingsMarkdown, jsonStream, gitleaksFindings, semgrepFindings, npmFindings, govulnFindings, SECURITY_REVIEW_INSTRUCTIONS};
