'use strict';
// PR agent: watches GitHub pull requests through the GitHub CLI (`gh`, already
// signed in by the user) and emits 'trigger' events with a ready-to-send prompt
// for a coding agent. Two kinds of watch:
//   pr   - one PR: failing checks, new review feedback, conflicts, closed/merged.
//   repo - a repo folder: new open PRs to review.
// Watches poll while the app is open. gh errors are recorded on the watch, never
// thrown out of a tick, and back off after repeated failures.
const {EventEmitter} = require('node:events');
const {execFile} = require('node:child_process');
const crypto = require('node:crypto');
const fsp = require('node:fs/promises');
const path = require('node:path');

const MAX_WATCHES = 20;
const MAX_PROMPT = 12000;       // bytes; prompts stay under 12 KB
const LOG_TAIL = 6144;          // bytes of failed-step log per event
const MAX_LOG_JOBS = 3;         // failed jobs whose logs we fetch per event
const MAX_BODY = 2000;          // chars of one comment/review body in a prompt
const MAX_SEEN = 1000;          // remembered comment/review ids per watch
const ERROR_BACKOFF_AFTER = 3, ERROR_BACKOFF_FACTOR = 5;
const SELF_RETRY_MS = 30 * 60000;
const ACCOUNT = /^[a-z0-9][a-z0-9-]{0,39}$/;

const PR_FIELDS = 'number,title,url,state,headRefName,headRefOid,baseRefName,mergeStateStatus,statusCheckRollup,reviews,comments';
const LIST_FIELDS = 'number,title,url,headRefName,author,isDraft,createdAt';

// Default runner: gh with prompts and colour off. Never rejects.
function ghExec(args, {cwd, timeoutMs = 120000} = {}) {
  return new Promise(resolve => {
    execFile('gh', args, {
      cwd, timeout: timeoutMs, maxBuffer: 64 * 1024 * 1024, windowsHide: true,
      env: {...process.env, GH_PROMPT_DISABLED: '1', NO_COLOR: '1', CLICOLOR: '0', GH_NO_UPDATE_NOTIFIER: '1'},
    }, (error, stdout, stderr) => {
      const code = error ? (typeof error.code === 'number' ? error.code : 1) : 0;
      resolve({stdout: String(stdout || ''), stderr: String(stderr || (error && typeof error.code !== 'number' ? error.message : '')), code});
    });
  });
}

// --- check classification -------------------------------------------------
// statusCheckRollup mixes CheckRun {name, status, conclusion, detailsUrl,
// workflowName, startedAt, completedAt} and StatusContext {context, state,
// targetUrl, startedAt}. Mirrors `gh pr checks` buckets; CANCELLED is left out
// of "failing" because it is usually a run superseded by a newer push.
const FAIL = new Set(['FAILURE', 'ERROR', 'TIMED_OUT', 'ACTION_REQUIRED', 'STARTUP_FAILURE']);
const DONE = new Set(['SUCCESS', 'NEUTRAL', 'SKIPPED', 'CANCELLED', 'STALE', ...FAIL]);
function checkInfo(c) {
  const isRun = c.__typename === 'CheckRun' || 'conclusion' in c || 'status' in c && !('state' in c);
  const name = String(c.name || c.context || 'check');
  const state = String(isRun ? (String(c.status || '').toUpperCase() === 'COMPLETED' ? c.conclusion || '' : c.status || 'PENDING') : c.state || 'PENDING').toUpperCase();
  const link = String(c.detailsUrl || c.targetUrl || c.link || '');
  return {name, workflow: String(c.workflowName || ''), state, link, failed: FAIL.has(state), pending: !DONE.has(state), at: String(c.completedAt || c.startedAt || '')};
}
function summarizeChecks(rollup) {
  // Re-runs leave several entries with one name; keep the newest.
  const byName = new Map();
  for (const raw of Array.isArray(rollup) ? rollup : []) {
    if (!raw || typeof raw !== 'object') continue;
    const c = checkInfo(raw);
    const key = `${c.workflow}\u0000${c.name}`;
    const prev = byName.get(key);
    if (!prev || c.at >= prev.at) byName.set(key, c);
  }
  const checks = [...byName.values()];
  return {failed: checks.filter(c => c.failed), pending: checks.filter(c => c.pending)};
}
function actionsIds(link) {
  const m = /\/actions\/runs\/(\d+)(?:\/(?:job|jobs)\/(\d+))?/.exec(String(link || ''));
  return m ? {run: m[1], job: m[2] || ''} : null;
}

// --- text helpers -----------------------------------------------------------
const ANSI = /\u001b\[[0-9;?]*[ -/]*[@-~]/g;
function cleanLog(text) {
  return String(text || '').replace(/^﻿/, '').replace(ANSI, '').replace(/\^\[\[[\d;]*m/g, '').replace(/\r\n?/g, '\n')
    // `gh run view --log-failed` lines are "job<TAB>step<TAB><timestamp> text"; drop the timestamp.
    .replace(/^([^\t\n]*\t[^\t\n]*\t)\d{4}-\d\d-\d\dT[\d:.]+Z ?/gm, '$1');
}
function tailBytes(text, bytes) {
  const buf = Buffer.from(text, 'utf8');
  if (buf.length <= bytes) return text;
  let out = buf.subarray(buf.length - bytes).toString('utf8');
  const nl = out.indexOf('\n');
  if (nl >= 0 && nl < 400) out = out.slice(nl + 1);
  return `[...]\n${out.replace(/^�+/, '')}`;
}
// The part of a failed log worth reading: from just before the first error
// line to just after the last one, else the tail. Runner cleanup (which often
// fills the end of the log) is skipped that way.
const ERROR_LINE = /##\[error\]|::error::|^\s*--- FAIL|^FAIL\b|\bpanic:|\b(error|Error|ERROR)(\[|:| TS\d)|npm ERR!|Traceback \(most recent call last\)|exit code [1-9]/;
function focusLog(text, bytes) {
  const lines = String(text || '').split('\n');
  const hits = [];
  lines.forEach((line, i) => { const body = line.replace(/^[^\t\n]*\t[^\t\n]*\t/, ''); if (ERROR_LINE.test(body) && !/^\s*\[git-mirror\]|^\s*(echo|shell:)\b/.test(body)) hits.push(i); });
  if (!hits.length) return tailBytes(text, bytes);
  const from = Math.max(0, hits[0] - 15), to = Math.min(lines.length, hits[hits.length - 1] + 6);
  const window = `${from ? '[...]\n' : ''}${lines.slice(from, to).join('\n')}${to < lines.length ? '\n[...]' : ''}`;
  if (Buffer.byteLength(window) <= bytes) return window;
  // Too long: keep the start of the errors and the end, both usually matter.
  const half = Math.max(0, Math.floor(bytes / 2) - 20);
  return `${clampBytes(window, half).replace(/\n\[truncated\]$/, '')}\n[...]\n${tailBytes(window, half).replace(/^\[\.\.\.\]\n/, '')}`;
}
function clampBytes(text, bytes) {
  if (Buffer.byteLength(text) <= bytes) return text;
  return `${Buffer.from(text, 'utf8').subarray(0, bytes - 20).toString('utf8').replace(/�+$/, '')}\n[truncated]`;
}
function fence(body) {
  const longest = Math.max(2, ...(String(body).match(/`+/g) || []).map(s => s.length));
  const f = '`'.repeat(longest + 1);
  return `${f}\n${body.replace(/\n+$/, '')}\n${f}`;
}
function oneLine(text, max = 200) { const s = String(text || '').replace(/\s+/g, ' ').trim(); return s.length > max ? `${s.slice(0, max - 1)}…` : s; }
function quoteBody(text) {
  const s = String(text || '').replace(/\r\n?/g, '\n').trim();
  const cut = s.length > MAX_BODY ? `${s.slice(0, MAX_BODY)}\n[...]` : s;
  return cut.split('\n').map(l => `  > ${l}`).join('\n');
}
function prRef(pr) { return `PR #${pr.number} (${oneLine(pr.title, 120)})`; }
function pushLine(watch, branch) {
  return watch.allowPush
    ? `When the tests pass, push branch ${branch} so CI runs again.`
    : 'Do not push: leave the commit for the owner to review and push (this watch does not allow pushing).';
}
function branchLine(branch) { return `Work on branch ${branch} in this repo (git fetch and switch to it first if it is not checked out).`; }

function samePath(a, b) {
  const x = path.resolve(a), y = path.resolve(b);
  return process.platform === 'win32' ? x.toLowerCase() === y.toLowerCase() : x === y;
}
function ghError(res, what) {
  const msg = oneLine(String(res?.stderr || res?.stdout || '').split('\n').find(l => l.trim()) || `exit code ${res?.code}`, 300);
  return new Error(`${what}: ${msg}`);
}
function parseJson(res, what) {
  if (!res || res.code !== 0) throw ghError(res, what);
  try { return JSON.parse(res.stdout); } catch { throw new Error(`${what}: gh returned something that is not JSON.`); }
}

class PrWatcher extends EventEmitter {
  constructor({file, exec = ghExec, now = () => Date.now(), tickMs = 60000, settleMs = 5 * 60000} = {}) {
    super();
    this.file = file; this.exec = exec; this.now = now; this.tickMs = tickMs; this.settleMs = settleMs;
    this.watches = []; this.timer = null; this.running = new Set();
    this.selfLogin = undefined; this.selfRetryAt = 0;
    this.saving = Promise.resolve();
  }

  // --- persistence ------------------------------------------------------------
  async load() {
    try {
      const data = JSON.parse(await fsp.readFile(this.file, 'utf8'));
      this.watches = Array.isArray(data) ? data.filter(w => w && typeof w.id === 'string' && (w.kind === 'pr' || w.kind === 'repo')).slice(0, MAX_WATCHES) : [];
    } catch { this.watches = []; }
    return this.list();
  }
  save() {
    // Serialized so two saves never race on the temp file.
    const run = this.saving.then(async () => {
      await fsp.mkdir(path.dirname(this.file), {recursive: true, mode: 0o700});
      const temp = `${this.file}.${process.pid}.tmp`;
      await fsp.writeFile(temp, JSON.stringify(this.watches, null, 2), {mode: 0o600});
      await fsp.rename(temp, this.file);
    });
    this.saving = run.catch(() => {});
    return run.then(() => { this.emit('change', this.list()); });
  }

  // --- views and CRUD -----------------------------------------------------------
  interval(w) { return w.errors >= ERROR_BACKOFF_AFTER ? this.tickMs * ERROR_BACKOFF_FACTOR : this.tickMs; }
  nextPoll(w) { return !w.enabled || w.finished ? 0 : (w.lastPoll ? w.lastPoll + this.interval(w) : this.now()); }
  view(w) {
    const {seen, ...rest} = w;
    return {...rest, next: this.nextPoll(w), running: this.running.has(w.id)};
  }
  list() { return this.watches.map(w => this.view(w)); }
  get(id) { const w = this.watches.find(x => x.id === id); if (!w) throw new Error('That watch is gone.'); return w; }

  async add(input) {
    if (this.watches.length >= MAX_WATCHES) throw new Error(`At most ${MAX_WATCHES} watches.`);
    const kind = input?.kind;
    if (kind !== 'pr' && kind !== 'repo') throw new Error('Choose what to watch: a PR or a repo.');
    const workspace = typeof input?.workspace === 'string' ? input.workspace : '';
    if (!workspace || !path.isAbsolute(workspace)) throw new Error('Choose a repo folder first.');
    let stat = null;
    try { stat = await fsp.stat(workspace); } catch {}
    if (!stat?.isDirectory()) throw new Error('That repo folder does not exist.');
    const account = String(input?.account || '');
    if (!ACCOUNT.test(account)) throw new Error('Choose an account.');
    const w = {
      id: `w${crypto.randomBytes(6).toString('hex')}`, kind, workspace: path.resolve(workspace), account,
      enabled: true, created: this.now(), lastPoll: 0, lastError: '', errors: 0, fired: 0,
      lastEvent: null, finished: '', seen: null,
    };
    if (kind === 'pr') {
      const number = Number(input?.number);
      if (!Number.isSafeInteger(number) || number <= 0) throw new Error('Enter the PR number.');
      if (this.watches.some(x => x.kind === 'pr' && x.number === number && samePath(x.workspace, w.workspace))) throw new Error(`PR #${number} is already watched in that repo.`);
      w.number = number;
      w.allowPush = !!input?.allowPush;
      w.pr = {number, title: '', url: '', headRefName: ''};
    } else {
      if (this.watches.some(x => x.kind === 'repo' && samePath(x.workspace, w.workspace))) throw new Error('That repo is already watched for new PRs.');
      w.includeDrafts = !!input?.includeDrafts;
    }
    this.watches.push(w);
    await this.save();
    return this.view(w);
  }

  async update(id, patch = {}) {
    const w = this.get(id);
    if ('account' in patch) {
      const account = String(patch.account || '');
      if (!ACCOUNT.test(account)) throw new Error('Choose an account.');
      w.account = account;
    }
    if ('enabled' in patch) {
      w.enabled = !!patch.enabled;
      if (w.enabled) w.errors = 0;
    }
    if ('allowPush' in patch) { if (w.kind !== 'pr') throw new Error('Only PR watches push.'); w.allowPush = !!patch.allowPush; }
    if ('includeDrafts' in patch) { if (w.kind !== 'repo') throw new Error('Only repo watches list drafts.'); w.includeDrafts = !!patch.includeDrafts; }
    await this.save();
    return this.view(w);
  }

  async remove(id) { this.get(id); this.watches = this.watches.filter(w => w.id !== id); await this.save(); return {removed: true}; }

  // --- polling -------------------------------------------------------------------
  async pollNow(id) {
    const w = this.get(id);
    const out = await this.poll(w);
    if (!out.skipped) { await this.save().catch(() => {}); this.deliver(out.events); }
    return {...this.view(w), events: out.events || [], skipped: !!out.skipped};
  }

  async tick() {
    const now = this.now();
    const due = this.watches.filter(w => w.enabled && !w.finished && !this.running.has(w.id) && this.nextPoll(w) <= now);
    if (!due.length) return 0;
    // allSettled: one watch failing (or hanging on gh) never blocks the rest.
    const results = await Promise.allSettled(due.map(w => this.poll(w)));
    // Save before emitting so a crash right after cannot replay the same triggers.
    await this.save().catch(() => {});
    for (const r of results) if (r.status === 'fulfilled') this.deliver(r.value.events);
    return due.length;
  }

  start() {
    if (this.timer) return;
    this.timer = setInterval(() => { this.tick().catch(() => {}); }, this.tickMs);
    this.timer.unref?.();
    const first = setTimeout(() => { if (this.timer) this.tick().catch(() => {}); }, 0);
    first.unref?.();
  }
  stop() { clearInterval(this.timer); this.timer = null; }

  async poll(w) {
    if (this.running.has(w.id)) return {skipped: true};
    if (w.finished) return {events: []};
    this.running.add(w.id);
    let events = [];
    try {
      events = w.kind === 'pr' ? await this.pollPr(w) : await this.pollRepo(w);
      w.lastError = ''; w.errors = 0;
    } catch (error) {
      w.errors = (w.errors || 0) + 1;
      w.lastError = oneLine(error?.message || error, 400);
      events = [];
    } finally {
      w.lastPoll = this.now();
      this.running.delete(w.id);
    }
    for (const event of events) {
      w.fired = (w.fired || 0) + 1;
      w.lastEvent = {event: event.event, at: this.now()};
    }
    return {events};
  }

  deliver(events) {
    for (const event of events || []) { try { this.emit('trigger', event); } catch {} }
  }

  run(w, args) { return Promise.resolve(this.exec(args, {cwd: w.workspace})); }

  async login(w) {
    if (this.selfLogin !== undefined && (this.selfLogin || this.now() < this.selfRetryAt)) return this.selfLogin || '';
    try {
      const res = await this.run(w, ['api', 'user', '--jq', '.login']);
      this.selfLogin = res?.code === 0 ? String(res.stdout || '').trim() : '';
    } catch { this.selfLogin = ''; }
    if (!this.selfLogin) this.selfRetryAt = this.now() + SELF_RETRY_MS;
    return this.selfLogin;
  }

  event(w, name, pr, text, extra = {}) {
    return {
      watch: w.id, kind: w.kind, event: name, account: w.account, workspace: w.workspace,
      pr: {number: pr.number, title: pr.title || '', url: pr.url || '', headRefName: pr.headRefName || ''},
      text: clampBytes(text, MAX_PROMPT), ...extra,
    };
  }

  // --- kind: pr --------------------------------------------------------------------
  async pollPr(w) {
    const data = parseJson(await this.run(w, ['pr', 'view', String(w.number), '--json', PR_FIELDS]), `gh pr view ${w.number}`);
    const pr = {number: Number(data.number) || w.number, title: String(data.title || ''), url: String(data.url || ''), headRefName: String(data.headRefName || '')};
    w.pr = pr;
    const first = !w.seen;
    const seen = w.seen || (w.seen = {ids: [], before: '', headSha: '', checksFired: '', failSeen: null, mergeState: ''});
    const events = [];
    const state = String(data.state || '').toUpperCase();

    if (state === 'MERGED' || state === 'CLOSED') {
      w.finished = state.toLowerCase();
      if (!first) {
        const text = state === 'MERGED'
          ? `${prRef(pr)} was merged (${pr.url}). Nothing to fix; this watch has stopped.`
          : `${prRef(pr)} was closed without merging (${pr.url}). Nothing to fix; this watch has stopped.`;
        events.push(this.event(w, w.finished, pr, text));
      }
      return events;
    }

    // Failing checks: once per head sha. Wait for pending checks to finish (up to
    // settleMs after the first failure shows) so one event carries every failure.
    const sha = String(data.headRefOid || '');
    if (sha !== seen.headSha) { seen.headSha = sha; seen.failSeen = null; }
    const {failed, pending} = summarizeChecks(data.statusCheckRollup);
    if (sha && failed.length && seen.checksFired !== sha) {
      if (!seen.failSeen || seen.failSeen.sha !== sha) seen.failSeen = {sha, at: this.now()};
      if (!pending.length || this.now() - seen.failSeen.at >= this.settleMs) {
        seen.checksFired = sha;
        events.push(await this.checksEvent(w, pr, sha, failed, pending));
      }
    }

    // Conflicts: fire when mergeStateStatus turns DIRTY. UNKNOWN (GitHub still
    // computing) keeps the previous value so a flicker does not re-fire.
    const merge = String(data.mergeStateStatus || '').toUpperCase();
    if (merge && merge !== 'UNKNOWN') {
      if (!first && merge === 'DIRTY' && seen.mergeState !== 'DIRTY') {
        const base = String(data.baseRefName || 'the base branch');
        events.push(this.event(w, 'conflict', pr, [
          `${prRef(pr)} now has merge conflicts with ${base}. ${pr.url}`,
          branchLine(pr.headRefName),
          `Merge origin/${base} into ${pr.headRefName} (prefer a merge over a rebase so no force push is needed), resolve the conflicts keeping the intent of both sides, run the relevant tests, and commit the merge on branch ${pr.headRefName}.`,
          pushLine(w, pr.headRefName),
        ].join('\n')));
      }
      seen.mergeState = merge;
    }

    // Review feedback: new reviews and PR comments since the last poll.
    const items = [];
    for (const r of Array.isArray(data.reviews) ? data.reviews : []) {
      if (!r) continue;
      const st = String(r.state || '').toUpperCase();
      const body = String(r.body || '').trim();
      // COMMENTED with no body is a batch of inline comments, which gh pr view does not include.
      const relevant = body || st === 'CHANGES_REQUESTED' || st === 'COMMENTED';
      if (st === 'PENDING' || st === 'DISMISSED' || !relevant) continue;
      items.push({id: String(r.id || `${r.author?.login}:${r.submittedAt}`), at: String(r.submittedAt || ''), author: String(r.author?.login || ''), kind: 'review', state: st, body, mine: false});
    }
    for (const c of Array.isArray(data.comments) ? data.comments : []) {
      if (!c) continue;
      items.push({id: String(c.id || `${c.author?.login}:${c.createdAt}`), at: String(c.createdAt || ''), author: String(c.author?.login || ''), kind: 'comment', state: '', body: String(c.body || '').trim(), mine: c.viewerDidAuthor === true});
    }
    const known = new Set(seen.ids);
    const fresh = items.filter(i => !known.has(i.id) && !(seen.before && i.at && i.at <= seen.before));
    for (const i of fresh) seen.ids.push(i.id);
    if (seen.ids.length > MAX_SEEN) {
      // Forget the oldest ids but remember their time so they never look new again.
      const drop = seen.ids.splice(0, seen.ids.length - MAX_SEEN);
      const dropped = new Set(drop);
      const latest = items.filter(i => dropped.has(i.id) && i.at).map(i => i.at).sort().pop();
      if (latest && latest > seen.before) seen.before = latest;
    }
    if (!first && fresh.length) {
      const me = fresh.some(i => !i.mine) ? await this.login(w) : '';
      const others = fresh.filter(i => !i.mine && !(me && i.author === me)).sort((a, b) => (a.at < b.at ? -1 : 1));
      if (others.length) events.push(this.reviewEvent(w, pr, others));
    }
    return events;
  }

  async checksEvent(w, pr, sha, failed, pending) {
    const names = failed.map(c => (c.workflow ? `${c.name} (${c.workflow})` : c.name));
    // Fetch failed-step logs for GitHub Actions jobs (job-level works while other jobs still run).
    const targets = [], runsDone = new Set();
    for (const c of failed) {
      const ids = actionsIds(c.link);
      if (!ids) continue;
      if (ids.job) targets.push({label: c.name, args: ['run', 'view', '--job', ids.job, '--log-failed']});
      else if (!runsDone.has(ids.run)) { runsDone.add(ids.run); targets.push({label: c.name, args: ['run', 'view', ids.run, '--log-failed']}); }
    }
    const logs = [];
    for (const t of targets.slice(0, MAX_LOG_JOBS)) {
      try {
        const res = await this.run(w, t.args);
        const text = res?.code === 0 ? cleanLog(res.stdout).trim() : '';
        logs.push({label: t.label, text: text || `(log unavailable: ${res?.code === 0 ? 'empty' : oneLine(res?.stderr || `exit ${res?.code}`, 200)})`});
      } catch (error) { logs.push({label: t.label, text: `(log unavailable: ${oneLine(error?.message || error, 200)})`}); }
    }
    const head = [
      `CI failed on ${prRef(pr)} at ${sha.slice(0, 7)} on branch ${pr.headRefName}. ${pr.url}`,
      `Failing checks: ${names.join(', ')}.`,
      pending.length ? `Still running when this was sent: ${pending.map(c => c.name).join(', ')}.` : '',
    ].filter(Boolean).join('\n');
    const tail = [
      branchLine(pr.headRefName),
      `Find the cause, fix it, run the relevant tests, and commit the fix on branch ${pr.headRefName}.`,
      pushLine(w, pr.headRefName),
    ].join('\n');
    let logPart = '';
    if (logs.length) {
      const budget = Math.max(0, Math.min(LOG_TAIL, MAX_PROMPT - Buffer.byteLength(head + tail) - 200));
      const each = Math.floor(budget / logs.length);
      const joined = logs.map(l => `--- ${l.label} ---\n${focusLog(l.text, Math.max(0, each - Buffer.byteLength(l.label) - 10))}`).join('\n');
      logPart = `Log tail (gh run view --log-failed):\n${fence(joined)}`;
    } else {
      logPart = 'No GitHub Actions log was found for these checks; open the check links with gh pr checks to see why they failed.';
    }
    return this.event(w, 'checks_failed', pr, `${head}\n\n${logPart}\n\n${tail}`, {sha, checks: names});
  }

  reviewEvent(w, pr, items) {
    const head = `New review feedback on ${prRef(pr)}, branch ${pr.headRefName}. ${pr.url}`;
    const tail = [
      'Inline review comments are not shown above; read them with',
      `\`gh api repos/{owner}/{repo}/pulls/${pr.number}/comments\`.`,
      branchLine(pr.headRefName),
      `Address each point: change the code, run the relevant tests, and commit on branch ${pr.headRefName}. If a comment is only a question, or you think a change would be wrong, say so in your reply instead of changing code.`,
      pushLine(w, pr.headRefName),
    ].join('\n');
    const room = MAX_PROMPT - Buffer.byteLength(head + tail) - 100;
    const lines = [];
    let used = 0;
    for (const i of items) {
      const label = i.kind === 'review'
        ? `- @${i.author || 'someone'} reviewed (${i.state.replace('_', ' ').toLowerCase()})${i.body ? ':' : ' with inline comments only.'}`
        : `- @${i.author || 'someone'} commented:`;
      const entry = i.body ? `${label}\n${quoteBody(i.body)}` : label;
      const size = Buffer.byteLength(entry) + 1;
      if (used + size > room) { lines.push(`- ...and ${items.length - lines.length} more; read them with gh pr view ${pr.number} --comments.`); break; }
      lines.push(entry); used += size;
    }
    return this.event(w, 'review_comments', pr, `${head}\n\n${lines.join('\n')}\n\n${tail}`, {count: items.length});
  }

  // --- kind: repo ------------------------------------------------------------------
  async pollRepo(w) {
    const data = parseJson(await this.run(w, ['pr', 'list', '--state', 'open', '--json', LIST_FIELDS, '--limit', '30']), 'gh pr list');
    const prs = (Array.isArray(data) ? data : []).filter(p => p && Number.isSafeInteger(Number(p.number)));
    const first = !w.seen;
    const seen = w.seen || (w.seen = {numbers: [], max: 0, drafts: []});
    const known = new Set(seen.numbers), drafts = new Set(seen.drafts);
    const events = [];
    const remember = n => { if (!known.has(n)) { known.add(n); seen.numbers.push(n); } drafts.delete(n); };
    for (const p of prs.slice().sort((a, b) => a.number - b.number)) {
      const n = Number(p.number);
      if (first) { remember(n); continue; }
      if (known.has(n)) continue;
      // PRs older than the newest we have seen only count if we skipped them as drafts;
      // otherwise they are old PRs moving into the top 30.
      if (n <= seen.max && !drafts.has(n)) { remember(n); continue; }
      if (p.isDraft && !w.includeDrafts) { drafts.add(n); continue; }
      remember(n);
      const pr = {number: n, title: String(p.title || ''), url: String(p.url || ''), headRefName: String(p.headRefName || '')};
      const author = p.author?.login ? ` by @${p.author.login}` : '';
      events.push(this.event(w, 'new_pr', pr, [
        `Review ${prRef(pr)}${author}, branch ${pr.headRefName}${p.isDraft ? ' (draft)' : ''}. ${pr.url}`,
        `Run \`gh pr view ${n}\` for the description and \`gh pr diff ${n}\` to read the change.`,
        'Report bugs and risky changes with file:line and a one-line suggested fix, most serious first. Say plainly if you find nothing.',
        'Do not edit files, commit, push, or post comments on GitHub.',
      ].join('\n'), {author: String(p.author?.login || '')}));
    }
    for (const p of prs) seen.max = Math.max(seen.max, Number(p.number));
    seen.drafts = [...drafts];
    if (seen.numbers.length > MAX_SEEN) seen.numbers.splice(0, seen.numbers.length - MAX_SEEN);
    return events;
  }
}

module.exports = {focusLog, PrWatcher, ghExec, summarizeChecks, actionsIds, cleanLog, tailBytes, PR_FIELDS, LIST_FIELDS, MAX_WATCHES};
