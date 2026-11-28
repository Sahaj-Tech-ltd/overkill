'use strict';
// "Git graph & history": the commit graph with branches, tags, stashes and
// worktrees; commit details with explain, cherry-pick, revert, branch, tag,
// reset and patch; blame and file/line history; branches and worktrees tied
// to agent sessions; stashes; a visual interactive rebase; the PR inbox;
// patches; and undo of the last Git action. Talks to window.overkill.gitx
// (git-ipc.cjs). It builds its own dialog and adds its entry points to the
// team view's sidebar and Source control dialog without changing team.js.
(() => {
  const api = window.overkill?.gitx;
  if (!api) return;
  const hubApi = window.overkill.hub;
  const $ = id => document.getElementById(id);
  const el = (tag, props = {}, ...children) => {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(props)) {
      if (v === undefined || v === null || v === false) continue;
      if (k === 'text') node.textContent = v;
      else if (k === 'class') node.className = v;
      else if (k.startsWith('on')) node.addEventListener(k.slice(2), v);
      else node.setAttribute(k, v === true ? '' : String(v));
    }
    for (const c of children.flat()) if (c !== null && c !== undefined && c !== false) node.append(c.nodeType ? c : document.createTextNode(String(c)));
    return node;
  };
  // Like replaceChildren/append, but skips null and false so optional parts
  // can be written inline (the DOM would print them as text).
  const kids = list => list.flat().filter(c => c !== null && c !== undefined && c !== false);
  const fill = (node, ...list) => node.replaceChildren(...kids(list));
  const put = (node, ...list) => node.append(...kids(list));
  const svg = (tag, attrs = {}) => { const n = document.createElementNS('http://www.w3.org/2000/svg', tag); for (const [k, v] of Object.entries(attrs)) n.setAttribute(k, String(v)); return n; };
  const clean = e => String(e?.message || e || '').replace(/^Error invoking remote method '[^']+': (?:Error: )?/, '');
  const ago = secs => {
    if (!secs) return '';
    const s = Math.max(0, Date.now() / 1000 - secs);
    for (const [n, u] of [[31536000, 'year'], [2592000, 'month'], [604800, 'week'], [86400, 'day'], [3600, 'hour'], [60, 'minute']]) if (s >= n) { const k = Math.floor(s / n); return `${k} ${u}${k === 1 ? '' : 's'} ago`; }
    return 'just now';
  };
  const when = secs => secs ? new Date(secs * 1000).toLocaleString() : '';
  const LANES = 8, ROW = 26, COL = 14;

  // ------------------------------------------------------------ dialog --
  const TABS = [['graph', 'Graph'], ['file', 'File history'], ['branches', 'Branches & worktrees'], ['stashes', 'Stashes'], ['rebase', 'Rebase'], ['inbox', 'PR inbox'], ['patches', 'Patches']];
  const dialog = el('dialog', {id: 'gitx', class: 'wide-dialog gitx-dialog', 'aria-labelledby': 'gitx-title'});
  const scopeSel = el('select', {id: 'gitx-scope', 'aria-label': 'Worktree'});
  const undoBtn = el('button', {type: 'button', class: 'subtle', id: 'gitx-undo', disabled: true, text: 'Undo'});
  const errorBox = el('p', {class: 'dialog-error', role: 'alert', hidden: true});
  const statusBox = el('p', {class: 'gitx-status', role: 'status', 'aria-live': 'polite'});
  const tabBar = el('div', {class: 'mem-tabs gitx-tabs', role: 'tablist', 'aria-label': 'Git views'});
  const panels = {};
  for (const [key, label] of TABS) {
    tabBar.append(el('button', {type: 'button', role: 'tab', id: `gitx-tab-${key}`, 'aria-controls': `gitx-panel-${key}`, 'aria-selected': 'false', text: label, onclick: () => showTab(key)}));
    panels[key] = el('div', {id: `gitx-panel-${key}`, class: 'gitx-panel', role: 'tabpanel', 'aria-labelledby': `gitx-tab-${key}`, hidden: true});
  }
  put(dialog, 
    el('div', {class: 'git-head'}, el('h2', {id: 'gitx-title', text: 'Git graph & history'}), el('span', {id: 'gitx-branch', class: 'git-branch'}), el('span', {class: 'spacer'}),
      el('label', {class: 'sr-only', for: 'gitx-scope', text: 'Worktree'}), scopeSel, undoBtn,
      el('button', {type: 'button', class: 'subtle', text: 'Refresh', onclick: () => refresh()})),
    tabBar, ...Object.values(panels), errorBox, statusBox,
    el('div', {class: 'dialog-actions'}, el('span', {class: 'spacer'}), el('button', {type: 'button', text: 'Close', onclick: () => dialog.close()})),
  );
  document.body.append(dialog);

  let tab = 'graph', scope = '';
  const input = (extra = {}) => ({...(scope ? {worktree: scope} : {}), ...extra});
  const say = text => { statusBox.textContent = text || ''; };
  const fail = e => { errorBox.textContent = e ? clean(e) : ''; errorBox.hidden = !e; };
  async function busy(button, label, fn) {
    const old = button?.textContent;
    if (button) { button.disabled = true; button.textContent = label; }
    fail('');
    try { return await fn(); } catch (e) { fail(e); return undefined; } finally { if (button) { button.disabled = false; button.textContent = old; } }
  }
  const btn = (text, fn, extra = {}) => el('button', {type: 'button', class: 'subtle', text, ...extra, onclick: event => busy(event.currentTarget, `${text}…`, () => fn(event))});

  function showTab(key) {
    tab = key;
    for (const [k] of TABS) { $(`gitx-tab-${k}`).setAttribute('aria-selected', String(k === key)); panels[k].hidden = k !== key; }
    return load(key);
  }
  async function open(opts = {}) {
    fail(''); say('');
    if (!dialog.open) dialog.showModal();
    await loadScopes();
    if (opts.file) { fileState.path = opts.file; fileState.mode = opts.mode || 'blame'; }
    await showTab(opts.file ? 'file' : opts.tab || tab);
  }
  async function refresh() { await loadScopes(); await load(tab); }
  function load(key) {
    const fn = {graph: loadGraph, file: () => (fileState.path ? openFile(fileState.path, fileState.mode, fileState.range) : paintFilePicker()), branches: loadBranches, stashes: loadStashes, rebase: paintRebaseStart, inbox: loadInbox, patches: loadPatches}[key];
    return Promise.resolve(fn?.()).then(() => loadUndo()).catch(fail);
  }
  async function loadScopes() {
    const list = await api.worktrees({}).catch(() => null);
    const keep = scope;
    fill(scopeSel, el('option', {value: '', text: 'Workspace'}), ...(list?.worktrees || []).filter(w => !w.current && !w.missing && !w.bare).map(w => el('option', {value: w.path, text: `${w.branch || '(detached)'} · ${w.path.split(/[\\/]/).pop()}`})));
    scopeSel.value = [...scopeSel.options].some(o => o.value === keep) ? keep : '';
    scope = scopeSel.value;
    scopeSel.hidden = scopeSel.options.length < 2;
  }
  scopeSel.addEventListener('change', () => { scope = scopeSel.value; fileState.path = ''; load(tab); });

  // -------------------------------------------------------------- undo --
  let lastAction = null;
  async function loadUndo() {
    lastAction = await api.lastAction(input()).catch(() => null);
    undoBtn.disabled = !lastAction?.available;
    undoBtn.title = lastAction?.available ? `${lastAction.undo}. Last action: ${lastAction.description}` : (lastAction?.reason || 'Nothing to undo');
    undoBtn.textContent = lastAction?.available ? `Undo ${lastAction.kind}` : 'Undo';
  }
  undoBtn.addEventListener('click', () => busy(undoBtn, 'Undoing…', async () => {
    const a = lastAction;
    if (!a?.available) return;
    const list = a.commits?.length ? `\n\nCommits affected:\n${a.commits.slice(0, 10).join('\n')}` : '';
    if (!window.confirm(`${a.undo}?\n\nLast action: ${a.description}${list}\n\nUndo again to redo.`)) return;
    const r = await api.undo(input({expect: a.expect}));
    say(`Undid the ${r.undone}.`);
    await load(tab);
  }));

  // ------------------------------------------------------------- graph --
  const graphList = el('ol', {class: 'gitx-graph', 'aria-label': 'Commits', tabindex: '0'});
  const details = el('section', {class: 'gitx-details', 'aria-label': 'Commit details'});
  const graphTools = el('div', {class: 'gitx-toolbar'});
  panels.graph.append(graphTools, el('div', {class: 'gitx-split'}, graphList, details));
  let graphData = null, graphLimit = 300, selectedHash = '', graphAll = true;
  const accountsCache = {list: null};
  async function accounts() {
    if (!accountsCache.list) accountsCache.list = await hubApi?.accounts?.().catch(() => []) || [];
    return accountsCache.list;
  }
  const accountSelect = async id => {
    const list = await accounts();
    return el('select', {id, class: 'gitx-account', 'aria-label': 'Account'}, ...list.map(a => el('option', {value: a.name, text: `${a.name} (${a.provider})`})));
  };

  async function loadGraph() {
    fill(graphTools, 
      el('label', {class: 'gitx-check'}, el('input', {type: 'checkbox', id: 'gitx-all', checked: graphAll || undefined}), ' All branches'),
      btn('Explain this branch', async () => { const r = await api.explainBranch(input()); showText(`What ${r.branch || 'this branch'} does (vs ${r.base}) · by ${r.account}`, r.text); }),
      el('span', {class: 'spacer'}),
    );
    $('gitx-all').addEventListener('change', event => { graphAll = event.currentTarget.checked; loadGraph().catch(fail); });
    graphData = await api.graph(input({limit: graphLimit, all: graphAll}));
    $('gitx-branch').textContent = graphData.head.detached ? `detached ${graphData.head.hash.slice(0, 7)}` : graphData.head.branch;
    if (graphData.busy) say(`A ${graphData.busy} is in progress in this checkout.`);
    paintGraph();
    if (!graphData.commits.length) { fill(details, el('p', {class: 'side-empty', text: 'No commits yet.'})); return; }
    if (!selectedHash || !graphData.commits.some(c => c.hash === selectedHash)) selectedHash = graphData.commits[0].hash;
    await selectCommit(selectedHash, false);
  }
  function laneClass(i) { return `lane lane-${i % LANES}`; }
  function rowGraph(c, width) {
    const w = Math.max(1, width) * COL + 6, mid = ROW / 2, x = i => 3 + i * COL + COL / 2;
    const s = svg('svg', {width: w, height: ROW, viewBox: `0 0 ${w} ${ROW}`, class: 'gitx-lanes', 'aria-hidden': 'true'});
    for (const i of c.pass) s.append(svg('line', {x1: x(i), y1: 0, x2: x(i), y2: ROW, class: laneClass(i)}));
    for (const i of c.into) s.append(svg('path', {d: `M${x(i)} 0 C${x(i)} ${mid / 2}, ${x(c.col)} ${mid / 2}, ${x(c.col)} ${mid}`, class: laneClass(i)}));
    c.out.forEach(i => s.append(svg('path', {d: `M${x(c.col)} ${mid} C${x(c.col)} ${mid + mid / 2}, ${x(i)} ${mid + mid / 2}, ${x(i)} ${ROW}`, class: laneClass(i)})));
    s.append(svg('circle', {cx: x(c.col), cy: mid, r: c.parents.length > 1 ? 3.5 : 4.5, class: `node lane-${c.col % LANES}${c.hash === graphData.head.hash ? ' head' : ''}`}));
    return s;
  }
  function refBadge(r) {
    const label = r.type === 'worktree' ? `⧉ ${r.name}` : r.type === 'stash' ? r.name : r.type === 'tag' ? `◆ ${r.name}` : r.name;
    return el('span', {class: `gitx-ref ref-${r.type}${r.current ? ' current' : ''}`, title: r.type === 'worktree' ? `Worktree ${r.path}` : `${r.type} ${r.name}`, text: label});
  }
  function paintGraph() {
    const width = Math.min(graphData.width, 24);
    fill(graphList, ...graphData.commits.map(c => el('li', {class: `gitx-row${c.hash === selectedHash ? ' selected' : ''}`, 'data-hash': c.hash, 'aria-selected': String(c.hash === selectedHash), onclick: () => selectCommit(c.hash)},
      rowGraph(c, width),
      el('span', {class: 'gitx-refs'}, ...c.refs.filter(r => r.type !== 'head').map(refBadge)),
      el('span', {class: 'gitx-subject', text: c.subject, title: c.subject}),
      el('span', {class: 'gitx-author', text: c.author, title: c.email}),
      el('span', {class: 'git-when', text: ago(c.time), title: when(c.time)}))));
    if (graphData.truncated) put(graphList, el('li', {class: 'gitx-more'}, btn('Show more', async () => { graphLimit = Math.min(2000, graphLimit * 2); await loadGraph(); }, {disabled: graphLimit >= 2000 || undefined})));
  }
  graphList.addEventListener('keydown', event => {
    if (!graphData?.commits.length || !['ArrowDown', 'ArrowUp'].includes(event.key)) return;
    event.preventDefault();
    const i = graphData.commits.findIndex(c => c.hash === selectedHash);
    const next = graphData.commits[Math.max(0, Math.min(graphData.commits.length - 1, i + (event.key === 'ArrowDown' ? 1 : -1)))];
    selectCommit(next.hash).then(() => graphList.querySelector('.selected')?.scrollIntoView({block: 'nearest'}));
  });
  async function selectCommit(hash, repaint = true) {
    selectedHash = hash;
    if (repaint) for (const li of graphList.querySelectorAll('.gitx-row')) { const on = li.dataset.hash === hash; li.classList.toggle('selected', on); li.setAttribute('aria-selected', String(on)); }
    await showCommit(hash, details);
  }

  // Commit details, used by the graph and the file views.
  async function showCommit(hash, box) {
    fill(box, el('p', {class: 'diff-loading', text: 'Loading…'}));
    let c;
    try { c = await api.show(input({hash})); } catch (e) { fill(box, el('p', {class: 'dialog-error', text: clean(e)})); return; }
    const prLine = el('p', {class: 'gitx-pr-line'});
    const fileList = el('ul', {class: 'git-files gitx-files'});
    const patchBox = el('div', {class: 'git-diff gitx-patch', hidden: true});
    put(fileList, ...c.files.map(f => el('li', {},
      el('span', {class: 'change-badge', 'data-status': {A: 'added', D: 'deleted', R: 'renamed'}[f.status] || 'modified', text: f.status}),
      el('button', {type: 'button', class: 'change-file', text: f.from ? `${f.from} → ${f.path}` : f.path, title: `Show the change to ${f.path}`, onclick: () => showFilePatch(patchBox, c.patch, f.path)}),
      el('span', {class: 'gitx-num', text: f.added === null ? 'bin' : `+${f.added} −${f.deleted}`}),
      f.status !== 'D' ? el('button', {type: 'button', class: 'subtle gitx-mini', text: 'Blame', onclick: () => open({tab: 'file', file: f.path, mode: 'blame'})}) : null,
      el('button', {type: 'button', class: 'subtle gitx-mini', text: 'History', onclick: () => open({tab: 'file', file: f.path, mode: 'history'})}))));
    const actions = el('div', {class: 'gitx-actions'},
      btn('Explain', async () => { const r = await api.explainCommit(input({hash: c.hash})); showText(`${c.short} explained by ${r.account}`, r.text, box); }),
      btn('Cherry-pick', async () => { if (!window.confirm(`Apply ${c.short} "${c.subject}" on top of the current branch?`)) return; const r = await api.cherryPick(input({hashes: [c.hash]})); say(`Cherry-picked; now at ${r.head}.`); await loadGraph(); }),
      btn('Revert', async () => { if (!window.confirm(`Make a new commit that undoes ${c.short} "${c.subject}"?`)) return; const r = await api.revert(input({hash: c.hash})); say(`Reverted; now at ${r.head}.`); await loadGraph(); }),
      btn('New branch here', async () => { const name = await ask('Name the new branch', ''); if (!name) return; await api.createBranch(input({name, at: c.hash, checkout: window.confirm(`Switch to ${name} now?`)})); say(`Created ${name}.`); await loadGraph(); }),
      btn('Tag', async () => { const name = await ask('Tag name', ''); if (!name) return; await api.createTag(input({name, at: c.hash})); say(`Tagged ${c.short} as ${name}.`); await loadGraph(); }),
      btn('Reset branch here', async () => {
        const mode = await ask('Reset the current branch to this commit. Mode: keep (safe: keeps uncommitted work, refuses if it would be lost), soft (keep changes staged) or mixed (keep changes unstaged)', 'keep');
        if (!mode) return;
        await api.reset(input({to: c.hash, mode: mode.trim().toLowerCase()})); say(`Reset to ${c.short}. Undo puts it back.`); await loadGraph();
      }),
      btn('Make patch', async () => { const r = await api.patchCreate(input({source: 'commit', hash: c.hash})); say(`Saved ${r.name} (${r.bytes} bytes). See Patches.`); }),
      btn('Copy hash', async () => { await navigator.clipboard.writeText(c.hash); say('Copied.'); }),
    );
    fill(box, 
      el('h3', {class: 'gitx-commit-title', text: c.subject}),
      el('p', {class: 'gitx-meta'}, el('code', {text: c.short, title: c.hash}), ` · ${c.author} · ${when(c.time)}`, c.parents.length > 1 ? ` · merge of ${c.parents.map(p => p.slice(0, 7)).join(' + ')}` : ''),
      c.message.includes('\n') ? el('pre', {class: 'gitx-message', text: c.message.split('\n').slice(1).join('\n').trim()}) : null,
      prLine, actions, fileList, patchBox, c.truncated ? el('p', {class: 'muted', text: 'The diff was cut short; it is very large.'}) : null,
    );
    // Which PR brought this commit in (GitHub through gh, or the subject).
    api.prForCommit(input({hash: c.hash})).then(r => {
      if (!r.prs.length) return;
      fill(prLine, 'From ', ...r.prs.slice(0, 3).flatMap((p, i) => [i ? ', ' : '', p.url ? el('a', {href: '#', text: `#${p.number}${p.title ? ` ${p.title}` : ''}`, onclick: e => { e.preventDefault(); api.open({url: p.url}).catch(fail); }}) : `#${p.number}`]));
    }).catch(() => {});
  }
  function showFilePatch(box, patch, file) {
    const start = patch.search(new RegExp(`^diff --git a/.* b/${file.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}$`, 'm'));
    if (start < 0) { box.hidden = false; fill(box, el('p', {class: 'muted', text: 'No text diff for this file.'})); return; }
    const rest = patch.slice(start + 1), end = rest.search(/^diff --git /m);
    box.hidden = false; fill(box, renderPatch(patch.slice(start, end < 0 ? undefined : start + 1 + end)));
  }
  function renderPatch(text) {
    const body = el('pre', {class: 'diff-body'});
    for (const line of text.split('\n')) body.append(el('span', {class: `dl${line.startsWith('+') && !line.startsWith('+++') ? ' dl-add' : line.startsWith('-') && !line.startsWith('---') ? ' dl-del' : line.startsWith('@@') ? ' dl-hunk' : ''}`, text: line || ' '}));
    return body;
  }
  function showText(title, text, box = details) {
    const old = box.querySelector('.gitx-ai'); if (old) old.remove();
    box.prepend(el('div', {class: 'gitx-ai'}, el('h4', {text: title}), el('pre', {text}), el('button', {type: 'button', class: 'subtle gitx-mini', text: 'Dismiss', onclick: e => e.currentTarget.parentElement.remove()})));
  }
  // A small inline prompt (CSP and Electron leave window.prompt unavailable).
  function ask(question, value) {
    return new Promise(resolve => {
      const box = el('dialog', {class: 'gitx-ask'});
      const field = el('input', {type: 'text', value, 'aria-label': question, maxlength: '250'});
      const done = v => { box.close(); box.remove(); resolve(v); };
      put(box, el('form', {method: 'dialog', onsubmit: e => { e.preventDefault(); done(field.value.trim()); }}, el('p', {text: question}), field,
        el('div', {class: 'dialog-actions'}, el('span', {class: 'spacer'}), el('button', {type: 'button', text: 'Cancel', onclick: () => done('')}), el('button', {type: 'submit', class: 'accent', text: 'OK'}))));
      box.addEventListener('cancel', e => { e.preventDefault(); done(''); });
      document.body.append(box); box.showModal(); field.focus(); field.select();
    });
  }

  // ------------------------------------------------------- file history --
  const fileState = {path: '', mode: 'blame', range: {}, files: null};
  async function paintFilePicker() {
    if (!fileState.files) fileState.files = (await api.files(input())).files;
    const list = el('datalist', {id: 'gitx-file-list'}, ...fileState.files.slice(0, 5000).map(f => el('option', {value: f})));
    const field = el('input', {type: 'text', id: 'gitx-file', list: 'gitx-file-list', placeholder: 'Path of a file in the repository', value: fileState.path, 'aria-label': 'File'});
    const startF = el('input', {type: 'number', min: '1', id: 'gitx-line-start', placeholder: 'from line', 'aria-label': 'From line', class: 'gitx-line'});
    const endF = el('input', {type: 'number', min: '1', id: 'gitx-line-end', placeholder: 'to line', 'aria-label': 'To line', class: 'gitx-line'});
    const go = mode => () => { if (field.value.trim()) openFile(field.value.trim(), mode, {start: Number(startF.value) || 0, end: Number(endF.value) || Number(startF.value) || 0}); };
    fill(panels.file, el('div', {class: 'gitx-toolbar'}, field, list, el('button', {type: 'button', class: 'subtle', text: 'Blame', onclick: go('blame')}), el('button', {type: 'button', class: 'subtle', text: 'History', onclick: go('history')}), startF, endF, el('button', {type: 'button', class: 'subtle', text: 'Line history', onclick: go('lines')})),
      el('div', {id: 'gitx-file-body', class: 'gitx-split'}));
    field.addEventListener('keydown', e => { if (e.key === 'Enter') go(fileState.mode === 'blame' ? 'blame' : 'history')(); });
  }
  async function openFile(file, mode, range = {}) {
    fileState.path = file; fileState.mode = mode; fileState.range = range;
    if (tab !== 'file') { tab = 'file'; for (const [k] of TABS) { $(`gitx-tab-${k}`).setAttribute('aria-selected', String(k === 'file')); panels[k].hidden = k !== 'file'; } }
    await paintFilePicker();
    const body = $('gitx-file-body');
    const side = el('section', {class: 'gitx-details', 'aria-label': 'Commit details'});
    try {
      if (mode === 'blame') {
        const b = await api.blame(input({path: file}));
        const table = el('ol', {class: 'gitx-blame', 'aria-label': `Blame of ${file}`});
        let prev = '';
        for (const line of b.lines) {
          const c = b.commits[line.hash] || {};
          const first = line.hash !== prev; prev = line.hash;
          table.append(el('li', {class: `gitx-bl${first ? ' first' : ''}${c.uncommitted ? ' uncommitted' : ''}`},
            first ? el('button', {type: 'button', class: 'gitx-bl-who', title: c.uncommitted ? 'Not committed yet' : `${c.short} ${c.summary}\n${c.author} <${c.email}> · ${when(c.time)}`, onclick: () => c.uncommitted ? null : showCommit(line.hash, side)},
              c.uncommitted ? 'Not committed' : `${c.author.split(' ')[0]} · ${ago(c.time)}${c.pr ? ` · #${c.pr}` : ''}`) : el('span', {class: 'gitx-bl-who'}),
            el('span', {class: 'gitx-bl-n', text: String(line.line)}),
            el('code', {class: 'gitx-bl-code', text: line.text || ' '})));
        }
        fill(body, table, side);
        put(side, el('p', {class: 'muted', text: `Click an author to see that commit. ${b.truncated ? 'Only the first 20,000 lines are shown.' : ''}`}));
      } else {
        const h = await api.fileHistory(input({path: file, ...(mode === 'lines' ? range : {})}));
        const list = el('ol', {class: 'gitx-history', 'aria-label': `History of ${file}`}, ...h.commits.map(c => el('li', {},
          el('button', {type: 'button', class: 'gitx-hist', onclick: () => showCommit(c.hash, side)}, el('code', {text: c.short}), el('span', {class: 'gitx-subject', text: c.subject}), el('span', {class: 'gitx-author', text: c.author}), el('span', {class: 'git-when', text: ago(c.time), title: when(c.time)})),
          c.path !== file ? el('span', {class: 'muted', text: ` (was ${c.path})`}) : null)));
        fill(body, list, side);
        put(side, el('p', {class: 'muted', text: h.commits.length ? `${h.commits.length} commit${h.commits.length === 1 ? '' : 's'}${h.start ? ` touching lines ${h.start}–${h.end}` : ''}. Pick one to see it.` : 'No history.'}));
        if (h.commits[0]) await showCommit(h.commits[0].hash, side);
      }
    } catch (e) { fill(body, el('p', {class: 'dialog-error', text: clean(e)})); }
  }

  // ------------------------------------------- branches and worktrees --
  async function loadBranches() {
    const [b, w] = await Promise.all([api.branches(input()), api.worktrees({})]);
    const local = el('ul', {class: 'gitx-list'}, ...b.local.map(x => el('li', {},
      el('span', {class: `gitx-ref ref-branch${x.current ? ' current' : ''}`, text: x.name}),
      el('span', {class: 'gitx-subject', text: x.subject}),
      el('span', {class: 'muted', text: [x.upstream ? `${x.upstream}${x.ahead ? ` ↑${x.ahead}` : ''}${x.behind ? ` ↓${x.behind}` : ''}` : 'local only', x.gone ? 'upstream gone' : ''].filter(Boolean).join(' · ')}),
      el('span', {class: 'git-when', text: ago(x.time)}),
      x.current ? null : btn('Switch', async () => { await api.checkout(input({branch: x.name})); say(`On ${x.name}.`); await loadBranches(); }),
      x.current ? null : btn('Delete', async () => {
        try { await api.deleteBranch(input({name: x.name})); }
        catch (e) { if (!/not merged/.test(clean(e)) || !window.confirm(clean(e))) throw e; await api.deleteBranch(input({name: x.name, force: true})); }
        say(`Deleted ${x.name}.`); await loadBranches();
      }))));
    const remote = el('ul', {class: 'gitx-list'}, ...b.remote.slice(0, 200).map(x => el('li', {}, el('span', {class: 'gitx-ref ref-remote', text: x.name}), el('span', {class: 'gitx-subject', text: x.subject}), el('span', {class: 'git-when', text: ago(x.time)}),
      btn('Check out', async () => { await api.checkout(input({branch: x.name, remote: true})); say(`Checked out ${x.name}.`); await loadBranches(); }))));
    const tags = el('ul', {class: 'gitx-list'}, ...b.tags.slice(0, 200).map(x => el('li', {}, el('span', {class: 'gitx-ref ref-tag', text: x.name}), el('span', {class: 'gitx-subject', text: x.subject}),
      btn('Delete', async () => { if (!window.confirm(`Delete tag ${x.name} on this computer? (Remote tags are not touched.)`)) return; await api.deleteTag(input({name: x.name})); await loadBranches(); }))));
    const account = await accountSelect('gitx-wt-account');
    const wts = el('ul', {class: 'gitx-list gitx-wts'}, ...w.worktrees.map(x => el('li', {class: x.missing ? 'missing' : ''},
      el('div', {class: 'gitx-wt-head'},
        el('span', {class: 'gitx-ref ref-worktree', text: x.branch || '(detached)'}), x.main ? el('span', {class: 'muted', text: 'main checkout'}) : null,
        el('code', {class: 'gitx-path', text: x.path}),
        el('span', {class: 'muted', text: [x.missing ? 'folder missing' : `${x.dirty || 0} uncommitted`, x.base ? `↑${x.ahead || 0} ↓${x.behind || 0} vs ${x.base}` : ''].filter(Boolean).join(' · ')})),
      el('div', {class: 'gitx-wt-sub'},
        x.sessions?.length ? el('span', {class: 'gitx-sessions', text: `Sessions: ${x.sessions.map(s => `${s.account} (${s.status})`).join(', ')}`}) : el('span', {class: 'muted', text: 'No session'}),
        x.changed?.length ? el('span', {class: 'muted', title: x.changed.join('\n'), text: `Changed: ${x.changed.slice(0, 3).join(', ')}${x.changed.length > 3 ? ' …' : ''}`}) : null,
        el('span', {class: 'spacer'}),
        x.missing || x.current ? null : btn('Show graph', async () => { scope = x.main ? '' : x.path; await loadScopes(); scopeSel.value = scope; showTab('graph'); }),
        x.missing || x.main ? null : btn('Start session here', async () => { const info = await api.worktreeSession({path: x.path, account: $('gitx-wt-account').value}); say(`Started ${info.account || 'a session'} in ${x.branch}. It is in the sidebar.`); await loadBranches(); }),
        x.main || x.current ? null : btn('Remove', async () => {
          try { await api.worktreeRemove({path: x.path}); }
          catch (e) { if (!/uncommitted/.test(clean(e)) || !window.confirm(`${clean(e)} Remove it anyway and lose them?`)) throw e; await api.worktreeRemove({path: x.path, force: true}); }
          say('Removed.'); await loadScopes(); await loadBranches();
        })))));
    const overlaps = w.overlaps.length ? el('p', {class: 'gitx-warn', text: `Possible conflicts later: ${w.overlaps.slice(0, 5).map(o => `${o.file} is changed in ${o.worktrees.length} worktrees`).join('; ')}.`}) : null;
    const newName = el('input', {type: 'text', id: 'gitx-wt-new', placeholder: 'new branch name', 'aria-label': 'New branch for the worktree', maxlength: '100'});
    const newBase = el('input', {type: 'text', id: 'gitx-wt-base', placeholder: 'from (default HEAD)', 'aria-label': 'Start the branch from', maxlength: '250'});
    const branchName = el('input', {type: 'text', id: 'gitx-branch-new', placeholder: 'new branch name', 'aria-label': 'New branch name', maxlength: '100'});
    fill(panels.branches, 
      el('h3', {text: 'Worktrees'}),
      el('p', {class: 'dialog-help', text: 'Each worktree is its own folder on its own branch. Agent sessions started with a worktree show up here; start a session in any worktree to keep agents from stepping on each other.'}),
      el('div', {class: 'gitx-toolbar'}, el('label', {for: 'gitx-wt-account', class: 'gitx-inline', text: 'Account for new sessions'}), account, el('span', {class: 'spacer'}),
        newName, newBase, btn('Add worktree', async () => { const r = await api.worktreeAdd({newBranch: newName.value.trim(), base: newBase.value.trim() || undefined}); say(`Added ${r.branch} at ${r.path}.`); await loadScopes(); await loadBranches(); }),
        btn('Prune missing', async () => { const r = await api.worktreePrune({}); say(`Pruned ${r.pruned}.`); await loadBranches(); })),
      overlaps, wts,
      el('h3', {text: 'Local branches'}),
      el('div', {class: 'gitx-toolbar'}, branchName, btn('Create branch', async () => { await api.createBranch(input({name: branchName.value.trim(), checkout: true})); say(`On ${branchName.value.trim()}.`); await loadBranches(); })),
      local, el('h3', {text: 'Remote branches'}), remote, el('h3', {text: 'Tags'}), tags,
    );
  }

  // ------------------------------------------------------------ stashes --
  async function loadStashes() {
    const list = await api.stashes(input());
    const msg = el('input', {type: 'text', id: 'gitx-stash-msg', placeholder: 'What is in this stash?', 'aria-label': 'Stash message', maxlength: '200'});
    const untracked = el('input', {type: 'checkbox', id: 'gitx-stash-untracked'});
    const preview = el('div', {class: 'git-diff', hidden: true});
    fill(panels.stashes, 
      el('div', {class: 'gitx-toolbar'}, msg,
        btn('Write label', async () => { const r = await api.draftStashMessage(input()); msg.value = r.text; }),
        el('label', {class: 'gitx-check'}, untracked, ' Include new files'),
        btn('Stash changes', async () => { await api.stashPush(input({message: msg.value, untracked: untracked.checked})); msg.value = ''; say('Stashed.'); await loadStashes(); })),
      list.length ? el('ul', {class: 'gitx-list'}, ...list.map(s => el('li', {},
        el('span', {class: 'gitx-ref ref-stash', text: s.ref}), el('span', {class: 'gitx-subject', text: s.message}), el('span', {class: 'muted', text: s.branch}), el('span', {class: 'git-when', text: ago(s.time)}),
        btn('Show', async () => { const r = await api.stashShow(input({index: s.index, hash: s.hash})); preview.hidden = false; fill(preview, renderPatch(r.patch)); }),
        btn('Apply', async () => { const r = await api.stashApply(input({index: s.index, hash: s.hash})); say(r.message || 'Applied; the stash is kept.'); await loadStashes(); }),
        btn('Pop', async () => { const r = await api.stashApply(input({index: s.index, hash: s.hash, pop: true})); say(r.message || 'Applied and removed.'); await loadStashes(); }),
        btn('Drop', async () => { if (!window.confirm(`Drop ${s.ref} "${s.message}"?`)) return; const r = await api.stashDrop(input({index: s.index, hash: s.hash})); say(`Dropped. To get it back: ${r.recover}`); await loadStashes(); }))))
        : el('p', {class: 'side-empty', text: 'No stashes.'}),
      preview,
    );
  }

  // ------------------------------------------------------------- rebase --
  let rebase = null;
  function paintRebaseStart() {
    const base = el('input', {type: 'text', id: 'gitx-rebase-base', placeholder: 'onto (default: upstream or main)', 'aria-label': 'Rebase onto', maxlength: '250', value: rebase?.base || ''});
    fill(panels.rebase, 
      el('p', {class: 'dialog-help', text: 'Reorder, reword, squash, fix up or drop the commits on this branch before a pull request. It runs on a clean checkout, refuses merge commits, warns about pushed commits, and aborts cleanly on a conflict. Undo puts the branch back.'}),
      el('div', {class: 'gitx-toolbar'}, base, btn('Load commits', async () => { rebase = await api.rebasePlan(input({base: base.value.trim() || undefined})); rebase.steps = rebase.commits.map(c => ({hash: c.hash, action: 'pick', message: c.message})); paintRebase(); })),
      el('div', {id: 'gitx-rebase-body'}),
    );
    if (rebase) paintRebase();
  }
  function paintRebase() {
    const body = $('gitx-rebase-body');
    if (!rebase.steps.length) { fill(body, el('p', {class: 'side-empty', text: `No commits between ${rebase.base} and HEAD.`})); return; }
    const byHash = new Map(rebase.commits.map(c => [c.hash, c]));
    const move = (i, d) => { const j = i + d; if (j < 0 || j >= rebase.steps.length) return; [rebase.steps[i], rebase.steps[j]] = [rebase.steps[j], rebase.steps[i]]; paintRebase(); };
    const rows = rebase.steps.map((s, i) => {
      const c = byHash.get(s.hash);
      const sel = el('select', {'aria-label': `Action for ${c.short}`}, ...['pick', 'reword', 'squash', 'fixup', 'drop'].map(a => el('option', {value: a, text: a, selected: s.action === a || undefined})));
      sel.addEventListener('change', () => { s.action = sel.value; paintRebase(); });
      const msg = s.action === 'reword' || s.action === 'squash' ? el('textarea', {rows: '3', class: 'gitx-rebase-msg', 'aria-label': `Message for ${c.short}`, placeholder: s.action === 'squash' ? 'Message for the combined commit (leave empty to join both messages)' : ''}) : null;
      if (msg) { msg.value = s.action === 'reword' ? s.message : (s.squashMessage || ''); msg.addEventListener('input', () => { if (s.action === 'reword') s.message = msg.value; else s.squashMessage = msg.value; }); }
      return el('li', {class: `gitx-rebase-row action-${s.action}`},
        el('div', {class: 'gitx-rebase-line'},
          el('button', {type: 'button', class: 'subtle gitx-mini', 'aria-label': 'Move up', text: '↑', disabled: i === 0 || undefined, onclick: () => move(i, -1)}),
          el('button', {type: 'button', class: 'subtle gitx-mini', 'aria-label': 'Move down', text: '↓', disabled: i === rebase.steps.length - 1 || undefined, onclick: () => move(i, 1)}),
          sel, el('code', {text: c.short}), el('span', {class: 'gitx-subject', text: c.subject}), c.pushed ? el('span', {class: 'gitx-warn-chip', text: 'pushed'}) : null, c.merge ? el('span', {class: 'gitx-warn-chip', text: 'merge'}) : null),
        msg);
    });
    const allowPushed = el('input', {type: 'checkbox', id: 'gitx-rebase-pushed'});
    fill(body, 
      el('p', {class: 'muted', text: `Oldest first. Rebasing ${rebase.branch} onto ${rebase.base} (from ${rebase.mergeBase.slice(0, 7)}). Squash and fixup fold a commit into the one above it.`}),
      el('ol', {class: 'gitx-rebase'}, ...rows),
      rebase.commits.some(c => c.pushed) ? el('label', {class: 'gitx-check'}, allowPushed, ' Rewrite pushed commits too (needs a force push later)') : null,
      el('div', {class: 'dialog-actions'}, el('span', {class: 'spacer'}),
        btn('Start rebase', async () => {
          const steps = rebase.steps.map(s => ({hash: s.hash, action: s.action, ...(s.action === 'reword' ? {message: s.message} : s.action === 'squash' && s.squashMessage ? {message: s.squashMessage} : {})}));
          const summary = steps.map(s => `${s.action} ${byHash.get(s.hash).short} ${byHash.get(s.hash).subject}`).join('\n');
          if (!window.confirm(`Rewrite ${rebase.branch} like this?\n\n${summary}`)) return;
          const r = await api.rebaseApply(input({base: rebase.base, steps, allowPushed: allowPushed.checked}));
          say(`Rebased: ${rebase.branch} now has ${r.commits} commit${r.commits === 1 ? '' : 's'} on ${rebase.base}. Undo puts it back.`);
          rebase = null; paintRebaseStart(); await loadUndo();
        }, {class: 'accent'})),
    );
  }

  // ------------------------------------------------------------ inbox --
  async function loadInbox(refresh = false) {
    fill(panels.inbox, el('p', {class: 'diff-loading', text: 'Asking GitHub…'}));
    let data;
    try { data = await api.inbox({refresh}); } catch (e) { fill(panels.inbox, el('p', {class: 'dialog-error', text: clean(e)})); return; }
    const account = await accountSelect('gitx-inbox-account');
    const acct = () => $('gitx-inbox-account').value;
    const checks = c => ({SUCCESS: ['ok', 'CI passing'], FAILURE: ['bad', 'CI failing'], ERROR: ['bad', 'CI error'], PENDING: ['wait', 'CI running'], EXPECTED: ['wait', 'CI expected']}[c] || ['none', 'No CI']);
    const row = p => el('li', {class: `gitx-pr${p.pinned ? ' pinned' : ''}`},
      el('div', {class: 'gitx-pr-main'},
        el('span', {class: `gitx-ci ci-${checks(p.checks)[0]}`, title: checks(p.checks)[1], 'aria-label': checks(p.checks)[1]}),
        el('a', {href: '#', class: 'gitx-pr-title', text: p.title, onclick: e => { e.preventDefault(); api.open({url: p.url}).catch(fail); }}),
        el('span', {class: 'muted', text: `${p.repo}#${p.number} · ${p.author} · ${p.head} → ${p.base} · +${p.additions} −${p.deletions}`}),
        el('span', {class: 'git-when', text: p.updated ? ago(Date.parse(p.updated) / 1000) : ''})),
      el('div', {class: 'gitx-actions'},
        btn(p.reason === 'review' ? 'Review with agent' : 'Ask agent to review', async () => { await api.inboxAgent({url: p.url, account: acct(), task: 'review'}); say(`Started a review session for #${p.number}.`); }),
        p.reason === 'mine' ? btn('Fix with agent', async () => { await api.inboxAgent({url: p.url, account: acct(), task: 'fix'}); say(`Started a fix session for #${p.number}.`); }) : null,
        p.reason === 'mine' ? btn('Watch with PR agent', async () => { await api.inboxWatch({url: p.url, account: acct()}); say(`The PR agent now watches #${p.number}.`); }) : null,
        btn(p.pinned ? 'Unpin' : 'Pin', async () => { await api.inboxPin({url: p.url, pinned: !p.pinned}); await loadInbox(); }),
        btn('Snooze 1 day', async () => { await api.inboxSnooze({url: p.url, hours: 24}); await loadInbox(); }),
      ));
    fill(panels.inbox, 
      el('div', {class: 'gitx-toolbar'}, el('span', {class: 'muted', text: `${data.total} open pull request${data.total === 1 ? '' : 's'} for ${data.login || 'you'} · updated ${new Date(data.fetched).toLocaleTimeString()}`}), el('span', {class: 'spacer'}),
        el('label', {for: 'gitx-inbox-account', class: 'gitx-inline', text: 'Agent account'}), account, btn('Refresh', () => loadInbox(true))),
      el('p', {class: 'dialog-help', text: 'Agents start in this workspace, so review and fix work for PRs in its repository. Nothing is posted to GitHub from here.'}),
      ...data.groups.filter(g => g.items.length).map(g => el('section', {class: 'gitx-group'}, el('h3', {text: `${g.title} (${g.items.length})`}), el('ul', {class: 'gitx-prs'}, ...g.items.map(row)))),
      data.total ? null : el('p', {class: 'side-empty', text: 'Nothing waiting on you.'}),
      data.snoozed.length ? el('details', {}, el('summary', {text: `Snoozed (${data.snoozed.length})`}), el('ul', {class: 'gitx-prs'}, ...data.snoozed.map(p => el('li', {}, el('span', {text: `${p.repo}#${p.number} ${p.title} · until ${new Date(p.until).toLocaleString()}`}), btn('Wake', async () => { await api.inboxSnooze({url: p.url, hours: 0}); await loadInbox(); }))))) : null,
    );
  }

  // ----------------------------------------------------------- patches --
  async function loadPatches() {
    const list = await api.patchList();
    const source = el('select', {id: 'gitx-patch-source', 'aria-label': 'What goes in the patch'}, el('option', {value: 'working', text: 'Uncommitted changes'}), el('option', {value: 'commits', text: 'Commits in a range'}));
    const from = el('input', {type: 'text', placeholder: 'from (e.g. main)', 'aria-label': 'From', maxlength: '250', hidden: true});
    const to = el('input', {type: 'text', placeholder: 'to (default HEAD)', 'aria-label': 'To', maxlength: '250', hidden: true});
    source.addEventListener('change', () => { from.hidden = to.hidden = source.value !== 'commits'; });
    const name = el('input', {type: 'text', placeholder: 'name (optional)', 'aria-label': 'Patch name', maxlength: '60'});
    const preview = el('div', {class: 'git-diff', hidden: true});
    const paste = el('textarea', {rows: '4', class: 'gitx-paste', placeholder: 'Paste a patch someone sent you', 'aria-label': 'Patch to apply'});
    fill(panels.patches, 
      el('p', {class: 'dialog-help', text: 'Share work without pushing a branch: a patch is a file on this computer. Send the file however you like, or upload it as a secret gist on your own GitHub account (only after you confirm). Applying checks first and changes nothing if it does not fit.'}),
      el('div', {class: 'gitx-toolbar'}, source, from, to, name, btn('Create patch', async () => { const r = await api.patchCreate(input({source: source.value, from: from.value.trim(), to: to.value.trim() || undefined, name: name.value.trim()})); say(`Saved ${r.name}: ${r.files.length} file${r.files.length === 1 ? '' : 's'}, ${r.bytes} bytes.`); await loadPatches(); })),
      list.length ? el('ul', {class: 'gitx-list'}, ...list.map(p => el('li', {},
        el('code', {class: 'gitx-subject', text: p.name}), el('span', {class: 'muted', text: `${Math.ceil(p.bytes / 1024)} KB`}), el('span', {class: 'git-when', text: ago(p.time / 1000)}),
        btn('View', async () => { const r = await api.patchRead({name: p.name}); preview.hidden = false; fill(preview, renderPatch(r.text)); }),
        btn('Check', async () => { const r = await api.patchApply(input({name: p.name, check: true})); say(r.ok ? 'It applies cleanly here.' : `It does not apply: ${r.problems}`); }),
        btn('Apply', async () => { const r = await api.patchApply(input({name: p.name})); say(r.applied ? `Applied${r.conflicts?.length ? ` with conflicts in ${r.conflicts.join(', ')}` : ''}.` : `Not applied: ${r.problems}`); }),
        btn('Share as secret gist', async () => {
          if (!window.confirm(`Upload ${p.name} to GitHub as a secret gist on your account?\n\nAnyone with the link can read it. Check it holds no secrets.`)) return;
          const r = await api.patchShare(input({name: p.name, consent: 'upload-secret-gist'}));
          await navigator.clipboard.writeText(r.url).catch(() => {});
          say(`Shared: ${r.url} (link copied).`);
        }),
        btn('Delete', async () => { if (!window.confirm(`Delete ${p.name}?`)) return; await api.patchDelete({name: p.name}); await loadPatches(); }))))
        : el('p', {class: 'side-empty', text: 'No patches yet.'}),
      preview,
      el('h3', {text: 'Apply a pasted patch'}), paste,
      el('div', {class: 'gitx-toolbar'}, el('span', {class: 'spacer'}),
        btn('Check', async () => { const r = await api.patchApply(input({text: paste.value, check: true})); say(r.ok ? 'It applies cleanly here.' : `It does not apply: ${r.problems}`); }),
        btn('Apply', async () => { const r = await api.patchApply(input({text: paste.value})); say(r.applied ? 'Applied.' : `Not applied: ${r.problems}`); if (r.applied) paste.value = ''; })),
    );
  }

  // ------------------------------------------------------ entry points --
  // Sidebar item next to Source control, a button in the Source control
  // dialog, "Blame" and "History" for the file whose diff is open there,
  // and "Write with AI" in its pull-request form.
  function hook() {
    const side = $('team-git-open');
    if (side && !$('gitx-open')) {
      const item = el('button', {id: 'gitx-open', type: 'button', class: 'side-item', 'aria-haspopup': 'dialog', onclick: () => open({tab: 'graph'})});
      const icon = svg('svg', {class: 'icon', viewBox: '0 0 24 24', 'aria-hidden': 'true'});
      icon.append(svg('path', {d: 'M6 3v18M6 8c6 0 6 4 12 4M6 16c4 0 4-3 12-3'}), svg('circle', {cx: 6, cy: 8, r: 2}), svg('circle', {cx: 18, cy: 12, r: 2}), svg('circle', {cx: 6, cy: 16, r: 2}));
      item.append(icon, el('span', {text: 'Git graph & history'}));
      side.after(item);
    }
    const head = document.querySelector('#team-git .git-head');
    if (head && !$('gitx-from-git')) $('team-git-refresh')?.before(el('button', {id: 'gitx-from-git', type: 'button', class: 'subtle', text: 'Graph & history', onclick: () => { $('team-git').close(); open({tab: 'graph'}); }}));
    const prForm = $('team-git-pr');
    if (prForm && !$('gitx-pr-draft')) {
      const actions = prForm.querySelector('.dialog-actions');
      actions?.prepend(el('button', {id: 'gitx-pr-draft', type: 'button', text: 'Write with AI', onclick: event => {
        const b = event.currentTarget, old = b.textContent; b.disabled = true; b.textContent = 'Writing…';
        api.draftPr({}).then(r => { $('team-git-pr-title').value = r.title; $('team-git-pr-body').value = r.body; }).catch(e => { const box = $('team-git-error'); if (box) { box.textContent = clean(e); box.hidden = false; } }).finally(() => { b.disabled = false; b.textContent = old; });
      }}));
    }
    const diff = $('team-git-diff');
    if (diff && !diff.dataset.gitx) {
      diff.dataset.gitx = '1';
      new MutationObserver(() => {
        const shown = document.querySelector('#team-git-files .change-file[aria-expanded="true"]');
        const file = shown?.title?.replace(/^Show the diff of /, '');
        if (!file || diff.hidden || diff.querySelector('.gitx-diff-bar')) return;
        diff.prepend(el('div', {class: 'gitx-diff-bar'}, el('span', {class: 'muted', text: file}), el('span', {class: 'spacer'}),
          el('button', {type: 'button', class: 'subtle gitx-mini', text: 'Blame', onclick: () => { $('team-git').close(); open({tab: 'file', file, mode: 'blame'}); }}),
          el('button', {type: 'button', class: 'subtle gitx-mini', text: 'History', onclick: () => { $('team-git').close(); open({tab: 'file', file, mode: 'history'}); }})));
      }).observe(diff, {childList: true, attributes: true, attributeFilter: ['hidden']});
    }
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', hook); else hook();
  window.overkillGitx = Object.freeze({open});
})();
