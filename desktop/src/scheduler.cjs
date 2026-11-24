'use strict';
// Scheduled prompts: once at a time, every N minutes, or daily at HH:MM.
// They run while the app is open; a run missed while it was closed fires
// once when the app starts again (not once per missed slot).
const {EventEmitter} = require('node:events');
const crypto = require('node:crypto');
const fsp = require('node:fs/promises');
const path = require('node:path');

const MAX_ITEMS = 50, MAX_PROMPT = 8000;
const TIME = /^([01]\d|2[0-3]):([0-5]\d)$/;

function nextRun(item, from) {
  if (!item.enabled) return 0;
  if (item.repeat === 'once') return item.lastRun ? 0 : item.at;
  if (item.repeat === 'interval') return (item.lastRun || item.created) + item.minutes * 60000;
  if (item.repeat === 'daily') {
    const [h, m] = item.time.split(':').map(Number);
    const base = new Date(Math.max(from, item.lastRun ? item.lastRun + 60000 : item.created));
    const at = new Date(base); at.setHours(h, m, 0, 0);
    if (at.getTime() < base.getTime()) at.setDate(at.getDate() + 1);
    return at.getTime();
  }
  return 0;
}
function describe(item) {
  if (item.repeat === 'once') return `Once at ${new Date(item.at).toLocaleString(undefined, {dateStyle: 'medium', timeStyle: 'short'})}`;
  if (item.repeat === 'interval') return item.minutes % 60 === 0 ? `Every ${item.minutes / 60 === 1 ? 'hour' : `${item.minutes / 60} hours`}` : `Every ${item.minutes} minutes`;
  return `Daily at ${item.time}`;
}

class Scheduler extends EventEmitter {
  constructor({file, now = () => Date.now(), tickMs = 20000} = {}) {
    super();
    this.file = file; this.now = now; this.tickMs = tickMs; this.items = []; this.timer = null; this.running = new Set();
  }
  async load() {
    try { const data = JSON.parse(await fsp.readFile(this.file, 'utf8')); this.items = Array.isArray(data) ? data.filter(i => i && typeof i.id === 'string').slice(0, MAX_ITEMS) : []; }
    catch { this.items = []; }
    return this.list();
  }
  async save() {
    await fsp.mkdir(path.dirname(this.file), {recursive: true, mode: 0o700});
    const temp = `${this.file}.${process.pid}.tmp`;
    await fsp.writeFile(temp, JSON.stringify(this.items, null, 2), {mode: 0o600});
    await fsp.rename(temp, this.file);
    this.emit('change', this.list());
  }
  view(item) { const next = nextRun(item, this.now()); return {...item, next, when: describe(item), running: this.running.has(item.id)}; }
  list() { return this.items.map(i => this.view(i)); }
  get(id) { const item = this.items.find(i => i.id === id); if (!item) throw new Error('That schedule is gone.'); return item; }
  async add(input) {
    if (this.items.length >= MAX_ITEMS) throw new Error(`At most ${MAX_ITEMS} schedules.`);
    const prompt = typeof input?.prompt === 'string' ? input.prompt.trim() : '';
    if (!prompt) throw new Error('Write the prompt to send.');
    if (prompt.length > MAX_PROMPT) throw new Error('That prompt is too long.');
    const account = String(input?.account || '');
    if (!/^[a-z0-9][a-z0-9-]{0,39}$/.test(account)) throw new Error('Choose an account.');
    const workspace = String(input?.workspace || '');
    if (!path.isAbsolute(workspace)) throw new Error('Choose a workspace first.');
    const item = {id: `s${crypto.randomBytes(6).toString('hex')}`, account, prompt, workspace, repeat: input?.repeat, enabled: true, created: this.now(), lastRun: 0, lastResult: ''};
    if (item.repeat === 'once') {
      const at = Number(input?.at);
      if (!Number.isFinite(at) || at < this.now() - 60000) throw new Error('Pick a time in the future.');
      item.at = at;
    } else if (item.repeat === 'interval') {
      const minutes = Math.round(Number(input?.minutes));
      if (!Number.isFinite(minutes) || minutes < 5 || minutes > 7 * 24 * 60) throw new Error('Repeat every 5 minutes to 7 days.');
      item.minutes = minutes;
    } else if (item.repeat === 'daily') {
      if (!TIME.test(String(input?.time || ''))) throw new Error('Pick a time of day like 09:30.');
      item.time = input.time;
    } else throw new Error('Choose how often it runs.');
    this.items.push(item);
    await this.save();
    return this.view(item);
  }
  async remove(id) { this.get(id); this.items = this.items.filter(i => i.id !== id); await this.save(); return {removed: true}; }
  async setEnabled(id, enabled) {
    const item = this.get(id);
    item.enabled = !!enabled;
    // Resuming an interval starts its clock now rather than firing at once.
    if (item.enabled && item.repeat === 'interval') item.lastRun = Math.max(item.lastRun, this.now() - item.minutes * 60000 + 60000);
    await this.save();
    return this.view(item);
  }
  async runNow(id) { return this.fire(this.get(id)); }
  async fire(item) {
    if (this.running.has(item.id)) return {skipped: true};
    this.running.add(item.id);
    item.lastRun = this.now();
    if (item.repeat === 'once') item.enabled = false;
    await this.save();
    try {
      const handlers = this.listeners('fire');
      if (!handlers.length) throw new Error('Nothing is listening for schedules.');
      const result = await handlers[0](this.view(item));
      item.lastResult = `ok: ${String(result?.text || 'sent').slice(0, 200)}`;
    } catch (error) {
      item.lastResult = `error: ${String(error?.message || error).slice(0, 300)}`;
    } finally {
      this.running.delete(item.id);
      await this.save().catch(() => {});
    }
    return this.view(item);
  }
  async tick() {
    const now = this.now();
    const due = this.items.filter(i => i.enabled && !this.running.has(i.id) && (() => { const n = nextRun(i, now); return n && n <= now; })());
    for (const item of due) await this.fire(item);
    return due.length;
  }
  start() { if (!this.timer) { this.timer = setInterval(() => { this.tick().catch(() => {}); }, this.tickMs); this.timer.unref?.(); } }
  stop() { clearInterval(this.timer); this.timer = null; }
}

module.exports = {Scheduler, nextRun, describe};
