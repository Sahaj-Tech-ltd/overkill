'use strict';
// "Code search & docs" panel for the team view. Builds its own <dialog> so
// team.js only needs one palette entry: window.CodeIntelUI.open().
// Talks to the main process through window.overkill.codeintel.* (see
// codeintel-panel.cjs).
(() => {
  const api = () => window.overkill?.codeintel;
  const h = (tag, props = {}, ...kids) => {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(props || {})) {
      if (v === undefined || v === null || v === false) continue;
      if (k === 'text') node.textContent = v;
      else if (k === 'class') node.className = v;
      else if (k.startsWith('on')) node.addEventListener(k.slice(2), v);
      else node.setAttribute(k, v === true ? '' : String(v));
    }
    for (const kid of kids.flat()) if (kid !== null && kid !== undefined && kid !== false) node.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
    return node;
  };
  const clean = error => String(error?.message || error).replace(/^Error invoking remote method '[^']+': (Error: )?/, '');

  const CSS = `
  #ci-panel { width: min(1100px, 95vw); max-width: 1100px; height: min(820px, 90vh); display: none; flex-direction: column; gap: 8px; background: #1c1c1c; border: 1px solid #383838; color: #ececec; padding: 14px 16px; }
  #ci-panel[open] { display: flex; }
  #ci-panel h2 { margin: 0; font-size: 15px; }
  #ci-panel .ci-head { display: flex; align-items: center; gap: 10px; }
  #ci-panel .ci-tabs { display: flex; gap: 4px; margin-left: 12px; }
  #ci-panel .ci-tabs button[aria-selected="true"] { background: #2f2f2f; border-color: #555; }
  #ci-panel .ci-status { margin-left: auto; font-size: 12px; color: #a3a3a3; }
  #ci-panel form { display: flex; gap: 6px; }
  #ci-panel input[type=search], #ci-panel input[type=text] { flex: 1; min-width: 0; font-family: ui-monospace, Consolas, monospace; font-size: 13px; padding: 6px 8px; background: #141414; color: #ececec; border: 1px solid #383838; border-radius: 6px; }
  #ci-panel .ci-body { flex: 1; min-height: 0; display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); gap: 10px; }
  #ci-panel .ci-list, #ci-panel .ci-preview { overflow: auto; border: 1px solid #2c2c2c; border-radius: 6px; background: #161616; }
  #ci-panel .ci-list ul { list-style: none; margin: 0; padding: 0; }
  #ci-panel .ci-list li { padding: 4px 8px; border-bottom: 1px solid #222; cursor: pointer; font-family: ui-monospace, Consolas, monospace; font-size: 12px; }
  #ci-panel .ci-list li:hover, #ci-panel .ci-list li[aria-selected="true"] { background: #262626; }
  #ci-panel .ci-loc { color: #8ab4f8; }
  #ci-panel .ci-def { display: inline-block; margin: 0 6px; padding: 0 5px; border-radius: 4px; background: #2d3b2d; color: #9fd49f; font-size: 11px; }
  #ci-panel .ci-group { padding: 6px 8px 2px; color: #a3a3a3; font-size: 11px; text-transform: uppercase; letter-spacing: .04em; cursor: default; }
  #ci-panel .ci-text { display: block; color: #d4d4d4; white-space: pre; overflow: hidden; text-overflow: ellipsis; }
  #ci-panel .ci-preview pre { margin: 0; padding: 8px; font-size: 12px; white-space: pre; }
  #ci-panel .ci-preview .ci-actions { position: sticky; top: 0; display: flex; gap: 6px; padding: 6px 8px; background: #1a1a1a; border-bottom: 1px solid #2c2c2c; flex-wrap: wrap; align-items: center; }
  #ci-panel .ci-note { padding: 8px; color: #a3a3a3; font-size: 12px; }
  #ci-panel .ci-error { color: #f28b82; font-size: 12px; min-height: 1em; margin: 0; }
  #ci-panel .ci-hl { background: #4a3d12; }
  `;

  let dialog, els, tab = 'code', selected = null, results = [], back = null, libs = [];

  function build() {
    document.head.append(h('style', {text: CSS}));
    els = {};
    els.status = h('span', {class: 'ci-status', 'aria-live': 'polite'});
    els.reindex = h('button', {type: 'button', title: 'Update the index (only changed files are read)', onclick: () => reindex(false)}, 'Reindex');
    els.tabCode = h('button', {type: 'button', role: 'tab', 'aria-selected': 'true', onclick: () => setTab('code')}, 'Code');
    els.tabDocs = h('button', {type: 'button', role: 'tab', 'aria-selected': 'false', onclick: () => setTab('docs')}, 'Docs');
    els.query = h('input', {type: 'search', id: 'ci-query', placeholder: 'Search code: NewRegistry · lang:go file:internal/api /func \\w+Handler/ · type:symbol Engine', autocomplete: 'off', spellcheck: 'false', maxlength: '2000', 'aria-label': 'Search'});
    els.all = h('input', {type: 'checkbox', id: 'ci-all'});
    els.form = h('form', {onsubmit: event => { event.preventDefault(); submit(); }}, els.query,
      h('label', {class: 'gw-bool', title: 'Search every registered repository'}, els.all, ' All repos'),
      h('button', {type: 'submit', class: 'accent'}, 'Search'));
    els.list = h('div', {class: 'ci-list', role: 'listbox', 'aria-label': 'Results'});
    els.preview = h('div', {class: 'ci-preview', 'aria-label': 'Preview'});
    els.error = h('p', {class: 'ci-error', role: 'alert'});
    dialog = h('dialog', {id: 'ci-panel', 'aria-labelledby': 'ci-title'},
      h('div', {class: 'ci-head'}, h('h2', {id: 'ci-title'}, 'Code search & docs'), h('div', {class: 'ci-tabs', role: 'tablist'}, els.tabCode, els.tabDocs), els.status, els.reindex,
        h('button', {type: 'button', 'aria-label': 'Close', onclick: close}, 'Close')),
      els.form, els.error, h('div', {class: 'ci-body'}, els.list, els.preview));
    dialog.addEventListener('cancel', event => { event.preventDefault(); close(); });
    document.body.append(dialog);
  }

  function setTab(next) {
    tab = next;
    els.tabCode.setAttribute('aria-selected', String(tab === 'code'));
    els.tabDocs.setAttribute('aria-selected', String(tab === 'docs'));
    els.all.parentElement.hidden = tab !== 'code';
    els.query.placeholder = tab === 'code'
      ? 'Search code: NewRegistry · lang:go file:internal/api /func \\w+Handler/ · type:symbol Engine'
      : 'Library name (cobra, react, this repo) — then ask a question about it';
    els.query.value = '';
    results = []; selected = null; libs = [];
    els.list.replaceChildren(h('p', {class: 'ci-note', text: tab === 'code' ? 'Definitions rank first. Click a result to preview it, then jump to its definition, references or callers.' : 'Find a library from the workspace or its installed dependencies, then ask what you need. Answers are TITLE / DESCRIPTION / CODE snippets cut to a token budget.'}));
    els.preview.replaceChildren();
    els.query.focus();
  }

  const error = message => { els.error.textContent = message || ''; };

  async function paintStatus() {
    try {
      const st = await api().status();
      const r = st.current;
      if (!st.workspace) els.status.textContent = 'No workspace chosen';
      else if (!r || !r.indexed) els.status.textContent = 'Not indexed yet (built on first search)';
      else {
        const scip = r.scip ? ` · SCIP ${r.scip.occurrences} occurrences` : ' · search-based navigation';
        els.status.textContent = `${r.name}: ${r.files} files, ${r.symbols} symbols · built ${new Date(r.built).toLocaleString()}${scip}`;
      }
    } catch (e) { els.status.textContent = clean(e); }
  }

  async function reindex(force) {
    els.reindex.disabled = true; els.status.textContent = 'Indexing…'; error('');
    try {
      const r = await api().reindex({force});
      const s = r.index || {};
      els.status.textContent = `Indexed ${s.files} files (${s.read} read, ${s.reused} reused) in ${s.build_ms} ms`;
      setTimeout(paintStatus, 1500);
    } catch (e) { error(clean(e)); paintStatus(); }
    finally { els.reindex.disabled = false; }
  }

  function submit() {
    error('');
    const q = els.query.value.trim();
    if (!q) return;
    if (tab === 'code') return runSearch(q);
    if (libs.length && els.query.dataset.mode === 'ask') return askDocs(q);
    return findLibs(q);
  }

  function row(item, i, content) {
    const li = h('li', {role: 'option', 'aria-selected': 'false', tabindex: '-1', onclick: () => pick(i)}, ...content);
    item.node = li;
    return li;
  }

  async function runSearch(q) {
    els.list.replaceChildren(h('p', {class: 'ci-note', text: 'Searching…'}));
    try {
      const res = await api().search({query: q, all: els.all.checked});
      results = res.matches || [];
      const head = h('p', {class: 'ci-note', text: `${results.length} match(es) in ${res.files} file(s), ${res.duration_ms} ms${res.indexed ? '' : ' (unindexed scan)'}${res.truncated ? ', more not shown' : ''}`});
      const multi = (res.repos || []).length > 1;
      els.list.replaceChildren(head, h('ul', {}, results.map((m, i) => row(m, i, [
        h('span', {class: 'ci-loc', text: `${multi ? m.repo + ':' : ''}${m.path}${m.line ? ':' + m.line : ''}`}),
        m.symbol ? h('span', {class: 'ci-def', text: `def ${m.symbol.kind}`}) : null,
        m.line ? h('span', {class: 'ci-text', text: m.text || ''}) : h('span', {class: 'ci-text', text: '(path match)'}),
      ]))));
      if (results.length) pick(0);
      else els.preview.replaceChildren();
      paintStatus();
    } catch (e) { error(clean(e)); els.list.replaceChildren(); }
  }

  async function pick(i) {
    if (selected !== null && results[selected]?.node) results[selected].node.setAttribute('aria-selected', 'false');
    selected = i;
    const m = results[i];
    if (!m) return;
    m.node?.setAttribute('aria-selected', 'true');
    if (m.libraryId) return;
    const line = m.line || 1;
    const symbol = m.symbol ? (m.symbol.container ? `${m.symbol.container}.${m.symbol.name}` : m.symbol.name) : (m.symbolName || '');
    const actions = h('div', {class: 'ci-actions'}, h('strong', {text: `${m.path}:${line}`}));
    const target = symbol || (m.line ? `${m.path}:${m.line}:${m.column || 1}` : '');
    if (target) {
      for (const [label, kind] of [['Definition', 'symbol'], ['References', 'refs'], ['Callers', 'callers']]) actions.append(h('button', {type: 'button', onclick: () => navigate(kind, target)}, label));
    }
    els.preview.replaceChildren(actions, h('pre', {text: 'Loading…'}));
    if (m.repo && results.some(r => r.repo && r.repo !== m.repo) && m.repo !== results[0].repo) {
      els.preview.lastChild.textContent = 'Preview is available for the workspace repository only.';
      return;
    }
    try {
      const start = Math.max(1, line - 12);
      const sl = await api().slice({path: m.path, start, end: start + 60});
      const pre = h('pre');
      for (const ln of String(sl.text).split('\n')) {
        const n = Number((/^\s*(\d+)\|/.exec(ln) || [])[1]);
        pre.append(n === line ? h('span', {class: 'ci-hl', text: ln + '\n'}) : document.createTextNode(ln + '\n'));
      }
      els.preview.replaceChildren(actions, pre);
    } catch (e) { els.preview.lastChild.textContent = clean(e); }
  }

  async function navigate(kind, target) {
    error('');
    els.list.replaceChildren(h('p', {class: 'ci-note', text: 'Looking up…'}));
    try {
      const res = await api()[kind]({symbol: target});
      const mode = {scip: 'precise (SCIP)', search: 'search-based', 'scip+search': 'precise where indexed'}[res.mode] || res.mode;
      const label = {symbol: 'Definitions of', refs: 'References to', callers: 'Callers of'}[kind];
      results = (res.locations || []).map(l => ({repo: l.repo, path: l.path, line: l.line, column: l.col, text: l.text || l.sig, caller: l.caller, symbolName: kind === 'symbol' ? res.name : '', kind: l.kind}));
      const items = [];
      let lastGroup = '';
      results.forEach((m, i) => {
        if (kind === 'callers') {
          const g = `${m.repo}:${m.path} · ${m.caller || '(top level)'}`;
          if (g !== lastGroup) { items.push(h('li', {class: 'ci-group', text: g})); lastGroup = g; }
        }
        items.push(row(m, i, [h('span', {class: 'ci-loc', text: `${m.repo ? m.repo + ':' : ''}${m.path}:${m.line}`}), m.kind ? h('span', {class: 'ci-def', text: m.kind}) : null, h('span', {class: 'ci-text', text: m.text || ''})]));
      });
      els.list.replaceChildren(h('p', {class: 'ci-note', text: `${label} ${res.name}: ${results.length} location(s), ${mode}${res.truncated ? ', more not shown' : ''}${res.note ? '. ' + res.note : ''}`}), h('ul', {}, items));
      if (results.length) pick(0);
    } catch (e) { error(clean(e)); els.list.replaceChildren(); }
  }

  async function findLibs(name) {
    els.list.replaceChildren(h('p', {class: 'ci-note', text: 'Finding libraries…'}));
    try {
      libs = await api().docsResolve({name});
      results = libs.map(l => ({libraryId: l.id, lib: l}));
      els.list.replaceChildren(h('p', {class: 'ci-note', text: libs.length ? 'Pick a library, then type your question above.' : `No local library matches “${name}”.`}),
        h('ul', {}, results.map((r, i) => row(r, i, [h('span', {class: 'ci-loc', text: r.lib.id}), h('span', {class: 'ci-def', text: r.lib.version || r.lib.kind}), h('span', {class: 'ci-text', text: r.lib.description || ''})]))));
      for (const [i, r] of results.entries()) r.node.addEventListener('click', () => chooseLib(i));
      if (results.length) chooseLib(0);
    } catch (e) { error(clean(e)); els.list.replaceChildren(); }
  }

  function chooseLib(i) {
    const r = results[i];
    if (!r) return;
    for (const x of results) x.node?.setAttribute('aria-selected', String(x === r));
    els.query.dataset.mode = 'ask';
    els.query.dataset.library = r.libraryId;
    els.query.value = '';
    els.query.placeholder = `Ask about ${r.libraryId}… (clear the box and press Enter to pick another library)`;
    els.preview.replaceChildren(h('p', {class: 'ci-note', text: `${r.lib.id}${r.lib.version ? ' @ ' + r.lib.version : ''}${r.lib.snippets ? ` · ${r.lib.snippets} snippets` : ''}`}));
    els.query.focus();
  }

  async function askDocs(q) {
    const id = els.query.dataset.library;
    els.preview.replaceChildren(h('p', {class: 'ci-note', text: 'Ranking snippets…'}));
    try {
      const res = await api().docsQuery({libraryId: id, query: q});
      els.preview.replaceChildren(h('div', {class: 'ci-actions'}, h('strong', {text: `${id} · ${res.ranking} · ${res.tokens_used} tokens`}),
        h('button', {type: 'button', onclick: () => window.overkill?.copyText?.(res.text)}, 'Copy')), h('pre', {text: res.text || 'Nothing matched.'}));
    } catch (e) { error(clean(e)); }
  }

  function open() {
    if (!api()) return;
    if (!dialog) { build(); setTab('code'); }
    back = document.activeElement;
    error('');
    dialog.showModal();
    els.query.focus();
    paintStatus();
  }

  function close() {
    dialog.close();
    if (back?.isConnected) back.focus();
  }

  els = null;
  window.CodeIntelUI = Object.freeze({open});
  const wire = () => document.getElementById('team-codeintel-open')?.addEventListener('click', open);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', wire); else wire();
  // An empty query in docs mode returns to library search.
  document.addEventListener('input', event => {
    if (event.target?.id === 'ci-query' && !event.target.value) { delete event.target.dataset.mode; }
  });
})();
