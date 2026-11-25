// Served to extension panels at overkill-ext://<name>/__overkill/panel-api.js.
// A panel runs in a sandboxed iframe (opaque origin, no Node, no network);
// this gives it the same `overkill` API as an extension's main.js, carried
// over postMessage to the app, which checks the extension's permissions.
(() => {
  'use strict';
  let next = 1;
  const pending = new Map(), listeners = new Set();
  window.addEventListener('message', event => {
    if (event.source !== window.parent) return;
    const m = event.data;
    if (!m || typeof m !== 'object') return;
    if (m.type === 'overkill:event') { for (const cb of listeners) { try { cb(m.event); } catch (error) { console.error(error); } } return; }
    if (m.type !== 'overkill:response' || !pending.has(m.id)) return;
    const p = pending.get(m.id); pending.delete(m.id);
    if (m.error) { const e = new Error(m.error.message); e.code = m.error.code; p.reject(e); } else p.resolve(m.result);
  });
  const call = (method, params) => new Promise((resolve, reject) => {
    const id = next++;
    pending.set(id, {resolve, reject});
    window.parent.postMessage({type: 'overkill:request', id, method, params}, '*');
  });
  window.overkill = Object.freeze({
    sessions: Object.freeze({
      list: () => call('sessions.list'),
      send: (session, text) => call('sessions.send', {session, text}),
      onEvent(callback) {
        listeners.add(callback);
        if (listeners.size === 1) call('sessions.subscribe').catch(error => console.error(error.message));
        return () => { listeners.delete(callback); if (!listeners.size) call('sessions.unsubscribe').catch(() => {}); };
      },
    }),
    ui: Object.freeze({notify: text => call('ui.notify', {text})}),
    storage: Object.freeze({get: key => call('storage.get', {key}), set: (key, value) => call('storage.set', {key, value})}),
  });
})();
