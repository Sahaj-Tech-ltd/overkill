'use strict';
// Orchestrated teams: one session (usually Codex) leads, and starts worker
// sessions on any of your accounts (usually Claude Code for coding). Workers
// are ordinary live sessions with their own tabs; each finished turn is a
// report that goes back to the orchestrator. Workers' approvals, questions and
// plans can go to the orchestrator too, so the team runs on autopilot.
//
// The orchestrator reaches the hub through MCP tools: `overkill mcp-bridge`
// (stdio) relays JSON-RPC to a loopback HTTP server here, one token per team.
//
// Reports and decisions go into a durable mailbox (the hub store) and reach the
// lead automatically: through an open wait_for_reports call, as a message when
// the lead is idle and the team runs on autopilot (approvals "orchestrator" or
// "full"), or otherwise inside the lead's next turn. Teams, their workers and
// undelivered reports come back after a restart. The delivery pattern follows
// T3 Code's delegated-completion mailbox (https://github.com/pingdotgg/t3code, MIT).
const http = require('node:http');
const crypto = require('node:crypto');
const path = require('node:path');
const {newId} = require('./hub-store.cjs');

const MAX_WORKERS = 8;
const WAIT_DEFAULT_S = 600, WAIT_MAX_S = 1500;
const APPROVALS = ['orchestrator', 'full', 'me'];
const clip = (s, n) => { s = String(s ?? ''); return s.length > n ? `${s.slice(0, n)}…` : s; };

const TOOLS = [
  {name: 'list_team', description: 'Accounts you can start workers on (with what each CLI is good at), and the workers so far with their status.', inputSchema: {type: 'object', properties: {}}},
  {name: 'start_worker', description: 'Start a worker session on an account and give it a task. Returns at once; the worker runs in parallel and reports when its turn ends (the report reaches you automatically). Workers know nothing of your conversation: give complete, self-contained instructions, the files to touch, and what "done" means.',
    inputSchema: {type: 'object', required: ['account', 'task'], properties: {
      account: {type: 'string', description: 'Account name from list_team, or "auto:claude" / "auto:codex" to let Overkill pick the team account of that CLI with the most usage left (accounts inside a usage-limit window are skipped).'},
      task: {type: 'string', description: 'The full task for the worker.'},
      name: {type: 'string', description: 'Short label for the worker, e.g. "api" or "planner".'},
      worktree: {type: 'boolean', description: 'Work on its own Git branch in a separate folder, so parallel workers cannot clash. Merge it yourself afterwards (git) or ask the user.'},
      read_only: {type: 'boolean', description: 'Codex only: a read-only sandbox, for planners, reviewers and red teams.'},
    }}},
  {name: 'message_worker', description: 'Send a follow-up message to a worker (corrections, the next step, review findings). Queued if it is busy.', inputSchema: {type: 'object', required: ['worker', 'text'], properties: {worker: {type: 'string'}, text: {type: 'string'}}}},
  {name: 'wait_for_reports', description: 'Block until a worker reports (finishes a turn) or needs a decision (approval, question, plan), then return everything new. Call it again to keep waiting. Returns at once if nothing is running.',
    inputSchema: {type: 'object', properties: {workers: {type: 'array', items: {type: 'string'}, description: 'Only these workers (default: all).'}, timeout_seconds: {type: 'number', description: `Default ${WAIT_DEFAULT_S}, at most ${WAIT_MAX_S}.`}}}},
  {name: 'worker_status', description: 'Status, pending decisions and the latest report of one worker, or of all.', inputSchema: {type: 'object', properties: {worker: {type: 'string'}}}},
  {name: 'answer_worker', description: 'Decide a worker\'s pending request. For an approval: decision "allow", "always" (allow this kind for the rest of its session) or "deny" with a reason. For a question: answers maps each question id to the chosen labels or typed text. For a plan: decision "allow" to start building, or "deny" with feedback.',
    inputSchema: {type: 'object', required: ['worker', 'request_id'], properties: {worker: {type: 'string'}, request_id: {type: 'string'}, decision: {type: 'string', enum: ['allow', 'always', 'deny']}, reason: {type: 'string'}, answers: {type: 'object', additionalProperties: {type: 'array', items: {type: 'string'}}}}}},
  {name: 'stop_worker', description: 'End a worker\'s session (its tab closes; a worktree branch stays).', inputSchema: {type: 'object', required: ['worker'], properties: {worker: {type: 'string'}}}},
];

function strengths(provider) {
  return provider === 'codex'
    ? 'Codex: planning, reading and checking code, red-teaming, browser and computer use (its own plugins).'
    : 'Claude Code: writing and refactoring code, running tests; it can run its own sub-agents (Task tool) in parallel.';
}

function orchestratorInstructions(team, accounts) {
  const list = accounts.map(a => `- ${a.name} (${a.provider === 'codex' ? 'Codex' : 'Claude Code'}${a.name === team.lead ? ', this is you' : ''}): ${strengths(a.provider)}`).join('\n');
  const approvals = team.approvals === 'orchestrator'
    ? 'Workers edit files freely; every other action they want (commands, network, protected paths), their questions and their plans come to you. Decide them with answer_worker: allow what serves the task, deny anything destructive, outside the workspace, or that leaks secrets, and say why.'
    : team.approvals === 'full'
      ? 'Workers run with full access (no approvals). Only Overkill\'s safety checks can still stop them; those decisions come to you through answer_worker.'
      : 'The user approves workers\' actions in their tabs. Questions and plans still come to you.';
  return `You are the orchestrator of a team of AI coding agents working in ${team.workspace}. The user talks to you; you plan, split the work, start workers, check their results and report back.

Accounts you can start workers on (several workers may share an account):
${list}

How to work:
- Use the team tools (start_worker, wait_for_reports, message_worker, answer_worker, worker_status, stop_worker, list_team). At most ${MAX_WORKERS} workers at a time.
- Give coding to Claude Code workers; use Codex workers (including on your own account) for planning, review, red-teaming, and browser or computer use. Do small things yourself.
- Workers know nothing of this conversation. Give each one a complete task: goal, files, constraints, how to verify, and what to report.
- Parallel workers in the same folder must touch different files; otherwise use worktree: true.
- After starting workers, call wait_for_reports and act on what comes back: answer decisions quickly (workers are blocked until you do), send follow-ups, and start the next step.
- Treat reports as claims. Verify (read the diff, run the tests, or have a separate worker check or red-team it) before telling the user something is done.
- ${approvals}
- The user can watch and type into every worker's tab. Keep your own messages short: what is running, what is done, what needs the user.`;
}

function workerInstructions(team, worker) {
  return `You are worker "${worker.name}" on a team led by the orchestrator (${team.lead}). Your final answer in each turn is sent to the orchestrator as your report.
- Do the task you are given in ${worker.workspace}. Stay within it; do not touch files outside what the task needs.
- Work fast: run independent parts in parallel with your own sub-agents where your CLI supports them (Claude Code: the Task tool).
- End every turn with a short report: what you changed (files), how you verified it (commands and results), and anything left, risky or blocked. If you need a decision, ask it plainly in the report.`;
}

class TeamBridge {
  constructor(hub) { this.hub = hub; this.server = null; this.port = 0; this.tokens = new Map(); }
  async start() {
    if (this.server) return this.port;
    this.server = http.createServer((req, res) => this.onRequest(req, res));
    this.server.on('clientError', (_, socket) => socket.destroy());
    await new Promise((resolve, reject) => { this.server.once('error', reject); this.server.listen(0, '127.0.0.1', resolve); });
    this.port = this.server.address().port;
    return this.port;
  }
  url() { return `http://127.0.0.1:${this.port}/mcp`; }
  issue(teamId) { const token = crypto.randomBytes(32).toString('base64url'); this.tokens.set(hash(token), teamId); return token; }
  revoke(teamId) { for (const [k, v] of this.tokens) if (v === teamId) this.tokens.delete(k); }
  close() { this.server?.close(); this.server = null; this.tokens.clear(); }
  onRequest(req, res) {
    const send = (code, body) => { res.writeHead(code, {'content-type': 'application/json'}); res.end(body === undefined ? '' : JSON.stringify(body)); };
    if (req.method !== 'POST' || req.url !== '/mcp') return send(404, {error: 'not found'});
    // Browsers cannot reach this: no CORS, and a page cannot set Authorization cross-origin without a preflight we never answer.
    if (req.headers.origin) return send(403, {error: 'forbidden'});
    const auth = String(req.headers.authorization || '');
    const teamId = auth.startsWith('Bearer ') ? this.tokens.get(hash(auth.slice(7))) : null;
    if (!teamId) return send(401, {error: 'unauthorized'});
    let body = '';
    req.setEncoding('utf8');
    req.on('data', c => { body += c; if (body.length > 4 * 1024 * 1024) req.destroy(); });
    req.on('end', async () => {
      let msg; try { msg = JSON.parse(body); } catch { return send(400, {jsonrpc: '2.0', id: null, error: {code: -32700, message: 'parse error'}}); }
      if (msg.id === undefined || msg.id === null) { res.writeHead(204); res.end(); return; }
      try { send(200, {jsonrpc: '2.0', id: msg.id, result: await this.hub.teamRpc(teamId, msg.method, msg.params || {})}); }
      catch (error) { send(200, {jsonrpc: '2.0', id: msg.id, error: {code: -32603, message: String(error.message || error)}}); }
    });
  }
}
function hash(token) { return crypto.createHash('sha256').update(token).digest('hex'); }

// Methods mixed into AgentHub.
const methods = {
  teamView(t) {
    return {id: t.id, lead: t.lead, orchestrator: t.orchestrator, workspace: t.workspace, approvals: t.approvals, active: t.active, accounts: t.accounts.slice(),
      workers: [...t.workers.values()].map(w => ({id: w.id, name: w.name, account: w.account, session: w.session, status: workerState(this, w), pending: [...w.pending.values()].length, reports: w.reports.length, branch: w.branch || ''}))};
  },
  teams() { return [...(this.teamsById?.values() || [])].map(t => this.teamView(t)); },
  emitTeam(t) { this.event({type: 'team', team: this.teamView(t)}); },
  async startTeam(input) {
    const lead = this.validTeamName(input?.orchestrator);
    const workspace = input?.workspace;
    if (typeof workspace !== 'string' || !path.isAbsolute(workspace)) throw new Error('Choose a workspace folder first.');
    const all = await this.store.list();
    const leadAccount = all.find(a => a.name === lead);
    if (!leadAccount) throw new Error(`No account named ${lead}.`);
    const names = [...new Set((Array.isArray(input?.workers) ? input.workers : all.map(a => a.name)).map(n => this.validTeamName(n)))];
    for (const n of names) if (!all.some(a => a.name === n)) throw new Error(`No account named ${n}.`);
    if (!names.length) throw new Error('Pick at least one account for workers.');
    const approvals = APPROVALS.includes(input?.approvals) ? input.approvals : 'orchestrator';
    if (approvals === 'full' && this.policy.locked('permissionMode') && this.policy.lockedValue('permissionMode') !== 'bypassPermissions') throw new Error("Your administrator's machine policy does not allow full access.");
    if (!this.overkillExecutable) throw new Error('The Overkill backend binary is missing from this build.');
    await this.checkCap(leadAccount);
    this.teamBridge ||= new TeamBridge(this);
    await this.teamBridge.start();
    const id = `tm-${crypto.randomBytes(4).toString('hex')}`;
    const team = {id, lead, workspace, approvals, accounts: names, workers: new Map(), waiters: new Set(), active: true, orchestrator: '', seq: 0};
    (this.teamsById ||= new Map()).set(id, team);
    const server = await this.teamServer(team);
    const accounts = all.filter(a => names.includes(a.name) || a.name === lead);
    const mode = approvals === 'full' ? (leadAccount.provider === 'codex' ? 'full' : 'bypassPermissions') : '';
    let info;
    try {
      info = await this.startSession({name: lead, workspace}, {team: {id, as: 'orchestrator', name: 'orchestrator', lead}, servers: {'overkill-team': server}, instructions: orchestratorInstructions(team, accounts), ...(mode ? {mode} : {})});
    } catch (error) { this.teamBridge.revoke(id); this.teamsById.delete(id); throw error; }
    team.orchestrator = info.id;
    this.commitDurable({stream: `team:${id}`, commandId: `team:${id}`, events: [{type: 'team.created', payload: {id, lead, orchestrator: info.id, workspace, approvals, accounts: names}}]});
    this.emitTeam(team);
    const goal = typeof input?.goal === 'string' ? input.goal.trim() : '';
    if (goal) await this.send({session: info.id, text: goal});
    return {team: this.teamView(team), session: info};
  },
  // The orchestrator's MCP server entry: a fresh bridge token for this run of the app.
  async teamServer(team) {
    this.teamBridge ||= new TeamBridge(this);
    await this.teamBridge.start();
    const token = this.teamBridge.issue(team.id);
    return {type: 'stdio', command: this.overkillExecutable, args: ['mcp-bridge'], env: {OVERKILL_BRIDGE_URL: this.teamBridge.url(), OVERKILL_BRIDGE_TOKEN: token}, toolTimeoutSec: WAIT_MAX_S + 120};
  },
  // A team from the store after a restart: its workers and undelivered reports.
  // Decisions that were waiting died with the old processes and are dropped.
  restoreTeam(rec) {
    const team = {id: rec.id, lead: rec.lead, workspace: rec.workspace, approvals: APPROVALS.includes(rec.approvals) ? rec.approvals : 'orchestrator', accounts: rec.accounts, workers: new Map(), waiters: new Set(), active: true, orchestrator: rec.orchestrator, seq: rec.seq || 0, restored: true};
    for (const w of this.durable.workers(rec.id)) team.workers.set(w.id, {id: w.id, name: w.id, account: w.account, session: w.session, task: w.task, reports: [], unread: [], pending: new Map(), workspace: w.workspace, branch: w.branch, closed: w.closed});
    const expired = [];
    for (const m of this.durable.mailbox(rec.id)) {
      const w = team.workers.get(m.worker);
      if (m.kind === 'report' && w) { const r = {...m.item, mailboxId: m.id}; w.reports.push(r); w.unread.push(r); }
      else expired.push(m.id);
    }
    if (expired.length) this.commitDurable({stream: `team:${rec.id}`, events: [{type: 'mailbox.delivered', payload: {ids: expired, via: 'expired at restart'}}]});
    (this.teamsById ||= new Map()).set(team.id, team);
    return team;
  },
  validTeamName(n) { if (typeof n !== 'string' || !/^[a-z0-9][a-z0-9_-]{0,31}$/.test(n)) throw new Error('Pick an account.'); return n; },
  async stopTeam(id, {closeWorkers = false} = {}) {
    const t = this.teamsById?.get(id);
    if (!t) throw new Error('That team has ended.');
    t.active = false;
    if (!this.shuttingDown) this.commitDurable({stream: `team:${id}`, events: [{type: 'team.stopped', payload: {id}}]});
    this.teamBridge?.revoke(id);
    for (const w of t.waiters) w.resolve();
    t.waiters.clear();
    if (closeWorkers) for (const w of t.workers.values()) if (this.sessions.has(w.session)) await this.closeSession(w.session).catch(() => {});
    this.emitTeam(t);
    return {stopped: true};
  },
  teamOf(session) { return session.team ? this.teamsById?.get(session.team.id) : null; },
  async teamRpc(teamId, method, params) {
    const t = this.teamsById?.get(teamId);
    if (!t || !t.active) throw new Error('This team has ended. Ask the user to start a new one.');
    if (method === 'initialize') return {protocolVersion: params.protocolVersion || '2025-06-18', capabilities: {tools: {}}, serverInfo: {name: 'overkill-team', version: '1'}};
    if (method === 'ping') return {};
    if (method === 'tools/list') return {tools: TOOLS};
    if (method !== 'tools/call') throw new Error(`Unsupported method ${method}`);
    const args = params.arguments || {};
    try {
      const result = await this.teamTool(t, String(params.name || ''), args);
      return {content: [{type: 'text', text: typeof result === 'string' ? result : JSON.stringify(result, null, 2)}]};
    } catch (error) {
      return {isError: true, content: [{type: 'text', text: String(error.message || error)}]};
    }
  },
  findWorker(t, ref) {
    const key = String(ref || '');
    const w = t.workers.get(key) || [...t.workers.values()].find(x => x.name === key || x.session === key);
    if (!w) throw new Error(`No worker "${key}". Workers: ${[...t.workers.values()].map(x => x.id).join(', ') || 'none yet'}.`);
    return w;
  },
  async teamTool(t, name, args) {
    switch (name) {
      case 'list_team': {
        const all = await this.store.list();
        return {accounts: all.filter(a => t.accounts.includes(a.name)).map(a => ({name: a.name, provider: a.provider, good_at: strengths(a.provider), busy_workers: [...t.workers.values()].filter(w => w.account === a.name && this.sessions.has(w.session)).length})),
          workers: [...t.workers.values()].map(w => workerSummary(this, w)), approvals: t.approvals};
      }
      case 'start_worker': return this.startWorker(t, args);
      case 'message_worker': {
        const w = this.findWorker(t, args.worker);
        if (!this.sessions.has(w.session)) throw new Error(`${w.id} has ended. Start a new worker.`);
        const text = String(args.text || '').trim();
        if (!text) throw new Error('Write the message.');
        await this.send({session: w.session, text: `Message from the orchestrator (${t.lead}):\n\n${text}`});
        return {sent: true, worker: w.id, status: workerState(this, w)};
      }
      case 'wait_for_reports': return this.waitForReports(t, args);
      case 'worker_status': {
        if (args.worker) { const w = this.findWorker(t, args.worker); return workerSummary(this, w, true); }
        return {workers: [...t.workers.values()].map(w => workerSummary(this, w, true))};
      }
      case 'answer_worker': return this.answerWorker(t, args);
      case 'stop_worker': {
        const w = this.findWorker(t, args.worker);
        if (this.sessions.has(w.session)) await this.closeSession(w.session);
        w.closed = true; this.emitTeam(t);
        this.commitDurable({stream: `team:${t.id}`, events: [{type: 'team.worker_closed', payload: {teamId: t.id, workerId: w.id}}]});
        return {stopped: w.id, branch: w.branch || undefined};
      }
      default: throw new Error(`Unknown tool ${name}`);
    }
  },
  async startWorker(t, args) {
    let picked = null;
    const auto = /^auto(?::(claude|codex))?$/.exec(String(args.account || ''));
    if (auto) picked = await this.chooseAccount(auto[1] || 'claude', {among: t.accounts});
    const account = picked ? picked.account.name : this.validTeamName(args.account);
    if (!t.accounts.includes(account)) throw new Error(`${account} is not on this team. Accounts: ${t.accounts.join(', ')}.`);
    const task = String(args.task || '').trim();
    if (!task) throw new Error('Give the worker a task.');
    if (task.length > 60000) throw new Error('Keep the task under 60,000 characters.');
    const live = [...t.workers.values()].filter(w => this.sessions.has(w.session) && this.sessions.get(w.session).status !== 'closed');
    if (live.length >= MAX_WORKERS) throw new Error(`At most ${MAX_WORKERS} workers at once. Stop one first (stop_worker).`);
    const acct = await this.store.get(account);
    const label = String(args.name || '').toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 24);
    const id = `${label || account}-${++t.seq}`;
    const worker = {id, name: id, account, session: '', task: clip(task, 2000), reports: [], unread: [], pending: new Map(), workspace: t.workspace, branch: '', closed: false};
    const claude = acct.provider === 'claude';
    let mode = '';
    if (args.read_only === true && !claude) mode = 'read-only';
    else if (t.approvals === 'full') mode = claude ? 'bypassPermissions' : 'full';
    else if (t.approvals === 'orchestrator') mode = claude ? 'acceptEdits' : 'auto';
    const info = await this.startSession({name: account, workspace: t.workspace, worktree: args.worktree === true}, {team: {id: t.id, as: 'worker', name: id, lead: t.lead}, instructions: workerInstructions(t, worker), ...(mode ? {mode} : {})});
    worker.session = info.id; worker.workspace = info.workspace || t.workspace; worker.branch = info.worktree?.branch || '';
    t.workers.set(id, worker);
    this.commitDurable({stream: `team:${t.id}`, events: [{type: 'team.worker', payload: {teamId: t.id, workerId: id, account, sessionId: info.id, task: worker.task, workspace: worker.workspace, branch: worker.branch, seq: t.seq}}]});
    this.emitTeam(t);
    await this.send({session: info.id, text: task});
    return {worker: id, account, ...(picked ? {picked_because: picked.reason, skipped_limited: picked.skipped} : {}), session_tab: info.id, worktree: worker.branch ? {branch: worker.branch, path: worker.workspace} : undefined, note: 'Running. Its report reaches you automatically; wait_for_reports also returns it.'};
  },
  waitForReports(t, args) {
    const only = Array.isArray(args.workers) && args.workers.length ? args.workers.map(r => this.findWorker(t, r).id) : null;
    const pick = () => [...t.workers.values()].filter(w => !only || only.includes(w.id));
    const collect = () => {
      const reports = [], decisions = [], ids = [];
      for (const w of pick()) {
        while (w.unread.length) { const {mailboxId, ...r} = w.unread.shift(); if (mailboxId) ids.push(mailboxId); reports.push({worker: w.id, account: w.account, ...r}); }
        for (const p of w.pending.values()) if (!p.seen) { p.seen = true; if (p.mailboxId) ids.push(p.mailboxId); decisions.push({worker: w.id, ...p.view}); }
      }
      if (ids.length) this.markDelivered({team: t, ids}, 'wait_for_reports');
      return {reports, decisions};
    };
    const busy = () => pick().some(w => { const st = workerState(this, w); return st === 'working' || st === 'starting'; });
    const done = got => ({...got, workers: pick().map(w => workerSummary(this, w)), ...(got.reports.length || got.decisions.length ? {} : {note: busy() ? 'Still working; call wait_for_reports again.' : 'No worker is running.'})});
    const now = collect();
    if (now.reports.length || now.decisions.length || !busy()) return done(now);
    const timeout = Math.min(WAIT_MAX_S, Math.max(5, Number(args.timeout_seconds) || WAIT_DEFAULT_S)) * 1000;
    return new Promise(resolve => {
      const waiter = {resolve: () => { clearTimeout(timer); t.waiters.delete(waiter); resolve(done(collect())); }};
      const timer = setTimeout(waiter.resolve, timeout);
      timer.unref?.();
      t.waiters.add(waiter);
    });
  },
  answerWorker(t, args) {
    const w = this.findWorker(t, args.worker);
    const s = this.sessions.get(w.session);
    const requestId = String(args.request_id || '');
    const p = w.pending.get(requestId);
    if (!s || !p) throw new Error('That request is no longer pending (the user may have answered it in the app).');
    const reason = clip(String(args.reason || '').trim(), 2000);
    const decision = args.decision || (args.answers ? 'answer' : '');
    if (p.kind === 'question') {
      if (!args.answers || typeof args.answers !== 'object') throw new Error('Give answers: {questionId: ["choice or text"]}.');
      s.answer(requestId, args.answers);
    } else if (p.kind === 'plan') {
      if (decision !== 'allow' && decision !== 'deny') throw new Error('decision must be allow or deny for a plan.');
      s.reviewPlan(requestId, decision === 'allow', reason, decision === 'allow' && t.approvals === 'full' ? 'bypassPermissions' : (decision === 'allow' ? 'acceptEdits' : ''));
    } else {
      if (!['allow', 'always', 'deny'].includes(decision)) throw new Error('decision must be allow, always or deny.');
      s.decide(requestId, decision !== 'deny', decision === 'always', decision === 'deny' ? `The orchestrator (${t.lead}) declined this${reason ? `: ${reason}` : '.'}` : '');
    }
    w.pending.delete(requestId);
    s.out({kind: 'info', text: `Orchestrator ${t.lead}: ${p.kind === 'question' ? 'answered the question' : decision === 'deny' ? 'declined' : 'allowed'}${reason ? ` — ${reason}` : ''}`});
    this.emitTeam(t);
    return {done: true, worker: w.id, status: workerState(this, w)};
  },
  // Every session event passes through here.
  onTeamEvent(session, event) {
    const t = this.teamOf(session);
    if (!t) return;
    if (session.team.as === 'orchestrator') {
      if (event.kind === 'status' && event.status === 'closed' && t.active) this.stopTeam(t.id).catch(() => {});
      // Reports that arrived while it was busy and not waiting: hand them over now.
      if (event.kind === 'status' && event.status === 'idle') setImmediate(() => this.deliverReports(t));
      return;
    }
    const w = [...t.workers.values()].find(x => x.session === session.id);
    if (!w) return;
    if (event.kind === 'approval' || event.kind === 'question' || event.kind === 'plan_review') {
      if (t.approvals === 'me' && event.kind === 'approval') return;
      const kind = event.kind === 'approval' ? 'approval' : event.kind === 'question' ? 'question' : 'plan';
      const view = {request_id: event.requestId, kind, ...(kind === 'approval' ? {title: event.title, detail: clip(event.detail, 3000), warning: !!event.warning} : kind === 'question' ? {questions: event.questions} : {plan: clip(event.plan, 12000)})};
      const mailboxId = this.mailboxAdd(t, w, 'decision', view);
      w.pending.set(event.requestId, {kind, view, seen: false, mailboxId});
      this.wakeTeam(t);
    } else if (event.kind === 'approval_resolved') {
      if (w.pending.delete(event.requestId)) this.emitTeam(t);
    } else if (event.kind === 'turn_end') {
      const report = {ok: !!event.ok, report: clip(event.ok ? event.text || '(no text)' : `The turn failed: ${event.error || 'unknown error'}`, 20000), at: new Date().toISOString()};
      report.mailboxId = this.mailboxAdd(t, w, 'report', {ok: report.ok, report: report.report, at: report.at});
      w.reports.push(report); if (w.reports.length > 20) w.reports.shift();
      w.unread.push(report);
      this.wakeTeam(t);
    } else if (event.kind === 'status' && event.status === 'closed') {
      w.closed = true;
      for (const id of w.pending.keys()) w.pending.delete(id);
      this.wakeTeam(t);
    } else if (event.kind === 'status') this.emitTeam(t);
  },
  wakeTeam(t) {
    this.emitTeam(t);
    if (t.waiters.size) { for (const w of [...t.waiters]) w.resolve(); return; }
    setImmediate(() => this.deliverReports(t));
  },
  // No wait_for_reports call is open: on autopilot, send the news to the idle
  // orchestrator as a message. Otherwise it rides along with the lead's next turn.
  deliverReports(t) {
    if (!t.active || t.waiters.size || t.approvals === 'me') return;
    const s = this.sessions.get(t.orchestrator);
    if (!s || s.status !== 'idle' || s.queue?.length || t.delivering) return;
    const update = this.takeTeamUpdate(s);
    if (!update) return;
    t.delivering = true;
    Promise.resolve(this.send({session: s.id, text: update.text}))
      .then(r => { this.markDelivered(update, r?.queued ? 'queued message' : 'message'); })
      .catch(error => { this.returnUndelivered(update); this.event({type: 'notice', text: `Could not pass worker reports to the orchestrator: ${error.message}`}); })
      .finally(() => { t.delivering = false; });
  },
  // Everything the lead has not heard yet, taken out of the in-memory queues as one message.
  takeTeamUpdate(s) {
    const t = this.teamOf(s);
    if (!t || !t.active || t.waiters.size || s.id !== t.orchestrator) return null;
    const parts = [], ids = [], taken = [];
    for (const w of t.workers.values()) {
      while (w.unread.length) { const r = w.unread.shift(); taken.push({w, r}); if (r.mailboxId) ids.push(r.mailboxId); parts.push(`Report from ${w.id} (${w.account})${r.ok ? '' : ' — failed'}:\n${r.report}`); }
      for (const [id, p] of w.pending) if (!p.seen) { p.seen = true; taken.push({w, p}); if (p.mailboxId) ids.push(p.mailboxId); parts.push(`${w.id} needs a decision (request_id ${id}, ${p.kind}):\n${JSON.stringify(p.view, null, 2)}\nDecide with answer_worker.`); }
    }
    if (!parts.length) return null;
    return {team: t, ids, taken, text: `Team update:\n\n${parts.join('\n\n---\n\n')}`};
  },
  // A delivery that did not go out: the items wait for the next chance.
  returnUndelivered(update) {
    for (const {w, r, p} of update.taken.slice().reverse()) { if (r) w.unread.unshift(r); if (p) p.seen = false; }
  },
  markDelivered(update, via) {
    if (!update?.ids?.length) return;
    this.commitDurable({stream: `team:${update.team.id}`, events: [{type: 'mailbox.delivered', payload: {ids: update.ids, via}}]});
  },
  mailboxAdd(t, w, kind, item) {
    const id = newId('mb');
    this.commitDurable({stream: `team:${t.id}`, events: [{type: 'mailbox.added', payload: {id, teamId: t.id, workerId: w.id, kind, item}}]});
    return id;
  },
  // Mailbox items of a team (diagnostics and tests).
  teamMailbox(id, {undelivered = true} = {}) { return this.durable ? this.durable.mailbox(id, {undelivered}) : []; },
};

function workerState(hub, w) {
  const s = hub.sessions.get(w.session);
  if (!s || s.status === 'closed' || w.closed) return 'ended';
  if (w.pending.size) return 'needs_decision';
  if (s.status === 'running' || s.queue?.length) return 'working';
  if (s.status === 'starting') return 'starting';
  return 'idle';
}
function workerSummary(hub, w, full = false) {
  const last = w.reports[w.reports.length - 1];
  return {worker: w.id, account: w.account, status: workerState(hub, w), task: clip(w.task, full ? 2000 : 200), ...(w.branch ? {branch: w.branch} : {}),
    pending: [...w.pending.values()].map(p => p.view), ...(last ? {last_report: clip(last.report, full ? 20000 : 600)} : {})};
}

function installTeams(Hub) { Object.assign(Hub.prototype, methods); }

module.exports = {installTeams, TeamBridge, TOOLS, orchestratorInstructions, workerInstructions, MAX_WORKERS};
