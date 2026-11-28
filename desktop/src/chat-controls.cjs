'use strict';
// Chat-window controls for Overkill's own agent, on RPC methods the backend
// already serves (internal/api/server.go). Each call validates its input here
// so the renderer never chooses an RPC method or raw parameters.

const THINKING_LEVELS = ['off', 'minimal', 'low', 'medium', 'high', 'x-high'];
const MODEL_ID = /^[\w./:@+-]{1,200}$/;
const CHECKPOINT_ID = /^[0-9A-Za-z][0-9A-Za-z_-]{0,79}$/;
// The server stops a completion audit after 5 minutes (internal/api/audit.go);
// the client waits a little longer so it sees the server's own error.
const AUDIT_TIMEOUT_MS = 330000;
// speculation.next is asked to wait at most SPECULATION_WAIT_MS (the server
// also caps it at the engine's own limit) inside a call that times out later.
const SPECULATION_WAIT_MS = 25000, SPECULATION_TIMEOUT_MS = SPECULATION_WAIT_MS + 5000;
const missingMethod = error => /unknown method|method not found|not wired|unavailable|HTTP 501/i.test(String(error?.message || error));

// `overkill checkpoint list --json` gives [{id, session_id, reason, created_at, files…}];
// older builds print a table (ID, CREATED, REASON) or "No checkpoints found.".
function parseCheckpointList(text) {
  const raw = String(text || '').trim();
  if (raw.startsWith('[')) {
    try {
      return JSON.parse(raw).filter(c => c && CHECKPOINT_ID.test(String(c.id || ''))).map(c => ({id: String(c.id), created: String(c.created_at || '').replace('T', ' ').slice(0, 19), reason: String(c.reason || ''), files: Number(c.files) || 0}));
    } catch {}
  }
  const items = [];
  for (const line of String(text || '').split(/\r?\n/)) {
    const match = /^(\S+)\s{2,}(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})\s{2,}(.*)$/.exec(line.trimEnd());
    if (!match || match[1] === 'ID' || !CHECKPOINT_ID.test(match[1])) continue;
    items.push({id: match[1], created: match[2], reason: match[3] === '-' ? '' : match[3]});
  }
  return items;
}

// Exclusives panel rows (exclusives.status): only these fields, as plain strings.
const EXCLUSIVE_STATES = ['on', 'off', 'unwired', 'unavailable'];
const short = (value, max) => (typeof value === 'string' ? value.slice(0, max) : '');
function exclusiveItems(items, validKey) {
  return (Array.isArray(items) ? items : []).slice(0, 200).filter(item => item && typeof item === 'object').map(item => {
    const out = {id: short(item.id, 80), section: short(item.section, 80) || 'Other', name: short(item.name, 200), state: EXCLUSIVE_STATES.includes(item.state) ? item.state : 'unavailable', reason: short(item.reason, 600), how: short(item.how, 300)};
    if (validKey(item.config_key)) out.config_key = item.config_key;
    return out;
  }).filter(item => item.name);
}
// {a:{b:value}} for config.update from "a.b".
function nestedPatch(key, value) { return key.split('.').reduceRight((inner, part) => ({[part]: inner}), value); }
const needsNewerBackend = method => new Error(`This needs a newer backend (${method} is not available yet).`);

function createChatCalls({backend, runOverkill, sessionID, admit = () => {}, saveExclusive = null, savedExclusives = async () => ({}), validExclusiveKey = () => false, managedExclusive = () => false}) {
  const ready = () => { if (!backend.credentials) throw new Error('The chat backend is not connected.'); };
  const idle = () => { if (backend.streams?.size) throw new Error('Stop the current response first.'); };
  const text = (value, what, max) => {
    if (typeof value !== 'string' || !value.trim() || value.length > max) throw new Error(`Enter ${what} of at most ${max.toLocaleString('en-US')} characters.`);
    return value;
  };
  const object = value => (value && typeof value === 'object' && !Array.isArray(value) ? value : {});
  const checkpointOptions = () => ({cwd: backend.home, timeoutMs: 60000, env: {OVERKILL_HOME: backend.home}});
  const listCheckpoints = async id => {
    let result = await runOverkill(backend.executable, ['checkpoint', 'list', '--session', id, '--json'], checkpointOptions());
    if (!result.ok && /unknown flag|flag provided but not defined/i.test(result.stderr || '')) result = await runOverkill(backend.executable, ['checkpoint', 'list', '--session', id], checkpointOptions());
    if (!result.ok) throw new Error((result.stderr || result.stdout).trim().split('\n').pop() || 'Could not list checkpoints.');
    return parseCheckpointList(result.stdout);
  };
  return {
    // The backend's autonomy level for a chat, when mode.get exists.
    mode: async id => {
      ready();
      try {
        const result = await backend.call('mode.get', {session_id: sessionID(id)});
        // mode.get: {mode: "plan"|"build", level, planning, configured_level, live}.
        const planning = result?.planning === true || result?.plan === true || result?.plan_readonly === true;
        const mode = typeof result === 'string' ? result : planning ? 'plan' : result?.level ?? result?.autonomy ?? result?.autonomy_level ?? result?.configured_level ?? '';
        return {available: true, mode: typeof mode === 'string' ? mode : '', plan: planning};
      } catch (error) { if (missingMethod(error)) return {available: false}; throw error; }
    },
    config: async () => {
      ready();
      const config = await backend.call('config.get', {});
      return {provider: String(config?.agent?.default_provider || ''), model: String(config?.agent?.default_model || ''), thinking: String(config?.thinking?.level || 'off'), autonomy: String(config?.security?.autonomy_level || '')};
    },
    thinking: async level => {
      ready(); admit();
      if (!THINKING_LEVELS.includes(level)) throw new Error('Choose a thinking level.');
      return backend.call('thinking.set_level', {level});
    },
    models: async () => {
      ready();
      const config = await backend.call('config.get', {});
      const provider = String(config?.agent?.default_provider || 'desktop');
      const listed = await backend.call('models.list', {provider});
      const models = (listed?.models || []).filter(model => typeof model?.id === 'string' && MODEL_ID.test(model.id))
        .map(model => ({id: model.id, name: String(model.name || model.id), contextWindow: Number(model.context_window) || 0}));
      return {provider, current: String(config?.agent?.default_model || ''), models};
    },
    selectModel: async input => {
      ready(); admit();
      const {provider, model} = object(input);
      if (typeof model !== 'string' || !MODEL_ID.test(model)) throw new Error('Choose a valid model.');
      if (provider !== undefined && (typeof provider !== 'string' || !/^[\w.-]{1,64}$/.test(provider))) throw new Error('Choose a valid provider.');
      return backend.call('models.select', {...(provider ? {provider} : {}), model});
    },
    steer: async input => {
      ready(); admit();
      const value = object(input);
      return backend.call('agent.steer', {session_id: sessionID(value.sessionID), message: text(value.message, 'guidance', 8000)});
    },
    undo: async id => { ready(); admit(); idle(); return backend.call('agent.undo', {session_id: sessionID(id)}); },
    fork: async id => { ready(); admit(); idle(); return backend.call('agent.fork', {session_id: sessionID(id)}); },
    usage: async input => {
      ready();
      const value = object(input);
      const scope = value.scope === undefined ? 'session' : value.scope;
      if (!['session', 'daily', 'all'].includes(scope)) throw new Error('Unknown usage scope.');
      try { return {available: true, ...(await backend.call('session.usage', scope === 'session' ? {scope, session_id: sessionID(value.sessionID)} : {scope}))}; }
      catch (error) { if (missingMethod(error)) return {available: false, message: String(error.message || '')}; throw error; }
    },
    // Completion audit (session.audit): action "snapshot" captures the
    // workspace baseline; "run" checks claims against it (runs the project's
    // build/test scripts, so it needs work admission and an idle chat).
    audit: async input => {
      ready(); admit(); idle();
      const value = object(input), id = sessionID(value.sessionID);
      if (value.action === 'snapshot') return backend.call('session.audit', {session_id: id, action: 'snapshot'}, {timeoutMs: AUDIT_TIMEOUT_MS});
      if (value.action !== 'run') throw new Error('Choose audit start or run.');
      if (!Array.isArray(value.claims) || !value.claims.length || value.claims.length > 50) throw new Error('Give 1 to 50 claims to audit.');
      const claims = value.claims.map(c => {
        const claim = object(c);
        return {description: text(claim.description, 'a claim description', 2000), files: Array.isArray(claim.files) ? claim.files.map(String).filter(f => f && f.length <= 4096 && !/[\0\r\n]/.test(f)).slice(0, 200) : [], tests_pass: claim.tests_pass === true, build_pass: claim.build_pass === true};
      });
      return backend.call('session.audit', {session_id: id, action: 'run', claims}, {timeoutMs: AUDIT_TIMEOUT_MS});
    },
    // Idle-time speculation (feature flag "speculation"): the prediction is
    // made after the turn ends, so it cannot ride on the turn stream.
    // speculation.next waits while it runs (bounded by the engine's own
    // limit on the server) and returns {available, state, summary}.
    speculation: async id => {
      ready();
      try { return await backend.call('speculation.next', {session_id: sessionID(id), wait_ms: SPECULATION_WAIT_MS}, {timeoutMs: SPECULATION_TIMEOUT_MS}); }
      catch (error) { if (missingMethod(error)) return {available: false}; throw error; }
    },
    goal: async id => {
      ready();
      try { return {available: true, ...(await backend.get('/api/goal', {session_id: sessionID(id)}))}; }
      catch (error) { if (missingMethod(error)) return {available: false}; throw error; }
    },
    checkpoints: async id => { ready(); return {checkpoints: await listCheckpoints(sessionID(id))}; },
    restoreCheckpoint: async input => {
      ready(); admit(); idle();
      const value = object(input), id = sessionID(value.sessionID);
      if (typeof value.id !== 'string' || !CHECKPOINT_ID.test(value.id)) throw new Error('Invalid checkpoint.');
      // Only a checkpoint this chat's agent created can be restored from it.
      if (!(await listCheckpoints(id)).some(item => item.id === value.id)) throw new Error('That checkpoint does not belong to this chat.');
      const result = await runOverkill(backend.executable, ['checkpoint', 'restore', value.id], checkpointOptions());
      if (!result.ok) throw new Error((result.stderr || result.stdout).trim().split('\n').pop() || 'Could not restore the checkpoint.');
      const skipped = [];
      let inSkipped = false;
      for (const line of result.stdout.split(/\r?\n/)) {
        if (/^Skipped/.test(line)) { inSkipped = true; continue; }
        if (inSkipped && /^\s+\S/.test(line)) skipped.push(line.trim()); else inSkipped = false;
      }
      return {restored: true, id: value.id, skipped};
    },
    // Model for this chat only (session.set_model). The backend refuses while a
    // turn runs in this chat; models.select (selectModel) stays the default for new chats.
    setModel: async input => {
      ready(); admit();
      const {sessionID: id, provider, model} = object(input);
      if (typeof model !== 'string' || !MODEL_ID.test(model)) throw new Error('Choose a valid model.');
      if (provider !== undefined && provider !== '' && (typeof provider !== 'string' || !/^[\w.-]{1,64}$/.test(provider))) throw new Error('Choose a valid provider.');
      try { return {available: true, ...(await backend.call('session.set_model', {session_id: sessionID(id), model, ...(provider ? {provider} : {})}))}; }
      catch (error) { if (missingMethod(error)) return {available: false}; throw error; }
    },
    // Goal controls (goal.pause / goal.resume / goal.clear): {session_id, goal}.
    ...Object.fromEntries(['pause', 'resume', 'clear'].map(action => [`goal${action[0].toUpperCase()}${action.slice(1)}`, async id => {
      ready(); admit();
      try { return await backend.call(`goal.${action}`, {session_id: sessionID(id)}); }
      catch (error) { if (/unknown method/i.test(String(error?.message))) throw needsNewerBackend(`goal.${action}`); throw error; }
    }])),
    // Memo the elephant: a phrase matched to the running tool or the user's message.
    memo: async input => {
      ready();
      const value = object(input), params = {};
      if (typeof value.action === 'string' && value.action) params.action = value.action.slice(0, 120);
      else if (typeof value.input === 'string' && value.input.trim()) params.input = value.input.slice(0, 2000);
      // With neither, memo.phrase lists every phrase instead of picking one.
      else params.action = 'thinking';
      const result = await backend.call('memo.phrase', params);
      return {phrase: short(result?.phrase, 300), category: short(result?.category, 60)};
    },
    funFact: async input => {
      ready();
      const {category} = object(input);
      if (category !== undefined && (typeof category !== 'string' || !/^[\w -]{1,40}$/.test(category))) throw new Error('Choose a fun fact category.');
      try { const result = await backend.call('fun.fact', category ? {category} : {}); return {available: true, fact: short(result?.fact, 1000), category: short(result?.category, 60)}; }
      catch (error) { if (missingMethod(error)) return {available: false, missing: true}; throw error; }
    },
    funQuote: async input => {
      ready();
      const {situation} = object(input);
      if (situation !== undefined && (typeof situation !== 'string' || !/^[\w -]{1,40}$/.test(situation))) throw new Error('Choose a situation.');
      try {
        const result = await backend.call('fun.quote', situation ? {situation} : {});
        if (result?.available === false || !result?.line) return {available: false};
        return {available: true, line: short(result.line, 600), film: short(result.film, 120), year: Number.isInteger(result.year) ? result.year : null, category: short(result.category, 60)};
      } catch (error) { if (missingMethod(error)) return {available: false, missing: true}; throw error; }
    },
    personality: async () => {
      ready();
      try {
        const r = object(await backend.call('personality.status', {}));
        const style = r.style && typeof r.style === 'object' ? Object.fromEntries(['verbosity', 'depth', 'urgency', 'formality'].filter(key => r.style[key] !== undefined && r.style[key] !== null).map(key => [key, short(String(r.style[key]), 40)])) : null;
        return {
          available: true, level: short(r.level, 20), language: short(r.language, 20),
          cooking: {active: r.cooking?.active === true, count: Number(r.cooking?.count) || 0},
          milestones: (Array.isArray(r.milestones) ? r.milestones : []).slice(-50).map(m => ({kind: short(m?.kind, 60), at: short(m?.at, 40), note: short(m?.note, 300)})).filter(m => m.kind),
          fingerprint: r.fingerprint && typeof r.fingerprint === 'object' ? {family: short(r.fingerprint.family, 60), contextWindow: Number(r.fingerprint.context_window) || 0} : null,
          style: style && Object.keys(style).length ? style : null,
        };
      } catch (error) { if (missingMethod(error)) return {available: false}; throw error; }
    },
    exclusives: async () => {
      ready();
      const saved = await savedExclusives();
      try { const result = await backend.call('exclusives.status', {}); return {available: true, items: exclusiveItems(result?.items, validExclusiveKey), saved}; }
      catch (error) { if (missingMethod(error)) return {available: false, items: [], saved}; throw error; }
    },
    // An Exclusives switch. features.<flag> lives in the backend's features.toml,
    // so config.update alone sets it (live). Everything else is saved in the
    // desktop settings, which are written into config.toml on every start;
    // config.update also applies it now where the backend can (personality
    // level live, the rewriter for new chats, the rest on the next start).
    // Keys the backend validates (Ouroboros needs a review provider and key)
    // are checked by config.update first and not saved when it refuses.
    setExclusive: async input => {
      ready(); admit();
      const {key, value} = object(input);
      if (!validExclusiveKey(key)) throw new Error('This exclusive has no switch.');
      if (typeof value !== 'boolean') throw new Error('Switches are on or off.');
      if (key.startsWith('features.')) {
        await backend.call('config.update', {patch: nestedPatch(key, value)});
        return {saved: false, live: true, applies: 'now', key, value};
      }
      if (!saveExclusive) throw new Error('Exclusive switches cannot be saved here.');
      let applied = false;
      if (!managedExclusive(key)) {
        try { await backend.call('config.update', {patch: nestedPatch(key, value)}); applied = true; }
        catch (error) { if (!missingMethod(error)) throw error; }
        await saveExclusive(key, value);
      } else {
        const stored = await saveExclusive(key, value);
        try { await backend.call('config.update', {patch: nestedPatch(key, stored?.value ?? value)}); applied = true; } catch {}
      }
      const applies = applied && key === 'personality.level' ? 'now' : applied && key === 'rewriter.enabled' ? 'new chats' : 'reconnect';
      return {saved: true, live: applies === 'now', applies, key, value};
    },
  };
}

module.exports = {createChatCalls, parseCheckpointList, THINKING_LEVELS};
