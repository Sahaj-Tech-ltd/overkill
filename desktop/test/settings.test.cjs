const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const {SettingsStore, validateSettings, configTOML} = require('../src/settings.cjs');
const encryption = {isAsyncEncryptionAvailable: async () => true, encryptStringAsync: async value => Buffer.from(`encrypted:${Buffer.from(value).toString('base64')}`), decryptStringAsync: async value => ({result: Buffer.from(value.toString().slice(10), 'base64').toString(), shouldReEncrypt: false})};
test('settings retain the encrypted key without exposing it in public settings or config', async t => {
  const home = await fs.mkdtemp(path.join(os.tmpdir(), 'overkill-settings-')); t.after(() => fs.rm(home, {recursive: true, force: true}));
  const store = new SettingsStore(home, encryption);
  assert.equal(await store.read(), null);
  await store.save({provider: 'openai', model: 'model-test', apiKey: 'private-test-key'});
  assert.equal((await store.read()).apiKey, 'private-test-key');
  assert.deepEqual(await store.publicSettings(), {provider: 'openai', model: 'model-test', baseURL: '', workspaceInstructions:false, autoMode:false, hasKey: true});
  const disk = await fs.readFile(path.join(home, 'settings.json'), 'utf8'); assert.ok(!disk.includes('private-test-key'));
  if (process.platform !== 'win32') assert.equal((await fs.stat(path.join(home, 'settings.json'))).mode & 0o777, 0o600);
  await store.save({provider: 'openai', model: 'next-test'}); assert.equal((await store.read()).apiKey, 'private-test-key');
  await assert.rejects(store.save({provider: 'anthropic', model: 'next-test'}), /API key/);
  await assert.rejects(store.save({provider: 'openai', model: 'next-test', baseURL: 'https://another.example/v1'}), /API key/);
  const toml = configTOML(await store.read(), home); assert.ok(!toml.includes('private-test-key')); assert.ok(toml.includes('${OVERKILL_DESKTOP_PROVIDER_KEY}'));
});
test('no plaintext fallback when Keychain is unavailable', async t => {
  const home = await fs.mkdtemp(path.join(os.tmpdir(), 'overkill-settings-')); t.after(() => fs.rm(home, {recursive: true, force: true}));
  const store = new SettingsStore(home, {...encryption, isAsyncEncryptionAvailable: async () => false});
  await assert.rejects(store.save({provider: 'openai', model: 'test', apiKey: 'private-test'}), /Keychain|Credential store/);
  await assert.rejects(fs.stat(path.join(home, 'settings.json')), {code: 'ENOENT'});
});
test('reject unsafe endpoints and configuration injection', () => {
  for (const baseURL of ['file:///etc/passwd', 'https://secret:pw@example.com', 'https://example.com/?token=secret', 'http://remote.example/v1', 'https://example.com/#fragment']) assert.throws(() => validateSettings({provider: 'custom', model: 'test', baseURL}));
  assert.throws(() => validateSettings({provider: 'openai', model: 'x"\n[security]'}));
  assert.throws(() => validateSettings({provider: 'openai', model: 'test', injected: true}));
  assert.equal(validateSettings({provider: 'custom', model: 'test', baseURL: 'http://127.0.0.1:9000/v1'}).model, 'test');
});

test('public settings stay available while Keychain access waits and times out', async t => {
  const home = await fs.mkdtemp(path.join(os.tmpdir(), 'overkill-locked-keychain-')); t.after(() => fs.rm(home, {recursive: true, force: true}));
  await new SettingsStore(home, encryption).save({provider: 'openai', model: 'saved-model', apiKey: 'fixture-key'});
  let release; let decryptCalls = 0;
  const blocked = new SettingsStore(home, {...encryption, isAsyncEncryptionAvailable: () => new Promise(resolve => { release = resolve; }), decryptStringAsync: () => { decryptCalls++; throw new Error('should not decrypt after timeout'); }}, {keychainTimeoutMs: 25});
  const rejected = assert.rejects(blocked.read(), /(?:Keychain|Credential store) did not respond/);
  assert.deepEqual(await blocked.publicSettings(), {provider: 'openai', model: 'saved-model', baseURL: '', workspaceInstructions:false, autoMode:false, hasKey: true});
  await rejected;
  release(true); await new Promise(resolve => setImmediate(resolve));
  assert.equal(decryptCalls, 0);
});

test('late encryption after timeout never publishes new saved credentials', async t => {
  const home = await fs.mkdtemp(path.join(os.tmpdir(), 'overkill-keychain-timeout-')); t.after(() => fs.rm(home, {recursive: true, force: true}));
  let release;
  const blocked = new SettingsStore(home, {...encryption, encryptStringAsync: () => new Promise(resolve => { release = resolve; })}, {keychainTimeoutMs: 25});
  await assert.rejects(blocked.save({provider: 'openai', model: 'fixture', apiKey: 'fixture-key'}), /(?:Keychain|Credential store) did not respond/);
  release(Buffer.from('late-encrypted-result')); await new Promise(resolve => setImmediate(resolve));
  await assert.rejects(fs.stat(path.join(home, 'settings.json')), {code: 'ENOENT'});
});

test('entering a replacement key recovers without decrypting an inaccessible old key', async t => {
  const home = await fs.mkdtemp(path.join(os.tmpdir(), 'overkill-key-replacement-')); t.after(() => fs.rm(home, {recursive: true, force: true}));
  await new SettingsStore(home, encryption).save({provider: 'openai', model: 'fixture', apiKey: 'old-fixture-key'});
  const replacement = new SettingsStore(home, {...encryption, decryptStringAsync: async () => { throw new Error('old key is inaccessible'); }});
  await replacement.save({provider: 'openai', model: 'fixture', apiKey: 'new-fixture-key'});
  assert.equal((await new SettingsStore(home, encryption).read()).apiKey, 'new-fixture-key');
});


test('workspace guidance and review are explicit opt-ins in saved settings and backend config', async t=>{
  const home=await fs.mkdtemp(path.join(os.tmpdir(),'overkill-preferences-'));t.after(()=>fs.rm(home,{recursive:true,force:true}));
  const store=new SettingsStore(home,encryption);
  const legacy=validateSettings({provider:'openai',model:'test'});assert.equal(legacy.workspaceInstructions,false);assert.equal(legacy.autoMode,false);
  await store.save({provider:'openai',model:'test',apiKey:'fixture-key',workspaceInstructions:true,autoMode:true});
  const saved=await store.read();assert.equal(saved.workspaceInstructions,true);assert.equal(saved.autoMode,true);
  const config=configTOML(saved,home);assert.match(config,/\[agent.instructions\]\nenabled = true/);assert.match(config,/autonomy_level = "auto"/);
  assert.equal((await store.publicSettings()).workspaceInstructions,true);assert.equal((await store.publicSettings()).apiKey,undefined);
  for(const field of ['workspaceInstructions','autoMode'])for(const value of ['true',1,null])assert.throws(()=>validateSettings({provider:'openai',model:'test',[field]:value}));
  assert.match(configTOML(legacy,home),/autonomy_level = "supervised"/);assert.match(configTOML(legacy,home),/enabled = false/);
});

test('agent behaviour settings validate and reach the backend config and user.yaml', () => {
  const {validateBehaviour, userYAML} = require('../src/settings.cjs');
  const legacy = validateSettings({provider: 'openai', model: 'main'});
  assert.equal(legacy.behaviour, undefined); assert.equal(userYAML(legacy), null);
  assert.doesNotMatch(configTOML(legacy, '/home'), /\[thinking\]|fallback_models/);
  const saved = validateSettings({provider: 'openai', model: 'main', behaviour: {thinking: 'high', personality: 'witty', language: 'pt-BR', rewriter: true, autoMemory: true, compaction: 'lcm', compactSoft: 40, compactHard: 90, fallbackModels: ['backup', 'main', 'backup'], safetyProfile: 'paranoid'}});
  assert.deepEqual(saved.behaviour.fallbackModels, ['backup', 'main']);
  const toml = configTOML(saved, '/home');
  assert.match(toml, /max_turns = 40\nfallback_models = \["desktop\/backup"\]\n\[agent.instructions\]/);
  assert.match(toml, /\[\[providers.models\]\]\nid = "backup"/);
  assert.match(toml, /\[thinking\]\nlevel = "high"/);
  assert.match(toml, /\[personality\]\nlevel = "witty"\nlanguage = "pt-BR"/);
  assert.match(toml, /\[rewriter\]\nenabled = true\nstrip_sycophancy = true\nanti_pattern_guard = true/);
  assert.match(toml, /\[auto_memory\]\nenabled = true/);
  assert.match(toml, /\[compaction\]\nstrategy = "lcm"\nsoft_trigger_percent = 40\nhard_trigger_percent = 90/);
  assert.equal((toml.match(/^\[agent\]$/gm) || []).length, 1, 'one [agent] table');
  assert.equal(userYAML(saved), 'schema_version: 1\nprofile: paranoid\n');
  assert.match(toml, /\[session\]\ndata_dir = "[^"]*"\nmax_sessions = 0\n\[security\]/);
  assert.match(toml, /sandbox_enabled = false\nbash_validators = true\n/);
  const capped = configTOML(validateSettings({provider: 'openai', model: 'main', behaviour: {maxSessions: 200, bashValidators: false}}), '/home');
  assert.match(capped, /max_sessions = 200\n/); assert.match(capped, /bash_validators = false\n/);
  assert.doesNotMatch(configTOML(legacy, '/home'), /max_sessions|bash_validators/);
  assert.deepEqual(validateBehaviour({}), {thinking: 'off', personality: 'subtle', language: 'en', rewriter: false, autoMemory: false, compaction: 'auto', compactSoft: 50, compactHard: 95, fallbackModels: [], safetyProfile: 'yolo', maxSessions: 0, bashValidators: true, promptCompress: false, reflexion: true, harnessDigest: true, standingOrders: true, introspection: true});
  // Context engines land in their config.toml tables.
  assert.match(toml, /hard_trigger_percent = 90\nprompt_compress = false\n\[reflexion\]\nenabled = true\n\[harness_digest\]\nenabled = true\n\[standing_orders\]\ninject = true\n\[introspection\]\ninject = true\n/);
  const engines = configTOML(validateSettings({provider: 'openai', model: 'main', behaviour: {promptCompress: true, reflexion: false, harnessDigest: false, standingOrders: false, introspection: false}}), '/home');
  assert.match(engines, /prompt_compress = true\n\[reflexion\]\nenabled = false\n\[harness_digest\]\nenabled = false\n\[standing_orders\]\ninject = false\n\[introspection\]\ninject = false/);
  assert.throws(() => validateBehaviour({reflexion: 'yes'}), /behaviour switch/);
  for (const bad of [{thinking: 'on'}, {personality: 'loud'}, {language: 'en"\n[x]'}, {rewriter: 'yes'}, {compaction: 'zip'}, {compactSoft: 95, compactHard: 50}, {compactHard: 101}, {fallbackModels: ['a"b']}, {fallbackModels: ['a', 'b', 'c', 'd', 'e', 'f']}, {safetyProfile: 'off'}, {maxSessions: -1}, {maxSessions: 1.5}, {bashValidators: 'yes'}, {extra: true}, []])
    assert.throws(() => validateSettings({provider: 'openai', model: 'main', behaviour: bad}), undefined, JSON.stringify(bad));
});

test('Exclusives switches persist with the settings and land in their config.toml tables', async t => {
  const {validateExclusives, validExclusiveKey} = require('../src/settings.cjs');
  const home = await fs.mkdtemp(path.join(os.tmpdir(), 'overkill-exclusives-')); t.after(() => fs.rm(home, {recursive: true, force: true}));
  const store = new SettingsStore(home, encryption);
  await assert.rejects(store.setExclusive('personality.cooking', true), /Connect a provider first/);
  await store.save({provider: 'openai', model: 'main', apiKey: 'fixture-key', behaviour: {personality: 'witty'}});
  await store.setExclusive('personality.cooking', true);
  await store.setExclusive('security.ouroboros.enabled', false);
  await store.setExclusive('agent.spec_driven', true);
  // A key the Settings dialog owns changes that setting instead.
  await store.setExclusive('rewriter.enabled', true);
  const saved = await store.read();
  assert.equal(saved.apiKey, 'fixture-key', 'the credential is untouched');
  assert.deepEqual(saved.exclusives, {'personality.cooking': true, 'security.ouroboros.enabled': false, 'agent.spec_driven': true});
  assert.equal(saved.behaviour.rewriter, true);
  assert.deepEqual((await store.publicSettings()).exclusives, saved.exclusives);
  // Saving the provider dialog (which never sends exclusives) keeps them.
  await store.save({provider: 'openai', model: 'next', behaviour: {personality: 'full'}});
  assert.deepEqual((await store.read()).exclusives, saved.exclusives);
  const toml = configTOML(await store.read(), home);
  assert.match(toml, /\[personality\]\ncooking = true\nlevel = "full"/);
  assert.match(toml, /\[agent\]\nspec_driven = true\ndefault_provider = "desktop"/);
  assert.match(toml, /\n\[security\.ouroboros\]\nenabled = false\n$/);
  for (const table of ['agent', 'personality', 'security']) assert.equal((toml.match(new RegExp(`^\\[${table}\\]$`, 'gm')) || []).length, 1, `one [${table}] table`);
  // A switch for a key configTOML already wrote replaces it rather than duplicating it.
  const replaced = configTOML(validateSettings({provider: 'openai', model: 'main', behaviour: {}, exclusives: {'rewriter.llm_rewrite': true}}), home);
  assert.equal((replaced.match(/^llm_rewrite = /gm) || []).length, 1);
  assert.match(replaced, /\[rewriter\]\nenabled = false\nstrip_sycophancy = false\nanti_pattern_guard = false\nllm_rewrite = true/);
  // Without behaviour settings the new table is appended on its own.
  assert.match(configTOML(validateSettings({provider: 'openai', model: 'main', exclusives: {'personality.cooking': true}}), home), /\n\[personality\]\ncooking = true\n$/);
  for (const bad of ['cooking', 'providers.models.x', 'session.data_dir', 'security.autonomy_level', 'a.b"c', 'A.b', 'a.b.c.d.e']) assert.equal(validExclusiveKey(bad), false, bad);
  // The Docker sandbox and the safety walls are Exclusives switches: the sandbox
  // switch replaces the template's sandbox_enabled = false instead of duplicating it.
  for (const good of ['security.sandbox_enabled', 'deploy_hours.enabled', 'loop_detection.enabled']) assert.equal(validExclusiveKey(good), true, good);
  const sandboxed = configTOML(validateSettings({provider: 'openai', model: 'main', exclusives: {'security.sandbox_enabled': true, 'deploy_hours.enabled': false, 'loop_detection.enabled': true}}), home);
  assert.equal((sandboxed.match(/^sandbox_enabled = /gm) || []).length, 1);
  assert.match(sandboxed, /\nsandbox_enabled = true\n/);
  assert.match(sandboxed, /\n\[deploy_hours\]\nenabled = false\n/);
  assert.match(sandboxed, /\n\[loop_detection\]\nenabled = true\n/);
  assert.throws(() => validateExclusives({'personality.cooking': 'yes'}), /on or off/);
  assert.throws(() => validateSettings({provider: 'openai', model: 'main', exclusives: {'x"\n[security]': true}}), /switch name/);
  await assert.rejects(store.setExclusive('personality.cooking', 1), /on or off/);
});

test('personality and compaction switches map to their settings; feature flags stay out of config.toml', async t => {
  const {exclusiveSwitches} = require('../src/settings.cjs');
  const home = await fs.mkdtemp(path.join(os.tmpdir(), 'overkill-exclusive-map-')); t.after(() => fs.rm(home, {recursive: true, force: true}));
  const store = new SettingsStore(home, encryption);
  await store.save({provider: 'openai', model: 'main', apiKey: 'fixture-key', behaviour: {personality: 'witty', compaction: 'lcm'}});
  assert.deepEqual(await store.setExclusive('personality.level', false), {key: 'personality.level', value: 'off'});
  assert.deepEqual(await store.setExclusive('personality.level', true), {key: 'personality.level', value: 'subtle'});
  await store.save({provider: 'openai', model: 'main', behaviour: {personality: 'full', compaction: 'lcm'}});
  assert.deepEqual(await store.setExclusive('personality.level', true), {key: 'personality.level', value: 'full'}, 'an on level is kept');
  assert.deepEqual(await store.setExclusive('compaction.strategy', true), {key: 'compaction.strategy', value: 'seahorse'});
  assert.deepEqual(await store.setExclusive('compaction.strategy', false), {key: 'compaction.strategy', value: 'auto'});
  await store.setExclusive('ouroboros.enabled', false);
  await assert.rejects(store.setExclusive('features.speculation', true), /saved by the backend/);
  const saved = await store.read();
  assert.equal(saved.behaviour.personality, 'full'); assert.equal(saved.behaviour.compaction, 'auto');
  assert.deepEqual(saved.exclusives, {'ouroboros.enabled': false});
  assert.deepEqual(exclusiveSwitches(await store.publicSettings()), {'ouroboros.enabled': false, 'rewriter.enabled': false, 'auto_memory.enabled': false, 'agent.instructions.enabled': false, 'personality.level': true, 'compaction.strategy': false, 'compaction.prompt_compress': false, 'reflexion.enabled': true, 'harness_digest.enabled': true, 'standing_orders.inject': true, 'introspection.inject': true});
  assert.deepEqual(exclusiveSwitches(null), {});
  const toml = configTOML(saved, home);
  assert.match(toml, /level = "full"/); assert.match(toml, /strategy = "auto"/);
  assert.match(toml, /ouroboros.\nenabled = false\n$/);
  assert.doesNotMatch(configTOML(validateSettings({provider: 'openai', model: 'main', exclusives: {'features.speculation': true}}), home), /features/);
});

test('safety-wall tables tuned in the previous config.toml survive the desktop rewrite', () => {
  const home = '/fixture-home';
  const previous = [
    'version = 1', '[agent]', 'default_model = "old"', '[security]', 'sandbox_enabled = true',
    '', '  [security.sandbox]', "  image = 'golang:1.23'", "  network = 'bridge'",
    '[session]', 'auto_title = true',
    '[ deploy_hours ]', 'enabled = true', "action = 'block'", "timezone = 'Europe/Berlin'",
    '[[deploy_hours.windows]]', "name = 'weekend'", "days = ['sat', 'sun']", "start = '00:00'", "end = '24:00'",
    '[loop_detection]', 'enabled = true', 'repeat_threshold = 5',
    '[local_database]', 'enabled = false',
  ].join('\r\n');
  const text = configTOML(validateSettings({provider: 'openai', model: 'main', exclusives: {'deploy_hours.enabled': false, 'security.sandbox_enabled': false}}), home, previous);
  // The desktop's own keys win; only the four safety tables are carried, once each.
  assert.match(text, /default_model = "main"/);
  assert.doesNotMatch(text, /default_model = "old"|\[local_database\]|auto_title/);
  assert.match(text, /\nsandbox_enabled = false\n/);
  assert.match(text, /\n\[security\.sandbox\]\nimage = 'golang:1\.23'\nnetwork = 'bridge'\n/);
  assert.match(text, /\n\[deploy_hours\]\nenabled = false\naction = 'block'\ntimezone = 'Europe\/Berlin'\n/);
  assert.match(text, /\n\[\[deploy_hours\.windows\]\]\nname = 'weekend'\ndays = \['sat', 'sun'\]\n/);
  assert.match(text, /\n\[loop_detection\]\nenabled = true\nrepeat_threshold = 5\n/);
  assert.equal((text.match(/^\[deploy_hours\]$/gm) || []).length, 1);
  assert.equal((text.match(/^sandbox_enabled = /gm) || []).length, 1);
  // No previous file: nothing carried.
  assert.doesNotMatch(configTOML(validateSettings({provider: 'openai', model: 'main'}), home, ''), /deploy_hours|loop_detection|security\.sandbox/);
});
