'use strict';
// Workflows: scripted multi-agent runs, saved as declarative JSON and run
// again with new inputs. A workflow is a list of steps (prompt, fanout,
// parallel, judge, shell, if) that run through the AgentHub's sessions.
//
// Saved in <workspace>/.overkill/workflows/<name>.json (project) or in a user
// folder chosen by the host. Templates are plain {{path}} lookups into
// inputs, earlier steps and the fan-out item; nothing is ever evaluated.
// Shell commands are never templated: inputs reach them as WF_INPUT_<NAME>
// environment variables, so a webhook payload cannot inject a command.
//
// Run state lives in memory only (the last 20 finished runs are kept); a run
// in progress when the app quits is lost.
const {EventEmitter} = require('node:events');
const {spawn} = require('node:child_process');
const crypto = require('node:crypto');
const fsp = require('node:fs/promises');
const path = require('node:path');

const MAX_STEPS = 50, MAX_CONCURRENCY = 6, MAX_ITEMS = 200, MAX_PARALLEL = 6, MAX_ACCOUNTS = 10;
const MAX_TEMPLATE = 20000, MAX_TEXT = 20000, VIEW_TEXT = 2000, MAX_INPUT = 20000, MAX_COMMAND = 4000;
const MAX_FILE = 256 * 1024, KEEP_FINISHED = 20, MAX_ACTIVE = 5;
const STEP_TYPES = ['prompt', 'fanout', 'parallel', 'judge', 'shell', 'if'];
const NAME = /^[a-z0-9][a-z0-9-]{0,63}$/;
const STEP_ID = /^[A-Za-z][A-Za-z0-9_-]{0,39}$/;
const INPUT_NAME = /^[A-Za-z_][A-Za-z0-9_]{0,39}$/;
const PLACEHOLDER = /\{\{\s*([^{}]*?)\s*\}\}/g;
const STEP_FIELDS = ['text', 'ok', 'status'];
const JUDGE_SUFFIX = '\n\nStart your answer with PASS or FAIL on its own line, then give your reasons. On FAIL, say exactly what still needs to change.';

const COMMON_KEYS = ['id', 'type', 'title', 'onFail'];
const KEYS = {
  prompt: ['account', 'prompt', 'session', 'worktree', 'mode', 'timeoutSec'],
  fanout: ['accounts', 'prompt', 'items', 'concurrency', 'mode', 'timeoutSec'],
  parallel: ['steps'],
  judge: ['account', 'prompt', 'retry', 'max', 'mode', 'timeoutSec'],
  shell: ['command', 'cwd', 'timeoutSec'],
  if: ['when', 'then', 'else'],
};

function clip(text, max) { text = String(text ?? ''); return text.length > max ? `${text.slice(0, max - 1).trimEnd()}…` : text; }
function clipTail(text, max) { text = String(text ?? ''); return text.length > max ? `…${text.slice(-(max - 1))}` : text; }
function isObject(v) { return !!v && typeof v === 'object' && !Array.isArray(v); }

// ------------------------------------------------------------ templates --
// {{a.b.c}} looks up own properties only; anything missing renders as ''.
function lookup(context, dotted) {
  let value = context;
  for (const key of String(dotted).split('.')) {
    if (value === null || value === undefined || typeof value !== 'object' || !Object.prototype.hasOwnProperty.call(value, key)) return '';
    value = value[key];
  }
  if (value === null || value === undefined) return '';
  if (typeof value === 'object') return JSON.stringify(value);
  return String(value);
}
function render(template, context) { return String(template ?? '').replace(PLACEHOLDER, (_, p) => lookup(context, p)); }
function placeholders(template) { return [...String(template ?? '').matchAll(PLACEHOLDER)].map(m => m[1]); }

// Fan-out items: a JSON array, or one item per line (bullets and code fences dropped).
function parseItems(text) {
  const raw = String(text ?? '').trim();
  if (raw.startsWith('[')) {
    try {
      const list = JSON.parse(raw);
      if (Array.isArray(list)) return list.map(i => (typeof i === 'string' ? i : JSON.stringify(i)).trim()).filter(Boolean);
    } catch {}
  }
  return raw.split(/\r?\n/).map(l => l.trim()).filter(l => l && !l.startsWith('```')).map(l => l.replace(/^(?:[-*•]|\d+[.)])\s+/, '').trim()).filter(Boolean);
}
// A judge's first line is PASS or FAIL (markdown emphasis allowed); the rest are notes.
function parseVerdict(text) {
  const lines = String(text ?? '').trim().split(/\r?\n/);
  const first = (lines[0] || '').replace(/^[\s*_#`>]+/, '');
  const m = /^(PASS|FAIL)\b[\s*_`:.\-–—]*(.*)$/i.exec(first);
  if (!m) return {verdict: '', notes: String(text ?? '').trim()};
  const notes = [m[2], ...lines.slice(1)].join('\n').trim();
  return {verdict: m[1].toUpperCase(), notes};
}

// ----------------------------------------------------------- validation --
function validateWorkflow(input) {
  const errors = [];
  const fail = msg => { if (errors.length < 20) errors.push(msg); };
  if (!isObject(input)) throw Object.assign(new Error('A workflow is a JSON object with name, inputs and steps.'), {errors: ['not an object']});
  for (const key of Object.keys(input)) if (!['name', 'description', 'inputs', 'steps'].includes(key)) fail(`Unknown workflow field "${key}".`);
  const wf = {name: input.name, description: input.description === undefined ? '' : input.description, inputs: [], steps: []};
  if (typeof wf.name !== 'string' || !NAME.test(wf.name)) fail('Name: use 1–64 lowercase letters, digits or hyphens, starting with a letter or digit.');
  if (typeof wf.description !== 'string' || wf.description.length > 2000) fail('Description: text of at most 2,000 characters.');
  const inputNames = new Set();
  if (input.inputs !== undefined && !Array.isArray(input.inputs)) fail('Inputs: a list of {name, label, default}.');
  for (const [i, inp] of (Array.isArray(input.inputs) ? input.inputs : []).entries()) {
    const where = `Input ${i + 1}`;
    if (!isObject(inp)) { fail(`${where}: an object with name, label and default.`); continue; }
    for (const key of Object.keys(inp)) if (!['name', 'label', 'default', 'required', 'multiline'].includes(key)) fail(`${where}: unknown field "${key}".`);
    if (typeof inp.name !== 'string' || !INPUT_NAME.test(inp.name)) { fail(`${where}: name must be letters, digits or _ (up to 40), starting with a letter or _.`); continue; }
    if (inputNames.has(inp.name)) fail(`${where}: "${inp.name}" is listed twice.`);
    inputNames.add(inp.name);
    if (inp.label !== undefined && (typeof inp.label !== 'string' || inp.label.length > 200)) fail(`Input "${inp.name}": label must be text of at most 200 characters.`);
    if (inp.default !== undefined && (typeof inp.default !== 'string' || inp.default.length > MAX_INPUT)) fail(`Input "${inp.name}": default must be text of at most ${MAX_INPUT.toLocaleString()} characters.`);
    for (const flag of ['required', 'multiline']) if (inp[flag] !== undefined && typeof inp[flag] !== 'boolean') fail(`Input "${inp.name}": ${flag} must be true or false.`);
    wf.inputs.push({name: inp.name, label: inp.label || inp.name, default: inp.default || '', ...(inp.required ? {required: true} : {}), ...(inp.multiline ? {multiline: true} : {})});
  }
  if (inputNames.size > 30) fail('At most 30 inputs.');
  if (!Array.isArray(input.steps) || !input.steps.length) { fail('Steps: add at least one step.'); throw Object.assign(new Error(errors.join('\n')), {errors}); }

  // First pass: every id and type, so a bad reference can say "later" or "unknown".
  const all = new Map(); let count = 0;
  const collect = list => {
    for (const step of Array.isArray(list) ? list : []) {
      if (!isObject(step)) continue;
      count++;
      if (typeof step.id === 'string' && STEP_ID.test(step.id)) {
        if (all.has(step.id)) fail(`Step "${step.id}": the id is used more than once.`);
        else all.set(step.id, step.type);
      }
      if (step.type === 'parallel') collect(step.steps);
      if (step.type === 'if') { collect(step.then); collect(step.else); }
    }
  };
  collect(input.steps);
  if (count > MAX_STEPS) fail(`At most ${MAX_STEPS} steps in a workflow (this one has ${count}).`);

  const checkTemplate = (where, template, available, {item = false, inputsOnly = false} = {}) => {
    for (const p of placeholders(template)) {
      const parts = p.split('.');
      if (p === 'item' && item) continue;
      if (parts[0] === 'inputs' && parts.length === 2) { if (!inputNames.has(parts[1])) fail(`${where}: {{${p}}} names an input the workflow does not declare.`); continue; }
      if (parts[0] === 'steps' && parts.length === 3 && !inputsOnly) {
        const [, id, field] = parts;
        if (!all.has(id)) fail(`${where}: {{${p}}} refers to a step that does not exist.`);
        else if (!available.has(id)) fail(`${where}: {{${p}}} refers to step "${id}", which has not run at this point.`);
        else if (!STEP_FIELDS.includes(field)) fail(`${where}: {{${p}}}: a step offers ${STEP_FIELDS.join(', ')}.`);
        continue;
      }
      fail(`${where}: {{${p}}} is not a placeholder this field can use (${inputsOnly ? '{{inputs.x}}' : `{{inputs.x}}, {{steps.<id>.text|ok|status}}${item ? ', {{item}}' : ''}`}).`);
    }
  };
  const checkText = (where, value, label, max = MAX_TEMPLATE) => {
    if (typeof value !== 'string' || !value.trim()) { fail(`${where}: ${label} is required.`); return false; }
    if (value.length > max) { fail(`${where}: ${label} is longer than ${max.toLocaleString()} characters.`); return false; }
    return true;
  };
  const checkAccount = (where, value) => { if (checkText(where, value, 'account', 200)) checkTemplate(`${where} account`, value, new Set(), {inputsOnly: true}); };
  const checkInt = (where, value, label, min, max) => {
    if (value === undefined) return;
    if (!Number.isInteger(value) || value < min || value > max) fail(`${where}: ${label} must be a whole number from ${min} to ${max}.`);
  };
  const checkMode = (where, value) => { if (value !== undefined && (typeof value !== 'string' || !/^[A-Za-z-]{1,40}$/.test(value))) fail(`${where}: mode must be a permission mode name such as acceptEdits.`); };

  // Second pass: each list in order. `available` holds ids that have run before this point.
  const walk = (list, available, {sequential = true, label = 'Steps'} = {}) => {
    if (!Array.isArray(list)) { fail(`${label}: a list of steps.`); return []; }
    const out = [], here = new Set(available), siblings = [];
    for (const [i, step] of list.entries()) {
      const where = typeof step?.id === 'string' && step.id ? `Step "${step.id}"` : `${label}, step ${i + 1}`;
      if (!isObject(step)) { fail(`${where}: each step is an object with id and type.`); continue; }
      if (typeof step.id !== 'string' || !STEP_ID.test(step.id)) fail(`${where}: id must be 1–40 letters, digits, _ or -, starting with a letter.`);
      if (!STEP_TYPES.includes(step.type)) { fail(`${where}: unknown type "${step.type}" (use ${STEP_TYPES.join(', ')}).`); continue; }
      for (const key of Object.keys(step)) if (!COMMON_KEYS.includes(key) && !KEYS[step.type].includes(key)) fail(`${where}: "${key}" is not a field of a ${step.type} step.`);
      if (step.title !== undefined && (typeof step.title !== 'string' || step.title.length > 200)) fail(`${where}: title must be text of at most 200 characters.`);
      if (step.onFail !== undefined && !['stop', 'continue'].includes(step.onFail)) fail(`${where}: onFail must be "stop" or "continue".`);
      const s = {...step};
      switch (step.type) {
        case 'prompt': {
          const continues = step.session !== undefined && step.session !== 'new';
          if (!continues) checkAccount(where, step.account);
          else if (step.account !== undefined) fail(`${where}: a step that continues a session uses that session's account; leave account out.`);
          if (checkText(where, step.prompt, 'prompt')) checkTemplate(`${where} prompt`, step.prompt, here);
          if (continues) {
            if (typeof step.session !== 'string' || !all.has(step.session)) fail(`${where}: session must be "new" or the id of an earlier prompt step.`);
            else if (!here.has(step.session)) fail(`${where}: session "${step.session}" has not run at this point.`);
            else if (all.get(step.session) !== 'prompt') fail(`${where}: session "${step.session}" is not a prompt step, so it has no session to continue.`);
            if (step.worktree === true) fail(`${where}: worktree only applies to a new session.`);
          }
          if (step.worktree !== undefined && typeof step.worktree !== 'boolean') fail(`${where}: worktree must be true or false.`);
          checkMode(where, step.mode);
          checkInt(where, step.timeoutSec, 'timeoutSec', 10, 4 * 3600);
          break;
        }
        case 'fanout': {
          if (!Array.isArray(step.accounts) || !step.accounts.length || step.accounts.length > MAX_ACCOUNTS) fail(`${where}: accounts must list 1–${MAX_ACCOUNTS} accounts.`);
          else step.accounts.forEach(a => checkAccount(where, a));
          if (checkText(where, step.prompt, 'prompt')) {
            if (!placeholders(step.prompt).includes('item')) fail(`${where}: put {{item}} in the prompt where each item goes.`);
            checkTemplate(`${where} prompt`, step.prompt, here, {item: true});
          }
          if (checkText(where, step.items, 'items')) checkTemplate(`${where} items`, step.items, here);
          checkInt(where, step.concurrency, 'concurrency', 1, MAX_CONCURRENCY);
          checkMode(where, step.mode);
          checkInt(where, step.timeoutSec, 'timeoutSec', 10, 4 * 3600);
          break;
        }
        case 'parallel': {
          if (!Array.isArray(step.steps) || !step.steps.length || step.steps.length > MAX_PARALLEL) fail(`${where}: steps must list 1–${MAX_PARALLEL} steps to run at once.`);
          s.steps = walk(step.steps, here, {sequential: false, label: `${where} steps`});
          // Two children may not talk to the same session at once.
          const continued = new Map();
          const refs = st => !isObject(st) ? [] : [...(st.type === 'prompt' && st.session && st.session !== 'new' ? [st.session] : []), ...(st.type === 'parallel' ? (st.steps || []).flatMap(refs) : []), ...(st.type === 'if' ? [...(st.then || []), ...(st.else || [])].flatMap(refs) : [])];
          for (const child of Array.isArray(step.steps) ? step.steps : []) for (const ref of new Set(refs(child))) {
            if (continued.has(ref) && continued.get(ref) !== child.id) fail(`${where}: "${continued.get(ref)}" and "${child.id}" both continue session "${ref}" at the same time.`);
            continued.set(ref, child.id);
          }
          break;
        }
        case 'judge': {
          checkAccount(where, step.account);
          if (checkText(where, step.prompt, 'prompt')) checkTemplate(`${where} prompt`, step.prompt, here);
          if (step.retry !== undefined) {
            if (!sequential) fail(`${where}: a judge that retries cannot sit directly inside a parallel step.`);
            else if (typeof step.retry !== 'string' || !all.has(step.retry)) fail(`${where}: retry must be the id of an earlier step in the same list.`);
            else if (!siblings.includes(step.retry)) fail(`${where}: retry "${step.retry}" must be an earlier step in the same list as the judge.`);
          }
          checkInt(where, step.max, 'max', 1, 10);
          if (step.max !== undefined && step.retry === undefined) fail(`${where}: max needs retry.`);
          checkMode(where, step.mode);
          checkInt(where, step.timeoutSec, 'timeoutSec', 10, 4 * 3600);
          break;
        }
        case 'shell': {
          if (checkText(where, step.command, 'command', MAX_COMMAND) && placeholders(step.command).length) fail(`${where}: commands are not templated; read inputs from the WF_INPUT_<NAME> environment variables instead.`);
          if (step.cwd !== undefined && (typeof step.cwd !== 'string' || step.cwd.length > 500 || path.isAbsolute(step.cwd) || /^[A-Za-z]:/.test(step.cwd) || step.cwd.split(/[\\/]/).includes('..'))) fail(`${where}: cwd must be a folder inside the workspace, written relative to it.`);
          checkInt(where, step.timeoutSec, 'timeoutSec', 1, 3600);
          break;
        }
        case 'if': {
          const when = step.when;
          if (typeof when === 'string') {
            const m = /^([A-Za-z][A-Za-z0-9_-]{0,39})\.ok$/.exec(when);
            if (!m) fail(`${where}: when must be "<step id>.ok" or {step, matches}.`);
            else if (!all.has(m[1])) fail(`${where}: when refers to a step that does not exist.`);
            else if (!here.has(m[1])) fail(`${where}: when refers to step "${m[1]}", which has not run at this point.`);
          } else if (isObject(when)) {
            for (const key of Object.keys(when)) if (!['step', 'matches', 'flags'].includes(key)) fail(`${where}: "${key}" is not a field of when.`);
            if (typeof when.step !== 'string' || !all.has(when.step)) fail(`${where}: when.step must name an existing step.`);
            else if (!here.has(when.step)) fail(`${where}: when.step "${when.step}" has not run at this point.`);
            if (typeof when.matches !== 'string' || !when.matches || when.matches.length > 500) fail(`${where}: when.matches must be a regular expression of at most 500 characters.`);
            else if (when.flags !== undefined && (typeof when.flags !== 'string' || !/^[imsu]{0,4}$/.test(when.flags))) fail(`${where}: when.flags may use i, m, s and u.`);
            else { try { new RegExp(when.matches, when.flags || ''); } catch (error) { fail(`${where}: when.matches is not a valid regular expression (${error.message}).`); } }
          } else fail(`${where}: when must be "<step id>.ok" or {step, matches}.`);
          if (step.then !== undefined && !Array.isArray(step.then)) fail(`${where}: then must be a list of steps.`);
          if (step.else !== undefined && !Array.isArray(step.else)) fail(`${where}: else must be a list of steps.`);
          if (!(step.then || []).length && !(step.else || []).length) fail(`${where}: give then or else at least one step.`);
          s.then = (step.then || []).length ? walk(step.then, here, {label: `${where} then`}) : [];
          s.else = (step.else || []).length ? walk(step.else, here, {label: `${where} else`}) : [];
          break;
        }
      }
      out.push(s);
      siblings.push(step.id);
      // Later steps may read this one (and everything nested in it); parallel children never read each other.
      const add = st => { if (!isObject(st)) return; if (typeof st.id === 'string') here.add(st.id); if (st.type === 'parallel') (st.steps || []).forEach(add); if (st.type === 'if') [...(st.then || []), ...(st.else || [])].forEach(add); };
      if (sequential) add(step);
    }
    return out;
  };
  wf.steps = walk(input.steps, new Set());
  if (errors.length) throw Object.assign(new Error(errors.join('\n')), {errors});
  return wf;
}
function hasShell(steps) { return steps.some(s => s.type === 'shell' || (s.type === 'parallel' && hasShell(s.steps)) || (s.type === 'if' && (hasShell(s.then) || hasShell(s.else)))); }
function flatten(steps, parent = '', out = []) {
  for (const s of steps) {
    out.push({step: s, parent});
    if (s.type === 'parallel') flatten(s.steps, s.id, out);
    if (s.type === 'if') { flatten(s.then, s.id, out); flatten(s.else, s.id, out); }
  }
  return out;
}

// ------------------------------------------------------------- built-ins --
const BUILTINS = [
  {
    name: 'implement-test-fix',
    description: 'Implement a task, run the tests, and fix until a judge says they are green (up to 3 rounds). Runs a shell command: copy this workflow and change "npm test" to your project\'s test command.',
    inputs: [{name: 'task', label: 'Task', default: '', required: true, multiline: true}, {name: 'account', label: 'Builder account', default: '', required: true}, {name: 'judge', label: 'Judge account', default: '', required: true}],
    steps: [
      {id: 'implement', type: 'prompt', account: '{{inputs.account}}', prompt: 'Implement this task in the workspace:\n\n{{inputs.task}}\n\nRun the tests when you are done.'},
      {id: 'test', type: 'shell', command: 'npm test', timeoutSec: 900},
      {id: 'check', type: 'judge', account: '{{inputs.judge}}', retry: 'implement', max: 3, prompt: 'A builder worked on this task:\n\n{{inputs.task}}\n\nThe test command then exited {{steps.test.ok}} (true means exit code 0). The end of its output:\n\n{{steps.test.text}}\n\nThe builder said:\n\n{{steps.implement.text}}\n\nPASS only if the tests pass and the task is done.'},
    ],
  },
  {
    name: 'review-changed-files',
    description: 'List the files changed since the last commit (git diff, a shell command), review each in its own session, then summarise the findings.',
    inputs: [{name: 'reviewer', label: 'Reviewer account', default: '', required: true}, {name: 'focus', label: 'What to look for', default: 'bugs, security problems and missing tests', multiline: true}],
    steps: [
      {id: 'changed', type: 'shell', command: 'git diff --name-only HEAD', onFail: 'stop', timeoutSec: 60},
      {id: 'review', type: 'fanout', accounts: ['{{inputs.reviewer}}'], concurrency: 3, items: '{{steps.changed.text}}', prompt: 'Review the uncommitted changes to {{item}} (see `git diff HEAD -- {{item}}`). Look for {{inputs.focus}}. Do not edit files. List findings with line numbers, or say "No findings".'},
      {id: 'summary', type: 'prompt', account: '{{inputs.reviewer}}', prompt: 'Merge these per-file reviews into one short list, most serious first. Drop files with no findings.\n\n{{steps.review.text}}'},
    ],
  },
  {
    name: 'propose-and-pick',
    description: 'Two accounts propose a plan for the same task at once, a judge picks the better one, and the winner implements it in its own session.',
    inputs: [{name: 'task', label: 'Task', default: '', required: true, multiline: true}, {name: 'first', label: 'First account', default: '', required: true}, {name: 'second', label: 'Second account', default: '', required: true}, {name: 'judge', label: 'Judge account', default: '', required: true}],
    steps: [
      {id: 'propose', type: 'parallel', steps: [
        {id: 'a', type: 'prompt', account: '{{inputs.first}}', prompt: 'Propose a plan for this task. Do not change any files yet.\n\n{{inputs.task}}'},
        {id: 'b', type: 'prompt', account: '{{inputs.second}}', prompt: 'Propose a plan for this task. Do not change any files yet.\n\n{{inputs.task}}'},
      ]},
      {id: 'pick', type: 'prompt', account: '{{inputs.judge}}', prompt: 'Two plans for this task:\n\n{{inputs.task}}\n\nPlan A:\n\n{{steps.a.text}}\n\nPlan B:\n\n{{steps.b.text}}\n\nWhich is better? Answer with A or B on the first line, then one paragraph on why.'},
      {id: 'winner', type: 'if', when: {step: 'pick', matches: '^[\\s*_#`]*A\\b'}, then: [
        {id: 'build-a', type: 'prompt', session: 'a', prompt: 'Your plan was picked. Implement it now.\n\nThe judge said:\n\n{{steps.pick.text}}'},
      ], else: [
        {id: 'build-b', type: 'prompt', session: 'b', prompt: 'Your plan was picked. Implement it now.\n\nThe judge said:\n\n{{steps.pick.text}}'},
      ]},
    ],
  },
].map(w => validateWorkflow(w));

// ---------------------------------------------------------------- store --
class WorkflowStore {
  constructor({userDir = ''} = {}) { this.userDir = userDir; }
  dir(scope, workspace) {
    if (scope === 'user') { if (!this.userDir) throw new Error('There is no user workflow folder.'); return this.userDir; }
    if (scope !== 'project') throw new Error('Save to the project or to your user folder.');
    if (typeof workspace !== 'string' || !path.isAbsolute(workspace)) throw new Error('Choose a workspace folder first.');
    return path.join(workspace, '.overkill', 'workflows');
  }
  async readDir(scope, workspace) {
    let dir;
    try { dir = this.dir(scope, workspace); } catch { return []; }
    const names = await fsp.readdir(dir).catch(() => []);
    const out = [];
    for (const file of names.filter(n => n.endsWith('.json')).sort()) {
      const name = file.slice(0, -5);
      if (!NAME.test(name)) continue;
      try {
        const stat = await fsp.stat(path.join(dir, file));
        if (stat.size > MAX_FILE) throw new Error('The file is larger than 256 KB.');
        const wf = validateWorkflow(JSON.parse(await fsp.readFile(path.join(dir, file), 'utf8')));
        if (wf.name !== name) throw new Error(`The file is named ${name} but the workflow says "${wf.name}".`);
        out.push({scope, workflow: wf});
      } catch (error) { out.push({scope, name, error: clip(error.message, 2000)}); }
    }
    return out;
  }
  summary(entry) {
    if (entry.error) return {name: entry.name, scope: entry.scope, error: entry.error};
    const wf = entry.workflow;
    return {name: wf.name, description: wf.description, scope: entry.scope, inputs: wf.inputs, steps: flatten(wf.steps).length, shell: hasShell(wf.steps)};
  }
  // Project workflows override user ones, which override the built-ins.
  async entries(workspace) {
    const byName = new Map();
    for (const wf of BUILTINS) byName.set(wf.name, {scope: 'builtin', workflow: wf});
    for (const scope of ['user', 'project']) for (const e of await this.readDir(scope, workspace)) byName.set(e.workflow?.name || e.name, e);
    return byName;
  }
  async list(input = {}) { return [...(await this.entries(input.workspace)).values()].map(e => this.summary(e)); }
  async get(input = {}) {
    const name = String(input.name || '');
    const entry = (await this.entries(input.workspace)).get(name);
    if (!entry) throw new Error(`There is no workflow called ${name}.`);
    if (entry.error) throw new Error(`${name} cannot be used: ${entry.error}`);
    return {scope: entry.scope, workflow: JSON.parse(JSON.stringify(entry.workflow))};
  }
  async save(input = {}) {
    const wf = validateWorkflow(input.workflow);
    const dir = this.dir(input.scope || 'project', input.workspace);
    await fsp.mkdir(dir, {recursive: true});
    const file = path.join(dir, `${wf.name}.json`), temp = `${file}.${process.pid}.${crypto.randomBytes(4).toString('hex')}.tmp`;
    await fsp.writeFile(temp, JSON.stringify(wf, null, 2) + '\n');
    await fsp.rename(temp, file);
    return {scope: input.scope || 'project', workflow: wf, file};
  }
  async remove(input = {}) {
    const name = String(input.name || '');
    if (!NAME.test(name)) throw new Error('That is not a workflow name.');
    const file = path.join(this.dir(input.scope || 'project', input.workspace), `${name}.json`);
    try { await fsp.unlink(file); } catch (error) { if (error.code === 'ENOENT') throw new Error(`There is no saved workflow called ${name} there.`); throw error; }
    return {removed: name};
  }
}

// --------------------------------------------------------------- runner --
class Stopped extends Error { constructor() { super('Stopped.'); this.stopped = true; } }

function killTree(child) {
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  if (process.platform === 'win32' && child.pid) spawn('taskkill', ['/pid', String(child.pid), '/T', '/F'], {windowsHide: true, stdio: 'ignore'}).on('error', () => { try { child.kill(); } catch {} });
  else { try { process.kill(-child.pid, 'SIGTERM'); } catch { try { child.kill('SIGTERM'); } catch {} } }
}

class WorkflowRunner extends EventEmitter {
  constructor({hub, now = () => Date.now(), defaultTimeoutSec = 3600} = {}) {
    super();
    if (!hub) throw new Error('WorkflowRunner needs the agent hub.');
    this.hub = hub; this.now = now; this.defaultTimeoutSec = defaultTimeoutSec;
    this.runs = new Map();
    this.onHubEvent = e => this.hubEvent(e);
    hub.on('event', this.onHubEvent);
  }
  dispose() { this.hub.off('event', this.onHubEvent); }

  // A session's turn finished (or the session ended): wake whoever waits on it.
  hubEvent(e) {
    if (e?.type !== 'session_event') return;
    const ev = e.event || {};
    const done = ev.kind === 'turn_end' ? {ok: !!ev.ok, text: String(ev.text || ''), error: String(ev.error || '')}
      : ev.kind === 'status' && ev.status === 'closed' ? {ok: false, text: '', error: 'The session ended before answering.'} : null;
    if (!done) return;
    for (const run of this.runs.values()) for (const w of run.waiters) if (w.session === ev.session) { run.waiters.delete(w); clearTimeout(w.timer); w.resolve(done); }
  }

  view(run) {
    return {
      id: run.id, name: run.name, status: run.status, error: run.error, startedAt: run.startedAt, endedAt: run.endedAt, workspace: run.workspace, inputs: {...run.inputs},
      steps: run.order.map(({step, parent}) => {
        const st = run.state[step.id];
        const v = {id: step.id, type: step.type, title: step.title || '', parent, status: st.status, startedAt: st.startedAt, endedAt: st.endedAt, text: clip(st.text, VIEW_TEXT), ok: st.ok, session: st.session, historyId: st.historyId, attempts: st.attempts};
        if (st.verdict !== undefined) v.verdict = st.verdict;
        if (st.items) v.items = st.items.map(i => ({item: clip(i.item, 300), account: i.account, status: i.status, ok: i.ok, text: clip(i.text, VIEW_TEXT), session: i.session}));
        return v;
      }),
    };
  }
  emitRun(run) { this.emit('run', this.view(run)); }
  list() { return [...this.runs.values()].map(r => this.view(r)); }
  get(id) { const run = this.runs.get(id); if (!run) throw new Error('That run is gone.'); return this.view(run); }
  async wait(id) { const run = this.runs.get(id); if (!run) throw new Error('That run is gone.'); await run.done; return this.view(run); }

  // Starts a run and returns its first view; 'run' events follow every change.
  run(workflow, options = {}) {
    const wf = validateWorkflow(workflow);
    if ([...this.runs.values()].filter(r => r.status === 'running').length >= MAX_ACTIVE) throw new Error(`At most ${MAX_ACTIVE} workflows can run at once.`);
    const workspace = options.workspace;
    if (typeof workspace !== 'string' || !path.isAbsolute(workspace)) throw new Error('Choose a workspace folder first.');
    if (hasShell(wf.steps) && options.allowShell !== true) {
      const names = flatten(wf.steps).filter(f => f.step.type === 'shell').map(f => f.step.id);
      throw new Error(`This workflow runs shell commands (${names.join(', ')}). Allow shell commands to run it.`);
    }
    const given = isObject(options.inputs) ? options.inputs : {};
    for (const key of Object.keys(given)) if (!wf.inputs.some(i => i.name === key)) throw new Error(`${wf.name} has no input called "${key}".`);
    const inputs = {};
    for (const inp of wf.inputs) {
      const value = given[inp.name] === undefined || given[inp.name] === null ? inp.default : given[inp.name];
      if (typeof value !== 'string' && typeof value !== 'number' && typeof value !== 'boolean') throw new Error(`Input "${inp.name}" must be text.`);
      const text = String(value);
      if (text.length > MAX_INPUT) throw new Error(`Input "${inp.name}" is longer than ${MAX_INPUT.toLocaleString()} characters.`);
      if (inp.required && !text.trim()) throw new Error(`Fill in "${inp.label}".`);
      inputs[inp.name] = text;
    }
    const order = flatten(wf.steps);
    const run = {id: `wf-${crypto.randomBytes(5).toString('hex')}`, name: wf.name, wf, inputs, workspace, allowShell: options.allowShell === true, status: 'running', error: '', startedAt: this.now(), endedAt: 0,
      order, state: {}, sessions: new Set(), procs: new Set(), waiters: new Set(), stopped: false};
    for (const {step} of order) run.state[step.id] = {status: 'waiting', startedAt: 0, endedAt: 0, text: '', ok: null, session: '', historyId: '', attempts: 0, ...(step.type === 'judge' ? {verdict: ''} : {}), ...(step.type === 'fanout' ? {items: []} : {})};
    this.runs.set(run.id, run);
    this.prune();
    run.done = this.execute(run);
    this.emitRun(run);
    return this.view(run);
  }
  prune() {
    const finished = [...this.runs.values()].filter(r => r.status !== 'running').sort((a, b) => a.endedAt - b.endedAt);
    while (finished.length > KEEP_FINISHED) this.runs.delete(finished.shift().id);
  }
  async execute(run) {
    await Promise.resolve();
    try {
      const ok = await this.runList(run, run.wf.steps);
      if (run.stopped) run.status = 'stopped';
      else if (ok) run.status = 'done';
      else { run.status = 'failed'; const bad = run.order.find(f => run.state[f.step.id].ok === false && f.step.type !== 'if' && f.step.type !== 'parallel' && run.state[f.step.id].status === 'failed'); run.error = bad ? `Step "${bad.step.id}" failed.` : 'A step failed.'; }
    } catch (error) {
      run.status = run.stopped || error.stopped ? 'stopped' : 'failed';
      if (run.status === 'failed') run.error = clip(error.message, 1000);
    }
    for (const {step} of run.order) {
      const st = run.state[step.id];
      if (st.status === 'waiting') st.status = 'skipped';
      if (st.status === 'running') { st.status = 'stopped'; st.endedAt = this.now(); }
    }
    await this.closeSessions(run);
    run.endedAt = this.now();
    this.emitRun(run);
    this.prune();
  }
  async closeSessions(run) {
    const ids = [...run.sessions]; run.sessions.clear();
    await Promise.all(ids.map(id => this.closeSession(id)));
  }
  async closeSession(id) { if (this.hub.sessions?.has(id)) await this.hub.closeSession(id).catch(() => {}); }

  // Stops a run: wakes its waiters, interrupts and closes its sessions, kills its commands.
  async stop(runId) {
    const run = this.runs.get(runId);
    if (!run) throw new Error('That run is gone.');
    if (run.status !== 'running') return this.view(run);
    run.stopped = true;
    for (const w of run.waiters) { clearTimeout(w.timer); w.reject(new Stopped()); }
    run.waiters.clear();
    for (const child of run.procs) killTree(child);
    for (const id of run.sessions) { try { this.hub.interrupt(id); } catch {} }
    await this.closeSessions(run);
    await run.done;
    return this.view(run);
  }

  context(run, extra = {}) {
    const steps = {};
    for (const {step} of run.order) { const st = run.state[step.id]; steps[step.id] = {text: st.text, ok: st.ok === true, status: st.status}; }
    return {inputs: run.inputs, steps, ...extra};
  }
  check(run) { if (run.stopped) throw new Stopped(); }

  // Runs a list in order. Returns false when a failed step (onFail "stop") ends it.
  async runList(run, list) {
    for (let i = 0; i < list.length; i++) {
      this.check(run);
      const step = list[i];
      const ok = step.type === 'judge' ? await this.runJudge(run, step, list, i) : await this.runStep(run, step);
      if (!ok && (step.onFail || (step.type === 'shell' ? 'continue' : 'stop')) === 'stop') return false;
    }
    return true;
  }
  async runStep(run, step, extra = {}) {
    this.check(run);
    const st = run.state[step.id];
    Object.assign(st, {status: 'running', startedAt: this.now(), endedAt: 0, ok: null, attempts: st.attempts + 1});
    st.text = '';
    this.emitRun(run);
    try {
      await this[`exec_${step.type}`](run, step, st, extra);
    } catch (error) {
      st.endedAt = this.now();
      if (error.stopped || run.stopped) { st.status = 'stopped'; this.emitRun(run); throw new Stopped(); }
      st.status = 'failed'; st.ok = false;
      if (error.step) { st.text = `Step "${error.step}" failed.`; this.emitRun(run); throw error; }
      st.text = clip(error.message, MAX_TEXT);
      this.emitRun(run);
      throw Object.assign(new Error(`Step "${step.id}": ${error.message}`), {step: step.id});
    }
    st.endedAt = this.now();
    st.status = st.ok ? 'done' : 'failed';
    this.emitRun(run);
    return st.ok;
  }
  skip(run, steps) {
    for (const s of flatten(steps)) Object.assign(run.state[s.step.id], {status: 'skipped', ok: false, text: ''});
  }

  // Sends one prompt to a session and waits for the turn to end.
  async turn(run, sessionId, text, timeoutSec) {
    this.check(run);
    const result = new Promise((resolve, reject) => {
      const w = {session: sessionId, resolve, reject, timer: null};
      w.timer = setTimeout(() => {
        run.waiters.delete(w);
        try { this.hub.interrupt(sessionId); } catch {}
        resolve({ok: false, text: '', error: `No answer within ${timeoutSec} seconds.`});
      }, timeoutSec * 1000);
      w.timer.unref?.();
      run.waiters.add(w);
    });
    try { await this.hub.send({session: sessionId, text}); }
    catch (error) { for (const w of run.waiters) if (w.session === sessionId) { clearTimeout(w.timer); run.waiters.delete(w); } throw error; }
    return result;
  }
  async newSession(run, step, account) {
    const info = await this.hub.startSession({name: account, workspace: run.workspace, worktree: step.worktree === true});
    run.sessions.add(info.id);
    const s = this.hub.sessions?.get(info.id);
    if (s) s.workflow = {run: run.id, step: step.id};
    if (run.stopped) { run.sessions.delete(info.id); await this.closeSession(info.id); throw new Stopped(); }
    if (step.mode) this.hub.configure({session: info.id, mode: step.mode});
    return info.id;
  }
  live(id) { const s = id && this.hub.sessions?.get(id); return !!s && s.status !== 'closed'; }
  historyOf(id) { try { return this.hub.session(id).info().historyId || ''; } catch { return ''; } }
  account(run, template) {
    const name = render(template, this.context(run)).trim();
    if (!name) throw new Error('No account was given (fill in the account input).');
    return name;
  }
  timeout(step) { return step.timeoutSec || this.defaultTimeoutSec; }

  async exec_prompt(run, step, st, {notes = ''} = {}) {
    let prompt = render(step.prompt, this.context(run));
    let id = '';
    if (step.session && step.session !== 'new') {
      id = run.state[step.session].session;
      if (!this.live(id)) throw new Error(`The session from step "${step.session}" has ended, so it cannot be continued.`);
    } else if (st.session && this.live(st.session)) id = st.session; // a retry continues where it left off
    else id = await this.newSession(run, step, this.account(run, step.account));
    st.session = id; this.emitRun(run);
    if (notes) prompt = `A check of your last attempt says it is not done yet:\n\n${notes}\n\nFix that. The task was:\n\n${prompt}`;
    const turn = await this.turn(run, id, prompt, this.timeout(step));
    st.historyId = this.historyOf(id);
    st.ok = turn.ok; st.text = clip(turn.ok ? turn.text : turn.error || 'The turn did not finish.', MAX_TEXT);
  }

  async exec_judge(run, step, st) {
    const id = await this.newSession(run, step, this.account(run, step.account));
    st.session = id; this.emitRun(run);
    try {
      const turn = await this.turn(run, id, render(step.prompt, this.context(run)) + JUDGE_SUFFIX, this.timeout(step));
      st.historyId = this.historyOf(id);
      if (!turn.ok) throw new Error(`The judge did not answer: ${turn.error || 'the turn did not finish'}`);
      const {verdict, notes} = parseVerdict(turn.text);
      st.verdict = verdict; st.ok = verdict === 'PASS';
      st.text = clip(verdict ? notes || verdict : `The judge did not start with PASS or FAIL, so this counts as FAIL.\n\n${notes}`, MAX_TEXT);
    } finally { run.sessions.delete(id); await this.closeSession(id); }
  }
  // Judge with retry: on FAIL, run the steps from the retry target up to the judge again
  // (the target gets the judge's notes), then judge again, up to `max` retries.
  async runJudge(run, step, list, index) {
    const from = step.retry ? list.findIndex(s => s.id === step.retry) : -1, max = step.max || 3;
    for (let retries = 0; ; retries++) {
      const ok = await this.runStep(run, step);
      if (ok || from < 0) return ok;
      if (retries >= max) { const st = run.state[step.id]; st.text = clip(`Still failing after ${max} ${max === 1 ? 'retry' : 'retries'}.\n\n${st.text}`, MAX_TEXT); this.emitRun(run); return false; }
      const notes = run.state[step.id].text;
      for (let j = from; j < index; j++) {
        this.check(run);
        const target = list[j];
        const good = target.type === 'judge' ? await this.runJudge(run, target, list, j) : await this.runStep(run, target, j === from ? {notes} : {});
        if (!good && (target.onFail || (target.type === 'shell' ? 'continue' : 'stop')) === 'stop') {
          const st = run.state[step.id]; st.status = 'failed'; st.ok = false; st.text = `Step "${target.id}" failed while retrying.`; this.emitRun(run);
          return false;
        }
      }
    }
  }

  async exec_fanout(run, step, st, {notes = ''} = {}) {
    const ctx = this.context(run);
    const items = parseItems(render(step.items, ctx));
    if (items.length > MAX_ITEMS) throw new Error(`The items came to ${items.length}; a fan-out takes at most ${MAX_ITEMS}.`);
    if (items.some(i => i.length > 4000)) throw new Error('Each item must be under 4,000 characters.');
    st.items = items.map(item => ({item, account: '', status: 'waiting', ok: null, text: '', session: ''}));
    if (!items.length) { st.ok = false; st.text = 'There were no items to fan out over.'; return; }
    const accounts = step.accounts.map(a => this.account(run, a));
    let next = 0, robin = 0;
    const worker = async () => {
      while (next < st.items.length) {
        this.check(run);
        const item = st.items[next++];
        item.account = accounts[robin++ % accounts.length]; item.status = 'running'; this.emitRun(run);
        let id = '';
        try {
          id = await this.newSession(run, step, item.account);
          item.session = id; this.emitRun(run);
          let prompt = render(step.prompt, {...ctx, item: item.item});
          if (notes) prompt += `\n\nA check of an earlier attempt said:\n\n${notes}`;
          const turn = await this.turn(run, id, prompt, this.timeout(step));
          item.ok = turn.ok; item.status = turn.ok ? 'done' : 'failed'; item.text = clip(turn.ok ? turn.text : turn.error || 'The turn did not finish.', 8000);
        } catch (error) {
          if (error.stopped || run.stopped) { item.status = 'stopped'; throw new Stopped(); }
          item.ok = false; item.status = 'failed'; item.text = clip(error.message, 2000);
        } finally {
          if (id) { run.sessions.delete(id); await this.closeSession(id); }
          this.emitRun(run);
        }
      }
    };
    const results = await Promise.allSettled(Array.from({length: Math.min(step.concurrency || 3, items.length)}, worker));
    if (run.stopped || results.some(r => r.status === 'rejected')) { for (const i of st.items) if (i.status === 'waiting') i.status = 'skipped'; throw new Stopped(); }
    st.ok = st.items.every(i => i.ok);
    st.text = clip(st.items.map(i => `## ${i.item}\n\n${i.ok ? i.text : `(failed) ${i.text}`}`).join('\n\n'), MAX_TEXT);
  }

  async exec_parallel(run, step, st) {
    const results = await Promise.allSettled(step.steps.map(child => this.runList(run, [child])));
    const stopped = results.find(r => r.status === 'rejected' && r.reason?.stopped);
    if (stopped || run.stopped) throw new Stopped();
    const error = results.find(r => r.status === 'rejected');
    if (error) throw error.reason;
    st.ok = results.every(r => r.value === true);
    const done = step.steps.filter((c, i) => results[i].value === true).length;
    st.text = `${done} of ${step.steps.length} finished`;
  }

  async exec_if(run, step, st) {
    const when = step.when;
    let yes;
    if (typeof when === 'string') yes = run.state[when.slice(0, -3)].ok === true;
    else yes = new RegExp(when.matches, when.flags || '').test(run.state[when.step].text || '');
    const branch = yes ? step.then : step.else;
    this.skip(run, yes ? step.else : step.then);
    st.text = yes ? 'then' : 'else';
    this.emitRun(run);
    st.ok = await this.runList(run, branch);
  }

  async exec_shell(run, step, st) {
    if (!run.allowShell) throw new Error('Shell commands are not allowed in this run.');
    const cwd = step.cwd ? path.resolve(run.workspace, step.cwd) : run.workspace;
    const rel = path.relative(run.workspace, cwd);
    if (rel.startsWith('..') || path.isAbsolute(rel)) throw new Error('The command folder must be inside the workspace.');
    if (!(await fsp.stat(cwd).catch(() => null))?.isDirectory()) throw new Error(`The folder ${step.cwd || '.'} does not exist.`);
    const env = {...process.env};
    for (const [k, v] of Object.entries(run.inputs)) env[`WF_INPUT_${k.toUpperCase()}`] = v;
    const timeoutSec = step.timeoutSec || 600;
    const result = await new Promise((resolve, reject) => {
      let output = '', timedOut = false;
      const child = spawn(step.command, {shell: true, cwd, env, windowsHide: true, detached: process.platform !== 'win32', stdio: ['ignore', 'pipe', 'pipe']});
      run.procs.add(child);
      const add = d => { output = clipTail(output + d, 64 * 1024); };
      child.stdout.on('data', add); child.stderr.on('data', add);
      const timer = setTimeout(() => { timedOut = true; killTree(child); }, timeoutSec * 1000);
      timer.unref?.();
      child.on('error', error => { clearTimeout(timer); run.procs.delete(child); reject(error); });
      child.on('close', code => { clearTimeout(timer); run.procs.delete(child); resolve({code, output, timedOut}); });
    });
    this.check(run);
    st.ok = result.code === 0 && !result.timedOut;
    st.text = clipTail(`${result.output.trim()}${result.timedOut ? `\n[stopped after ${timeoutSec} seconds]` : result.code ? `\n[exit code ${result.code}]` : ''}`.trim(), MAX_TEXT);
  }
}

module.exports = {WorkflowRunner, WorkflowStore, validateWorkflow, render, placeholders, parseItems, parseVerdict, BUILTINS, LIMITS: {MAX_STEPS, MAX_CONCURRENCY, MAX_ITEMS, MAX_PARALLEL}};
