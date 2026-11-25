'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs'), os = require('node:os'), path = require('node:path');
const {loadPolicy, policyPath, validate, Policy, NO_POLICY, globToRegExp} = require('../src/policy.cjs');

function policyFile(t, content) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ok-policy-'));
  t.after(() => fs.rmSync(dir, {recursive: true, force: true}));
  const file = path.join(dir, 'policy.json');
  if (content !== undefined) fs.writeFileSync(file, typeof content === 'string' ? content : JSON.stringify(content));
  return {dir, file};
}
const load = file => loadPolicy({env: {OVERKILL_POLICY_FILE: file}, allowEnvOverride: true});

test('the policy path depends on the platform; the env override only when allowed', () => {
  assert.equal(policyPath({platform: 'win32', env: {ProgramData: 'D:\\PD'}, allowEnvOverride: false}), 'D:\\PD\\Overkill\\policy.json');
  assert.equal(policyPath({platform: 'win32', env: {}, allowEnvOverride: false}), 'C:\\ProgramData\\Overkill\\policy.json');
  assert.equal(policyPath({platform: 'darwin', env: {}, allowEnvOverride: false}), '/Library/Application Support/Overkill/policy.json');
  assert.equal(policyPath({platform: 'linux', env: {}, allowEnvOverride: false}), '/etc/overkill/policy.json');
  assert.equal(policyPath({platform: 'linux', env: {OVERKILL_POLICY_FILE: '/x/p.json'}, allowEnvOverride: false}), '/etc/overkill/policy.json', 'a packaged app ignores the override');
  assert.equal(policyPath({platform: 'linux', env: {OVERKILL_POLICY_FILE: path.resolve('/x/p.json')}, allowEnvOverride: true}), path.resolve('/x/p.json'));
});

test('a missing file means no restrictions', t => {
  const {file} = policyFile(t);
  const p = load(file);
  assert.equal(p.active, false);
  assert.equal(p.allows('provider', 'codex'), true);
  assert.equal(p.allows('runtime', 'ssh'), true);
  assert.equal(p.allows('extension', 'anything'), true);
  assert.equal(p.workspaceAllowed('/anywhere'), true);
  assert.equal(p.disabled('gateways'), false);
  assert.equal(p.cap('dailyUsd', 12), 12);
  assert.equal(p.cap('dailyUsd', undefined), undefined);
  assert.equal(p.locked('autoResume'), false);
  assert.equal(p.effective('autoResume', true), true);
  assert.deepEqual(p.summary().restrictions, []);
  assert.equal(NO_POLICY.allows('provider', 'claude'), true);
});

test('every key is applied', t => {
  const {file} = policyFile(t, {
    version: 1,
    allowedProviders: ['Claude'],
    allowedRuntimes: ['local', 'docker-run', 'build-box'],
    allowedWorkspaces: ['/work/**', '/home/*/projects/?pp'],
    allowedExtensions: ['standup'],
    maxDailyUsdPerAccount: 25,
    maxSessionUsd: 5.555,
    forceSafetyHooks: true,
    disableGateways: true,
    disableExtensions: false,
    disableAutoResume: true,
    disableTelemetryExport: true,
    lockedSettings: {autoReview: true, permissionMode: 'default'},
    futureKey: 1,
  });
  const p = load(file);
  assert.equal(p.active, true);
  assert.equal(p.lockdown, false);
  assert.deepEqual(p.errors, []);
  assert.deepEqual(p.warnings, ['Unknown policy key "futureKey" is ignored.']);
  assert.equal(p.allows('provider', 'claude'), true, 'case-insensitive');
  assert.equal(p.allows('provider', 'codex'), false);
  assert.equal(p.allows('runtime', 'local'), true);
  assert.equal(p.allows('runtime', 'ssh'), false);
  assert.equal(p.allows('runtime', {name: 'build-box', type: 'ssh'}), true, 'by saved name');
  assert.equal(p.allows('runtime', {name: 'other', type: 'docker-run'}), true, 'by type');
  assert.equal(p.allows('extension', 'standup'), true);
  assert.equal(p.allows('extension', 'other'), false);
  assert.throws(() => p.allows('planet', 'x'), /Unknown policy kind/);
  const posix = {platform: 'linux', realpath: x => x, env: {}};
  assert.equal(p.workspaceAllowed('/work', posix), true, '/work/** covers /work itself');
  assert.equal(p.workspaceAllowed('/work/a/b', posix), true);
  assert.equal(p.workspaceAllowed('/workshop', posix), false);
  assert.equal(p.workspaceAllowed('/home/ana/projects/app', posix), true);
  assert.equal(p.workspaceAllowed('/home/ana/projects/apps', posix), false);
  assert.equal(p.workspaceAllowed('/home/ana/x/projects/app', posix), false, '* stays within one folder');
  assert.equal(p.workspaceAllowed('/work/../etc', posix), false, 'resolved before matching');
  assert.equal(p.allows('workspace', '/work/x'), p.workspaceAllowed('/work/x'));
  assert.equal(p.disabled('gateways'), true);
  assert.equal(p.disabled('extensions'), false);
  assert.equal(p.disabled('autoResume'), true);
  assert.equal(p.disabled('telemetryExport'), true);
  assert.throws(() => p.disabled('fun'), /Unknown policy feature/);
  assert.equal(p.cap('dailyUsd', 100), 25);
  assert.equal(p.cap('dailyUsd', 10), 10);
  assert.equal(p.cap('dailyUsd', null), 25);
  assert.equal(p.cap('sessionUsd', undefined), 5.56);
  assert.throws(() => p.cap('yearlyUsd', 1), /Unknown policy cap/);
  assert.equal(p.locked('safetyHooks'), true); assert.equal(p.lockedValue('safetyHooks'), true);
  assert.equal(p.locked('autoResume'), true); assert.equal(p.effective('autoResume', true), false);
  assert.equal(p.effective('autoReview', false), true);
  assert.equal(p.lockedValue('permissionMode'), 'default');
  assert.equal(p.locked('autoSkills'), false);
  assert.throws(() => { p.rules.allowedProviders.push('codex'); }, TypeError, 'rules are frozen');
  const s = p.summary();
  assert.equal(s.banner, '');
  assert.ok(s.restrictions.includes('Providers: Claude'));
  assert.ok(s.restrictions.includes('Spend cap per session: $5.56'));
  assert.ok(s.restrictions.includes('Locked: autoResume = false'));
});

test('workspace globs on Windows are case-insensitive and accept backslashes', t => {
  const {file} = policyFile(t, {allowedWorkspaces: ['C:\\Work\\**', '%USERPROFILE%\\src\\*', 'relative/**']});
  const p = load(file);
  const win = {platform: 'win32', realpath: x => x, env: {USERPROFILE: 'C:\\Users\\ana'}};
  assert.equal(p.workspaceAllowed('c:\\work\\repo', win), true);
  assert.equal(p.workspaceAllowed('C:\\Users\\Ana\\src\\app', win), true);
  assert.equal(p.workspaceAllowed('C:\\Users\\ana\\src\\app\\deep', win), false);
  assert.equal(p.workspaceAllowed('D:\\work\\repo', win), false);
  assert.equal(p.workspaceAllowed('', win), false);
  assert.ok(globToRegExp('/a/**/b', {}).test('/a/b'));
  assert.ok(globToRegExp('/a/**/b', {}).test('/a/x/y/b'));
  assert.ok(!globToRegExp('/a/*.c', {}).test('/a/x/y.c'));
});

test('a malformed file locks everything down and says so', t => {
  for (const content of ['{ not json', '[1, 2]', '"text"']) {
    const {file} = policyFile(t, content);
    const lines = [];
    const p = loadPolicy({env: {OVERKILL_POLICY_FILE: file}, allowEnvOverride: true, log: l => lines.push(l)});
    assert.equal(p.active, true);
    assert.equal(p.lockdown, true, content);
    assert.equal(p.allows('provider', 'claude'), false);
    assert.equal(p.allows('runtime', 'local'), false);
    assert.equal(p.workspaceAllowed(os.tmpdir()), false);
    for (const f of ['gateways', 'extensions', 'autoResume', 'telemetryExport']) assert.equal(p.disabled(f), true, f);
    assert.equal(p.cap('dailyUsd', 50), 0);
    assert.equal(p.effective('safetyHooks', false), true);
    assert.match(p.summary().banner, /Locked down/);
    assert.ok(p.errors.length);
  }
  // A directory where the file should be is treated the same way.
  const {dir} = policyFile(t);
  const asDir = load(dir);
  assert.equal(asDir.lockdown, true);
  assert.match(asDir.errors[0], /not a file/);
  // A BOM is fine.
  const {file: bom} = policyFile(t, '\uFEFF{"disableGateways": true}');
  assert.equal(load(bom).disabled('gateways'), true);
});

test('an invalid value for a known key uses its strictest setting', t => {
  const {file} = policyFile(t, {allowedProviders: 'claude', disableGateways: 'yes', maxSessionUsd: -1, maxDailyUsdPerAccount: 'ten', lockedSettings: {autoResume: 'no', colour: 'red'}, allowedRuntimes: ['', 'ssh']});
  const p = load(file);
  assert.equal(p.lockdown, false);
  assert.equal(p.allows('provider', 'claude'), false);
  assert.equal(p.allows('runtime', 'ssh'), false);
  assert.equal(p.disabled('gateways'), true);
  assert.equal(p.cap('sessionUsd', 3), 0);
  assert.equal(p.cap('dailyUsd', 3), 0);
  assert.equal(p.locked('autoResume'), false, 'an invalid locked value is not applied');
  assert.equal(p.errors.length, 6);
  assert.ok(p.errors.some(e => /lockedSettings\.autoResume has an invalid value/.test(e)));
  assert.ok(p.warnings.some(w => /lockedSettings\.colour is not a setting/.test(w)));
  assert.match(p.summary().banner, /has errors/);
  assert.equal(validate({}).errors.length, 0);
});

test('Policy objects can be built directly for tests and callers', () => {
  const p = new Policy({present: true, rules: {allowedProviders: ['codex']}});
  assert.equal(p.allows('provider', 'codex'), true);
  assert.equal(p.allows('provider', 'claude'), false);
});
