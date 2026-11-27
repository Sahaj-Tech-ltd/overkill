'use strict';
// Chat-window controls for Overkill's own agent, on RPC methods the backend
// already serves (internal/api/server.go). Each call validates its input here
// so the renderer never chooses an RPC method or raw parameters.

const THINKING_LEVELS = ['off', 'minimal', 'low', 'medium', 'high', 'x-high'];
const MODEL_ID = /^[\w./:@+-]{1,200}$/;
const CHECKPOINT_ID = /^[0-9A-Za-z][0-9A-Za-z_-]{0,79}$/;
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

function createChatCalls({backend, runOverkill, sessionID, admit = () => {}}) {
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
  };
}

module.exports = {createChatCalls, parseCheckpointList, THINKING_LEVELS};
