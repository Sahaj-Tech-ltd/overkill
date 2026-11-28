const fs = require('node:fs/promises');
const path = require('node:path');
const crypto = require('node:crypto');
const credentialStore = process.platform === 'darwin' ? 'Keychain' : 'Credential store';
const credentialAdvice = process.platform === 'darwin' ? 'Unlock or authorize access in macOS' : 'Unlock or authorize access in your operating system';

const types = new Set(['openai', 'anthropic', 'custom']);
// Go agent approval levels: supervised asks per its rules, safe asks before every
// tool, yolo asks only for dangerous commands, auto never asks.
const AUTONOMY = ['supervised', 'safe', 'yolo', 'auto'];
// Agent behaviour keys the chat backend reads from config.toml (internal/config)
// plus the user.yaml safety profile (internal/config/profiles.go).
const THINKING = ['off', 'minimal', 'low', 'medium', 'high', 'x-high'];
const PERSONALITY = ['off', 'subtle', 'witty', 'full'];
const COMPACTION = ['auto', 'seahorse', 'lcm', 'legacy'];
const SAFETY_PROFILES = ['yolo', 'default', 'paranoid', 'enterprise', 'remote'];
const MODEL_ID = /^[\w./:@+-]{1,200}$/;
// maxSessions is session.max_sessions (0 keeps every session); bashValidators
// is security.bash_validators (the shell validator chain, on by default).
// Context engines (docs/context-engines.md): reflexion notes, harness notes,
// standing orders and introspection notes default on; prompt compression is
// off (an extra model call that rewrites tool guidance lossily).
const BEHAVIOUR_DEFAULTS = Object.freeze({thinking: 'off', personality: 'subtle', language: 'en', rewriter: false, autoMemory: false, compaction: 'auto', compactSoft: 50, compactHard: 95, fallbackModels: [], safetyProfile: 'yolo', maxSessions: 0, bashValidators: true, promptCompress: false, reflexion: true, harnessDigest: true, standingOrders: true, introspection: true});
const BEHAVIOUR_SWITCHES = ['rewriter', 'autoMemory', 'promptCompress', 'reflexion', 'harnessDigest', 'standingOrders', 'introspection', 'bashValidators'];
function validateBehaviour(input) {
  if (!input || typeof input !== 'object' || Array.isArray(input)) throw new Error('Agent behaviour must be an object.');
  for (const key of Object.keys(input)) if (!Object.hasOwn(BEHAVIOUR_DEFAULTS, key)) throw new Error('Unknown agent behaviour setting.');
  const out = {...BEHAVIOUR_DEFAULTS, ...input};
  if (!THINKING.includes(out.thinking)) throw new Error('Choose a thinking level.');
  if (!PERSONALITY.includes(out.personality)) throw new Error('Choose a personality level.');
  if (typeof out.language !== 'string' || !/^[a-z]{2,3}(-[A-Za-z0-9]{2,8})?$/.test(out.language)) throw new Error('Enter a language code such as en or pt-BR.');
  for (const key of BEHAVIOUR_SWITCHES) if (typeof out[key] !== 'boolean') throw new Error('Invalid agent behaviour switch.');
  if (!Number.isInteger(out.maxSessions) || out.maxSessions < 0 || out.maxSessions > 1000000) throw new Error('Keep at most must be a whole number of sessions (0 keeps them all).');
  if (!COMPACTION.includes(out.compaction)) throw new Error('Choose a compaction strategy.');
  for (const key of ['compactSoft', 'compactHard']) if (!Number.isInteger(out[key]) || out[key] < 1 || out[key] > 100) throw new Error('Compaction triggers must be whole percentages from 1 to 100.');
  if (out.compactSoft >= out.compactHard) throw new Error('The soft compaction trigger must be below the hard trigger.');
  if (!Array.isArray(out.fallbackModels) || out.fallbackModels.length > 5 || out.fallbackModels.some(model => typeof model !== 'string' || !MODEL_ID.test(model))) throw new Error('List up to five valid fallback model IDs.');
  if (!SAFETY_PROFILES.includes(out.safetyProfile)) throw new Error('Choose a safety profile.');
  return {...out, fallbackModels: [...new Set(out.fallbackModels)]};
}
// Exclusives panel switches: backend config keys (dotted TOML paths such as
// "personality.cooking") set to true or false. They are written into the
// backend's config.toml on every start, next to the behaviour settings.
const EXCLUSIVE_KEY = /^[a-z][a-z0-9_]{0,40}(\.[a-z][a-z0-9_]{0,40}){1,3}$/;
// Tables configTOML owns outright, or that are arrays of tables in it.
const EXCLUSIVE_FORBIDDEN = new Set(['providers', 'session', 'version']);
// Keys that already have a desktop setting: a switch changes that setting, so
// the Settings dialog and the Exclusives panel never disagree.
// personality.level and compaction.strategy are not booleans: the switch maps
// to a level (off, or the saved level / subtle) and a strategy (seahorse / auto).
const EXCLUSIVE_MANAGED = Object.freeze({'rewriter.enabled': ['behaviour', 'rewriter'], 'auto_memory.enabled': ['behaviour', 'autoMemory'], 'agent.instructions.enabled': ['settings', 'workspaceInstructions'], 'personality.level': ['behaviour', 'personality'], 'compaction.strategy': ['behaviour', 'compaction'], 'compaction.prompt_compress': ['behaviour', 'promptCompress'], 'reflexion.enabled': ['behaviour', 'reflexion'], 'harness_digest.enabled': ['behaviour', 'harnessDigest'], 'standing_orders.inject': ['behaviour', 'standingOrders'], 'introspection.inject': ['behaviour', 'introspection']});
const SWITCH_VALUE = Object.freeze({
  personality: (on, current) => (on ? (current && current !== 'off' ? current : 'subtle') : 'off'),
  compaction: (on, current) => (on ? 'seahorse' : current && current !== 'seahorse' ? current : 'auto'),
});
const SWITCH_READ = Object.freeze({personality: value => value !== 'off', compaction: value => value === 'seahorse'});
// features.<flag> lives in the backend's features.toml (config.update), not in config.toml.
const isFeatureKey = key => typeof key === 'string' && key.startsWith('features.');
function validExclusiveKey(key) {
  return typeof key === 'string' && EXCLUSIVE_KEY.test(key) && !EXCLUSIVE_FORBIDDEN.has(key.split('.')[0]) && key !== 'security.autonomy_level';
}
function validateExclusives(input) {
  if (!input || typeof input !== 'object' || Array.isArray(input)) throw new Error('Exclusive switches must be an object.');
  const entries = Object.entries(input);
  if (entries.length > 64) throw new Error('Too many exclusive switches.');
  const out = {};
  for (const [key, value] of entries) {
    if (!validExclusiveKey(key)) throw new Error('Invalid exclusive switch name.');
    if (typeof value !== 'boolean') throw new Error('Exclusive switches must be on or off.');
    if (!Object.hasOwn(EXCLUSIVE_MANAGED, key) && !isFeatureKey(key)) out[key] = value;
  }
  return out;
}
function validateSettings(input) {
  if (!input || typeof input !== 'object' || Array.isArray(input)) throw new Error('Settings must be an object.');
  for (const key of Object.keys(input)) if (!['provider', 'model', 'baseURL', 'apiKey', 'workspaceInstructions', 'autoMode', 'autonomy', 'behaviour', 'exclusives'].includes(key)) throw new Error('Unknown setting.');
  if (!types.has(input.provider)) throw new Error('Choose a supported provider.');
  if (typeof input.model !== 'string' || !/^[\w./:@+-]{1,200}$/.test(input.model)) throw new Error('Enter a valid model ID.');
  const baseURL = input.baseURL || '';
  if (typeof baseURL !== 'string' || baseURL.length > 2048) throw new Error('Invalid provider URL.');
  if (baseURL) {
    const url = new URL(baseURL);
    if (!['https:', 'http:'].includes(url.protocol) || url.username || url.password || url.search || url.hash) throw new Error('Use an HTTP(S) URL without credentials, query or fragment.');
    if (url.protocol === 'http:' && !['127.0.0.1', 'localhost', '[::1]'].includes(url.hostname)) throw new Error('Remote providers require HTTPS.');
  }
  if (input.provider === 'custom' && !baseURL) throw new Error('Enter the compatible provider URL.');
  if (input.apiKey !== undefined && (typeof input.apiKey !== 'string' || input.apiKey.length > 8192 || /[\r\n\0]/.test(input.apiKey))) throw new Error('Invalid API key.');
  for(const key of ['workspaceInstructions','autoMode'])if(input[key]!==undefined && typeof input[key]!=='boolean')throw new Error('Invalid workspace preference.');
  if (input.autonomy !== undefined && !AUTONOMY.includes(input.autonomy)) throw new Error('Choose an approval level.');
  const out = {provider: input.provider, model: input.model, baseURL, workspaceInstructions: input.workspaceInstructions ?? false, autoMode: input.autoMode ?? false};
  // autonomy (supervised, safe, yolo, auto) is newer than autoMode; when set it wins.
  if (input.autonomy) { out.autonomy = input.autonomy; out.autoMode = input.autonomy === 'auto'; }
  if (input.behaviour !== undefined) out.behaviour = validateBehaviour(input.behaviour);
  if (input.exclusives !== undefined) out.exclusives = validateExclusives(input.exclusives);
  return out;
}

async function atomicWrite(file, data) {
  await fs.mkdir(path.dirname(file), {recursive: true, mode: 0o700});
  const temporary = `${file}.${crypto.randomUUID()}.tmp`;
  try {
    const handle = await fs.open(temporary, 'wx', 0o600);
    try { await handle.writeFile(data); await handle.sync(); } finally { await handle.close(); }
    await fs.rename(temporary, file);
  } finally { await fs.rm(temporary, {force: true}); }
}

// Only the main process receives a decrypted key. A single atomic document
// keeps settings and their encrypted credential in the same revision.
class SettingsStore {
  constructor(directory, encryption, {keychainTimeoutMs = 15000} = {}) { this.file = path.join(directory, 'settings.json'); this.encryption = encryption; this.keychainTimeoutMs = keychainTimeoutMs; this.pending = Promise.resolve(); }
  async keychain(method, ...args) {
    let timer;
    try {
      return await Promise.race([
        Promise.resolve().then(() => this.encryption[method](...args)),
        new Promise((_, reject) => { timer = setTimeout(() => reject(new Error(`${credentialStore} did not respond. ${credentialAdvice}, then reconnect.`)), this.keychainTimeoutMs); }),
      ]);
    } finally { clearTimeout(timer); }
  }
  serial(operation) {
    const result = this.pending.then(operation);
    this.pending = result.catch(() => {});
    return result;
  }
  read() { return this.serial(() => this.load()); }
  async document() {
    let doc;
    try { doc = JSON.parse(await fs.readFile(this.file, 'utf8')); }
    catch (error) { if (error.code === 'ENOENT') return null; throw new Error('Saved settings could not be read.'); }
    if (doc.version !== 1 || typeof doc.credential !== 'string') throw new Error('Unsupported settings format.');
    validateSettings(doc.settings);
    return doc;
  }
  async load() {
    const doc = await this.document();
    if (!doc) return null;
    const settings = validateSettings(doc.settings);
    if (!await this.keychain('isAsyncEncryptionAvailable')) throw new Error(`Unlock the ${credentialStore} to access the provider key.`);
    const {result: apiKey, shouldReEncrypt} = await this.keychain('decryptStringAsync', Buffer.from(doc.credential, 'base64'));
    if (shouldReEncrypt) {
      doc.credential = (await this.keychain('encryptStringAsync', apiKey)).toString('base64');
      await atomicWrite(this.file, JSON.stringify(doc));
    }
    return {...settings, apiKey};
  }
  save(input) { return this.serial(() => this.persist(input)); }
  async persist(input) {
    const settings = validateSettings(input);
    // The provider dialog does not send the Exclusives switches; keep them.
    if (input.exclusives === undefined) {
      const saved = (await this.document())?.settings?.exclusives;
      if (saved) settings.exclusives = validateExclusives(saved);
    }
    const previous = input.apiKey ? null : await this.load();
    const apiKey = input.apiKey || (previous?.provider === settings.provider && previous.baseURL === settings.baseURL ? previous.apiKey : '');
    if (!apiKey) throw new Error('Enter a provider API key.');
    if (!await this.keychain('isAsyncEncryptionAvailable')) throw new Error(`Unlock the ${credentialStore} before saving credentials.`);
    const credential = (await this.keychain('encryptStringAsync', apiKey)).toString('base64');
    await atomicWrite(this.file, JSON.stringify({version: 1, settings, credential}));
    return settings;
  }
  // One Exclusives switch. Saved without touching the encrypted credential.
  setExclusive(key, value) {
    return this.serial(async () => {
      if (!validExclusiveKey(key)) throw new Error('Invalid exclusive switch name.');
      if (typeof value !== 'boolean') throw new Error('Exclusive switches must be on or off.');
      const doc = await this.document();
      if (!doc) throw new Error('Connect a provider first. Exclusive switches are saved with your provider settings.');
      const settings = {...doc.settings};
      if (isFeatureKey(key)) throw new Error('Feature flags are saved by the backend, not in the desktop settings.');
      const managed = EXCLUSIVE_MANAGED[key];
      let stored = value;
      if (managed?.[0] === 'behaviour') {
        const field = managed[1], current = settings.behaviour?.[field];
        stored = SWITCH_VALUE[field] ? SWITCH_VALUE[field](value, current) : value;
        settings.behaviour = validateBehaviour({...(settings.behaviour || {}), [field]: stored});
      } else if (managed) settings[managed[1]] = value;
      else settings.exclusives = validateExclusives({...(settings.exclusives || {}), [key]: value});
      doc.settings = validateSettings(settings);
      await atomicWrite(this.file, JSON.stringify(doc));
      return {key, value: stored};
    });
  }
  async publicSettings() { const doc = await this.document(); return doc && {...validateSettings(doc.settings), hasKey: !!doc.credential}; }
}

// Safety-wall tables the desktop does not generate: windows, time zone,
// branches, thresholds and the sandbox image are tuned in config.toml (by
// hand, or saved there by config.update), so a restart keeps them. The
// Exclusives switches still decide each table's enabled key.
const CARRIED_TABLES = new Set(['deploy_hours', 'deploy_hours.windows', 'loop_detection', 'security.sandbox']);
const TABLE_HEADER = /^\s*\[\[?\s*([A-Za-z0-9_.-]+)\s*\]\]?\s*(?:#.*)?$/;
function carriedTables(previous) {
  if (typeof previous !== 'string' || !previous) return '';
  const out = [];
  let keep = false;
  for (const raw of previous.split(/\r?\n/)) {
    const header = TABLE_HEADER.exec(raw);
    if (header) keep = CARRIED_TABLES.has(header[1]);
    // Headers are written canonically, so the Exclusives merge finds them.
    const line = header ? (/^\s*\[\[/.test(raw) ? `[[${header[1]}]]` : `[${header[1]}]`) : raw.trim();
    if (keep && line) out.push(line);
  }
  return out.length ? out.join('\n') + '\n' : '';
}

function configTOML(settings, backendHome, previous = '') {
  // JSON strings are a subset of TOML basic strings for these validated values.
  const quote = JSON.stringify;
  const behaviour = settings.behaviour ? validateBehaviour(settings.behaviour) : null;
  const fallbacks = behaviour ? behaviour.fallbackModels.filter(model => model !== settings.model) : [];
  // Fallbacks reuse the desktop provider (agent.fallback_models takes "provider/model").
  const fallbackLine = fallbacks.length ? `fallback_models = [${fallbacks.map(model => quote(`desktop/${model}`)).join(', ')}]\n` : '';
  const extraModels = fallbacks.map(model => `[[providers.models]]\nid = ${quote(model)}\nname = ${quote(model)}\n`).join('');
  let text = `version = 1\n[agent]\ndefault_provider = "desktop"\ndefault_model = ${quote(settings.model)}\nmax_turns = 40\n${fallbackLine}[agent.instructions]\nenabled = ${settings.workspaceInstructions === true}\n[[providers]]\nname = "desktop"\ntype = ${quote(settings.provider)}\napi_key = "${"$"}{OVERKILL_DESKTOP_PROVIDER_KEY}"\nbase_url = ${quote(settings.baseURL)}\n[[providers.models]]\nid = ${quote(settings.model)}\nname = ${quote(settings.model)}\n${extraModels}[session]\ndata_dir = ${quote(path.join(backendHome, 'sessions'))}\n${behaviour ? `max_sessions = ${behaviour.maxSessions}\n` : ''}[security]\nautonomy_level = ${quote(AUTONOMY.includes(settings.autonomy) ? settings.autonomy : settings.autoMode === true ? "auto" : "supervised")}\nsandbox_enabled = false\n${behaviour ? `bash_validators = ${behaviour.bashValidators}\n` : ''}`;
  if (behaviour) {
    text += `[thinking]\nlevel = ${quote(behaviour.thinking)}\n[personality]\nlevel = ${quote(behaviour.personality)}\nlanguage = ${quote(behaviour.language)}\n`;
    text += `[rewriter]\nenabled = ${behaviour.rewriter}\nstrip_sycophancy = ${behaviour.rewriter}\nanti_pattern_guard = ${behaviour.rewriter}\nllm_rewrite = false\n`;
    text += `[auto_memory]\nenabled = ${behaviour.autoMemory}\n[compaction]\nstrategy = ${quote(behaviour.compaction)}\nsoft_trigger_percent = ${behaviour.compactSoft}\nhard_trigger_percent = ${behaviour.compactHard}\nprompt_compress = ${behaviour.promptCompress}\n`;
    text += `[reflexion]\nenabled = ${behaviour.reflexion}\n[harness_digest]\nenabled = ${behaviour.harnessDigest}\n[standing_orders]\ninject = ${behaviour.standingOrders}\n[introspection]\ninject = ${behaviour.introspection}\n`;
  }
  return mergeExclusives(text + carriedTables(previous), settings.exclusives);
}
// Writes each Exclusives switch into its table: after the table's header when
// configTOML already wrote it (replacing a key it already set, since TOML
// rejects duplicates), otherwise in a new table at the end.
function mergeExclusives(text, exclusives) {
  if (!exclusives) return text;
  const groups = new Map();
  for (const [key, value] of Object.entries(validateExclusives(exclusives))) {
    const parts = key.split('.'), name = parts.pop(), table = parts.join('.');
    if (!groups.has(table)) groups.set(table, []);
    groups.get(table).push([name, value]);
  }
  const lines = text.replace(/\n$/, '').split('\n');
  for (const [table, pairs] of groups) {
    const header = lines.indexOf(`[${table}]`);
    if (header < 0) { lines.push(`[${table}]`, ...pairs.map(([name, value]) => `${name} = ${value}`)); continue; }
    let end = lines.findIndex((line, index) => index > header && line.startsWith('['));
    if (end < 0) end = lines.length;
    for (const [name, value] of pairs) {
      const existing = lines.slice(header + 1, end).findIndex(line => line.startsWith(`${name} = `));
      if (existing >= 0) lines[header + 1 + existing] = `${name} = ${value}`;
      else { lines.splice(header + 1, 0, `${name} = ${value}`); end++; }
    }
  }
  return lines.join('\n') + '\n';
}
// The backend reads the safety profile from <OVERKILL_HOME>/user.yaml.
function userYAML(settings) {
  if (!settings?.behaviour) return null;
  return `schema_version: 1\nprofile: ${validateBehaviour(settings.behaviour).safetyProfile}\n`;
}
// What each Exclusives switch is set to in these settings, as on/off.
function exclusiveSwitches(settings) {
  if (!settings) return {};
  const out = {...(settings.exclusives || {})};
  for (const [key, [where, field]] of Object.entries(EXCLUSIVE_MANAGED)) {
    const value = where === 'settings' ? settings[field] : settings.behaviour?.[field];
    if (value === undefined) continue;
    out[key] = SWITCH_READ[field] ? SWITCH_READ[field](value) : value === true;
  }
  return out;
}
module.exports = {exclusiveSwitches, isFeatureKey, SettingsStore, validateSettings, validateBehaviour, validateExclusives, validExclusiveKey, EXCLUSIVE_MANAGED, atomicWrite, configTOML, userYAML, THINKING, PERSONALITY, COMPACTION, SAFETY_PROFILES, BEHAVIOUR_DEFAULTS};
