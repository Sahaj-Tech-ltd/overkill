'use strict';
// Saved prompts: reusable instructions that work as /name in any session,
// Claude Code or Codex alike. $ARGUMENTS in the text is replaced with
// whatever follows the command; without it, the arguments are appended.
const crypto = require('node:crypto');
const fsp = require('node:fs/promises');
const path = require('node:path');

const NAME = /^[a-z0-9][a-z0-9-]{0,39}$/;
const RESERVED = new Set(['fork', 'export', 'compact', 'new', 'check', 'redteam', 'browser', 'worktree', 'terminal', 'clear', 'help', 'model', 'login', 'logout']);
const MAX = 200, MAX_TEXT = 32000;

function expand(text, args) {
  args = String(args || '').trim();
  if (text.includes('$ARGUMENTS')) return text.split('$ARGUMENTS').join(args);
  return args ? `${text}\n\n${args}` : text;
}

class PromptLibrary {
  constructor({file}) { this.file = file; this.items = null; }
  async load() {
    if (this.items) return this.items;
    try { const data = JSON.parse(await fsp.readFile(this.file, 'utf8')); this.items = Array.isArray(data) ? data.filter(p => p && NAME.test(p.name) && typeof p.text === 'string').slice(0, MAX) : []; }
    catch { this.items = []; }
    return this.items;
  }
  async write() {
    await fsp.mkdir(path.dirname(this.file), {recursive: true, mode: 0o700});
    const temp = `${this.file}.${process.pid}.${crypto.randomBytes(3).toString('hex')}.tmp`;
    await fsp.writeFile(temp, JSON.stringify(this.items, null, 2), {mode: 0o600});
    await fsp.rename(temp, this.file);
  }
  async list() { return (await this.load()).map(p => ({...p})).sort((a, b) => a.name.localeCompare(b.name)); }
  async save(input) {
    await this.load();
    const name = String(input?.name || '').trim().toLowerCase();
    if (!NAME.test(name)) throw new Error('Use a short name of lowercase letters, numbers and dashes, like review-pr.');
    if (RESERVED.has(name)) throw new Error(`/${name} is a built-in command. Pick another name.`);
    const text = typeof input?.text === 'string' ? input.text.trim() : '';
    if (!text) throw new Error('Write the prompt text.');
    if (text.length > MAX_TEXT) throw new Error('That prompt is too long.');
    const description = String(input?.description || '').trim().slice(0, 200);
    const previous = input?.previous ? String(input.previous) : '';
    if (this.items.some(p => p.name === name && p.name !== previous)) throw new Error(`There is already a prompt called /${name}.`);
    const item = {name, description, text, updated: Date.now()};
    const at = previous ? this.items.findIndex(p => p.name === previous) : -1;
    if (at >= 0) this.items[at] = item;
    else { if (this.items.length >= MAX) throw new Error(`At most ${MAX} saved prompts.`); this.items.push(item); }
    await this.write();
    return item;
  }
  async remove(name) {
    await this.load();
    const before = this.items.length;
    this.items = this.items.filter(p => p.name !== name);
    if (this.items.length === before) throw new Error('That prompt is gone.');
    await this.write();
    return {removed: true};
  }
}

module.exports = {PromptLibrary, expand, RESERVED};
