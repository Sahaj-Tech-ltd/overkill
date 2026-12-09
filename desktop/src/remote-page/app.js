'use strict';
// Overkill remote page. All text is rendered with textContent (never innerHTML).
(() => {
  const $ = id => document.getElementById(id);
  const MAX_EDGE = 1600, MAX_BYTES = 7.5 * 1024 * 1024;
  const state = {sessions: [], events: new Map(), lastSeq: 0, current: null, drafts: new Map(), photo: null, source: null, retry: 1000, paired: true};

  async function api(path, options = {}) {
    const init = {method: options.method || 'GET', credentials: 'same-origin', headers: {}};
    if (options.body !== undefined) { init.headers['Content-Type'] = 'application/json'; init.body = JSON.stringify(options.body); }
    const res = await fetch(path, init);
    let data = {};
    try { data = await res.json(); } catch {}
    if (res.status === 401) { showPairing(data.error); throw new Error(data.error || 'Not paired.'); }
    if (!res.ok) throw new Error(data.error || `Request failed (${res.status}).`);
    return data;
  }

  function setConn(text, cls) { const el = $('conn'); el.textContent = text; el.className = `conn ${cls || ''}`; }
  function showError(text) { $('error').textContent = text || ''; }
  function showPairing(message) {
    state.paired = false;
    if (state.source) { state.source.close(); state.source = null; }
    $('pair-view').hidden = false; $('list-view').hidden = true; $('session-view').hidden = true; $('composer').hidden = true; $('back').hidden = true;
    if (message) $('pair-msg').textContent = message;
    setConn('Not paired', 'down');
  }

  // ---------------------------------------------------------- pairing --
  async function pairFromHash() {
    const m = /(?:^#|&)t=([A-Za-z0-9_-]+)/.exec(location.hash);
    if (!m) return;
    history.replaceState(null, '', location.pathname); // drop the token from the address bar
    try { await api('/api/pair', {method: 'POST', body: {token: m[1]}}); } catch {}
  }

  // ----------------------------------------------------------- events --
  function sessionEvents(id) { let list = state.events.get(id); if (!list) { list = []; state.events.set(id, list); } return list; }
  function addEvent(e) {
    if (!e || typeof e.seq !== 'number' || e.seq <= state.lastSeq && sessionEvents(e.session).some(x => x.seq === e.seq)) return;
    state.lastSeq = Math.max(state.lastSeq, e.seq);
    const list = sessionEvents(e.session);
    list.push(e);
    if (list.length > 400) list.splice(0, list.length - 400);
    if (e.kind === 'text_final' || e.kind === 'turn_end') state.drafts.delete(e.session);
    if (state.current === e.session) { renderEvent(e, true); renderDraft(); }
  }
  function connect() {
    if (state.source) state.source.close();
    const source = new EventSource(`/api/stream?after=${state.lastSeq}`);
    state.source = source;
    source.addEventListener('open', () => { state.retry = 1000; setConn('Live', 'live'); });
    source.addEventListener('sessions', ev => { try { state.sessions = JSON.parse(ev.data); renderList(); renderHeader(); } catch {} });
    source.addEventListener('event', ev => { try { addEvent(JSON.parse(ev.data)); } catch {} });
    source.addEventListener('delta', ev => {
      try { const d = JSON.parse(ev.data); state.drafts.set(d.session, (state.drafts.get(d.session) || '') + d.text); if (d.session === state.current) renderDraft(); } catch {}
    });
    source.addEventListener('error', () => {
      if (source.readyState === EventSource.CONNECTING) { setConn('Reconnecting…', 'down'); return; }
      source.close(); if (state.source === source) state.source = null;
      setConn('Offline — retrying', 'down');
      const wait = state.retry; state.retry = Math.min(state.retry * 2, 30000);
      setTimeout(async () => {
        if (!state.paired) return;
        try { await api('/api/sessions'); connect(); }
        catch { if (state.paired) source.dispatchEvent(new Event('error')); }
      }, wait);
    });
  }

  // --------------------------------------------------------- rendering --
  function el(tag, cls, text) { const n = document.createElement(tag); if (cls) n.className = cls; if (text !== undefined) n.textContent = text; return n; }
  function renderList() {
    const ul = $('sessions'); ul.textContent = '';
    $('empty').hidden = state.sessions.length > 0;
    for (const s of state.sessions) {
      const li = el('li');
      const b = el('button', 'session'); b.type = 'button';
      const top = el('div', 'top');
      top.append(el('span', 'name', s.account || s.id), el('span', `badge ${s.status}`, s.status || ''));
      if (s.pendingApprovals) top.append(el('span', 'badge approve', `${s.pendingApprovals} approval${s.pendingApprovals === 1 ? '' : 's'}`));
      b.append(top, el('span', 'meta', [s.provider, s.role, s.workspace].filter(Boolean).join(' · ')));
      if (s.lastAnswer) b.append(el('span', 'snip', s.lastAnswer));
      b.setAttribute('aria-label', `${s.account}, ${s.status}${s.pendingApprovals ? `, ${s.pendingApprovals} waiting for approval` : ''}`);
      b.addEventListener('click', () => openSession(s.id));
      li.append(b); ul.append(li);
    }
  }
  function renderHeader() {
    const s = state.sessions.find(x => x.id === state.current);
    $('title').textContent = state.current ? (s ? `${s.account} · ${s.status}` : 'Session ended') : 'Overkill';
    $('stop').disabled = !s || s.status !== 'running';
  }
  function renderDraft() {
    const d = state.drafts.get(state.current) || '';
    $('draft').hidden = !d; $('draft').textContent = d.slice(-4000);
  }
  function eventNode(e) {
    switch (e.kind) {
      case 'message': return el('div', `msg ${e.role === 'user' ? 'user' : 'assistant'}`, `${e.text || ''}${e.images ? `  [${e.images} photo${e.images === 1 ? '' : 's'}]` : ''}`);
      case 'text_final': return e.text ? el('div', 'msg assistant', e.text) : null;
      case 'tool': return el('div', `line tool ${e.status || ''}`, `${e.name || 'Tool'}${e.input ? `: ${String(e.input).slice(0, 200)}` : ''} — ${e.status || ''}`);
      case 'approval': return approvalCard(e);
      case 'turn_end': return el('div', `line ${e.ok === false ? 'failed' : ''}`, e.ok === false ? `Turn failed: ${e.error || 'unknown error'}` : 'Finished.');
      case 'error': return el('div', 'line error', e.message || 'Error');
      case 'info': return el('div', 'line', e.text || '');
      default: return null;
    }
  }
  function approvalCard(e) {
    const card = el('div', 'card'); card.dataset.request = e.requestId;
    card.setAttribute('role', 'group'); card.setAttribute('aria-label', e.title || 'Approval needed');
    card.append(el('h3', '', e.title || 'Approval needed'));
    if (e.detail) card.append(el('pre', '', e.detail));
    const row = el('div', 'row');
    const allow = el('button', 'btn ok', 'Allow'); allow.type = 'button';
    const deny = el('button', 'btn danger', 'Deny'); deny.type = 'button';
    const decide = async yes => {
      allow.disabled = deny.disabled = true; showError('');
      try { await api(`/api/sessions/${encodeURIComponent(e.session)}/approve`, {method: 'POST', body: {requestId: e.requestId, allow: yes}}); }
      catch (error) { showError(error.message); allow.disabled = deny.disabled = false; }
    };
    allow.addEventListener('click', () => decide(true)); deny.addEventListener('click', () => decide(false));
    row.append(allow, deny); card.append(row);
    return card;
  }
  function resolveCard(e) {
    const card = [...$('log').querySelectorAll('.card')].find(c => c.dataset.request === String(e.requestId));
    if (!card) return;
    card.classList.add('done');
    const row = card.querySelector('.row'); if (row) row.replaceWith(el('p', 'line', `Answered: ${e.decision || 'done'}`));
  }
  function renderEvent(e, live) {
    const log = $('log');
    if (e.kind === 'approval_resolved') { resolveCard(e); return; }
    if (e.kind === 'tool' && e.id) {
      const existing = [...log.querySelectorAll('.tool')].find(n => n.dataset.tool === String(e.id));
      const node = eventNode(e); node.dataset.tool = e.id;
      if (existing) { existing.replaceWith(node); return; }
      log.append(node);
    } else {
      const node = eventNode(e);
      if (!node) return;
      log.append(node);
    }
    if (live) {
      const nearBottom = window.innerHeight + window.scrollY >= document.body.scrollHeight - 200;
      if (nearBottom) window.scrollTo(0, document.body.scrollHeight);
    }
  }
  function renderSession() {
    const log = $('log'); log.textContent = '';
    const list = state.events.get(state.current) || [];
    const resolved = new Set(list.filter(e => e.kind === 'approval_resolved').map(e => String(e.requestId)));
    for (const e of list) { renderEvent(e, false); if (e.kind === 'approval' && resolved.has(String(e.requestId))) resolveCard({requestId: e.requestId, decision: list.find(x => x.kind === 'approval_resolved' && String(x.requestId) === String(e.requestId))?.decision}); }
    renderDraft(); renderHeader();
    window.scrollTo(0, document.body.scrollHeight);
  }

  // ---------------------------------------------------------- navigation --
  function showList() {
    state.current = null;
    $('pair-view').hidden = true; $('list-view').hidden = false; $('session-view').hidden = true; $('composer').hidden = true; $('back').hidden = true;
    renderHeader(); renderList();
    if (location.hash) history.replaceState(null, '', location.pathname);
  }
  async function openSession(id) {
    state.current = id;
    $('list-view').hidden = true; $('session-view').hidden = false; $('composer').hidden = false; $('back').hidden = false;
    history.pushState({session: id}, '', `#s=${encodeURIComponent(id)}`);
    try {
      const data = await api(`/api/sessions/${encodeURIComponent(id)}/events?after=0`);
      for (const e of data.events || []) if (!sessionEvents(id).some(x => x.seq === e.seq)) sessionEvents(id).push(e);
      sessionEvents(id).sort((a, b) => a.seq - b.seq);
    } catch (error) { showError(error.message); }
    renderSession();
    $('back').focus();
  }

  // ------------------------------------------------------------- photo --
  async function loadPhoto(file) {
    if (!file || !/^image\//.test(file.type)) throw new Error('Choose an image.');
    const url = URL.createObjectURL(file);
    try {
      const img = await new Promise((resolve, reject) => { const i = new Image(); i.onload = () => resolve(i); i.onerror = () => reject(new Error('That photo could not be read.')); i.src = url; });
      const scale = Math.min(1, MAX_EDGE / Math.max(img.naturalWidth, img.naturalHeight));
      const canvas = document.createElement('canvas');
      canvas.width = Math.round(img.naturalWidth * scale); canvas.height = Math.round(img.naturalHeight * scale);
      canvas.getContext('2d').drawImage(img, 0, 0, canvas.width, canvas.height);
      let quality = 0.85, data = canvas.toDataURL('image/jpeg', quality);
      while (data.length * 0.75 > MAX_BYTES && quality > 0.4) { quality -= 0.15; data = canvas.toDataURL('image/jpeg', quality); }
      if (data.length * 0.75 > MAX_BYTES) throw new Error('That photo is too large.');
      return data;
    } finally { URL.revokeObjectURL(url); }
  }
  function setPhoto(data) {
    state.photo = data;
    $('attach-preview').hidden = !data;
    $('attach-img').src = data || '';
  }

  // ------------------------------------------------------------ wiring --
  $('back').addEventListener('click', () => history.back());
  window.addEventListener('popstate', () => { if (!/^#s=/.test(location.hash)) showList(); });
  $('photo').addEventListener('change', async ev => {
    showError('');
    try { setPhoto(await loadPhoto(ev.target.files[0])); } catch (error) { showError(error.message); }
    ev.target.value = '';
  });
  $('attach-remove').addEventListener('click', () => { setPhoto(null); $('text').focus(); });
  $('composer').addEventListener('submit', async ev => {
    ev.preventDefault(); showError('');
    const text = $('text').value;
    if (!text.trim() && !state.photo) { showError('Enter a message.'); return; }
    const send = $('send'); send.disabled = true;
    try {
      const body = {text}; if (state.photo) body.image = state.photo;
      await api(`/api/sessions/${encodeURIComponent(state.current)}/send`, {method: 'POST', body});
      $('text').value = ''; setPhoto(null);
    } catch (error) { showError(error.message); }
    finally { send.disabled = false; }
  });
  $('text').addEventListener('keydown', ev => { if (ev.key === 'Enter' && (ev.ctrlKey || ev.metaKey)) { ev.preventDefault(); $('composer').requestSubmit(); } });
  $('stop').addEventListener('click', async () => {
    showError('');
    try { await api(`/api/sessions/${encodeURIComponent(state.current)}/stop`, {method: 'POST', body: {}}); } catch (error) { showError(error.message); }
  });

  async function boot() {
    await pairFromHash();
    try {
      const data = await api('/api/sessions');
      state.sessions = data.sessions || [];
      showList();
      connect();
    } catch {}
  }
  boot();
})();
