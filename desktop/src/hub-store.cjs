'use strict';
// Portions adapted from T3 Code (https://github.com/pingdotgg/t3code), MIT License, Copyright (c) 2026 T3 Tools Inc.
// (apps/server/src/orchestration-v2/EventSink.ts, EffectOutbox.ts, CommandReceiptStore.ts,
//  persistence/Migrations/001_OrchestrationEvents.ts, 002_OrchestrationCommandReceipts.ts, 005_Projections.ts)
//
// The agent hub's durable store: an append-only event log plus projections,
// written in one SQLite transaction (node:sqlite, WAL, synchronous=FULL).
//
//   events      every lifecycle fact, in order (session created/configured, CLI
//               session id learned, turn started/ended/interrupted, approval or
//               question opened/resolved, team and worker links, mailbox items,
//               usage-limit state, wire warnings)
//   receipts    one row per command id: a command that already committed is
//               not applied twice (restart recovery and retried deliveries)
//   effects     side effects to run after commit (an outbox): written in the
//               same transaction as the events that call for them, claimed by
//               the effect worker, retried, and requeued after a crash
//   sessions, pending_requests, teams, team_workers, mailbox, account_limits
//               projections the app reads at start to rebuild its state
//   processes   CLI processes the app started (see process-records.cjs)
//
// Nothing here holds credentials: the hub never reads them.
let sqlite = null, sqliteError = '';
try { sqlite = require('node:sqlite'); } catch (error) { sqliteError = String(error?.message || error); }

const SCHEMA_VERSION = 1;
const MIGRATIONS = [
  // 1: events, receipts, effects, projections, process records.
  `CREATE TABLE IF NOT EXISTS events (
     seq INTEGER PRIMARY KEY AUTOINCREMENT,
     event_id TEXT NOT NULL UNIQUE,
     stream TEXT NOT NULL,
     type TEXT NOT NULL,
     at INTEGER NOT NULL,
     command_id TEXT,
     payload TEXT NOT NULL
   );
   CREATE INDEX IF NOT EXISTS events_stream_seq ON events(stream, seq);
   CREATE INDEX IF NOT EXISTS events_command ON events(command_id);
   CREATE TABLE IF NOT EXISTS receipts (
     command_id TEXT PRIMARY KEY,
     stream TEXT NOT NULL,
     type TEXT NOT NULL,
     accepted_at INTEGER NOT NULL,
     result_seq INTEGER NOT NULL,
     status TEXT NOT NULL,
     error TEXT
   );
   CREATE TABLE IF NOT EXISTS effects (
     id TEXT PRIMARY KEY,
     command_id TEXT,
     type TEXT NOT NULL,
     session_id TEXT,
     payload TEXT NOT NULL,
     status TEXT NOT NULL,
     attempts INTEGER NOT NULL DEFAULT 0,
     available_at INTEGER NOT NULL,
     created_at INTEGER NOT NULL,
     updated_at INTEGER NOT NULL,
     last_error TEXT
   );
   CREATE INDEX IF NOT EXISTS effects_due ON effects(status, available_at);
   CREATE INDEX IF NOT EXISTS effects_session ON effects(session_id, status);
   CREATE TABLE IF NOT EXISTS sessions (
     id TEXT PRIMARY KEY,
     account TEXT NOT NULL,
     provider TEXT NOT NULL,
     workspace TEXT NOT NULL,
     spec TEXT NOT NULL,
     status TEXT NOT NULL,
     mode TEXT,
     model TEXT,
     effort TEXT,
     cli_session_id TEXT,
     team_id TEXT,
     team_as TEXT,
     team_name TEXT,
     turn_state TEXT NOT NULL DEFAULT 'idle',
     turn_seq INTEGER NOT NULL DEFAULT 0,
     turn_started_at INTEGER,
     last_prompt TEXT,
     last_answer TEXT,
     interrupted_note TEXT,
     resume_at INTEGER,
     continue_count INTEGER NOT NULL DEFAULT 0,
     continue_window INTEGER,
     warnings INTEGER NOT NULL DEFAULT 0,
     created_at INTEGER NOT NULL,
     updated_at INTEGER NOT NULL,
     closed_at INTEGER,
     close_reason TEXT
   );
   CREATE INDEX IF NOT EXISTS sessions_status ON sessions(status);
   CREATE TABLE IF NOT EXISTS pending_requests (
     session_id TEXT NOT NULL,
     request_id TEXT NOT NULL,
     kind TEXT NOT NULL,
     view TEXT NOT NULL,
     status TEXT NOT NULL,
     decision TEXT,
     created_at INTEGER NOT NULL,
     resolved_at INTEGER,
     PRIMARY KEY (session_id, request_id)
   );
   CREATE TABLE IF NOT EXISTS teams (
     id TEXT PRIMARY KEY,
     lead TEXT NOT NULL,
     orchestrator TEXT NOT NULL,
     workspace TEXT NOT NULL,
     approvals TEXT NOT NULL,
     accounts TEXT NOT NULL,
     seq INTEGER NOT NULL DEFAULT 0,
     active INTEGER NOT NULL DEFAULT 1,
     created_at INTEGER NOT NULL,
     updated_at INTEGER NOT NULL
   );
   CREATE TABLE IF NOT EXISTS team_workers (
     team_id TEXT NOT NULL,
     worker_id TEXT NOT NULL,
     account TEXT NOT NULL,
     session_id TEXT NOT NULL,
     task TEXT NOT NULL,
     workspace TEXT NOT NULL,
     branch TEXT,
     closed INTEGER NOT NULL DEFAULT 0,
     PRIMARY KEY (team_id, worker_id)
   );
   CREATE TABLE IF NOT EXISTS mailbox (
     id TEXT PRIMARY KEY,
     team_id TEXT NOT NULL,
     worker_id TEXT NOT NULL,
     kind TEXT NOT NULL,
     payload TEXT NOT NULL,
     created_at INTEGER NOT NULL,
     delivered_at INTEGER,
     delivered_via TEXT
   );
   CREATE INDEX IF NOT EXISTS mailbox_team ON mailbox(team_id, delivered_at);
   CREATE TABLE IF NOT EXISTS account_limits (
     account TEXT PRIMARY KEY,
     provider TEXT NOT NULL,
     limited INTEGER NOT NULL,
     resets_at INTEGER,
     used_percent REAL,
     windows TEXT NOT NULL,
     source TEXT,
     updated_at INTEGER NOT NULL
   );
   CREATE TABLE IF NOT EXISTS processes (
     id TEXT PRIMARY KEY,
     pid INTEGER NOT NULL,
     start_time TEXT NOT NULL,
     pgid INTEGER,
     kind TEXT NOT NULL,
     session_id TEXT,
     owner_id TEXT NOT NULL,
     owner_pid INTEGER NOT NULL,
     owner_start TEXT,
     hostname TEXT NOT NULL,
     created_at INTEGER NOT NULL
   );
   CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`,
];

const json = value => JSON.stringify(value ?? null);
const unjson = (text, fallback = null) => { try { return text === null || text === undefined ? fallback : JSON.parse(text); } catch { return fallback; } };
let idCounter = 0;
const newId = prefix => `${prefix}${Date.now().toString(36)}${(++idCounter).toString(36)}${Math.random().toString(36).slice(2, 8)}`;

class HubStore {
  static available() { return !!sqlite; }
  static unavailableReason() { return sqliteError; }
  // file: a path, or ':memory:' for a store that lasts as long as the process.
  constructor(file = ':memory:', {now = () => Date.now()} = {}) {
    if (!sqlite) throw new Error(`Durable sessions need node:sqlite, which this runtime lacks (${sqliteError}).`);
    this.file = file; this.now = now;
    this.db = new sqlite.DatabaseSync(file);
    this.db.exec('PRAGMA busy_timeout = 5000');
    if (file !== ':memory:') { this.db.exec('PRAGMA journal_mode = WAL'); this.db.exec('PRAGMA synchronous = FULL'); }
    this.db.exec('PRAGMA foreign_keys = OFF');
    this.migrate();
    this.statements = new Map();
    this.depth = 0;
  }
  sql(text) { let s = this.statements.get(text); if (!s) { s = this.db.prepare(text); this.statements.set(text, s); } return s; }
  migrate() {
    this.db.exec('CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)');
    const row = this.db.prepare("SELECT value FROM meta WHERE key = 'schema_version'").get();
    const from = row ? Number(row.value) : 0;
    if (from > SCHEMA_VERSION) throw new Error(`The session store was written by a newer Overkill (schema ${from}).`);
    for (let v = from; v < SCHEMA_VERSION; v++) {
      this.db.exec('BEGIN IMMEDIATE');
      try { this.db.exec(MIGRATIONS[v]); this.db.prepare("INSERT OR REPLACE INTO meta (key, value) VALUES ('schema_version', ?)").run(String(v + 1)); this.db.exec('COMMIT'); }
      catch (error) { this.db.exec('ROLLBACK'); throw error; }
    }
  }
  close() { if (this.db?.isOpen) this.db.close(); }
  get isOpen() { return !!this.db?.isOpen; }
  transaction(fn) {
    if (this.depth) return fn();
    this.db.exec('BEGIN IMMEDIATE');
    this.depth++;
    try { const result = fn(); this.db.exec('COMMIT'); return result; }
    catch (error) { try { this.db.exec('ROLLBACK'); } catch {} throw error; }
    finally { this.depth--; }
  }

  // ------------------------------------------------------------- commit --
  // One command: its events, their projections, the effects they call for and
  // the receipt, all or nothing. A command id that already has a receipt is
  // not applied again ({committed: false}).
  commit({commandId = null, stream, events = [], effects = [], cancelEffects = null}) {
    if (!stream) throw new Error('commit needs a stream');
    const at = this.now();
    return this.transaction(() => {
      if (commandId) {
        const existing = this.sql('SELECT * FROM receipts WHERE command_id = ?').get(commandId);
        if (existing) return {committed: false, receipt: existing, events: []};
      }
      const stored = [];
      for (const event of events) {
        const e = {eventId: newId('e'), stream, type: event.type, at, commandId, payload: event.payload || {}};
        const r = this.sql('INSERT INTO events (event_id, stream, type, at, command_id, payload) VALUES (?, ?, ?, ?, ?, ?)').run(e.eventId, stream, e.type, at, commandId, json(e.payload));
        e.seq = Number(r.lastInsertRowid);
        this.project(e);
        stored.push(e);
      }
      let cancelled = [];
      if (cancelEffects) cancelled = this.cancelEffectsRaw(cancelEffects, at);
      const enqueued = effects.map(effect => this.enqueueRaw({...effect, commandId}, at));
      const seq = stored.at(-1)?.seq ?? Number(this.sql('SELECT COALESCE(MAX(seq), 0) AS s FROM events').get().s);
      if (commandId) this.sql('INSERT INTO receipts (command_id, stream, type, accepted_at, result_seq, status, error) VALUES (?, ?, ?, ?, ?, ?, NULL)').run(commandId, stream, events[0]?.type || 'effects', at, seq, 'accepted');
      return {committed: true, events: stored, effects: enqueued, cancelled, seq};
    });
  }
  receipt(commandId) { return this.sql('SELECT * FROM receipts WHERE command_id = ?').get(commandId) || null; }
  events(stream, {after = 0, limit = 1000} = {}) {
    return this.sql('SELECT * FROM events WHERE stream = ? AND seq > ? ORDER BY seq LIMIT ?').all(stream, after, limit).map(r => ({seq: r.seq, eventId: r.event_id, stream: r.stream, type: r.type, at: r.at, commandId: r.command_id, payload: unjson(r.payload, {})}));
  }
  eventCount() { return Number(this.sql('SELECT COUNT(*) AS n FROM events').get().n); }

  // -------------------------------------------------------- projections --
  project(e) {
    const p = e.payload, at = e.at;
    const sid = e.stream.startsWith('session:') ? e.stream.slice(8) : String(p.sessionId || '');
    switch (e.type) {
      case 'session.created':
        this.sql(`INSERT OR REPLACE INTO sessions (id, account, provider, workspace, spec, status, mode, model, effort, cli_session_id, team_id, team_as, team_name, created_at, updated_at)
                  VALUES (?, ?, ?, ?, ?, 'open', ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
          .run(sid, p.account, p.provider, p.workspace, json(p.spec || {}), p.mode || '', p.model || '', p.effort || '', p.cliSessionId || '', p.team?.id || null, p.team?.as || null, p.team?.name || null, at, at);
        break;
      case 'session.config':
        this.sql('UPDATE sessions SET mode = COALESCE(?, mode), model = COALESCE(?, model), effort = COALESCE(?, effort), updated_at = ? WHERE id = ?').run(p.mode ?? null, p.model ?? null, p.effort ?? null, at, sid);
        break;
      case 'session.cli':
        this.sql('UPDATE sessions SET cli_session_id = ?, updated_at = ? WHERE id = ?').run(p.cliSessionId || '', at, sid);
        break;
      case 'turn.started':
        this.sql("UPDATE sessions SET turn_state = 'running', turn_seq = turn_seq + 1, turn_started_at = ?, last_prompt = ?, interrupted_note = NULL, updated_at = ? WHERE id = ?").run(at, String(p.text || '').slice(0, 4000), at, sid);
        break;
      case 'turn.ended':
        this.sql("UPDATE sessions SET turn_state = 'idle', last_answer = ?, updated_at = ? WHERE id = ?").run(String(p.ok ? p.text || '' : p.error || '').slice(0, 4000), at, sid);
        break;
      case 'turn.interrupted':
        this.sql("UPDATE sessions SET turn_state = 'interrupted', interrupted_note = ?, updated_at = ? WHERE id = ?").run(p.note || '', at, sid);
        this.sql("UPDATE pending_requests SET status = 'cancelled', decision = 'restart', resolved_at = ? WHERE session_id = ? AND status = 'pending'").run(at, sid);
        break;
      case 'session.continued': {
        const row = this.sql('SELECT continue_count, continue_window FROM sessions WHERE id = ?').get(sid);
        const fresh = !row?.continue_window || at - row.continue_window > (p.windowMs || 300000);
        this.sql('UPDATE sessions SET continue_count = ?, continue_window = ?, updated_at = ? WHERE id = ?').run(fresh ? 1 : (row.continue_count || 0) + 1, fresh ? at : row.continue_window, at, sid);
        break;
      }
      case 'request.opened':
        this.sql("INSERT OR REPLACE INTO pending_requests (session_id, request_id, kind, view, status, created_at) VALUES (?, ?, ?, ?, 'pending', ?)").run(sid, String(p.requestId), p.kind || 'approval', json(p.view || {}), at);
        break;
      case 'request.resolved':
        this.sql("UPDATE pending_requests SET status = 'resolved', decision = ?, resolved_at = ? WHERE session_id = ? AND request_id = ?").run(p.decision || '', at, sid, String(p.requestId));
        break;
      case 'session.closed':
      case 'session.exited':
        this.sql('UPDATE sessions SET status = ?, closed_at = ?, close_reason = ?, resume_at = NULL, updated_at = ? WHERE id = ?').run(e.type === 'session.closed' ? 'closed' : 'exited', at, p.reason || '', at, sid);
        this.sql("UPDATE pending_requests SET status = 'cancelled', decision = 'closed', resolved_at = ? WHERE session_id = ? AND status = 'pending'").run(at, sid);
        break;
      case 'resume.armed':
        this.sql('UPDATE sessions SET resume_at = ?, updated_at = ? WHERE id = ?').run(p.at || null, at, sid);
        break;
      case 'resume.cleared':
        this.sql('UPDATE sessions SET resume_at = NULL, updated_at = ? WHERE id = ?').run(at, sid);
        break;
      case 'warning':
        this.sql('UPDATE sessions SET warnings = warnings + 1 WHERE id = ?').run(sid);
        break;
      case 'team.created':
        this.sql('INSERT OR REPLACE INTO teams (id, lead, orchestrator, workspace, approvals, accounts, seq, active, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, 0, 1, ?, ?)').run(p.id, p.lead, p.orchestrator || '', p.workspace, p.approvals, json(p.accounts || []), at, at);
        break;
      case 'team.orchestrator':
        this.sql('UPDATE teams SET orchestrator = ?, updated_at = ? WHERE id = ?').run(p.orchestrator, at, p.id);
        break;
      case 'team.worker':
        this.sql('INSERT OR REPLACE INTO team_workers (team_id, worker_id, account, session_id, task, workspace, branch, closed) VALUES (?, ?, ?, ?, ?, ?, ?, 0)').run(p.teamId, p.workerId, p.account, p.sessionId, String(p.task || '').slice(0, 2000), p.workspace || '', p.branch || '');
        this.sql('UPDATE teams SET seq = MAX(seq, ?), updated_at = ? WHERE id = ?').run(p.seq || 0, at, p.teamId);
        break;
      case 'team.worker_closed':
        this.sql('UPDATE team_workers SET closed = 1 WHERE team_id = ? AND worker_id = ?').run(p.teamId, p.workerId);
        break;
      case 'team.stopped':
        this.sql('UPDATE teams SET active = 0, updated_at = ? WHERE id = ?').run(at, p.id);
        break;
      case 'mailbox.added':
        this.sql('INSERT OR IGNORE INTO mailbox (id, team_id, worker_id, kind, payload, created_at) VALUES (?, ?, ?, ?, ?, ?)').run(p.id, p.teamId, p.workerId, p.kind, json(p.item || {}), at);
        break;
      case 'mailbox.delivered':
        for (const id of p.ids || []) this.sql('UPDATE mailbox SET delivered_at = ?, delivered_via = ? WHERE id = ? AND delivered_at IS NULL').run(at, p.via || '', id);
        break;
      case 'account.limits':
        this.sql(`INSERT INTO account_limits (account, provider, limited, resets_at, used_percent, windows, source, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
                  ON CONFLICT(account) DO UPDATE SET provider = excluded.provider, limited = excluded.limited, resets_at = excluded.resets_at, used_percent = excluded.used_percent, windows = excluded.windows, source = excluded.source, updated_at = excluded.updated_at`)
          .run(p.account, p.provider, p.limited ? 1 : 0, p.resetsAt || null, typeof p.usedPercent === 'number' ? p.usedPercent : null, json(p.windows || []), p.source || '', at);
        break;
      default: break; // app.started, app.shutdown and others are log-only
    }
  }
  sessionRow(r) {
    if (!r) return null;
    return {id: r.id, account: r.account, provider: r.provider, workspace: r.workspace, spec: unjson(r.spec, {}), status: r.status, mode: r.mode || '', model: r.model || '', effort: r.effort || '', cliSessionId: r.cli_session_id || '',
      team: r.team_id ? {id: r.team_id, as: r.team_as, name: r.team_name || ''} : null, turnState: r.turn_state, turnSeq: r.turn_seq, turnStartedAt: r.turn_started_at, lastPrompt: r.last_prompt || '', lastAnswer: r.last_answer || '',
      interruptedNote: r.interrupted_note || '', resumeAt: r.resume_at || 0, continueCount: r.continue_count || 0, continueWindow: r.continue_window || 0, warnings: r.warnings || 0, createdAt: r.created_at, updatedAt: r.updated_at, closedAt: r.closed_at || 0, closeReason: r.close_reason || ''};
  }
  session(id) { return this.sessionRow(this.sql('SELECT * FROM sessions WHERE id = ?').get(id)); }
  openSessions() { return this.sql("SELECT * FROM sessions WHERE status = 'open' ORDER BY created_at").all().map(r => this.sessionRow(r)); }
  pendingRequests(sessionId, status = 'pending') { return this.sql('SELECT * FROM pending_requests WHERE session_id = ? AND status = ? ORDER BY created_at').all(sessionId, status).map(r => ({requestId: r.request_id, kind: r.kind, view: unjson(r.view, {}), status: r.status, decision: r.decision || ''})); }
  requestsCancelledAtRestart(sessionId) { return this.sql("SELECT * FROM pending_requests WHERE session_id = ? AND decision = 'restart'").all(sessionId).map(r => ({requestId: r.request_id, kind: r.kind})); }
  team(id) { const r = this.sql('SELECT * FROM teams WHERE id = ?').get(id); return r ? {id: r.id, lead: r.lead, orchestrator: r.orchestrator, workspace: r.workspace, approvals: r.approvals, accounts: unjson(r.accounts, []), seq: r.seq, active: !!r.active} : null; }
  activeTeams() { return this.sql('SELECT id FROM teams WHERE active = 1 ORDER BY created_at').all().map(r => this.team(r.id)); }
  workers(teamId) { return this.sql('SELECT * FROM team_workers WHERE team_id = ? ORDER BY rowid').all(teamId).map(r => ({id: r.worker_id, account: r.account, session: r.session_id, task: r.task, workspace: r.workspace, branch: r.branch || '', closed: !!r.closed})); }
  mailbox(teamId, {undelivered = true} = {}) {
    return this.sql(`SELECT * FROM mailbox WHERE team_id = ? ${undelivered ? 'AND delivered_at IS NULL' : ''} ORDER BY created_at, rowid`).all(teamId).map(r => ({id: r.id, teamId: r.team_id, worker: r.worker_id, kind: r.kind, item: unjson(r.payload, {}), createdAt: r.created_at, deliveredAt: r.delivered_at || 0, via: r.delivered_via || ''}));
  }
  accountLimits() { return this.sql('SELECT * FROM account_limits').all().map(r => ({account: r.account, provider: r.provider, limited: !!r.limited, resetsAt: r.resets_at || 0, usedPercent: r.used_percent ?? null, windows: unjson(r.windows, []), source: r.source || '', updatedAt: r.updated_at})); }

  // ------------------------------------------------------------ effects --
  enqueueRaw({id = newId('fx'), type, sessionId = null, payload = {}, availableAt = 0, commandId = null}, at = this.now()) {
    this.sql("INSERT OR IGNORE INTO effects (id, command_id, type, session_id, payload, status, attempts, available_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 'pending', 0, ?, ?, ?)").run(id, commandId, type, sessionId, json(payload), Math.max(0, Number(availableAt) || 0) || at, at, at);
    return id;
  }
  cancelEffectsRaw({sessionId, types, reason = 'cancelled'}, at = this.now()) {
    const rows = this.sql("SELECT id, type FROM effects WHERE session_id = ? AND status IN ('pending', 'running')").all(sessionId).filter(r => !types || types.includes(r.type));
    for (const r of rows) this.sql("UPDATE effects SET status = 'cancelled', updated_at = ?, last_error = ? WHERE id = ?").run(at, reason, r.id);
    return rows.map(r => r.id);
  }
  effect(id) { const r = this.sql('SELECT * FROM effects WHERE id = ?').get(id); return r ? this.effectRow(r) : null; }
  effectRow(r) { return {id: r.id, commandId: r.command_id, type: r.type, sessionId: r.session_id, payload: unjson(r.payload, {}), status: r.status, attempts: r.attempts, availableAt: r.available_at, lastError: r.last_error || ''}; }
  effectsFor(sessionId, statuses = ['pending', 'running']) { return this.sql('SELECT * FROM effects WHERE session_id = ? ORDER BY available_at').all(sessionId).filter(r => statuses.includes(r.status)).map(r => this.effectRow(r)); }
  // Claims the next due effect (pending and available) for a worker.
  claimNext(now = this.now()) {
    return this.transaction(() => {
      const r = this.sql("SELECT * FROM effects WHERE status = 'pending' AND available_at <= ? ORDER BY available_at, created_at, id LIMIT 1").get(now);
      if (!r) return null;
      this.sql("UPDATE effects SET status = 'running', attempts = attempts + 1, updated_at = ?, last_error = NULL WHERE id = ?").run(now, r.id);
      return this.effectRow({...r, status: 'running', attempts: r.attempts + 1});
    });
  }
  nextEffectAt() { const r = this.sql("SELECT MIN(available_at) AS t FROM effects WHERE status = 'pending'").get(); return r?.t ?? null; }
  settleEffect(id, status, error = null, retryAt = null) {
    const now = this.now();
    if (status === 'pending') this.sql("UPDATE effects SET status = 'pending', available_at = ?, updated_at = ?, last_error = ? WHERE id = ? AND status = 'running'").run(retryAt || now, now, error, id);
    else this.sql("UPDATE effects SET status = ?, updated_at = ?, last_error = ? WHERE id = ? AND status = 'running'").run(status, now, error, id);
  }
  // After a crash nothing is running: what was claimed goes back to pending.
  reconcileEffects() {
    const now = this.now();
    const r = this.sql("UPDATE effects SET status = 'pending', available_at = MIN(available_at, ?), updated_at = ?, last_error = 'Requeued after the previous app process ended.' WHERE status = 'running'").run(now, now);
    return Number(r.changes || 0);
  }
  pruneSettled(olderThanMs = 7 * 86400000) {
    const cutoff = this.now() - olderThanMs;
    this.sql("DELETE FROM effects WHERE status IN ('succeeded', 'cancelled', 'failed') AND updated_at < ?").run(cutoff);
  }

  // ---------------------------------------------------------- processes --
  setOwner({ownerId, pid, startTime, hostname}) {
    this.sql("INSERT OR REPLACE INTO meta (key, value) VALUES ('owner', ?)").run(json({ownerId, pid, startTime, hostname, at: this.now()}));
    this.sql('UPDATE processes SET owner_start = ? WHERE owner_id = ?').run(startTime || '', ownerId);
  }
  recordProcess({id, pid, startTime = '', pgid = 0, kind, session = '', ownerId, ownerPid, ownerStart = '', hostname}) {
    this.sql('INSERT OR REPLACE INTO processes (id, pid, start_time, pgid, kind, session_id, owner_id, owner_pid, owner_start, hostname, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)').run(id, pid, startTime, pgid || 0, kind, session || '', ownerId, ownerPid, ownerStart || '', hostname, this.now());
  }
  updateProcessStart(id, startTime, pgid) { this.sql('UPDATE processes SET start_time = ?, pgid = COALESCE(?, pgid) WHERE id = ?').run(startTime, pgid ?? null, id); }
  forgetProcess(id) { if (this.isOpen) this.sql('DELETE FROM processes WHERE id = ?').run(id); }
  listProcesses() { return this.sql('SELECT * FROM processes ORDER BY created_at').all().map(r => ({id: r.id, pid: r.pid, startTime: r.start_time, pgid: r.pgid || 0, kind: r.kind, session: r.session_id || '', ownerId: r.owner_id, ownerPid: r.owner_pid, ownerStart: r.owner_start || '', hostname: r.hostname})); }
}

module.exports = {HubStore, SCHEMA_VERSION, newId};
