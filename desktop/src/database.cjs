'use strict';
// A private PostgreSQL for Overkill's database-backed features (cron, alarms,
// routines, SOPs, memory orchestrator). It runs in Docker from an image that is
// already on this computer, listens on loopback only, and its password is
// sealed with the OS keychain. Its URL goes only to Overkill's own processes
// (through overkillEnv), never to agent shells.
const fs = require('node:fs'), fsp = require('node:fs/promises'), path = require('node:path'), net = require('node:net'), crypto = require('node:crypto');
const {execFile} = require('node:child_process');

const IMAGE = 'postgres:16', CONTAINER = 'overkill-postgres', VOLUME = 'overkill-pgdata';

function freePort() {
  return new Promise((resolve, reject) => { const s = net.createServer(); s.unref(); s.on('error', reject); s.listen(0, '127.0.0.1', () => { const {port} = s.address(); s.close(() => resolve(port)); }); });
}

class LocalDatabase {
  constructor({dir, env, encryption = null, docker = 'docker', execFileImpl = execFile, image = IMAGE, container = CONTAINER, volume = VOLUME, readyTimeoutMs = 90000}) {
    Object.assign(this, {dir, env, encryption, docker, execFileImpl, image, container, volume, readyTimeoutMs});
    this.file = path.join(dir, 'database.json');
  }
  run(args, timeout = 60000) {
    return new Promise(resolve => this.execFileImpl(this.docker, args, {windowsHide: true, timeout, maxBuffer: 4 << 20}, (error, stdout, stderr) => resolve({ok: !error, out: String(stdout || '').trim(), err: String(stderr || error?.message || '').trim()})));
  }
  seal(text) { return this.encryption?.isEncryptionAvailable?.() ? {sealed: this.encryption.encryptString(text).toString('base64')} : {plain: text}; }
  open(value) { if (!value) return ''; if (value.sealed) return this.encryption.decryptString(Buffer.from(value.sealed, 'base64')); return value.plain || ''; }
  async saved() { try { return JSON.parse(await fsp.readFile(this.file, 'utf8')); } catch { return null; } }
  async save(data) { await fsp.mkdir(this.dir, {recursive: true}); await fsp.writeFile(this.file, JSON.stringify(data, null, 2), {mode: 0o600}); }
  url(saved) {
    if (saved?.external) return this.open(saved.external);
    return `postgres://overkill:${encodeURIComponent(this.open(saved.password))}@127.0.0.1:${saved.port}/overkill?sslmode=disable`;
  }
  apply(url) { if (url) this.env.DATABASE_URL = url; else delete this.env.DATABASE_URL; }

  async state() {
    const saved = await this.saved();
    if (saved?.external) { this.apply(this.url(saved)); return {mode: 'external', running: true, docker: null, image: null, where: redact(this.url(saved))}; }
    const version = await this.run(['version', '--format', '{{.Server.Version}}'], 15000);
    if (!version.ok) { this.apply(''); return {mode: 'local', docker: false, running: false, detail: /not recognized|ENOENT|not found/i.test(version.err) ? 'Docker is not installed.' : 'Docker is not running. Start Docker Desktop.'}; }
    const image = (await this.run(['image', 'inspect', '--format', '{{.Id}}', this.image], 15000)).ok;
    const running = (await this.run(['inspect', '-f', '{{.State.Running}}', this.container], 15000)).out === 'true';
    const ready = running && saved ? (await this.run(['exec', this.container, 'pg_isready', '-U', 'overkill', '-d', 'overkill'], 15000)).ok : false;
    this.apply(ready ? this.url(saved) : '');
    return {mode: 'local', docker: true, image, running: ready, created: !!saved, where: saved ? `127.0.0.1:${saved.port}` : '', imageName: this.image};
  }
  async start() {
    let saved = await this.saved();
    if (saved?.external) throw new Error('Overkill is using your own database. Forget it first to use a local one.');
    if (!(await this.run(['image', 'inspect', '--format', '{{.Id}}', this.image], 15000)).ok) throw new Error(`The ${this.image} image is not on this computer. Download it first.`);
    const exists = (await this.run(['inspect', '-f', '{{.State.Status}}', this.container], 15000)).ok;
    if (exists && saved) {
      const r = await this.run(['start', this.container]);
      if (!r.ok) throw new Error(`Could not start the database: ${r.err}`);
    } else {
      if (exists) await this.run(['rm', '-f', this.container]);
      // A new volume per setup: Postgres only reads the password when it creates the data.
      saved = {port: await freePort(), password: this.seal(crypto.randomBytes(24).toString('base64url')), volume: `${this.volume}-${crypto.randomBytes(4).toString('hex')}`};
      const r = await this.run(['run', '-d', '--pull', 'never', '--name', this.container, '--restart', 'unless-stopped', '-p', `127.0.0.1:${saved.port}:5432`,
        '-e', 'POSTGRES_USER=overkill', '-e', `POSTGRES_PASSWORD=${this.open(saved.password)}`, '-e', 'POSTGRES_DB=overkill', '-v', `${saved.volume}:/var/lib/postgresql/data`, this.image], 120000);
      if (!r.ok) throw new Error(`Could not start the database: ${r.err.split('\n').pop()}`);
      await this.save(saved);
    }
    const until = Date.now() + this.readyTimeoutMs;
    while (Date.now() < until) {
      if ((await this.run(['exec', this.container, 'pg_isready', '-U', 'overkill', '-d', 'overkill'], 15000)).ok) {
        // A first boot restarts once after initdb; check it answers a query.
        if ((await this.run(['exec', this.container, 'psql', '-U', 'overkill', '-d', 'overkill', '-c', 'select 1'], 15000)).ok) { this.apply(this.url(saved)); return this.state(); }
      }
      await new Promise(r => setTimeout(r, 1000));
    }
    throw new Error('The database did not become ready in time.');
  }
  async stop() {
    const saved = await this.saved();
    if (saved?.external) throw new Error('Overkill is using your own database; there is nothing to stop.');
    await this.run(['stop', this.container]);
    this.apply('');
    return this.state();
  }
  // Downloads the image (about 150 MB). Only on the person's click.
  async pull() {
    const r = await this.run(['pull', this.image], 15 * 60000);
    if (!r.ok) throw new Error(`Download failed: ${r.err.split('\n').pop()}`);
    return this.state();
  }
  async useExternal(url) {
    const value = String(url || '').trim();
    if (!/^postgres(ql)?:\/\/[^\s]+$/.test(value) || value.length > 2000) throw new Error('Give a postgres:// connection URL.');
    await this.save({external: this.seal(value)});
    this.apply(value);
    return this.state();
  }
  async forget() {
    const saved = await this.saved();
    if (saved?.external) await fsp.rm(this.file, {force: true});
    this.apply('');
    return this.state();
  }
}
function redact(url) { try { const u = new URL(url); if (u.password) u.password = '••••'; return u.toString(); } catch { return 'postgres://…'; } }

module.exports = {LocalDatabase, redact, IMAGE};
