'use strict';
// Runs inside an extension's own process (forked by extensions.cjs). Gives the
// extension's main.js an `overkill` object whose calls are JSON-RPC requests
// to the app over the IPC channel. The app checks every call against the
// extension's permissions; the checks here only fail early with a clear error.
const main = process.env.OVERKILL_EXTENSION_MAIN;
const permissions = new Set(String(process.env.OVERKILL_EXTENSION_PERMISSIONS || '').split(',').filter(Boolean));
let next = 1;
const pending = new Map(), handlers = new Map(), listeners = new Set();
const send = message => { if (process.connected) process.send({jsonrpc: '2.0', ...message}); };

function call(method, params) {
  return new Promise((resolve, reject) => {
    const id = next++;
    pending.set(id, {resolve, reject});
    send({id, method, params});
  });
}
function need(permission, what) {
  if (!permissions.has(permission)) throw new Error(`${what} needs the "${permission}" permission in extension.json.`);
}
const errorOf = error => ({code: -32000, message: String(error?.message || error).slice(0, 1000)});

process.on('message', async m => {
  if (!m || typeof m !== 'object' || m.jsonrpc !== '2.0') return;
  if (m.method === undefined && pending.has(m.id)) {
    const p = pending.get(m.id); pending.delete(m.id);
    if (m.error) { const e = new Error(m.error.message); e.code = m.error.code; p.reject(e); } else p.resolve(m.result);
    return;
  }
  if (m.method === 'sessions.event') { for (const cb of listeners) { try { cb(m.params); } catch (error) { console.error(error); } } return; }
  if (m.method === 'shutdown') { process.exit(0); }
  if (m.method === 'commands.run' && m.id !== undefined) {
    const handler = handlers.get(m.params?.id);
    if (!handler) { send({id: m.id, error: {code: -32601, message: `No handler for ${m.params?.id}.`}}); return; }
    try {
      const result = await handler(m.params.context || {});
      send({id: m.id, result: result === undefined ? null : JSON.parse(JSON.stringify(result))});
    } catch (error) { send({id: m.id, error: errorOf(error)}); }
  }
});
process.on('disconnect', () => process.exit(0));

const overkill = Object.freeze({
  sessions: Object.freeze({
    list: () => call('sessions.list'),
    send: (session, text) => call('sessions.send', {session, text}),
    onEvent(callback) {
      need('sessions.read', 'sessions.onEvent');
      if (typeof callback !== 'function') throw new Error('sessions.onEvent takes a function.');
      listeners.add(callback);
      if (listeners.size === 1) call('sessions.subscribe').catch(error => console.error(error.message));
      return () => { listeners.delete(callback); };
    },
  }),
  commands: Object.freeze({
    register(id, handler) {
      if (typeof handler !== 'function') throw new Error('commands.register takes an id and a function.');
      handlers.set(String(id), handler);
      return call('commands.register', {id: String(id)});
    },
  }),
  ui: Object.freeze({notify: text => call('ui.notify', {text})}),
  storage: Object.freeze({get: key => call('storage.get', {key}), set: (key, value) => call('storage.set', {key, value})}),
});
globalThis.overkill = overkill;

(async () => {
  try {
    const mod = require(main);
    if (typeof mod?.activate === 'function') await mod.activate(overkill);
    send({method: 'ready'});
  } catch (error) {
    send({method: 'activateFailed', params: {message: String(error?.stack || error).slice(0, 2000)}});
    setTimeout(() => process.exit(1), 50);
  }
})();
