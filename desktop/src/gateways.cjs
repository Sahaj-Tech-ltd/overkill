'use strict';
// Messaging gateways (Telegram, Discord, Slack, Signal, Matrix, Mattermost,
// WhatsApp) run by the Go backend's `overkill gateway --relay`. Each incoming
// chat is answered by a Claude Code or Codex session through AgentHub: the
// backend posts every turn to a loopback relay served here.

const {EventEmitter} = require('node:events');
const {spawn, execFile} = require('node:child_process');
const {overkillEnv} = require('./backend-tools.cjs');
const crypto = require('node:crypto');
const fs = require('node:fs');
const fsp = require('node:fs/promises');
const http = require('node:http');
const path = require('node:path');

// Secrets are stored encrypted and never sent back to the renderer.
const CHANNELS = {
  telegram: {label: 'Telegram', fields: [{key: 'bot_token', label: 'Bot token', secret: true, required: true, help: 'From @BotFather'}]},
  discord: {label: 'Discord', fields: [{key: 'bot_token', label: 'Bot token', secret: true, required: true, help: 'Discord developer portal → Bot'}, {key: 'require_mention', label: 'Only answer when @mentioned in servers', type: 'bool', value: true}]},
  slack: {label: 'Slack', fields: [{key: 'app_token', label: 'App token (xapp-…)', secret: true, required: true}, {key: 'bot_token', label: 'Bot token (xoxb-…)', secret: true, required: true}]},
  signal: {label: 'Signal', fields: [{key: 'rest_api_url', label: 'signal-cli REST URL', required: true, help: 'e.g. http://localhost:8080'}, {key: 'account', label: 'Phone number', required: true}, {key: 'auth_token', label: 'Auth token', secret: true}]},
  matrix: {label: 'Matrix', fields: [{key: 'homeserver_url', label: 'Homeserver URL', required: true}, {key: 'user_id', label: 'User ID', required: true, help: '@bot:example.org'}, {key: 'access_token', label: 'Access token', secret: true, required: true}]},
  email: {label: 'Email (IMAP and SMTP)', fields: [
    {key: 'username', label: 'Mailbox login', required: true, help: 'e.g. agent@example.com'},
    {key: 'password', label: 'Password or app password', secret: true, required: true, help: 'Use an app password where the provider offers one'},
    {key: 'imap_host', label: 'IMAP server', required: true, help: 'e.g. imap.fastmail.com'},
    {key: 'imap_port', label: 'IMAP port', type: 'number', value: 993, min: 1, max: 65535},
    {key: 'imap_tls', label: 'IMAP security', type: 'select', options: ['tls', 'starttls'], value: 'tls'},
    {key: 'smtp_host', label: 'SMTP server', required: true, help: 'e.g. smtp.fastmail.com'},
    {key: 'smtp_port', label: 'SMTP port', type: 'number', value: 587, min: 1, max: 65535},
    {key: 'smtp_tls', label: 'SMTP security', type: 'select', options: ['starttls', 'tls'], value: 'starttls'},
    {key: 'from_address', label: 'Send replies from', help: 'Defaults to the mailbox login'},
    {key: 'allowed_senders', label: 'Only answer these senders', required: true, help: 'Comma-separated: you@example.com, @yourcompany.com'},
    {key: 'folder', label: 'Folder to watch', help: 'INBOX'},
    {key: 'poll_seconds', label: 'Check every (seconds)', type: 'number', value: 60, min: 15, max: 3600},
    {key: 'require_auth', label: 'Only accept mail that passed DMARC, DKIM or SPF at your provider (protects against forged senders)', type: 'bool', value: true},
  ]},
  teams: {label: 'Microsoft Teams', help: 'Webhook channel: point a public HTTPS tunnel (cloudflared, ngrok) at http://127.0.0.1:8789/teams and set it as the Azure Bot messaging endpoint.', fields: [
    {key: 'app_id', label: 'Microsoft App ID', required: true, help: 'Azure Bot resource → Configuration'},
    {key: 'app_password', label: 'App password (client secret)', secret: true, required: true},
    {key: 'tenant_id', label: 'Tenant ID (single-tenant bots)', help: 'Leave empty for a multi-tenant bot'},
    {key: 'require_mention', label: 'Only answer when @mentioned in group chats and channels', type: 'bool', value: true},
    {key: 'allowed_users', label: 'Only answer these users', help: 'Comma-separated Entra object IDs; empty = anyone who can reach the bot'},
    {key: 'notify_conversation_id', label: 'Conversation for notifications'},
  ]},
  googlechat: {label: 'Google Chat', help: 'Webhook channel: point a public HTTPS tunnel (cloudflared, ngrok) at http://127.0.0.1:8789/googlechat and set it as the Chat app HTTP endpoint.', fields: [
    {key: 'audience', label: 'Authentication audience', required: true, help: 'The Cloud project number (recommended) or the exact endpoint URL'},
    {key: 'service_account_json', label: 'Service account JSON key', secret: true, help: 'Optional; needed for answers that take longer than ~25 s and for notifications'},
    {key: 'addon_email', label: 'Add-on service account email', help: 'Only for Chat apps built as Workspace add-ons'},
    {key: 'allowed_users', label: 'Only answer these users', help: 'Comma-separated users/<id> names or email addresses'},
    {key: 'notify_space', label: 'Space for notifications', help: 'spaces/AAAA…'},
  ]},
  line: {label: 'LINE', help: 'Webhook channel: point a public HTTPS tunnel (cloudflared, ngrok) at http://127.0.0.1:8789/line and set it as the Messaging API webhook URL.', fields: [
    {key: 'channel_secret', label: 'Channel secret', secret: true, required: true},
    {key: 'channel_access_token', label: 'Channel access token', secret: true, required: true},
    {key: 'require_mention', label: 'Only answer when @mentioned in groups', type: 'bool', value: true},
    {key: 'allowed_users', label: 'Only answer these users', help: 'Comma-separated LINE user IDs (U…)'},
    {key: 'notify_to', label: 'User or group for notifications'},
  ]},
  feishu: {label: 'Feishu / Lark', help: 'Webhook channel: point a public HTTPS tunnel (cloudflared, ngrok) at http://127.0.0.1:8789/feishu and set it as the event Request URL.', fields: [
    {key: 'app_id', label: 'App ID', required: true},
    {key: 'app_secret', label: 'App secret', secret: true, required: true},
    {key: 'verification_token', label: 'Verification token', secret: true, required: true, help: 'Events & Callbacks → Encryption Strategy'},
    {key: 'encrypt_key', label: 'Encrypt key (recommended)', secret: true},
    {key: 'domain', label: 'Service', type: 'select', options: ['feishu', 'lark'], value: 'feishu'},
    {key: 'require_mention', label: 'Only answer when @mentioned in groups', type: 'bool', value: true},
    {key: 'allowed_users', label: 'Only answer these users', help: 'Comma-separated open_id (ou_…) values'},
    {key: 'notify_chat_id', label: 'Chat for notifications', help: 'oc_…'},
  ]},
  dingtalk: {label: 'DingTalk', help: 'Connects out over Stream mode; no public URL needed.', fields: [
    {key: 'client_id', label: 'Client ID (AppKey)', required: true},
    {key: 'client_secret', label: 'Client secret (AppSecret)', secret: true, required: true},
    {key: 'robot_code', label: 'Robot code', help: 'Defaults to the client ID'},
    {key: 'require_mention', label: 'Only answer when @mentioned in groups', type: 'bool', value: true},
    {key: 'allowed_users', label: 'Only answer these users', help: 'Comma-separated staff or union IDs'},
    {key: 'notify_to', label: 'User for notifications'},
  ]},
  irc: {label: 'IRC', help: 'Connects out to the IRC server; no public URL needed.', fields: [
    {key: 'server', label: 'Server', required: true, help: 'e.g. irc.libera.chat'},
    {key: 'port', label: 'Port', type: 'number', value: 6697, min: 1, max: 65535},
    {key: 'tls', label: 'Use TLS', type: 'bool', value: true},
    {key: 'nick', label: 'Nick', required: true},
    {key: 'sasl_user', label: 'SASL user', help: 'Defaults to the nick'},
    {key: 'sasl_password', label: 'SASL password', secret: true},
    {key: 'channels', label: 'Channels to join', help: 'Comma-separated: #dev, #ops'},
    {key: 'require_mention', label: 'Only answer when the nick is mentioned in channels', type: 'bool', value: true},
    {key: 'allowed_nicks', label: 'Only answer these nicks', help: 'Comma-separated; use SASL-registered nicks'},
    {key: 'notify_target', label: 'Channel or nick for notifications'},
  ]},
  imessage: {label: 'iMessage (BlueBubbles)', help: 'Needs a Mac running the BlueBubbles server; the app polls its REST API.', fields: [
    {key: 'server_url', label: 'BlueBubbles server URL', required: true, help: 'e.g. http://127.0.0.1:1234'},
    {key: 'password', label: 'Server password', secret: true, required: true},
    {key: 'allowed_handles', label: 'Only answer these phone numbers or emails', required: true, help: 'Comma-separated; nobody else is ever answered'},
    {key: 'poll_seconds', label: 'Check every (seconds)', type: 'number', value: 5, min: 2, max: 600},
    {key: 'notify_handle', label: 'Handle for notifications'},
  ]},
  wecom: {label: 'WeCom (企业微信)', help: 'Webhook channel on its own port: point an HTTPS tunnel at http://127.0.0.1:8791/wecom/callback and set it as the app\'s receive-message URL.', fields: [
    {key: 'corp_id', label: 'Corp ID', required: true},
    {key: 'corp_secret', label: 'App secret', secret: true, required: true},
    {key: 'agent_id', label: 'Agent ID', type: 'number', min: 1, max: 1e10, required: true},
    {key: 'token', label: 'Callback token', secret: true, required: true},
    {key: 'encoding_aes_key', label: 'EncodingAESKey', secret: true, required: true},
    {key: 'listen', label: 'Local address', help: '127.0.0.1:8791'},
    {key: 'allowed_users', label: 'Only answer these user IDs', help: 'Comma-separated'},
    {key: 'notify_user', label: 'User ID for notifications'},
  ]},
  qq: {label: 'QQ bot', help: 'QQ Open Platform bot; connects out, no public URL needed.', fields: [
    {key: 'app_id', label: 'App ID', required: true},
    {key: 'client_secret', label: 'Client secret (AppSecret)', secret: true, required: true},
    {key: 'sandbox', label: 'Sandbox environment (only sandbox members can talk to the bot)', type: 'bool', value: false},
    {key: 'allowed_users', label: 'Only answer these user openids', help: 'Comma-separated; empty = anyone who can message the bot'},
    {key: 'notify_user', label: 'User openid for notifications'},
  ]},
  twilio: {label: 'Twilio SMS and voice', help: 'Webhook channel on its own port: point an HTTPS tunnel at http://127.0.0.1:8792 and give its public address below; Twilio calls /twilio/sms and /twilio/voice.', fields: [
    {key: 'account_sid', label: 'Account SID', required: true},
    {key: 'auth_token', label: 'Auth token', secret: true, required: true},
    {key: 'phone_number', label: 'Twilio phone number', required: true, help: '+15551234567'},
    {key: 'public_url', label: 'Public HTTPS address of the tunnel', required: true, help: 'Signatures are checked against it'},
    {key: 'allowed_numbers', label: 'Only answer these numbers', required: true, help: 'Comma-separated +E.164 numbers'},
    {key: 'voice', label: 'Answer phone calls too', type: 'bool', value: false},
    {key: 'voice_name', label: 'Voice', help: 'e.g. Polly.Joanna'},
    {key: 'max_call_minutes', label: 'End calls after (minutes)', type: 'number', value: 10, min: 1, max: 240},
    {key: 'listen', label: 'Local address', help: '127.0.0.1:8792'},
    {key: 'notify_number', label: 'Number for notification texts'},
  ]},
  // [gateways.whatsapp] with [gateways.whatsapp.cloud] / [gateways.whatsapp.whatsmeow]
  // (internal/config WhatsAppConfig). The whatsmeow device store lives in the
  // gateway home; "Pair a phone" runs `overkill whatsapp pair` to fill it.
  whatsapp: {label: 'WhatsApp', pair: 'whatsmeow', help: 'Cloud API (official, needs a Meta business app): point an HTTPS tunnel at http://127.0.0.1:7798 and set it as the app webhook, with the verify token below. Personal number (whatsmeow, unofficial): choose it, save, then Pair a phone and scan the QR code in WhatsApp → Linked devices.', fields: [
    {key: 'backend', label: 'Connection', type: 'select', options: ['cloud', 'whatsmeow'], labels: {cloud: 'Cloud API (official)', whatsmeow: 'Personal number (whatsmeow, QR pairing)'}, value: 'cloud'},
    {key: 'phone_number_id', toml: 'cloud', label: 'Phone number ID (Cloud API)', requiredIf: {backend: 'cloud'}, help: 'Meta app → WhatsApp → API setup'},
    {key: 'access_token', toml: 'cloud', label: 'Access token (Cloud API)', secret: true, requiredIf: {backend: 'cloud'}},
    {key: 'verify_token', toml: 'cloud', label: 'Webhook verify token (Cloud API)', secret: true, requiredIf: {backend: 'cloud'}, help: 'Any string; enter the same one in the Meta webhook settings'},
    {key: 'app_secret', toml: 'cloud', label: 'App secret (Cloud API, checks webhook signatures)', secret: true, requiredIf: {backend: 'cloud'}},
    {key: 'listen', toml: 'cloud', label: 'Local webhook address (Cloud API)', help: '127.0.0.1:7798'},
    {key: 'allowed_from', label: 'Only answer these numbers', type: 'list', required: true, help: 'Comma-separated, country code first, no +: 15551234567, 447700900123'},
    {key: 'notify_jid', label: 'Chat for notifications', help: '15551234567@s.whatsapp.net'},
  ]},
  mattermost: {label: 'Mattermost', fields: [{key: 'server_url', label: 'Server URL', required: true}, {key: 'bot_token', label: 'Bot token', secret: true, required: true}, {key: 'team_name', label: 'Team name', required: true}]},
};

// Every chat gateway pairs unknown senders by default (Go: gateway.DefaultPairingRequired).
// The checkbox writes [gateways.pairing.channels] <name> = "pairing" | "open".
for (const spec of Object.values(CHANNELS)) spec.fields.push({key: 'require_pairing', label: 'Unknown senders must be approved with a pairing code first', type: 'bool', value: true, pairing: true});

// [vision]: describes photos people send to the bots. Without a key the bots
// tell the sender they cannot see images.
const VISION_FIELDS = [
  {key: 'api_key', label: 'Anthropic API key for describing photos', secret: true, help: 'Optional. Without it the bots say they cannot see images.'},
  {key: 'model', label: 'Vision model', help: 'claude-opus-4-5'},
];

const tomlString = v => JSON.stringify(String(v));

const listItems = v => (Array.isArray(v) ? v : String(v).split(',')).map(x => String(x).trim()).filter(Boolean);
const tomlValue = (f, v) => (f.type === 'bool' ? String(!!v) : f.type === 'number' ? String(Math.trunc(Number(v))) : f.type === 'list' ? `[${listItems(v).map(tomlString).join(', ')}]` : tomlString(v));
// A field is required always (required) or only for one choice of another field (requiredIf).
const isRequired = (f, values = {}, spec = null) => f.required === true || (!!f.requiredIf && Object.entries(f.requiredIf).every(([k, want]) => (values[k] ?? spec?.fields.find(x => x.key === k)?.value) === want));

// home: the gateway relay's OVERKILL_HOME, where the WhatsApp device store lives.
// vision: {api_key, model} for the [vision] table (photo descriptions).
function toToml(channels, {home = '', vision = null} = {}) {
  const lines = ['# Written by the Overkill desktop app for its gateway relay. Do not edit.', ''];
  const pairing = [];
  for (const [name, spec] of Object.entries(CHANNELS)) {
    const c = channels[name];
    if (!c?.enabled) continue;
    lines.push(`[gateways.${name}]`, 'enabled = true');
    const sub = new Map();
    for (const f of spec.fields) {
      const v = c.values?.[f.key];
      if (f.pairing) { pairing.push(`${name} = ${tomlString(v === false ? 'open' : 'pairing')}`); continue; }
      if (v === undefined || v === '' || (f.type === 'list' && !listItems(v).length)) continue;
      if (f.toml) { if (!sub.has(f.toml)) sub.set(f.toml, []); sub.get(f.toml).push(`${f.key} = ${tomlValue(f, v)}`); continue; }
      lines.push(`${f.key} = ${tomlValue(f, v)}`);
    }
    if (name === 'whatsapp' && home) { if (!sub.has('whatsmeow')) sub.set('whatsmeow', []); sub.get('whatsmeow').push(`store_path = ${tomlString(path.join(home, 'whatsapp.db'))}`); }
    lines.push('');
    for (const [table, entries] of sub) lines.push(`[gateways.${name}.${table}]`, ...entries, '');
  }
  if (pairing.length) lines.push('[gateways.pairing]', 'enabled = true', '', '[gateways.pairing.channels]', ...pairing, '');
  if (vision?.api_key) lines.push('[vision]', 'enabled = true', 'provider = "anthropic"', `api_key = ${tomlString(vision.api_key)}`, ...(vision.model ? [`model = ${tomlString(vision.model)}`] : []), '');
  return lines.join('\n');
}

class Gateways extends EventEmitter {
  constructor({dir, hub, executable, encryption = null, spawnImpl = spawn}) {
    super();
    this.dir = dir; this.hub = hub; this.executable = executable; this.encryption = encryption; this.spawnImpl = spawnImpl;
    this.file = path.join(dir, 'gateways.json');
    this.home = path.join(dir, 'gateway-home');
    this.config = {account: '', workspace: '', channels: {}, vision: {}};
    this.child = null; this.log = ''; this.traffic = []; this.chats = new Map(); this.relay = null; this.token = '';
    this.loaded = this.load();
  }
  channels() { return Object.entries(CHANNELS).map(([name, spec]) => ({name, label: spec.label, help: spec.help || '', pair: spec.pair || '', fields: spec.fields})); }
  async load() {
    try {
      const doc = JSON.parse(await fsp.readFile(this.file, 'utf8'));
      const channels = {};
      for (const [name, c] of Object.entries(doc.channels || {})) {
        if (!CHANNELS[name]) continue;
        const values = {...(c.values || {})};
        for (const [k, sealed] of Object.entries(c.sealed || {})) { try { values[k] = this.open(sealed); } catch {} }
        channels[name] = {enabled: !!c.enabled, values};
      }
      const vision = {...(doc.vision?.values || {})};
      for (const [k, sealed] of Object.entries(doc.vision?.sealed || {})) { try { vision[k] = this.open(sealed); } catch {} }
      this.config = {account: String(doc.account || ''), workspace: String(doc.workspace || ''), channels, vision};
    } catch {}
  }
  seal(text) { return this.encryption?.isEncryptionAvailable?.() ? {enc: this.encryption.encryptString(text).toString('base64')} : {plain: text}; }
  open(sealed) { return sealed.enc ? this.encryption.decryptString(Buffer.from(sealed.enc, 'base64')) : sealed.plain; }
  async persist() {
    const channels = {};
    for (const [name, c] of Object.entries(this.config.channels)) {
      const values = {}, sealed = {};
      for (const f of CHANNELS[name].fields) {
        const v = c.values?.[f.key];
        if (v === undefined || v === '') continue;
        if (f.secret) sealed[f.key] = this.seal(String(v)); else values[f.key] = v;
      }
      channels[name] = {enabled: c.enabled, values, sealed};
    }
    const vision = {values: {}, sealed: {}};
    for (const f of VISION_FIELDS) {
      const v = this.config.vision?.[f.key];
      if (v === undefined || v === '') continue;
      if (f.secret) vision.sealed[f.key] = this.seal(String(v)); else vision.values[f.key] = v;
    }
    await fsp.mkdir(this.dir, {recursive: true});
    await fsp.writeFile(this.file, JSON.stringify({account: this.config.account, workspace: this.config.workspace, channels, vision}, null, 2), {mode: 0o600});
  }
  async state() {
    await this.loaded;
    const channels = {};
    for (const [name, spec] of Object.entries(CHANNELS)) {
      const c = this.config.channels[name] || {enabled: false, values: {}};
      const values = {};
      for (const f of spec.fields) values[f.key] = f.secret ? (c.values?.[f.key] ? '••••••••' : '') : (c.values?.[f.key] ?? (f.type === 'bool' ? f.value : ''));
      channels[name] = {enabled: !!c.enabled, values, ready: spec.fields.every(f => !isRequired(f, c.values, spec) || !!(f.type === 'list' ? listItems(c.values?.[f.key] || '').length : c.values?.[f.key]))};
    }
    const vision = {configured: !!this.config.vision?.api_key, api_key: this.config.vision?.api_key ? '••••••••' : '', model: this.config.vision?.model || ''};
    return {running: !!this.child, account: this.config.account, workspace: this.config.workspace, channels, vision, log: this.log.slice(-6000), traffic: this.traffic.slice(-50), chats: this.chats.size};
  }
  // Blank secret fields keep the saved value.
  async save(input) {
    await this.loaded;
    if (input?.account !== undefined) this.config.account = String(input.account || '');
    if (input?.workspace !== undefined) this.config.workspace = String(input.workspace || '');
    if (input?.vision && typeof input.vision === 'object') {
      const vision = {...(this.config.vision || {})};
      if (input.vision.clear) delete vision.api_key;
      const key = String(input.vision.api_key ?? '').trim();
      if (key && key !== '••••••••') { if (key.length > 400) throw new Error('Photos: the API key is too long.'); vision.api_key = key; }
      if (input.vision.model !== undefined) {
        const model = String(input.vision.model || '').trim();
        if (model && !/^[\w.:@/-]{1,120}$/.test(model)) throw new Error('Photos: enter a valid model id.');
        if (model) vision.model = model; else delete vision.model;
      }
      this.config.vision = vision;
    }
    for (const [name, patch] of Object.entries(input?.channels || {})) {
      const spec = CHANNELS[name];
      if (!spec) throw new Error(`Unknown gateway: ${name}`);
      const current = this.config.channels[name] || {enabled: false, values: {}};
      const values = {...current.values};
      for (const f of spec.fields) {
        if (!(f.key in (patch.values || {}))) continue;
        let v = patch.values[f.key];
        if (f.type === 'bool') v = !!v;
        else if (f.type === 'number') {
          if (v === '' || v === null || v === undefined) { delete values[f.key]; continue; }
          v = Number(v);
          if (!Number.isInteger(v) || v < (f.min ?? 0) || v > (f.max ?? 1e9)) throw new Error(`${spec.label}: ${f.label} must be a whole number from ${f.min ?? 0} to ${f.max ?? 1e9}.`);
        } else if (f.type === 'select') {
          v = String(v ?? '');
          if (!f.options.includes(v)) throw new Error(`${spec.label}: choose a ${f.label.toLowerCase()}.`);
        } else if (f.type === 'list') {
          v = listItems(v ?? '').join(', ');
          if (v.length > 4000) throw new Error(`${spec.label}: ${f.label} is too long.`);
        } else { v = String(v ?? '').trim(); if (v.length > 4000) throw new Error(`${spec.label}: ${f.label} is too long.`); }
        if (f.secret && v === '') continue;
        if (f.secret && v === '••••••••') continue;
        values[f.key] = v;
      }
      if (patch.clear) for (const f of spec.fields) if (f.secret) delete values[f.key];
      const enabled = patch.enabled === undefined ? current.enabled : !!patch.enabled;
      if (enabled) for (const f of spec.fields) if (isRequired(f, values, spec) && !values[f.key]) throw new Error(`${spec.label}: enter the ${f.label.toLowerCase()} first.`);
      this.config.channels[name] = {enabled, values};
    }
    await this.persist();
    return this.state();
  }
  note(text) { this.log = (this.log + String(text).replace(/\x1b\[[0-9;]*m/g, '')).slice(-20000); this.emit('event', {type: 'gateway', kind: 'log'}); }
  record(entry) {
    this.traffic.push({at: Date.now(), ...entry, text: String(entry.text || '').slice(0, 400)});
    if (this.traffic.length > 200) this.traffic.splice(0, this.traffic.length - 200);
    this.emit('event', {type: 'gateway', kind: 'traffic'});
  }

  // ------------------------------------------------------------- relay --
  async startRelay() {
    if (this.relay) return;
    this.token = crypto.randomBytes(24).toString('hex');
    this.relay = http.createServer((req, res) => this.handle(req, res).catch(error => {
      if (!res.headersSent) { res.writeHead(500, {'content-type': 'application/json'}); res.end(JSON.stringify({error: String(error.message || error)})); }
      else res.end(JSON.stringify({type: 'error', content: String(error.message || error)}) + '\n');
    }));
    await new Promise((resolve, reject) => { this.relay.once('error', reject); this.relay.listen(0, '127.0.0.1', resolve); });
    this.relayUrl = `http://127.0.0.1:${this.relay.address().port}`;
  }
  async handle(req, res) {
    const auth = String(req.headers.authorization || '');
    const expected = `Bearer ${this.token}`;
    if (req.method !== 'POST' || auth.length !== expected.length || !crypto.timingSafeEqual(Buffer.from(auth), Buffer.from(expected))) {
      res.writeHead(401, {'content-type': 'application/json'}); res.end(JSON.stringify({error: 'unauthorized'})); return;
    }
    let raw = '';
    for await (const chunk of req) { raw += chunk; if (raw.length > 1_000_000) throw new Error('Message too large.'); }
    const body = JSON.parse(raw || '{}');
    const chat = String(body.session || 'default').slice(0, 200);
    const json = value => { res.writeHead(200, {'content-type': 'application/json'}); res.end(JSON.stringify(value)); };
    switch (req.url) {
      case '/turn': return this.turn(chat, String(body.text || ''), res);
      case '/interrupt': { const id = this.chats.get(chat); if (id) await this.stopTurn(id); return json({}); }
      case '/steer': {
        const id = this.chats.get(chat);
        if (!id) return json({text: 'Nothing is running.'});
        const r = await this.hub.send({session: id, text: String(body.text || ''), mode: 'steer'});
        return json({text: r?.steered ? 'Added to the running answer.' : 'Queued for after this answer.'});
      }
      case '/command': {
        const id = this.chats.get(chat);
        if (body.command === 'compact' && id) { await this.hub.compact(id); return json({text: 'Compacting the conversation.'}); }
        return json({text: 'That command is not available for this chat.'});
      }
      default: res.writeHead(404, {'content-type': 'application/json'}); res.end(JSON.stringify({error: 'not found'}));
    }
  }
  async stopTurn(id) { try { await this.hub.interrupt(id); } catch {} }
  async sessionFor(chat) {
    const known = this.chats.get(chat);
    if (known) { try { if (this.hub.session(known).status !== 'closed') return known; } catch {} }
    if (!this.config.account) throw new Error('No account is set to answer gateway messages. Pick one in Gateways.');
    if (!this.config.workspace) throw new Error('No workspace is set for gateway chats. Pick one in Gateways.');
    const info = await this.hub.startSession({name: this.config.account, workspace: this.config.workspace});
    this.chats.set(chat, info.id);
    this.emit('event', {type: 'gateway', kind: 'session', session: info.id, chat});
    return info.id;
  }
  async turn(chat, text, res) {
    const id = await this.sessionFor(chat);
    res.writeHead(200, {'content-type': 'application/x-ndjson'});
    const write = line => { if (!res.writableEnded) res.write(JSON.stringify(line) + '\n'); };
    this.record({dir: 'in', chat, text});
    let finished = false;
    const done = new Promise(resolve => {
      const onEvent = e => {
        if (e?.type !== 'session_event' || e.event?.session !== id) return;
        const ev = e.event;
        if (ev.kind === 'text_delta') write({type: 'token', content: ev.text});
        else if (ev.kind === 'tool' && ev.status === 'running') write({type: 'tool', name: ev.name});
        else if (ev.kind === 'turn_end') {
          if (ev.ok) { this.record({dir: 'out', chat, text: ev.text}); write({type: 'done'}); }
          else { this.record({dir: 'error', chat, text: ev.error}); write({type: 'error', content: ev.error || 'The answer did not finish.'}); }
          finished = true; this.hub.off('event', onEvent); resolve();
        }
      };
      this.hub.on('event', onEvent);
      res.on('close', () => { if (!finished) { this.hub.off('event', onEvent); void this.stopTurn(id); resolve(); } });
    });
    try { await this.hub.send({session: id, text}); }
    catch (error) { write({type: 'error', content: error.message}); res.end(); return; }
    await done;
    res.end();
  }

  // ------------------------------------------------------------ process --
  async start() {
    await this.loaded;
    if (this.child) return this.state();
    const enabled = Object.entries(this.config.channels).filter(([, c]) => c.enabled).map(([n]) => n);
    if (!enabled.length) throw new Error('Turn on at least one gateway first.');
    if (!this.config.account) throw new Error('Pick the account that answers.');
    if (!this.config.workspace) throw new Error('Pick the workspace gateway chats work in.');
    if (!this.executable || !fs.existsSync(this.executable)) throw new Error('The Overkill backend binary is missing from this build.');
    await this.startRelay();
    await fsp.mkdir(this.home, {recursive: true});
    await fsp.writeFile(path.join(this.home, 'config.toml'), toToml(this.config.channels, {home: this.home, vision: this.config.vision}), {mode: 0o600});
    this.log = '';
    const child = this.spawnImpl(this.executable, ['gateway', '--relay', this.relayUrl], {
      cwd: this.config.workspace, windowsHide: true,
      env: {...process.env, ...overkillEnv, OVERKILL_HOME: this.home, OVERKILL_GATEWAY_RELAY_TOKEN: this.token, OVERKILL_NO_UPDATE_CHECK: '1'},
    });
    this.child = child;
    child.stdout?.on('data', d => this.note(String(d)));
    child.stderr?.on('data', d => this.note(String(d)));
    child.on('error', error => { this.note(`\nCould not start: ${error.message}\n`); });
    child.on('close', code => {
      if (this.child === child) this.child = null;
      this.note(`\nGateways stopped${code ? ` (exit ${code})` : ''}.\n`);
      this.emit('event', {type: 'gateway', kind: 'status', running: false});
    });
    this.emit('event', {type: 'gateway', kind: 'status', running: true});
    return this.state();
  }
  async stop() {
    const child = this.child;
    if (!child) return this.state();
    await new Promise(resolve => {
      const timer = setTimeout(() => { if (process.platform === 'win32' && child.pid) execFile('taskkill', ['/pid', String(child.pid), '/T', '/F'], () => {}); else child.kill('SIGKILL'); }, 5000);
      child.once('close', () => { clearTimeout(timer); resolve(); });
      if (process.platform === 'win32' && child.pid) execFile('taskkill', ['/pid', String(child.pid), '/T', '/F'], () => {});
      else child.kill('SIGTERM');
    });
    return this.state();
  }
  async close() { this.stopPairing(); await this.stop().catch(() => {}); if (this.relay) { this.relay.close(); this.relay = null; } }

  // ----------------------------------------------------- WhatsApp pairing --
  // `overkill whatsapp pair` prints a QR code (Unicode half blocks) that the
  // renderer shows in a <pre>; it refreshes every ~20 s until the phone scans it.
  async pairWhatsApp() {
    await this.loaded;
    if (this.pairChild) return {pairing: true};
    const wa = this.config.channels.whatsapp;
    if ((wa?.values?.backend || 'cloud') !== 'whatsmeow') throw new Error('Choose "Personal number (whatsmeow)" for WhatsApp and save first. The Cloud API needs no pairing.');
    if (this.child) throw new Error('Stop the gateways before pairing a phone.');
    if (!this.executable || !fs.existsSync(this.executable)) throw new Error('The Overkill backend binary is missing from this build.');
    await fsp.mkdir(this.home, {recursive: true});
    await fsp.writeFile(path.join(this.home, 'config.toml'), toToml({...this.config.channels, whatsapp: {...wa, enabled: true}}, {home: this.home}), {mode: 0o600});
    const child = this.spawnImpl(this.executable, ['whatsapp', 'pair'], {cwd: this.home, windowsHide: true, env: {...process.env, OVERKILL_HOME: this.home, OVERKILL_NO_UPDATE_CHECK: '1', NO_COLOR: '1'}});
    this.pairChild = child; this.pairText = '';
    const send = (extra = {}) => this.emit('event', {type: 'gateway', kind: 'whatsapp_pair', text: this.pairText.slice(-12000), ...extra});
    const note = d => {
      this.pairText += String(d).replace(/\x1b\[[0-9;]*m/g, '');
      // Keep only the newest QR code: each refresh follows the instruction line.
      const at = this.pairText.lastIndexOf('scan this:'); if (at > 0) this.pairText = this.pairText.slice(this.pairText.lastIndexOf('\n', at) + 1);
      send();
    };
    child.stdout?.on('data', note); child.stderr?.on('data', note);
    child.on('error', error => note(`\nCould not start: ${error.message}\n`));
    child.on('close', code => {
      if (this.pairChild === child) this.pairChild = null;
      const unknown = /unknown command/i.test(this.pairText);
      send({done: true, ok: code === 0 && !unknown, error: unknown ? 'This Overkill build has no `whatsapp pair` command yet.' : code ? `Pairing stopped (exit ${code}).` : ''});
    });
    return {pairing: true};
  }
  stopPairing() {
    const child = this.pairChild; if (!child) return {pairing: false};
    this.pairChild = null;
    if (process.platform === 'win32' && child.pid) execFile('taskkill', ['/pid', String(child.pid), '/T', '/F'], () => {}); else child.kill('SIGTERM');
    return {pairing: false};
  }

  // ------------------------------------------------------------ pairing --
  cli(args) {
    return new Promise((resolve, reject) => {
      if (!this.executable || !fs.existsSync(this.executable)) { reject(new Error('The Overkill backend binary is missing from this build.')); return; }
      execFile(this.executable, args, {env: {...process.env, OVERKILL_HOME: this.home, OVERKILL_NO_UPDATE_CHECK: '1'}, windowsHide: true, timeout: 30000, maxBuffer: 4 << 20}, (error, stdout, stderr) => {
        if (error) { reject(new Error(String(stderr || error.message).trim().split('\n').pop())); return; }
        resolve(stdout);
      });
    });
  }
  async pairing() { const out = await this.cli(['pairing', 'list', '--json']); return JSON.parse(out.trim().split('\n').pop()); }
  validChannel(c) { if (!/^[a-z]{2,20}$/.test(String(c))) throw new Error('Invalid channel.'); return String(c); }
  async approve(input) {
    const code = String(input?.code || '').trim();
    if (!/^[A-Za-z0-9-]{3,40}$/.test(code)) throw new Error('Enter the pairing code the sender received.');
    await this.cli(['pairing', 'approve', this.validChannel(input?.channel), code]);
    return this.pairing();
  }
  validSender(input) {
    const id = String(input?.id || '').trim();
    if (!id || id.length > 200 || id.startsWith('-')) throw new Error('Invalid sender.');
    return id;
  }
  // Deny: drop the sender's code, revoke any approval and block them.
  async deny(input) { const id = this.validSender(input); await this.cli(['pairing', 'deny', this.validChannel(input?.channel), id]); return this.pairing(); }
  // Remove: revoke an approval; the sender gets a new code next time.
  async remove(input) { const id = this.validSender(input); await this.cli(['pairing', 'remove', this.validChannel(input?.channel), id]); return this.pairing(); }
  async unblock(input) { const id = this.validSender(input); await this.cli(['pairing', 'unblock', this.validChannel(input?.channel), id]); return this.pairing(); }
}

module.exports = {Gateways, CHANNELS, VISION_FIELDS, toToml, isRequired};
