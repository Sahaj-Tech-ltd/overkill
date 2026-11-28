'use strict';
// Portions adapted from T3 Code (https://github.com/pingdotgg/t3code), MIT License, Copyright (c) 2026 T3 Tools Inc.
// (packages/shared/src/semver.ts satisfiesSemverRange, apps/server/src/provider/providerCompatibility.ts)
//
// CLI version check: each account's CLI is asked for `--version` the first time
// it is used, and the version is rated against a compatibility table. The table
// lives here once (DEFAULT_COMPATIBILITY) and can be replaced per CLI by a
// cli-compat.json file in the accounts folder, so ranges are configuration,
// not literals scattered through the session code.
//
//   supported   - nothing to say
//   graceful    - works, some settings may not apply (a note in the session)
//   unsupported - outside the tested range (a warning in the session)
//   broken      - known not to work: the session is refused with a clear error
//   unknown     - the version could not be read or parsed (a warning)
const fs = require('node:fs');
const path = require('node:path');

const STATUSES = ['supported', 'graceful', 'unsupported', 'broken', 'unknown'];
const LABEL = {claude: 'Claude Code', codex: 'Codex'};
const UPDATE_HINT = {claude: 'Update it with `claude update` (or reinstall from claude.com/claude-code)', codex: 'Update the Codex app or run `npm i -g @openai/codex`'};

// Overkill drives Claude Code's stream-json control protocol (initialize,
// set_model, set_permission_mode, apply_flag_settings, interrupt) and the Codex
// app-server v2 JSON-RPC API (thread/start|resume|fork, turn/start|steer,
// review/start, mcpServerStatus/list, account/rateLimits/*).
const DEFAULT_COMPATIBILITY = Object.freeze([
  {cli: 'claude', versionPattern: '(\\d+\\.\\d+\\.\\d+)', recommendedRange: '>=2.1.111', ranges: [
    {range: '>=2.1.111', status: 'supported'},
    {range: '>=2.0.0 <2.1.111', status: 'graceful'},
    {range: '<2.0.0', status: 'broken'},
  ]},
  {cli: 'codex', versionPattern: '(\\d+\\.\\d+\\.\\d+)', recommendedRange: '>=0.156.0', ranges: [
    {range: '>=0.156.0', status: 'supported'},
    {range: '>=0.149.0 <0.156.0', status: 'unsupported'},
    {range: '<0.149.0', status: 'broken'},
  ]},
]);

const RANGE_TOKEN = /^(?:\^|>=|>|<=|<|=)?v?\d+(?:\.\d+){0,2}$/;
function validRange(range) {
  return typeof range === 'string' && range.trim() !== '' && range.split('||').every(group => group.trim().split(/\s+/).every(token => RANGE_TOKEN.test(token)));
}

// Plain X.Y.Z comparison against a range such as ">=2.0.0 <2.1.111 || ^3".
function satisfies(rawVersion, range) {
  const v = String(rawVersion).trim().replace(/^v/, '').match(/^(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$/);
  if (!v) return false;
  const version = {major: Number(v[1]), minor: Number(v[2] || 0), patch: Number(v[3] || 0)};
  return String(range).split('||').some(group => {
    const comparators = group.trim().replace(/(\^|>=|>|<=|<|=)\s+(?=v?\d)/g, '$1').split(/\s+/).filter(Boolean);
    if (!comparators.length) return false;
    return comparators.every(comparator => {
      const m = comparator.trim().match(/^(\^|>=|>|<=|<|=)?\s*v?(\d+)(?:\.(\d+))?(?:\.(\d+))?$/);
      if (!m) return false;
      const target = {major: Number(m[2]), minor: Number(m[3] || 0), patch: Number(m[4] || 0)};
      const cmp = version.major !== target.major ? Math.sign(version.major - target.major)
        : version.minor !== target.minor ? Math.sign(version.minor - target.minor)
          : Math.sign(version.patch - target.patch);
      switch (m[1] || '=') {
        case '^':
          if (cmp < 0) return false;
          if (target.major > 0 || m[3] === undefined) return version.major === target.major;
          if (target.minor > 0 || m[4] === undefined) return version.major === 0 && version.minor === target.minor;
          return version.major === 0 && version.minor === 0 && version.patch === target.patch;
        case '>=': return cmp >= 0;
        case '>': return cmp > 0;
        case '<=': return cmp <= 0;
        case '<': return cmp < 0;
        default: return cmp === 0;
      }
    });
  });
}

function checkPolicy(entry) {
  if (!entry || typeof entry !== 'object' || !LABEL[entry.cli]) throw new Error('Each compatibility entry needs cli: "claude" or "codex".');
  if (entry.versionPattern !== undefined) { try { new RegExp(entry.versionPattern, 'u'); } catch { throw new Error(`Bad versionPattern for ${entry.cli}.`); } }
  if (entry.recommendedRange !== undefined && !validRange(entry.recommendedRange)) throw new Error(`Bad recommendedRange for ${entry.cli}.`);
  if (!Array.isArray(entry.ranges) || !entry.ranges.length) throw new Error(`${entry.cli} needs at least one range.`);
  for (const r of entry.ranges) if (!validRange(r?.range) || !STATUSES.includes(r?.status)) throw new Error(`Bad range for ${entry.cli}: ${JSON.stringify(r)}`);
  return {cli: entry.cli, ...(entry.versionPattern ? {versionPattern: entry.versionPattern} : {}), ...(entry.recommendedRange ? {recommendedRange: entry.recommendedRange} : {}), ranges: entry.ranges.map(r => ({range: r.range, status: r.status}))};
}

// The table in effect: defaults, with any CLI listed in <root>/cli-compat.json replaced.
// A damaged file is reported and ignored rather than blocking every session.
function loadCompatibility(root) {
  const table = DEFAULT_COMPATIBILITY.map(e => ({...e}));
  if (!root) return {table, error: ''};
  let raw;
  try { raw = fs.readFileSync(path.join(root, 'cli-compat.json'), 'utf8'); } catch { return {table, error: ''}; }
  try {
    const parsed = JSON.parse(raw);
    const list = Array.isArray(parsed) ? parsed : parsed?.compatibility;
    if (!Array.isArray(list)) throw new Error('Expected a list of entries.');
    for (const entry of list.map(checkPolicy)) { const i = table.findIndex(e => e.cli === entry.cli); if (i >= 0) table[i] = entry; else table.push(entry); }
    return {table, error: ''};
  } catch (error) { return {table, error: `cli-compat.json was ignored: ${error.message}`}; }
}

// The version a CLI printed, e.g. "2.1.319 (Claude Code)" or "codex-cli 0.171.0-alpha.13".
function parseVersion(output, pattern = '(\\d+\\.\\d+\\.\\d+)') {
  const text = String(output || '').trim();
  let re;
  try { re = new RegExp(pattern, 'u'); } catch { re = /(\d+\.\d+\.\d+)/u; }
  const m = text.match(re);
  const version = m?.[1] || m?.[0] || '';
  return /^\d+\.\d+\.\d+$/.test(version) ? version : '';
}

function rate(table, cli, output) {
  const policy = (table || DEFAULT_COMPATIBILITY).find(e => e.cli === cli);
  const version = parseVersion(output, policy?.versionPattern);
  if (!policy) return {cli, version, status: 'unknown', recommended: ''};
  const status = version ? (policy.ranges.find(r => satisfies(version, r.range))?.status || 'unknown') : 'unknown';
  return {cli, version, status, recommended: policy.recommendedRange || ''};
}

// The words the person sees for a rating (null when there is nothing to say).
function describe(result, raw = '') {
  const name = LABEL[result.cli] || result.cli;
  const want = result.recommended ? ` Overkill is tested with ${result.recommended}.` : '';
  switch (result.status) {
    case 'broken': return `${name} ${result.version} does not work with this version of Overkill.${want} ${UPDATE_HINT[result.cli] || 'Update it'}, then try again.`;
    case 'unsupported': return `${name} ${result.version} is outside the range this version of Overkill supports; some features may fail.${want} ${UPDATE_HINT[result.cli] || 'Update it'}.`;
    case 'graceful': return `${name} ${result.version} works with limited compatibility: some settings may not apply.${want}`;
    case 'unknown': return result.version ? `${name} ${result.version} is not in Overkill's compatibility table.${want}` : `Could not read the ${name} version${raw ? ` (it printed: ${String(raw).trim().slice(0, 120)})` : ''}. Continuing anyway.`;
    default: return null;
  }
}

module.exports = {DEFAULT_COMPATIBILITY, STATUSES, satisfies, validRange, loadCompatibility, parseVersion, rate, describe, checkPolicy};
