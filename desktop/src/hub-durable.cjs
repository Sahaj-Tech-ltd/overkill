'use strict';
// Portions adapted from T3 Code (https://github.com/pingdotgg/t3code), MIT License, Copyright (c) 2026 T3 Tools Inc.
// (apps/server/src/orchestration-v2/RestartContinuation.ts, ProviderRuntimeRecoveryService.ts,
//  UsageLimitRecoveryWorker.ts; apps/server/src/provider/codexUsageLimits.ts, claudeUsageLimits.ts)
//
// Durable sessions for the agent hub, mixed into AgentHub:
//   - every session's lifecycle goes to the store (hub-store.cjs) as it happens;
//   - on app start, recover() stops orphaned CLIs, rebuilds the session list,
//     marks turns cut short by the restart as interrupted, and lets the effect
//     worker reattach (Claude --resume, Codex thread/resume) and continue them
//     when the restart-resume setting allows;
//   - usage-limit resumes are effects with an available time, so they survive
//     restarts;
//   - usage-limit state per account, measured from the CLIs' own events, picks
//     an account when a session or worker asks for "auto".
//
// Restart resume setting (policies.json "restartResume", Usage dialog):
//   "auto"   (default) continue sessions that run unattended: team sessions and
//            sessions in Claude Code "auto" or "bypassPermissions" (full access)
//            or Codex "full" mode; every other session comes back as resumable
//            and waits for you to send a message.
//   "always" continue every session that was open.
//   "never"  bring every session back as resumable, never continue on its own.
const fs = require('node:fs');
const fsp = require('node:fs/promises');
const path = require('node:path');
const {HubStore, newId} = require('./hub-store.cjs');
const {EffectWorker} = require('./hub-effects.cjs');
const {ProcessRegistry} = require('./process-records.cjs');
const compat = require('./cli-compat.cjs');

const RESTART_MODES = ['auto', 'always', 'never'];
const UNATTENDED_MODES = new Set(['auto', 'bypassPermissions', 'full']);
// The prompt a restart continuation sends (from T3 Code's RestartContinuation).
const CONTINUE_PROMPT = 'Continue where you left off. Your last turn was cut short, so a command or other action it started may have finished or may still be running. Before you repeat one that changes state, confirm it did not take effect and is not still running; if you cannot tell, say so instead of repeating it.';
const MAX_CONTINUATION_CHAIN = 3;
const CONTINUATION_LOOP_WINDOW_MS = 5 * 60 * 1000;
const LIMIT_UNKNOWN_RESET_MS = 30 * 60 * 1000;
const MAX_WARNINGS_PER_SESSION = 20;
const LABEL = {claude: 'Claude Code', codex: 'Codex'};
const clip = (text, max) => { text = String(text ?? ''); return text.length > max ? `${text.slice(0, max - 1)}…` : text; };

const methods = {
  // stateDir: a folder (agent-hub.sqlite in it), undefined for an in-memory
  // store that lasts as long as the process, or false for no store at all.
  initDurable({stateDir, processIdentities, killProcess} = {}) {
    this.durable = null; this.durableError = ''; this.runId = newId('run');
    this.accountLimits = new Map();
    if (stateDir === false) return;
    try {
      let file = ':memory:';
      if (stateDir) { fs.mkdirSync(stateDir, {recursive: true, mode: 0o700}); file = path.join(stateDir, 'agent-hub.sqlite'); }
      this.durable = new HubStore(file);
    } catch (error) { this.durable = null; this.durableError = String(error.message || error); return; }
    // Process records only matter when the store outlives this process (a state folder).
    if (stateDir) this.processes = new ProcessRegistry({store: this.durable, ...(processIdentities ? {identities: processIdentities} : {}), ...(killProcess ? {kill: killProcess} : {}), log: text => this.event({type: 'notice', text})});
    this.effects = new EffectWorker(this.durable, {
      handlers: {
        'limit.resume': effect => this.runLimitResume(effect),
        'session.continue': effect => this.runContinue(effect),
        'session.reattach': effect => this.runReattach(effect),
      },
      log: text => console.warn(`[agent-hub] ${text}`),
    });
    for (const row of this.durable.accountLimits()) this.accountLimits.set(row.account, row);
    // Work left by an earlier run waits for recover(), which first rebuilds the
    // sessions it belongs to; a fresh store starts the worker now.
    const leftover = this.durable.openSessions().length > 0 || this.durable.nextEffectAt() !== null;
    if (!leftover) this.effects.start();
  },
  // Writes to the store never break a session: a failure is reported once.
  commitDurable(args) {
    if (!this.durable?.isOpen) return null;
    try { const result = this.durable.commit(args); if (result?.effects?.length) this.effects?.kick(); return result; }
    catch (error) {
      if (!this.durableWarned) { this.durableWarned = true; this.event({type: 'notice', text: `Session state could not be saved: ${clip(error.message, 200)}. Sessions may not come back after a restart.`}); }
      return null;
    }
  },

  // ------------------------------------------------------------ recording --
  persistCreated(session, spec) {
    if (!this.durable) return;
    session.persisted = true;
    session.persistedCli = session.sessionId || session.threadId || '';
    session.persistedConfig = JSON.stringify({mode: session.settings.mode || '', model: session.settings.model || '', effort: session.settings.effort || ''});
    this.commitDurable({stream: `session:${session.id}`, commandId: `create:${session.id}`, events: [{type: 'session.created', payload: {
      account: session.account.name, provider: session.account.provider, workspace: session.workspace, spec,
      mode: session.settings.mode || '', model: session.settings.model || '', effort: session.settings.effort || '', cliSessionId: session.persistedCli, team: session.team ? {id: session.team.id, as: session.team.as, name: session.team.name || ''} : null,
    }}]});
  },
  persistSessionEvent(session, event) {
    if (!session.persisted || !this.durable?.isOpen) return;
    const stream = `session:${session.id}`, events = [];
    const historyId = session.sessionId || session.threadId || '';
    if (historyId && historyId !== session.persistedCli) { session.persistedCli = historyId; events.push({type: 'session.cli', payload: {cliSessionId: historyId}}); }
    switch (event.kind) {
      case 'message': if (event.role === 'user' && !event.steered) events.push({type: 'turn.started', payload: {text: clip(event.text, 4000)}}); break;
      case 'turn_end': events.push({type: 'turn.ended', payload: {ok: !!event.ok, text: clip(event.text, 2000), error: clip(event.error, 1000), limit: !!event.limit}}); break;
      case 'approval': events.push({type: 'request.opened', payload: {requestId: event.requestId, kind: 'approval', view: {title: event.title, detail: clip(event.detail, 2000)}}}); break;
      case 'question': events.push({type: 'request.opened', payload: {requestId: event.requestId, kind: 'question', view: {questions: event.questions}}}); break;
      case 'plan_review': events.push({type: 'request.opened', payload: {requestId: event.requestId, kind: 'plan', view: {plan: clip(event.plan, 4000)}}}); break;
      case 'approval_resolved': events.push({type: 'request.resolved', payload: {requestId: event.requestId, decision: event.decision}}); break;
      case 'options': {
        const config = JSON.stringify({mode: session.settings.mode || '', model: session.settings.model || '', effort: session.settings.effort || ''});
        if (config !== session.persistedConfig) { session.persistedConfig = config; events.push({type: 'session.config', payload: JSON.parse(config)}); }
        break;
      }
      case 'warning':
        session.warningsSaved = (session.warningsSaved || 0) + 1;
        if (session.warningsSaved <= MAX_WARNINGS_PER_SESSION) events.push({type: 'warning', payload: {code: event.code || '', text: clip(event.text, 500)}});
        break;
      case 'status':
        if (event.status !== 'closed' || this.shuttingDown || session.closedSaved) break;
        session.closedSaved = true;
        events.push({type: session.userClosed ? 'session.closed' : 'session.exited', payload: {reason: session.userClosed ? 'closed' : 'the CLI stopped'}});
        break;
    }
    if (!events.length) return;
    const closing = events.some(e => e.type === 'session.closed' || e.type === 'session.exited');
    this.commitDurable({stream, events, ...(closing ? {cancelEffects: {sessionId: session.id, reason: 'session ended'}} : {})});
  },

  // --------------------------------------------------- usage-limit state --
  // Account-level usage from the CLIs' own events: Claude Code rate_limit_event
  // (via the session's usage event) and Codex account/rateLimits/* (same).
  // Windows merge by label, since one event may report only one window.
  ingestUsage(session, usage) {
    const name = session.account.name, now = Date.now();
    const prev = this.accountLimits.get(name);
    const byLabel = new Map((prev?.windows || []).filter(w => !w.resetsAt || w.resetsAt > now).map(w => [w.label, w]));
    for (const w of usage.windows || []) byLabel.set(w.label, {label: String(w.label), usedPercent: Number(w.usedPercent) || 0, resetsAt: Number(w.resetsAt) || 0, limited: w.limited !== undefined ? !!w.limited : Number(w.usedPercent) >= 100});
    if (usage.limited && ![...byLabel.values()].some(w => w.limited)) byLabel.set('limit', {label: 'limit', usedPercent: 100, resetsAt: Number(usage.resetsAt) || 0, limited: true});
    if (!usage.limited && byLabel.has('limit') && (usage.windows || []).length) byLabel.delete('limit');
    this.saveLimits(session.account, [...byLabel.values()], 'events');
  },
  // A turn ended on a usage limit: the account is limited until its reset (or for a while when unknown).
  noteLimitHit(session) {
    const prev = this.accountLimits.get(session.account.name);
    const windows = (prev?.windows || []).slice();
    if (!windows.some(w => w.limited)) windows.push({label: 'limit', usedPercent: 100, resetsAt: this.resetTime(session) || 0, limited: true});
    this.saveLimits(session.account, windows, 'turn');
  },
  saveLimits(account, windows, source) {
    const now = Date.now();
    const limitedWindows = windows.filter(w => w.limited);
    const limited = limitedWindows.length > 0;
    const resetsAt = limited ? (limitedWindows.some(w => !w.resetsAt) ? 0 : Math.max(...limitedWindows.map(w => w.resetsAt))) : 0;
    const live = windows.map(w => (w.resetsAt && w.resetsAt <= now ? 0 : w.usedPercent));
    const usedPercent = windows.length ? Math.max(...live) : null;
    const next = {account: account.name, provider: account.provider, limited, resetsAt, usedPercent, windows, source, updatedAt: now};
    const prev = this.accountLimits.get(account.name);
    this.accountLimits.set(account.name, next);
    if (prev && prev.limited === limited && prev.resetsAt === resetsAt && prev.usedPercent === usedPercent && JSON.stringify(prev.windows) === JSON.stringify(windows)) return next;
    this.commitDurable({stream: `account:${account.name}`, events: [{type: 'account.limits', payload: next}]});
    return next;
  },
  accountUsage() { return [...this.accountLimits.values()].map(x => ({...x, blocked: this.limitBlocked(x)})); },
  limitBlocked(state, now = Date.now()) {
    if (!state?.limited) return false;
    if (state.resetsAt) return state.resetsAt > now;
    return now - (state.updatedAt || 0) < LIMIT_UNKNOWN_RESET_MS;
  },
  // Picks the account for "auto": accounts of that CLI that are not inside a
  // usage-limit window, the one with the most measured headroom first (the
  // highest used percentage across its windows, ignoring windows that have
  // reset), then the one with fewer live sessions. Accounts with no
  // measurement yet count as unused. There is no fixed priority list.
  async chooseAccount(provider, {among = null, exclude = []} = {}) {
    if (!LABEL[provider]) throw new Error('Choose Claude Code or Codex for automatic account choice.');
    const all = (await this.store.list()).filter(a => a.provider === provider && (!among || among.includes(a.name)) && !exclude.includes(a.name) && a.role !== 'reviewer');
    if (!all.length) throw new Error(`Add a ${LABEL[provider]} account first.`);
    const now = Date.now();
    const state = a => this.accountLimits.get(a.name);
    const free = all.filter(a => !this.limitBlocked(state(a), now));
    if (!free.length) {
      const resets = all.map(a => state(a)?.resetsAt || 0).filter(t => t > now);
      const soonest = resets.length ? Math.min(...resets) : 0;
      throw new Error(`Every ${LABEL[provider]} account is over its usage limit${soonest ? ` until ${new Date(soonest).toLocaleString()}` : ''}. Pick an account yourself, or wait for a reset.`);
    }
    const used = a => { const s = state(a); if (!s?.windows?.length) return 0; return Math.max(0, ...s.windows.map(w => (w.resetsAt && w.resetsAt <= now ? 0 : Number(w.usedPercent) || 0))); };
    const live = a => [...this.sessions.values()].filter(s => s.account.name === a.name && s.status !== 'closed' && s.status !== 'resumable').length;
    const ranked = free.map(a => ({a, used: used(a), live: live(a)})).sort((x, y) => (x.used - y.used) || (x.live - y.live) || x.a.name.localeCompare(y.a.name));
    const pick = ranked[0];
    return {account: pick.a, usedPercent: pick.used, skipped: all.filter(a => !free.includes(a)).map(a => a.name), reason: `${pick.a.name}: ${Math.round(pick.used)}% of its tightest usage window used${pick.live ? `, ${pick.live} live session${pick.live === 1 ? '' : 's'}` : ''}`};
  },

  // ---------------------------------------------------- restart resume --
  restartResumeMode(policies) { return RESTART_MODES.includes(policies?.restartResume) ? policies.restartResume : 'auto'; },
  async setRestartResume(mode) {
    if (!RESTART_MODES.includes(mode)) throw new Error('Pick auto, always or never.');
    const p = await this.policies();
    p.restartResume = mode;
    await this.writePolicies(p);
    this.policyCache = null;
    const fresh = await this.policies();
    this.event({type: 'policies', policies: fresh});
    return {restartResume: fresh.restartResume};
  },
  restartResumeAllowed(rec, mode) {
    if (mode === 'never') return false;
    if (mode === 'always') return true;
    return !!rec.team || UNATTENDED_MODES.has(rec.mode);
  },

  // ---------------------------------------------------------- recovery --
  // On app start: stop orphaned CLIs, then rebuild teams and sessions from the store.
  // autoResume: false (the app's stop latch is set) brings every session back as
  // resumable and continues nothing.
  async recover({autoResume = true} = {}) {
    if (!this.durable || this.recovering) return this.recovering || {restored: 0};
    this.recovering = (async () => {
      const report = {restored: 0, continued: 0, interrupted: 0, failed: 0, orphans: null};
      // Effects wait until every session is back, so none runs against a session that is not rebuilt yet.
      await this.effects.stop();
      try {
        try { if (this.processes) { await this.processes.init(); report.orphans = await this.processes.cleanupOrphans(); } }
        catch (error) { this.event({type: 'notice', text: `Could not check for CLIs left running by an earlier run: ${clip(error.message, 200)}`}); }
        this.durable.reconcileEffects();
        this.commitDurable({stream: 'app', events: [{type: 'app.started', payload: {pid: process.pid, orphansKilled: report.orphans?.killed.length || 0}}]});
        const mode = autoResume ? this.restartResumeMode(await this.policies()) : 'never';
        if (!autoResume) for (const rec of this.durable.openSessions()) this.commitDurable({stream: `session:${rec.id}`, events: [], cancelEffects: {sessionId: rec.id, types: ['session.continue', 'session.reattach'], reason: 'the stop latch is set'}});
        for (const team of this.durable.activeTeams()) { try { this.restoreTeam(team); } catch (error) { this.event({type: 'notice', text: `Could not restore team ${team.id}: ${clip(error.message, 200)}`}); } }
        const records = this.durable.openSessions();
        // Orchestrators first, so workers' reports find their lead.
        records.sort((a, b) => (b.team?.as === 'orchestrator') - (a.team?.as === 'orchestrator'));
        for (const rec of records) {
          try { const r = await this.restoreSession(rec, mode); report.restored++; if (r.interrupted) report.interrupted++; if (r.continuing) report.continued++; }
          catch (error) {
            report.failed++;
            this.commitDurable({stream: `session:${rec.id}`, events: [{type: 'session.exited', payload: {reason: `could not restore: ${clip(error.message, 300)}`}}], cancelEffects: {sessionId: rec.id, reason: 'restore failed'}});
            this.event({type: 'notice', text: `Could not bring back ${rec.account}'s session: ${clip(error.message, 200)}`});
          }
        }
        for (const team of this.teamsById?.values() || []) if (team.restored) this.emitTeam(team);
        if (report.restored) this.event({type: 'notice', text: `Restored ${report.restored} session${report.restored === 1 ? '' : 's'} from the last run${report.continued ? `; ${report.continued} continuing on ${report.continued === 1 ? 'its' : 'their'} own` : ''}.`});
      } finally {
        if (!this.shuttingDown && this.durable?.isOpen) this.effects.start();
      }
      return report;
    })();
    return this.recovering;
  },
  async restoreSession(rec, mode) {
    const spec = rec.spec || {};
    const internal = {...(spec.internal || {})};
    delete internal.teamServer;
    if (spec.internal?.team) {
      const team = this.teamsById?.get(spec.internal.team.id);
      if (!team) delete internal.team; // the team ended: the session comes back on its own
      else if (spec.internal.team.as === 'orchestrator' && spec.internal.teamServer) internal.servers = {'overkill-team': await this.teamServer(team)};
    }
    if (rec.mode) internal.mode = rec.mode;
    const interruptedNow = rec.turnState === 'running';
    const interrupted = interruptedNow || rec.turnState === 'interrupted';
    const waitedOn = interruptedNow ? this.durable.pendingRequests(rec.id) : [];
    const now = Date.now();
    const chain = rec.continueWindow && now - rec.continueWindow < CONTINUATION_LOOP_WINDOW_MS ? rec.continueCount : 0;
    const auto = this.restartResumeAllowed({...rec, team: internal.team ? rec.team : null}, mode);
    let note = '';
    if (interruptedNow) {
      note = waitedOn.length ? `The app closed while this answer was waiting for ${waitedOn[0].kind === 'question' ? 'your answer' : waitedOn[0].kind === 'plan' ? 'plan approval' : 'an approval'}, so the turn was cut short.`
        : 'The app closed while this answer was running, so the turn was cut short.';
    } else if (rec.turnState === 'interrupted') note = rec.interruptedNote || 'The last answer was cut short by a restart.';
    const continuing = interruptedNow && auto && !waitedOn.length && chain < MAX_CONTINUATION_CHAIN;
    if (interrupted) note += continuing ? ' It is continuing now.' : auto && chain >= MAX_CONTINUATION_CHAIN ? ' It was continued several times in a few minutes, so it is not continued again automatically. Send a message to carry on.' : ' Send a message to carry on; the conversation is kept.';
    const effects = [];
    if (continuing) effects.push({type: 'session.continue', sessionId: rec.id, payload: {turnSeq: rec.turnSeq}});
    else if (auto) effects.push({type: 'session.reattach', sessionId: rec.id, payload: {}});
    const events = [];
    if (interruptedNow) events.push({type: 'turn.interrupted', payload: {note, waitedOn: waitedOn.map(r => r.kind)}});
    if (events.length || effects.length) this.commitDurable({stream: `session:${rec.id}`, commandId: `restore:${rec.id}:${rec.turnSeq}:${this.runId}`, events, effects});

    const session = await this.startSession({name: rec.account, workspace: rec.workspace, ...(spec.bot ? {bot: spec.bot} : {}), ...(spec.runtime ? {runtime: spec.runtime} : {}), ...(spec.worktree ? {inheritWorktree: spec.worktree} : {})}, internal, {id: rec.id, cliSessionId: rec.cliSessionId, spec, model: rec.model, effort: rec.effort, mode: rec.mode});
    // From here on its events are recorded again, under the same id.
    session.persisted = true;
    session.persistedCli = rec.cliSessionId || '';
    session.persistedConfig = JSON.stringify({mode: rec.mode || '', model: rec.model || '', effort: rec.effort || ''});
    session.restored = {interrupted, note, auto};
    if (note) session.out({kind: 'info', text: note});
    if (rec.resumeAt && rec.resumeAt > now) { session.resumeAt = rec.resumeAt; session.out({kind: 'resume', at: rec.resumeAt, known: true}); }
    return {interrupted, continuing};
  },
  // Starts the CLI behind a restored session, resuming its conversation.
  async reattach(session) {
    if (session.status !== 'resumable') return session;
    if (session.reattaching) return session.reattaching;
    session.reattaching = (async () => {
      session.status = 'starting';
      session.out({kind: 'status', status: 'starting'});
      try {
        if (session.account.provider === 'claude' && session.resumeId) {
          const file = path.join(require('./agent-hub.cjs').claudeProjectDir(session.account.config_dir, session.workspace), `${session.resumeId}.jsonl`);
          try { if (fs.statSync(file).isFile()) session.out({kind: 'history', entries: await require('./agent-hub.cjs').claudeTranscript(file), forked: false}); } catch {}
        }
        await session.start();
        return session;
      } catch (error) {
        session.out({kind: 'error', message: `Could not resume this session: ${error.message}`});
        if (session.status !== 'closed') session.setStatus('closed');
        throw error;
      } finally { session.reattaching = null; }
    })();
    return session.reattaching;
  },
  async runReattach(effect) {
    const s = this.sessions.get(effect.sessionId);
    if (!s || s.status !== 'resumable') return;
    await this.reattach(s);
  },
  async runContinue(effect) {
    const s = this.sessions.get(effect.sessionId);
    if (!s || s.status === 'closed') return;
    const rec = this.durable.session(effect.sessionId);
    if (rec && rec.turnSeq !== effect.payload.turnSeq) return; // something newer already ran
    await this.reattach(s);
    if (s.status === 'closed') return;
    this.commitDurable({stream: `session:${s.id}`, events: [{type: 'session.continued', payload: {windowMs: CONTINUATION_LOOP_WINDOW_MS}}]});
    await this.send({session: s.id, resuming: true, text: CONTINUE_PROMPT});
  },
  // The recorded events a restored session showed before a window could see them.
  backlog(id) { const s = this.session(id); const out = s.backlog || []; s.backlog = null; return {events: out, restored: s.restored || null}; },

  // ------------------------------------------------- usage-limit resume --
  armResume(session, at, known) {
    session.resumeAt = at;
    const commandId = `limit-arm:${session.id}:${at}`;
    this.commitDurable({stream: `session:${session.id}`, commandId, events: [{type: 'resume.armed', payload: {at, known}}], effects: [{type: 'limit.resume', sessionId: session.id, availableAt: at, payload: {at}}], cancelEffects: {sessionId: session.id, types: ['limit.resume'], reason: 're-armed'}});
  },
  disarmResume(session, reason) {
    if (!session.resumeAt && !this.durable?.effectsFor(session.id).some(e => e.type === 'limit.resume')) return false;
    session.resumeAt = 0;
    this.commitDurable({stream: `session:${session.id}`, events: [{type: 'resume.cleared', payload: {reason: reason || ''}}], cancelEffects: {sessionId: session.id, types: ['limit.resume'], reason: reason || 'cleared'}});
    return true;
  },
  async runLimitResume(effect) {
    const s = this.sessions.get(effect.sessionId);
    if (!s) return;
    this.commitDurable({stream: `session:${s.id}`, events: [{type: 'resume.cleared', payload: {reason: 'fired'}}]});
    s.resumeAt = 0;
    if (s.status === 'resumable') await this.reattach(s).catch(() => {});
    await this.fireResume(s, true);
  },

  // ------------------------------------------------------ version check --
  // A CLI is asked for its version the first time its binary is used; accounts
  // sharing a binary share the answer, and a changed binary file (an update) is
  // asked again. The rating uses the table in effect (cli-compat.cjs).
  async checkCli(account, binary) {
    const output = await probeVersion(binary, () => this.runVersion(binary, account));
    const {table, error} = compat.loadCompatibility(this.store.root);
    if (error && !this.compatWarned) { this.compatWarned = true; this.event({type: 'notice', text: error}); }
    const rating = compat.rate(table, account.provider, output.ok ? output.text : '');
    const result = {...rating, message: compat.describe(rating, output.ok ? '' : output.text)};
    if (result.status === 'broken') { const e = new Error(result.message); e.code = 'cli_unsupported'; throw e; }
    return result;
  },

  // --------------------------------------------------------- shutdown --
  // Quitting keeps every open session in the store (they come back next start);
  // only the processes stop.
  async shutdownDurable(closing) {
    if (!this.durable) return;
    this.shuttingDown = true;
    this.commitDurable({stream: 'app', events: [{type: 'app.shutdown', payload: {open: [...this.sessions.values()].filter(s => s.persisted && s.status !== 'closed').length}}]});
    await this.effects?.stop();
    await Promise.allSettled([closing]);
    await this.processes?.settled().catch(() => {});
    if (this.durable.file !== ':memory:') this.durable.close();
  },
};

// Version answers per binary file (path, size, modification time), for this process.
const versionCache = new Map();
function binaryIdentity(binary) {
  const file = binary.prefix?.length ? binary.prefix[0] : binary.command;
  let stamp = '';
  try { const st = fs.statSync(file); stamp = `${st.size}:${st.mtimeMs}`; } catch {}
  return `${binary.command}|${(binary.prefix || []).join(' ')}|${stamp}`;
}
function probeVersion(binary, run) {
  const key = binaryIdentity(binary);
  let pending = versionCache.get(key);
  if (!pending) {
    pending = Promise.resolve().then(run).then(r => ({ok: r.code === 0, text: `${r.stdout || ''}
${r.stderr || ''}`.trim()}));
    versionCache.set(key, pending);
    pending.then(r => { if (!r.ok) versionCache.delete(key); }, () => versionCache.delete(key));
  }
  return pending;
}

function installDurable(Hub) { Object.assign(Hub.prototype, methods); }

module.exports = {installDurable, CONTINUE_PROMPT, RESTART_MODES, MAX_CONTINUATION_CHAIN, newId};
