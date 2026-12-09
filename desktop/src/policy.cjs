'use strict';
// Managed policy: a read-only, machine-wide JSON file an administrator puts
// in place (MDM, GPO, Ansible...). The app only reads it; nothing in the UI
// can change it. Missing file = no restrictions.
//
// Malformed file (bad JSON, not an object, unreadable, a directory): we fail
// CLOSED. The policy is "locked down": no provider is allowed (so no session
// starts), extensions, gateways, auto-resume and telemetry export are off and
// safety hooks are forced on, and `banner` explains it. Trade-off: an admin
// typo stops people working until IT fixes the file, but failing open would
// silently drop the spending caps and guardrails the admin meant to apply on
// a managed machine, and nobody might notice. Only an admin can write the
// file, so a user cannot use a broken file to lock themselves out of anything
// they could otherwise do. A known key with an invalid value is handled the
// same way, per key: it falls to its most restrictive setting and is reported
// in `errors`. Unknown keys are ignored with a warning (forward compatible).
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const MAX_BYTES = 256 * 1024;
const BOOL_KEYS = ['forceSafetyHooks', 'disableGateways', 'disableExtensions', 'disableAutoResume', 'disableTelemetryExport'];
const LIST_KEYS = ['allowedProviders', 'allowedRuntimes', 'allowedWorkspaces', 'allowedExtensions'];
const MONEY_KEYS = ['maxDailyUsdPerAccount', 'maxSessionUsd'];
const KNOWN = new Set([...BOOL_KEYS, ...LIST_KEYS, ...MONEY_KEYS, 'lockedSettings', 'version']);
// Settings an admin can pin. Values are checked so a typo is reported, not applied.
const LOCKABLE = {
  autoResume: v => typeof v === 'boolean',
  safetyHooks: v => typeof v === 'boolean',
  autoReview: v => typeof v === 'boolean',
  autoSkills: v => typeof v === 'boolean',
  overkillTools: v => typeof v === 'boolean',
  telemetryIncludeContent: v => typeof v === 'boolean',
  permissionMode: v => typeof v === 'string' && /^[\w-]{1,40}$/.test(v),
  worktrees: v => typeof v === 'boolean',
};

// The machine policy path for this platform. OVERKILL_POLICY_FILE replaces it
// only when allowed: by default not in a packaged Electron app, where a user
// could otherwise point it at an empty file and skip the admin's policy.
function policyPath({platform = process.platform, env = process.env, allowEnvOverride = defaultEnvOverride()} = {}) {
  if (allowEnvOverride && env.OVERKILL_POLICY_FILE) return path.resolve(env.OVERKILL_POLICY_FILE);
  if (platform === 'win32') return path.win32.join(env.ProgramData || env.PROGRAMDATA || 'C:\\ProgramData', 'Overkill', 'policy.json');
  if (platform === 'darwin') return '/Library/Application Support/Overkill/policy.json';
  return '/etc/overkill/policy.json';
}
function defaultEnvOverride() { return !(process.versions.electron && !process.defaultApp); }

const lockdownRules = () => ({allowedProviders: [], allowedRuntimes: [], allowedWorkspaces: [], allowedExtensions: [], maxDailyUsdPerAccount: 0, maxSessionUsd: 0, forceSafetyHooks: true, disableGateways: true, disableExtensions: true, disableAutoResume: true, disableTelemetryExport: true, lockedSettings: {safetyHooks: true, autoResume: false}});

function validate(raw) {
  const errors = [], warnings = [], rules = {};
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {rules: lockdownRules(), errors: ['The policy file must contain a JSON object.'], warnings, lockdown: true};
  for (const key of Object.keys(raw)) {
    if (!KNOWN.has(key) && !key.startsWith('$') && !key.startsWith('_')) warnings.push(`Unknown policy key "${key}" is ignored.`);
  }
  for (const key of BOOL_KEYS) {
    if (!(key in raw)) continue;
    if (typeof raw[key] === 'boolean') rules[key] = raw[key];
    else { errors.push(`${key} must be true or false; treating it as true.`); rules[key] = true; }
  }
  for (const key of LIST_KEYS) {
    if (!(key in raw)) continue;
    const v = raw[key];
    if (Array.isArray(v) && v.length <= 500 && v.every(s => typeof s === 'string' && s.trim() && s.length <= 1024)) rules[key] = [...new Set(v.map(s => s.trim()))];
    else { errors.push(`${key} must be a list of non-empty strings; nothing is allowed until it is fixed.`); rules[key] = []; }
  }
  for (const key of MONEY_KEYS) {
    if (!(key in raw)) continue;
    const v = raw[key];
    if (typeof v === 'number' && Number.isFinite(v) && v >= 0 && v <= 1e6) rules[key] = Math.round(v * 100) / 100;
    else { errors.push(`${key} must be a dollar amount from 0 to 1000000; using 0 until it is fixed.`); rules[key] = 0; }
  }
  if ('lockedSettings' in raw) {
    const v = raw.lockedSettings, locked = {};
    if (!v || typeof v !== 'object' || Array.isArray(v)) errors.push('lockedSettings must be an object of setting: value.');
    else for (const [name, value] of Object.entries(v)) {
      if (!LOCKABLE[name]) warnings.push(`lockedSettings.${name} is not a setting this app knows; ignored.`);
      else if (!LOCKABLE[name](value)) errors.push(`lockedSettings.${name} has an invalid value; ignored.`);
      else locked[name] = value;
    }
    rules.lockedSettings = locked;
  }
  // Keys that imply a pinned setting.
  rules.lockedSettings = rules.lockedSettings || {};
  if (rules.forceSafetyHooks) rules.lockedSettings.safetyHooks = true;
  if (rules.disableAutoResume) rules.lockedSettings.autoResume = false;
  return {rules, errors, warnings, lockdown: false};
}

function readPolicyFile(file) {
  let stat;
  try { stat = fs.statSync(file); } catch (error) {
    if (error.code === 'ENOENT' || error.code === 'ENOTDIR') return {missing: true};
    return {error: `Could not read the policy file: ${error.code || error.message}`};
  }
  if (!stat.isFile()) return {error: 'The policy path is not a file.'};
  if (stat.size > MAX_BYTES) return {error: `The policy file is larger than ${MAX_BYTES / 1024} KB.`};
  let text;
  try { text = fs.readFileSync(file, 'utf8'); } catch (error) { return {error: `Could not read the policy file: ${error.code || error.message}`}; }
  try { return {raw: JSON.parse(text.replace(/^\uFEFF/, '')), stat}; } catch (error) { return {error: `The policy file is not valid JSON: ${error.message}`}; }
}

function loadPolicy(options = {}) {
  const file = options.file || policyPath(options);
  const log = options.log || (() => {});
  const read = readPolicyFile(file);
  if (read.missing) return new Policy({file, present: false});
  if (read.error) {
    log(`policy: ${read.error} Locked down until it is fixed.`);
    return new Policy({file, present: true, rules: lockdownRules(), errors: [read.error], lockdown: true});
  }
  const result = validate(read.raw);
  const warnings = result.warnings.slice();
  // On POSIX, a policy file other users can write is not a machine policy.
  if (read.stat && process.platform !== 'win32' && (read.stat.mode & 0o002)) warnings.push('The policy file is writable by every user; ask your administrator to fix its permissions.');
  for (const line of [...result.errors, ...warnings]) log(`policy: ${line}`);
  return new Policy({file, present: true, rules: result.rules, errors: result.errors, warnings, lockdown: result.lockdown});
}

// Minimal glob: ** = any path (also none), * = within one folder, ? = one character.
function globToRegExp(glob, {caseInsensitive}) {
  let out = '';
  for (let i = 0; i < glob.length; i++) {
    const c = glob[i];
    if (c === '*' && glob[i + 1] === '*') {
      i++;
      if (glob[i + 1] === '/') { i++; out += '(?:.*/)?'; }
      else if (out.endsWith('/') && i === glob.length - 1) { out = out.slice(0, -1) + '(?:/.*)?'; }
      else out += '.*';
    } else if (c === '*') out += '[^/]*';
    else if (c === '?') out += '[^/]';
    else out += c.replace(/[.+^${}()|[\]\\]/g, '\\$&');
  }
  return new RegExp(`^${out}$`, caseInsensitive ? 'i' : '');
}
function expandHome(p, env, platform) {
  let s = p.replace(/^~(?=$|[\\/])/, os.homedir());
  s = s.replace(/%([A-Za-z_][A-Za-z0-9_]*)%/g, (m, k) => env[k] ?? m).replace(/\$\{([A-Za-z_][A-Za-z0-9_]*)\}/g, (m, k) => env[k] ?? m);
  return platform === 'win32' ? s.replace(/\\/g, '/') : s;
}
function normalizeDir(dir, platform, realpath) {
  const mod = platform === 'win32' ? path.win32 : path.posix;
  let full = mod.resolve(String(dir));
  try { full = realpath(full); } catch {}
  return platform === 'win32' ? full.replace(/\\/g, '/') : full;
}

class Policy {
  constructor({file = '', present = false, rules = {}, errors = [], warnings = [], lockdown = false} = {}) {
    this.file = file; this.present = present; this.rules = rules; this.errors = errors; this.warnings = warnings; this.lockdown = lockdown;
    for (const v of Object.values(rules)) if (v && typeof v === 'object') Object.freeze(v);
    Object.freeze(this.rules); Object.freeze(this);
  }
  get active() { return this.present; }
  // allows('provider' | 'runtime' | 'extension' | 'workspace', value)
  allows(kind, value) {
    if (kind === 'workspace') return this.workspaceAllowed(value);
    const key = {provider: 'allowedProviders', runtime: 'allowedRuntimes', extension: 'allowedExtensions'}[kind];
    if (!key) throw new Error(`Unknown policy kind "${kind}".`);
    if (kind === 'extension' && this.rules.disableExtensions) return false;
    const list = this.rules[key];
    if (!list) return true;
    // A runtime can be named by its type (ssh, docker-run...) or its saved name; 'local' = no runtime.
    const values = kind === 'runtime' && value && typeof value === 'object' ? [value.name, value.type] : [value];
    return values.some(v => typeof v === 'string' && list.some(item => item.toLowerCase() === v.toLowerCase()));
  }
  // disabled('gateways' | 'extensions' | 'autoResume' | 'telemetryExport')
  disabled(feature) {
    const key = {gateways: 'disableGateways', extensions: 'disableExtensions', autoResume: 'disableAutoResume', telemetryExport: 'disableTelemetryExport'}[feature];
    if (!key) throw new Error(`Unknown policy feature "${feature}".`);
    return this.rules[key] === true;
  }
  // cap('dailyUsd' | 'sessionUsd', requested): the smaller of the person's own
  // limit and the machine limit; undefined when neither is set.
  cap(kind, requested) {
    const key = {dailyUsd: 'maxDailyUsdPerAccount', sessionUsd: 'maxSessionUsd'}[kind];
    if (!key) throw new Error(`Unknown policy cap "${kind}".`);
    const max = this.rules[key];
    const want = requested === null || requested === undefined || requested === '' ? undefined : Number(requested);
    if (max === undefined) return Number.isFinite(want) ? want : undefined;
    return Number.isFinite(want) ? Math.min(want, max) : max;
  }
  locked(setting) { return Object.prototype.hasOwnProperty.call(this.rules.lockedSettings || {}, setting); }
  lockedValue(setting) { return this.locked(setting) ? this.rules.lockedSettings[setting] : undefined; }
  // The value to use: the admin's when pinned, otherwise the person's.
  effective(setting, value) { return this.locked(setting) ? this.rules.lockedSettings[setting] : value; }
  workspaceAllowed(dir, {platform = process.platform, env = process.env, realpath = fs.realpathSync.native} = {}) {
    const globs = this.rules.allowedWorkspaces;
    if (!globs) return true;
    if (typeof dir !== 'string' || !dir) return false;
    const target = normalizeDir(dir, platform, realpath);
    const ci = platform === 'win32' || platform === 'darwin';
    return globs.some(g => {
      let pattern = expandHome(g, env, platform);
      if (platform === 'win32' ? !/^[A-Za-z]:\//.test(pattern) && !pattern.startsWith('//') : !pattern.startsWith('/')) return false; // relative globs never match
      pattern = pattern.replace(/\/+$/, '') || '/';
      return globToRegExp(pattern, {caseInsensitive: ci}).test(target);
    });
  }
  // For a banner and the About/Diagnostics view.
  summary() {
    const r = this.rules, lines = [];
    if (this.lockdown) lines.push('Locked down: the machine policy file could not be used. Ask your administrator.');
    if (r.allowedProviders) lines.push(`Providers: ${r.allowedProviders.join(', ') || 'none'}`);
    if (r.allowedRuntimes) lines.push(`Runtimes: ${r.allowedRuntimes.join(', ') || 'none'}`);
    if (r.allowedWorkspaces) lines.push(`Workspaces: ${r.allowedWorkspaces.join(', ') || 'none'}`);
    if (r.allowedExtensions && !r.disableExtensions) lines.push(`Extensions: ${r.allowedExtensions.join(', ') || 'none'}`);
    if (r.maxDailyUsdPerAccount !== undefined) lines.push(`Daily spend cap per account: $${r.maxDailyUsdPerAccount.toFixed(2)}`);
    if (r.maxSessionUsd !== undefined) lines.push(`Spend cap per session: $${r.maxSessionUsd.toFixed(2)}`);
    for (const [k, label] of [['forceSafetyHooks', 'Safety hooks always on'], ['disableGateways', 'Gateways off'], ['disableExtensions', 'Extensions off'], ['disableAutoResume', 'Auto-resume off'], ['disableTelemetryExport', 'Telemetry export off']]) if (r[k]) lines.push(label);
    for (const [k, v] of Object.entries(r.lockedSettings || {})) lines.push(`Locked: ${k} = ${JSON.stringify(v)}`);
    return {active: this.present, file: this.file, lockdown: this.lockdown, banner: this.lockdown ? lines[0] : this.errors.length ? 'The machine policy has errors; affected rules use their strictest setting.' : '', errors: this.errors.slice(), warnings: this.warnings.slice(), restrictions: lines};
  }
}

const NO_POLICY = new Policy();

module.exports = {loadPolicy, policyPath, validate, Policy, NO_POLICY, globToRegExp, LOCKABLE};
