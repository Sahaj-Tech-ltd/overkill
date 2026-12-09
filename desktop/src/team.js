'use strict';
// AI accounts and team view: Claude Code and Codex accounts, sign-in, live
// sessions, approvals and Codex review of the lead's work. All text is set via
// textContent; nothing from a model or CLI is ever parsed as HTML.
(() => {
  const hub = window.overkill.hub;
  const $ = id => document.getElementById(id);
  const el = (tag, props = {}, ...children) => {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(props)) {
      if (key === 'class') node.className = value;
      else if (key === 'text') node.textContent = value;
      else if (key.startsWith('aria-') || key === 'role' || key.startsWith('data-') || key === 'for') node.setAttribute(key, value);
      else node[key] = value;
    }
    for (const child of children) if (child) node.append(child);
    return node;
  };
  const ICONS = {
    more: 'M6 12h.01M12 12h.01M18 12h.01',
    send: 'M12 19V5M5.5 11.5L12 5l6.5 6.5',
    tool: 'M4 5.5h16v13H4zM8 10l3 2.2L8 14.4M13 15h3',
    close: 'M6 6l12 12M18 6L6 18',
    clip: 'M20.5 11.5l-8.3 8.3a5 5 0 0 1-7.1-7.1l8.6-8.6a3.4 3.4 0 0 1 4.8 4.8l-8.6 8.6a1.7 1.7 0 0 1-2.4-2.4l7.9-7.9',
    mic: 'M12 3a3 3 0 0 0-3 3v6a3 3 0 0 0 6 0V6a3 3 0 0 0-3-3zM5 11a7 7 0 0 0 14 0M12 18v3',
    file: 'M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8zM14 3v5h5M9 13h6M9 17h4',
    image: 'M4 5h16v14H4zM4 15l4.5-4.5 4 4 2.5-2.5L20 17M15.5 9.5h.01',
    folder: 'M3 7.5A2.5 2.5 0 0 1 5.5 5H9l2 2.2h7.5A2.5 2.5 0 0 1 21 9.7v7.8a2.5 2.5 0 0 1-2.5 2.5h-13A2.5 2.5 0 0 1 3 17.5z',
  };
  const icon = name => {
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    svg.setAttribute('viewBox', '0 0 24 24'); svg.setAttribute('aria-hidden', 'true'); svg.setAttribute('class', `icon icon-${name}`);
    const path = document.createElementNS('http://www.w3.org/2000/svg', 'path'); path.setAttribute('d', ICONS[name]);
    svg.append(path); return svg;
  };
  const clean = message => String(message?.message || message || '').replace(/^Error invoking remote method '[^']+': (?:Error: )?/, '');
  const PROVIDER = {claude: 'Claude Code', codex: 'Codex'};
  const STATUS = {starting: 'Starting', idle: 'Ready', running: 'Working', closed: 'Ended', resumable: 'Resumable'};
  const ROLE_HELP = {
    '': 'No fixed job: it does whatever you, or an orchestrator, ask.',
    main: 'Builds in the workspace and can hand tasks to your helper accounts.',
    sub: 'Takes tasks the lead builder delegates to it.',
    reviewer: 'Checks or red-teams the lead’s changes in a read-only sandbox.',
    operator: 'Uses Codex’s own browser and computer-use tools.',
  };
  let meta = {roles: {}, labels: {}}, accounts = [], sessions = new Map(), statuses = new Map(), folder = '';
  let selected = null, loginName = null, lastFocus = null, previousView = null;
  const openPanels = new Set();
  const signIns = new Map(); // name -> {provider, mode, url, userCode, status}

  function announce(text) { const region = $('team-announce'); region.textContent = ''; setTimeout(() => { region.textContent = text; }, 30); }
  function showError(message) { $('team-error').textContent = clean(message); $('team-error').hidden = !message; if (message) announce(clean(message)); }
  async function attempt(fn) { try { showError(''); return await fn(); } catch (error) { showError(error); return undefined; } }
  const avatar = (name, provider) => el('span', {class: 'avatar', 'data-provider': provider, 'aria-hidden': 'true', text: name.slice(0, 1).toUpperCase()});
  const folderName = () => folder.split(/[\\/]/).filter(Boolean).pop() || folder;
  const liveSession = name => [...sessions.values()].find(s => s.info.account === name && s.info.status !== 'closed');

  // ----------------------------------------------------------- view toggle --
  function openView() {
    previousView = document.activeElement;
    $('team-view').hidden = false; document.body.classList.add('team-open');
    document.querySelector('main').hidden = true; $('agents-panel').hidden = true;
    $('team-button').setAttribute('aria-pressed', 'true');
    $('team-heading').focus();
    rememberView('team');
    refreshAll();
  }
  // The last view (chats or this one) opens again at the next launch.
  function rememberView(view) { try { localStorage.setItem('overkill.view', view); } catch {} }
  function closeView() {
    $('team-view').hidden = true; document.body.classList.remove('team-open');
    document.querySelector('main').hidden = false; $('agents-panel').hidden = $('agents-toggle').getAttribute('aria-expanded') === 'false';
    $('team-button').setAttribute('aria-pressed', 'false');
    rememberView('chat');
    (previousView && previousView.isConnected ? previousView : $('team-button')).focus();
  }

  async function refreshWorkspace() {
    folder = (await hub.workspace()) || '';
    const label = $('team-workspace');
    label.textContent = folder ? folderName() : 'Choose workspace';
    $('team-pick-workspace').title = folder ? `${folder}\nChoose a different folder` : '';
    $('team-pick-workspace').dataset.empty = String(!folder);
    for (const chip of document.querySelectorAll('.chip-folder:not(.chip-worktree)')) chip.lastChild.textContent = folder ? folderName() : 'No folder';
    renderSteps();
    if (folder) setTimeout(() => refreshGit().catch(() => {}), 0);
    return folder;
  }
  async function refreshAll() {
    await attempt(async () => {
      meta = await hub.roles();
      updateRoleOptions();
      await refreshWorkspace();
      await reloadAccounts();
      for (const info of await hub.sessions()) ensureSession(info);
      renderTabs();
      // Team strips come back after a window reload; events alone would miss them.
      for (const team of await hub.teams().catch(() => [])) paintTeamStrip(team);
    });
    refreshHistory();
  }

  // -------------------------------------------------------------- history --
  let historyItems = [], historyErrors = [], showArchived = false, historyLoad = 0, historyTimer = 0, openHistoryMenu = '';
  const histKey = item => `${item.account}:${item.id}`;
  let historyQuery = '', historyHits = new Map(), historySearchTimer = 0, historySearchSeq = 0;
  function visibleHistory() {
    if (!historyQuery) return historyItems;
    const q = historyQuery.toLowerCase();
    return historyItems.filter(i => historyHits.has(histKey(i)) || [i.title, i.preview, i.account].some(t => String(t || '').toLowerCase().includes(q)));
  }
  function ago(ms) {
    const s = Math.max(0, (Date.now() - ms) / 1000);
    if (s < 60) return 'now';
    if (s < 3600) return `${Math.floor(s / 60)}m`;
    if (s < 86400) return `${Math.floor(s / 3600)}h`;
    if (s < 86400 * 7) return `${Math.floor(s / 86400)}d`;
    return new Date(ms).toLocaleDateString(undefined, {month: 'short', day: 'numeric'});
  }
  function scheduleHistory(delay = 1200) { clearTimeout(historyTimer); historyTimer = setTimeout(refreshHistory, delay); }
  async function refreshHistory() {
    const list = $('team-history');
    if (!folder) { historyItems = []; historyErrors = []; renderHistory(); return; }
    const load = ++historyLoad;
    list.setAttribute('aria-busy', 'true');
    try {
      const result = await hub.history({archived: showArchived});
      if (load !== historyLoad) return;
      historyItems = result.items || []; historyErrors = result.errors || [];
    } catch (error) { if (load === historyLoad) { historyItems = []; historyErrors = [{account: '', message: clean(error)}]; } }
    finally { if (load === historyLoad) list.setAttribute('aria-busy', 'false'); }
    renderHistory();
  }
  function renderHistory() {
    const list = $('team-history');
    const focusKey = list.contains(document.activeElement) ? document.activeElement.closest('[data-key]')?.dataset.key : null;
    const focusClass = focusKey ? [...document.activeElement.classList].find(c => c.startsWith('hist-')) : null;
    const shown = historyTree(visibleHistory());
    list.replaceChildren(...shown.map(historyRow));
    const empty = $('team-history-empty');
    empty.hidden = shown.length > 0 && !historyErrors.length;
    empty.textContent = historyErrors.length
      ? historyErrors.map(e => `${e.account ? `${e.account}: ` : ''}${e.message}`).join(' · ')
      : !folder ? 'Choose a workspace to see its past sessions' : historyQuery ? `No sessions match “${historyQuery}”` : showArchived ? 'No archived sessions' : 'Past sessions in this workspace show here';
    empty.dataset.error = String(historyErrors.length > 0);
    if (focusKey) (list.querySelector(`[data-key="${CSS.escape(focusKey)}"] .${focusClass}`) || list.querySelector(`[data-key="${CSS.escape(focusKey)}"] .hist-open`))?.focus();
  }
  // Forks sit under the conversation they branched from (pi-style session tree); search results stay flat.
  function historyTree(items) {
    if (historyQuery) return items.map(i => ({...i, depth: 0}));
    const byKey = new Map(items.map(i => [`${i.account}:${i.id}`, i]));
    const kids = new Map();
    for (const i of items) if (i.parent && byKey.has(i.parent) && i.parent !== `${i.account}:${i.id}`) (kids.get(i.parent) || kids.set(i.parent, []).get(i.parent)).push(i);
    const out = [], seen = new Set();
    const walk = (i, depth) => {
      const key = `${i.account}:${i.id}`;
      if (seen.has(key) || depth > 8) return;
      seen.add(key); out.push({...i, depth});
      for (const k of kids.get(key) || []) walk(k, depth + 1);
    };
    for (const i of items) if (!i.parent || !byKey.has(i.parent)) walk(i, 0);
    for (const i of items) if (!seen.has(`${i.account}:${i.id}`)) walk(i, 0);
    return out;
  }
  function historyRow(item) {
    const key = histKey(item), live = !!item.liveSession;
    const when = ago(item.updatedAt);
    const open = el('button', {type: 'button', class: 'hist-open', title: item.preview && item.preview !== item.title ? `${item.title}\n\n${item.preview}` : item.title},
      el('span', {class: 'hist-title', text: `${item.depth ? '↳ ' : ''}${item.title || 'Untitled'}`}),
      historyHits.get(key) ? el('span', {class: 'hist-snippet', text: historyHits.get(key)}) : null,
      el('span', {class: 'hist-meta'}, el('span', {class: 'hist-dot', 'data-provider': item.provider, 'aria-hidden': 'true'}), el('span', {text: `${item.account}${live ? ' · open' : ''}`}), el('span', {class: 'hist-when', text: when})));
    open.setAttribute('aria-label', `${live ? 'Go to' : item.archived ? 'Resume archived' : 'Resume'} ${item.title || 'untitled session'}, ${item.account}, ${PROVIDER[item.provider]}, ${when === 'now' ? 'just now' : `${when} ago`}`);
    open.addEventListener('click', () => resumeHistory(item, open));
    const more = button('', 'icon-btn hist-more', () => toggleHistoryMenu(key), {'aria-label': `Options for ${item.title || 'session'}`, 'aria-expanded': String(openHistoryMenu === key), title: 'Options'});
    more.append(icon('more'));
    const panel = el('div', {class: 'hist-panel', hidden: openHistoryMenu !== key},
      button('Rename', 'subtle hist-rename', () => renameHistory(item, panel)),
      button(item.archived ? 'Unarchive' : 'Archive', 'subtle hist-archive', () => archiveHistory(item)));
    return el('li', {class: 'hist', 'data-key': key, 'data-live': String(live), 'data-depth': String(Math.min(item.depth || 0, 4))}, el('div', {class: 'hist-row'}, open, more), panel);
  }
  function toggleHistoryMenu(key) { openHistoryMenu = openHistoryMenu === key ? '' : key; renderHistory(); }
  async function resumeHistory(item, trigger) {
    if (item.liveSession && sessions.has(item.liveSession)) { select(item.liveSession, true); return; }
    trigger.disabled = true; trigger.setAttribute('aria-busy', 'true');
    announce(`Resuming ${item.title}…`);
    await attempt(async () => {
      const info = await hub.resume({name: item.account, id: item.id});
      const s = ensureSession(info);
      s.title = item.title; updatePanelTitle(s);
      select(info.id, true);
      announce(`Resumed ${item.title} as ${item.account}.`);
    });
    if (trigger.isConnected) { trigger.disabled = false; trigger.removeAttribute('aria-busy'); }
    refreshHistory();
  }
  function renameHistory(item, panel) {
    const input = el('input', {type: 'text', class: 'hist-input', value: item.renamed ? item.title : '', placeholder: item.title, maxLength: 120, 'aria-label': `New name for ${item.title}`});
    const form = el('form', {class: 'hist-rename-form'}, input,
      el('div', {class: 'hist-rename-actions'}, el('button', {type: 'submit', class: 'pill', text: 'Save'}), button('Cancel', 'pill ghost', () => { openHistoryMenu = ''; renderHistory(); })));
    form.addEventListener('submit', event => {
      event.preventDefault();
      attempt(async () => {
        const r = await hub.historyUpdate({account: item.account, id: item.id, name: input.value});
        openHistoryMenu = '';
        announce(r.name ? `Renamed to ${r.name}.` : 'Name cleared.');
        for (const s of sessions.values()) if (s.info.account === item.account && s.info.historyId === item.id) { s.title = r.name || item.preview || ''; updatePanelTitle(s); }
        await refreshHistory();
        $('team-history').querySelector(`[data-key="${CSS.escape(histKey(item))}"] .hist-open`)?.focus();
      });
    });
    input.addEventListener('keydown', event => { if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); openHistoryMenu = ''; renderHistory(); } });
    panel.replaceChildren(form);
    input.focus(); input.select();
  }
  async function archiveHistory(item) {
    await attempt(async () => {
      await hub.historyUpdate({account: item.account, id: item.id, archived: !item.archived});
      openHistoryMenu = '';
      announce(item.archived ? `Restored ${item.title}.` : `Archived ${item.title}. Show archived to find it again.`);
      await refreshHistory();
      $('team-history-heading').closest('section').querySelector('.hist-open, #team-history-archived')?.focus();
    });
  }
  function updatePanelTitle(s) {
    const node = s.panel.querySelector('.panel-conversation');
    if (node) { node.textContent = s.title || ''; node.hidden = !s.title; node.title = s.title || ''; }
  }
  const historySearch = $('team-history-search');
  historySearch.addEventListener('input', () => {
    historyQuery = historySearch.value.trim(); historyHits = new Map(); renderHistory();
    clearTimeout(historySearchTimer);
    if (historyQuery.length < 2 || !folder) return;
    const seq = ++historySearchSeq, query = historyQuery;
    historySearchTimer = setTimeout(async () => {
      const r = await hub.historySearch({query}).catch(() => ({matches: []}));
      if (seq !== historySearchSeq) return;
      historyHits = new Map(r.matches.map(m => [`${m.account}:${m.id}`, m.snippet]));
      renderHistory();
      announce(`${visibleHistory().length} session${visibleHistory().length === 1 ? '' : 's'} match “${query}”.`);
    }, 250);
  });
  historySearch.addEventListener('keydown', event => { if (event.key === 'Escape' && historySearch.value) { event.preventDefault(); event.stopPropagation(); historySearch.value = ''; historySearch.dispatchEvent(new Event('input')); } });
  $('team-history-refresh').addEventListener('click', async () => { await refreshHistory(); announce(`${historyItems.length} ${showArchived ? 'archived ' : ''}session${historyItems.length === 1 ? '' : 's'} in history.`); });
  $('team-history-archived').addEventListener('click', event => {
    showArchived = !showArchived; openHistoryMenu = '';
    event.currentTarget.setAttribute('aria-pressed', String(showArchived));
    event.currentTarget.setAttribute('aria-label', showArchived ? 'Show current sessions' : 'Show archived');
    event.currentTarget.title = event.currentTarget.getAttribute('aria-label');
    $('team-history-heading').textContent = showArchived ? 'Archived' : 'History';
    refreshHistory();
  });
  async function reloadAccounts() {
    accounts = await hub.accounts();
    renderAccounts();
    for (const account of accounts) loadStatus(account.name);
    document.dispatchEvent(new CustomEvent('overkill:accounts'));
  }

  // --------------------------------------------------- getting-started steps --
  function renderSteps() {
    const signedIn = accounts.filter(a => statuses.get(a.name)?.signedIn);
    const out = accounts.find(a => statuses.get(a.name) && !statuses.get(a.name).signedIn);
    const steps = [
      {done: !!folder, text: 'Choose the workspace folder the agents work in.', action: folder ? null : ['Choose workspace', () => $('team-pick-workspace').click()]},
      {done: accounts.length > 0, text: 'Add your Claude Code and Codex accounts.', action: accounts.length ? null : ['Add account', openAdd]},
      {done: !!signedIn.length && !out, text: out ? `Sign in ${out.name}.` : 'Sign the accounts in.', action: out ? ['Sign in', () => openLogin(out)] : null},
      {done: false, text: 'Start a session on any account, or orchestrate a team: one account leads and the others work for it.', action: signedIn.length && folder ? ['Orchestrate', () => openOrchestrate()] : null},
    ];
    $('team-steps').replaceChildren(...steps.map(step => el('li', {'data-done': String(step.done)},
      el('span', {text: step.text}), step.done ? el('span', {class: 'sr-only', text: ' (done)'}) : null,
      step.action ? (() => { const b = el('button', {type: 'button', class: 'small', text: step.action[0]}); b.addEventListener('click', step.action[1]); return b; })() : null)));
  }

  // -------------------------------------------------------------- accounts --
  const addProvider = () => document.querySelector('input[name=team-add-provider]:checked').value;
  function updateRoleOptions() {
    const provider = addProvider(), select = $('team-add-role');
    select.replaceChildren(...(meta.roles[provider] || []).map(role => el('option', {value: role, text: meta.labels[role]})));
    updateRoleHelp();
    $('team-add-existing-label').textContent = provider === 'claude' ? 'Use the Claude Code login already on this computer' : 'Use the Codex login already on this computer (includes its browser and computer-use plugins)';
  }
  function updateRoleHelp() { $('team-add-role-help').textContent = ROLE_HELP[$('team-add-role').value] || ''; }
  function openAdd() {
    lastFocus = document.activeElement;
    updateRoleOptions();
    $('team-add').showModal();
    $('team-add-name').focus();
  }
  function closeAdd(focusTarget) {
    if ($('team-add').open) $('team-add').close();
    (focusTarget || (lastFocus?.isConnected ? lastFocus : $('team-add-open'))).focus();
  }

  function renderAccounts() {
    const list = $('team-account-list');
    list.replaceChildren();
    if (!accounts.length) list.append(el('li', {class: 'side-empty', text: 'No accounts yet. Choose + to add one.'}));
    for (const account of accounts) {
      const roleSelect = el('select', {id: `role-${account.name}`});
      for (const role of meta.roles[account.provider] || []) roleSelect.append(el('option', {value: role, text: meta.labels[role], selected: role === account.role}));
      roleSelect.addEventListener('change', () => attempt(async () => { await hub.setRole({name: account.name, role: roleSelect.value}); announce(`${account.name} is now ${meta.labels[roleSelect.value]}.`); await reloadAccounts(); }).then(r => { if (r === undefined) roleSelect.value = account.role; }));
      const known = statuses.get(account.name), panelId = `acct-panel-${account.name}`;
      const more = el('button', {type: 'button', id: `more-${account.name}`, class: 'icon-btn acct-more','aria-expanded': String(openPanels.has(account.name)), 'aria-controls': panelId, 'aria-label': `Options for ${account.name}`, title: 'Options'}, icon('more'));
      const panel = el('div', {class: 'acct-panel', id: panelId, hidden: !openPanels.has(account.name)},
        el('p', {class: 'account-status', id: `status-${account.name}`, 'data-signed-in': known ? String(known.signedIn) : 'unknown', text: known ? statusText(known) : 'Checking sign-in…'}),
        el('p', {class: 'acct-detail', text: `${PROVIDER[account.provider]} · ${account.existingLogin ? 'this computer’s login' : 'separate profile'}`}),
        el('label', {for: roleSelect.id, text: 'Standing job (optional)'}), roleSelect,
        el('div', {class: 'acct-actions', id: `actions-${account.name}`}));
      more.addEventListener('click', () => {
        const open = panel.hidden;
        panel.hidden = !open; more.setAttribute('aria-expanded', String(open));
        if (open) openPanels.add(account.name); else openPanels.delete(account.name);
      });
      list.append(el('li', {class: 'acct', 'data-provider': account.provider},
        el('div', {class: 'acct-row'}, avatar(account.name, account.provider),
          el('div', {class: 'acct-text'}, el('h3', {text: account.name}),
            el('p', {class: 'acct-sub', id: `sub-${account.name}`})),
          el('span', {class: 'acct-primary', id: `primary-${account.name}`}), more),
        panel));
      setRowStatus(account, known);
      renderAccountActions(account);
    }
    // With several accounts of one CLI, start on whichever has the most usage left
    // (measured from the CLIs' own usage-limit events; limited accounts are skipped).
    for (const provider of ['claude', 'codex']) {
      if (accounts.filter(a => a.provider === provider).length < 2) continue;
      const auto = el('button', {type: 'button', class: 'subtle', text: `Start on the ${PROVIDER[provider]} account with the most usage left`, 'aria-label': `Start a session on the ${PROVIDER[provider]} account with the most usage left`});
      auto.addEventListener('click', () => startSession('auto', auto, {provider}));
      list.append(el('li', {class: 'acct acct-auto', 'data-provider': provider}, auto));
    }
    renderSteps();
  }
  // The visible line is the role; the avatar dot and hidden text carry the sign-in state.
  function shortStatus(account) { return account.role ? meta.labels[account.role] || account.role : PROVIDER[account.provider]; }
  function setRowStatus(account, known) {
    const sub = $(`sub-${account.name}`);
    if (!sub) return;
    const pending = signIns.has(account.name);
    sub.replaceChildren(document.createTextNode(shortStatus(account)), el('span', {class: 'sr-only', text: pending ? ', signing in' : known ? (known.signedIn ? ', signed in' : ', signed out') : ', checking sign-in'}));
    sub.closest('.acct').dataset.signedIn = pending ? 'pending' : known ? String(known.signedIn) : 'unknown';
  }
  function statusText(result) { return result.signedIn ? `Signed in · ${result.detail}` : `Not signed in${result.detail && result.detail !== 'Not signed in' ? ` · ${result.detail}` : ''}`; }
  function renderAccountActions(account) {
    const box = $(`actions-${account.name}`), primaryBox = $(`primary-${account.name}`);
    if (!box || !primaryBox) return;
    const status = statuses.get(account.name), signedIn = status?.signedIn, live = liveSession(account.name);
    const focused = (box.contains(document.activeElement) || primaryBox.contains(document.activeElement)) ? document.activeElement.getAttribute('aria-label') : null;
    let primary = null;
    if (signIns.has(account.name)) {
      primary = el('button', {type: 'button', class: 'pill', text: 'Finish', 'aria-label': `Finish signing in ${account.name}`, title: 'Return to sign-in'});
      primary.addEventListener('click', () => showLoginDialog(account.name));
    } else if (signedIn === false) {
      primary = el('button', {type: 'button', id: `signin-${account.name}`, class: 'pill', text: 'Sign in', 'aria-label': `Sign in ${account.name}`});
      primary.addEventListener('click', () => openLogin(account));
    } else if (signedIn) {
      primary = el('button', {type: 'button', class: live ? 'pill ghost' : 'pill', text: live ? 'Open' : 'Start', 'aria-label': live ? `Open the session for ${account.name}` : `Start a session as ${account.name}`});
      primary.addEventListener('click', () => live ? select(live.info.id, true) : startSession(account.name, primary));
    }
    primaryBox.replaceChildren(...(primary ? [primary] : []));
    const buttons = [];
    if (signedIn && account.role !== 'reviewer') {
      const wt = el('button', {type: 'button', class: 'subtle', text: 'New in worktree', 'aria-label': `Start a session as ${account.name} in a new Git worktree`, title: 'Work on a new branch in a separate folder, in parallel with the main checkout'});
      wt.addEventListener('click', () => startSession(account.name, wt, {worktree: true}));
      buttons.push(wt);
    }
    if (signedIn) {
      const out = el('button', {type: 'button', id: `signin-${account.name}`, class: 'subtle', text: 'Sign out', 'aria-label': `Sign out ${account.name}`});
      out.addEventListener('click', () => signOut(account));
      buttons.push(out);
    }
    const remove = el('button', {type: 'button', class: 'subtle', text: 'Remove', 'aria-label': `Remove ${account.name}`});
    remove.addEventListener('click', () => attempt(async () => {
      if (!(await confirmDialog({title: `Remove ${account.name}?`, body: 'It leaves this list. Its login stays on this computer, so you can add it again later.', ok: 'Remove'}))) return;
      await hub.remove(account.name); statuses.delete(account.name); openPanels.delete(account.name); announce(`${account.name} removed.`); await reloadAccounts(); $('team-add-open').focus();
    }));
    buttons.push(remove);
    box.replaceChildren(...buttons);
    if (focused) ([primary, ...buttons].find(b => b?.getAttribute('aria-label') === focused) || primary || buttons[0]).focus();
  }
  async function loadStatus(name) {
    const result = await hub.status(name).catch(error => ({signedIn: false, detail: clean(error)}));
    statuses.set(name, result);
    const account = accounts.find(a => a.name === name);
    const status = $(`status-${name}`), sub = $(`sub-${name}`);
    if (status) { status.textContent = statusText(result); status.dataset.signedIn = String(result.signedIn); }
    if (sub && account) setRowStatus(account, result);
    if (account) renderAccountActions(account);
    renderSteps();
  }
  async function signOut(account) {
    const body = account.existingLogin
      ? `This is the login ${PROVIDER[account.provider]} itself uses on this computer, so ${PROVIDER[account.provider]} will be signed out there too.`
      : `Its separate profile stays on this computer. You can sign in again at any time.`;
    if (!(await confirmDialog({title: `Sign out ${account.name}?`, body, ok: 'Sign out'}))) return;
    await attempt(async () => { const r = await hub.logout(account.name); announce(r.signedOut ? `${account.name} signed out.` : `Sign-out did not finish: ${r.detail}`); loadStatus(account.name); });
  }

  for (const radio of document.querySelectorAll('input[name=team-add-provider]')) radio.addEventListener('change', updateRoleOptions);
  $('team-add-role').addEventListener('change', updateRoleHelp);
  $('team-add-open').addEventListener('click', openAdd);
  $('team-add-cancel').addEventListener('click', () => closeAdd());
  $('team-add').addEventListener('cancel', event => { event.preventDefault(); closeAdd(); });
  $('team-add-form').addEventListener('submit', event => {
    event.preventDefault();
    attempt(async () => {
      const account = await hub.add({name: $('team-add-name').value.trim(), provider: addProvider(), role: $('team-add-role').value, useExistingLogin: $('team-add-existing').checked});
      $('team-add-name').value = ''; $('team-add-existing').checked = false;
      await reloadAccounts();
      closeAdd($(`more-${account.name}`) || $('team-add-open'));
      announce(`Added ${account.name}. Checking its sign-in.`);
    });
  });

  // ---------------------------------------------------------------- sign-in --
  function loginSteps(provider, mode) {
    const claude = provider === 'claude', device = mode === 'device';
    $('login-step-open-help').textContent = claude ? 'It opens on claude.com in your browser.' : device ? 'It opens on auth.openai.com in your browser.' : 'It opens on auth.openai.com. If no tab appeared, open it here.';
    $('login-step-signin-title').textContent = claude ? 'Sign in with the Claude account for this profile' : 'Sign in with the ChatGPT account for this profile';
    $('login-step-signin-help').textContent = existingHint;
    $('login-step-signin-help').hidden = !existingHint;
    $('login-step-device').hidden = !device;
    $('login-step-code').hidden = !claude;
    $('login-step-wait-help').textContent = claude
      ? 'When the page says you are signed in, this window finishes by itself. You can close it meanwhile; the sign-in keeps waiting.'
      : 'This window finishes by itself. You can close it meanwhile; the sign-in keeps waiting.';
    $('team-login-device-option').hidden = claude || device;
  }
  let existingHint = '';
  // Sign-ins keep running when the dialog closes, so the browser's return to
  // the CLI's local callback still lands. Only "Stop sign-in" cancels one.
  function renderLoginDialog(name) {
    const account = accounts.find(a => a.name === name), entry = signIns.get(name);
    if (!account || !entry) return;
    $('team-login-title').textContent = `Sign in ${account.name}`;
    $('team-login-sub').textContent = PROVIDER[account.provider];
    const mark = $('team-login-avatar'); mark.textContent = account.name.slice(0, 1).toUpperCase(); mark.dataset.provider = account.provider;
    existingHint = account.existingLogin ? `This is the login ${PROVIDER[account.provider]} itself uses on this computer.` : '';
    loginSteps(account.provider, entry.mode);
    const open = $('team-login-open'); open.dataset.url = entry.url || ''; open.disabled = !entry.url;
    const display = $('team-login-code-display');
    display.textContent = entry.userCode || '';
    if (entry.userCode) display.setAttribute('aria-label', `Code: ${entry.userCode.split('').join(' ')}`); else display.removeAttribute('aria-label');
    $('team-login-status').textContent = entry.status;
  }
  function showLoginDialog(name) {
    loginName = name;
    if (!$('team-login').open) { lastFocus = document.activeElement; $('team-login').showModal(); }
    renderLoginDialog(name);
    ($('team-login-open').disabled ? $('team-login-close') : $('team-login-open')).focus();
  }
  function startLogin(name, mode) {
    const account = accounts.find(a => a.name === name);
    signIns.set(name, {provider: account?.provider, mode, url: '', userCode: '', status: mode === 'device' ? 'Getting a device code…' : 'Getting the sign-in page…'});
    refreshSignInRow(name);
    hub.login({name, method: mode === 'device' ? 'device' : undefined}).catch(error => updateSignIn(name, {status: clean(error)}));
  }
  function openLogin(account) {
    if (!signIns.has(account.name)) startLogin(account.name, 'browser');
    showLoginDialog(account.name);
  }
  function updateSignIn(name, change) {
    const entry = signIns.get(name);
    if (!entry) return;
    Object.assign(entry, change);
    if (loginName === name && $('team-login').open) renderLoginDialog(name);
  }
  function refreshSignInRow(name) { const account = accounts.find(a => a.name === name); if (account) { renderAccountActions(account); setRowStatus(account, statuses.get(name)); } }
  function hideLogin() {
    const name = loginName; loginName = null;
    if ($('team-login').open) $('team-login').close();
    if (name && signIns.has(name)) announce(`Sign-in for ${name} keeps waiting in the background. Choose Finish sign-in to return to it.`);
    (lastFocus && lastFocus.isConnected ? lastFocus : $('team-button')).focus();
  }
  function stopLogin() {
    const name = loginName;
    if (name) { signIns.delete(name); hub.loginCancel(name).catch(() => {}); }
    hideLogin();
    if (name) { refreshSignInRow(name); loadStatus(name); announce(`Stopped signing in ${name}.`); }
  }
  $('team-login-close').addEventListener('click', hideLogin);
  $('team-login-stop').addEventListener('click', stopLogin);
  $('team-login').addEventListener('cancel', event => { event.preventDefault(); hideLogin(); });
  $('team-login-open').addEventListener('click', () => attempt(() => hub.openSignIn($('team-login-open').dataset.url)));
  $('team-login-device-option').addEventListener('click', () => {
    if (!loginName) return;
    const name = loginName;
    hub.loginCancel(name).catch(() => {}).then(() => new Promise(r => setTimeout(r, 400))).then(() => {
      startLogin(name, 'device');
      if (loginName === name) renderLoginDialog(name);
    });
    updateSignIn(name, {mode: 'device', url: '', status: 'Getting a device code…'});
    $('team-login-close').focus();
  });
  $('team-login-code-form').addEventListener('submit', event => {
    event.preventDefault();
    const name = loginName;
    hub.loginCode({name, code: $('team-login-code').value}).then(() => { updateSignIn(name, {status: 'Code sent. Finishing sign-in…'}); $('team-login-code').value = ''; }).catch(error => updateSignIn(name, {status: clean(error)}));
  });
  function onLogin(event) {
    const name = event.name;
    if (!signIns.has(name)) return;
    if (event.state === 'url') {
      updateSignIn(name, {url: event.url, status: event.needsCode ? 'Waiting for you to sign in. This finishes by itself.' : 'Waiting for you to finish signing in.'});
      if (loginName === name && $('team-login').open && !$('team-login').contains(document.activeElement)) $('team-login-open').focus();
    } else if (event.state === 'device') {
      updateSignIn(name, {url: event.url, userCode: event.userCode, status: 'Waiting for you to enter the code.'});
    } else if (event.state === 'done') {
      updateSignIn(name, {status: `Signed in${event.detail ? ` · ${event.detail}` : ''}.`});
      signIns.delete(name);
      announce(`${name} signed in.`);
      loadStatus(name);
      if (loginName === name) setTimeout(() => { if (loginName === name) hideLogin(); }, 900);
    } else if (event.state === 'failed' || event.state === 'cancelled') {
      if (event.state === 'failed') { updateSignIn(name, {status: `Sign-in did not finish. ${event.message || ''}`}); announce(`Sign-in for ${name} did not finish.`); }
      const entry = signIns.get(name);
      // A device-code switch cancels the browser sign-in first; that cancel is expected.
      if (event.state === 'cancelled' && entry?.mode === 'device' && !entry.userCode) return;
      signIns.delete(name);
      refreshSignInRow(name);
    }
  }

  // In-app confirmation in place of the native confirm() pop-up.
  function confirmDialog({title, body, ok}) {
    const dialog = $('team-confirm'), back = document.activeElement;
    $('team-confirm-title').textContent = title;
    $('team-confirm-body').textContent = body;
    $('team-confirm-ok').textContent = ok;
    return new Promise(resolve => {
      const done = value => {
        $('team-confirm-ok').onclick = $('team-confirm-cancel').onclick = dialog.oncancel = null;
        if (dialog.open) dialog.close();
        (back?.isConnected ? back : $('team-button')).focus();
        resolve(value);
      };
      $('team-confirm-ok').onclick = () => done(true);
      $('team-confirm-cancel').onclick = () => done(false);
      dialog.oncancel = event => { event.preventDefault(); done(false); };
      dialog.showModal();
      $('team-confirm-cancel').focus();
    });
  }

  // --------------------------------------------------------------- sessions --
  async function startSession(name, button, {worktree = false, provider = ''} = {}) {
    if (!(await refreshWorkspace())) {
      showError('Choose a workspace folder first.');
      $('team-pick-workspace').focus(); return;
    }
    if (button) button.disabled = true;
    await attempt(async () => {
      const info = await hub.start({name, worktree, ...(provider ? {provider} : {})});
      ensureSession(info); select(info.id, true);
      announce(info.worktree ? `Started ${info.account} in a worktree on branch ${info.worktree.branch}.` : `Started a session as ${info.account}.`);
    });
    if (button?.isConnected) button.disabled = false;
  }
  function ensureSession(info) {
    let s = sessions.get(info.id);
    if (!s) {
      s = {info, bubble: null, tools: new Map(), approvals: new Map()};
      s.panel = buildPanel(s);
      $('team-panels').append(s.panel);
      sessions.set(info.id, s);
      hub.options(info.id).then(options => renderOptions(s, options)).catch(() => {});
      hub.loopState(info.id).then(loop => { if (loop?.active) renderLoop(s, loop); }).catch(() => {});
      // A session brought back after a restart: show what it said before this window existed.
      if (info.restored) hub.backlog(info.id).then(r => { for (const e of r?.events || []) onSessionEvent({...e, session: info.id}); }).catch(() => {});
    }
    s.info = info;
    updatePanel(s);
    renderTabs();
    const account = accounts.find(a => a.name === info.account);
    if (account) renderAccountActions(account);
    return s;
  }
  const roleLabel = info => `${info.team ? (info.team.as === 'orchestrator' ? `orchestrator · ${PROVIDER[info.provider]}` : `worker ${info.team.name} → ${info.team.lead}`) : info.bot ? `bot on ${info.account}` : info.role ? meta.labels[info.role] || info.role : PROVIDER[info.provider]}${info.runtime ? ` · on ${info.runtime.name}` : ''}`;
  const nameOf = info => info.bot || info.account;
  function button(text, cls, onClick, props = {}) { const b = el('button', {type: 'button', class: cls, text, ...props}); b.addEventListener('click', onClick); return b; }
  function buildPanel(s) {
    const id = s.info.id;
    const actions = el('div', {class: 'session-actions'});
    if ((s.info.role === 'main' || !s.info.role) && !s.info.team && !s.info.bot) actions.append(
      button('Check with Codex', 'accent', () => runReview(id, 'check')),
      button('Red-team with Codex', '', () => runReview(id, 'redteam')));
    if (s.info.role === 'reviewer' || (s.info.provider === 'codex' && !s.info.team)) actions.append(button('Send findings to lead', 'accent', () => attempt(async () => {
      const live = [...sessions.values()].filter(x => x.info.status !== 'closed' && x.info.id !== id && x.info.role !== 'reviewer');
      const lead = live.find(x => x.info.role === 'main') || live.filter(x => !x.info.team || x.info.team.as === 'orchestrator').pop();
      if (!lead) throw new Error('Start a session that builds first.');
      await hub.findings({reviewer: id, lead: lead.info.id}); select(lead.info.id, true); announce('Findings sent to the lead.');
    })));
    actions.append(
      button('Fork', 'subtle', () => attempt(async () => {
        const info = await hub.fork(id);
        const copy = ensureSession(info);
        copy.title = `${s.title || s.info.account} (fork)`; updatePanelTitle(copy);
        select(info.id, true);
        announce(`Forked into a new session as ${info.account}. The original is unchanged.`);
      }), {title: 'Start a new session from a copy of this conversation', 'aria-label': 'Fork this conversation'}),
      button('Export', 'subtle', () => exportTranscript(s), {title: 'Save this conversation as Markdown', 'aria-label': 'Export transcript'}));
    s.splitButton = button('Side by side', 'subtle', () => toggleSplit(s), {title: 'Show another session beside this one', 'aria-pressed': 'false'});
    actions.append(s.splitButton);
    s.stop = button('Stop', 'danger', () => attempt(() => hub.interrupt(id)), {'aria-label': 'Stop answer'});
    actions.append(s.stop, button('End', 'subtle', () => attempt(async () => {
      await hub.close(id); s.panel.remove(); sessions.delete(id); if (selected === id) selected = null; renderTabs(); scheduleHistory(300);
      const account = accounts.find(a => a.name === s.info.account); if (account) renderAccountActions(account);
      announce('Session ended.');
    }), {'aria-label': 'End session', title: 'End session'}));
    s.log = el('div', {class: 'team-log', role: 'log', 'aria-live': 'off', 'aria-label': `Transcript: ${s.info.account}, ${roleLabel(s.info)}`, tabIndex: 0});
    // Links in answers open in the built-in browser, never inside the app window.
    s.log.addEventListener('click', event => {
      const link = event.target.closest?.('a.md-link');
      if (!link) return;
      event.preventDefault();
      openInBrowser(link.dataset.url);
    });
    s.approvalsBox = el('div', {class: 'approvals'});
    s.working = el('p', {class: 'team-working', hidden: true, 'aria-hidden': 'true'}, el('span', {class: 'pulse'}), el('span', {text: 'Working…'}));
    const textarea = el('textarea', {id: `team-input-${id}`, rows: 2, maxLength: 64000, placeholder: s.info.role === 'operator' ? 'Ask the operator to use the browser or computer' : s.info.role === 'reviewer' ? 'Ask for a review or a red-team pass' : 'Ask the team to build something', 'aria-describedby': `team-hint-${id}`});
    const send = el('button', {type: 'submit', class: 'send-btn', 'aria-label': 'Send', title: 'Send'}, icon('send'));
    // Model, effort and permission mode, filled from what the CLI reports.
    s.pickMode = el('select', {class: 'pick pick-mode', id: `team-mode-${id}`, 'aria-label': 'Permission mode', hidden: true});
    s.pickModel = el('select', {class: 'pick', id: `team-model-${id}`, 'aria-label': 'Model', hidden: true});
    s.pickEffort = el('select', {class: 'pick', id: `team-effort-${id}`, 'aria-label': 'Reasoning effort', hidden: true});
    for (const [select, key] of [[s.pickMode, 'mode'], [s.pickModel, 'model'], [s.pickEffort, 'effort']]) select.addEventListener('change', () => changeSetting(s, key, select));
    s.menu = el('ul', {class: 'command-menu', id: `team-commands-${id}`, role: 'listbox', 'aria-label': 'Slash commands', hidden: true});
    textarea.setAttribute('aria-autocomplete', 'list');
    textarea.setAttribute('aria-controls', s.menu.id);
    s.attachments = [];
    s.attachRow = el('ul', {class: 'attachments', 'aria-label': 'Attachments', hidden: true});
    const picker = el('input', {type: 'file', multiple: true, hidden: true, tabIndex: -1, 'aria-hidden': 'true'});
    picker.addEventListener('change', () => { addFiles(s, [...picker.files]); picker.value = ''; });
    const attach = button('', 'icon-btn attach-btn', () => picker.click(), {'aria-label': 'Attach images or files', title: 'Attach images or files (or paste / drop them here)'});
    attach.append(icon('clip'));
    s.attachButton = attach;
    const mic = button('', 'icon-btn mic-btn', () => dictateInto(s), {'aria-label': 'Dictate a message', title: 'Dictate a message (speak, then pause)', 'aria-pressed': 'false'});
    mic.append(icon('mic'));
    s.micButton = mic;
    textarea.addEventListener('paste', event => {
      const files = [...(event.clipboardData?.files || [])];
      if (!files.length) return;
      event.preventDefault();
      addFiles(s, files);
    });
    const form = el('form', {class: 'team-composer'},
      picker, s.attachRow,
      el('label', {for: textarea.id, class: 'sr-only', text: `Message to ${s.info.account}`}), textarea,
      el('div', {class: 'composer-actions'},
        el('div', {class: 'composer-controls'}, attach, mic, s.pickMode),
        s.hint = el('span', {class: 'composer-hint', id: `team-hint-${id}`}),
        s.pickModel, s.pickEffort, send));
    textarea.addEventListener('keydown', event => {
      if (menuKey(s, event)) return;
      if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
        event.preventDefault();
        // While working: Enter queues; Ctrl+Enter steers Codex's running turn.
        s.submitMode = (event.ctrlKey || event.metaKey) && s.info.status === 'running' && s.options?.canSteer ? 'steer' : '';
        form.requestSubmit();
      }
    });
    textarea.addEventListener('input', () => updateMenu(s));
    textarea.addEventListener('blur', () => setTimeout(() => closeMenu(s), 150));
    form.addEventListener('submit', event => {
      event.preventDefault();
      let text = textarea.value;
      if (!text.trim()) return;
      closeMenu(s);
      // Overkill's own slash commands run here instead of being sent.
      const slash = /^\/([\w-]+)\s*$/.exec(text.trim());
      const local = slash && appCommands(s).find(c => c.name === slash[1]);
      if (local && !s.attachments.length) { textarea.value = ''; local.run(s); return; }
      // An extension's slash command: the extension fills in its prompt and sends it.
      const extCall = /^\/([a-z][a-z0-9-]*)(?:\s+([\s\S]*))?$/.exec(text.trim());
      if (extCall && !s.attachments.length && !appCommands(s).some(c => c.name === extCall[1]) && !savedPrompts.some(p => p.name === extCall[1]) && extSlash.some(c => c.name === extCall[1])) {
        textarea.value = '';
        attempt(() => window.overkill.extensions.runSlash({name: extCall[1], session: s.info.id, input: extCall[2] || ''}));
        return;
      }
      const savedCall = /^\/([a-z0-9][a-z0-9-]*)(?:\s+([\s\S]*))?$/.exec(text.trim());
      const savedPrompt = savedCall && !appCommands(s).some(c => c.name === savedCall[1]) && savedPrompts.find(p => p.name === savedCall[1]);
      if (savedPrompt) text = expandPrompt(savedPrompt.text, savedCall[2]);
      const sent = s.attachments.slice();
      const pages = sent.filter(a => a.url).map(a => `- ${a.title ? `${a.title} — ` : ''}${a.url}`);
      if (pages.length) text += `\n\nAttached ${pages.length === 1 ? 'a screenshot' : 'screenshots'} of:\n${pages.join('\n')}`;
      for (const a of sent.filter(a => a.kind === 'text')) {
        const fence = '`'.repeat(Math.max(3, ...[...a.text.matchAll(/`{3,}/g)].map(m => m[0].length + 1)));
        text += `\n\nAttached file \`${a.title}\`:\n${fence}\n${a.text.replace(/\n$/, '')}\n${fence}`;
      }
      if (text.length > 64000) { showError('The message with its attached files is over 64,000 characters. Remove a file or attach a shorter one.'); return; }
      const mode = s.submitMode; s.submitMode = '';
      attempt(async () => {
        const result = await hub.send({session: id, text, images: sent.filter(a => a.path).map(a => a.path), mode: mode || undefined});
        textarea.value = ''; s.attachments = s.attachments.filter(a => !sent.includes(a)); renderAttachments(s);
        if (result?.queued) announce(mode === 'steer' ? 'This turn cannot be steered, so the message was queued instead.' : 'Queued. It is sent when the current answer finishes.');
        else if (result?.steered) announce('Sent to the running answer.');
      });
    });
    s.textarea = textarea; s.send = send; s.basePlaceholder = textarea.placeholder;
    s.queueList = el('ul', {class: 'queue-list', 'aria-label': 'Queued messages', hidden: true});
    s.usage = el('span', {class: 'usage-meter', hidden: true});
    s.contextMeter = button('', 'context-meter', () => attempt(async () => {
      const ok = await confirmDialog({title: 'Compact this conversation?', body: `${s.info.account} will summarise the conversation so far to free up context. Details from early turns may be lost.`, ok: 'Compact'});
      if (ok) { await hub.compact(s.info.id); announce('Compacting the conversation.'); }
    }), {hidden: true});
    s.mcpChip = button('', 'chip chip-mcp', () => showMcp(s), {hidden: true});
    s.statsChip = button('', 'chip chip-stats', () => openUsage(), {hidden: true, title: 'Usage and cost'});
    s.rulesChip = button('', 'chip chip-rules', () => showRules(s), {hidden: true, title: 'Approvals allowed automatically in this session'});
    const chips = el('div', {class: 'context-chips'}, s.usage, s.contextMeter, s.statsChip, s.rulesChip, s.mcpChip,
      el('span', {class: 'chip', 'data-provider': s.info.provider}, el('span', {class: 'chip-dot', 'aria-hidden': 'true'}), el('span', {text: PROVIDER[s.info.provider]})),
      s.info.worktree
        ? button('', 'chip chip-folder chip-worktree', () => showWorktree(s), {title: s.info.worktree.path, 'aria-label': `Worktree on branch ${s.info.worktree.branch}. Show worktree actions.`})
        : el('span', {class: 'chip chip-folder'}, icon('folder'), el('span', {class: 'sr-only', text: 'Workspace: '}), el('span', {text: folder ? folderName() : 'No folder'})));
    if (s.info.worktree) chips.lastChild.append(el('span', {class: 'branch-mark', 'aria-hidden': 'true', text: '⑂'}), el('span', {text: s.info.worktree.branch}));
    const panel = el('section', {class: 'team-panel', role: 'tabpanel', id: `team-panel-${id}`, 'aria-labelledby': `team-tab-${id}`, hidden: true, 'data-provider': s.info.provider},
      el('div', {class: 'panel-top'},
        el('div', {class: 'panel-title'}, el('h2', {text: nameOf(s.info)}), el('span', {class: 'panel-role', text: roleLabel(s.info)}),
          el('span', {class: 'panel-conversation', hidden: true}),
          el('span', {class: 'state-badge', id: `team-state-${id}`})),
        actions),
      s.log,
      el('div', {class: 'dock'}, s.approvalsBox, s.working, s.queueList, chips, s.menu, form));
    panel.addEventListener('focusin', () => { if (splitWith && selected !== id && (splitWith === id)) select(id, false); });
    // Drop images or files anywhere on the session.
    let depth = 0;
    const hasFiles = event => [...(event.dataTransfer?.types || [])].includes('Files');
    panel.addEventListener('dragenter', event => { if (!hasFiles(event)) return; event.preventDefault(); depth++; form.dataset.drop = 'true'; });
    panel.addEventListener('dragover', event => { if (!hasFiles(event)) return; event.preventDefault(); event.dataTransfer.dropEffect = 'copy'; });
    panel.addEventListener('dragleave', () => { depth = Math.max(0, depth - 1); if (!depth) delete form.dataset.drop; });
    panel.addEventListener('drop', event => {
      if (!hasFiles(event)) return;
      event.preventDefault(); depth = 0; delete form.dataset.drop;
      addFiles(s, [...event.dataTransfer.files]);
    });
    return panel;
  }

  // Images go to the CLI as images; text files are added to the message.
  const TEXT_EXT = /\.(txt|md|markdown|json|jsonc|ya?ml|toml|ini|cfg|conf|env\.example|csv|tsv|log|xml|html?|css|scss|less|js|mjs|cjs|jsx|ts|tsx|vue|svelte|py|rb|go|rs|java|kt|kts|swift|c|h|cc|cpp|hpp|cs|php|sh|bash|zsh|ps1|bat|sql|graphql|gql|proto|lua|r|dart|scala|ex|exs|erl|hs|ml|clj|el|vim|dockerfile|makefile|gradle|tf|hcl|diff|patch|svg)$/i;
  const MAX_TEXT = 48 * 1024;
  const sizeLabel = n => n < 1024 ? `${n} B` : n < 1024 * 1024 ? `${(n / 1024).toFixed(n < 10240 ? 1 : 0)} KB` : `${(n / 1048576).toFixed(1)} MB`;
  async function addFiles(s, files) {
    if (!files.length) return;
    if (s.info.status === 'closed') { showError('This session has ended. Start a new one to attach files.'); return; }
    const added = [], problems = [];
    for (const file of files) {
      const name = file.name || 'pasted image';
      try {
        if (s.attachments.length + added.length >= 8) throw new Error('at most 8 attachments per message');
        if (/^image\/(png|jpeg|gif|webp)$/.test(file.type)) {
          if (file.size > 10 * 1024 * 1024) throw new Error('images must be under 10 MB');
          const saved = await hub.saveImage({name, data: await file.arrayBuffer()});
          added.push({kind: 'image', path: saved.path, title: saved.name, preview: saved.preview, detail: sizeLabel(saved.size)});
        } else if (file.type.startsWith('text/') || /^application\/(json|xml|javascript|x-sh|sql|yaml|toml)/.test(file.type) || TEXT_EXT.test(name) || /^(Dockerfile|Makefile|\.\w+rc|\.gitignore|\.editorconfig)$/i.test(name)) {
          if (file.size > MAX_TEXT) throw new Error(`text files are added to the message, so keep them under ${sizeLabel(MAX_TEXT)}`);
          const text = await file.text();
          if (text.includes('\u0000')) throw new Error('it looks like a binary file');
          added.push({kind: 'text', title: name, text, detail: `${sizeLabel(file.size)} · text`});
        } else if (file.type.startsWith('image/')) throw new Error('only PNG, JPEG, GIF and WebP images can be attached');
        else throw new Error('only images and text files can be attached; put other files in the workspace and mention their path');
      } catch (error) { problems.push(`${name}: ${clean(error).replace(/\.+$/, '')}`); }
    }
    if (added.length) {
      s.attachments.push(...added); renderAttachments(s);
      announce(`Attached ${added.map(a => a.title).join(', ')}.`);
    }
    showError(problems.length ? `Could not attach ${problems.join('; ')}.` : '');
    s.textarea.focus();
  }

  function renderAttachments(s) {
    s.attachRow.replaceChildren(...s.attachments.map((a, i) => {
      const label = a.title || a.url || 'Image';
      const remove = button('', 'icon-btn attach-remove', () => {
        s.attachments.splice(i, 1); renderAttachments(s); s.textarea.focus(); announce(`Removed ${label}.`);
      }, {'aria-label': `Remove ${label}`, title: 'Remove'});
      remove.append(icon('close'));
      const sub = a.url || a.detail;
      return el('li', {class: 'attachment', 'data-kind': a.kind || 'image'},
        a.preview ? el('img', {src: a.preview, alt: ''}) : el('span', {class: 'attach-icon', 'aria-hidden': 'true'}, icon(a.kind === 'text' ? 'file' : 'image')),
        el('span', {class: 'attach-text'}, el('span', {class: 'attach-title', text: label}), sub ? el('span', {class: 'attach-url', text: sub}) : null),
        remove);
    }));
    s.attachRow.hidden = s.attachments.length === 0;
  }

  // ------------------------------------------------ model, effort and mode --
  const EFFORT_LABEL = {none: 'No reasoning', minimal: 'Minimal', low: 'Low', medium: 'Medium', high: 'High', xhigh: 'Extra high', max: 'Max'};
  const effortLabel = value => EFFORT_LABEL[value] || value.charAt(0).toUpperCase() + value.slice(1);
  function fill(select, items, value) {
    select.replaceChildren(...items.map(item => el('option', {value: item.value, text: item.label, title: item.description || '', selected: item.value === value})));
    if (!items.some(item => item.value === value) && items.length) select.value = items[0].value;
  }
  function renderOptions(s, options) {
    if (!options) return;
    s.options = options;
    const {settings, choices} = options;
    fill(s.pickModel, choices.models, settings.model);
    s.pickModel.hidden = choices.models.length === 0;
    const model = choices.models.find(m => m.value === settings.model);
    const efforts = model?.efforts || [];
    // Claude Code has a "use the default" effort; Codex models name their default, so select it.
    const effortItems = efforts.map(e => ({value: e, label: effortLabel(e)}));
    if (s.info.provider === 'claude') fill(s.pickEffort, [{value: '', label: 'Default effort'}, ...effortItems], settings.effort);
    else fill(s.pickEffort, effortItems, settings.effort || model?.defaultEffort || efforts[0]);
    s.pickEffort.hidden = efforts.length === 0;
    fill(s.pickMode, choices.modes, settings.mode);
    s.pickMode.hidden = choices.modes.length === 0;
    s.pickMode.disabled = !!options.lockedMode;
    s.pickMode.title = options.lockedMode ? 'Reviewers stay read-only' : choices.modes.find(m => m.value === settings.mode)?.description || '';
    s.pickMode.dataset.mode = settings.mode;
    if (options.usage) renderUsage(s, options.usage);
    if (options.context) renderContext(s, options.context);
    if (options.mcp?.length) renderMcp(s, options.mcp);
    if (options.rules?.length) renderRules(s, options.rules);
    if (options.stats?.turns) renderStats(s, options.stats);
    if (options.queue) renderQueue(s, options.queue);
    updatePanel(s);
  }
  async function changeSetting(s, key, select) {
    const value = select.value, previous = s.options?.settings?.[key] ?? '';
    if (key === 'mode' && (value === 'bypassPermissions' || value === 'full')) {
      const ok = await confirmDialog({title: 'Turn on full access?', body: `${s.info.account} will run commands and change files without asking you first. Use this only in a workspace you trust.`, ok: 'Turn on'});
      if (!ok) { select.value = previous; return; }
    }
    const result = await attempt(() => hub.configure({session: s.info.id, [key]: value}));
    if (result) {
      renderOptions(s, result);
      const label = select.selectedOptions[0]?.textContent || value;
      announce(`${s.info.account}: ${key === 'mode' ? 'permission mode' : key === 'effort' ? 'reasoning effort' : 'model'} set to ${label}. It applies from the next message.`);
    } else select.value = previous;
  }

  // ------------------------------------------------------- slash commands --
  let extSlash = [];
  const refreshExtSlash = () => window.overkill.extensions.slash().then(list => { extSlash = list; }).catch(() => {});
  refreshExtSlash();
  hub.onEvent(event => { if (event.type === 'ext_event' && event.name === 'change') refreshExtSlash(); });
  function closeMenu(s) { if (!s.menu.hidden) { s.menu.hidden = true; s.menu.replaceChildren(); s.textarea.removeAttribute('aria-activedescendant'); } s.menuItems = []; }
  // Overkill's own commands, available for both CLIs. A CLI command of the
  // same name wins (Claude Code runs /compact itself), except where noted.
  const APP_COMMANDS = [
    {name: 'fork', description: 'Start a new session from a copy of this conversation', run: s => s.panel.querySelector('[aria-label="Fork this conversation"]')?.click()},
    {name: 'export', description: 'Save this conversation as Markdown', run: s => exportTranscript(s), override: true},
    {name: 'export-html', description: 'Save this conversation as a web page', run: s => exportHtml(s)},
    {name: 'compact', description: 'Summarise the conversation so far to free up context', run: s => attempt(async () => { await hub.compact(s.info.id); announce('Compacting the conversation.'); })},
    {name: 'new', description: 'Start a fresh session with this account', run: s => startSession(s.info.account), override: true},
    {name: 'check', description: 'Ask a Codex reviewer to check the changes in this workspace', run: s => runReview(s.info.id, 'check'), lead: true},
    {name: 'redteam', description: 'Ask a Codex reviewer to try to break the changes', run: s => runReview(s.info.id, 'redteam'), lead: true},
    {name: 'browser', description: 'Open the built-in browser', run: () => { if (pane.hidden) setBrowserOpen(true); else address.focus(); }},
    {name: 'worktree', description: 'Start a parallel session on a new branch in its own Git worktree', run: s => startSession(s.info.account, null, {worktree: true}), builder: true},
    {name: 'terminal', description: 'Open the terminal drawer', run: () => setTerminalOpen(true)},
    {name: 'loop', description: 'Keep working on a task over several turns until it is done', run: s => openLoop(s), override: true},
    {name: 'goal', description: 'Work toward a goal; a judge model checks each answer and sends back what is missing', run: s => openLoop(s, 'judge'), override: true},
    {name: 'limits', description: 'Set a budget and a tool-call limit for this session', run: s => openLimits(s)},
  ];
  function appCommands(s) {
    const cli = new Set((s.options?.choices?.commands || []).map(c => c.name));
    return APP_COMMANDS.filter(c => (!c.lead || s.info.role === 'main' || !s.info.role) && (!c.builder || s.info.role !== 'reviewer') && (c.override || !cli.has(c.name)));
  }
  function allCommands(s) {
    const app = appCommands(s).map(c => ({name: c.name, description: c.description, hint: '', app: true}));
    const names = new Set(app.map(c => c.name));
    const saved = savedPrompts.filter(p => !names.has(p.name)).map(p => ({name: p.name, description: p.description || p.text.split('\n')[0].slice(0, 120), hint: p.text.includes('$ARGUMENTS') ? '<arguments>' : '', saved: true}));
    for (const p of saved) names.add(p.name);
    const ext = extSlash.filter(c => !names.has(c.name)).map(c => ({name: c.name, description: `${c.description} · ${c.extension}`, hint: ''}));
    for (const c of ext) names.add(c.name);
    return app.concat(saved, ext, (s.options?.choices?.commands || []).filter(c => !names.has(c.name)));
  }
  function updateMenu(s) {
    const caret = s.textarea.selectionStart ?? s.textarea.value.length;
    const before = s.textarea.value.slice(0, caret);
    const at = /(^|\s)@([^\s@]*)$/.exec(before);
    if (at && folder) return updateFileMenu(s, at[2], caret - at[2].length - 1);
    const commands = allCommands(s);
    const match = /^\/([^\s]*)$/.exec(s.textarea.value);
    if (!commands.length || !match) return closeMenu(s);
    const query = match[1].toLowerCase();
    const items = commands.filter(c => c.name.toLowerCase().startsWith(query))
      .concat(commands.filter(c => !c.name.toLowerCase().startsWith(query) && c.name.toLowerCase().includes(query))).slice(0, 8);
    if (!items.length) return closeMenu(s);
    showMenu(s, 'slash', items.map(c => ({value: c.name, label: `/${c.name}`, hint: c.hint, description: c.app ? `${c.description} · Overkill` : c.description})));
  }
  let fileQuery = 0;
  async function updateFileMenu(s, query, start) {
    const ticket = ++fileQuery;
    let files = [];
    try { files = await hub.files(query); } catch { files = []; }
    if (ticket !== fileQuery) return;
    if (!files.length) return closeMenu(s);
    s.mentionStart = start;
    showMenu(s, 'file', files.map(f => ({value: f, label: f.slice(f.lastIndexOf('/') + 1), description: f.includes('/') ? f.slice(0, f.lastIndexOf('/')) : ''})));
  }
  function showMenu(s, mode, items) {
    s.menuMode = mode; s.menuItems = items; s.menuIndex = 0;
    s.menu.setAttribute('aria-label', mode === 'file' ? 'Files' : 'Slash commands');
    s.menu.dataset.mode = mode;
    s.menu.replaceChildren(...items.map((c, i) => {
      const option = el('li', {role: 'option', id: `${s.menu.id}-${i}`, 'aria-selected': String(i === 0)},
        mode === 'file' ? icon('file') : null,
        el('span', {class: 'command-name', text: c.label}), c.hint ? el('span', {class: 'command-hint', text: ` ${c.hint}`}) : null,
        el('span', {class: 'command-desc', text: c.description}));
      option.addEventListener('mousedown', event => { event.preventDefault(); pickCommand(s, i); });
      return option;
    }));
    s.menu.hidden = false;
    s.textarea.setAttribute('aria-activedescendant', `${s.menu.id}-0`);
  }
  function moveMenu(s, step) {
    const count = s.menuItems.length;
    s.menuIndex = (s.menuIndex + step + count) % count;
    [...s.menu.children].forEach((li, i) => li.setAttribute('aria-selected', String(i === s.menuIndex)));
    s.menu.children[s.menuIndex].scrollIntoView({block: 'nearest'});
    s.textarea.setAttribute('aria-activedescendant', `${s.menu.id}-${s.menuIndex}`);
  }
  function pickCommand(s, index) {
    const item = s.menuItems[index];
    if (!item) return;
    if (s.menuMode === 'file') {
      const value = s.textarea.value, caret = s.textarea.selectionStart ?? value.length;
      const insert = `@${/\s/.test(item.value) ? `"${item.value}"` : item.value} `;
      s.textarea.value = value.slice(0, s.mentionStart) + insert + value.slice(caret);
      const pos = s.mentionStart + insert.length;
      closeMenu(s); s.textarea.focus(); s.textarea.setSelectionRange(pos, pos);
      announce(`Mentioned ${item.value}.`);
      return;
    }
    s.textarea.value = `/${item.value} `;
    closeMenu(s);
    s.textarea.focus();
  }
  function menuKey(s, event) {
    if (s.menu.hidden || !s.menuItems?.length) return false;
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') { event.preventDefault(); moveMenu(s, event.key === 'ArrowDown' ? 1 : -1); return true; }
    if ((event.key === 'Enter' && !event.shiftKey) || event.key === 'Tab') { event.preventDefault(); pickCommand(s, s.menuIndex); return true; }
    if (event.key === 'Escape') { event.preventDefault(); closeMenu(s); return true; }
    return false;
  }
  function updatePanel(s) {
    const st = s.info.status, badge = $(`team-state-${s.info.id}`);
    if (badge) { badge.textContent = STATUS[st] || st; badge.dataset.state = st; }
    if (s.stop) s.stop.hidden = st !== 'running';
    if (s.working) s.working.hidden = st !== 'running' || s.approvals.size > 0;
    // The composer stays open while working: messages then queue (or steer Codex).
    if (s.send) s.send.disabled = s.textarea.disabled = st === 'closed';
    if (s.send) { const label = st === 'running' ? 'Queue message' : 'Send'; s.send.setAttribute('aria-label', label); s.send.title = label; s.send.dataset.mode = st === 'running' ? 'queue' : 'send'; }
    if (s.hint) {
      const steer = s.options?.canSteer;
      s.hint.textContent = st === 'running'
        ? (steer ? 'Enter to queue · Ctrl+Enter to steer now' : 'Enter to queue · runs after this answer')
        : '/ for commands · @ for files · Enter to send';
    }
    if (s.textarea) s.textarea.placeholder = st === 'running' ? 'Queue a follow-up while it works' : s.basePlaceholder || s.textarea.placeholder;
  }
  function renderQueue(s, items) {
    s.queueItems = items || [];
    s.queueList.replaceChildren(...s.queueItems.map((q, i) => {
      const remove = button('', 'icon-btn', () => attempt(async () => { await hub.unqueue({session: s.info.id, id: q.id}); announce('Removed from the queue.'); s.textarea.focus(); }), {'aria-label': `Remove queued message ${i + 1}`, title: 'Remove from queue'});
      remove.append(icon('close'));
      const actions = el('div', {class: 'queue-actions'});
      if (s.options?.canSteer && i === 0) actions.append(button('Steer now', 'pill ghost', () => attempt(async () => {
        const r = await hub.unqueue({session: s.info.id, id: q.id, steer: true});
        announce(r?.steered ? 'Sent to the running answer.' : 'This turn cannot be steered; the message stays queued.');
      }), {'aria-label': `Steer now with queued message ${i + 1}`}));
      actions.append(remove);
      return el('li', {class: 'queued'},
        el('span', {class: 'queued-label', text: i === 0 ? 'Next' : `${i + 1}`}),
        el('span', {class: 'queued-text', text: q.text, title: q.text}),
        q.images ? el('span', {class: 'queued-meta', text: q.images === 1 ? '1 image' : `${q.images} images`}) : null,
        actions);
    }));
    s.queueList.hidden = s.queueItems.length === 0;
  }
  function relTime(ms) {
    const mins = Math.round((ms - Date.now()) / 60000);
    if (mins <= 0) return 'soon';
    if (mins < 60) return `in ${mins} min`;
    if (mins < 60 * 24) return `in ${Math.round(mins / 60)} h`;
    return new Date(ms).toLocaleString(undefined, {weekday: 'short', hour: 'numeric', minute: '2-digit'});
  }
  const tokens = n => n >= 1e6 ? `${(n / 1e6).toFixed(1)}M` : n >= 1000 ? `${Math.round(n / 1000)}k` : String(n);
  function renderContext(s, ctx) {
    if (!ctx?.used) { s.contextMeter.hidden = true; return; } // unknown until the next turn (e.g. just compacted)
    const pct = ctx.window ? Math.min(100, Math.round(ctx.used / ctx.window * 100)) : null;
    const fill = el('span', {class: 'usage-fill'});
    fill.style.width = `${pct ?? 0}%`;
    s.contextMeter.replaceChildren(el('span', {class: 'usage-label', text: 'Context'}),
      pct !== null ? el('span', {class: 'usage-bar', 'aria-hidden': 'true'}, fill) : null,
      el('span', {class: 'usage-pct', text: pct !== null ? `${pct}%` : tokens(ctx.used)}));
    s.contextMeter.dataset.level = pct >= 90 ? 'bad' : pct >= 75 ? 'warn' : 'ok';
    const label = `Context: ${tokens(ctx.used)}${ctx.window ? ` of ${tokens(ctx.window)} tokens (${pct}%)` : ' tokens'} in use. Select to compact.`;
    s.contextMeter.setAttribute('aria-label', label); s.contextMeter.title = label;
    s.contextMeter.hidden = false;
  }
  function renderUsage(s, usage) {
    const windows = usage?.windows || [];
    s.usage.hidden = windows.length === 0;
    if (!windows.length) return;
    const worst = Math.max(...windows.map(w => w.usedPercent));
    s.usage.dataset.level = usage.limited || worst >= 95 ? 'bad' : worst >= 80 ? 'warn' : 'ok';
    s.usage.replaceChildren(...windows.map(w => {
      const fill = el('span', {class: 'usage-fill'});
      fill.style.width = `${Math.max(0, Math.min(100, w.usedPercent))}%`; // CSSOM, allowed by the CSP
      return el('span', {class: 'usage-window', 'data-level': w.limited || w.usedPercent >= 95 ? 'bad' : w.usedPercent >= 80 ? 'warn' : 'ok', title: `${w.label} limit: ${w.usedPercent}% used${w.resetsAt ? `, resets ${relTime(w.resetsAt)}` : ''}`},
        el('span', {class: 'usage-label', text: w.label}),
        el('span', {class: 'usage-bar', 'aria-hidden': 'true'}, fill),
        el('span', {class: 'usage-pct', text: `${w.usedPercent}%`}),
        el('span', {class: 'sr-only', text: ` used${w.resetsAt ? `, resets ${relTime(w.resetsAt)}` : ''}.`}));
    }));
    const was = s.usageLevel; s.usageLevel = s.usage.dataset.level;
    if (selected === s.info.id && was && was !== s.usageLevel && s.usageLevel !== 'ok') announce(`${s.info.account} has used ${worst}% of a usage limit.`);
  }
  function renderTabs() {
    const tabs = $('team-tabs');
    const focusedTab = tabs.contains(document.activeElement) ? document.activeElement.id : null;
    tabs.replaceChildren();
    const list = [...sessions.values()];
    $('team-empty').hidden = list.length > 0;
    $('team-no-sessions').hidden = list.length > 0;
    if (!selected || !sessions.has(selected)) selected = list[0]?.info.id || null;
    if (splitWith && (!sessions.has(splitWith) || splitWith === selected)) splitWith = null;
    $('team-panels').classList.toggle('split', !!splitWith);
    for (const s of list) {
      const active = s.info.id === selected, waiting = s.approvals.size;
      const tab = el('button', {type: 'button', role: 'tab', id: `team-tab-${s.info.id}`, 'aria-controls': `team-panel-${s.info.id}`, 'aria-selected': String(active), tabIndex: active ? 0 : -1, 'data-state': waiting ? 'waiting' : s.info.status, 'data-provider': s.info.provider},
        el('span', {class: 'dot', 'aria-hidden': 'true'}),
        el('span', {class: 'tab-text'}, el('span', {class: 'tab-name', text: nameOf(s.info)}), el('span', {class: 'tab-role', text: ` ${roleLabel(s.info)}`})),
        waiting ? el('span', {class: 'count', text: String(waiting)}) : null,
        el('span', {class: 'sr-only', text: waiting ? `, ${waiting} waiting for approval` : s.info.status === 'running' ? ', working' : ''}));
      tab.addEventListener('click', () => select(s.info.id, false));
      if (s.info.id === splitWith) { tab.classList.add('split-partner'); tab.title = 'Shown side by side'; }
      tabs.append(tab);
      s.panel.hidden = !active && s.info.id !== splitWith;
      s.panel.dataset.focus = String(active && !!splitWith);
      if (s.splitButton) { s.splitButton.setAttribute('aria-pressed', String(!!splitWith && (active || s.info.id === splitWith))); s.splitButton.textContent = splitWith && (active || s.info.id === splitWith) ? 'Single view' : 'Side by side'; }
    }
    if (focusedTab) $(focusedTab)?.focus();
  }
  $('team-tabs').addEventListener('keydown', event => {
    const tabs = [...$('team-tabs').querySelectorAll('[role=tab]')];
    const index = tabs.indexOf(document.activeElement);
    if (index < 0) return;
    const next = {ArrowDown: index + 1, ArrowRight: index + 1, ArrowUp: index - 1, ArrowLeft: index - 1, Home: 0, End: tabs.length - 1}[event.key];
    if (next === undefined) return;
    event.preventDefault();
    const tab = tabs[(next + tabs.length) % tabs.length];
    select(tab.id.replace('team-tab-', ''), false);
    $(tab.id).focus();
  });
  // Side by side: the selected session plus one partner. Selecting the
  // partner (or working in it) swaps which of the two is selected.
  let splitWith = null, lastSelected = null;
  function select(id, focusInput) {
    if (id !== selected) { if (splitWith === id) splitWith = selected; lastSelected = selected; }
    selected = id; renderTabs();
    if (focusInput) sessions.get(id)?.textarea.focus();
  }
  function setSplit(partner) {
    splitWith = partner && partner !== selected && sessions.has(partner) ? partner : null;
    renderTabs();
    const p = splitWith && sessions.get(splitWith);
    announce(p ? `${p.info.account} is shown beside ${sessions.get(selected)?.info.account}.` : 'Showing one session.');
  }
  function toggleSplit(s) {
    if (splitWith) { setSplit(null); return; }
    const others = [...sessions.values()].filter(x => x.info.id !== s.info.id && x.info.status !== 'closed');
    const partner = others.find(x => x.info.id === lastSelected) || others[others.length - 1];
    if (!partner) { showError('Start or open another session first, then show them side by side.'); return; }
    if (selected !== s.info.id) select(s.info.id, false);
    setSplit(partner.info.id);
  }
  async function runReview(leadId, mode) {
    await attempt(async () => {
      const r = await hub.review({lead: leadId, mode});
      announce(`${mode === 'redteam' ? 'Red-team' : 'Review'} started on ${r.account}.`);
      const info = (await hub.sessions()).find(x => x.id === r.reviewer);
      if (info) ensureSession(info);
      select(r.reviewer, false);
      $(`team-tab-${r.reviewer}`)?.focus();
    });
  }

  // Transcript rendering.
  const nearBottom = s => s.log.scrollHeight - s.log.scrollTop - s.log.clientHeight < 240;
  function entry(s, cls, heading, body, extra) {
    const stick = nearBottom(s);
    const quiet = cls === 'user' || cls === 'assistant';
    const article = el('article', {class: `team-entry ${cls}`}, heading ? el('h3', {class: quiet ? 'sr-only' : '', text: heading}) : null, body, extra);
    s.log.append(article);
    if (stick) s.log.scrollTop = s.log.scrollHeight;
    return article;
  }
  // Answers are re-rendered as Markdown at most once per frame while streaming.
  const md = window.overkillMarkdown;
  const copyText = text => window.overkill.copyText(text).then(() => announce('Copied.'));
  function paintAnswer(s, target, now) {
    const draw = () => {
      target.frame = 0;
      const stick = nearBottom(s);
      target.node.replaceChildren(md.render(target.text, {onCopy: copyText}));
      if (stick) s.log.scrollTop = s.log.scrollHeight;
    };
    if (now) { cancelAnimationFrame(target.frame); draw(); }
    else if (!target.frame) target.frame = requestAnimationFrame(draw);
  }
  function endThinking(s) {
    const t = s.thinking;
    if (!t) return;
    s.thinking = null;
    const secs = Math.max(1, Math.round((Date.now() - t.started) / 1000));
    t.label.textContent = `Thought for ${secs}s`;
    t.node.dataset.live = 'false';
  }
  const PLAN_STATE = {completed: 'Done', in_progress: 'In progress', pending: 'To do'};
  function renderPlan(s, e) {
    if (!e.items?.length) return;
    let card = s.planCard;
    if (!card || !card.node.isConnected) {
      card = {title: el('h3', {class: 'plan-title'}), count: el('span', {class: 'plan-count'}), note: el('p', {class: 'plan-note', hidden: true}), list: el('ol', {class: 'plan-list'})};
      card.node = el('section', {class: 'team-plan', 'aria-label': 'Plan'}, el('div', {class: 'plan-head'}, card.title, card.count), card.note, card.list);
      const stick = nearBottom(s); s.log.append(card.node); if (stick) s.log.scrollTop = s.log.scrollHeight;
      s.planCard = card;
    }
    const done = e.items.filter(i => i.status === 'completed').length;
    card.title.textContent = done === e.items.length ? 'Plan complete' : 'Plan';
    card.count.textContent = `${done} of ${e.items.length} done`;
    card.note.textContent = e.explanation || ''; card.note.hidden = !e.explanation;
    card.list.replaceChildren(...e.items.map(item => el('li', {'data-status': item.status},
      el('span', {class: 'plan-box', 'aria-hidden': 'true'}), el('span', {class: 'sr-only', text: `${PLAN_STATE[item.status]}: `}), el('span', {class: 'plan-text', text: item.text}))));
    const current = e.items.find(i => i.status === 'in_progress');
    if (current && current.text !== card.lastAnnounced) { card.lastAnnounced = current.text; if (selected === s.info.id) announce(`Working on: ${current.text}`); }
  }
  // ------------------------------------------------------------- changes --
  const CHANGE = {added: ['A', 'Added'], deleted: ['D', 'Deleted'], modified: ['M', 'Modified']};
  const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;
  function renderChanges(s, e) {
    const id = e.changeId;
    const diffBox = el('div', {class: 'change-diff', id: `diff-${id}`, hidden: true});
    const head = el('h3', {class: 'change-title'},
      el('span', {class: 'change-verb', text: `Edited ${plural(e.count, 'file')}`}),
      el('span', {class: 'num-add', text: ` +${e.added}`}), el('span', {class: 'num-del', text: ` −${e.removed}`}));
    const view = button('View changes', 'pill ghost', () => toggleDiff(), {'aria-expanded': 'false', 'aria-controls': diffBox.id});
    const undo = button('Undo', 'pill ghost', () => undoChanges(), {'aria-label': `Undo the changes to ${plural(e.count, 'file')}`});
    const files = el('ul', {class: 'change-files'}, ...e.files.map(f => {
      const [letter, label] = CHANGE[f.status] || CHANGE.modified;
      const open = button('', 'change-file', () => toggleDiff(f.path), {title: `Show the diff of ${f.path}`});
      open.append(el('span', {class: 'change-badge', 'data-status': f.status, 'aria-hidden': 'true', text: letter}), el('span', {class: 'sr-only', text: `${label}: `}),
        el('span', {class: 'change-path', text: f.path}),
        f.binary ? el('span', {class: 'change-nums', text: 'binary'}) : el('span', {class: 'change-nums'}, el('span', {class: 'num-add', text: `+${f.added}`}), el('span', {class: 'num-del', text: ` −${f.removed}`})));
      const li = el('li', {'data-path': f.path}, open);
      const undoOne = button('Undo', 'entry-action change-undo', () => undoFile(f.path, li, undoOne), {'aria-label': `Undo the changes to ${f.path}`, title: `Put ${f.path} back the way it was before this turn`});
      // With VS Code (or a fork) connected: review this file in its diff view, or open it there.
      if (ideConnected && !f.binary && f.status !== 'deleted') {
        li.append(button('Review in editor', 'entry-action change-ide', () => attempt(async () => {
          announce(`Showing ${f.path} in your editor. Accept or reject it there.`);
          const r = await window.overkill.ide.review({id, path: f.path});
          if (r.accepted) announce(r.edited ? `Kept ${f.path} with your edits from the editor.` : `Kept the changes to ${f.path}.`);
          else await undoFile(f.path, li, undoOne);
        }), {title: `Review ${f.path} in the editor's diff view`}));
        li.append(button('Open', 'entry-action change-ide', () => attempt(() => window.overkill.ide.openFile({path: `${s.info.workspace.replace(/[\\/]+$/, '')}/${f.path}`})), {title: `Open ${f.path} in the editor`}));
      }
      li.append(undoOne);
      return li;
    }));
    if (e.count > e.files.length) files.append(el('li', {class: 'change-more', text: `and ${e.count - e.files.length} more`}));
    const card = el('section', {class: 'team-changes', 'aria-label': 'File changes'},
      el('div', {class: 'change-head'}, head, el('div', {class: 'change-actions'}, view, undo)), files, diffBox);
    const stick = nearBottom(s); s.log.append(card); if (stick) s.log.scrollTop = s.log.scrollHeight;
    if (selected === s.info.id) announce(`${s.info.account} edited ${plural(e.count, 'file')}.`);
    let shown = null; // null: hidden; '': all files; otherwise one path
    async function toggleDiff(file = '') {
      if (shown === file) { shown = null; diffBox.hidden = true; view.setAttribute('aria-expanded', 'false'); view.textContent = 'View changes'; return; }
      shown = file;
      diffBox.hidden = false; diffBox.replaceChildren(el('p', {class: 'diff-loading', text: 'Loading diff…'}));
      view.setAttribute('aria-expanded', 'true'); view.textContent = 'Hide changes';
      const patch = await attempt(() => hub.changeDiff({id, path: file || undefined}));
      if (shown !== file) return;
      if (!patch) { diffBox.hidden = true; shown = null; view.setAttribute('aria-expanded', 'false'); view.textContent = 'View changes'; return; }
      diffBox.replaceChildren(renderDiff(patch.text, comment => addReviewComment(s, comment)));
      if (patch.truncated) diffBox.append(el('p', {class: 'diff-loading', text: 'The diff is too long to show in full.'}));
    }
    async function undoChanges() {
      const ok = await confirmDialog({title: 'Undo these changes?', body: `${plural(e.count, 'file')} will go back to how they were before this turn. The conversation itself is not changed; tell ${s.info.account} if it should know.`, ok: 'Undo changes'});
      if (!ok) return;
      let result = await attempt(() => hub.undoChanges({id}));
      if (result && !result.undone && result.conflicts?.length) {
        const again = await confirmDialog({title: 'Some files changed since', body: `These were edited after this turn:\n${result.conflicts.slice(0, 12).join('\n')}${result.conflicts.length > 12 ? `\n…and ${result.conflicts.length - 12} more` : ''}\n\nUndoing overwrites those later edits.`, ok: 'Undo anyway'});
        if (!again) return;
        result = await attempt(() => hub.undoChanges({id, force: true}));
      }
      if (!result?.undone) return;
      markAllUndone();
      announce(`Undid the changes to ${plural(result.restored, 'file')}.`);
      view.focus();
    }
    function markAllUndone() {
      card.dataset.undone = 'true';
      head.querySelector('.change-verb').textContent = `Undid edits to ${plural(e.count, 'file')}`;
      undo.disabled = true; undo.textContent = 'Undone';
      for (const li of files.querySelectorAll('li[data-path]')) { li.dataset.undone = 'true'; const b = li.querySelector('.change-undo'); if (b) { b.disabled = true; b.textContent = 'Undone'; } }
    }
    async function undoFile(file, li, control) {
      let result = await attempt(() => hub.undoChanges({id, path: file}));
      if (result && !result.undone && result.conflicts?.length) {
        const again = await confirmDialog({title: `${file} changed since`, body: `${file} was edited after this turn. Undoing overwrites those later edits.`, ok: 'Undo anyway'});
        if (!again) return;
        result = await attempt(() => hub.undoChanges({id, path: file, force: true}));
      }
      if (!result?.undone) return;
      li.dataset.undone = 'true'; control.disabled = true; control.textContent = 'Undone';
      if (result.all) markAllUndone();
      announce(`Undid the changes to ${file}.`);
      (li.nextElementSibling?.querySelector('.change-undo:not(:disabled)') || view).focus();
    }
  }
  // Unified diff as lines, coloured by kind. Text only.
  // Click a line (or a hunk's Comment button) to leave a review comment that
  // goes into the session's message with the file and line number.
  function renderDiff(text, onComment) {
    const box = el('div', {class: 'diff', role: 'region', 'aria-label': 'Diff', tabIndex: 0});
    let pre = null, count = 0, file = '', oldLine = 0, newLine = 0;
    for (const line of text.split('\n')) {
      if (++count > 6000) { box.append(el('p', {class: 'diff-loading', text: 'Diff shortened.'})); break; }
      if (line.startsWith('diff --git ')) {
        const m = / b\/(.*)$/.exec(line);
        file = m ? m[1] : line.slice(11);
        box.append(el('h4', {class: 'diff-file', text: file}));
        pre = el('pre', {class: 'diff-body'}); pre.dataset.file = file; box.append(pre); continue;
      }
      if (!pre || /^(index |--- |\+\+\+ |new file mode|deleted file mode|similarity |old mode|new mode)/.test(line)) continue;
      const kind = line.startsWith('@@') ? 'hunk' : line.startsWith('+') ? 'add' : line.startsWith('-') ? 'del' : line.startsWith('Binary') ? 'hunk' : 'ctx';
      const span = el('span', {class: `dl dl-${kind}`, text: (line || ' ') + '\n'});
      if (kind === 'hunk') {
        const h = /^@@ -(\d+)(?:,\d+)? \+(\d+)/.exec(line);
        if (h) { oldLine = Number(h[1]); newLine = Number(h[2]); }
        if (h && onComment) {
          const at = newLine, f = file;
          const c = el('button', {type: 'button', class: 'diff-comment-btn', text: 'Comment', 'aria-label': `Comment on ${f} near line ${at}`});
          c.addEventListener('click', () => openComment(span, {file: f, line: at, side: 'new', code: ''}));
          span.prepend(c);
        }
      } else if (kind === 'del') { span.dataset.line = String(oldLine++); span.dataset.side = 'old'; }
      else if (kind === 'add') { span.dataset.line = String(newLine++); span.dataset.side = 'new'; }
      else if (kind === 'ctx') { span.dataset.line = String(newLine++); span.dataset.side = 'new'; oldLine++; }
      if (span.dataset.line) span.title = `Line ${span.dataset.line}${onComment ? ' · click to comment' : ''}`;
      pre.append(span);
    }
    if (!box.children.length) box.append(el('p', {class: 'diff-loading', text: 'No text changes to show.'}));
    if (onComment) box.addEventListener('click', event => {
      const span = event.target.closest?.('.dl[data-line]');
      if (!span || event.target.closest('.diff-comment') || window.getSelection()?.toString()) return;
      openComment(span, {file: span.parentElement.dataset.file, line: Number(span.dataset.line), side: span.dataset.side, code: span.textContent.slice(1).trim()});
    });
    function openComment(after, where) {
      box.querySelector('.diff-comment')?.remove();
      const input = el('textarea', {rows: 2, placeholder: `Comment on ${where.file}:${where.line}`, 'aria-label': `Comment on ${where.file} line ${where.line}`});
      const form = el('span', {class: 'diff-comment'}, input,
        el('span', {class: 'diff-comment-actions'},
          button('Cancel', 'subtle', () => { form.remove(); after.focus?.(); }),
          button('Add to message', 'accent', () => submit())));
      const submit = () => {
        const text = input.value.trim();
        if (!text) { input.focus(); return; }
        onComment({...where, text});
        form.replaceWith(el('span', {class: 'diff-note', text: `💬 ${text}`}));
      };
      input.addEventListener('keydown', event => {
        if (event.key === 'Enter' && (event.ctrlKey || event.metaKey)) { event.preventDefault(); submit(); }
        else if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); form.remove(); }
      });
      after.after(form);
      input.focus();
    }
    return box;
  }
  function addReviewComment(s, c) {
    const code = c.code ? ` (\`${c.code.replace(/`/g, "'").slice(0, 100)}\`)` : '';
    const line = `- ${c.file}:${c.line}${c.side === 'old' ? ' (removed line)' : ''}${code}: ${c.text}`;
    const header = 'Review comments on your changes:';
    const current = s.textarea.value.trimEnd();
    s.textarea.value = current.includes(header) ? `${current}\n${line}\n` : `${current ? `${current}\n\n` : ''}${header}\n${line}\n`;
    s.textarea.dispatchEvent(new Event('input'));
    announce(`Comment on ${c.file} line ${c.line} added to the message for ${s.info.account}.`);
  }
  // An answer with a Copy button for its Markdown source.
  function answerEntry(s, who, text) {
    const b = {node: el('div', {class: 'answer'}), text};
    const copy = button('Copy', 'entry-action', () => copyText(b.text).then(() => { copy.textContent = 'Copied'; setTimeout(() => { copy.textContent = 'Copy'; }, 1500); }).catch(showError), {'aria-label': 'Copy this answer', title: 'Copy this answer as Markdown'});
    const send = button('Send to…', 'entry-action', () => openHandoff(s, b.text), {'aria-label': 'Send this answer to another session', 'aria-haspopup': 'dialog'});
    const skill = button('Save as skill', 'entry-action', () => openSkill(s), {'aria-label': 'Turn this work into a reusable skill', 'aria-haspopup': 'dialog'});
    entry(s, 'assistant', who, b.node, el('div', {class: 'entry-actions'}, copy, send, skill));
    return b;
  }
  // A plain record of the conversation, for export.
  function record(s, role, text, note = '') {
    (s.records = s.records || []).push({role, text: String(text || ''), note, at: Date.now()});
    if (s.records.length > 2000) s.records.splice(0, s.records.length - 2000);
  }
  function transcriptMarkdown(s) {
    const lines = [`# ${s.title || `${s.info.account} · ${roleLabel(s.info)}`}`, '', `${PROVIDER[s.info.provider]} session · workspace \`${s.info.workspace || folder}\` · exported ${new Date().toLocaleString()}`, ''];
    for (const r of s.records || []) {
      const when = new Date(r.at).toLocaleTimeString();
      if (r.role === 'user') lines.push(`## You · ${when}`, '', r.text, r.note ? `\n_${r.note}_` : '', '');
      else if (r.role === 'assistant') lines.push(`## ${s.info.account} · ${when}`, '', r.text, '');
      else lines.push(`> ${r.text.replace(/\n/g, '\n> ')}`, '');
    }
    return lines.join('\n');
  }
  // A self-contained web page of the conversation: no scripts, inline styles only.
  function transcriptHtml(s) {
    const esc = t => String(t || '').replace(/[&<>"']/g, c => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'})[c]);
    const title = s.title || `${s.info.account} · ${roleLabel(s.info)}`;
    const blocks = (s.records || []).map(r => {
      const when = new Date(r.at).toLocaleTimeString();
      if (r.role === 'user') return `<section class="you"><h2>You <time>${esc(when)}</time></h2><pre>${esc(r.text)}</pre>${r.note ? `<p class="note">${esc(r.note)}</p>` : ''}</section>`;
      if (r.role === 'assistant') return `<section class="agent"><h2>${esc(s.info.account)} <time>${esc(when)}</time></h2><pre>${esc(r.text)}</pre></section>`;
      return `<blockquote><pre>${esc(r.text)}</pre></blockquote>`;
    }).join('\n');
    return `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'"><title>${esc(title)}</title><style>body{font:15px/1.5 system-ui,sans-serif;max-width:860px;margin:2rem auto;padding:0 1rem;color:#1f2328;background:#fff}h1{font-size:1.4rem}header p{color:#59636e}section{border:1px solid #d1d9e0;border-radius:8px;padding:.5rem 1rem;margin:1rem 0}section.you{background:#f6f8fa}h2{font-size:.95rem;margin:.25rem 0}time{color:#59636e;font-weight:normal;margin-left:.5rem}pre{white-space:pre-wrap;word-wrap:break-word;font:inherit;margin:.25rem 0}blockquote{color:#59636e;border-left:3px solid #d1d9e0;margin:.5rem 0;padding-left:1rem}.note{font-style:italic;color:#59636e}@media (prefers-color-scheme:dark){body{background:#0d1117;color:#e6edf3}section{border-color:#30363d}section.you{background:#161b22}header p,time,blockquote,.note{color:#9198a1}}</style></head><body><header><h1>${esc(title)}</h1><p>${esc(PROVIDER[s.info.provider])} session · ${esc(s.info.workspace || folder)} · exported ${esc(new Date().toLocaleString())}</p></header>${blocks}</body></html>`;
  }
  async function exportHtml(s) {
    if (!s.records?.length) { showError('Nothing to export yet.'); return; }
    const name = `${(s.title || s.info.account).replace(/[^\w .-]+/g, ' ').trim().slice(0, 60) || 'transcript'}.html`;
    const r = await attempt(() => window.overkill.saveText({defaultName: name, text: transcriptHtml(s)}));
    if (r?.saved) announce(`Saved a web page of this session to ${r.path}.`);
  }
  async function exportTranscript(s) {
    if (!s.records?.length) { showError('Nothing to export yet.'); return; }
    const name = `${(s.title || s.info.account).replace(/[^\w .-]+/g, ' ').trim().slice(0, 60) || 'transcript'}.md`;
    const r = await attempt(() => window.overkill.saveText({defaultName: name, text: transcriptMarkdown(s)}));
    if (r?.saved) announce(`Transcript saved to ${r.path}.`);
  }
  function onSessionEvent(e) {
    const s = sessions.get(e.session);
    if (!s) return;
    const who = s.info.account;
    if (compare) compareEvent(s, e);
    switch (e.kind) {
      case 'message': {
        s.bubble = null;
        // Attached text files travel inside the message; show each collapsed.
        const files = [], FILE = /\n\nAttached file `([^`\n]+)`:\n(`{3,})\n([\s\S]*?)\n\2(?=\n\nAttached file `|$)/g;
        let text = e.text, first = -1, m;
        while ((m = FILE.exec(e.text))) { if (first < 0) first = m.index; files.push({name: m[1], body: m[3]}); }
        if (first >= 0) text = e.text.slice(0, first);
        const extras = el('div', {class: 'sent-extras'},
          ...files.map(f => el('details', {class: 'sent-file'}, el('summary', {}, icon('file'), el('span', {text: f.name}), el('span', {class: 'sent-file-size', text: ` · ${f.body.split('\n').length} lines`})), el('pre', {class: 'sent-file-body', text: f.body}))),
          e.images ? el('p', {class: 'sent-images'}, icon('image'), el('span', {text: e.images === 1 ? '1 image attached' : `${e.images} images attached`})) : null,
          e.steered ? el('p', {class: 'sent-images', text: 'Added to the running answer'}) : null);
        const sentEntry = entry(s, 'user', 'You', el('pre', {text}), extras.childNodes.length ? extras : null);
        if (s.nextCheckpoint && !e.steered) {
          const id = s.nextCheckpoint; s.nextCheckpoint = '';
          sentEntry.append(el('div', {class: 'entry-actions'}, button('Restore files to here', 'entry-action', () => rewindTo(s, id), {title: 'Put the workspace files back to how they were before this message', 'aria-label': 'Restore files to how they were before this message'})));
        }
        record(s, 'user', e.text, e.images ? `${e.images} image(s) attached` : '');
        break;
      }
      case 'text_delta': {
        endThinking(s);
        if (!s.bubble) s.bubble = answerEntry(s, who, '');
        s.bubble.text += e.text;
        paintAnswer(s, s.bubble);
        break;
      }
      case 'text_final':
        endThinking(s);
        if (s.bubble) { s.bubble.text = e.text; paintAnswer(s, s.bubble, true); }
        else if (e.text) paintAnswer(s, answerEntry(s, who, e.text), true);
        if (e.text) record(s, 'assistant', e.text);
        s.bubble = null; break;
      case 'reasoning_delta': {
        if (!s.thinking) {
          const body = el('div', {class: 'thinking-body'});
          const label = el('span', {class: 'thinking-label', text: 'Thinking…'});
          const node = el('details', {class: 'team-thinking', 'data-live': 'true'}, el('summary', {}, label), body);
          s.thinking = {node, body, label, text: '', started: Date.now()};
          const stick = nearBottom(s); s.log.append(node); if (stick) s.log.scrollTop = s.log.scrollHeight;
        }
        s.thinking.text += e.text;
        paintAnswer(s, {node: s.thinking.body, text: s.thinking.text});
        break;
      }
      case 'plan': renderPlan(s, e); break;
      case 'changes': renderChanges(s, e); break;
      case 'history': {
        // Earlier messages of a resumed conversation, drawn before anything live.
        for (const item of e.entries || []) {
          if (item.role === 'user') entry(s, 'user', 'You', el('pre', {text: item.text}));
          else paintAnswer(s, answerEntry(s, who, item.text), true);
          record(s, item.role, item.text);
        }
        entry(s, 'note', null, el('p', {class: 'resumed-line', text: e.forked ? 'Forked · a copy of the conversation above; the original is unchanged' : e.entries?.length ? 'Resumed · new messages continue this conversation' : 'Resumed'}));
        s.log.scrollTop = s.log.scrollHeight;
        break;
      }
      case 'tool': {
        s.bubble = null; endThinking(s);
        let tool = s.tools.get(e.id);
        if (!tool) {
          tool = {verb: el('span', {class: 'tool-verb'}), name: el('span', {class: 'tool-name'}), state: el('span', {class: 'tool-state'}), input: el('pre', {class: 'tool-input'}), output: el('pre', {class: 'tool-output'})};
          tool.node = el('details', {class: 'team-tool'}, el('summary', {}, icon('tool'), tool.verb, tool.name, tool.state), tool.input, tool.output);
          const stick = nearBottom(s);
          s.log.append(tool.node); s.tools.set(e.id, tool);
          if (stick) s.log.scrollTop = s.log.scrollHeight;
        }
        const state = e.status === 'running' ? 'running' : e.status === 'failed' ? 'failed' : 'done';
        tool.node.dataset.state = state;
        tool.name.textContent = e.name;
        tool.state.textContent = state === 'failed' ? '· failed' : '';
        tool.verb.textContent = state === 'running' ? 'Running' : state === 'failed' ? 'Failed' : 'Ran';
        if (e.input) tool.input.textContent = e.input;
        if (e.output !== undefined) tool.output.textContent = e.output || '(no output)';
        break;
      }
      case 'subagent': {
        // Sub-agent steps nest inside the Task call that started them.
        let tool = s.tools.get(e.parent);
        if (!tool) break;
        if (!tool.sub) {
          tool.subCount = 0; tool.subTitle = el('p', {class: 'subagent-title'});
          tool.sub = el('ol', {class: 'subagent-steps', 'aria-label': 'Sub-agent steps'});
          tool.subSteps = new Map();
          tool.node.insertBefore(el('div', {class: 'subagent'}, tool.subTitle, tool.sub), tool.output);
          tool.node.open = true;
        }
        if (e.step === 'tool') {
          let row = tool.subSteps.get(e.id);
          if (!row) { row = el('li', {class: 'subagent-step'}); tool.subSteps.set(e.id, row); tool.sub.append(row); tool.subCount++; }
          row.dataset.state = e.status;
          row.textContent = `${e.status === 'running' ? '…' : e.status === 'failed' ? '✕' : '✓'} ${e.name}${e.input ? ` · ${e.input}` : ''}`;
          if (e.output) row.title = e.output;
        } else if (e.step === 'text') tool.sub.append(el('li', {class: 'subagent-text', text: e.text}));
        else if (e.text) tool.subTitle.dataset.status = e.text;
        while (tool.sub.children.length > 40) tool.sub.firstChild.remove();
        tool.subTitle.textContent = `Sub-agent · ${tool.subCount} tool call${tool.subCount === 1 ? '' : 's'}${tool.subTitle.dataset.status ? ` · ${tool.subTitle.dataset.status}` : ''}`;
        break;
      }
      case 'approval': {
        const allow = el('button', {type: 'button', class: 'primary', text: 'Allow'});
        const deny = el('button', {type: 'button', text: 'Deny'});
        const always = e.rule ? el('button', {type: 'button', class: 'subtle approval-always', text: `Always allow ${e.rule.label}`, title: 'For the rest of this session. You can remove it from the Rules chip.'}) : null;
        const card = el('div', {class: e.warning ? 'approval-card approval-warning' : 'approval-card', role: 'group', 'aria-labelledby': `appr-${e.requestId}`},
          el('div', {class: 'approval-text'},
            el('h3', {id: `appr-${e.requestId}`, text: `${who} asks: ${e.title}`}),
            e.detail ? el('pre', {text: e.detail}) : null),
          el('div', {class: 'approval-actions'}, always, deny, allow));
        const decide = (value, forever = false) => { allow.disabled = deny.disabled = true; if (always) always.disabled = true; hub.decide({session: s.info.id, requestId: e.requestId, allow: value, always: forever}).catch(error => { showError(error); allow.disabled = deny.disabled = false; if (always) always.disabled = false; }); };
        allow.addEventListener('click', () => decide(true)); deny.addEventListener('click', () => decide(false));
        always?.addEventListener('click', () => decide(true, true));
        s.approvals.set(e.requestId, {card, title: e.title});
        s.approvalsBox.append(card);
        updatePanel(s); renderTabs();
        announce(`${who} is asking: ${e.title}`);
        if (selected === s.info.id && s.panel.contains(document.activeElement)) allow.focus();
        break;
      }
      case 'question': renderQuestion(s, e, who); break;
      case 'plan_review': renderPlanReview(s, e, who); break;
      case 'resume': renderResume(s, e); break;
      case 'approval_resolved': {
        const pending = s.approvals.get(e.requestId);
        if (pending) {
          const hadFocus = pending.card.contains(document.activeElement);
          s.approvals.delete(e.requestId);
          const verb = {allowed: 'Allowed', denied: 'Denied', cancelled: 'Cancelled', answered: 'Answered', dismissed: 'Dismissed', approved: 'Plan approved', revise: 'Sent back for changes'}[e.decision] || e.decision;
          pending.card.remove();
          entry(s, 'note', null, el('p', {'data-decision': e.decision, text: `${verb}: ${String(pending.title).replace(/^Allow\s+/i, '').replace(/\?$/, '')}`}));
          updatePanel(s); renderTabs();
          if (hadFocus) s.textarea.focus();
        }
        break;
      }
      case 'turn_end': {
        if (folder) setTimeout(() => refreshGit().catch(() => {}), 500);
        if (e.ok && e.text) s.lastAnswerText = e.text;
        s.bubble = null; endThinking(s); s.planCard = null;
        if (!e.ok && (e.error || '') !== s.lastError) entry(s, 'error', 'Problem', el('p', {text: e.error || 'The answer did not finish.'}));
        s.lastError = '';
        const cost = typeof e.costUsd === 'number' ? ` · $${e.costUsd.toFixed(e.costUsd && e.costUsd < 0.1 ? 3 : 2)} equivalent` : '';
        entry(s, 'note', null, el('p', {text: `${e.ok ? 'Finished' : 'Stopped'}${e.durationMs ? ` in ${(e.durationMs / 1000).toFixed(1)}s` : ''}${e.model ? ` · ${e.model}` : ''}${cost}`}));
        scheduleHistory();
        announce(e.ok ? `${who} finished. ${String(e.text || '').slice(0, 180)}` : `${who} stopped: ${e.error || 'no answer'}`);
        break;
      }
      case 'info': entry(s, 'note', null, el('p', {text: e.text})); break;
      case 'warning': entry(s, 'error', 'Warning', el('p', {text: e.text})); announce(`${who}: ${e.text}`); break;
      case 'error':
        if (e.message === s.lastError) break;
        s.lastError = e.message; entry(s, 'error', 'Problem', el('p', {text: e.message})); announce(`${who}: ${e.message}`); break;
      case 'options': renderOptions(s, e); break;
      case 'queue': renderQueue(s, e.items); break;
      case 'usage': renderUsage(s, e); break;
      case 'context': renderContext(s, e); break;
      case 'mcp': renderMcp(s, e.servers); break;
      case 'loop': renderLoop(s, e); break;
      case 'limits': s.limits = e; if ($('team-limits').open && limitsFor === s) paintLimits(e); break;
      case 'rules': renderRules(s, e.rules); break;
      case 'checkpoint': s.nextCheckpoint = e.checkpointId; break;
      case 'stats': renderStats(s, e.stats); break;      case 'status': {
        s.info.status = e.status; updatePanel(s); renderTabs();
        const account = accounts.find(a => a.name === s.info.account); if (account) renderAccountActions(account);
        break;
      }
    }
  }
  hub.onEvent(event => {
    if (event.type === 'login') onLogin(event);
    else if (event.type === 'session') ensureSession(event.session);
    else if (event.type === 'session_event') onSessionEvent(event.event);
    else if (event.type === 'notice') announce(event.text);
    else if (event.type === 'schedules') renderSchedules(event.items);
    else if (event.type === 'focus_session' && sessions.has(event.session)) { if ($('team-view').hidden) openView(); select(event.session, true); }
  });

  $('team-button').addEventListener('click', () => ($('team-view').hidden ? openView() : closeView()));
  $('team-close').addEventListener('click', closeView);
  $('settings-use-accounts').addEventListener('click', () => { $('api-key').value = ''; $('settings').close(); openView(); });
  $('team-pick-workspace').addEventListener('click', () => attempt(async () => { await window.overkill.pickWorkspace(); const chosen = await refreshWorkspace(); if (chosen) announce(`Workspace set to ${chosen}.`); refreshHistory(); }));
  $('team-auto-review').addEventListener('change', event => attempt(async () => { await hub.autoReview(event.target.checked); announce(event.target.checked ? 'Codex will review each lead answer, up to two fix rounds.' : 'Automatic review is off.'); }));
  $('team-safety-hooks').addEventListener('change', async event => {
    const on = event.target.checked;
    if (!on && !(await confirmDialog({title: 'Turn off safety checks?', body: 'Overkill stops checking commands and file writes. In full access, agents can then run destructive commands (rm -rf, force pushes) and write protected files such as SSH keys without asking. Their own CLI permission modes still apply.', ok: 'Turn off'}))) { event.target.checked = true; return; }
    const r = await attempt(() => hub.setSafetyHooks(on));
    if (!r) { event.target.checked = !on; return; }
    announce(on ? 'Safety checks are on for new sessions.' : 'Safety checks are off for new sessions.');
  });
  $('team-palette-open').addEventListener('click', () => openPalette());
  hub.toggles().then(t => {
    $('team-auto-review').checked = t.autoReview; $('team-safety-hooks').checked = t.safetyHooks;
    $('team-auto-review').disabled = t.locked.includes('autoReview'); $('team-safety-hooks').disabled = t.locked.includes('safetyHooks');
    const skill = document.getElementById('team-skill-auto'); if (skill) skill.checked = t.autoSkills;
  }).catch(() => {});

  // --------------------------------------------------------- rules files --
  const rules = {name: 'CLAUDE.md', saved: '', back: null};
  const rulesFile = () => document.querySelector('input[name=team-rules-file]:checked').value;
  const rulesDirty = () => $('team-rules-text').value !== rules.saved;
  function rulesError(message) { $('team-rules-error').textContent = message ? clean(message) : ''; $('team-rules-error').hidden = !message; }
  async function loadRules(name) {
    rulesError('');
    try {
      const r = await window.overkill.readRules(name);
      rules.name = name; rules.saved = r.text;
      $('team-rules-text').value = r.text;
      $('team-rules-text').placeholder = r.exists ? '' : `No ${name} yet. Write rules here and save to create it, e.g.\n\n- Run npm test before finishing.\n- Use TypeScript strict mode.`;
      $('team-rules-state').textContent = r.exists ? `${name} · ${r.text.split('\n').length} lines` : `${name} does not exist yet`;
      $('team-rules-copy').textContent = `Copy into ${name === 'CLAUDE.md' ? 'AGENTS.md' : 'CLAUDE.md'}`;
      return true;
    } catch (error) { rulesError(error); return false; }
  }
  async function openRules() {
    if (!folder) { showError('Choose a workspace first.'); $('team-pick-workspace').focus(); return; }
    rules.back = document.activeElement;
    if (!(await loadRules(rulesFile()))) { showError($('team-rules-error').textContent); return; }
    $('team-rules').showModal();
    $('team-rules-text').focus();
  }
  async function closeRules() {
    if (rulesDirty() && !(await confirmDialog({title: 'Discard changes?', body: `Your edits to ${rules.name} are not saved.`, ok: 'Discard'}))) return;
    $('team-rules').close();
    (rules.back?.isConnected ? rules.back : $('team-rules-open')).focus();
  }
  $('team-rules-open').addEventListener('click', openRules);
  $('team-rules-close').addEventListener('click', closeRules);
  $('team-rules').addEventListener('cancel', event => { event.preventDefault(); closeRules(); });
  for (const radio of document.querySelectorAll('input[name=team-rules-file]')) radio.addEventListener('change', async () => {
    const wanted = rulesFile();
    if (rulesDirty() && !(await confirmDialog({title: 'Discard changes?', body: `Your edits to ${rules.name} are not saved.`, ok: 'Discard'}))) {
      document.querySelector(`input[name=team-rules-file][value="${rules.name}"]`).checked = true; return;
    }
    await loadRules(wanted);
  });
  $('team-rules-form').addEventListener('submit', async event => {
    event.preventDefault();
    try {
      await window.overkill.writeRules({name: rules.name, text: $('team-rules-text').value});
      rules.saved = $('team-rules-text').value;
      $('team-rules-state').textContent = `Saved ${rules.name}`;
      announce(`Saved ${rules.name}. New sessions read it; tell a running session to re-read it if needed.`);
    } catch (error) { rulesError(error); }
  });
  $('team-rules-copy').addEventListener('click', async () => {
    const other = rules.name === 'CLAUDE.md' ? 'AGENTS.md' : 'CLAUDE.md';
    try {
      const existing = await window.overkill.readRules(other);
      if (existing.exists && existing.text.trim() && !(await confirmDialog({title: `Replace ${other}?`, body: `${other} already has content. It will be replaced with the text shown here.`, ok: 'Replace'}))) return;
      await window.overkill.writeRules({name: other, text: $('team-rules-text').value});
      announce(`Copied into ${other}.`); $('team-rules-state').textContent = `Copied into ${other}`;
    } catch (error) { rulesError(error); }
  });

  // ------------------------------------------------------ shortcuts, zoom --
  let keysBack = null;
  function openKeys() { if (document.querySelector('dialog[open]')) return; keysBack = document.activeElement; $('team-keys').showModal(); $('team-keys-close').focus(); }
  const closeKeys = () => { $('team-keys').close(); keysBack?.focus?.(); };
  $('team-keys-close').addEventListener('click', closeKeys);
  $('team-keys').addEventListener('cancel', event => { event.preventDefault(); closeKeys(); });
  document.addEventListener('keydown', event => {
    if ((event.ctrlKey || event.metaKey) && !event.altKey && event.key === '/' && !$('team-view').hidden) { event.preventDefault(); openKeys(); }
  });
  document.addEventListener('keydown', event => {
    if (!(event.ctrlKey || event.metaKey) || event.altKey) return;
    const change = event.key === '=' || event.key === '+' ? 'in' : event.key === '-' || event.key === '_' ? 'out' : event.key === '0' && !event.shiftKey ? 'reset' : '';
    if (!change) return;
    event.preventDefault();
    window.overkill.zoom(change).then(r => announce(`Zoom ${r.percent}%`)).catch(() => {});
  });

  // ----------------------------------------------------------------- loop --
  let loopFor = null, loopBack = null;
  function syncLoopMode() {
    const judge = $('team-loop-mode').value === 'judge';
    for (const node of document.querySelectorAll('#team-loop .loop-word')) node.hidden = judge;
    $('team-loop-judge-help').hidden = !judge;
    $('team-loop-prompt-label').textContent = judge ? 'Goal' : 'Task';
    $('team-loop-prompt').maxLength = judge ? 3000 : 32000;
    $('team-loop-submit').textContent = judge ? 'Start working toward it' : 'Start loop';
    if (loopFor) $('team-loop-title').textContent = `${judge ? 'Work toward a goal' : 'Loop until done'} · ${loopFor.info.account}`;
  }
  $('team-loop-mode').addEventListener('change', syncLoopMode);
  function openLoop(s, mode = 'word') {
    if (!s || s.info.status === 'closed') { showError('Start or select a session first.'); return; }
    loopFor = s; loopBack = document.activeElement;
    $('team-loop-mode').value = mode === 'judge' ? 'judge' : 'word';
    syncLoopMode();
    if (!$('team-loop-prompt').value && s.textarea.value.trim() && !s.textarea.value.trim().startsWith('/')) $('team-loop-prompt').value = s.textarea.value.trim();
    $('team-loop-error').hidden = true;
    $('team-loop').showModal(); $('team-loop-prompt').focus();
  }
  const closeLoop = () => { $('team-loop').close(); (loopBack?.isConnected ? loopBack : loopFor?.textarea)?.focus(); };
  $('team-loop-cancel').addEventListener('click', closeLoop);
  $('team-loop').addEventListener('cancel', event => { event.preventDefault(); closeLoop(); });
  $('team-loop-form').addEventListener('submit', async event => {
    event.preventDefault();
    const s = loopFor;
    try {
      const judge = $('team-loop-mode').value === 'judge';
      if (judge) await hub.startGoal({session: s.info.id, goal: $('team-loop-prompt').value, max: Number($('team-loop-max').value)});
      else await hub.startLoop({session: s.info.id, prompt: $('team-loop-prompt').value, until: $('team-loop-until').value, max: Number($('team-loop-max').value), follow: $('team-loop-follow').value});
      if (s.textarea.value.trim() === $('team-loop-prompt').value.trim()) s.textarea.value = '';
      $('team-loop-prompt').value = '';
      $('team-loop').close(); select(s.info.id, false); s.loopStop?.focus();
      announce(`${judge ? 'Goal' : 'Loop'} started in ${s.info.account}.`);
    } catch (error) { $('team-loop-error').textContent = clean(error); $('team-loop-error').hidden = false; }
  });
  // ------------------------------------------- questions and plan review --
  // The agent asks multiple-choice questions (Claude Code AskUserQuestion,
  // Codex request_user_input) or asks to leave plan mode with a plan.
  function renderQuestion(s, e, who) {
    const fields = e.questions.map((q, qi) => {
      const name = `q-${e.requestId}-${qi}`;
      const inputs = q.options.map((o, oi) => {
        const id = `${name}-${oi}`;
        const box = el('input', {type: q.multi ? 'checkbox' : 'radio', name, id, value: o.label});
        return el('label', {class: 'question-option', for: id}, box, el('span', {}, el('span', {text: o.label}), o.description ? el('small', {text: o.description}) : null));
      });
      const other = q.other ? el('input', {type: q.secret ? 'password' : 'text', class: 'question-other', maxlength: '2000', placeholder: q.options.length ? 'Or type your own answer' : 'Your answer', 'aria-label': `Your own answer to: ${q.question}`}) : null;
      other?.addEventListener('input', () => { if (other.value && !q.multi) for (const box of inputs.map(l => l.querySelector('input'))) box.checked = false; });
      for (const l of inputs) l.querySelector('input').addEventListener('change', () => { if (!q.multi && other) other.value = ''; });
      return {q, other, boxes: inputs.map(l => l.querySelector('input')),
        node: el('fieldset', {class: 'question-block'}, el('legend', {}, q.header ? el('span', {class: 'question-chip', text: q.header}) : null, document.createTextNode(q.question)), ...inputs, other)};
    });
    const send = el('button', {type: 'button', class: 'primary', text: 'Answer'});
    const skip = el('button', {type: 'button', text: 'Dismiss'});
    const title = e.questions.length === 1 ? e.questions[0].header || 'A question' : `${e.questions.length} questions`;
    const card = el('div', {class: 'approval-card question-card', role: 'group', 'aria-labelledby': `appr-${e.requestId}`},
      el('h3', {id: `appr-${e.requestId}`, text: `${who} asks: ${title}`}), ...fields.map(f => f.node),
      el('div', {class: 'approval-actions'}, skip, send));
    const busy = on => { send.disabled = skip.disabled = on; };
    send.addEventListener('click', () => {
      const answers = {};
      for (const f of fields) {
        const list = f.boxes.filter(b => b.checked).map(b => b.value);
        if (f.other?.value.trim()) list.push(f.other.value.trim());
        if (list.length) answers[f.q.id] = list;
      }
      if (!Object.keys(answers).length) { showError('Pick an answer, type one, or dismiss the question.'); return; }
      busy(true); hub.answer({session: s.info.id, requestId: e.requestId, answers}).catch(error => { showError(error); busy(false); });
    });
    skip.addEventListener('click', () => { busy(true); hub.answer({session: s.info.id, requestId: e.requestId, dismiss: true}).catch(error => { showError(error); busy(false); }); });
    s.approvals.set(e.requestId, {card, title: `question: ${title}`});
    s.approvalsBox.append(card);
    updatePanel(s); renderTabs();
    announce(`${who} has a question: ${e.questions[0]?.question || title}`);
    if (selected === s.info.id && s.panel.contains(document.activeElement)) (fields[0]?.boxes[0] || fields[0]?.other || send).focus();
  }
  function renderPlanReview(s, e, who) {
    const body = el('div', {class: 'plan-body'});
    body.replaceChildren(md.render(e.plan || '(The plan is empty.)', {onCopy: copyText}));
    const feedback = el('textarea', {class: 'plan-feedback', rows: '2', maxlength: '4000', placeholder: 'What should change? (only for “Keep planning”)', 'aria-label': 'Feedback on the plan'});
    const approveAsk = el('button', {type: 'button', class: 'primary', text: 'Approve, ask before edits'});
    const approveAuto = el('button', {type: 'button', text: 'Approve, accept edits'});
    const keep = el('button', {type: 'button', text: 'Keep planning'});
    const all = [approveAsk, approveAuto, keep];
    const review = input => { for (const b of all) b.disabled = true; hub.reviewPlan({session: s.info.id, requestId: e.requestId, ...input}).catch(error => { showError(error); for (const b of all) b.disabled = false; }); };
    approveAsk.addEventListener('click', () => review({approve: true, mode: 'default'}));
    approveAuto.addEventListener('click', () => review({approve: true, mode: 'acceptEdits'}));
    keep.addEventListener('click', () => review({approve: false, feedback: feedback.value}));
    const card = el('div', {class: 'approval-card plan-card', role: 'group', 'aria-labelledby': `appr-${e.requestId}`},
      el('h3', {id: `appr-${e.requestId}`, text: `${who} has a plan and asks to start`}), body, feedback,
      el('div', {class: 'approval-actions'}, keep, approveAuto, approveAsk));
    s.approvals.set(e.requestId, {card, title: 'the plan'});
    s.approvalsBox.append(card);
    updatePanel(s); renderTabs();
    announce(`${who} finished a plan and is waiting for your approval.`);
    if (selected === s.info.id && s.panel.contains(document.activeElement)) approveAsk.focus();
  }
  // Waiting for a usage limit to reset before carrying on.
  function renderResume(s, e) {
    if (!s.resumeBar) {
      s.resumeText = el('span');
      s.resumeBar = el('div', {class: 'resume-bar', role: 'status'}, s.resumeText, button('Cancel', 'subtle', () => attempt(() => hub.cancelResume(s.info.id)), {'aria-label': 'Do not resume automatically'}));
      s.approvalsBox.before(s.resumeBar);
    }
    s.resumeBar.hidden = !e.at;
    if (e.at) {
      const when = new Date(e.at).toLocaleString(undefined, {weekday: 'short', hour: 'numeric', minute: '2-digit'});
      s.resumeText.textContent = e.known ? `Usage limit reached. Carrying on automatically at ${when}, when it resets.` : `Usage limit reached and the reset time is unknown. Trying again at ${when}.`;
      announce(s.resumeText.textContent);
    } else if (e.reason) entry(s, 'note', null, el('p', {text: `Automatic resume ${e.reason === 'cancelled' ? 'cancelled' : `stopped: ${e.reason}`}.`}));
  }

  function renderLoop(s, e) {
    if (!s.loopBar) {
      s.loopText = el('span', {class: 'loop-text'});
      s.loopStop = button('Stop loop', 'subtle', () => attempt(() => hub.stopLoop(s.info.id)), {'aria-label': 'Stop the loop'});
      s.loopBar = el('div', {class: 'loop-bar', role: 'status'}, el('span', {class: 'pulse', 'aria-hidden': 'true'}), s.loopText, s.loopStop);
      s.approvalsBox.before(s.loopBar);
    }
    s.loopBar.hidden = !e.active;
    s.loopText.textContent = e.goal
      ? `Working toward the goal · turn ${e.iteration} of ${e.max} · ${e.judging ? 'the judge is checking the answer…' : 'a judge checks each answer'}`
      : `Looping · turn ${e.iteration} of ${e.max} · stops when the reply says “${e.until}”`;
    s.loopStop.textContent = e.goal ? 'Stop' : 'Stop loop';
  }

  // ------------------------------------------------------- session limits --
  let limitsFor = null, limitsBack = null;
  const limitsError = message => { $('team-limits-error').textContent = message || ''; $('team-limits-error').hidden = !message; };
  function paintLimits(l) {
    $('team-limits-used').textContent = `Used so far: $${Number(l.spentUsd || 0).toFixed(2)} and ${l.toolCallsUsed} tool call${l.toolCallsUsed === 1 ? '' : 's'}.`;
  }
  async function openLimits(s) {
    if (!s || s.info.status === 'closed') { showError('Start or select a session first.'); return; }
    limitsFor = s; limitsBack = document.activeElement;
    try {
      const l = await hub.sessionLimits(s.info.id);
      $('team-limits-usd').value = l.usd ?? ''; $('team-limits-tools').value = l.toolCalls ?? '';
      paintLimits(l);
    } catch (error) { showError(error); return; }
    $('team-limits-title').textContent = `Limits for this session · ${s.info.account}`;
    limitsError('');
    $('team-limits').showModal(); $('team-limits-usd').focus();
  }
  const closeLimits = () => { $('team-limits').close(); (limitsBack?.isConnected ? limitsBack : limitsFor?.textarea)?.focus(); };
  $('team-limits-cancel').addEventListener('click', closeLimits);
  $('team-limits').addEventListener('cancel', event => { event.preventDefault(); closeLimits(); });
  $('team-limits-form').addEventListener('submit', async event => {
    event.preventDefault();
    try {
      const l = await hub.setSessionLimits({session: limitsFor.info.id, usd: $('team-limits-usd').value, toolCalls: $('team-limits-tools').value});
      closeLimits();
      announce(l.usd === null && l.toolCalls === null ? 'Session limits removed.' : 'Session limits saved.');
    } catch (error) { limitsError(clean(error)); }
  });

  // ------------------------------------------------------------ best of N --
  let bestof = null, bestofBack = null;
  const bestofError = message => { $('team-bestof-error').textContent = message || ''; $('team-bestof-error').hidden = !message; };
  function paintBestOf(g) {
    $('team-bestof-setup').hidden = !!g?.active;
    $('team-bestof-discard').hidden = !g?.active;
    if (!g) { $('team-bestof-list').replaceChildren(); $('team-bestof-status').textContent = ''; return; }
    const running = g.entries.some(e => e.status === 'running');
    $('team-bestof-status').textContent = !g.active ? (g.picked ? `Merged ${g.picked}’s branch; the other worktrees were removed.` : 'Discarded; the worktrees were removed.')
      : running ? `Working on: ${g.prompt}` : 'All finished. Compare them, open a session to look closer, then use the one you want.';
    $('team-bestof-list').replaceChildren(...g.entries.map(e => {
      const state = e.status === 'running' ? 'Working…' : e.status === 'done' ? 'Finished' : 'Did not finish';
      const actions = g.active ? el('div', {class: 'dialog-actions'}, el('span', {class: 'spacer'}),
        sessions.has(e.session) ? button('Open session', 'subtle', () => { closeBestOf(); select(e.session, true); }) : null,
        button('Use this one', 'accent', () => attempt(async () => { bestof = await hub.pickBestOf({id: g.id, session: e.session}); paintBestOf(bestof); announce(`Merged ${e.account}’s branch.`); }))) : null;
      return el('li', {class: 'bestof-item'},
        el('p', {class: 'mem-title', text: `${e.account} · ${e.branch}`}),
        el('p', {class: 'mem-meta', text: `${state}${e.changed !== null && e.changed !== undefined ? ` · ${e.changed} changed file${e.changed === 1 ? '' : 's'} or commit${e.changed === 1 ? '' : 's'}` : ''}`}),
        e.answer ? el('p', {class: 'bestof-answer', text: e.answer}) : null, actions);
    }));
  }
  async function openBestOf() {
    if (!folder) { showError('Choose a workspace folder first.'); return; }
    if (!bestof) { const g = await hub.bestOfState().catch(() => null); if (g?.active) bestof = g; } // a comparison started before a window reload
    const builders = accounts.filter(a => a.role !== 'reviewer');
    if (builders.length < 2) { showError('Add at least two accounts first.'); return; }
    bestofBack = document.activeElement;
    if (!bestof?.active) {
      bestof = null;
      $('team-bestof-accounts').replaceChildren(...builders.map((a, i) => { const id = `bo-acc-${a.name}`; const box = el('input', {type: 'checkbox', id, value: a.name}); box.checked = i < 2; return el('label', {class: 'gw-bool', for: id}, box, el('span', {text: `${a.name} · ${PROVIDER[a.provider]}`})); }));
      const s = selected && sessions.get(selected);
      if (!$('team-bestof-prompt').value && s?.textarea.value.trim() && !s.textarea.value.trim().startsWith('/')) $('team-bestof-prompt').value = s.textarea.value.trim();
    }
    bestofError('');
    paintBestOf(bestof);
    $('team-bestof').showModal(); (bestof?.active ? $('team-bestof-close') : $('team-bestof-prompt')).focus();
  }
  const closeBestOf = () => { $('team-bestof').close(); (bestofBack?.isConnected ? bestofBack : $('team-panels')).focus(); };
  $('team-bestof-close').addEventListener('click', closeBestOf);
  $('team-bestof').addEventListener('cancel', event => { event.preventDefault(); closeBestOf(); });
  $('team-bestof-discard').addEventListener('click', () => attempt(async () => { bestof = await hub.discardBestOf(bestof.id); paintBestOf(bestof); announce('Discarded.'); }));
  $('team-bestof-setup').addEventListener('submit', async event => {
    event.preventDefault();
    const picked = [...document.querySelectorAll('#team-bestof-accounts input:checked')].map(box => box.value);
    try {
      bestof = await hub.startBestOf({prompt: $('team-bestof-prompt').value, accounts: picked});
      $('team-bestof-prompt').value = ''; bestofError('');
      paintBestOf(bestof); $('team-bestof-close').focus();
      announce(`Started on ${picked.length} accounts.`);
    } catch (error) { bestofError(clean(error)); }
  });
  hub.onEvent(event => {
    if (event.type !== 'bestof' || (bestof && bestof.id !== event.bestof.id)) return;
    bestof = event.bestof;
    if ($('team-bestof').open) paintBestOf(bestof);
    if (bestof.active && bestof.entries.every(e => e.status !== 'running')) announce('Best of N: every candidate has finished.');
  });

  // ------------------------------------------------- orchestrated teams --
  let orchBack = null;
  const teams = new Map();
  const orchError = m => { $('team-orch-error').textContent = m ? clean(m) : ''; $('team-orch-error').hidden = !m; };
  function openOrchestrate() {
    if (!folder) { showError('Choose a workspace folder first.'); return; }
    if (!accounts.length) { showError('Add an account first.'); return; }
    orchBack = document.activeElement;
    const usable = accounts.filter(a => statuses.get(a.name)?.signedIn !== false);
    const pool = usable.length ? usable : accounts;
    const lead = $('team-orch-lead'), previous = lead.value;
    const firstCodex = pool.find(a => a.provider === 'codex') || pool[0];
    lead.replaceChildren(...pool.map(a => el('option', {value: a.name, text: `${a.name} · ${PROVIDER[a.provider]}`, selected: previous ? a.name === previous : a === firstCodex})));
    const paintWorkers = () => {
      const off = new Set([...document.querySelectorAll('#team-orch-workers input')].filter(b => !b.checked).map(b => b.value));
      $('team-orch-workers').replaceChildren(...pool.map(a => {
        const id = `orch-w-${a.name}`, box = el('input', {type: 'checkbox', id, value: a.name});
        box.checked = !off.has(a.name);
        const own = a.name === lead.value;
        return el('label', {class: 'gw-bool', for: id}, box, el('span', {text: `${a.name} · ${PROVIDER[a.provider]}${own ? ' (the orchestrator itself, for planners and checkers)' : a.provider === 'claude' ? ' (coding)' : ' (planning, checks, browser)'}`}));
      }));
    };
    lead.onchange = paintWorkers;
    paintWorkers();
    orchError('');
    $('team-orch').showModal(); $('team-orch-goal').focus();
  }
  const closeOrch = () => { $('team-orch').close(); (orchBack?.isConnected ? orchBack : $('team-panels')).focus(); };
  $('team-orch-open').addEventListener('click', openOrchestrate);
  $('team-orch-cancel').addEventListener('click', closeOrch);
  $('team-orch').addEventListener('cancel', event => { event.preventDefault(); closeOrch(); });
  $('team-orch-form').addEventListener('submit', async event => {
    event.preventDefault();
    const approvals = document.querySelector('input[name=team-orch-approvals]:checked')?.value || 'orchestrator';
    if (approvals === 'full' && !(await confirmDialog({title: 'Run the team with full access?', body: 'Workers will run commands and change files with no approvals at all. Overkill’s safety checks still stop destructive commands and send them to the orchestrator. Use this only in a workspace you trust.', ok: 'Start with full access'}))) return;
    try {
      const workers = [...document.querySelectorAll('#team-orch-workers input:checked')].map(b => b.value);
      const r = await hub.startTeam({orchestrator: $('team-orch-lead').value, workers, approvals, goal: $('team-orch-goal').value});
      $('team-orch-goal').value = ''; orchError('');
      $('team-orch').close();
      ensureSession(r.session); select(r.session.id, true);
      paintTeamStrip(r.team);
      announce(`Team started. ${r.team.lead} is orchestrating ${r.team.accounts.length} account${r.team.accounts.length === 1 ? '' : 's'}.`);
    } catch (error) { orchError(error); }
  });
  function paintTeamStrip(team) {
    teams.set(team.id, team);
    $('team-orch-dot').hidden = ![...teams.values()].some(t => t.active);
    const s = sessions.get(team.orchestrator);
    if (!s) return;
    if (!s.teamStrip) { s.teamStrip = el('div', {class: 'team-strip', role: 'group', 'aria-label': 'Workers'}); s.panel.firstElementChild?.after(s.teamStrip); }
    const label = team.active ? (team.workers.length ? 'Workers:' : 'No workers yet. Tell the orchestrator what to build.') : 'Team ended.';
    s.teamStrip.replaceChildren(el('span', {text: label}),
      ...team.workers.map(w => button(`${w.name} · ${w.status.replace('_', ' ')}${w.pending ? ` (${w.pending})` : ''}`, 'worker-chip', () => { if (sessions.has(w.session)) select(w.session, true); }, {'data-status': w.status, title: `${w.account}${w.branch ? ` · branch ${w.branch}` : ''}`})),
      team.active ? button('End team', 'subtle', () => attempt(async () => { if (await confirmDialog({title: 'End this team?', body: 'The orchestrator loses its team tools. Worker sessions stay open so you can keep using them.', ok: 'End team'})) { await hub.stopTeam({id: team.id}); announce('Team ended.'); } })) : '');
  }
  hub.onEvent(event => {
    if (event.type !== 'team') return;
    const before = teams.get(event.team.id);
    paintTeamStrip(event.team);
    const asks = event.team.workers.reduce((n, w) => n + w.pending, 0), had = before ? before.workers.reduce((n, w) => n + w.pending, 0) : 0;
    if (asks > had && event.team.approvals === 'me') announce('A worker is waiting for your approval.');
  });

  // ------------------------------------------- default modes (yolo) --
  let modeChoices = null;
  async function paintDefaultModes() {
    modeChoices ||= await hub.modeChoices();
    const p = await hub.policies();
    for (const provider of ['claude', 'codex']) {
      const sel = $(`team-mode-${provider}`), current = p.defaultModes?.[provider] || '';
      sel.replaceChildren(el('option', {value: '', text: 'Ask before tools (default)'}),
        ...modeChoices[provider].filter(m => !(provider === 'claude' ? m.value === 'default' : m.value === 'auto')).map(m => el('option', {value: m.value, text: m.value === 'bypassPermissions' ? `${m.label} (yolo)` : m.value === 'full' ? `${m.label} (no checks at all)` : m.label, title: m.description})));
      sel.value = current;
      sel.dataset.yolo = String(current === 'bypassPermissions' || current === 'full');
      sel.disabled = provider === 'claude' && !!p.machine?.locked?.includes('permissionMode');
    }
  }
  for (const provider of ['claude', 'codex']) $(`team-mode-${provider}`).addEventListener('change', async event => {
    const sel = event.target, v = sel.value;
    if ((v === 'bypassPermissions' || v === 'full') && !(await confirmDialog({title: 'Start new sessions with full access?', body: `New ${PROVIDER[provider]} sessions will run commands and change files without asking. Overkill’s safety checks still stop destructive commands. Use this only in workspaces you trust.`, ok: 'Turn on'}))) { await paintDefaultModes(); return; }
    const r = await attempt(() => hub.setDefaultModes({[provider]: v}));
    if (r) announce(`New ${PROVIDER[provider]} sessions start in ${sel.selectedOptions[0]?.textContent || v}. Running sessions keep their mode; change it from the session's mode menu.`);
    await paintDefaultModes();
  });
  paintDefaultModes().catch(() => {});
  hub.onEvent(event => { if (event.type === 'policies') paintDefaultModes().catch(() => {}); });

  // ----------------------------------------------------------- workflows --
  const flows = window.overkill.workflows, trig = window.overkill.triggers;
  let flowBack = null, flowRuns = [], flowPicked = null;
  const flowError = m => { $('team-workflows-error').textContent = m ? clean(m) : ''; $('team-workflows-error').hidden = !m; };
  async function flowAct(fn, done) { try { flowError(''); await fn(); if (done) announce(done); } catch (error) { flowError(error); } }
  async function paintFlows() {
    const list = await flows.list();
    $('team-workflows-list').replaceChildren(...list.map(w => pluginRow({name: w.name, marketplace: w.scope === 'builtin' ? 'built-in' : w.scope === 'user' ? 'all workspaces' : 'this workspace', scope: w.error ? 'error' : `${w.steps} step${w.steps === 1 ? '' : 's'}${w.shell ? ' · runs shell' : ''}`, description: w.error || w.description || ''}, [
      w.error ? '' : btn('Run', () => openFlowRun(w)),
      w.error ? '' : btn(w.scope === 'builtin' ? 'Copy' : 'Edit', () => flowAct(async () => {
        const {workflow} = await flows.get(w.name);
        $('team-workflows-json').value = JSON.stringify(workflow, null, 2);
        $('team-workflows-scope').value = w.scope === 'user' ? 'user' : 'project';
        $('team-workflows-editor').open = true; $('team-workflows-json').focus();
      })),
      w.scope === 'builtin' ? '' : btn('Delete', () => { if (window.confirm(`Delete the ${w.name} workflow?`)) flowAct(async () => { await flows.remove({name: w.name, scope: w.scope}); await paintFlows(); }, 'Deleted.'); }),
    ].filter(Boolean))));
  }
  function openFlowRun(w) {
    flowPicked = w;
    $('team-workflows-run-title').textContent = `Run ${w.name}`;
    $('team-workflows-inputs').replaceChildren(...w.inputs.flatMap(i => {
      const id = `team-wf-in-${i.name}`;
      const input = i.multiline ? el('textarea', {id, rows: 3, value: i.default || ''}) : el('input', {id, type: 'text', value: i.default || ''});
      input.dataset.input = i.name;
      return [el('label', {for: id, text: `${i.label || i.name}${i.required ? ' *' : ''}`}), input];
    }));
    $('team-workflows-shell-row').hidden = !w.shell; $('team-workflows-shell').checked = false;
    $('team-workflows-run').hidden = false;
    ($('team-workflows-inputs').querySelector('input,textarea') || $('team-workflows-run').querySelector('button[type=submit]')).focus();
  }
  $('team-workflows-run-cancel').addEventListener('click', () => { $('team-workflows-run').hidden = true; flowPicked = null; });
  $('team-workflows-run').addEventListener('submit', event => {
    event.preventDefault();
    if (!flowPicked) return;
    const inputs = Object.fromEntries([...$('team-workflows-inputs').querySelectorAll('[data-input]')].map(n => [n.dataset.input, n.value]));
    flowAct(async () => { await flows.run({name: flowPicked.name, inputs, allowShell: $('team-workflows-shell').checked}); $('team-workflows-run').hidden = true; flowPicked = null; }, 'Workflow started.');
  });
  const STEP_MARK = {waiting: '·', running: '…', done: '✓', failed: '✕', skipped: '–', stopped: '■'};
  function paintFlowRuns() {
    $('team-workflows-runs').replaceChildren(...(flowRuns.length ? flowRuns.slice().reverse().map(r => {
      const steps = el('ol', {class: 'subagent-steps'}, ...r.steps.map(st => {
        const li = el('li', {class: 'subagent-step', 'data-state': st.status === 'failed' ? 'failed' : st.status, 'data-depth': st.parent ? '1' : '0'});
        li.append(`${STEP_MARK[st.status] || '·'} ${st.title || st.id} (${st.type})${st.verdict ? ` · ${st.verdict}` : ''}${st.attempts > 1 ? ` · attempt ${st.attempts}` : ''}${st.items?.length ? ` · ${st.items.filter(i => i.status === 'done').length}/${st.items.length} items` : ''}`);
        if (st.session && sessions.has(st.session)) { const open = el('button', {type: 'button', class: 'linklike', text: 'open session'}); open.addEventListener('click', () => { closeFlows(); select(st.session, true); }); li.append(' ', open); }
        if (st.text) li.title = st.text;
        return li;
      }));
      const buttons = r.status === 'running' ? [btn('Stop', () => flowAct(() => flows.stop(r.id), 'Stopped.'))] : [];
      return el('li', {class: 'plugin-row'}, el('div', {class: 'plugin-text'}, el('strong', {text: `${r.name} · ${r.status}`}), r.error ? el('span', {class: 'plugin-desc', text: r.error}) : '', steps), el('div', {class: 'plugin-actions'}, ...buttons));
    }) : [el('li', {class: 'plugin-empty', text: 'No runs yet.'})]));
  }
  $('team-workflows-save').addEventListener('click', () => flowAct(async () => {
    let workflow;
    try { workflow = JSON.parse($('team-workflows-json').value); } catch (error) { throw new Error(`That is not valid JSON: ${error.message}`); }
    await flows.save({workflow, scope: $('team-workflows-scope').value});
    await paintFlows();
  }, 'Workflow saved.'));
  async function paintTriggers() {
    const {port, triggers: list} = await trig.list();
    $('team-triggers-list').replaceChildren(...(list.length ? list.map(t => pluginRow({name: t.name, marketplace: t.target.type === 'workflow' ? `workflow ${t.target.name}` : `prompt to ${t.target.account}`, scope: t.enabled ? (t.hasSecret ? 'on · signed' : 'on') : 'off', description: [t.url || `not listening${port ? '' : ' yet'}`, t.lastFired ? `last: ${new Date(t.lastFired).toLocaleString()} ${t.lastResult}` : ''].filter(Boolean).join(' · ')}, [
      btn('Copy URL', () => flowAct(async () => { await navigator.clipboard.writeText(t.url); }, 'URL copied. Treat it like a password.')),
      btn(t.enabled ? 'Turn off' : 'Turn on', () => flowAct(async () => { await trig.update({id: t.id, patch: {enabled: !t.enabled}}); await paintTriggers(); })),
      btn('New URL', () => flowAct(async () => { await trig.rotate(t.id); await paintTriggers(); }, 'The old URL stops working now.')),
      btn('Remove', () => { if (window.confirm(`Remove the ${t.name} trigger?`)) flowAct(async () => { await trig.remove(t.id); await paintTriggers(); }); }),
    ])) : [el('li', {class: 'plugin-empty', text: 'No triggers.'})]));
  }
  $('team-triggers-form').addEventListener('submit', event => {
    event.preventDefault();
    const type = $('team-trig-type').value, target = $('team-trig-target').value.trim(), map = $('team-trig-map').value.trim();
    flowAct(async () => {
      let t;
      if (type === 'workflow') { let inputs = {}; if (map) { try { inputs = JSON.parse(map); } catch { throw new Error('Inputs must be JSON, like {"task": "pull_request.title"}.'); } } t = {type, name: target, inputs}; }
      else t = {type, account: target, prompt: map};
      await trig.add({name: $('team-trig-name').value, target: t, secret: $('team-trig-secret').value || undefined});
      $('team-trig-secret').value = ''; $('team-trig-name').value = ''; await paintTriggers();
    }, 'Trigger added.');
  });
  hub.onEvent(event => {
    if (event.type === 'workflow_run') {
      const i = flowRuns.findIndex(r => r.id === event.run.id);
      if (i >= 0) flowRuns[i] = event.run; else flowRuns.push(event.run);
      if ($('team-workflows').open) paintFlowRuns();
      if (event.run.status !== 'running' && i >= 0) announce(`Workflow ${event.run.name} ${event.run.status}.`);
    } else if (event.type === 'triggers' && $('team-workflows').open) paintTriggers().catch(() => {});
    else if (event.type === 'trigger_fire' && !event.fire.ok) showError(`Trigger ${event.fire.name} failed: ${event.fire.error}`);
  });
  async function openFlows() {
    if (!folder) { showError('Choose a workspace folder first.'); return; }
    flowBack = document.activeElement; flowError(''); $('team-workflows-run').hidden = true;
    $('team-workflows').showModal();
    try { flowRuns = await flows.runs(); await paintFlows(); paintFlowRuns(); await paintTriggers(); } catch (error) { flowError(error); }
  }
  const closeFlows = () => { $('team-workflows').close(); (flowBack?.isConnected ? flowBack : $('team-panels')).focus(); };
  $('team-workflows-close').addEventListener('click', closeFlows);
  $('team-workflows').addEventListener('cancel', event => { event.preventDefault(); closeFlows(); });

  // ------------------------------------------------------------- IDE --
  let ideConnected = false;
  window.overkill.ide.clients().then(list => { ideConnected = list.length > 0; }).catch(() => {});
  async function insertIdeSelection() {
    const s = sessions.get(selected);
    if (!s) { showError('Select a session first.'); return; }
    const block = await window.overkill.ide.context();
    if (!block) { showError(ideConnected ? 'Nothing is selected in your editor (or the selection is over 10 minutes old).' : 'No editor is connected. Install the Overkill extension in VS Code, Cursor or Windsurf.'); return; }
    s.textarea.value = s.textarea.value.trim() ? `${block}\n\n${s.textarea.value}` : `${block}\n\n`;
    s.textarea.dispatchEvent(new Event('input')); s.textarea.focus();
  }
  hub.onEvent(event => {
    if (event.type !== 'ide') return;
    if (event.name === 'connected' || event.name === 'disconnected') {
      const was = ideConnected; ideConnected = (event.value?.clients || []).length > 0;
      if (was !== ideConnected) announce(ideConnected ? `Editor connected: ${event.value.clients[0].ide || 'VS Code'}.` : 'Editor disconnected.');
    } else if (event.name === 'ask') {
      // "Ask Overkill about this" in the editor: fill the composer of the selected session.
      const a = event.value || {}, s = sessions.get(selected);
      if (!s) { showError('Select a session in Overkill to ask about code from your editor.'); return; }
      const where = a.file ? `${a.file}${a.range?.start ? `:${a.range.start.line + 1}-${(a.range.end?.line ?? a.range.start.line) + 1}` : ''}` : '';
      const code = a.text ? `\n\`\`\`\n${String(a.text).slice(0, 60000)}\n\`\`\`` : '';
      s.textarea.value = `${a.kind === 'file' ? `About ${where}` : `@selection ${where}${code}`}${a.question ? `\n\n${a.question}` : '\n\n'}`;
      s.textarea.dispatchEvent(new Event('input'));
      window.overkillTeam?.focusWindow?.().catch?.(() => {});
      s.textarea.focus();
    }
  });

  // ---------------------------------------------------------- extensions --
  const deskExtApi = window.overkill.extensions;
  let deskExtBack = null;
  const deskExtFrames = new Map(); // extension name -> iframe (a panel's name comes from its frame, never its messages)
  const deskExtError = m => { $('team-extensions-error').textContent = m ? clean(m) : ''; $('team-extensions-error').hidden = !m; };
  async function paintDeskExt() {
    const st = await deskExtApi.status();
    const pol = await window.overkill.policy().catch(() => null);
    $('team-extensions-policy').hidden = !pol?.active; $('team-extensions-policy').textContent = pol?.active ? `Machine policy: ${pol.restrictions.join(' · ')}` : '';
    // Node's --permission sandbox only exists where the runtime supports it;
    // say plainly when main.js runs without it.
    const sandboxNote = $('team-extensions-sandbox');
    sandboxNote.dataset.active = String(!!st.sandbox);
    sandboxNote.textContent = st.sandbox
      ? `Sandbox active: main.js runs under Node's permission model (${st.sandboxRuntime || 'this runtime'}). It can read only its own folder and cannot start programs, native addons or workers; it can still use the network.`
      : `Sandbox not active: ${st.sandboxRuntime || 'this runtime'} does not support Node's permission model, so main.js runs with your account's file, program and network access. Only the per-call permission checks apply. Turn on only extensions you trust.`;
    $('team-extensions-trust').textContent = st.workspaceTrusted ? "Stop trusting this workspace's extensions" : "Trust this workspace's extensions";
    $('team-extensions-trust').disabled = !st.workspace;
    $('team-extensions-list').replaceChildren(...(st.extensions.length ? st.extensions.map(x => pluginRow({name: x.name, version: x.version, marketplace: x.source, scope: x.status, description: [x.description, x.errors.join(' '), x.permissions.length ? `Permissions: ${x.permissions.join(', ')}` : 'No permissions', x.hasMain && (x.status === 'running' ? !x.sandboxed : !st.sandbox) ? 'main.js runs without the permission sandbox' : ''].filter(Boolean).join(' · ')}, [
      x.errors.length ? '' : btn(x.enabled ? 'Turn off' : 'Turn on', () => deskExtAct(async () => {
        if (!x.enabled && !window.confirm(`Turn on ${x.name}? It asks for: ${x.permissions.join(', ') || 'no permissions'}.${x.hasMain && !st.sandbox ? ' The permission sandbox is not active here, so its main.js runs with your full file and network access.' : ''}`)) return;
        await (x.enabled ? deskExtApi.disable(x.name) : deskExtApi.enable(x.name));
      })),
    ].filter(Boolean))) : [el('li', {class: 'plugin-empty', text: st.blocked ? 'Extensions are turned off by the machine policy.' : 'No extensions yet. Put one in the extensions folder, then Reload.'})]));
    const cmds = await deskExtApi.commands();
    $('team-extensions-commands').replaceChildren(...(cmds.length ? cmds.map(c => pluginRow({name: c.title, marketplace: c.extension, description: c.needsSession ? 'Sends a prompt to the selected session' : 'Runs in the extension'}, [btn('Run', () => deskExtAct(async () => {
      const r = await deskExtApi.run({id: c.id, session: selected || undefined});
      announce(r.sent ? `Sent to the session: ${r.text.slice(0, 80)}` : `Done${r.result !== undefined && r.result !== null ? `: ${JSON.stringify(r.result).slice(0, 120)}` : '.'}`);
    }))])) : [el('li', {class: 'plugin-empty', text: 'No commands.'})]));
    const panels = await deskExtApi.panels();
    const keep = new Set(panels.map(p => p.url));
    for (const [name, frame] of deskExtFrames) if (!keep.has(frame.src)) { frame.closest('.ext-panel')?.remove(); deskExtFrames.delete(name); }
    for (const p of panels) {
      if ([...deskExtFrames.values()].some(f => f.src === p.url)) continue;
      const frame = el('iframe', {sandbox: 'allow-scripts', src: p.url, title: `${p.title} (${p.extension})`, class: 'ext-frame'});
      deskExtFrames.set(p.extension, frame);
      $('team-extensions-panels').append(el('section', {class: 'ext-panel'}, el('h4', {text: `${p.title} · ${p.extension}`}), frame));
    }
    if (!panels.length) $('team-extensions-panels').replaceChildren(el('p', {class: 'plugin-empty', text: 'No panels.'}));
    else $('team-extensions-panels').querySelector(':scope > p.plugin-empty')?.remove();
  }
  async function deskExtAct(fn) { try { deskExtError(''); await fn(); await paintDeskExt(); } catch (error) { deskExtError(error); } }
  window.addEventListener('message', async event => {
    for (const [name, frame] of deskExtFrames) {
      if (event.source !== frame.contentWindow) continue;
      const reply = await deskExtApi.panelMessage({name, message: event.data}).catch(error => ({type: 'overkill:response', id: event.data?.id ?? null, error: {code: -32603, message: String(error.message || error)}}));
      frame.contentWindow?.postMessage(reply, '*');
      return;
    }
  });
  hub.onEvent(event => {
    if (event.type !== 'ext_event') return;
    if (event.name === 'panel-event') { const frame = deskExtFrames.get(event.value.extension); frame?.contentWindow?.postMessage({type: 'overkill:event', event: event.value.event}, '*'); }
    else if (event.name === 'send') announce(`${event.value.extension} sent a message to a session.`);
    else if (event.name === 'change' && $('team-extensions').open) paintDeskExt().catch(() => {});
  });
  async function openDeskExt() {
    deskExtBack = document.activeElement; deskExtError('');
    $('team-extensions').showModal();
    try { await paintDeskExt(); } catch (error) { deskExtError(error); }
    $('team-extensions-reload').focus();
  }
  const closeDeskExt = () => { $('team-extensions').close(); (deskExtBack?.isConnected ? deskExtBack : $('team-panels')).focus(); };
  $('team-extensions-close').addEventListener('click', closeDeskExt);
  $('team-extensions').addEventListener('cancel', event => { event.preventDefault(); closeDeskExt(); });
  $('team-extensions-reload').addEventListener('click', () => deskExtAct(() => deskExtApi.reload()));
  $('team-extensions-folder').addEventListener('click', () => deskExtAct(() => deskExtApi.openFolder()));
  $('team-extensions-trust').addEventListener('click', () => deskExtAct(async () => {
    const st = await deskExtApi.status();
    if (st.workspaceTrusted) await deskExtApi.untrustWorkspace();
    else if (window.confirm('Trust the extensions in this workspace? Code in .overkill/extensions will run (sandboxed) when you turn each one on.')) await deskExtApi.trustWorkspace();
  }));

  // ---------------------------------------------------------- telemetry --
  let telBack = null;
  const telError = m => { $('team-telemetry-error').textContent = m ? clean(m) : ''; $('team-telemetry-error').hidden = !m; };
  async function paintTelemetry() {
    const t = await window.overkill.telemetry.get();
    $('team-telemetry-enabled').checked = t.enabled; $('team-telemetry-endpoint').value = t.endpoint; $('team-telemetry-content').checked = t.includeContent;
    $('team-telemetry-content').disabled = t.contentLocked;
    $('team-telemetry-headers').value = ''; $('team-telemetry-headers').placeholder = t.headerNames.length ? `Saved: ${t.headerNames.join(', ')} (leave empty to keep)` : 'x-honeycomb-team: your-key (one per line; kept encrypted)';
    $('team-telemetry-policy').hidden = !t.disabledByPolicy; $('team-telemetry-policy').textContent = t.disabledByPolicy ? "Your administrator's machine policy turns telemetry export off." : '';
    $('team-telemetry-form').querySelector('button[type=submit]').disabled = t.disabledByPolicy;
    const stats = await window.overkill.telemetry.stats();
    $('team-telemetry-status').textContent = stats ? `Exporting. Sent ${stats.sentSpans ?? stats.spans ?? 0} spans${stats.lastError ? `; last error: ${stats.lastError}` : ''}.` : t.enabled ? 'Not exporting.' : '';
  }
  async function openTelemetry() {
    telBack = document.activeElement; telError('');
    $('team-telemetry').showModal();
    try { await paintTelemetry(); } catch (error) { telError(error); }
    $('team-telemetry-enabled').focus();
  }
  const closeTelemetry = () => { $('team-telemetry').close(); (telBack?.isConnected ? telBack : $('team-panels')).focus(); };
  $('team-telemetry-close').addEventListener('click', closeTelemetry);
  $('team-telemetry').addEventListener('cancel', event => { event.preventDefault(); closeTelemetry(); });
  $('team-telemetry-form').addEventListener('submit', async event => {
    event.preventDefault();
    try { telError(''); await window.overkill.telemetry.save({enabled: $('team-telemetry-enabled').checked, endpoint: $('team-telemetry-endpoint').value, headers: $('team-telemetry-headers').value, keepHeaders: true, includeContent: $('team-telemetry-content').checked}); await paintTelemetry(); announce('Saved.'); }
    catch (error) { telError(error); }
  });

  // --------------------------------------------------------- remote runs --
  const remoteRunsApi = window.overkill.remoteRuns;
  let remoteBack = null, remoteList = [];
  const remoteError = m => { $('team-remoteruns-error').textContent = m ? clean(m) : ''; $('team-remoteruns-error').hidden = !m; };
  const REMOTE_MODES = {claude: [['acceptEdits', 'Accept edits'], ['default', 'Ask (stops at the first prompt)'], ['plan', 'Plan only'], ['bypassPermissions', 'Bypass all checks']], codex: [['auto', 'Workspace write'], ['read-only', 'Read only'], ['full', 'No sandbox, no approvals']]};
  const paintRemoteModes = () => $('team-remoteruns-mode').replaceChildren(...REMOTE_MODES[$('team-remoteruns-provider').value].map(([v, label]) => el('option', {value: v, text: label})));
  const money = n => `$${(Number(n) || 0).toFixed(n >= 1 ? 2 : 4)}`;
  function paintRemoteRuns() {
    $('team-remoteruns-list').replaceChildren(...(remoteList.length ? remoteList.slice().reverse().map(r => {
      const live = r.status === 'running' || r.status === 'starting';
      const buttons = [];
      if (live) buttons.push(btn('Stop', () => remoteAct(() => remoteRunsApi.stop(r.id), 'Stopped.')));
      else if (r.sessionId) buttons.push(btn('Continue', () => { const text = window.prompt('Next message for this run:'); if (text?.trim()) remoteAct(() => remoteRunsApi.continue({id: r.id, prompt: text}), 'Sent. The run keeps going on the remote.'); }));
      buttons.push(btn('Transcript', () => remoteAct(async () => {
        const events = await remoteRunsApi.history(r.id);
        const pre = $('team-remoteruns-transcript');
        pre.textContent = events.map(e => e.kind === 'message' ? `> ${e.text}` : e.kind === 'text_final' ? e.text : e.kind === 'tool' ? `  [${e.name}] ${e.input || ''}` : e.kind === 'error' ? `! ${e.message}` : '').filter(Boolean).join('\n\n') || 'No output yet.';
        pre.hidden = false;
      })));
      if (!live) buttons.push(btn('Remove', () => { if (window.confirm(`Remove this run and delete its folder${r.runtimeType === 'ssh' ? ` on ${r.where}` : ' and sandbox'}?`)) remoteAct(() => remoteRunsApi.remove({id: r.id}), 'Removed.'); }));
      const state = r.needsLogin ? 'needs the CLI signed in on the remote' : r.unreachable ? `can't reach it: ${r.unreachable}` : r.status;
      return el('li', {class: 'plugin-row', 'data-run': r.id}, el('div', {class: 'plugin-text'}, el('strong', {text: r.prompt}), el('span', {class: 'plugin-meta', text: `${r.provider === 'codex' ? 'Codex' : 'Claude Code'} on ${r.where} · ${state} · ${money(r.costUsd)}`}), r.error ? el('span', {class: 'plugin-desc', text: r.error}) : r.lastAnswer ? el('span', {class: 'plugin-desc', text: r.lastAnswer.slice(0, 400)}) : ''), el('div', {class: 'plugin-actions'}, ...buttons));
    }) : [el('li', {class: 'plugin-empty', text: 'No remote runs yet.'})]));
  }
  async function remoteAct(fn, done) { try { remoteError(''); await fn(); if (done) announce(done); remoteList = await remoteRunsApi.list(); paintRemoteRuns(); } catch (error) { remoteError(error); } }
  async function paintRemoteTargets() {
    const targets = await remoteRunsApi.targets();
    const keep = $('team-remoteruns-target').value;
    $('team-remoteruns-target').replaceChildren(...(targets.length ? targets.map(t => el('option', {value: t.name, text: `${t.name} (${t.type === 'ssh' ? `SSH ${t.where}` : t.where})`})) : [el('option', {value: '', text: 'Add an SSH runtime or a cloud sandbox first'})]));
    if (targets.some(t => t.name === keep)) $('team-remoteruns-target').value = keep;
    const cloud = targets.filter(t => t.type !== 'ssh');
    $('team-remoteruns-targets').replaceChildren(...(cloud.length ? cloud.map(t => el('li', {class: 'plugin-row'}, el('div', {class: 'plugin-text'}, el('strong', {text: t.name}), el('span', {class: 'plugin-meta', text: t.where})), el('div', {class: 'plugin-actions'}, btn('Remove', () => remoteAct(async () => { await remoteRunsApi.removeTarget(t.name); await paintRemoteTargets(); })))))
      : [el('li', {class: 'plugin-empty', text: 'No cloud sandboxes saved.'})]));
  }
  async function openRemoteRuns() {
    remoteBack = document.activeElement; remoteError(''); $('team-remoteruns-transcript').hidden = true;
    paintRemoteModes();
    $('team-remoteruns').showModal();
    try { await paintRemoteTargets(); remoteList = await remoteRunsApi.list(); paintRemoteRuns(); } catch (error) { remoteError(error); }
    $('team-remoteruns-prompt').focus();
  }
  const closeRemoteRuns = () => { $('team-remoteruns').close(); (remoteBack?.isConnected ? remoteBack : $('team-panels')).focus(); };
  $('team-remoteruns-close').addEventListener('click', closeRemoteRuns);
  $('team-remoteruns').addEventListener('cancel', event => { event.preventDefault(); closeRemoteRuns(); });
  $('team-remoteruns-provider').addEventListener('change', paintRemoteModes);
  $('team-remoteruns-form').addEventListener('submit', event => {
    event.preventDefault();
    const prompt = $('team-remoteruns-prompt').value.trim();
    if (!prompt) { remoteError('Write the task first.'); return; }
    remoteAct(async () => {
      await remoteRunsApi.start({target: $('team-remoteruns-target').value, provider: $('team-remoteruns-provider').value, permissionMode: $('team-remoteruns-mode').value, model: $('team-remoteruns-model').value.trim(), workspace: $('team-remoteruns-folder').value.trim() || undefined, prompt});
      $('team-remoteruns-prompt').value = '';
    }, 'Started. It keeps running on the remote even if you close the app.');
  });
  $('team-remoteruns-target-form').addEventListener('submit', event => {
    event.preventDefault();
    const type = $('team-cloud-type').value, image = $('team-cloud-image').value.trim();
    remoteAct(async () => {
      await remoteRunsApi.saveTarget({name: $('team-cloud-name').value.trim(), type, apiKey: $('team-cloud-key').value, path: $('team-cloud-path').value.trim() || undefined, ...(type === 'e2b' ? {template: image} : image ? {snapshot: image} : {})});
      $('team-cloud-key').value = ''; await paintRemoteTargets();
    }, 'Saved. The API key is encrypted on this computer.');
  });
  hub.onEvent(event => {
    if (event.type === 'remoteruns') { remoteList = event.runs || []; if ($('team-remoteruns').open) paintRemoteRuns(); }
    else if (event.type === 'remoterun_event' && event.event?.kind === 'turn_end') {
      const r = remoteList.find(x => x.id === event.event.run);
      announce(`Remote run finished${r ? ` on ${r.where}` : ''}: ${String(event.event.text || event.event.error || '').slice(0, 140)}`);
    }
  });

  // ------------------------------------------------------- security scan --
  let securityBack = null, lastScan = null;
  const securityError = m => { $('team-security-error').textContent = m ? clean(m) : ''; $('team-security-error').hidden = !m; };
  function paintSecurity(r) {
    $('team-security-tools').replaceChildren(...r.tools.map(t => el('li', {text: `${t.name}: ${t.ran ? `${t.count} finding${t.count === 1 ? '' : 's'}` : t.note}`})));
    $('team-security-findings').replaceChildren(...r.findings.map(f => el('li', {text: `[${f.severity}] ${f.file}${f.line ? `:${f.line}` : ''} · ${f.tool} ${f.rule} · ${f.message}`})));
    $('team-security-status').textContent = `${r.at ? `Last scan ${new Date(r.at).toLocaleTimeString()}: ` : ''}${r.findings.length} finding${r.findings.length === 1 ? '' : 's'}${r.truncated ? ' (cut off)' : ''}.${r.reviewer ? ` ${r.reviewer.account} is red-teaming the workspace for security.` : ''}`;
    $('team-security-send').hidden = !r.findings.length || !selected;
  }
  async function openSecurity() {
    if (!folder) { showError('Choose a workspace folder first.'); return; }
    securityBack = document.activeElement; securityError('');
    clearSecurityBadge();
    // A scan started from somewhere else (a workflow, an extension) shows here too.
    if (!lastScan) { const last = await window.overkillTeam.securityLast().catch(() => null); if (last && (!last.workspace || last.workspace === folder)) lastScan = last; }
    if (lastScan) paintSecurity(lastScan);
    $('team-security').showModal(); $('team-security-form').querySelector('button[type=submit]').focus();
  }
  const closeSecurity = () => { $('team-security').close(); (securityBack?.isConnected ? securityBack : $('team-panels')).focus(); };
  $('team-security-close').addEventListener('click', closeSecurity);
  $('team-security').addEventListener('cancel', event => { event.preventDefault(); closeSecurity(); });
  $('team-security-form').addEventListener('submit', async event => {
    event.preventDefault();
    securityError(''); $('team-security-status').textContent = 'Scanning…'; $('team-security-send').hidden = true;
    $('team-security-tools').replaceChildren(); $('team-security-findings').replaceChildren();
    try {
      ownScan = true;
      const r = lastScan = await hub.securityScan({audits: $('team-security-audits').checked, review: $('team-security-review').checked});
      paintSecurity(r); clearSecurityBadge();
    } catch (error) { $('team-security-status').textContent = ''; securityError(error); }
    finally { ownScan = false; }
  });
  // The hub announces every scan, including ones this dialog did not start.
  let ownScan = false;
  function clearSecurityBadge() { $('team-security-count').hidden = true; $('team-security-count').textContent = ''; }
  hub.onEvent(event => {
    if (event.type !== 'security_scan' || ownScan) return;
    const r = event.result || {}, n = Number(r.findings) || 0;
    window.overkillTeam.securityLast().then(last => { if (last) { lastScan = last; if ($('team-security').open) paintSecurity(last); } }).catch(() => {});
    if (!$('team-security').open && n) { $('team-security-count').hidden = false; $('team-security-count').textContent = String(n); $('team-security-open').setAttribute('aria-label', `Security scan, ${n} new finding${n === 1 ? '' : 's'}`); }
    toast(`Security scan finished: ${n} finding${n === 1 ? '' : 's'}${r.reviewer ? `; ${r.reviewer.account} is red-teaming` : ''}.`, n ? {label: 'Show', run: () => openSecurity()} : null);
  });
  $('team-security-send').addEventListener('click', () => attempt(async () => {
    if (!selected || !lastScan) return;
    const lines = lastScan.findings.map(f => `- [${f.severity}] ${f.tool} ${f.rule}: ${f.file}${f.line ? `:${f.line}` : ''} — ${f.message}`).join('\n');
    await hub.send({session: selected, text: `A security scan of this workspace found these issues. Check each one; fix the real ones (rotate nothing yourself, tell me which secrets need rotating) and explain any false positives:\n\n${lines}`});
    closeSecurity(); announce('Sent the findings to the current session.');
  }));

  // ----------------------------------------------------------- plugins --
  let pluginsBack = null, pluginState = null;
  const pluginError = m => { $('team-plugins-error').textContent = m ? clean(m) : ''; $('team-plugins-error').hidden = !m; };
  const pluginStatus = m => { $('team-plugins-status').textContent = m || ''; };
  async function pluginRun(input, label) {
    pluginError(''); pluginStatus(`${label}…`);
    try {
      let r = await hub.pluginAction({account: $('team-plugins-account').value, scope: $('team-plugins-scope').value, ...input});
      if (r.needsConfirm) {
        // A marketplace-declared install command: the person reads it and decides.
        if (!window.confirm(`Installing ${r.plugin} runs this command from its marketplace:\n\n${r.command}\n\nRun it?`)) { pluginStatus('Not installed.'); return; }
        r = await hub.pluginAction({account: $('team-plugins-account').value, scope: $('team-plugins-scope').value, ...input, acceptCommand: r.sha256});
      }
      pluginStatus(`${label}: done.${r.restart ? ' New sessions pick it up.' : ''}`);
      await loadPlugins();
    } catch (error) { pluginStatus(''); pluginError(error); }
  }
  function pluginRow(p, buttons) {
    return el('li', {class: 'plugin-row'}, el('div', {class: 'plugin-text'}, el('strong', {text: p.name}), el('span', {class: 'plugin-meta', text: [p.marketplace, p.version && `v${p.version}`, p.scope, p.enabled === false && 'disabled'].filter(Boolean).join(' · ')}), el('span', {class: 'plugin-desc', text: p.description || ''})), el('div', {class: 'plugin-actions'}, ...buttons));
  }
  const btn = (text, fn) => { const b = el('button', {type: 'button', text}); b.addEventListener('click', fn); return b; };
  function paintPlugins() {
    const s = pluginState; if (!s) return;
    $('team-plugins-installed').replaceChildren(...(s.installed.length ? s.installed.map(p => pluginRow(p, [
      btn(p.enabled ? 'Disable' : 'Enable', () => pluginRun({action: p.enabled ? 'disable' : 'enable', plugin: p.id}, `${p.enabled ? 'Disabling' : 'Enabling'} ${p.name}`)),
      btn('Update', () => pluginRun({action: 'update', plugin: p.id}, `Updating ${p.name}`)),
      btn('Uninstall', () => { if (window.confirm(`Uninstall ${p.name} from ${s.account}?`)) pluginRun({action: 'uninstall', plugin: p.id}, `Uninstalling ${p.name}`); }),
    ])) : [el('li', {class: 'plugin-empty', text: 'No plugins installed for this account.'})]));
    $('team-plugins-markets').replaceChildren(...(s.marketplaces.length ? s.marketplaces.map(m => pluginRow({name: m.name, description: m.source}, [
      btn('Refresh', () => pluginRun({action: 'marketplace-update', name: m.name}, `Refreshing ${m.name}`)),
      btn('Remove', () => { if (window.confirm(`Remove the ${m.name} marketplace from ${s.account}?`)) pluginRun({action: 'marketplace-remove', name: m.name}, `Removing ${m.name}`); }),
    ])) : [el('li', {class: 'plugin-empty', text: 'No marketplaces added.'})]));
    const q = $('team-plugins-filter').value.trim().toLowerCase();
    const avail = s.available.filter(p => !q || `${p.name} ${p.description} ${p.marketplace}`.toLowerCase().includes(q)).slice(0, 100);
    $('team-plugins-available').replaceChildren(...(avail.length ? avail.map(p => pluginRow(p, [btn('Install', () => pluginRun({action: 'install', plugin: p.id}, `Installing ${p.name}`))])) : [el('li', {class: 'plugin-empty', text: q ? 'No plugins match.' : 'Nothing available. Add a marketplace first.'})]));
  }
  async function loadPlugins() {
    try { pluginState = await hub.plugins({account: $('team-plugins-account').value}); paintPlugins(); }
    catch (error) { pluginError(error); }
  }
  async function openPlugins() {
    pluginsBack = document.activeElement; pluginError(''); pluginStatus('Loading…');
    const accounts = (await hub.accounts().catch(() => [])).filter(a => a.provider === 'claude');
    if (!accounts.length) { showError('Add a Claude Code account first. Plugins are a Claude Code feature.'); return; }
    $('team-plugins-account').replaceChildren(...accounts.map(a => el('option', {value: a.name, text: a.name})));
    $('team-plugins').showModal(); $('team-plugins-account').focus();
    await loadPlugins(); if (!$('team-plugins-error').hidden) pluginStatus(''); else pluginStatus('');
  }
  const closePlugins = () => { $('team-plugins').close(); (pluginsBack?.isConnected ? pluginsBack : $('team-panels')).focus(); };
  $('team-plugins-close').addEventListener('click', closePlugins);
  $('team-plugins').addEventListener('cancel', event => { event.preventDefault(); closePlugins(); });
  $('team-plugins-account').addEventListener('change', () => loadPlugins());
  $('team-plugins-filter').addEventListener('input', () => paintPlugins());
  $('team-plugins-add').addEventListener('submit', event => { event.preventDefault(); const source = $('team-plugins-source').value.trim(); if (source) pluginRun({action: 'marketplace-add', source}, `Adding ${source}`).then(() => { if ($('team-plugins-error').hidden) $('team-plugins-source').value = ''; }); });

  // ---------------------------------------------------------- dev check --
  const devCheck = window.overkill.devCheck;
  let devBack = null;
  const devError = m => { $('team-devcheck-error').textContent = m ? clean(m) : ''; $('team-devcheck-error').hidden = !m; };
  function paintDevCheck(r) {
    $('team-devcheck-status').textContent = !r ? '' : r.ok ? `No problems found at ${r.url}.` : `${r.problems.length} problem${r.problems.length === 1 ? '' : 's'} at ${r.url}:`;
    $('team-devcheck-problems').replaceChildren(...(r?.problems || []).map(p => el('li', {text: p})));
  }
  async function openDevCheck() {
    if (!folder) { showError('Choose a workspace folder first.'); return; }
    devBack = document.activeElement; devError(''); paintDevCheck(null);
    const cfg = await devCheck.get().catch(() => ({}));
    $('team-devcheck-url').value = cfg.url || ''; $('team-devcheck-auto').checked = !!cfg.auto;
    $('team-devcheck').showModal(); $('team-devcheck-url').focus();
  }
  const closeDevCheck = () => { $('team-devcheck').close(); (devBack?.isConnected ? devBack : $('team-panels')).focus(); };
  $('team-devcheck-close').addEventListener('click', closeDevCheck);
  $('team-devcheck').addEventListener('cancel', event => { event.preventDefault(); closeDevCheck(); });
  $('team-devcheck-form').addEventListener('submit', async event => {
    event.preventDefault();
    try { const cfg = await devCheck.set({url: $('team-devcheck-url').value, auto: $('team-devcheck-auto').checked}); devError(''); announce(cfg.auto ? 'Saved. The dev server is checked after each turn that changes files.' : 'Saved.'); }
    catch (error) { devError(error); }
  });
  $('team-devcheck-run').addEventListener('click', async () => {
    try { devError(''); $('team-devcheck-status').textContent = 'Checking…'; paintDevCheck(await devCheck.run({url: $('team-devcheck-url').value})); }
    catch (error) { $('team-devcheck-status').textContent = ''; devError(error); }
  });
  hub.onEvent(event => { if (event.type === 'devcheck' && $('team-devcheck').open) paintDevCheck(event.result); });

  // ------------------------------------------------------------- PR agent --
  const prWatch = window.overkill.prWatch;
  let prBack = null;
  const prError = message => { $('team-prwatch-error').textContent = message || ''; $('team-prwatch-error').hidden = !message; };
  const PR_EVENT = {checks_failed: 'CI failed', review_comments: 'review comments', conflict: 'conflict', new_pr: 'new PR', merged: 'merged', closed: 'closed'};
  function paintPrWatches(items) {
    const list = items || [];
    $('team-prwatch-empty').hidden = list.length > 0;
    $('team-prwatch-list').replaceChildren(...list.map(w => {
      const label = w.kind === 'repo' ? 'New pull requests in this repository' : `PR #${w.number}${w.pr?.title ? ` · ${w.pr.title}` : ''}`;
      const state = w.finished ? `finished (${w.finished})` : !w.enabled ? 'paused' : w.lastError ? `error: ${w.lastError}` : w.lastPoll ? `checked ${new Date(w.lastPoll).toLocaleTimeString(undefined, {hour: 'numeric', minute: '2-digit'})}` : 'waiting for the first check';
      const last = w.lastEvent ? ` · last: ${PR_EVENT[w.lastEvent.event] || w.lastEvent.event} at ${new Date(w.lastEvent.at).toLocaleString(undefined, {dateStyle: 'short', timeStyle: 'short'})}` : '';
      return el('li', {class: 'schedule-item'},
        el('div', {class: 'schedule-main'},
          el('p', {class: 'schedule-prompt', text: label}),
          el('p', {class: 'schedule-meta', text: `${w.account} · ${state} · ${w.fired} sent${last}${w.kind === 'pr' ? (w.allowPush ? ' · may push' : ' · no push') : ''}`})),
        el('div', {class: 'schedule-actions'},
          w.finished ? null : button('Check now', 'subtle', () => attempt(async () => { const r = await prWatch.poll(w.id); announce(r.skipped ? 'Already checking.' : r.events?.length ? `${r.events.length} event${r.events.length === 1 ? '' : 's'} sent.` : 'Nothing new.'); paintPrWatches(await prWatch.list()); }), {'aria-label': `Check now: ${label}`}),
          w.finished ? null : button(w.enabled ? 'Pause' : 'Resume', 'subtle', () => attempt(async () => { await prWatch.update({id: w.id, enabled: !w.enabled}); paintPrWatches(await prWatch.list()); }), {'aria-label': `${w.enabled ? 'Pause' : 'Resume'}: ${label}`}),
          button('Remove', 'subtle', () => attempt(async () => { await prWatch.remove(w.id); paintPrWatches(await prWatch.list()); announce('Stopped watching.'); }), {'aria-label': `Stop watching: ${label}`})));
    }));
  }
  const syncPrKind = () => { for (const node of document.querySelectorAll('.prwatch-pr')) node.hidden = $('team-prwatch-kind').value === 'repo'; };
  async function openPrWatch() {
    if (!folder) { showError('Choose a workspace folder first.'); return; }
    if (!accounts.length) { showError('Add an account first.'); return; }
    prBack = document.activeElement;
    $('team-prwatch-account').replaceChildren(...accounts.map(a => el('option', {value: a.name, text: `${a.name} · ${PROVIDER[a.provider]}${a.role === 'reviewer' ? ' (reviewer)' : ''}`})));
    syncPrKind(); prError('');
    paintPrWatches(await prWatch.list().catch(() => []));
    $('team-prwatch').showModal(); $('team-prwatch-kind').focus();
  }
  const closePrWatch = () => { $('team-prwatch').close(); (prBack?.isConnected ? prBack : $('team-panels')).focus(); };
  $('team-prwatch-kind').addEventListener('change', () => {
    syncPrKind();
    const reviewer = accounts.find(a => a.role === 'reviewer'), lead = accounts.find(a => a.role === 'main');
    const pick = $('team-prwatch-kind').value === 'repo' ? reviewer || lead : lead;
    if (pick) $('team-prwatch-account').value = pick.name;
  });
  $('team-prwatch-close').addEventListener('click', closePrWatch);
  $('team-prwatch').addEventListener('cancel', event => { event.preventDefault(); closePrWatch(); });
  $('team-prwatch-form').addEventListener('submit', async event => {
    event.preventDefault();
    const kind = $('team-prwatch-kind').value;
    try {
      await prWatch.add({kind, account: $('team-prwatch-account').value, ...(kind === 'pr' ? {number: $('team-prwatch-number').value, allowPush: $('team-prwatch-push').checked} : {})});
      $('team-prwatch-number').value = ''; prError('');
      paintPrWatches(await prWatch.list());
      announce(kind === 'pr' ? 'Watching the pull request.' : 'Watching for new pull requests.');
    } catch (error) { prError(clean(error)); }
  });
  hub.onEvent(event => { if (event.type === 'pr_watches' && $('team-prwatch').open) paintPrWatches(event.items); });

  // -------------------------------------------------------------- fan-out --
  let fanout = null, fanoutBack = null;
  const fanoutError = message => { $('team-fanout-error').textContent = message || ''; $('team-fanout-error').hidden = !message; };
  const FAN_STATE = {waiting: 'Waiting', starting: 'Starting…', running: 'Working…', done: 'Done', failed: 'Failed', skipped: 'Skipped', stopped: 'Stopped'};
  function paintFanOut(f) {
    $('team-fanout-setup').hidden = !!f;
    $('team-fanout-table').hidden = !f;
    $('team-fanout-copy').hidden = !f; $('team-fanout-stop').hidden = !f?.active; $('team-fanout-new').hidden = !f || f.active;
    if (!f) { $('team-fanout-status').textContent = ''; return; }
    const n = s => f.items.filter(i => i.status === s).length;
    $('team-fanout-status').textContent = f.active ? `${n('done')} of ${f.items.length} done · ${n('running') + n('starting')} working · ${n('waiting')} waiting` : `Finished: ${n('done')} done, ${n('failed')} failed${n('skipped') + n('stopped') ? `, ${n('skipped') + n('stopped')} not run` : ''}.`;
    $('team-fanout-table').tBodies[0].replaceChildren(...f.items.map(i => el('tr', {},
      el('th', {scope: 'row', text: String(i.i + 1)}), el('td', {text: i.text.length > 120 ? `${i.text.slice(0, 120)}…` : i.text}),
      el('td', {text: `${i.account}${i.branch ? ` · ${i.branch}` : ''}`}),
      el('td', {}, f.worktree && sessions.has(i.session) ? button(FAN_STATE[i.status] || i.status, 'subtle', () => { closeFanOut(); select(i.session, true); }, {title: 'Open this session'}) : document.createTextNode(FAN_STATE[i.status] || i.status)),
      el('td', {}, el('div', {text: i.answer || ''})))));
  }
  async function openFanOut() {
    if (!folder) { showError('Choose a workspace folder first.'); return; }
    if (!fanout) { const f = await hub.fanOutState().catch(() => null); if (f?.active) fanout = f; } // a run started before a window reload
    if (!accounts.length) { showError('Add an account first.'); return; }
    fanoutBack = document.activeElement;
    if (!fanout) $('team-fanout-accounts').replaceChildren(...accounts.map((a, i) => { const id = `fo-acc-${a.name}`; const box = el('input', {type: 'checkbox', id, value: a.name}); box.checked = i === 0; return el('label', {class: 'gw-bool', for: id}, box, el('span', {text: `${a.name} · ${PROVIDER[a.provider]}${a.role === 'reviewer' ? ' (reviewer)' : ''}`})); }));
    fanoutError(''); paintFanOut(fanout);
    $('team-fanout').showModal(); (fanout ? $('team-fanout-close') : $('team-fanout-prompt')).focus();
  }
  const closeFanOut = () => { $('team-fanout').close(); (fanoutBack?.isConnected ? fanoutBack : $('team-panels')).focus(); };
  $('team-fanout-close').addEventListener('click', closeFanOut);
  $('team-fanout').addEventListener('cancel', event => { event.preventDefault(); closeFanOut(); });
  $('team-fanout-stop').addEventListener('click', () => attempt(async () => { fanout = await hub.stopFanOut(fanout.id); paintFanOut(fanout); announce('Fan-out stopped.'); }));
  $('team-fanout-new').addEventListener('click', () => { fanout = null; openFanOut(); });
  $('team-fanout-copy').addEventListener('click', () => attempt(async () => copyText(await hub.fanOutMarkdown(fanout.id))));
  $('team-fanout-setup').addEventListener('submit', async event => {
    event.preventDefault();
    const picked = [...document.querySelectorAll('#team-fanout-accounts input:checked')].map(box => box.value);
    try {
      fanout = await hub.startFanOut({prompt: $('team-fanout-prompt').value, items: $('team-fanout-items').value.split(/\r?\n/), accounts: picked, concurrency: Number($('team-fanout-concurrency').value), worktrees: $('team-fanout-worktrees').checked});
      fanoutError(''); paintFanOut(fanout); $('team-fanout-close').focus();
      announce(`Fan-out started: ${fanout.items.length} items.`);
    } catch (error) { fanoutError(clean(error)); }
  });
  hub.onEvent(event => {
    if (event.type !== 'fanout' || !fanout || fanout.id !== event.fanout.id) return;
    const was = fanout.active; fanout = event.fanout;
    if ($('team-fanout').open) paintFanOut(fanout);
    if (was && !fanout.active) announce('Fan-out finished.');
  });

  // ------------------------------------------------------------- hand-off --
  let handoffBack = null;
  function handOff(from, text, target) {
    const quoted = text.trim().split('\n').map(l => `> ${l}`).join('\n');
    const block = `${from.info.account} (${PROVIDER[from.info.provider]}) wrote:\n\n${quoted}\n\n`;
    target.textarea.value = target.textarea.value.trim() ? `${target.textarea.value.trimEnd()}\n\n${block}` : block;
    select(target.info.id, false);
    target.textarea.focus(); target.textarea.setSelectionRange(target.textarea.value.length, target.textarea.value.length);
    target.textarea.dispatchEvent(new Event('input'));
    announce(`${from.info.account}’s answer is in ${target.info.account}’s message box. Add what to do with it, then send.`);
  }
  function openHandoff(from, text) {
    if (!text?.trim()) { showError('That answer is empty.'); return; }
    handoffBack = document.activeElement;
    const targets = [...sessions.values()].filter(x => x.info.id !== from.info.id && x.info.status !== 'closed');
    const startable = accounts.filter(a => statuses.get(a.name)?.signedIn && !liveSession(a.name));
    const close = () => $('team-handoff').close();
    $('team-handoff-list').replaceChildren(
      ...targets.map(t => el('li', {}, button(`${t.info.account} · ${roleLabel(t.info)}`, 'handoff-target', () => { close(); handOff(from, text, t); }, {'data-provider': t.info.provider}))),
      ...startable.map(a => el('li', {}, button(`New session as ${a.name} · ${meta.labels[a.role] || a.role}`, 'handoff-target', async () => {
        close();
        await attempt(async () => { const info = await hub.start({name: a.name}); handOff(from, text, ensureSession(info)); });
      }, {'data-provider': a.provider}))));
    if (!targets.length && !startable.length) $('team-handoff-list').append(el('li', {class: 'side-empty', text: 'No other session or signed-in account to send to.'}));
    $('team-handoff').showModal();
    ($('team-handoff-list').querySelector('button') || $('team-handoff-close')).focus();
  }
  $('team-handoff-close').addEventListener('click', () => { $('team-handoff').close(); handoffBack?.focus?.(); });
  $('team-handoff').addEventListener('cancel', event => { event.preventDefault(); $('team-handoff').close(); handoffBack?.focus?.(); });

  // ---------------------------------------------------- ask and compare --
  // One prompt to several sessions; each answer fills a column as it lands.
  let compare = null, compareBack = null;
  function compareColumns() {
    $('team-compare-results').replaceChildren(...(compare ? [...compare.entries.values()].map(c => {
      const body = c.text ? md.render(c.text, {onCopy: copyText}) : el('p', {class: 'compare-wait', text: c.error ? c.error : c.sent ? 'Working…' : 'Waiting for its current answer to finish…'});
      const copy = c.text ? button('Copy', 'subtle', () => copyText(c.text).then(() => announce(`Copied ${c.account}’s answer.`)).catch(showError), {'aria-label': `Copy ${c.account}’s answer`}) : null;
      const open = button('Open session', 'subtle', () => { $('team-compare').close(); select(c.session, true); }, {'aria-label': `Open ${c.account}’s session`});
      return el('section', {class: 'compare-col', 'data-provider': c.provider, 'data-state': c.error ? 'error' : c.text ? 'done' : 'working', 'aria-label': `${c.account} answer`},
        el('header', {}, el('span', {class: 'chip-dot', 'aria-hidden': 'true'}), el('strong', {text: c.account}), el('span', {class: 'compare-meta', text: `${PROVIDER[c.provider]}${c.ms ? ` · ${(c.ms / 1000).toFixed(1)}s` : ''}`}), el('span', {class: 'spacer'}), copy, open),
        el('div', {class: 'compare-body'}, body));
    }) : []));
    $('team-compare-results').classList.toggle('has-results', !!compare);
  }
  function compareEvent(s, e) {
    const c = compare?.entries.get(s.info.id);
    if (!c || c.text || c.error) return;
    if (e.kind === 'message' && e.role === 'user' && e.text === compare.prompt) { c.sent = true; c.started = Date.now(); compareColumns(); }
    else if (e.kind === 'turn_end' && c.sent) {
      if (e.ok) c.text = e.text || '(no text)'; else c.error = e.error || 'The answer did not finish.';
      c.ms = Date.now() - c.started;
      compareColumns();
      const left = [...compare.entries.values()].filter(x => !x.text && !x.error).length;
      announce(left ? `${s.info.account} answered. Waiting for ${left} more.` : 'All answers are in.');
    }
  }
  function openCompare() {
    if (!folder) { showError('Choose a workspace first.'); $('team-pick-workspace').focus(); return; }
    compareBack = document.activeElement;
    const ready = accounts.filter(a => statuses.get(a.name)?.signedIn);
    $('team-compare-accounts').replaceChildren(...(ready.length ? ready.map(a => {
      const id = `compare-acct-${a.name}`, live = liveSession(a.name);
      return el('label', {class: 'compare-acct', for: id}, el('input', {type: 'checkbox', id, value: a.name, checked: true}),
        el('span', {class: 'chip-dot', 'data-provider': a.provider, 'aria-hidden': 'true'}), el('span', {text: a.name}),
        el('small', {text: ` ${PROVIDER[a.provider]} · ${live ? 'open session' : 'new session'}`}));
    }) : [el('p', {class: 'side-empty', text: 'Sign in at least one account first.'})]));
    $('team-compare-error').hidden = true;
    compareColumns();
    $('team-compare').showModal();
    $('team-compare-prompt').focus();
  }
  const closeCompare = () => { $('team-compare').close(); (compareBack?.isConnected ? compareBack : $('team-compare-open')).focus(); };
  $('team-compare-open').addEventListener('click', openCompare);
  $('team-compare-close').addEventListener('click', closeCompare);
  $('team-compare').addEventListener('cancel', event => { event.preventDefault(); closeCompare(); });
  $('team-compare-prompt').addEventListener('keydown', event => { if (event.key === 'Enter' && (event.ctrlKey || event.metaKey)) { event.preventDefault(); $('team-compare-form').requestSubmit(); } });
  $('team-compare-form').addEventListener('submit', async event => {
    event.preventDefault();
    const prompt = $('team-compare-prompt').value.trim();
    const names = [...$('team-compare-accounts').querySelectorAll('input:checked')].map(i => i.value);
    const fail = message => { $('team-compare-error').textContent = message; $('team-compare-error').hidden = false; };
    if (!prompt) { fail('Write the prompt to send.'); $('team-compare-prompt').focus(); return; }
    if (names.length < 2) { fail('Pick at least two accounts to compare.'); return; }
    $('team-compare-error').hidden = true;
    $('team-compare-ask').disabled = true; $('team-compare-ask').textContent = 'Asking…';
    compare = {prompt, entries: new Map()};
    try {
      for (const name of names) {
        let live = liveSession(name);
        if (!live) { const info = await hub.start({name}); live = ensureSession(info); }
        const account = accounts.find(a => a.name === name);
        compare.entries.set(live.info.id, {session: live.info.id, account: name, provider: account?.provider || live.info.provider, text: '', error: '', sent: false});
      }
      compareColumns();
      await Promise.all([...compare.entries.values()].map(c => hub.send({session: c.session, text: prompt}).catch(error => { c.error = clean(error); })));
      compareColumns();
      announce(`Asked ${names.length} agents.`);
    } catch (error) { fail(clean(error)); }
    finally { $('team-compare-ask').disabled = false; $('team-compare-ask').textContent = 'Ask'; }
  });

  // ------------------------------------------------------ approval rules --
  function renderRules(s, rules) {
    s.rules = rules || [];
    s.rulesChip.hidden = !s.rules.length;
    s.rulesChip.textContent = `Auto-allow ${s.rules.length}`;
    s.rulesChip.setAttribute('aria-label', `${s.rules.length} approval rule${s.rules.length === 1 ? '' : 's'} in this session. Review or remove.`);
    if ($('team-info').open && $('team-info').dataset.for === `rules:${s.info.id}`) paintRules(s);
  }
  function paintRules(s) {
    $('team-info-list').replaceChildren(...s.rules.map(r => el('li', {},
      el('span', {class: 'info-name', text: `Always allow ${r.label}`}),
      button('Remove', 'subtle info-remove', async () => {
        try { await hub.removeRule({session: s.info.id, key: r.key}); announce(`Removed: ${r.label}. ${s.info.account} will ask again.`); } catch (error) { showError(error); }
        ($('team-info-list').querySelector('button') || $('team-info-close')).focus();
      }, {'aria-label': `Remove the rule allowing ${r.label}`}))));
    if (!s.rules.length) $('team-info-list').append(el('li', {}, el('span', {class: 'info-meta', text: 'No rules. Every action asks first again.'})));
  }
  function showRules(s) {
    $('team-info-title').textContent = `Allowed automatically · ${s.info.account}`;
    $('team-info-help').textContent = 'These actions run without asking for the rest of this session. Commands that chain, pipe or redirect always ask.';
    $('team-info').dataset.for = `rules:${s.info.id}`;
    paintRules(s);
    const back = document.activeElement;
    $('team-info-close').onclick = () => { $('team-info').close(); delete $('team-info').dataset.for; (back?.isConnected ? back : s.textarea).focus(); };
    $('team-info').showModal();
    ($('team-info-list').querySelector('button') || $('team-info-close')).focus();
  }

  // ------------------------------------------------------- restore points --
  async function rewindTo(s, id) {
    const preview = await attempt(() => hub.rewindPreview(id));
    if (!preview) return;
    if (!preview.files.length) { announce('The files already match how they were before that message.'); return; }
    const list = preview.files.slice(0, 12).map(f => `${f.status === 'added' ? 'remove' : f.status === 'deleted' ? 'bring back' : 'restore'} ${f.path}`).join('\n');
    const ok = await confirmDialog({title: 'Restore files to before this message?',
      body: `${preview.files.length} file${preview.files.length === 1 ? '' : 's'} will change, including edits made since by you or any session:\n${list}${preview.files.length > 12 ? `\n…and ${preview.files.length - 12} more` : ''}\n\nThe conversation is not changed. You can undo this afterwards.`, ok: 'Restore files'});
    if (!ok) return;
    const r = await attempt(() => hub.rewind(id));
    if (!r) return;
    const note = entry(s, 'note', '', el('p', {text: `Restored ${r.restored} file${r.restored === 1 ? '' : 's'} to before that message.`}));
    if (r.undoId) note.append(el('div', {class: 'entry-actions'}, button('Undo restore', 'entry-action', async event => {
      const control = event.currentTarget;
      const back = await attempt(() => hub.rewind(r.undoId));
      if (back) { control.disabled = true; control.textContent = 'Restore undone'; announce(`Put back ${back.restored} file${back.restored === 1 ? '' : 's'}.`); }
    })));
    announce(`Restored ${r.restored} file${r.restored === 1 ? '' : 's'}. Use Undo restore to put them back.`);
  }

  // ------------------------------------------------------- usage and cost --
  const fmtTokens = n => n >= 1e6 ? `${(n / 1e6).toFixed(n >= 1e7 ? 0 : 1)}M` : n >= 1e3 ? `${(n / 1e3).toFixed(n >= 1e4 ? 0 : 1)}k` : String(Math.round(n || 0));
  const fmtCost = (n, provider) => provider === 'codex' && !n ? '—' : `$${(n || 0).toFixed(n && n < 0.1 ? 3 : 2)}`;
  function renderStats(s, stats) {
    if (!s.statsChip || !stats) return;
    s.stats = stats;
    const tokens = stats.input + stats.output + stats.cacheRead + (stats.cacheWrite || 0);
    s.statsChip.hidden = !stats.turns || (!tokens && !stats.costUsd);
    s.statsChip.textContent = s.info.provider === 'claude' ? `${fmtCost(stats.costUsd)} · ${fmtTokens(tokens)} tokens` : `${fmtTokens(tokens)} tokens`;
    s.statsChip.setAttribute('aria-label', `${stats.turns} turn${stats.turns === 1 ? '' : 's'}, ${fmtTokens(tokens)} tokens${s.info.provider === 'claude' ? `, ${fmtCost(stats.costUsd)} equivalent` : ''}. Show usage and cost.`);
  }
  let usageBack = null;
  async function paintUsage() {
    const r = await hub.usage({days: Number($('team-usage-days').value)});
    const cell = (text, num) => el('td', {text, class: num ? 'num' : ''});
    $('team-usage-live').tBodies[0].replaceChildren(...(r.live.length ? r.live.map(x => el('tr', {}, el('th', {scope: 'row', text: `${x.account} · ${PROVIDER[x.provider]}`}), cell(String(x.turns), 1), cell(fmtTokens(x.input + (x.cacheWrite || 0)), 1), cell(fmtTokens(x.output), 1), cell(fmtTokens(x.cacheRead), 1), cell(fmtCost(x.costUsd, x.provider), 1)))
      : [el('tr', {}, el('td', {colSpan: 6, class: 'empty', text: 'No open sessions.'}))]));
    $('team-usage-days-table').tBodies[0].replaceChildren(...(r.rows.length ? r.rows.map(x => el('tr', {}, el('th', {scope: 'row', text: x.day}), cell(x.account), cell(String(x.turns), 1), cell(fmtTokens(x.input), 1), cell(fmtTokens(x.output), 1), cell(fmtCost(x.costUsd, x.provider), 1)))
      : [el('tr', {}, el('td', {colSpan: 6, class: 'empty', text: 'Nothing recorded in this period yet.'}))]));
    const sum = f => r.rows.reduce((n, x) => n + (x[f] || 0), 0);
    await paintPolicies();
    const policies = await hub.policies();
    $('team-auto-resume').checked = policies.autoResume !== false;
    $('team-restart-resume').value = policies.restartResume || 'auto';
    $('team-usage-days-table').tFoot.replaceChildren(...(r.rows.length ? [el('tr', {}, el('th', {scope: 'row', text: 'Total'}), cell(''), cell(String(sum('turns')), 1), cell(fmtTokens(sum('input')), 1), cell(fmtTokens(sum('output')), 1), cell(fmtCost(sum('costUsd')), 1))] : []));
  }
  async function paintPolicies() {
    const p = await hub.policies(), today = new Date().toISOString().slice(0, 10);
    const r = await hub.usage({days: 1});
    $('team-usage-policies').tBodies[0].replaceChildren(...accounts.map(a => {
      const pol = p.accounts[a.name] || {}, row = r.rows.find(x => x.day === today && x.account === a.name) || {};
      const save = patch => attempt(async () => { await hub.setPolicy({account: a.name, ...patch}); announce(`Saved limits for ${a.name}.`); });
      const usd = el('input', {type: 'number', min: '0', step: '0.5', inputmode: 'decimal', placeholder: 'none', 'aria-label': `Daily dollar cap for ${a.name}`}); usd.value = pol.dailyUsd ?? '';
      usd.addEventListener('change', () => save({dailyUsd: usd.value}));
      const tok = el('input', {type: 'number', min: '0', step: '100000', placeholder: 'none', 'aria-label': `Daily token cap for ${a.name}`}); tok.value = pol.dailyTokens ?? '';
      tok.addEventListener('change', () => save({dailyTokens: tok.value}));
      const fo = el('select', {'aria-label': `Failover account for ${a.name}`}, el('option', {value: '', text: 'Stop (no failover)'}), ...accounts.filter(x => x.name !== a.name).map(x => el('option', {value: x.name, text: `${x.name} · ${PROVIDER[x.provider]}`})));
      fo.value = pol.failover || '';
      fo.addEventListener('change', () => save({failover: fo.value}));
      return el('tr', {}, el('th', {scope: 'row', text: `${a.name} · ${PROVIDER[a.provider]}`}), el('td', {class: 'num', text: `${fmtCost(row.costUsd || 0, a.provider)} · ${fmtTokens((row.input || 0) + (row.output || 0))}`}), el('td', {}, usd), el('td', {}, tok), el('td', {}, fo));
    }));
  }
  async function openUsage() {
    usageBack = document.activeElement;
    try { await paintUsage(); } catch (error) { showError(error); return; }
    $('team-usage').showModal(); $('team-usage-close').focus();
  }
  const closeUsage = () => { $('team-usage').close(); (usageBack?.isConnected ? usageBack : $('team-panels')).focus(); };
  $('team-usage-close').addEventListener('click', closeUsage);
  $('team-usage').addEventListener('cancel', event => { event.preventDefault(); closeUsage(); });
  $('team-usage-days').addEventListener('change', () => paintUsage().catch(showError));

  // -------------------------------------------------------- saved prompts --
  const promptApi = window.overkill.prompts;
  let savedPrompts = [], editingPrompt = '', promptsBack = null;
  function expandPrompt(text, args) {
    args = String(args || '').trim();
    if (text.includes('$ARGUMENTS')) return text.split('$ARGUMENTS').join(args);
    return args ? `${text}\n\n${args}` : text;
  }
  async function loadPrompts() { savedPrompts = await promptApi.list().catch(() => []); renderPrompts(); }
  function promptError(message) { $('team-prompts-error').textContent = message ? clean(message) : ''; $('team-prompts-error').hidden = !message; }
  function editPrompt(p) {
    editingPrompt = p?.name || '';
    $('team-prompt-name').value = p?.name || ''; $('team-prompt-desc').value = p?.description || ''; $('team-prompt-text').value = p?.text || '';
    $('team-prompts-form-title').textContent = p ? `Edit /${p.name}` : 'New prompt';
    $('team-prompts-new').hidden = !p;
    promptError('');
    (p ? $('team-prompt-text') : $('team-prompt-name')).focus();
  }
  function renderPrompts() {
    $('team-prompts-empty').hidden = savedPrompts.length > 0;
    $('team-prompts-list').replaceChildren(...savedPrompts.map(p => el('li', {'data-name': p.name},
      el('div', {class: 'schedule-main'},
        el('p', {class: 'schedule-prompt'}, el('code', {text: `/${p.name}`}), document.createTextNode(p.description ? ` — ${p.description}` : '')),
        el('p', {class: 'schedule-meta', text: p.text.replace(/\s+/g, ' ').slice(0, 160)})),
      el('div', {class: 'schedule-actions'},
        button('Edit', 'subtle', () => editPrompt(p), {'aria-label': `Edit /${p.name}`}),
        button('Delete', 'subtle', async () => {
          if (!(await confirmDialog({title: `Delete /${p.name}?`, body: p.text.slice(0, 300), ok: 'Delete'}))) return;
          try { await promptApi.remove(p.name); if (editingPrompt === p.name) editPrompt(null); await loadPrompts(); announce(`Deleted /${p.name}.`); $('team-prompt-name').focus(); } catch (error) { promptError(error); }
        }, {'aria-label': `Delete /${p.name}`})))));
  }
  function openPrompts(prefill = '') {
    promptsBack = document.activeElement;
    loadPrompts();
    editPrompt(null);
    if (prefill) $('team-prompt-text').value = prefill;
    $('team-prompts').showModal();
    $('team-prompt-name').focus();
  }
  const closePrompts = () => { $('team-prompts').close(); (promptsBack?.isConnected ? promptsBack : $('team-prompts-open')).focus(); };
  $('team-prompts-open').addEventListener('click', () => openPrompts());
  $('team-prompts-close').addEventListener('click', closePrompts);
  $('team-prompts').addEventListener('cancel', event => { event.preventDefault(); closePrompts(); });
  $('team-prompts-new').addEventListener('click', () => editPrompt(null));
  $('team-prompts-from-box').addEventListener('click', () => {
    const s = sessions.get(selected);
    const text = s?.textarea.value.trim();
    if (!text) { promptError('The selected session’s message box is empty.'); return; }
    $('team-prompt-text').value = text; promptError(''); $('team-prompt-text').focus();
  });
  $('team-prompt-name').addEventListener('input', () => { const v = $('team-prompt-name').value; const fixed = v.toLowerCase().replace(/[^a-z0-9-]+/g, '-'); if (fixed !== v) $('team-prompt-name').value = fixed; });
  $('team-prompts-form').addEventListener('submit', async event => {
    event.preventDefault();
    try {
      const item = await promptApi.save({name: $('team-prompt-name').value, description: $('team-prompt-desc').value, text: $('team-prompt-text').value, previous: editingPrompt});
      await loadPrompts();
      announce(`Saved /${item.name}. Type it in any session.`);
      editPrompt(null);
    } catch (error) { promptError(error); }
  });
  loadPrompts();

  function insertRepoMap() {
    return attempt(async () => {
      const s = sessions.get(selected);
      if (!s) { showError('Select a session first.'); return; }
      announce('Building the repo map…');
      const map = String(await window.overkill.cli.repomap()).trim();
      if (!map) { showError('No supported source files found for a repo map.'); return; }
      s.textarea.value = `Repository map (most-referenced files first):

${map}

${s.textarea.value}`;
      s.textarea.dispatchEvent(new Event('input')); s.textarea.focus();
    });
  }
  // ------------------------------------------------------ command palette --
  // Ctrl+K (or Ctrl+Shift+P): every app action and session in one list.
  function paletteCommands() {
    const s = sessions.get(selected), live = s && s.info.status !== 'closed';
    const out = [];
    const add = (group, label, run, hint = '') => out.push({group, label, run, hint});
    for (const x of sessions.values()) if (x.info.status !== 'closed') add('Sessions', `Go to ${x.info.account}${x.title ? ` · ${x.title}` : ''}`, () => select(x.info.id, true), roleLabel(x.info));
    for (const a of accounts) if (statuses.get(a.name)?.signedIn) {
      add('Start', `New session as ${a.name}`, () => startSession(a.name), meta.labels[a.role] || a.role);
      if (a.role !== 'reviewer') add('Start', `New session as ${a.name} in a worktree`, () => startSession(a.name, null, {worktree: true}), 'parallel branch');
    }
    if (live) {
      add('This session', 'Fork this conversation', () => s.panel.querySelector('[aria-label="Fork this conversation"]')?.click());
      add('This session', 'Export transcript', () => exportTranscript(s));
      add('This session', 'Export as a web page (HTML)', () => exportHtml(s));
      add('This session', 'Compact conversation', () => attempt(async () => { await hub.compact(s.info.id); announce('Compacting the conversation.'); }));
      add('This session', 'Find in transcript', () => openFind(s), 'Ctrl+F');
      add('This session', 'Stop the answer', () => attempt(() => hub.interrupt(s.info.id)));
      if (s.info.role === 'main' || (!s.info.role && !s.info.team)) { add('This session', 'Check with Codex', () => runReview(s.info.id, 'check')); add('This session', 'Red-team with Codex', () => runReview(s.info.id, 'redteam')); }
      for (const m of s.options?.choices?.modes || []) if (m.value !== s.options?.settings?.mode) add('This session', `Permission mode: ${m.label}${m.value === 'bypassPermissions' ? ' (yolo)' : m.value === 'full' ? ' (no checks at all)' : ''}`, () => { s.pickMode.value = m.value; changeSetting(s, 'mode', s.pickMode); }, m.description);
      if (s.info.worktree) add('This session', 'Worktree actions', () => showWorktree(s), s.info.worktree.branch);
    }
    if (live) for (const x of sessions.values()) if (x.info.id !== s.info.id && x.info.status !== 'closed' && x.info.id !== splitWith) add('Side by side', `Show ${x.info.account} beside this session`, () => setSplit(x.info.id), roleLabel(x.info));
    if (splitWith) add('Side by side', 'Back to a single session', () => setSplit(null));
    add('Panels', pane.hidden ? 'Open browser' : 'Hide browser', () => setBrowserOpen(pane.hidden));
    add('Panels', termPane.hidden ? 'Open terminal' : 'Hide terminal', () => setTerminalOpen(termPane.hidden), 'Ctrl+`');
    add('Panels', 'Source control', () => $('team-git-open').click());
    add('Panels', 'Scheduled prompts', () => $('team-schedules-open').click());
    add('Panels', 'Gateways: Telegram, Discord, Slack, email…', () => $('team-gateways-open').click());
    add('Panels', 'Bots: named agents with a persona', () => $('team-bots-open').click());
    add('Panels', 'Automation: alarms, schedules, routines, daemon', () => $('team-auto-open').click());
    add('Panels', 'Runtimes: run sessions over SSH or in Docker', () => $('team-runtimes-open').click());
    add('App', 'Import from Hermes, OpenClaw, Claude Code, Codex, Cursor', () => openImport());
    if (live) add('This session', 'Save this work as a skill…', () => openSkill(s));
    add('Panels', 'Phone remote control and push notifications', () => $('team-phone-open').click());
    add('Panels', 'Voice: dictation, hands-free, read aloud', () => $('team-voice-open').click());
    add('Panels', 'Memory: soul, standing orders, learnings…', () => $('team-memory-open').click());
    add('Panels', 'Extensions, skill store, plugins, health check', () => $('team-ext-open').click());
    add('Panels', 'Workspace rules (CLAUDE.md / AGENTS.md)', () => openRules());
    add('Panels', 'Saved prompts', () => openPrompts());
    add('Panels', 'Usage and cost', () => openUsage());
    add('Panels', 'Ask several agents and compare', () => openCompare());
    add('Panels', 'Debate: two agents argue a question', () => openDebate());
    add('Panels', 'Best of N: one task on several accounts, keep the best', () => openBestOf());
    add('Panels', 'Fan out: run one prompt over a list of items', () => openFanOut());
    for (const [format, label] of [['openai', 'OpenAI chat format'], ['sharegpt', 'ShareGPT format']]) add('Data', `Export conversations for training (${label}, JSONL)`, () => attempt(async () => {
      const r = await hub.exportTrajectories({format});
      if (r.saved) announce(`Exported ${r.count} conversation${r.count === 1 ? '' : 's'} to ${r.path}${r.errors?.length ? ` (${r.errors.length} skipped)` : ''}. Secrets that look like keys were replaced with [REDACTED].`);
    }));
    add('Panels', 'PR agent: fix CI, answer reviews, review new PRs', () => openPrWatch());
    add('Panels', 'Dev server check: console errors and failed requests after changes', () => openDevCheck());
    add('Panels', 'Security scan: secrets, rules and dependency audits, plus a security red-team', () => openSecurity());
    add('Panels', 'Remote runs: keep an agent going on SSH or a cloud sandbox while this PC is off', () => openRemoteRuns());
    add('Panels', 'Desktop extensions: commands, slash commands and panels', () => openDeskExt());
    add('Panels', 'Workflows and webhook triggers', () => openFlows());
    add('Panels', 'Code search & docs: indexed search, definitions, references, callers, library docs', () => window.CodeIntelUI?.open());
    add('This session', 'Insert the selection from VS Code', () => insertIdeSelection());
    add('This session', 'Insert a ranked map of this repository', () => insertRepoMap());
    add('Panels', 'Telemetry export (OpenTelemetry)', () => openTelemetry());
    add('Panels', 'Claude Code plugins: marketplaces and plugins per account', () => openPlugins());
    add('Panels', 'Group chat: bots and accounts in one room', () => openRoom());
    add('App', 'Keyboard shortcuts', () => openKeys(), 'Ctrl+/');
    add('Panels', 'Alerts: behaviour monitor, probes, drift, finished tasks, safety verdicts, loop detector, deploy-hours wall', () => openAlerts(), unreadAlerts ? `${unreadAlerts} new` : '');
    add('Panels', 'Worktrees: sub-agent and session worktrees, prune', () => openWorktrees());
    add('Panels', 'Routines: run a command when an agent event fires', () => openAuto('routines'));
    add('Panels', 'Procedures (SOPs): create, approve, pause, resume', () => openAuto('sops'));
    add('Panels', 'Alarms and scheduled jobs (cron)', () => openAuto('alarms'));
    add('Panels', 'Webhook triggers', () => openFlows().then(() => { const d = $('team-triggers'); if (d && 'open' in d) d.open = true; }));
    add('Panels', 'Journal: replay, diary and behaviour scan', () => openMemoryTab('journal'));
    add('Panels', 'Auto-memory: facts the agent saved', () => openMemoryTab('automemory'));
    add('Panels', 'Health check (doctor)', () => openExtTab('health'));
    add('Panels', 'Feature flags and backend config', () => openExtTab('settings'));
    add('Panels', 'Database backup and restore, ACP server, share links', () => openExtTab('services'));
    add('Panels', 'Agent tools: what Claude Code and Codex get from Overkill', () => openExtTab('tools'));
    add('Panels', 'Export conversations for training…', () => openExport());
    if (ideConnected) add('App', 'Close Overkill’s review tabs in the editor', () => attempt(async () => { await window.overkill.ide.closeDiffs(); announce('Closed the review tabs in your editor.'); }));
    if (live) for (const c of extSlash) add('Extension commands', `Edit /${c.name} before sending`, () => attempt(async () => {
      const r = await window.overkill.extensions.expandSlash({name: c.name, session: s.info.id, input: ''});
      s.textarea.value = r.text; s.textarea.dispatchEvent(new Event('input')); s.textarea.focus();
    }), c.extension);
    if (live) add('This session', 'Loop until done…', () => openLoop(s), '/loop');
    if (live) add('This session', 'Work toward a goal (a judge checks each answer)…', () => openLoop(s, 'judge'), '/goal');
    if (live) add('This session', 'Limits for this session (budget, tool calls)…', () => openLimits(s), '/limits');
    if (live && s.lastAnswerText) add('This session', 'Send the last answer to another session', () => openHandoff(s, s.lastAnswerText));
    if (live && s.textarea.value.trim()) add('Panels', 'Save the message box as a prompt', () => openPrompts(s.textarea.value.trim()));
    for (const p of savedPrompts) if (live) add('Saved prompts', `/${p.name}`, () => { s.textarea.value = `/${p.name} `; s.textarea.focus(); s.textarea.dispatchEvent(new Event('input')); }, p.description || '');
    add('Overkill', 'Back to the Overkill chat', () => closeView());
    add('Overkill', 'Exclusives: 32 things nobody else has', () => window.overkillHarnessView?.show('exclusives'));
    add('Overkill', 'Fun: DOOM, fun facts, movie quotes', () => window.overkillHarnessView?.show('fun'));
    add('Overkill', 'Play DOOM', () => window.overkill.chat.openDoom().catch(error => showError(error)), '/doom');
    add('Panels', 'Search history', () => $('team-history-search').focus());
    add('App', 'Choose workspace folder', () => $('team-pick-workspace').click());
    add('App', 'Add an account', () => openAdd());
    add('App', `${$('team-auto-review').checked ? 'Turn off' : 'Turn on'} auto-review with Codex`, () => $('team-auto-review').click());
    add('Team', 'Orchestrate a team (one account leads, the others work for it)', () => openOrchestrate(), 'autopilot');
    add('App', 'New Claude Code sessions: full access (yolo)', () => { const sel = $('team-mode-claude'); sel.value = 'bypassPermissions'; sel.dispatchEvent(new Event('change')); }, 'default mode');
    add('App', 'New Codex sessions: full access (no checks at all)', () => { const sel = $('team-mode-codex'); sel.value = 'full'; sel.dispatchEvent(new Event('change')); }, 'default mode');
    add('App', 'New sessions: ask before tools', () => attempt(async () => { await hub.setDefaultModes({claude: '', codex: ''}); announce('New sessions ask before tools.'); }), 'default mode');
    if (live) for (const c of s.options?.choices?.commands || []) add('Slash commands', `/${c.name}`, () => { s.textarea.value = `/${c.name} `; s.textarea.focus(); s.textarea.dispatchEvent(new Event('input')); }, c.description || '');
    return out;
  }
  const fuzzy = (text, q) => {
    text = text.toLowerCase(); let at = 0, score = 0;
    for (const ch of q.toLowerCase()) { const i = text.indexOf(ch, at); if (i < 0) return -1; score += i === at ? 2 : i === 0 || /[\s/·-]/.test(text[i - 1]) ? 1.5 : 0.2; at = i + 1; }
    return score + (text.includes(q.toLowerCase()) ? 5 : 0);
  };
  let paletteItems = [], paletteIndex = 0, paletteBack = null;
  function renderPalette() {
    const q = $('team-palette-input').value.trim();
    const all = paletteCommands();
    paletteItems = q ? all.map(c => ({c, score: fuzzy(`${c.label} ${c.group}`, q)})).filter(x => x.score >= 0).sort((a, b) => b.score - a.score).map(x => x.c).slice(0, 40) : all.slice(0, 200);
    paletteIndex = Math.min(paletteIndex, Math.max(0, paletteItems.length - 1));
    let lastGroup = '';
    $('team-palette-list').replaceChildren(...paletteItems.map((c, i) => {
      const li = el('li', {role: 'option', id: `palette-${i}`, 'aria-selected': String(i === paletteIndex), 'data-group': c.group !== lastGroup && !q ? c.group : ''},
        el('span', {class: 'palette-label', text: c.label}), c.hint ? el('span', {class: 'palette-hint-text', text: c.hint}) : null);
      lastGroup = c.group;
      li.addEventListener('mousedown', event => { event.preventDefault(); runPalette(i); });
      return li;
    }));
    if (!paletteItems.length) $('team-palette-list').append(el('li', {class: 'palette-empty', text: 'No matching commands'}));
    $('team-palette-input').setAttribute('aria-activedescendant', paletteItems.length ? `palette-${paletteIndex}` : '');
    $(`palette-${paletteIndex}`)?.scrollIntoView({block: 'nearest'});
  }
  function openPalette() {
    if ($('team-view').hidden) openView();
    if (document.querySelector('dialog[open]')) return;
    paletteBack = document.activeElement; paletteIndex = 0;
    $('team-palette-input').value = '';
    renderPalette();
    $('team-palette').showModal();
    $('team-palette-input').focus();
  }
  function closePalette(restore = true) { $('team-palette').close(); if (restore && paletteBack?.isConnected) paletteBack.focus(); }
  function runPalette(i) {
    const c = paletteItems[i];
    if (!c) return;
    closePalette(false);
    Promise.resolve().then(() => c.run()).catch(showError);
  }
  $('team-palette-input').addEventListener('input', () => { paletteIndex = 0; renderPalette(); });
  $('team-palette-input').addEventListener('keydown', event => {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') { event.preventDefault(); if (!paletteItems.length) return; paletteIndex = (paletteIndex + (event.key === 'ArrowDown' ? 1 : -1) + paletteItems.length) % paletteItems.length; renderPalette(); }
    else if (event.key === 'Enter') { event.preventDefault(); runPalette(paletteIndex); }
  });
  $('team-palette').addEventListener('cancel', event => { event.preventDefault(); closePalette(); });
  $('team-palette').addEventListener('click', event => { if (event.target === $('team-palette')) closePalette(); });

  // ------------------------------------------------------ find in transcript --
  // A find bar over the selected session's transcript. Matches are painted
  // with the CSS Custom Highlight API, so the transcript DOM is never changed.
  const findState = {s: null, ranges: [], index: 0};
  const highlightsOk = typeof CSS !== 'undefined' && CSS.highlights && typeof Highlight === 'function';
  function clearFind() { if (highlightsOk) { CSS.highlights.delete('ok-find'); CSS.highlights.delete('ok-find-current'); } findState.ranges = []; }
  function runFind() {
    const s = findState.s; if (!s) return;
    clearFind();
    const q = s.findInput.value;
    if (q.length) {
      const walker = document.createTreeWalker(s.log, NodeFilter.SHOW_TEXT);
      const needle = q.toLowerCase();
      for (let node = walker.nextNode(); node && findState.ranges.length < 2000; node = walker.nextNode()) {
        const hay = node.nodeValue.toLowerCase();
        for (let i = hay.indexOf(needle); i >= 0 && findState.ranges.length < 2000; i = hay.indexOf(needle, i + needle.length)) {
          const r = document.createRange(); r.setStart(node, i); r.setEnd(node, i + q.length); findState.ranges.push(r);
        }
      }
    }
    findState.index = Math.min(findState.index, Math.max(0, findState.ranges.length - 1));
    paintFind();
  }
  function paintFind() {
    const s = findState.s, n = findState.ranges.length;
    s.findCount.textContent = s.findInput.value ? (n ? `${findState.index + 1} of ${n}${n >= 2000 ? '+' : ''}` : 'No matches') : '';
    s.findPrev.disabled = s.findNext.disabled = n < 2;
    if (!n) return;
    const current = findState.ranges[findState.index];
    if (highlightsOk) { CSS.highlights.set('ok-find', new Highlight(...findState.ranges)); CSS.highlights.set('ok-find-current', new Highlight(current)); }
    const rect = current.getBoundingClientRect(), box = s.log.getBoundingClientRect();
    if (rect.top < box.top + 20 || rect.bottom > box.bottom - 20) s.log.scrollTop += rect.top - box.top - box.height / 3;
  }
  function stepFind(d) { const n = findState.ranges.length; if (!n) return; findState.index = (findState.index + d + n) % n; paintFind(); $('team-announce').textContent = findState.s.findCount.textContent; }
  function openFind(s) {
    if (!s.findBar) {
      s.findInput = el('input', {type: 'search', class: 'find-input', placeholder: 'Find in transcript', 'aria-label': 'Find in transcript', autocomplete: 'off', spellcheck: false});
      s.findCount = el('span', {class: 'find-count', role: 'status', 'aria-live': 'polite'});
      s.findPrev = button('↑', 'icon-btn', () => stepFind(-1), {'aria-label': 'Previous match', title: 'Previous match (Shift+Enter)'});
      s.findNext = button('↓', 'icon-btn', () => stepFind(1), {'aria-label': 'Next match', title: 'Next match (Enter)'});
      const close = button('×', 'icon-btn', () => closeFind(s), {'aria-label': 'Close find', title: 'Close (Esc)'});
      s.findBar = el('div', {class: 'find-bar', role: 'search', hidden: true}, s.findInput, s.findCount, s.findPrev, s.findNext, close);
      s.findInput.addEventListener('input', () => { findState.index = 0; runFind(); });
      s.findInput.addEventListener('keydown', event => {
        if (event.key === 'Enter') { event.preventDefault(); stepFind(event.shiftKey ? -1 : 1); }
        else if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); closeFind(s); }
      });
      s.log.before(s.findBar);
    }
    findState.s = s;
    s.findBar.hidden = false;
    const picked = window.getSelection()?.toString().trim();
    if (picked && picked.length < 100 && !picked.includes('\n')) s.findInput.value = picked;
    s.findInput.focus(); s.findInput.select();
    runFind();
  }
  function closeFind(s) { s.findBar.hidden = true; clearFind(); findState.s = null; s.textarea.focus(); }
  document.addEventListener('keydown', event => {
    const mod = event.ctrlKey || event.metaKey;
    if (mod && !event.altKey && ((event.key.toLowerCase() === 'k' && !event.shiftKey) || (event.key.toLowerCase() === 'p' && event.shiftKey))) {
      if ($('team-view').hidden && !event.shiftKey && document.activeElement?.closest?.('input, textarea')) return;
      event.preventDefault(); openPalette();
    } else if (mod && !event.shiftKey && !event.altKey && event.key.toLowerCase() === 'f' && !$('team-view').hidden && !document.querySelector('dialog[open]')) {
      const s = sessions.get(selected);
      if (s) { event.preventDefault(); openFind(s); }
    }
  });

  // ------------------------------------------------------- source control --
  const gitApi = window.overkill.git;
  let gitState = null, gitTarget = null, gitDiffShown = null;
  const gitInput = (extra = {}) => ({...(gitTarget ? {session: gitTarget} : {}), ...extra});
  function gitError(error) { $('team-git-error').textContent = error ? clean(error) : ''; $('team-git-error').hidden = !error; }
  async function gitBusy(button, label, fn) {
    const old = button.textContent; button.disabled = true; button.textContent = label; gitError('');
    try { return await fn(); } catch (error) { gitError(error); return undefined; } finally { button.disabled = false; button.textContent = old; }
  }
  async function refreshGit() {
    const st = await gitApi.status(gitInput()).catch(error => { gitError(error); return null; });
    if (!st) return;
    gitState = st;
    $('team-git-count').hidden = !st.repo || !st.files?.length; $('team-git-count').textContent = String(st.files?.length || 0);
    if (!$('team-git').open) return;
    if (!st.repo) {
      $('team-git-branch').textContent = ''; $('team-git-where').textContent = 'This workspace is not a Git repository. Run git init in the terminal to start tracking changes.';
      $('team-git-files').replaceChildren(); $('team-git-recent').replaceChildren(); $('team-git-clean').hidden = true; $('team-git-commit').hidden = true;
      for (const id of ['team-git-pull', 'team-git-push', 'team-git-pr-open']) $(id).disabled = true;
      return;
    }
    $('team-git-commit').hidden = false;
    const sync = st.upstream ? `${st.upstream}${st.ahead ? ` · ${st.ahead} to push` : ''}${st.behind ? ` · ${st.behind} to pull` : ''}${!st.ahead && !st.behind ? ' · up to date' : ''}` : 'not pushed yet';
    $('team-git-branch').textContent = `${st.detached ? 'detached HEAD' : st.branch} · ${sync}`;
    $('team-git-where').textContent = `${st.root}${gitTarget ? ' (this session’s worktree)' : ''}${st.remote ? ` · origin ${st.remote}` : ' · no remote'}`;
    $('team-git-pull').disabled = !st.upstream;
    $('team-git-push').disabled = st.detached || !st.remote || (!!st.upstream && !st.ahead);
    $('team-git-pr-open').disabled = !st.upstream || st.ahead > 0;
    $('team-git-pr-open').title = $('team-git-pr-open').disabled ? 'Push the branch first' : 'Open a pull request with the GitHub CLI';
    $('team-git-clean').hidden = st.files.length > 0;
    $('team-git-commit-btn').disabled = !st.files.length;
    $('team-git-draft').disabled = !st.files.length;
    $('team-git-files').replaceChildren(...st.files.map(f => {
      const [letter, label] = CHANGE[f.status] || ['!', 'Conflict'];
      const open = button('', 'change-file', () => showGitDiff(f.path), {title: `Show the diff of ${f.path}`, 'aria-expanded': String(gitDiffShown === f.path)});
      open.append(el('span', {class: 'change-badge', 'data-status': f.status, 'aria-hidden': 'true', text: letter}), el('span', {class: 'sr-only', text: `${label}: `}), el('span', {class: 'change-path', text: f.path}));
      const discard = button('Discard', 'subtle', async () => {
        $('team-git').close();
        const ok = await confirmDialog({title: `Discard changes to ${f.path}?`, body: f.untracked || f.status === 'added' ? 'This new file will be deleted. This cannot be undone.' : 'The file goes back to the last commit. This cannot be undone.', ok: 'Discard'});
        $('team-git').showModal();
        if (!ok) return;
        try { await gitApi.discard(gitInput({path: f.path})); $('team-git-status').textContent = `Discarded ${f.path}.`; if (gitDiffShown === f.path) { gitDiffShown = null; $('team-git-diff').hidden = true; } await refreshGit(); } catch (error) { gitError(error); }
      }, {'aria-label': `Discard changes to ${f.path}`});
      return el('li', {}, open, discard);
    }));
    $('team-git-recent').replaceChildren(...(st.recent || []).map(c => el('li', {}, el('code', {text: c.hash}), el('span', {text: c.subject}), el('span', {class: 'git-when', text: c.when}))));
  }
  async function showGitDiff(file) {
    const box = $('team-git-diff');
    if (gitDiffShown === file) { gitDiffShown = null; box.hidden = true; await refreshGit(); return; }
    gitDiffShown = file; box.hidden = false; box.replaceChildren(el('p', {class: 'diff-loading', text: 'Loading diff…'}));
    try {
      const patch = await gitApi.diff(gitInput({path: file}));
      if (gitDiffShown !== file) return;
      box.replaceChildren(renderDiff(patch.text, gitTarget || selected ? comment => { const s = sessions.get(gitTarget || selected); if (s) addReviewComment(s, comment); } : null));
    } catch (error) { gitError(error); box.hidden = true; gitDiffShown = null; }
    for (const b of $('team-git-files').querySelectorAll('.change-file')) b.setAttribute('aria-expanded', String(b.title === `Show the diff of ${gitDiffShown}`));
  }
  $('team-git-open').addEventListener('click', async () => {
    if (!folder) { showError('Choose a workspace first.'); $('team-pick-workspace').focus(); return; }
    const s = sessions.get(selected);
    gitTarget = s?.info.worktree && s.info.status !== 'closed' ? s.info.id : null;
    gitDiffShown = null; $('team-git-diff').hidden = true; $('team-git-pr').hidden = true; gitError('');
    $('team-git').showModal();
    await refreshGit();
    (gitState?.files?.length ? $('team-git-message') : $('team-git-close')).focus();
  });
  const closeGit = () => { $('team-git').close(); $('team-git-open').focus(); };
  $('team-git-close').addEventListener('click', closeGit);
  $('team-git').addEventListener('cancel', event => { event.preventDefault(); closeGit(); });
  $('team-git-refresh').addEventListener('click', () => refreshGit());
  $('team-git-draft').addEventListener('click', event => gitBusy(event.currentTarget, 'Writing…', async () => {
    const r = await gitApi.draftMessage(gitInput());
    $('team-git-message').value = r.text; $('team-git-message').focus();
    $('team-git-status').textContent = `Commit message drafted by ${r.account}. Edit it, then commit.`;
  }));
  $('team-git-commit').addEventListener('submit', event => {
    event.preventDefault();
    gitBusy($('team-git-commit-btn'), 'Committing…', async () => {
      const r = await gitApi.commit(gitInput({message: $('team-git-message').value}));
      $('team-git-message').value = ''; $('team-git-status').textContent = `Committed ${r.hash}.`; gitDiffShown = null; $('team-git-diff').hidden = true;
      await refreshGit();
    });
  });
  $('team-git-pull').addEventListener('click', event => gitBusy(event.currentTarget, 'Pulling…', async () => { const r = await gitApi.pull(gitInput()); $('team-git-status').textContent = `Pulled. ${r.output}`; await refreshGit(); }));
  $('team-git-push').addEventListener('click', event => gitBusy(event.currentTarget, 'Pushing…', async () => {
    const r = await gitApi.push(gitInput());
    $('team-git-status').textContent = `Pushed ${r.branch}.`; await refreshGit();
  }));
  $('team-git-pr-open').addEventListener('click', () => {
    const form = $('team-git-pr');
    form.hidden = !form.hidden;
    if (form.hidden) return;
    const recent = gitState?.recent || [];
    if (!$('team-git-pr-title').value) $('team-git-pr-title').value = recent[0]?.subject || gitState?.branch || '';
    if (!$('team-git-pr-body').value) $('team-git-pr-body').value = recent.slice(0, 5).map(c => `- ${c.subject}`).join('\n');
    $('team-git-pr-title').focus();
  });
  $('team-git-pr-cancel').addEventListener('click', () => { $('team-git-pr').hidden = true; $('team-git-pr-open').focus(); });
  $('team-git-pr').addEventListener('submit', event => {
    event.preventDefault();
    gitBusy(event.submitter || $('team-git-pr').querySelector('[type=submit]'), 'Creating…', async () => {
      const r = await gitApi.pr(gitInput({title: $('team-git-pr-title').value, body: $('team-git-pr-body').value, draft: $('team-git-pr-draft').checked}));
      $('team-git-pr').hidden = true; $('team-git-pr-title').value = ''; $('team-git-pr-body').value = '';
      $('team-git-status').textContent = 'Pull request created.';
      if (r.url) { closeGit(); openInBrowser(r.url); }
    });
  });

  // ------------------------------------------------------------ schedules --
  const schedules = window.overkill.schedules;
  let scheduleItems = [];
  function whenText(ms) { return ms ? new Date(ms).toLocaleString(undefined, {weekday: 'short', hour: '2-digit', minute: '2-digit', month: 'short', day: 'numeric'}) : ''; }
  function renderSchedules(items) {
    scheduleItems = items || [];
    const active = scheduleItems.filter(i => i.enabled).length;
    $('team-schedules-count').hidden = !active; $('team-schedules-count').textContent = String(active);
    $('team-schedules-open').setAttribute('aria-label', active ? `Schedules, ${active} active` : 'Schedules');
    const list = $('team-schedules-list');
    const focusId = list.contains(document.activeElement) ? document.activeElement.closest('[data-id]')?.dataset.id : null;
    const focusLabel = focusId ? document.activeElement.textContent : '';
    list.replaceChildren(...scheduleItems.map(item => {
      const status = item.running ? 'Running now' : !item.enabled ? (item.repeat === 'once' && item.lastRun ? 'Done' : 'Paused') : `Next: ${whenText(item.next)}`;
      const result = item.lastResult ? `Last run ${whenText(item.lastRun)} · ${item.lastResult.replace(/^ok: /, '').replace(/^error: /, 'failed: ')}` : 'Not run yet';
      const toggle = button(item.enabled ? 'Pause' : 'Resume', 'subtle', () => attempt(async () => renderSchedules((await schedules.enable({id: item.id, enabled: !item.enabled})) && await schedules.list())), {'aria-label': `${item.enabled ? 'Pause' : 'Resume'} schedule: ${item.prompt.slice(0, 60)}`});
      const run = button('Run now', 'subtle', () => attempt(async () => { await schedules.run(item.id); announce(`Sent the scheduled prompt to ${item.account}.`); }), {'aria-label': `Run now: ${item.prompt.slice(0, 60)}`});
      const del = button('Delete', 'subtle', () => attempt(async () => {
        if (!(await confirmDialog({title: 'Delete this schedule?', body: item.prompt.slice(0, 300), ok: 'Delete'}))) return;
        await schedules.remove(item.id); announce('Schedule deleted.'); $('team-schedule-prompt').focus();
      }), {'aria-label': `Delete schedule: ${item.prompt.slice(0, 60)}`});
      return el('li', {'data-id': item.id, 'data-enabled': String(item.enabled), 'data-error': String(/^error/.test(item.lastResult))},
        el('div', {class: 'schedule-main'},
          el('p', {class: 'schedule-prompt', text: item.prompt}),
          el('p', {class: 'schedule-meta', text: `${item.account} · ${item.when} · ${status}`}),
          el('p', {class: 'schedule-result', text: result})),
        el('div', {class: 'schedule-actions'}, run, toggle, del));
    }));
    $('team-schedules-empty').hidden = scheduleItems.length > 0;
    if (focusId) ([...list.querySelectorAll(`[data-id="${focusId}"] button`)].find(b => b.textContent === focusLabel) || list.querySelector(`[data-id="${focusId}"] button`))?.focus();
  }
  function syncRepeat() {
    const r = $('team-schedule-repeat').value;
    $('team-schedule-time').hidden = r !== 'daily';
    $('team-schedule-minutes').hidden = $('team-schedule-minutes-unit').hidden = r !== 'interval';
    $('team-schedule-at').hidden = r !== 'once';
  }
  $('team-schedule-repeat').addEventListener('change', syncRepeat);
  $('team-schedules-open').addEventListener('click', async () => {
    if (!folder) { showError('Choose a workspace first.'); $('team-pick-workspace').focus(); return; }
    const pick = $('team-schedule-account');
    const builders = accounts.filter(a => statuses.get(a.name)?.signedIn !== false);
    pick.replaceChildren(...builders.map(a => el('option', {value: a.name, text: `${a.name} · ${meta.labels[a.role] || a.role}`})));
    const at = new Date(Date.now() + 60 * 60000); at.setSeconds(0, 0);
    $('team-schedule-at').value = new Date(at.getTime() - at.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
    $('team-schedules-error').hidden = true;
    syncRepeat();
    renderSchedules(await schedules.list().catch(() => []));
    $('team-schedules').dataset.back = '';
    $('team-schedules').showModal();
    (builders.length ? $('team-schedule-prompt') : $('team-schedules-close')).focus();
    if (!builders.length) { $('team-schedules-error').textContent = 'Add a signed-in account first.'; $('team-schedules-error').hidden = false; }
  });
  $('team-schedules-close').addEventListener('click', () => { $('team-schedules').close(); $('team-schedules-open').focus(); });
  $('team-schedules').addEventListener('cancel', event => { event.preventDefault(); $('team-schedules').close(); $('team-schedules-open').focus(); });
  $('team-schedules-form').addEventListener('submit', async event => {
    event.preventDefault();
    const repeat = $('team-schedule-repeat').value;
    try {
      await schedules.add({account: $('team-schedule-account').value, prompt: $('team-schedule-prompt').value, repeat,
        time: $('team-schedule-time').value, minutes: Number($('team-schedule-minutes').value), at: new Date($('team-schedule-at').value).getTime()});
      $('team-schedule-prompt').value = ''; $('team-schedules-error').hidden = true;
      announce('Schedule added.');
      $('team-schedule-prompt').focus();
    } catch (error) { $('team-schedules-error').textContent = clean(error); $('team-schedules-error').hidden = false; }
  });
  schedules.list().then(renderSchedules).catch(() => {});

  // --------------------------------------------------------------- debate --
  let debate = null, debateBack = null;
  function paintDebate(d) {
    debate = d;
    const names = id => sessions.get(id)?.info.account || 'agent';
    $('team-debate-log').replaceChildren(...(d?.transcript || []).map(t => el('li', {'data-who': t.session === d.a ? 'a' : 'b'},
      el('p', {class: 'debate-who', text: `${t.account}${t.kind === 'summary' ? ' · summary' : ` · round ${t.round}`}`}), md.render(t.text, {onCopy: copyText}))));
    const live = !!d?.active;
    $('team-debate-stop').hidden = !live; $('team-debate-start').disabled = live;
    $('team-debate-status').textContent = !d ? '' : live ? `Round ${d.round} of ${d.rounds} · waiting for ${names(d.transcript.length % 2 ? d.b : d.a)}…` : `Debate ${d.reason}.`;
  }
  // ----------------------------------------------------------- group chat --
  let room = null, roomBack = null;
  const roomError = m => { $('team-room-error').textContent = m ? clean(m) : ''; $('team-room-error').hidden = !m; };
  function paintRoom(r) {
    room = r;
    const live = !!r?.active;
    $('team-room-setup').hidden = live; $('team-room-say').hidden = !live; $('team-room-stop').hidden = !live;
    $('team-room-log').replaceChildren(...(r?.transcript || []).map(t => el('li', {'data-who': t.from === 'you' ? 'a' : t.from === 'system' ? 'system' : 'b'},
      el('p', {class: 'debate-who', text: t.from === 'you' ? 'You' : t.from === 'system' ? 'Note' : `@${t.from}`}), md.render(t.text, {onCopy: copyText}))));
    const busy = (r?.members || []).filter(m => m.busy).map(m => `@${m.name}`);
    $('team-room-status').textContent = !r ? '' : !live ? 'Group chat ended.' : busy.length ? `${busy.join(', ')} ${busy.length === 1 ? 'is' : 'are'} replying…` : `${r.name}: ${r.members.map(m => `@${m.name}`).join(', ')}`;
    const log = $('team-room-log'); log.scrollTop = log.scrollHeight;
  }
  function openRoom() {
    const live = [...sessions.values()].filter(s => s.info.status !== 'closed');
    if (live.length < 2) { showError('Open two or more sessions (bots or accounts) first.'); return; }
    roomBack = document.activeElement; roomError('');
    if (!room?.active) $('team-room-members').replaceChildren(...live.map(s => { const id = `room-m-${s.info.id}`; const box = el('input', {type: 'checkbox', id, value: s.info.id}); box.checked = true; return el('label', {class: 'gw-bool', for: id}, box, el('span', {text: `${s.info.bot || s.info.account} · ${PROVIDER[s.info.provider]}`})); }));
    paintRoom(room);
    if ($('team-bots').open) $('team-bots').close();
    $('team-room').showModal(); (room?.active ? $('team-room-text') : $('team-room-name')).focus();
  }
  const closeRoom = () => { $('team-room').close(); (roomBack?.isConnected ? roomBack : $('team-panels')).focus(); };
  $('team-room-close').addEventListener('click', closeRoom);
  $('team-room').addEventListener('cancel', event => { event.preventDefault(); closeRoom(); });
  $('team-bots-room').addEventListener('click', () => openRoom());
  $('team-room-stop').addEventListener('click', () => attempt(async () => paintRoom(await hub.stopRoom(room.id))));
  $('team-room-setup').addEventListener('submit', async event => {
    event.preventDefault();
    const members = [...$('team-room-members').querySelectorAll('input:checked')].map(b => b.value);
    try { paintRoom(await hub.startRoom({members, name: $('team-room-name').value})); roomError(''); $('team-room-text').focus(); } catch (error) { roomError(error); }
  });
  $('team-room-say').addEventListener('submit', async event => {
    event.preventDefault();
    const text = $('team-room-text').value.trim(); if (!text) return;
    try { paintRoom(await hub.roomSay({room: room.id, text})); $('team-room-text').value = ''; roomError(''); } catch (error) { roomError(error); }
  });
  hub.onEvent(event => { if (event.type === 'room' && (!room || room.id === event.room.id)) paintRoom(event.room); });
  function openDebate() {
    const live = [...sessions.values()].filter(s => s.info.status !== 'closed');
    if (live.length < 2) { showError('Open two sessions first (any accounts), then start a debate.'); return; }
    debateBack = document.activeElement;
    const opts = () => live.map(s => el('option', {value: s.info.id, text: `${s.info.account} · ${PROVIDER[s.info.provider]}`}));
    $('team-debate-a').replaceChildren(...opts()); $('team-debate-b').replaceChildren(...opts());
    if (selected && sessions.has(selected)) $('team-debate-a').value = selected;
    $('team-debate-b').value = live.find(s => s.info.id !== $('team-debate-a').value)?.info.id || '';
    $('team-debate-error').hidden = true;
    paintDebate(debate);
    $('team-debate').showModal(); $('team-debate-topic').focus();
  }
  const closeDebate = () => { $('team-debate').close(); (debateBack?.isConnected ? debateBack : $('team-panels')).focus(); };
  $('team-debate-close').addEventListener('click', closeDebate);
  $('team-debate').addEventListener('cancel', event => { event.preventDefault(); closeDebate(); });
  $('team-debate-stop').addEventListener('click', () => attempt(async () => paintDebate(await hub.stopDebate(debate.id))));
  $('team-debate-form').addEventListener('submit', async event => {
    event.preventDefault();
    try { paintDebate(await hub.startDebate({a: $('team-debate-a').value, b: $('team-debate-b').value, topic: $('team-debate-topic').value, rounds: Number($('team-debate-rounds').value)})); $('team-debate-error').hidden = true; announce('Debate started.'); }
    catch (error) { $('team-debate-error').textContent = clean(error); $('team-debate-error').hidden = false; }
  });
  hub.onEvent(event => {
    if (event.type === 'debate' && (!debate || debate.id === event.debate.id)) { paintDebate(event.debate); if (!event.debate.active) announce(`Debate ${event.debate.reason}.`); }
    else if (event.type === 'failover') { announce(`${event.account} is taking over the conversation.`); }
  });

  // --------------------------------------------------------------- memory --
  const otools = window.overkill.overkillTools;
  const memError = message => { $('team-memory-error').textContent = message || ''; $('team-memory-error').hidden = !message; };
  const firstList = value => {
    if (Array.isArray(value)) return value;
    if (value && typeof value === 'object') for (const v of Object.values(value)) if (Array.isArray(v)) return v;
    return null;
  };
  const TITLE_KEYS = ['text', 'lesson', 'hypothesis', 'title', 'name', 'intent', 'summary', 'content', 'path', 'id'];
  function itemView(item, actions = []) {
    if (!item || typeof item !== 'object') return el('li', {}, el('span', {class: 'mem-title', text: String(item)}), ...actions);
    const key = TITLE_KEYS.find(k => typeof item[k] === 'string' && item[k]);
    const meta = Object.entries(item).filter(([k, v]) => k !== key && v !== null && v !== '' && typeof v !== 'object').slice(0, 6).map(([k, v]) => `${k.replace(/_/g, ' ')}: ${String(v).slice(0, 80)}`).join(' · ');
    return el('li', {}, el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: key ? item[key] : JSON.stringify(item).slice(0, 300)}), meta ? el('p', {class: 'mem-meta', text: meta}) : null), el('div', {class: 'mem-actions'}, ...actions));
  }
  function listView(result, empty, actionsFor = () => []) {
    const list = firstList(result);
    if (!list) return el('pre', {class: 'mem-raw', text: typeof result === 'string' ? result : JSON.stringify(result, null, 2)});
    if (!list.length) return el('p', {class: 'side-empty', text: empty});
    return el('ul', {class: 'mem-list'}, ...list.slice(0, 200).map(item => itemView(item, actionsFor(item))));
  }
  const memCall = (name, args) => otools.call({name, args});
  function searchBar(placeholder, run) {
    const input = el('input', {type: 'search', placeholder, 'aria-label': placeholder, class: 'mem-search'});
    const form = el('form', {class: 'mem-bar'}, input, el('button', {type: 'submit', text: 'Search'}));
    form.addEventListener('submit', event => { event.preventDefault(); run(input.value.trim()); });
    return {form, input};
  }
  const MEMORY_TABS = [
    {id: 'soul', label: 'Soul', async render(box) {
      const teamApi = window.overkillTeam;
      const area = el('textarea', {class: 'mem-soul', rows: '16', 'aria-label': 'soul.md', maxlength: '65536'});
      const where = el('p', {class: 'dialog-help'});
      const picker = await homePicker('soul', async home => { const soul = await teamApi.soulRead({home}); area.value = soul.text; where.textContent = `Who the agent is: identity, tone and values. Saved at ${soul.path}.`; });
      const save = button('Save soul.md', 'accent', () => attempt(async () => { await teamApi.soulWrite({home: picker.value(), text: area.value}); announce('soul.md saved.'); }));
      box.replaceChildren(picker.row, where, area, el('div', {class: 'dialog-actions'}, el('span', {class: 'spacer'}), save));
      await picker.load();
    }},
    {id: 'orders', label: 'Standing orders', async render(box) {
      // Orders live per Overkill home: the chat agent's backend home, or the
      // CLI/daemon/tools home. Each runtime puts its enabled orders into every
      // system prompt (standing_orders.inject); /orders manages them in chat.
      const teamApi = window.overkillTeam;
      const text = el('input', {type: 'text', maxlength: '2000', placeholder: 'e.g. Always run the tests before saying a change is done.', 'aria-label': 'New standing order', class: 'mem-search'});
      const form = el('form', {class: 'mem-bar'}, text, el('button', {type: 'submit', text: 'Add'}));
      const holder = el('div'), where = el('p', {class: 'dialog-help'});
      let picker = null;
      const load = async () => {
        const r = await teamApi.ordersList({home: picker.value()});
        where.textContent = `Rules the agent follows in every session; enabled ones are added to every system prompt. Saved in ${r.home}. In chat: /orders.`;
        holder.replaceChildren(listView(r.orders, 'No standing orders yet.', o => [
          button(o.enabled === false ? 'Turn on' : 'Turn off', 'subtle', () => attempt(async () => { await teamApi.ordersSet({home: picker.value(), id: o.id, enabled: o.enabled === false}); load(); })),
          button('Remove', 'subtle', () => attempt(async () => { await teamApi.ordersRemove({home: picker.value(), id: o.id}); announce('Standing order removed.'); load(); })),
        ]));
      };
      picker = await homePicker('orders', () => load());
      form.addEventListener('submit', event => { event.preventDefault(); if (!text.value.trim()) return; attempt(async () => { await teamApi.ordersAdd({home: picker.value(), text: text.value.trim()}); text.value = ''; announce('Standing order added.'); load(); }); });
      box.replaceChildren(picker.row, where, form, holder);
      await picker.load();
    }},
    {id: 'learnings', label: 'Learnings', async render(box) {
      const holder = el('div');
      const run = async q => holder.replaceChildren(listView(await memCall('learnings_search', {query: q, limit: 100, model_id: '*'}), q ? 'Nothing matches.' : 'No learnings yet.'));
      const {form} = searchBar('Search learnings', q => attempt(() => run(q)));
      const lesson = el('input', {type: 'text', maxlength: '1000', placeholder: 'Add a lesson, e.g. The API tests need the mock server running.', 'aria-label': 'New lesson', class: 'mem-search'});
      const add = el('form', {class: 'mem-bar'}, lesson, el('button', {type: 'submit', text: 'Add'}));
      add.addEventListener('submit', event => { event.preventDefault(); if (!lesson.value.trim()) return; attempt(async () => { await memCall('record_learning', {lesson: lesson.value.trim()}); lesson.value = ''; announce('Lesson saved.'); run(''); }); });
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Lessons agents recorded after tasks, and ones you add.'}), add, form, holder);
      await run('');
    }},
    {id: 'playbooks', label: 'Playbooks', async render(box) { box.replaceChildren(el('p', {class: 'dialog-help', text: 'Step-by-step approaches that get refined each time they work or fail.'}), listView(await memCall('playbook_list'), 'No playbooks yet.')); }},
    {id: 'segments', label: 'Notes', async render(box) {
      const holder = el('div'), view = el('pre', {class: 'mem-raw', hidden: true});
      const run = async q => holder.replaceChildren(listView(await memCall('segment_list', q ? {query: q} : {}), 'No saved notes yet.', seg => [
        button('Open', 'subtle', () => attempt(async () => { const r = await memCall('segment_load', {id: seg.id}); view.hidden = false; view.textContent = typeof r === 'string' ? r : (r.content || r.text || JSON.stringify(r, null, 2)); })),
        button('Delete', 'subtle', () => attempt(async () => { if (!(await confirmDialog({title: 'Delete this note?', body: seg.title || seg.name || seg.id, ok: 'Delete'}))) return; await memCall('segment_delete', {id: seg.id}); run(''); })),
      ]));
      const {form} = searchBar('Search notes', q => attempt(() => run(q)));
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Context notes agents saved for this workspace.'}), form, holder, view);
      await run('');
    }},
    {id: 'tags', label: 'Tags', async render(box) {
      const load = async () => box.replaceChildren(el('p', {class: 'dialog-help', text: 'Files and folders agents bookmarked with a tag.'}), listView(await memCall('tag_list'), 'No tags yet.', t => [
        button('Remove', 'subtle', () => attempt(async () => { await memCall('tag_remove', {path: t.path, tag: t.tag}); load(); })),
      ]));
      await load();
    }},
    {id: 'tasks', label: 'Tasks', async render(box) { box.replaceChildren(el('p', {class: 'dialog-help', text: 'Tasks agents opened, across sessions.'}), listView(await memCall('task_list', {limit: 100}), 'No tasks yet.')); }},
    {id: 'journal', label: 'Journal', async render(box) {
      const cliApi = window.overkill.cli;
      const holder = el('div'), out = el('pre', {class: 'mem-raw', hidden: true, 'aria-live': 'polite'});
      const show = async (label, run) => { out.hidden = false; out.textContent = `${label}…`; try { out.textContent = (await run()).trim() || 'Nothing recorded.'; } catch (error) { out.textContent = clean(error); } };
      const run = async q => holder.replaceChildren(listView(await memCall('journal_search', {query: q}), 'Nothing matches.'));
      const {form} = searchBar('Search what agents did', q => attempt(() => run(q)));
      const sessionsList = await cliApi.journalSessions();
      const sessionsView = sessionsList.length ? el('ul', {class: 'mem-list'}, ...sessionsList.slice(0, 40).map(s => el('li', {},
        el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: s.title || s.id}), el('p', {class: 'mem-meta', text: `${s.source === 'desktop' ? s.account || 'desktop' : 'Overkill'} · ${new Date(s.last).toLocaleString()} · ${s.entries} entries · ${s.tools} tool calls${s.errors ? ` · ${s.errors} errors` : ''}`})),
        el('div', {class: 'mem-actions'},
          button('Replay', 'subtle', () => show('Replaying', () => cliApi.journalReplay(s.id)), {'aria-label': `Replay ${s.title || s.id}`}),
          button('Behaviour scan', 'subtle', () => show('Scanning', () => cliApi.monitorScan(s.id)), {'aria-label': `Scan ${s.title || s.id} for risky behaviour`}),
          button('Diary', 'subtle', () => show('Writing the diary entry', () => cliApi.journalNarrate(s.id)), {'aria-label': `Write a diary entry for ${s.title || s.id}`})))))
        : el('p', {class: 'side-empty', text: 'No sessions recorded yet. Every session from now on is recorded here.'});
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'The flight recorder: every input, tool call, reply and error, from Claude Code, Codex and Overkill sessions.'}),
        el('div', {class: 'mem-bar'}, busyButton('Scan today for risky behaviour', () => show('Scanning today', () => cliApi.monitorScan('')))), sessionsView, out, form, holder);
    }},
    {id: 'automemory', label: 'Auto-memory', async render(box) {
      // internal/automemory: facts the agent extracted from your messages, per workspace and per Overkill home.
      const r = await window.overkillTeam.autoMemory();
      const section = (title, m) => el('section', {class: 'ext-group'}, el('h3', {text: `${title} · ${m.facts.length} fact${m.facts.length === 1 ? '' : 's'}`}),
        m.error ? el('p', {class: 'dialog-help warn', text: m.error}) : '',
        m.facts.length ? el('ul', {class: 'mem-list'}, ...m.facts.slice().reverse().map(f => el('li', {}, el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: f.content}), el('p', {class: 'mem-meta', text: `${f.category}${f.savedAt ? ` · ${new Date(f.savedAt * (f.savedAt < 1e12 ? 1000 : 1)).toLocaleString()}` : ''}`})))))
          : el('p', {class: 'side-empty', text: m.exists ? 'No facts saved.' : 'Nothing saved for this workspace yet.'}),
        el('p', {class: 'mem-meta', text: m.dir}));
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Durable facts the agent picked up from what you said (never from tool output), kept per workspace and recalled as reference data. Automatic memory is off unless [auto_memory] enabled = true is set in that home’s config.toml.'}),
        section('Chat agent', r.chat), section('CLI and daemon', r.team));
    }},
    {id: 'failed', label: 'Failed ideas', async render(box) {
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Approaches that were tried and did not work, so agents don’t repeat them.'}), listView(await memCall('failhypo_search', {limit: 100, model_id: '*'}), 'None recorded yet.'));
    }},
  ];
  let memTab = 'soul', memBack = null;
  async function showMemoryTab(id) {
    memTab = id; memError('');
    for (const b of $('team-memory-tabs').children) { const on = b.dataset.tab === id; b.setAttribute('aria-selected', String(on)); b.tabIndex = on ? 0 : -1; }
    const tab = MEMORY_TABS.find(t => t.id === id), box = $('team-memory-panel');
    box.setAttribute('aria-labelledby', `mem-tab-${id}`);
    // Each tab renders into its own pane; a slow tab finishing late never covers the one you switched to.
    const pane = el('div', {class: 'tab-pane'}, el('p', {class: 'side-empty', text: 'Loading…'}));
    box.replaceChildren(pane);
    try { await tab.render(pane); } catch (error) { if (memTab === id) { pane.replaceChildren(); memError(clean(error)); } }
  }
  $('team-memory-tabs').replaceChildren(...MEMORY_TABS.map(t => {
    const b = el('button', {type: 'button', role: 'tab', id: `mem-tab-${t.id}`, 'data-tab': t.id, 'aria-controls': 'team-memory-panel', text: t.label});
    b.addEventListener('click', () => showMemoryTab(t.id));
    return b;
  }));
  $('team-memory-tabs').addEventListener('keydown', event => {
    if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
    event.preventDefault();
    const tabs = [...$('team-memory-tabs').children], i = tabs.findIndex(b => b.dataset.tab === memTab);
    const next = event.key === 'Home' ? 0 : event.key === 'End' ? tabs.length - 1 : (i + (event.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length;
    tabs[next].focus(); showMemoryTab(tabs[next].dataset.tab);
  });
  $('team-memory-open').addEventListener('click', () => {
    if (!folder) { showError('Choose a workspace first.'); $('team-pick-workspace').focus(); return; }
    memBack = document.activeElement;
    $('team-memory').showModal();
    showMemoryTab(memTab);
    $(`mem-tab-${memTab}`).focus();
  });
  const closeMemory = () => { $('team-memory').close(); (memBack?.isConnected ? memBack : $('team-memory-open')).focus(); };
  $('team-memory-close').addEventListener('click', closeMemory);
  $('team-memory').addEventListener('cancel', event => { event.preventDefault(); closeMemory(); });

  // ----------------------------------------------------------- automation --
  const dbApi = window.overkill.database, daemonApi = window.overkill.daemon;
  // Overkill tools report some failures as {error}; show them instead of an empty list.
  const autoCall = async (name, args) => { const r = await memCall(name, args); if (r && typeof r === 'object' && !Array.isArray(r) && typeof r.error === 'string') throw new Error(r.error); return r; };
  const autoError = message => { $('team-auto-error').textContent = message ? clean(message) : ''; $('team-auto-error').hidden = !message; };
  const attemptAuto = async fn => { try { autoError(''); return await fn(); } catch (error) { autoError(error); return undefined; } };
  let autoTab = 'setup', autoBack = null, daemonState = null;
  const needsDaemon = () => daemonState?.running ? null : el('p', {class: 'dialog-help warn', text: 'The daemon is not running, so nothing here fires. Start it on the Setup tab.'});
  const field = (label, attrs) => { const id = `auto-${Math.random().toString(36).slice(2, 8)}`; const input = el('input', {id, ...attrs}); return {row: el('div', {class: 'gw-field'}, el('label', {for: id, text: label}), input), input}; };
  function paintDaemonLog() { const log = $('team-auto-panel').querySelector('.auto-log'); if (log && daemonState) { log.textContent = daemonState.log || 'No output yet.'; log.scrollTop = log.scrollHeight; } }
  const AUTO_TABS = [
    {id: 'setup', label: 'Setup', async render(box) {
      const db = await dbApi.state(); daemonState = await daemonApi.state();
      const dbLine = db.mode === 'external' ? `Using your database at ${db.where}.`
        : db.docker === false ? db.detail
        : db.running ? `Running in Docker on ${db.where} (${db.imageName}).`
        : db.image ? (db.created ? 'Stopped.' : 'Not set up yet. Overkill makes a private PostgreSQL in Docker, on this computer only.') : `Docker is ready, but the ${db.imageName} image is not on this computer.`;
      const dbActions = [];
      if (db.mode === 'external') dbActions.push(button('Forget this database', 'subtle', () => attemptAuto(async () => { await dbApi.forget(); render(); })));
      else if (db.docker && !db.image) dbActions.push(busyButton(`Download ${db.imageName} (about 150 MB)`, async () => { await dbApi.pull(); render(); }));
      else if (db.docker && !db.running) dbActions.push(busyButton(db.created ? 'Start database' : 'Set up database', async () => { await dbApi.start(); announce('Database running.'); render(); }));
      else if (db.running) dbActions.push(busyButton('Stop database', async () => { await dbApi.stop(); render(); }));
      const ext = field('Or use your own PostgreSQL', {type: 'password', placeholder: 'postgres://user:password@host:5432/overkill', autocomplete: 'off', maxlength: '2000'});
      const extForm = el('form', {class: 'mem-bar'}, ext.input, el('button', {type: 'submit', text: 'Use it'}));
      extForm.addEventListener('submit', event => { event.preventDefault(); if (!ext.input.value.trim()) return; attemptAuto(async () => { await dbApi.useExternal(ext.input.value.trim()); ext.input.value = ''; render(); }); });
      const daemonLine = daemonState.running ? `Running since ${new Date(daemonState.startedAt).toLocaleTimeString()}.` : db.running ? 'Stopped.' : 'Needs the database.';
      const daemonBtn = daemonState.running ? busyButton('Stop daemon', async () => { await daemonApi.stop(); render(); }) : button('Start daemon', 'accent', () => attemptAuto(async () => { daemonState = await daemonApi.start(); render(); }));
      daemonBtn.disabled = !db.running && !daemonState.running;
      box.replaceChildren(
        el('section', {class: 'ext-group'}, el('h3', {text: 'Database'}), el('p', {class: 'dialog-help', role: 'status', text: dbLine}), el('div', {class: 'dialog-actions'}, ...dbActions), db.mode !== 'external' ? el('div', {}, el('label', {for: ext.input.id, class: 'mem-meta', text: 'Or use your own PostgreSQL'}), extForm) : null),
        el('section', {class: 'ext-group'}, el('h3', {text: 'Daemon'}), el('p', {class: 'dialog-help', role: 'status', text: daemonLine}), el('div', {class: 'dialog-actions'}, daemonBtn), el('pre', {class: 'mem-raw auto-log', 'aria-label': 'Daemon output'})));
      paintDaemonLog();
    }},
    {id: 'alarms', label: 'Alarms', async render(box) {
      const when = el('input', {type: 'text', maxlength: '60', placeholder: 'in 10m, +2h, or 2026-12-01T09:00:00Z', 'aria-label': 'When', class: 'mem-search'});
      const prompt = el('input', {type: 'text', maxlength: '2000', placeholder: 'What should happen, e.g. Remind me to check the deploy', 'aria-label': 'Alarm prompt', class: 'mem-search'});
      const form = el('form', {class: 'mem-bar'}, when, prompt, el('button', {type: 'submit', text: 'Set alarm'}));
      const holder = el('div');
      const load = async () => holder.replaceChildren(listView(await autoCall('alarm_list'), 'No alarms.', a => a.state === 'pending' || !a.state ? [button('Cancel', 'subtle', () => attemptAuto(async () => { await autoCall('alarm_cancel', {id: a.id}); load(); }))] : []));
      form.addEventListener('submit', event => { event.preventDefault(); if (!when.value.trim() || !prompt.value.trim()) return; attemptAuto(async () => { await autoCall('alarm_set', {when: when.value.trim(), prompt: prompt.value.trim()}); prompt.value = ''; announce('Alarm set.'); load(); }); });
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'One-off reminders and jobs at a time you pick.'}), needsDaemon() || '', form, holder);
      if (daemonState?.running) await load();
    }},
    {id: 'cron', label: 'Scheduled', async render(box) {
      const cliApi = window.overkill.cli;
      const schedule = el('input', {type: 'text', maxlength: '60', placeholder: '0 9 * * 1-5', 'aria-label': 'Schedule (five cron fields)', class: 'mem-search'});
      const command = el('input', {type: 'text', maxlength: '2000', placeholder: 'Command to run, e.g. overkill run "summarise yesterday’s commits"', 'aria-label': 'Command', class: 'mem-search'});
      const name = el('input', {type: 'text', maxlength: '80', placeholder: 'Name (optional)', 'aria-label': 'Job name', class: 'mem-search'});
      const form = el('form', {class: 'mem-bar'}, schedule, command, name, el('button', {type: 'submit', text: 'Add job'}));
      const holder = el('div'), runs = el('pre', {class: 'mem-raw', hidden: true, 'aria-live': 'polite'});
      const when = t => t ? new Date(t).toLocaleString() : '—';
      const load = async () => {
        const jobs = await cliApi.cronList();
        holder.replaceChildren(jobs.length ? el('ul', {class: 'mem-list'}, ...jobs.map(job => el('li', {},
          el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: `${job.name} · ${job.schedule}${job.timezone && job.timezone !== 'UTC' ? ` (${job.timezone})` : ''}`}), el('p', {class: 'mem-meta', text: `${job.paused ? 'Paused' : job.status} · next ${when(job.next_run)} · last ${when(job.last_run)} · ${job.run_count} runs${job.failure_count ? `, ${job.failure_count} failed` : ''} · ${job.command}`})),
          el('div', {class: 'mem-actions'},
            button(job.paused ? 'Resume' : 'Pause', 'subtle', () => attemptAuto(async () => { await cliApi.cronAction({action: job.paused ? 'resume' : 'pause', id: job.id}); load(); }), {'aria-label': `${job.paused ? 'Resume' : 'Pause'} ${job.name}`}),
            button('Runs', 'subtle', () => attemptAuto(async () => { const list = await cliApi.cronRuns(job.id); runs.hidden = false; runs.textContent = list.length ? list.map(r => `${when(r.run_at)}  ${r.success ? 'ok' : 'failed'}${r.error ? `  ${r.error}` : ''}${r.output ? `\n${r.output}` : ''}`).join('\n') : 'No runs yet.'; }), {'aria-label': `Recent runs of ${job.name}`}),
            button('Delete', 'subtle', () => attemptAuto(async () => { if (!(await confirmDialog({title: `Delete ${job.name}?`, body: 'It stops running and is removed.', ok: 'Delete'}))) return; await cliApi.cronAction({action: 'rm', id: job.id}); load(); }), {'aria-label': `Delete ${job.name}`})))))
          : el('p', {class: 'side-empty', text: 'No scheduled jobs.'}));
      };
      form.addEventListener('submit', event => { event.preventDefault(); attemptAuto(async () => { await cliApi.cronAdd({schedule: schedule.value, command: command.value, name: name.value}); command.value = ''; name.value = ''; announce('Job scheduled.'); load(); }); });
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Shell commands that run on a schedule (five cron fields, UTC). The daemon runs them; while it is stopped they wait.'}), needsDaemon() || '', form, holder, runs);
      await load();
    }},
    {id: 'routines', label: 'Routines', async render(box) {
      // Event → action rules with a cooldown (overkill routine). The daemon loads them at start.
      const teamApi = window.overkillTeam;
      const trigger = el('input', {type: 'text', maxlength: '120', placeholder: 'Event, e.g. tool_call_blocked or recovery', 'aria-label': 'Trigger event', class: 'mem-search'});
      const action = el('input', {type: 'text', maxlength: '2000', placeholder: 'Command to run, e.g. notify-send "Agent blocked"', 'aria-label': 'Action command', class: 'mem-search'});
      const cooldown = el('input', {type: 'text', maxlength: '12', placeholder: '5m', 'aria-label': 'Cooldown', class: 'mem-search auto-short'});
      const name = el('input', {type: 'text', maxlength: '80', placeholder: 'Name (optional)', 'aria-label': 'Routine name', class: 'mem-search'});
      const form = el('form', {class: 'mem-bar'}, trigger, action, cooldown, name, el('button', {type: 'submit', text: 'Add routine'}));
      const holder = el('div'), note = el('p', {class: 'dialog-help', role: 'status'});
      const load = async () => {
        const list = await teamApi.routines();
        holder.replaceChildren(list.length ? el('ul', {class: 'mem-list'}, ...list.map(r => el('li', {'data-enabled': String(r.enabled)},
          el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: `${r.name || r.id} · ${r.trigger} → ${r.action}`}),
            el('p', {class: 'mem-meta', text: `${r.enabled ? 'On' : 'Off'}${r.cooldown ? ` · cooldown ${r.cooldown}` : ''} · fired ${r.fireCount} time${r.fireCount === 1 ? '' : 's'}${r.lastFired ? ` · last ${new Date(r.lastFired).toLocaleString()}` : ''} · ${r.id}`})),
          el('div', {class: 'mem-actions'},
            button(r.enabled ? 'Turn off' : 'Turn on', 'subtle', () => attemptAuto(async () => { await teamApi.routineToggle({id: r.id, enabled: !r.enabled}); note.textContent = 'Restart the daemon (Setup tab) so it picks up the change.'; load(); }), {'aria-label': `${r.enabled ? 'Turn off' : 'Turn on'} ${r.name || r.id}`}),
            button('Remove', 'subtle', () => attemptAuto(async () => { if (!(await confirmDialog({title: `Remove ${r.name || r.id}?`, body: 'The routine is deleted.', ok: 'Remove'}))) return; await teamApi.routineRemove(r.id); load(); }), {'aria-label': `Remove ${r.name || r.id}`})))))
          : el('p', {class: 'side-empty', text: 'No routines yet.'}));
      };
      form.addEventListener('submit', event => { event.preventDefault(); if (!trigger.value.trim() || !action.value.trim()) return; attemptAuto(async () => { await teamApi.routineAdd({trigger: trigger.value, action: action.value, cooldown: cooldown.value, name: name.value}); action.value = ''; name.value = ''; note.textContent = 'Routine added. Restart the daemon (Setup tab) so it picks it up.'; announce('Routine added.'); load(); }); });
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'When an agent event fires (for example tool_call_blocked or recovery), run a command, at most once per cooldown. Stored in Overkill’s database; the daemon runs them.'}), needsDaemon() || '', form, note, holder);
      await load();
    }},
    {id: 'sops', label: 'Procedures', async render(box) {
      // Standard operating procedures (internal/automation): create, approve a waiting step, pause, resume, cancel.
      const teamApi = window.overkillTeam;
      const name = el('input', {type: 'text', maxlength: '120', placeholder: 'Name, e.g. Weekly release', 'aria-label': 'Procedure name', class: 'mem-search'});
      const mode = el('select', {'aria-label': 'How it runs', class: 'mem-search auto-short'}, ...[['supervised', 'Ask before each step'], ['step_by_step', 'One step at a time'], ['auto', 'Run on its own'], ['priority', 'By priority'], ['deterministic', 'Fixed order, no model']].map(([v, t]) => el('option', {value: v, text: t})));
      const description = el('input', {type: 'text', maxlength: '1000', placeholder: 'What it is for (optional)', 'aria-label': 'Description', class: 'mem-search'});
      const steps = el('textarea', {rows: '4', maxlength: '20000', placeholder: 'One step per line, e.g.\nRun the test suite\nBump the version\nTag the release', 'aria-label': 'Steps, one per line', class: 'mem-steps'});
      const form = el('form', {class: 'auto-create'}, el('div', {class: 'mem-bar'}, name, mode), description, steps, el('div', {class: 'dialog-actions'}, el('span', {class: 'spacer'}), el('button', {type: 'submit', class: 'accent', text: 'Create procedure'})));
      const create = el('details', {class: 'auto-details'}, el('summary', {text: 'New procedure'}), form);
      const holder = el('div'), note = el('p', {class: 'dialog-help', role: 'status'});
      const ENDED = ['completed', 'failed', 'cancelled'];
      const act = (p, action, label) => button(label, action === 'approve' ? 'accent' : 'subtle', () => attemptAuto(async () => {
        if (action === 'cancel' && !(await confirmDialog({title: `Cancel ${p.name}?`, body: 'It stops and cannot be resumed.', ok: 'Cancel procedure'}))) return;
        await teamApi.procedureAction({id: p.id, action}); announce(`${p.name}: ${label.toLowerCase()}.`); load();
      }), {'aria-label': `${label} ${p.name}`});
      const actions = p => [
        p.waiting ? act(p, 'approve', 'Approve step') : '',
        p.status === 'running' || p.status === 'active' ? act(p, 'pause', 'Pause') : '',
        p.status === 'paused' ? act(p, 'resume', 'Resume') : '',
        ENDED.includes(p.status) ? '' : act(p, 'cancel', 'Cancel'),
      ];
      const load = async () => {
        const r = await teamApi.procedures();
        note.textContent = r.source === 'tool' ? `${r.note} Showing the list only.` : '';
        const canAct = r.source !== 'tool';
        holder.replaceChildren(r.items.length ? el('ul', {class: 'mem-list'}, ...r.items.map(p => el('li', {'data-status': p.status},
          el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: `${p.name}${p.waiting ? ' · waiting for your approval' : ''}`}),
            el('p', {class: 'mem-meta', text: [p.status || 'unknown', p.mode, p.stepCount ? `step ${Math.min(p.currentStep + 1, p.stepCount)} of ${p.stepCount}` : '', p.description, p.error].filter(Boolean).join(' · ')})),
          canAct ? el('div', {class: 'mem-actions'}, ...actions(p)) : '')))
          : el('p', {class: 'side-empty', text: 'No procedures.'}));
      };
      form.addEventListener('submit', event => { event.preventDefault(); attemptAuto(async () => { await teamApi.procedureCreate({name: name.value, mode: mode.value, description: description.value, steps: steps.value}); name.value = ''; description.value = ''; steps.value = ''; create.open = false; announce('Procedure created.'); load(); }); });
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Standard operating procedures: multi-step runs that can wait for your approval at a step.'}), needsDaemon() || '', create, note, holder);
      await load();
    }},
  ];
  async function showAutoTab(id) {
    autoTab = id; autoError('');
    for (const b of $('team-auto-tabs').children) { const on = b.dataset.tab === id; b.setAttribute('aria-selected', String(on)); b.tabIndex = on ? 0 : -1; }
    const tab = AUTO_TABS.find(t => t.id === id), box = $('team-auto-panel');
    box.setAttribute('aria-labelledby', `auto-tab-${id}`);
    const pane = el('div', {class: 'tab-pane'}, el('p', {class: 'side-empty', text: 'Loading…'}));
    box.replaceChildren(pane);
    if (!daemonState) daemonState = await daemonApi.state().catch(() => null);
    try { await tab.render(pane); } catch (error) { if (autoTab === id) { pane.replaceChildren(); autoError(error); } }
  }
  const render = () => showAutoTab(autoTab); // repaint the current tab
  function renderAutoTabs() {
    $('team-auto-tabs').replaceChildren(...AUTO_TABS.map(t => {
      const b = el('button', {type: 'button', role: 'tab', id: `auto-tab-${t.id}`, 'data-tab': t.id, 'aria-controls': 'team-auto-panel', text: t.label});
      b.addEventListener('click', () => showAutoTab(t.id));
      return b;
    }));
  }
  renderAutoTabs();
  $('team-auto-tabs').addEventListener('keydown', event => {
    if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
    event.preventDefault();
    const tabs = [...$('team-auto-tabs').children], i = tabs.findIndex(b => b.dataset.tab === autoTab);
    const next = event.key === 'Home' ? 0 : event.key === 'End' ? tabs.length - 1 : (i + (event.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length;
    tabs[next].focus(); showAutoTab(tabs[next].dataset.tab);
  });
  function openAuto(tab) {
    if (!folder) { showError('Choose a workspace first.'); $('team-pick-workspace').focus(); return; }
    if (tab && AUTO_TABS.some(t => t.id === tab)) autoTab = tab;
    autoBack = document.activeElement;
    $('team-auto').showModal();
    showAutoTab(autoTab);
    $(`auto-tab-${autoTab}`).focus();
  }
  $('team-auto-open').addEventListener('click', () => openAuto());
  const closeAuto = () => { $('team-auto').close(); (autoBack?.isConnected ? autoBack : $('team-auto-open')).focus(); };
  $('team-auto-close').addEventListener('click', closeAuto);
  $('team-auto').addEventListener('cancel', event => { event.preventDefault(); closeAuto(); });
  hub.onEvent(event => {
    if (event.type !== 'daemon') return;
    const was = daemonState?.running; daemonState = event.state;
    $('team-auto-dot').hidden = !event.state.running;
    $('team-auto-open').setAttribute('aria-label', event.state.running ? 'Automation, daemon running' : 'Automation');
    if ($('team-auto').open) { if (was !== event.state.running && autoTab === 'setup') render(); else paintDaemonLog(); }
  });

  // --------------------------------------------------- extensions, health --
  const cli = window.overkill.cli;
  const extError = message => { $('team-ext-error').textContent = message || ''; $('team-ext-error').hidden = !message; };
  const textOut = text => el('pre', {class: 'mem-raw', text: String(text || '').trim() || 'Done.'});
  function busyButton(label, run) {
    // Errors show in the dialog the button is in.
    const report = message => { const box = b.closest('dialog')?.querySelector('p.dialog-error'); if (!box) { extError(message); return; } box.textContent = message || ''; box.hidden = !message; };
    const b = button(label, '', async () => { b.disabled = true; const was = b.textContent; b.textContent = 'Working…'; try { report(''); await run(); } catch (error) { report(clean(error)); } finally { b.disabled = false; b.textContent = was; } });
    return b;
  }
  // Plugins as the chat backend runs them, with on/off switches. Refresh
  // (and every install or removal here) rescans the plugins folder, so a new
  // install loads without restarting the backend.
  async function paintLivePlugins(box, rescan = false) {
    const heading = el('h3', {text: 'Running in Overkill'});
    let st;
    try { st = await window.overkill.chat.plugins(rescan ? {rescan: true} : undefined); }
    catch (error) { box.replaceChildren(heading, el('p', {class: 'side-empty', text: `Live plugin state needs the chat backend: ${clean(error)}`})); return; }
    if (!st?.available || !st.enabled) { box.replaceChildren(heading, el('p', {class: 'side-empty', text: st?.reason || st?.message || 'Plugins are not loaded by this backend.'})); return; }
    const refresh = busyButton('Refresh', async () => { await paintLivePlugins(box, true); document.dispatchEvent(new CustomEvent('overkill:plugins-changed')); });
    if ((st.launched || []).length) announce(`Loaded ${st.launched.join(', ')}.`);
    const plugins = st.plugins || [];
    const commands = st.commands || [];
    const rows = plugins.map(p => {
      const id = `live-plugin-${p.name}`.replace(/[^\w-]/g, '-');
      const toggle = el('input', {type: 'checkbox', id}); toggle.checked = p.state !== 'disabled';
      toggle.addEventListener('change', () => attempt(async () => {
        toggle.disabled = true;
        try { await window.overkill.chat.pluginToggle({name: p.name, enabled: toggle.checked}); announce(`${p.name} turned ${toggle.checked ? 'on' : 'off'}.`); }
        finally { document.dispatchEvent(new CustomEvent('overkill:plugins-changed')); await paintLivePlugins(box); }
      }));
      const slash = commands.filter(c => c.plugin === p.name).map(c => `/${c.name}`);
      const facts = [
        p.state, p.version && `v${p.version}`,
        `${p.tools || 0} tool${p.tools === 1 ? '' : 's'}`, `${p.commands || 0} command${p.commands === 1 ? '' : 's'}`,
        p.restarts ? `restarted ${p.restarts}/${p.max_restarts}` : '',
        p.gave_up ? 'stopped after repeated crashes; turn it off and on to retry' : '',
      ].filter(Boolean).join(' · ');
      const details = [
        p.description,
        p.last_error && `Last error: ${p.last_error}`,
        (p.tool_names || []).length ? `Tools: ${p.tool_names.join(', ')}` : '',
        slash.length ? `Commands: ${slash.join(', ')}` : '',
        (p.events || []).length ? `Hooks: ${p.events.join(', ')}` : '',
        p.context_provider ? 'Adds context to each turn' : '',
        ...(p.toasts || []).slice(-3).map(t => `Message: ${t.text}`),
      ].filter(Boolean);
      return el('li', {'data-status': p.state === 'running' ? 'ok' : p.state === 'disabled' ? 'skip' : p.state === 'starting' ? 'info' : 'fail'}, toggle,
        el('label', {for: id, class: 'mem-main'}, el('p', {class: 'mem-title', text: p.name}), el('p', {class: 'mem-meta', text: facts}),
          ...details.map(line => el('p', {class: 'mem-meta', text: line.slice(0, 400)}))));
    });
    box.replaceChildren(heading,
      el('p', {class: 'dialog-help', text: `Folder: ${st.root || 'not set'}. Plugin tools join every session; plugin commands work in the chat as /name.`}),
      rows.length ? el('ul', {class: 'mem-list'}, ...rows) : el('p', {class: 'side-empty', text: 'No plugins installed yet. Install one below; it loads right away.'}),
      el('div', {class: 'dialog-actions'}, el('span', {class: 'spacer'}), refresh));
  }
  const EXT_TABS = [
    {id: 'installed', label: 'Installed', async render(box) {
      const paint = items => {
        const groups = new Map();
        for (const item of items) { if (!groups.has(item.kind)) groups.set(item.kind, []); groups.get(item.kind).push(item); }
        box.replaceChildren(el('p', {class: 'dialog-help', text: 'Overkill skills, plugins, MCP servers and hooks. Turning one off applies to Overkill’s own agent and the Overkill tools your sessions use.'}),
          ...[...groups].map(([kind, list]) => el('section', {class: 'ext-group'}, el('h3', {text: `${kind[0].toUpperCase()}${kind.slice(1)}s · ${list.length}`}),
            el('ul', {class: 'mem-list'}, ...list.map(x => {
              const id = `ext-${x.kind}-${x.id}`.replace(/[^\w-]/g, '-');
              const box2 = el('input', {type: 'checkbox', id, disabled: !x.can_toggle}); box2.checked = !!x.enabled;
              box2.addEventListener('change', () => attempt(async () => { box2.disabled = true; paint(await cli.toggleExtension({kind: x.kind, id: x.id, enabled: box2.checked})); announce(`${x.name || x.id} turned ${box2.checked ? 'on' : 'off'}.`); }));
              return el('li', {}, box2, el('label', {for: id, class: 'mem-main'}, el('p', {class: 'mem-title', text: x.name || x.id}), el('p', {class: 'mem-meta', text: [x.source, x.description].filter(Boolean).join(' · ').slice(0, 220)})));
            })))));
      };
      paint(await cli.extensions());
    }},
    {id: 'store', label: 'Skill store', async render(box) {
      const out = el('div');
      const q = el('input', {type: 'search', class: 'mem-search', placeholder: 'Search ClawHub skills, e.g. pdf, testing, docker', 'aria-label': 'Search skills'});
      const form = el('form', {class: 'mem-bar'}, q, el('button', {type: 'submit', text: 'Search'}));
      form.addEventListener('submit', event => { event.preventDefault(); if (q.value.trim()) attempt(async () => { out.replaceChildren(el('p', {class: 'side-empty', text: 'Searching…'})); out.replaceChildren(textOut(await cli.skillSearch(q.value.trim()))); }); });
      const slug = el('input', {type: 'text', class: 'mem-search', placeholder: 'Skill name to install', 'aria-label': 'Skill to install'});
      const install = el('form', {class: 'mem-bar'}, slug, el('button', {type: 'submit', text: 'Install'}));
      install.addEventListener('submit', event => { event.preventDefault(); if (slug.value.trim()) attempt(async () => { out.replaceChildren(el('p', {class: 'side-empty', text: 'Installing and scanning…'})); out.replaceChildren(textOut(await cli.skillInstall(slug.value.trim()))); }); });
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Find and install skills from the ClawHub registry. Every install is safety-scanned first; skills that fail the scan are refused.'}), form, install, out);
      out.replaceChildren(textOut(await cli.skillList()));
    }},
    {id: 'plugins', label: 'Plugins', async render(box) {
      const out = el('div');
      const url = el('input', {type: 'url', class: 'mem-search', placeholder: 'https://github.com/owner/plugin.git', 'aria-label': 'Plugin git URL'});
      const form = el('form', {class: 'mem-bar'}, url, el('button', {type: 'submit', text: 'Install'}));
      form.addEventListener('submit', event => { event.preventDefault(); attempt(async () => { out.replaceChildren(textOut(await cli.pluginInstall(url.value))); url.value = ''; await paintLivePlugins(live, true); document.dispatchEvent(new CustomEvent('overkill:plugins-changed')); }); });
      const name = el('input', {type: 'text', class: 'mem-search', placeholder: 'Plugin name', 'aria-label': 'Plugin name'});
      const acts = el('div', {class: 'mem-bar'}, name, busyButton('Check', async () => out.replaceChildren(textOut(await cli.pluginDoctor(name.value)))), busyButton('Remove', async () => { if (!(await confirmDialog({title: `Remove ${name.value}?`, body: 'The plugin folder is deleted.', ok: 'Remove'}))) return; out.replaceChildren(textOut(await cli.pluginRemove(name.value))); await paintLivePlugins(live, true); document.dispatchEvent(new CustomEvent('overkill:plugins-changed')); }));
      const live = el('section', {class: 'ext-group', 'aria-live': 'polite'});
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Plugins add tools, commands and hooks. Install only from sources you trust: a plugin runs as a program on this computer.'}), live, form, acts, out);
      await paintLivePlugins(live);
      out.replaceChildren(textOut(await cli.pluginList()));
    }},
    {id: 'health', label: 'Health', async render(box) {
      box.replaceChildren(el('p', {class: 'side-empty', text: 'Running checks… this can take a minute.'}));
      const report = await cli.doctor();
      const order = {fail: 0, warn: 1, info: 2, ok: 3, skip: 4};
      const checks = (report.checks || []).slice().sort((a, b) => (order[a.status] ?? 5) - (order[b.status] ?? 5));
      const counts = checks.reduce((m, c) => (m[c.status] = (m[c.status] || 0) + 1, m), {});
      box.replaceChildren(el('p', {class: 'dialog-help', text: `Overkill ${report.version || ''} · ${Object.entries(counts).map(([k, v]) => `${v} ${k}`).join(' · ')}`}),
        el('ul', {class: 'mem-list'}, ...checks.map(c => el('li', {'data-status': c.status}, el('span', {class: 'health-dot', 'aria-hidden': 'true'}), el('div', {class: 'mem-main'},
          el('p', {class: 'mem-title', text: `${c.name} — ${c.status}`}), el('p', {class: 'mem-meta', text: [c.category, c.detail, c.fix && c.status !== 'ok' ? `Fix: ${c.fix}` : ''].filter(Boolean).join(' · ')}))))),
        el('div', {class: 'dialog-actions'}, el('span', {class: 'spacer'}), busyButton('Run again', () => EXT_TABS.find(t => t.id === 'health').render(box))));
    }},
    {id: 'settings', label: 'Backend settings', async render(box) {
      const teamApi = window.overkillTeam;
      const list = el('ul', {class: 'mem-list'});
      const flagPicker = await homePicker('flags', async home => {
        const flags = await teamApi.features({home});
        list.replaceChildren(...flags.map(f => {
          const id = `flag-${f.name}`, box2 = el('input', {type: 'checkbox', id}); box2.checked = f.on;
          box2.addEventListener('change', () => attempt(async () => { await teamApi.setFeature({home, name: f.name, on: box2.checked}); announce(`${f.name} ${box2.checked ? 'on' : 'off'}.`); }));
          return el('li', {}, box2, el('label', {for: id, class: 'mem-main'}, el('p', {class: 'mem-title', text: f.name.replace(/_/g, ' ')}), el('p', {class: 'mem-meta', text: f.description || 'Custom flag'})));
        }));
      });
      const shown = el('pre', {class: 'mem-raw', 'aria-label': 'Overkill configuration, secrets hidden'});
      const syncOut = el('pre', {class: 'mem-raw', 'aria-live': 'polite'});
      const configNote = el('p', {class: 'dialog-help warn', hidden: true, text: 'The chat agent’s config.toml is rewritten from Provider settings each time it starts, so values set here for it last only until the next restart.'});
      const configPicker = await homePicker('config', async home => { configNote.hidden = home !== 'chat'; shown.textContent = await teamApi.configShow({home}); });
      const refresh = () => configPicker.load();
      const cli = {configSet: input => teamApi.configSet({...input, home: configPicker.value()}), syncStatus: window.overkill.cli.syncStatus, syncPush: window.overkill.cli.syncPush, syncPull: window.overkill.cli.syncPull};
      // Sync setup is an interactive wizard in the CLI; these are the same settings.
      const syncKind = el('select', {'aria-label': 'Sync backend', class: 'mem-search auto-short'}, ...[['file', 'A folder'], ['git', 'A Git remote'], ['s3', 'S3 bucket']].map(([v, t]) => el('option', {value: v, text: t})));
      const syncWhere = el('input', {type: 'text', class: 'mem-search', maxlength: '1000', placeholder: 'Folder path, e.g. D:\\Sync\\overkill', 'aria-label': 'Sync location'});
      syncKind.addEventListener('change', () => { syncWhere.placeholder = {file: 'Folder path, e.g. D:\\Sync\\overkill', git: 'Remote URL, e.g. git@github.com:you/overkill-sync.git', s3: 'Bucket name'}[syncKind.value]; });
      const syncForm = el('form', {class: 'mem-bar'}, syncKind, syncWhere, el('button', {type: 'submit', text: 'Save sync settings'}));
      syncForm.addEventListener('submit', event => { event.preventDefault(); if (!syncWhere.value.trim()) return; attempt(async () => {
        const key = {file: 'sync.file.path', git: 'sync.git.remote_url', s3: 'sync.s3.bucket'}[syncKind.value];
        await teamApi.configSet({home: 'team', key: 'sync.backend', value: syncKind.value}); await teamApi.configSet({home: 'team', key, value: syncWhere.value.trim()});
        syncOut.textContent = `Saved: sync.backend = ${syncKind.value}, ${key}. ${syncKind.value === 's3' ? 'Set sync.s3.endpoint, region and keys in Configuration below.' : ''}`; await refresh();
      }); });
      const key = el('input', {type: 'text', class: 'mem-search', maxlength: '120', placeholder: 'setting, e.g. agent.fallback_models', 'aria-label': 'Setting'});
      const value = el('input', {type: 'text', class: 'mem-search', maxlength: '4000', placeholder: 'value, e.g. ["anthropic/claude-haiku-5-5"]', 'aria-label': 'Value'});
      const form = el('form', {class: 'mem-bar'}, key, value, el('button', {type: 'submit', text: 'Set'}));
      form.addEventListener('submit', event => { event.preventDefault(); if (!key.value.trim()) return; attempt(async () => { announce(await cli.configSet({key: key.value.trim(), value: value.value})); value.value = ''; await refresh(); }); });
      box.replaceChildren(
        el('section', {class: 'ext-group'}, el('h3', {text: 'Feature flags'}), el('p', {class: 'dialog-help', text: 'Optional behaviours of Overkill’s backend. Changes apply to new sessions and the next daemon or chat-backend start.'}), flagPicker.row, list),
        el('section', {class: 'ext-group'}, el('h3', {text: 'Sync'}), el('p', {class: 'dialog-help', text: 'Copy Overkill’s sessions and memory between computers (CLI and daemon home). The CLI wizard is overkill sync setup; this form sets the same keys.'}),
          syncForm, el('div', {class: 'mem-bar'}, busyButton('Sync status', async () => { syncOut.textContent = await cli.syncStatus(); }), busyButton('Push', async () => { syncOut.textContent = await cli.syncPush(); }), busyButton('Pull', async () => { syncOut.textContent = await cli.syncPull(); })), syncOut),
        el('section', {class: 'ext-group'}, el('h3', {text: 'Configuration'}), el('p', {class: 'dialog-help', text: 'Overkill’s config.toml with secrets hidden. Set any value by its dotted name, such as agent.fallback_models or cost.daily_limit_usd.'}), configPicker.row, configNote, form, shown));
      await Promise.all([flagPicker.load(), refresh()]);
    }},
    {id: 'services', label: 'Backup & services', async render(box) {
      const teamApi = window.overkillTeam;
      const out = el('pre', {class: 'mem-raw', 'aria-live': 'polite', hidden: true});
      const show = text => { out.hidden = false; out.textContent = String(text || '').trim() || 'Done.'; };
      // ACP server: other agents reach this computer's Overkill over the Agent Communication Protocol.
      const acpState = el('p', {class: 'dialog-help', role: 'status'});
      const acpToggle = el('button', {type: 'button'});
      const paintAcp = st => { acpState.textContent = st.running ? `Running${st.addr ? ` on ${st.addr}` : ''}.` : 'Stopped.'; acpToggle.textContent = st.running ? 'Stop ACP server' : 'Start ACP server'; acpToggle.dataset.running = String(st.running); if (st.log) show(st.log); };
      acpToggle.addEventListener('click', () => attempt(async () => { paintAcp(await (acpToggle.dataset.running === 'true' ? teamApi.acpStop() : teamApi.acpStart())); setTimeout(() => teamApi.acpStatus().then(paintAcp).catch(() => {}), 1500); }));
      const acpToken = busyButton('Copy access token', async () => { const r = await teamApi.acpToken(); announce(`Token copied (${r.length} characters). Keep it private.`); show('The bearer token is on the clipboard. It is not shown here.'); });
      // Share: renders an Overkill session as HTML and uploads it (share.backend: gist or transfer-sh).
      const shareId = el('input', {type: 'text', class: 'mem-search', maxlength: '128', placeholder: 'Overkill session ID', 'aria-label': 'Session ID to share'});
      const shareForm = el('form', {class: 'mem-bar'}, shareId, el('button', {type: 'submit', text: 'Create link'}));
      shareForm.addEventListener('submit', event => { event.preventDefault(); if (!shareId.value.trim()) return; attempt(async () => {
        if (!(await confirmDialog({title: 'Upload this session?', body: 'The whole conversation is rendered as a web page and uploaded to the share service in your config (a GitHub gist or transfer.sh). Anyone with the link can read it.', ok: 'Upload and copy link'}))) return;
        const r = await teamApi.share(shareId.value.trim()); await window.overkill.copyText(r.url); show(`Link copied: ${r.url}`); announce('Share link copied.');
      }); });
      box.replaceChildren(
        el('section', {class: 'ext-group'}, el('h3', {text: 'Database backup'}), el('p', {class: 'dialog-help', text: 'Dump Overkill’s database (the one Automation uses) to ~/.overkill/backups, or restore one. Restoring replaces what is there now.'}),
          el('div', {class: 'mem-bar'}, busyButton('Back up now', async () => show(await teamApi.doctorBackup())), busyButton('Restore from a backup…', async () => {
            if (!(await confirmDialog({title: 'Restore the database?', body: 'The backup you pick replaces the current contents of Overkill’s database: sessions, memory, jobs. Take a backup first if you are unsure.', ok: 'Choose a backup'}))) return;
            const r = await teamApi.doctorRestore(); if (r.restored) show(r.text || 'Restored.');
          }))),
        el('section', {class: 'ext-group'}, el('h3', {text: 'ACP server'}), el('p', {class: 'dialog-help', text: 'Lets other agents call this computer’s Overkill over the Agent Communication Protocol, on the address in acp.listen (127.0.0.1:7777 by default): messages, tasks, and background jobs at /v1/jobs (each job runs in its own new session; acp.job_workers sets how many run at once, 1 by default). Clients need the access token.'}), acpState, el('div', {class: 'mem-bar'}, acpToggle, acpToken)),
        el('section', {class: 'ext-group'}, el('h3', {text: 'Share a session as a link'}), el('p', {class: 'dialog-help', text: 'For Overkill’s own sessions stored in its database (not Claude Code or Codex sessions).'}), shareForm),
        el('section', {class: 'ext-group'}, el('h3', {text: 'CLI only'}), el('ul', {class: 'cli-only'}, ...[
          ['overkill sync setup', 'interactive sync wizard (the Backend settings tab sets the same keys)'],
          ['overkill agent-peers configure', 'credentials for coordination peers'],
          ['overkill bridge', 'HTTP bridge for SMS and iMessage sidecars'],
          ['overkill checkpoint restore <id>', 'undo an Overkill agent’s file changes'],
        ].map(([cmd, what]) => el('li', {}, el('code', {text: cmd}), el('span', {text: ` ${what}`}))))),
        out);
      paintAcp(await teamApi.acpStatus());
    }},
    {id: 'tools', label: 'Agent tools', async render(box) {
      // overkillTools.list: every tool the tools-mcp server gives Claude Code and Codex sessions.
      const list = await window.overkill.overkillTools.list();
      const q = el('input', {type: 'search', class: 'mem-search', placeholder: `Filter ${list.length} tools`, 'aria-label': 'Filter tools'});
      const ul = el('ul', {class: 'mem-list'});
      const paint = () => { const term = q.value.trim().toLowerCase(); ul.replaceChildren(...list.filter(t => !term || `${t.name} ${t.description}`.toLowerCase().includes(term)).map(t => el('li', {}, el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: t.name}), el('p', {class: 'mem-meta', text: String(t.description || '').slice(0, 300)}))))); };
      q.addEventListener('input', paint);
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Overkill tools every Claude Code and Codex session gets through the overkill-tools MCP server, for this workspace.'}), el('div', {class: 'mem-bar'}, q), ul);
      paint();
    }},
    {id: 'updates', label: 'Updates', async render(box) {
      const out = el('div');
      box.replaceChildren(el('p', {class: 'dialog-help', text: 'Check for a newer Overkill backend and newer bundled skills and modules. Nothing is installed from here.'}),
        el('div', {class: 'mem-bar'}, busyButton('Check backend', async () => out.replaceChildren(textOut(await cli.updateCheck()))), busyButton('Check modules', async () => out.replaceChildren(textOut(await cli.modulesCheck())))), out);
    }},
  ];
  let extTab = 'installed', extBack = null;
  async function showExtTab(id) {
    extTab = id; extError('');
    for (const b of $('team-ext-tabs').children) { const on = b.dataset.tab === id; b.setAttribute('aria-selected', String(on)); b.tabIndex = on ? 0 : -1; }
    const box = $('team-ext-panel'); box.setAttribute('aria-labelledby', `ext-tab-${id}`);
    const pane = el('div', {class: 'tab-pane'}, el('p', {class: 'side-empty', text: 'Loading…'}));
    box.replaceChildren(pane);
    try { await EXT_TABS.find(t => t.id === id).render(pane); } catch (error) { if (extTab === id) { pane.replaceChildren(); extError(clean(error)); } }
  }
  $('team-ext-tabs').replaceChildren(...EXT_TABS.map(t => { const b = el('button', {type: 'button', role: 'tab', id: `ext-tab-${t.id}`, 'data-tab': t.id, 'aria-controls': 'team-ext-panel', text: t.label}); b.addEventListener('click', () => showExtTab(t.id)); return b; }));
  $('team-ext-tabs').addEventListener('keydown', event => {
    if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
    event.preventDefault();
    const tabs = [...$('team-ext-tabs').children], i = tabs.findIndex(b => b.dataset.tab === extTab);
    const next = event.key === 'Home' ? 0 : event.key === 'End' ? tabs.length - 1 : (i + (event.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length;
    tabs[next].focus(); showExtTab(tabs[next].dataset.tab);
  });
  $('team-ext-open').addEventListener('click', () => { extBack = document.activeElement; $('team-ext').showModal(); showExtTab(extTab); $(`ext-tab-${extTab}`).focus(); });
  const closeExt = () => { $('team-ext').close(); (extBack?.isConnected ? extBack : $('team-ext-open')).focus(); };
  $('team-ext-close').addEventListener('click', closeExt);
  $('team-ext').addEventListener('cancel', event => { event.preventDefault(); closeExt(); });

  // ---------------------------------------------------------------- phone --
  const remoteApi = window.overkill.remote;
  let phoneBack = null, phoneState = null;
  const phoneError = m => { $('team-phone-error').textContent = m ? clean(m) : ''; $('team-phone-error').hidden = !m; };
  // A QR code from rows of "1" (dark) / "0" (light), drawn as one SVG path
  // with the standard four-module quiet zone, dark on white.
  function qrSvg(rows, label) {
    const ns = 'http://www.w3.org/2000/svg', size = rows.length + 8;
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('viewBox', `0 0 ${size} ${size}`); svg.setAttribute('role', 'img'); svg.setAttribute('aria-label', label);
    svg.setAttribute('shape-rendering', 'crispEdges'); svg.classList.add('qr-code');
    const bg = document.createElementNS(ns, 'rect');
    bg.setAttribute('width', String(size)); bg.setAttribute('height', String(size)); bg.setAttribute('fill', '#fff');
    let d = '';
    rows.forEach((row, y) => { for (let x = 0; x < row.length; x++) if (row[x] === '1') d += `M${x + 4} ${y + 4}h1v1h-1z`; });
    const path = document.createElementNS(ns, 'path');
    path.setAttribute('d', d); path.setAttribute('fill', '#000');
    svg.append(bg, path);
    return svg;
  }
  async function paintPhone(state) {
    phoneState = state || await remoteApi.state();
    $('team-phone-dot').hidden = !phoneState.running;
    if (!$('team-phone').open) return;
    $('team-phone-state').textContent = phoneState.running ? `On · port ${phoneState.port}${phoneState.host === '127.0.0.1' ? ' · this computer only' : ''}` : 'Off';
    $('team-phone-state').dataset.running = String(!!phoneState.running);
    $('team-phone-toggle').textContent = phoneState.running ? 'Turn off' : 'Turn on';
    $('team-phone-toggle').classList.toggle('accent', !phoneState.running);
    const links = phoneState.running ? await remoteApi.links() : [];
    const list = (Array.isArray(links) ? links : []).map(l => typeof l === 'string' ? {url: l} : l);
    $('team-phone-links').replaceChildren(...(list.length ? list.flatMap(l => {
      const label = l.kind === 'tailscale' ? 'Tailscale' : l.kind === 'lan' ? 'Wi-Fi' : 'Link';
      return [el('li', {'data-kind': 'link'}, el('strong', {text: label}), el('span', {class: 'gw-text', text: l.url}), el('span'),
        button('Copy link', 'subtle', () => copyText(l.url))),
      el('li', {'data-kind': 'qr', class: 'phone-qr'}, Array.isArray(l.qr) && l.qr.length ? qrSvg(l.qr, `QR code for the ${label} pairing link`) : el('span', {class: 'gw-text', text: 'This link is too long for a QR code. Copy it instead.'}),
        el('span', {class: 'dialog-help', text: Array.isArray(l.qr) && l.qr.length ? 'Scan with the phone’s camera to open and pair.' : ''}))];
    }) : [el('li', {class: 'side-empty', text: phoneState.running ? 'No network address found. Connect to Wi-Fi or Tailscale.' : 'Turn it on to get a link for your phone.'})]));
    const devices = phoneState.pairedDevices || [];
    $('team-phone-devices').replaceChildren(...(Array.isArray(devices) && devices.length ? devices.map(d => el('li', {'data-kind': 'device'}, el('strong', {text: 'Phone'}), el('span', {class: 'gw-chat', text: d.name || d.agent || d.id}), el('span', {class: 'gw-text', text: d.lastSeen ? `last seen ${new Date(d.lastSeen).toLocaleString()}` : d.created ? `paired ${new Date(d.created).toLocaleString()}` : ''}),
      button('Unpair', 'subtle', () => attempt(async () => paintPhone(await remoteApi.revoke(d.id)))))) : [el('li', {class: 'side-empty', text: typeof devices === 'number' ? `${devices} paired` : 'No phones paired yet.'})]));
  }
  $('team-phone-open').addEventListener('click', () => attempt(async () => {
    phoneBack = document.activeElement; phoneError('');
    $('team-phone').showModal();
    await paintPhone();
    const push = await remoteApi.push();
    $('team-push-topic').value = push?.ntfyTopic || ''; $('team-push-server').value = push?.ntfyServer || ''; $('team-push-enabled').checked = !!push?.enabled;
    $('team-phone-toggle').focus();
  }));
  const closePhone = () => { $('team-phone').close(); (phoneBack?.isConnected ? phoneBack : $('team-phone-open')).focus(); };
  $('team-phone-close').addEventListener('click', closePhone);
  $('team-phone').addEventListener('cancel', event => { event.preventDefault(); closePhone(); });
  $('team-phone-toggle').addEventListener('click', async () => {
    try { phoneError(''); await paintPhone(phoneState?.running ? await remoteApi.stop() : await remoteApi.start({lan: $('team-phone-lan').checked})); announce(phoneState.running ? 'Phone access is on.' : 'Phone access is off.'); }
    catch (error) { phoneError(error); }
  });
  $('team-phone-rotate').addEventListener('click', () => attempt(async () => {
    if (!(await confirmDialog({title: 'Unpair every phone?', body: 'Old links stop working. Open the new link on each phone again.', ok: 'Unpair all'}))) return;
    await paintPhone(await remoteApi.rotate()); announce('All phones unpaired. A new link is ready.');
  }));
  $('team-push-form').addEventListener('submit', async event => {
    event.preventDefault();
    try { await remoteApi.setPush({ntfyTopic: $('team-push-topic').value.trim(), ntfyServer: $('team-push-server').value.trim() || undefined, enabled: $('team-push-enabled').checked}); phoneError(''); announce('Push settings saved.'); }
    catch (error) { phoneError(error); }
  });
  $('team-push-test').addEventListener('click', async () => { try { await remoteApi.testPush(); phoneError(''); announce('Test push sent.'); } catch (error) { phoneError(error); } });
  hub.onEvent(event => { if (event.type === 'remote') paintPhone(event.state).catch(() => {}); });
  remoteApi.state().then(state => { phoneState = state; $('team-phone-dot').hidden = !state.running; }).catch(() => {});

  // ---------------------------------------------------------------- voice --
  const voiceApi = window.overkill.voice;
  const voicePrefs = (() => { try { return JSON.parse(localStorage.getItem('overkill.voice') || '{}'); } catch { return {}; } })();
  const saveVoicePrefs = () => localStorage.setItem('overkill.voice', JSON.stringify(voicePrefs));
  let handsFree = false, dictating = null, voiceBack = null, speakingNow = false, answerSpoken = false;
  const conversing = () => handsFree && voicePrefs.converse === true;
  const listenWake = () => voiceApi.listen({mode: 'wake', wake: voicePrefs.wake || 'hey overkill'}).catch(() => {});
  const voiceError = m => { $('team-voice-error').textContent = m ? clean(m) : ''; $('team-voice-error').hidden = !m; };
  function paintVoice(text) {
    $('team-voice-dot').hidden = !handsFree && !dictating;
    $('team-voice-dot').textContent = dictating ? 'listening' : 'hands-free';
    $('team-voice-state').textContent = text || (dictating ? 'Listening for your message…' : handsFree ? `Hands-free: say “${voicePrefs.wake || 'hey overkill'}”` : 'Off');
    $('team-voice-state').dataset.running = String(handsFree || !!dictating);
    $('team-voice-toggle').textContent = handsFree ? 'Stop hands-free' : 'Start hands-free';
    for (const s of sessions.values()) if (s.micButton) { const on = dictating === s; s.micButton.setAttribute('aria-pressed', String(on)); s.micButton.classList.toggle('listening', on); }
  }
  async function dictateInto(s) {
    try {
      if (dictating === s) { await voiceApi.stop(); dictating = null; paintVoice(); if (handsFree) await voiceApi.listen({mode: 'wake', wake: voicePrefs.wake}); return; }
      await voiceApi.start();
      if (speakingNow) await voiceApi.stopSpeaking();
      dictating = s; paintVoice();
      await voiceApi.listen({mode: 'dictate'});
      announce('Listening. Speak, then pause.');
    } catch (error) { dictating = null; paintVoice(); showError(error); }
  }
  function deliverUtterance(text) {
    const s = dictating || sessions.get(selected);
    const wasDictating = !!dictating;
    dictating = null; paintVoice();
    if (!s || !text) return;
    $('team-voice-heard').textContent = `Heard: “${text}”`;
    if (conversing() && /^(goodbye|good bye|stop listening|end (the )?conversation|that'?s all)[.!]?$/i.test(text)) {
      handsFree = false; voiceApi.stop().catch(() => {}); paintVoice(); announce('Conversation ended.'); return;
    }
    s.textarea.value = s.textarea.value.trim() ? `${s.textarea.value.trimEnd()} ${text}` : text;
    s.textarea.dispatchEvent(new Event('input'));
    if ((handsFree && !wasDictating) || voicePrefs.autosend !== false) s.textarea.form?.requestSubmit();
    else s.textarea.focus();
  }
  hub.onEvent(event => {
    if (event.type === 'voice') {
      const v = event.event || {};
      if (v.event === 'wake') { dictating = sessions.get(selected) || null; paintVoice('Heard the wake phrase. Listening…'); announce('Listening.'); }
      else if (v.event === 'partial') paintVoice(`Hearing: ${v.text || ''}`);
      else if (v.event === 'utterance') { if (v.timeout || !v.text) { dictating = null; paintVoice(); if (handsFree) listenWake(); } else deliverUtterance(String(v.text).trim()); }
      else if (v.event === 'speaking') speakingNow = true;
      else if (v.event === 'spoken') {
        speakingNow = false;
        // In conversation mode the reply to an answer needs no wake phrase.
        if (conversing() && answerSpoken && sessions.get(selected)) { answerSpoken = false; dictating = sessions.get(selected); paintVoice('Your turn. Listening…'); voiceApi.listen({mode: 'dictate'}).catch(() => {}); }
        else if (handsFree) listenWake();
      }
      else if (v.event === 'error') { voiceError(v.message); showError(v.message); dictating = null; paintVoice(); }
      else if (v.event === 'exit') { handsFree = false; dictating = null; paintVoice(); }
      return;
    }
    // Read finished answers aloud for the selected session.
    if (event.type === 'session_event' && event.event.kind === 'turn_end' && event.event.ok && (voicePrefs.read || conversing()) && event.event.session === selected && event.event.text) {
      answerSpoken = conversing();
      voiceApi.stop().catch(() => {}).then(() => voiceApi.speak({text: event.event.text, voice: voicePrefs.voice})).catch(error => showError(error));
    }
  });
  $('team-voice-open').addEventListener('click', () => attempt(async () => {
    voiceBack = document.activeElement; voiceError('');
    $('team-voice-wake').value = voicePrefs.wake || 'hey overkill';
    $('team-voice-read').checked = !!voicePrefs.read; $('team-voice-autosend').checked = voicePrefs.autosend !== false; $('team-voice-converse').checked = voicePrefs.converse === true;
    $('team-voice').showModal(); paintVoice(); $('team-voice-toggle').focus();
    try {
      const st = await voiceApi.start();
      const names = await voiceApi.voices().catch(() => st?.voices || []);
      $('team-voice-voice').replaceChildren(el('option', {value: '', text: 'System default'}), ...(names || []).map(n => el('option', {value: n, text: n})));
      $('team-voice-voice').value = voicePrefs.voice || '';
      if (st && st.available === false) voiceError(st.lastError || 'Voice input is not available on this computer.');
    } catch (error) { voiceError(error); }
  }));
  // Hands-free survives a window reload: read the helper's state once.
  voiceApi.state().then(st => { if (st?.listening && st.mode === 'wake') { handsFree = true; paintVoice(); } }).catch(() => {});
  const closeVoice = () => { $('team-voice').close(); (voiceBack?.isConnected ? voiceBack : $('team-voice-open')).focus(); };
  $('team-voice-close').addEventListener('click', closeVoice);
  $('team-voice').addEventListener('cancel', event => { event.preventDefault(); closeVoice(); });
  for (const [id, key, prop] of [['team-voice-read', 'read', 'checked'], ['team-voice-autosend', 'autosend', 'checked'], ['team-voice-converse', 'converse', 'checked'], ['team-voice-voice', 'voice', 'value'], ['team-voice-wake', 'wake', 'value']]) {
    $(id).addEventListener('change', () => { voicePrefs[key] = $(id)[prop]; saveVoicePrefs(); });
  }
  $('team-voice-toggle').addEventListener('click', async () => {
    try {
      voiceError('');
      if (handsFree) { handsFree = false; dictating = null; await voiceApi.stop(); paintVoice(); announce('Hands-free is off.'); return; }
      if (!selected) { voiceError('Select a session first; hands-free talks to the selected session.'); return; }
      await voiceApi.start();
      await voiceApi.listen({mode: 'wake', wake: voicePrefs.wake || 'hey overkill'});
      handsFree = true; paintVoice(); announce('Hands-free is on.');
    } catch (error) { handsFree = false; paintVoice(); voiceError(error); }
  });

  // ------------------------------------------------------------- runtimes --
  let rtList = [], editingRt = '', rtBack = null;
  const RT_LABEL = {'ssh': 'SSH', 'docker-exec': 'Container', 'docker-run': 'Fresh container'};
  const rtError = m => { $('team-runtimes-error').textContent = m ? clean(m) : ''; $('team-runtimes-error').hidden = !m; };
  function syncRtType() { const type = $('team-rt-type').value; for (const node of document.querySelectorAll('#team-runtimes-form [data-rt]')) node.hidden = node.dataset.rt !== type; }
  function editRt(r) {
    editingRt = r?.name || '';
    $('team-rt-name').value = r?.name || ''; $('team-rt-type').value = r?.type || 'ssh';
    for (const key of ['host', 'port', 'container', 'image', 'path', 'cli']) $(`team-rt-${key}`).value = r?.[key] ?? '';
    $('team-runtimes-form-title').textContent = r ? `Edit ${r.name}` : 'New runtime';
    $('team-runtimes-new').hidden = !r; rtError(''); syncRtType();
  }
  const rtWhere = r => r.type === 'ssh' ? `${r.host}${r.port ? `:${r.port}` : ''}` : r.type === 'docker-exec' ? r.container : r.image;
  function renderRuntimes(list) {
    rtList = list || rtList;
    const usable = accounts.filter(a => a.role !== 'reviewer');
    $('team-runtimes-list').replaceChildren(...(rtList.length ? rtList.map(r => {
      const pick = el('select', {'aria-label': `Account to run on ${r.name}`}, ...usable.map(a => el('option', {value: a.name, text: a.name})));
      return el('li', {'data-name': r.name},
        el('div', {class: 'schedule-main'}, el('p', {class: 'schedule-prompt', text: r.name}), el('p', {class: 'schedule-meta', text: `${RT_LABEL[r.type]} · ${rtWhere(r)}${r.path ? ` · ${r.path}` : ''}${r.cli ? ` · ${r.cli}` : ''}`})),
        el('div', {class: 'schedule-actions'}, pick,
          button('Test', 'subtle', () => attempt(async () => {
            $('team-runtimes-status').textContent = `Checking ${r.name}…`;
            const res = await hub.testRuntime({runtime: r.name, account: pick.value});
            $('team-runtimes-status').textContent = `${res.ok ? '✓' : '✗'} ${r.name}: ${res.detail}`;
          }), {'aria-label': `Test ${r.name}`}),
          button('Start', 'subtle', () => attempt(async () => {
            if (!folder) throw new Error('Choose a workspace first.');
            const info = await hub.start({name: pick.value, runtime: r.name}); $('team-runtimes').close(); ensureSession(info); select(info.id, true); announce(`Started ${pick.value} on ${r.name}.`);
          }), {'aria-label': `Start a session on ${r.name}`}),
          button('Edit', 'subtle', () => editRt(r), {'aria-label': `Edit ${r.name}`}),
          button('Delete', 'subtle', () => attempt(async () => { renderRuntimes(await hub.removeRuntime(r.name)); if (editingRt === r.name) editRt(null); }), {'aria-label': `Delete ${r.name}`})));
    }) : [el('li', {class: 'side-empty', text: 'No runtimes yet. Sessions run on this computer.'})]));
  }
  $('team-rt-type').addEventListener('change', syncRtType);
  $('team-runtimes-open').addEventListener('click', () => attempt(async () => {
    rtBack = document.activeElement; $('team-runtimes-status').textContent = '';
    renderRuntimes(await hub.runtimes()); editRt(null);
    $('team-runtimes').showModal(); $('team-rt-name').focus();
  }));
  const closeRt = () => { $('team-runtimes').close(); (rtBack?.isConnected ? rtBack : $('team-runtimes-open')).focus(); };
  $('team-runtimes-close').addEventListener('click', closeRt);
  $('team-runtimes').addEventListener('cancel', event => { event.preventDefault(); closeRt(); });
  $('team-runtimes-new').addEventListener('click', () => editRt(null));
  $('team-runtimes-form').addEventListener('submit', async event => {
    event.preventDefault();
    const input = {name: $('team-rt-name').value.trim(), type: $('team-rt-type').value, previous: editingRt || undefined};
    for (const key of ['host', 'port', 'container', 'image', 'path', 'cli']) if (!$(`team-rt-${key}`).hidden) input[key] = $(`team-rt-${key}`).value.trim();
    try { renderRuntimes(await hub.saveRuntime(input)); announce(`Saved ${input.name}.`); editRt(null); } catch (error) { rtError(error); }
  });

  // ----------------------------------------------------------------- bots --
  let botList = [], editingBot = '', botsBack = null;
  const botError = m => { $('team-bots-error').textContent = m ? clean(m) : ''; $('team-bots-error').hidden = !m; };
  function editBot(b) {
    editingBot = b?.name || '';
    $('team-bot-name').value = b?.name || ''; $('team-bot-model').value = b?.model || ''; $('team-bot-effort').value = b?.effort || ''; $('team-bot-persona').value = b?.persona || '';
    $('team-bot-account').value = b?.account || $('team-bot-account').value;
    $('team-bots-form-title').textContent = b ? `Edit ${b.name}` : 'New bot';
    $('team-bots-new').hidden = !b; botError('');
    (b ? $('team-bot-persona') : $('team-bot-name')).focus();
  }
  function renderBots(list) {
    botList = list || botList;
    $('team-bots-list').replaceChildren(...(botList.length ? botList.map(b => el('li', {'data-name': b.name},
      el('div', {class: 'schedule-main'}, el('p', {class: 'schedule-prompt', text: b.name}), el('p', {class: 'schedule-meta', text: `on ${b.account}${b.model ? ` · ${b.model}` : ''}${b.effort ? ` · ${b.effort}` : ''}`}), el('p', {class: 'schedule-result', text: (b.persona || 'No persona').replace(/\s+/g, ' ').slice(0, 160)})),
      el('div', {class: 'schedule-actions'},
        button('Start', 'subtle', () => attempt(async () => { if (!folder) throw new Error('Choose a workspace first.'); const info = await hub.startBot({bot: b.name}); $('team-bots').close(); ensureSession(info); select(info.id, true); announce(`${b.name} started.`); }), {'aria-label': `Start a session with ${b.name}`}),
        button('Edit', 'subtle', () => editBot(b), {'aria-label': `Edit ${b.name}`}),
        button('Delete', 'subtle', () => attempt(async () => { if (!(await confirmDialog({title: `Delete ${b.name}?`, body: 'Its saved notes and journal stay on this computer.', ok: 'Delete'}))) return; renderBots(await hub.removeBot(b.name)); if (editingBot === b.name) editBot(null); }), {'aria-label': `Delete ${b.name}`}))))
      : [el('li', {class: 'side-empty', text: 'No bots yet. Make one below.'})]));
  }
  $('team-bots-open').addEventListener('click', () => attempt(async () => {
    botsBack = document.activeElement;
    $('team-bot-account').replaceChildren(...accounts.map(a => el('option', {value: a.name, text: `${a.name} · ${PROVIDER[a.provider]}`})));
    renderBots(await hub.bots());
    editBot(null);
    $('team-bots').showModal(); $('team-bot-name').focus();
  }));
  const closeBots = () => { $('team-bots').close(); (botsBack?.isConnected ? botsBack : $('team-bots-open')).focus(); };
  $('team-bots-close').addEventListener('click', closeBots);
  $('team-bots').addEventListener('cancel', event => { event.preventDefault(); closeBots(); });
  $('team-bots-new').addEventListener('click', () => editBot(null));
  $('team-bots-form').addEventListener('submit', async event => {
    event.preventDefault();
    try {
      renderBots(await hub.saveBot({name: $('team-bot-name').value.trim(), account: $('team-bot-account').value, model: $('team-bot-model').value.trim(), effort: $('team-bot-effort').value, persona: $('team-bot-persona').value, previous: editingBot || undefined}));
      announce(`Saved ${$('team-bot-name').value.trim()}.`); editBot(null);
    } catch (error) { botError(error); }
  });

  // --------------------------------------------------------------- skills --
  let skillFor = null, skillBack = null;
  const skillError = m => { $('team-skill-error').textContent = m ? clean(m) : ''; $('team-skill-error').hidden = !m; };
  async function openSkill(s) {
    skillFor = s; skillBack = document.activeElement; skillError('');
    $('team-skill-name').value = ''; $('team-skill-content').value = 'Writing the skill from this session…';
    $('team-skill-save').disabled = true;
    $('team-skill').showModal(); $('team-skill-content').focus();
    try {
      const d = await hub.draftSkill(s.info.id);
      $('team-skill-name').value = d.name; $('team-skill-content').value = d.content; $('team-skill-save').disabled = false;
      $('team-skill-name').focus();
    } catch (error) { $('team-skill-content').value = ''; skillError(error); }
  }
  const closeSkill = () => { $('team-skill').close(); (skillBack?.isConnected ? skillBack : skillFor?.textarea)?.focus(); };
  $('team-skill-close').addEventListener('click', closeSkill);
  $('team-skill').addEventListener('cancel', event => { event.preventDefault(); closeSkill(); });
  $('team-restart-resume').addEventListener('change', () => attempt(async () => { const r = await hub.setRestartResume($('team-restart-resume').value); announce({auto: 'After a restart, autopilot, full-access and team sessions carry on by themselves.', always: 'After a restart, every session carries on by itself.', never: 'After a restart, sessions wait for you.'}[r.restartResume]); }));
  $('team-auto-resume').addEventListener('change', () => attempt(async () => { await hub.setAutoResume($('team-auto-resume').checked); announce($('team-auto-resume').checked ? 'Sessions will carry on when a usage limit resets.' : 'Automatic resume is off.'); }));
  $('team-skill-auto').addEventListener('change', () => attempt(() => hub.setAutoSkills($('team-skill-auto').checked)));
  $('team-skill-save').addEventListener('click', async () => {
    const input = {name: $('team-skill-name').value.trim(), content: $('team-skill-content').value, scope: $('team-skill-scope').value, session: skillFor?.info.id};
    try { await hub.saveSkill(input); closeSkill(); announce(`Saved the ${input.name} skill.`); }
    catch (error) {
      if (/already exists/.test(String(error.message)) && await confirmDialog({title: `Replace ${input.name}?`, body: 'A skill with this name already exists. Replace it with this one?', ok: 'Replace'})) {
        try { await hub.saveSkill({...input, overwrite: true}); closeSkill(); announce(`Replaced the ${input.name} skill.`); } catch (e) { skillError(e); }
      } else skillError(error);
    }
  });
  hub.onEvent(event => {
    if (event.type !== 'skill_suggestion') return;
    const s = sessions.get(event.session);
    if (!s) return;
    const note = el('div', {class: 'entry info skill-suggest', role: 'status'}, el('span', {text: `That took ${event.tools} tool calls. Save it as a skill so next time is faster?`}),
      button('Save as skill', 'subtle', () => { note.remove(); openSkill(s); }), button('No thanks', 'subtle', () => note.remove()));
    s.log.append(note);
  });

  // --------------------------------------------------------------- import --
  let importBack = null, importScan = null;
  async function paintImport() {
    importScan = await window.overkill.importer.scan();
    const sources = (importScan.sources || []).filter(src => src.items?.length);
    $('team-import-list').replaceChildren(...(sources.length ? sources.map(src => el('section', {class: 'ext-group'}, el('h3', {text: `${src.label} · ${src.root}`}),
      el('ul', {class: 'mem-list'}, ...src.items.map(item => {
        const id = `imp-${item.id}`.replace(/[^\w-]/g, '-');
        const box = el('input', {type: 'checkbox', id, 'data-item': item.id, disabled: !!item.conflict}); box.checked = !item.conflict;
        return el('li', {}, box, el('label', {for: id, class: 'mem-main'}, el('p', {class: 'mem-title', text: `${item.kind}: ${item.title}`}), el('p', {class: 'mem-meta', text: `${item.conflict ? 'Already there · ' : ''}→ ${item.target} · ${(item.preview || '').replace(/\s+/g, ' ').slice(0, 140)}`})));
      }))))
      : [el('p', {class: 'side-empty', text: 'Nothing found from Hermes, OpenClaw, Claude Code, Codex or Cursor on this computer.'})]));
    $('team-import-apply').disabled = !sources.length;
  }
  $('team-memory-import').addEventListener('click', () => { $('team-memory').close(); openImport(); });
  $('team-import-close').addEventListener('click', () => { $('team-import').close(); importBack?.focus?.(); });
  $('team-import').addEventListener('cancel', event => { event.preventDefault(); $('team-import').close(); importBack?.focus?.(); });
  $('team-import-apply').addEventListener('click', async () => {
    const items = [...$('team-import-list').querySelectorAll('input[data-item]:checked')].map(b => b.dataset.item);
    if (!items.length) { $('team-import-status').textContent = 'Pick something to import.'; return; }
    try {
      const r = await window.overkill.importer.apply({items});
      $('team-import-status').textContent = `Imported ${r.imported.length}${r.skipped.length ? `, skipped ${r.skipped.length}` : ''}.`;
      announce($('team-import-status').textContent);
      await paintImport();
    } catch (error) { $('team-import-error').textContent = clean(error); $('team-import-error').hidden = false; }
  });
  async function openImport() {
    importBack = document.activeElement; $('team-import-error').hidden = true; $('team-import-status').textContent = '';
    $('team-import').showModal();
    $('team-import-list').replaceChildren(el('p', {class: 'side-empty', text: 'Looking…'}));
    try { await paintImport(); } catch (error) { $('team-import-error').textContent = clean(error); $('team-import-error').hidden = false; }
    $('team-import-apply').focus();
  }

  // ------------------------------------------------------------- gateways --
  const gateways = window.overkill.gateways;
  let gwChannels = [], gwState = null, gwBack = null;
  function paintGatewayStatus(state) {
    gwState = state;
    $('team-gateways-dot').hidden = !state?.running;
    $('team-gateways-open').setAttribute('aria-label', state?.running ? 'Gateways, running' : 'Gateways');
    if (!$('team-gateways').open) return;
    $('team-gw-state').textContent = state.running ? `Running · ${state.chats} chat${state.chats === 1 ? '' : 's'} this run` : 'Stopped';
    $('team-gw-state').dataset.running = String(state.running);
    $('team-gw-toggle').textContent = state.running ? 'Stop gateways' : 'Start gateways';
    $('team-gw-toggle').classList.toggle('accent', !state.running);
    const log = $('team-gw-log'); const atEnd = log.scrollTop + log.clientHeight >= log.scrollHeight - 4;
    log.textContent = state.log || 'Nothing yet.'; if (atEnd) log.scrollTop = log.scrollHeight;
    const label = {in: 'In', out: 'Reply', error: 'Failed'};
    $('team-gw-traffic').replaceChildren(...(state.traffic.length ? state.traffic.slice().reverse().slice(0, 30).map(t => el('li', {'data-dir': t.dir},
      el('span', {class: 'gw-when', text: new Date(t.at).toLocaleTimeString()}), el('strong', {text: label[t.dir] || t.dir}), el('span', {class: 'gw-chat', text: t.chat}), el('span', {class: 'gw-text', text: t.text}))) : [el('li', {class: 'side-empty', text: 'No messages yet.'})]));
  }
  function renderGatewayForm(state) {
    const pick = $('team-gw-account');
    const options = accounts.filter(a => a.role !== 'reviewer').map(a => el('option', {value: a.name, text: `${a.name} · ${PROVIDER[a.provider]}`}));
    pick.replaceChildren(el('option', {value: '', text: 'Choose an account…'}), ...options);
    pick.value = state.account || '';
    $('team-gw-workspace').value = state.workspace || '';
    const vision = state.vision || {};
    $('team-gw-vision-key').value = '';
    $('team-gw-vision-key').placeholder = vision.configured ? 'Saved — type to replace' : 'sk-ant-… (optional)';
    $('team-gw-vision-model').value = vision.model || '';
    $('team-gw-vision-clear').hidden = !vision.configured;
    $('team-gw-vision-state').textContent = vision.configured ? 'Photos sent to the bots are described to the agent.' : 'No key: the bots tell senders they cannot see photos.';
    $('team-gw-approve-channel').replaceChildren(...gwChannels.map(c => el('option', {value: c.name, text: c.label})));
    $('team-gw-channels').replaceChildren(...gwChannels.map(c => {
      const st = state.channels[c.name], id = f => `gw-${c.name}-${f}`;
      const on = el('input', {type: 'checkbox', id: id('enabled'), 'data-channel': c.name, 'data-role': 'enabled'}); on.checked = st.enabled;
      const rows = c.fields.map(f => {
        if (f.type === 'bool') {
          const box = el('input', {type: 'checkbox', id: id(f.key), 'data-channel': c.name, 'data-key': f.key}); box.checked = !!st.values[f.key];
          return el('label', {class: 'gw-bool', for: id(f.key)}, box, el('span', {text: f.label}));
        }
        if (f.type === 'select') {
          const select = el('select', {id: id(f.key), 'data-channel': c.name, 'data-key': f.key}, ...f.options.map(o => el('option', {value: o, text: f.labels?.[o] || (o === 'tls' ? 'TLS' : o === 'starttls' ? 'STARTTLS' : o)})));
          select.value = st.values[f.key] || f.value;
          return el('div', {class: 'gw-field'}, el('label', {for: id(f.key), text: f.label}), select);
        }
        const input = f.type === 'number'
          ? el('input', {type: 'number', id: id(f.key), 'data-channel': c.name, 'data-key': f.key, min: String(f.min ?? 0), max: String(f.max ?? 1e9), step: '1', placeholder: String(f.value ?? '')})
          : el('input', {type: f.secret ? 'password' : 'text', id: id(f.key), 'data-channel': c.name, 'data-key': f.key, autocomplete: 'off', maxlength: '4000', placeholder: f.secret && st.values[f.key] ? 'Saved — type to replace' : (f.help || '')});
        if (!f.secret) input.value = st.values[f.key] ?? '';
        return el('div', {class: 'gw-field'}, el('label', {for: id(f.key), text: f.label + (f.required || f.requiredIf ? '' : ' (optional)')}), input);
      });
      // WhatsApp's personal-number backend pairs once by scanning a QR code.
      if (c.pair) rows.push(el('div', {class: 'gw-pair'}, el('div', {class: 'mem-bar'},
        button('Pair a phone', '', () => pairPhone(c), {id: `gw-${c.name}-pair`, title: 'Runs overkill whatsapp pair and shows its QR code here'}),
        button('Stop pairing', 'subtle', () => attempt(() => window.overkillTeam.whatsappPairStop()), {id: `gw-${c.name}-pair-stop`, hidden: true}),
        el('span', {class: 'dialog-help', id: `gw-${c.name}-pair-state`, role: 'status'})), el('pre', {class: 'gw-qr', id: `gw-${c.name}-qr`, hidden: true, 'aria-label': 'WhatsApp pairing QR code'})));
      return el('fieldset', {class: 'gw-channel', 'data-enabled': String(st.enabled)},
        el('legend', {}, on, el('label', {for: id('enabled'), text: ` ${c.label}`}), el('span', {class: 'gw-ready', text: st.ready ? '' : ' · needs setup'})),
        c.help ? el('p', {class: 'dialog-help', text: c.help}) : '', el('div', {class: 'gw-fields'}, ...rows));
    }));
  }
  function gatewayInput() {
    const channels = {};
    for (const c of gwChannels) {
      const values = {};
      for (const input of $('team-gw-channels').querySelectorAll(`[data-channel="${c.name}"][data-key]`)) values[input.dataset.key] = input.type === 'checkbox' ? input.checked : input.value;
      channels[c.name] = {enabled: $(`gw-${c.name}-enabled`).checked, values};
    }
    return {account: $('team-gw-account').value, workspace: $('team-gw-workspace').value, channels, vision: {api_key: $('team-gw-vision-key').value, model: $('team-gw-vision-model').value}};
  }
  // Deny drops the sender's code and blocks them: the bots ignore them until unblocked.
  const denySender = r => attempt(async () => {
    if (!(await confirmDialog({title: `Block ${r.id}?`, body: `The ${r.channel} bot will ignore them and send no more pairing codes until you unblock them here.`, ok: 'Block'}))) return;
    await gateways.deny({channel: r.channel, id: r.id}); announce(`Blocked ${r.id} on ${r.channel}.`); renderPairing();
  });
  async function renderPairing() {
    try {
      const p = await gateways.pairing();
      const items = [
        ...p.pending.map(r => el('li', {'data-kind': 'pending'}, el('strong', {text: 'Waiting'}), el('span', {class: 'gw-chat', text: `${r.channel} · ${r.id}`}), el('span', {class: 'gw-text', text: `code ${r.code}`}),
          button('Approve', 'subtle', () => attempt(async () => { await gateways.approve({channel: r.channel, code: r.code}); announce(`Approved ${r.id} on ${r.channel}.`); renderPairing(); }), {'aria-label': `Approve ${r.id} on ${r.channel}`}),
          button('Deny', 'subtle', () => denySender(r), {'aria-label': `Deny ${r.id} on ${r.channel}`}))),
        ...p.known.map(r => el('li', {'data-kind': 'known'}, el('strong', {text: 'Allowed'}), el('span', {class: 'gw-chat', text: `${r.channel} · ${r.id}`}), el('span', {class: 'gw-text', text: r.added_by ? `by ${r.added_by}` : ''}),
          button('Remove', 'subtle', () => attempt(async () => { if (!(await confirmDialog({title: `Remove ${r.id}?`, body: `They will need a new pairing code to message the ${r.channel} bot.`, ok: 'Remove'}))) return; await gateways.remove({channel: r.channel, id: r.id}); announce('Removed.'); renderPairing(); }), {'aria-label': `Remove ${r.id} from ${r.channel}`}),
          button('Block', 'subtle', () => denySender(r), {'aria-label': `Block ${r.id} on ${r.channel}`}))),
        ...(p.blocked || []).map(r => el('li', {'data-kind': 'blocked'}, el('strong', {text: 'Blocked'}), el('span', {class: 'gw-chat', text: `${r.channel} · ${r.id}`}), el('span', {class: 'gw-text', text: r.added_by ? `by ${r.added_by}` : ''}),
          button('Unblock', 'subtle', () => attempt(async () => { await gateways.unblock({channel: r.channel, id: r.id}); announce(`Unblocked ${r.id}. They get a new code next time they message.`); renderPairing(); }), {'aria-label': `Unblock ${r.id} on ${r.channel}`}))),
      ];
      $('team-gw-pairing').replaceChildren(...(items.length ? items : [el('li', {class: 'side-empty', text: 'No pairing requests, approved or blocked senders yet.'})]));
    } catch (error) { $('team-gw-pairing').replaceChildren(el('li', {class: 'side-empty', text: `Could not read pairing: ${clean(error)}`})); }
  }
  const gwError = message => { $('team-gw-error').textContent = message; $('team-gw-error').hidden = !message; };
  async function openGateways() {
    gwBack = document.activeElement;
    gwChannels = await gateways.channels();
    const state = await gateways.state();
    if (!state.workspace && folder) state.workspace = folder;
    renderGatewayForm(state);
    gwError('');
    $('team-gateways').showModal();
    paintGatewayStatus(state);
    renderPairing();
    $('team-gw-account').focus();
  }
  const closeGateways = () => { $('team-gateways').close(); (gwBack?.isConnected ? gwBack : $('team-gateways-open')).focus(); };
  $('team-gateways-open').addEventListener('click', () => attempt(openGateways));
  $('team-gateways-close').addEventListener('click', closeGateways);
  $('team-gateways').addEventListener('cancel', event => { event.preventDefault(); closeGateways(); });
  $('team-gw-use-folder').addEventListener('click', () => { if (folder) $('team-gw-workspace').value = folder; else gwError('Choose a workspace in the sidebar first.'); });
  $('team-gw-pair-refresh').addEventListener('click', renderPairing);
  $('team-gw-vision-clear').addEventListener('click', () => attempt(async () => { const state = await gateways.save({vision: {clear: true}}); renderGatewayForm(state); paintGatewayStatus(state); announce('Photo key removed.'); }));
  $('team-gw-form').addEventListener('submit', async event => {
    event.preventDefault();
    try { const state = await gateways.save(gatewayInput()); renderGatewayForm(state); paintGatewayStatus(state); gwError(''); announce(gwState?.running ? 'Saved. Restart the gateways to use the new settings.' : 'Gateway settings saved.'); }
    catch (error) { gwError(clean(error)); }
  });
  $('team-gw-approve').addEventListener('submit', async event => {
    event.preventDefault();
    try { await gateways.approve({channel: $('team-gw-approve-channel').value, code: $('team-gw-approve-code').value}); $('team-gw-approve-code').value = ''; announce('Sender approved.'); renderPairing(); gwError(''); }
    catch (error) { gwError(clean(error)); }
  });
  $('team-gw-toggle').addEventListener('click', async () => {
    const btn = $('team-gw-toggle'); btn.disabled = true;
    try {
      if (gwState?.running) { paintGatewayStatus(await gateways.stop()); announce('Gateways stopped.'); }
      else { const saved = await gateways.save(gatewayInput()); renderGatewayForm(saved); paintGatewayStatus(await gateways.start()); announce('Gateways started.'); }
      gwError('');
    } catch (error) { gwError(clean(error)); }
    finally { btn.disabled = false; }
  });
  async function pairPhone(c) {
    try {
      gwError('');
      const state = await gateways.save(gatewayInput()); renderGatewayForm(state); paintGatewayStatus(state);
      await window.overkillTeam.whatsappPair();
      $(`gw-${c.name}-pair-state`).textContent = 'Starting… open WhatsApp → Settings → Linked devices → Link a device.';
      $(`gw-${c.name}-pair-stop`).hidden = false;
    } catch (error) { gwError(clean(error)); }
  }
  let gwTimer = null;
  hub.onEvent(event => {
    if (event.type !== 'gateway') return;
    if (event.kind === 'whatsapp_pair') {
      const qr = $('gw-whatsapp-qr'), state = $('gw-whatsapp-pair-state'), stop = $('gw-whatsapp-pair-stop');
      if (!qr) return;
      qr.hidden = !event.text; qr.textContent = event.text || '';
      if (event.done) { stop.hidden = true; state.textContent = event.ok ? 'Paired. Start the gateways to use WhatsApp.' : event.error || 'Pairing stopped.'; if (event.ok) announce('WhatsApp paired.'); }
      else state.textContent = 'Scan the code with WhatsApp. It refreshes every 20 seconds.';
      return;
    }
    clearTimeout(gwTimer);
    gwTimer = setTimeout(() => gateways.state().then(paintGatewayStatus).catch(() => {}), 150);
  });
  gateways.state().then(paintGatewayStatus).catch(() => {});

  // ------------------------------------------------------------ worktrees --
  async function showWorktree(s) {
    const back = document.activeElement, dialog = $('team-worktree');
    const paint = async () => {
      const st = await hub.worktreeStatus(s.info.id);
      $('team-worktree-title').textContent = `Worktree · ${s.info.account}`;
      $('team-worktree-facts').replaceChildren(...[
        ['Branch', st.branch], ['Started from', st.from], ['Folder', st.path],
        ['Uncommitted', st.exists ? `${st.dirty} file${st.dirty === 1 ? '' : 's'}` : 'folder is gone'],
        ['Commits', `${st.ahead} ahead of where it started`],
      ].flatMap(([k, v]) => [el('dt', {text: k}), el('dd', {text: v})]));
      const upToDate = !st.dirty && (!st.ahead || st.merged);
      $('team-worktree-merge').textContent = upToDate && st.merged ? `Merged into ${st.target}` : `Merge into ${st.target || 'main checkout'}`;
      $('team-worktree-merge').disabled = !st.exists || upToDate;
      $('team-worktree-help').textContent = st.dirty
        ? 'Merging commits the uncommitted files on this branch first, then merges it into the main checkout. Nothing is pushed.'
        : 'Merging brings this branch into the branch checked out in the main workspace. Nothing is pushed.';
      return st;
    };
    try { await paint(); } catch (error) { showError(error); return; }
    const finish = () => { dialog.close(); (back?.isConnected ? back : $('team-panels')).focus(); };
    $('team-worktree-close').onclick = finish;
    dialog.oncancel = event => { event.preventDefault(); finish(); };
    $('team-worktree-open').onclick = () => attempt(() => hub.reveal(s.info.id));
    $('team-worktree-copy').onclick = () => attempt(async () => { await window.overkill.copyText(s.info.worktree.branch); announce('Branch name copied.'); });
    $('team-worktree-merge').onclick = async () => {
      const mergeButton = $('team-worktree-merge');
      mergeButton.disabled = true; mergeButton.textContent = 'Merging…'; mergeButton.dataset.busy = 'true';
      try {
        if (s.info.status === 'running') throw new Error('Wait for the answer to finish (or stop it) before merging.');
        const r = await hub.worktreeMerge(s.info.id);
        $('team-worktree-error').hidden = true;
        announce(`Merged ${s.info.worktree.branch} into ${r.into}.`); await paint();
      } catch (error) { $('team-worktree-error').textContent = clean(error); $('team-worktree-error').hidden = false; await paint().catch(() => {}); }
      delete mergeButton.dataset.busy;
    };
    $('team-worktree-remove').onclick = async () => {
      const st = await hub.worktreeStatus(s.info.id).catch(() => null);
      const lose = st?.dirty ? ` Its ${st.dirty} uncommitted file${st.dirty === 1 ? '' : 's'} will be lost.` : '';
      const keep = st?.ahead ? ' The branch stays if it has commits that are not merged.' : '';
      dialog.close();
      if (!(await confirmDialog({title: 'Remove this worktree?', body: `This ends the session and deletes the folder ${st?.path || ''}.${lose}${keep}`, ok: 'Remove'}))) { dialog.showModal(); return; }
      await attempt(async () => {
        const r = await hub.worktreeRemove({session: s.info.id, force: !!st?.dirty});
        s.panel.remove(); sessions.delete(s.info.id); if (selected === s.info.id) selected = null; renderTabs();
        const account = accounts.find(a => a.name === s.info.account); if (account) renderAccountActions(account);
        announce(r.keptBranch ? `Worktree removed. Branch ${r.keptBranch} is kept.` : 'Worktree and its branch removed.');
      });
    };
    $('team-worktree-error').hidden = true;
    dialog.showModal();
    $('team-worktree-close').focus();
  }

  // ---------------------------------------------------------- MCP servers --
  const MCP_GOOD = /^(connected|ready|running|starting|pending|configured)$/i;
  function renderMcp(s, servers) {
    s.mcpServers = servers || [];
    s.mcpChip.hidden = !s.mcpServers.length;
    const bad = s.mcpServers.filter(m => !MCP_GOOD.test(m.status)).length;
    s.mcpChip.replaceChildren(el('span', {class: 'chip-dot', 'aria-hidden': 'true'}), el('span', {text: `MCP ${s.mcpServers.length}`}));
    s.mcpChip.dataset.state = bad ? 'warn' : 'ok';
    s.mcpChip.setAttribute('aria-label', `${s.mcpServers.length} MCP server${s.mcpServers.length === 1 ? '' : 's'}${bad ? `, ${bad} not connected` : ''}. Show details.`);
  }
  function showMcp(s) {
    $('team-info-title').textContent = `MCP servers · ${s.info.account}`;
    $('team-info-help').textContent = s.info.provider === 'claude'
      ? 'Servers Claude Code loaded for this session. Add or remove them with `claude mcp` or your settings files.'
      : 'Servers Codex loaded for this session. Configure them with `codex mcp` or config.toml.';
    $('team-info-list').replaceChildren(...[...s.mcpServers].sort((a, b) => MCP_GOOD.test(b.status) - MCP_GOOD.test(a.status)).map(m => el('li', {'data-state': MCP_GOOD.test(m.status) ? 'ok' : 'warn'},
      el('span', {class: 'chip-dot', 'aria-hidden': 'true'}), el('span', {class: 'info-name', text: m.name}),
      el('span', {class: 'info-meta', text: [m.status, m.tools ? `${m.tools} tools` : '', m.auth && m.auth !== 'unsupported' && m.auth !== 'unknown' ? `auth: ${m.auth}` : ''].filter(Boolean).join(' · ')}))));
    const back = document.activeElement;
    $('team-info-close').onclick = () => { $('team-info').close(); (back?.isConnected ? back : s.textarea).focus(); };
    $('team-info').showModal();
    $('team-info-close').focus();
  }

  // ------------------------------------------------------------ terminal --
  // Commands run in the workspace through the main process (PowerShell on
  // Windows, $SHELL elsewhere). Each run is a tab; Enter in the input sends
  // stdin to a running command, or starts a new one when none is selected.
  const term = window.overkill.terminal;
  const termPane = $('team-terminal'), termOut = $('team-terminal-output'), termInput = $('team-terminal-input');
  const runs = new Map(), termHistory = [];
  let termSelected = null, termHistoryAt = -1;
  const LOCAL_URL = /\bhttps?:\/\/(?:localhost|127\.0\.0\.1|\[::1\]|0\.0\.0\.0)(?::\d{2,5})?(?:\/[^\s'"<>)]*)?/gi;
  const shortCommand = text => text.length > 28 ? `${text.slice(0, 27)}…` : text;
  function setTerminalOpen(open) {
    termPane.hidden = !open;
    $('team-terminal-toggle').setAttribute('aria-pressed', String(open));
    if (open) termInput.focus();
  }
  function lastLocalUrl(run) {
    const found = (run?.output || '').match(LOCAL_URL);
    return found ? found[found.length - 1].replace('0.0.0.0', 'localhost').replace(/[.,;:]+$/, '') : '';
  }
  function renderTerminalTabs() {
    $('team-terminal-tabs').replaceChildren(...[...runs.values()].map(run => {
      const state = run.running ? 'running' : run.code === 0 ? 'ok' : run.stopped ? 'stopped' : 'failed';
      const tab = el('button', {type: 'button', role: 'tab', class: 'terminal-tab', 'data-state': state, 'aria-selected': String(run.id === termSelected), tabIndex: run.id === termSelected ? 0 : -1, title: run.command,
        'aria-label': `${run.command}, ${run.running ? 'running' : run.code === 0 ? 'finished' : run.stopped ? 'stopped' : `exited with ${run.code}`}`},
        el('span', {class: 'chip-dot', 'aria-hidden': 'true'}), el('span', {text: shortCommand(run.command)}));
      tab.addEventListener('click', () => selectRun(run.id));
      return tab;
    }));
    const run = runs.get(termSelected);
    $('team-terminal-stop').disabled = !run?.running;
    $('team-terminal-remove').disabled = !run;
    $('team-terminal-send').disabled = !run?.output;
    const url = lastLocalUrl(run);
    $('team-terminal-open-url').hidden = !url;
    $('team-terminal-open-url').textContent = url ? `Open ${url.replace(/^https?:\/\//, '')}` : '';
    $('team-terminal-open-url').dataset.url = url;
    termInput.placeholder = run?.running ? `Send input to “${shortCommand(run.command)}” — or press + for a new command` : 'Run a command in the workspace, e.g. npm test';
    $('team-terminal-run').textContent = run?.running ? 'Send' : 'Run';
    document.querySelector('.terminal-prompt').textContent = run?.running ? 'stdin >' : '>';
    $('team-terminal-input').setAttribute('aria-label', run?.running ? `Input for ${run.command}` : 'Command');
  }
  function paintRun() {
    const run = runs.get(termSelected);
    termOut.textContent = run ? `> ${run.command}\n${run.output}${run.running ? '' : `\n[${run.error || (run.code === 0 ? 'done' : run.stopped ? 'stopped' : `exit ${run.code}`)}${run.ms != null ? ` · ${(run.ms / 1000).toFixed(1)}s` : ''}]`}` : '';
    termOut.scrollTop = termOut.scrollHeight;
  }
  function selectRun(id) { termSelected = id; renderTerminalTabs(); paintRun(); }
  term.onEvent(event => {
    if (event.type === 'start') {
      runs.set(event.id, {...event, output: ''});
      selectRun(event.id);
      return;
    }
    const run = runs.get(event.id);
    if (!run) return;
    if (event.type === 'data') {
      run.output = (run.output + event.text).slice(-262144);
      if (event.id === termSelected) {
        const stick = termOut.scrollHeight - termOut.scrollTop - termOut.clientHeight < 40;
        termOut.append(event.text);
        if (stick) termOut.scrollTop = termOut.scrollHeight;
      }
      if (!run.urlSeen && lastLocalUrl(run)) { run.urlSeen = true; renderTerminalTabs(); }
      if (!run.hadOutput) { run.hadOutput = true; renderTerminalTabs(); }
    } else if (event.type === 'exit') {
      Object.assign(run, {running: false, code: event.code, ms: event.ms, error: event.error});
      renderTerminalTabs();
      if (event.id === termSelected) paintRun();
      $('team-terminal-status').textContent = event.error || `${shortCommand(run.command)} ${event.code === 0 ? 'finished' : run.stopped ? 'stopped' : `exited with code ${event.code}`}`;
    }
  });
  $('team-terminal-toggle').addEventListener('click', () => setTerminalOpen(termPane.hidden));
  $('team-terminal-close').addEventListener('click', () => { setTerminalOpen(false); $('team-terminal-toggle').focus(); });
  $('team-terminal-new').addEventListener('click', () => { termSelected = null; renderTerminalTabs(); paintRun(); termInput.focus(); });
  const stopRun = id => attempt(() => { const run = runs.get(id); if (run) run.stopped = true; return term.kill(id); });
  $('team-terminal-stop').addEventListener('click', () => stopRun(termSelected));
  $('team-terminal-remove').addEventListener('click', () => attempt(async () => {
    await term.remove(termSelected); runs.delete(termSelected);
    const ids = [...runs.keys()]; selectRun(ids[ids.length - 1] || null); termInput.focus();
  }));
  $('team-terminal-open-url').addEventListener('click', event => openInBrowser(event.currentTarget.dataset.url));
  $('team-terminal-send').addEventListener('click', () => attempt(async () => {
    const run = runs.get(termSelected), s = sessions.get(selected);
    if (!run) return;
    if (!s || s.info.status === 'closed') throw new Error('Start or select a session first, then send the output to it.');
    const tail = run.output.length > 12000 ? `…\n${run.output.slice(-12000)}` : run.output;
    const block = `Output of \`${run.command}\`${run.running ? ' (still running)' : run.code === 0 ? '' : ` (exit ${run.code})`}:\n\n\`\`\`\n${tail.trimEnd()}\n\`\`\`\n`;
    s.textarea.value = s.textarea.value.trim() ? `${s.textarea.value.trimEnd()}\n\n${block}` : `${block}\n`;
    s.textarea.dispatchEvent(new Event('input'));
    s.textarea.focus(); s.textarea.setSelectionRange(s.textarea.value.length, s.textarea.value.length);
    announce(`Output added to the message for ${s.info.account}.`);
  }));
  $('team-terminal-form').addEventListener('submit', event => {
    event.preventDefault();
    const text = termInput.value, run = runs.get(termSelected);
    if (!text.trim() && !run?.running) return;
    attempt(async () => {
      if (run?.running) { await term.input({id: run.id, text}); run.output += `${text}\n`; if (run.id === termSelected) termOut.append(`${text}\n`); }
      else {
        if (!folder) throw new Error('Choose a workspace first.');
        const s = sessions.get(selected);
        await term.run(s?.info.worktree && s.info.status !== 'closed' ? {command: text, session: s.info.id} : text);
        if (termHistory[termHistory.length - 1] !== text) termHistory.push(text);
      }
      termInput.value = ''; termHistoryAt = -1;
    });
  });
  termInput.addEventListener('keydown', event => {
    if ((event.key === 'ArrowUp' || event.key === 'ArrowDown') && termHistory.length && !runs.get(termSelected)?.running) {
      event.preventDefault();
      termHistoryAt = event.key === 'ArrowUp' ? (termHistoryAt < 0 ? termHistory.length - 1 : Math.max(0, termHistoryAt - 1)) : (termHistoryAt < 0 ? -1 : termHistoryAt + 1);
      if (termHistoryAt >= termHistory.length) termHistoryAt = -1;
      termInput.value = termHistoryAt < 0 ? '' : termHistory[termHistoryAt];
    } else if (event.key === 'c' && event.ctrlKey && !termInput.selectionStart && !termInput.value && runs.get(termSelected)?.running) {
      event.preventDefault(); stopRun(termSelected);
    } else if (event.key === 'Escape') { event.preventDefault(); setTerminalOpen(false); $('team-terminal-toggle').focus(); }
  });
  $('team-terminal-tabs').addEventListener('keydown', event => {
    if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
    const ids = [...runs.keys()], at = ids.indexOf(termSelected);
    const next = ids[(at + (event.key === 'ArrowRight' ? 1 : -1) + ids.length) % ids.length];
    if (next) { event.preventDefault(); selectRun(next); $('team-terminal-tabs').querySelector('[aria-selected=true]')?.focus(); }
  });
  document.addEventListener('keydown', event => {
    if (event.key === '`' && event.ctrlKey && !$('team-view').hidden && !dialogOpenNow()) { event.preventDefault(); setTerminalOpen(termPane.hidden); }
  });
  const dialogOpenNow = () => !!document.querySelector('dialog[open]');
  // After a window reload, bring back each command's output, not just its tab.
  term.list().then(async list => {
    for (const run of list) runs.set(run.id, {...run, output: ''});
    renderTerminalTabs();
    for (const run of list) { const known = runs.get(run.id); if (known) known.output = String(await term.output(run.id).catch(() => '') || '').slice(-262144); }
    if (list.length) { selectRun(termSelected && runs.has(termSelected) ? termSelected : list[list.length - 1].id); }
  }).catch(() => {});

  // ------------------------------------------------------------- browser --
  // The page itself is a native view drawn by the main process over the
  // viewport box below; this code keeps that box's bounds in sync and hides
  // the native view whenever a dialog is open so it never covers one.
  const browser = window.overkill.browser;
  const pane = $('team-browser'), viewport = $('team-browser-viewport'), address = $('team-browser-address');
  let browserState = {open: false}, boundsFrame = 0;
  const dialogOpen = () => !!document.querySelector('dialog[open]');
  function syncBounds() {
    cancelAnimationFrame(boundsFrame);
    boundsFrame = requestAnimationFrame(() => {
      const r = viewport.getBoundingClientRect();
      const visible = !pane.hidden && !$('team-view').hidden && browserState.open && !dialogOpen() && !document.hidden;
      browser.bounds({x: r.left, y: r.top, width: r.width, height: r.height, visible}).catch(() => {});
    });
  }
  function setBrowserOpen(open) {
    pane.hidden = !open;
    $('team-browser-toggle').setAttribute('aria-pressed', String(open));
    document.querySelector('.team-view').classList.toggle('browser-open', open);
    syncBounds();
    if (open) address.focus();
  }
  function renderBrowser(state) {
    browserState = state;
    $('team-browser-blank').hidden = !!state.open;
    $('team-browser-back').disabled = !state.canGoBack;
    $('team-browser-forward').disabled = !state.canGoForward;
    $('team-browser-reload').disabled = !state.open;
    $('team-browser-ask').disabled = !state.open || !state.url;
    const reload = $('team-browser-reload');
    reload.setAttribute('aria-label', state.loading ? 'Stop loading' : 'Reload'); reload.title = reload.getAttribute('aria-label');
    reload.dataset.loading = String(!!state.loading);
    if (state.url && document.activeElement !== address) address.value = state.url;
    if (!state.open && document.activeElement !== address) address.value = '';
    pane.dataset.loading = String(!!state.loading);
    syncBounds();
  }
  let lastAnnounced = '', restoringBrowser = true;
  browser.onEvent(event => {
    if (event.type === 'state') {
      if (restoringBrowser) { restoringBrowser = false; if (event.open && pane.hidden && !$('team-view').hidden) setBrowserOpen(true); }
      renderBrowser(event);
      if (event.open && !event.loading && event.url && event.url !== lastAnnounced) { lastAnnounced = event.url; $('team-browser-status').textContent = `Loaded ${event.title || event.url}`; }
    } else if (event.type === 'error') showError(event.message);
  });
  function openInBrowser(url) {
    if (!url) return;
    if (pane.hidden) setBrowserOpen(true);
    attempt(async () => { const r = await browser.navigate(url); address.value = r.url; });
  }
  $('team-browser-toggle').addEventListener('click', () => setBrowserOpen(pane.hidden));
  $('team-browser-close').addEventListener('click', () => attempt(async () => { await browser.close(); setBrowserOpen(false); $('team-browser-toggle').focus(); }));
  $('team-browser-bar').addEventListener('submit', event => {
    event.preventDefault();
    attempt(async () => { const r = await browser.navigate(address.value); address.value = r.url; address.blur(); });
  });
  address.addEventListener('keydown', event => { if (event.key === 'Escape' && browserState.url) { address.value = browserState.url; address.select(); } });
  address.addEventListener('focus', () => address.select());
  $('team-browser-back').addEventListener('click', () => browser.go('back'));
  $('team-browser-forward').addEventListener('click', () => browser.go('forward'));
  $('team-browser-reload').addEventListener('click', () => browser.go(browserState.loading ? 'stop' : 'reload'));
  $('team-browser-ask').addEventListener('click', () => attempt(async () => {
    const s = sessions.get(selected);
    if (!s || s.info.status === 'closed') throw new Error('Start or select a session first, then ask for changes.');
    if (s.attachments.length >= 8) throw new Error('A message can carry at most 8 images. Send or remove some first.');
    const shot = await browser.capture();
    s.attachments.push(shot); renderAttachments(s);
    if (!s.textarea.value.trim()) s.textarea.value = 'Make these changes to this page: ';
    s.textarea.focus(); s.textarea.setSelectionRange(s.textarea.value.length, s.textarea.value.length);
    announce(`Screenshot of ${shot.title || shot.url} attached to ${s.info.account}. Describe the changes and send.`);
  }));
  // A page left open before a window reload: ask for its state (answered as a state event).
  browser.state().catch(() => { restoringBrowser = false; });
  new ResizeObserver(syncBounds).observe(viewport);
  window.addEventListener('resize', syncBounds);
  document.addEventListener('visibilitychange', syncBounds);
  new MutationObserver(syncBounds).observe(document.body, {subtree: true, attributes: true, attributeFilter: ['open', 'hidden']});

  // --------------------------------------------------------------- toast --
  // A short visible note at the bottom of the view, for things that happen
  // while you look elsewhere (a scan finished, new alerts).
  let toastTimer = 0;
  function toast(text, action = null) {
    const box = $('team-toast');
    $('team-toast-text').textContent = text;
    const act = $('team-toast-action');
    act.hidden = !action; act.textContent = action?.label || ''; act.onclick = action ? () => { box.hidden = true; action.run(); } : null;
    box.hidden = false; announce(text);
    clearTimeout(toastTimer); toastTimer = setTimeout(() => { box.hidden = true; }, 9000);
  }
  $('team-toast-close').addEventListener('click', () => { $('team-toast').hidden = true; });

  // ------------------------------------------------- sidebar groups --
  // Every panel has a place in the sidebar; groups fold and remember it.
  const SIDE_KEY = 'overkill.sideGroups';
  const collapsedGroups = (() => { try { return new Set(JSON.parse(localStorage.getItem(SIDE_KEY) || '[]')); } catch { return new Set(); } })();
  function setGroup(key, open) {
    const head = $(`side-head-${key}`), body = $(`side-grp-${key}`);
    if (!head || !body) return;
    head.setAttribute('aria-expanded', String(open)); body.hidden = !open;
    head.closest('.side-group').dataset.open = String(open);
    if (open) collapsedGroups.delete(key); else collapsedGroups.add(key);
    try { localStorage.setItem(SIDE_KEY, JSON.stringify([...collapsedGroups])); } catch {}
    paintGroupCounts();
  }
  // A folded group still shows that something inside needs a look.
  function paintGroupCounts() {
    for (const group of document.querySelectorAll('#team-view .side-group')) {
      const key = group.dataset.group, open = !collapsedGroups.has(key);
      const live = [...group.querySelectorAll('.side-group-body .side-count')].filter(c => !c.hidden).length;
      const badge = group.querySelector('.side-group-count');
      badge.hidden = open || !live; badge.textContent = live ? '•' : '';
      badge.title = live ? 'Something here is running or needs a look' : '';
    }
  }
  for (const group of document.querySelectorAll('#team-view .side-group')) {
    const key = group.dataset.group;
    $(`side-head-${key}`).addEventListener('click', () => setGroup(key, collapsedGroups.has(key)));
    setGroup(key, !collapsedGroups.has(key));
  }
  new MutationObserver(paintGroupCounts).observe($('team-view').querySelector('.team-side'), {subtree: true, attributes: true, attributeFilter: ['hidden']});

  // Panels that used to be reachable only from Ctrl+K.
  const selectedSession = () => sessions.get(selected);
  const SIDE_ACTIONS = {
    'team-debate-open': () => openDebate(), 'team-bestof-open': () => openBestOf(), 'team-fanout-open': () => openFanOut(), 'team-room-open': () => openRoom(),
    'team-loop-open': () => openLoop(selectedSession()), 'team-goal-open': () => openLoop(selectedSession(), 'judge'),
    'team-limits-open': () => { const s = selectedSession(); if (!s || s.info.status === 'closed') { showError('Start or select a session first.'); return; } return openLimits(s); },
    'team-workflows-open': () => openFlows(), 'team-remoteruns-open': () => openRemoteRuns(), 'team-worktrees-open': () => openWorktrees(),
    'team-prwatch-open': () => openPrWatch(), 'team-security-open': () => openSecurity(), 'team-devcheck-open': () => openDevCheck(), 'team-usage-open': () => openUsage(),
    'team-telemetry-open': () => openTelemetry(), 'team-deskext-open': () => openDeskExt(), 'team-ccplugins-open': () => openPlugins(),
    'team-import-open': () => openImport(), 'team-repomap-open': () => insertRepoMap(), 'team-export-open': () => openExport(), 'team-keys-open': () => openKeys(),
    'team-alerts-open': () => openAlerts(),
  };
  for (const [id, run] of Object.entries(SIDE_ACTIONS)) $(id).addEventListener('click', () => Promise.resolve().then(run).catch(showError));
  function openMemoryTab(tab) { memTab = tab; $('team-memory-open').click(); }
  function openExtTab(tab) { extTab = tab; $('team-ext-open').click(); }
  // Running workflows and remote runs show a quiet marker on their items.
  const workflowRuns = new Map();
  let remoteActive = 0;
  hub.onEvent(event => {
    if (event.type === 'workflow_run' && event.run?.id) { workflowRuns.set(event.run.id, event.run.status); paintRunDots(); }
    else if (event.type === 'remoteruns') { remoteActive = (event.runs || []).filter(r => ['starting', 'running'].includes(r.status)).length; paintRunDots(); }
  });
  function paintRunDots() {
    const flows = [...workflowRuns.values()].filter(s => s === 'running').length;
    $('team-workflows-dot').hidden = !flows;
    $('team-remoteruns-dot').hidden = !remoteActive; $('team-remoteruns-dot').textContent = remoteActive ? `${remoteActive} running` : '';
  }
  window.overkill.workflows.runs().then(list => { for (const r of list || []) workflowRuns.set(r.id, r.status); paintRunDots(); }).catch(() => {});
  window.overkill.remoteRuns.list().then(list => { remoteActive = (list || []).filter(r => ['starting', 'running'].includes(r.status)).length; paintRunDots(); }).catch(() => {});

  // ----------------------------------------------------- training export --
  let exportBack = null;
  function openExport() { exportBack = document.activeElement; $('team-export').showModal(); $('team-export-openai').focus(); }
  const closeExport = () => { $('team-export').close(); (exportBack?.isConnected ? exportBack : $('team-export-open')).focus(); };
  $('team-export-cancel').addEventListener('click', closeExport);
  $('team-export').addEventListener('cancel', event => { event.preventDefault(); closeExport(); });
  for (const format of ['openai', 'sharegpt']) $(`team-export-${format}`).addEventListener('click', () => { closeExport(); attempt(async () => {
    const r = await hub.exportTrajectories({format});
    if (r.saved) announce(`Exported ${r.count} conversation${r.count === 1 ? '' : 's'} to ${r.path}${r.errors?.length ? ` (${r.errors.length} skipped)` : ''}. Secrets that look like keys were replaced with [REDACTED].`);
  }); });

  // --------------------------------------------------------------- alerts --
  // Overkill's alert store (overkill alerts list/ack). Polled while the app
  // runs; a backend without the command shows why instead of an empty list.
  const teamApi = window.overkillTeam;
  let unreadAlerts = 0, alertsBack = null, alertsMissing = '', alertsSeen = new Set(), alertsTimer = 0;
  const ALERT_LABEL = {pattern_detected: 'Behaviour monitor', frustration_signal: 'Behaviour monitor', task_completed: 'Task finished', task_deferred: 'Task deferred', delegation_failure: 'Delegation failed', compaction_skip: 'Compaction skipped', memory_corruption: 'Memory problem', loop_detected: 'Loop detector', deploy_hours: 'Deploy-hours wall', intent_drift: 'Plan drift'};
  const alertsError = m => { $('team-alerts-error').textContent = m ? clean(m) : ''; $('team-alerts-error').hidden = !m; };
  function paintAlertBadge() {
    $('team-alerts-count').hidden = !unreadAlerts; $('team-alerts-count').textContent = unreadAlerts > 99 ? '99+' : String(unreadAlerts);
    $('team-alerts-open').setAttribute('aria-label', unreadAlerts ? `Alerts, ${unreadAlerts} new` : 'Alerts');
  }
  async function pollAlerts({quiet = true} = {}) {
    if (alertsMissing) return null;
    try {
      const list = await teamApi.alerts();
      const pending = list.filter(a => !a.acknowledged);
      const key = a => `${a.home || 'team'}:${a.id}`;
      const fresh = pending.filter(a => !alertsSeen.has(key(a)));
      const first = !alertsSeen.size && !alertsTimer;
      for (const a of pending) alertsSeen.add(key(a));
      unreadAlerts = pending.length; paintAlertBadge();
      if (quiet && fresh.length && !first && !$('team-alerts').open) toast(`${fresh.length} new alert${fresh.length === 1 ? '' : 's'}: ${fresh[0].message.slice(0, 120)}`, {label: 'Show', run: () => openAlerts()});
      return list;
    } catch (error) {
      if (error && /CLI_MISSING|not in this Overkill build yet/.test(`${error.code} ${clean(error)}`)) alertsMissing = clean(error);
      return null;
    }
  }
  async function paintAlerts() {
    alertsError('');
    const all = $('team-alerts-all').checked;
    let list;
    try { list = all ? await teamApi.alerts({all: true}) : await pollAlerts({quiet: false}); }
    catch (error) { alertsError(error); list = null; }
    if (!list) {
      $('team-alerts-list').replaceChildren();
      $('team-alerts-status').textContent = alertsMissing ? `${alertsMissing} Alerts still reach chat gateways and the daemon log.` : '';
      $('team-alerts-ackall').disabled = true;
      return;
    }
    const shown = all ? list : list.filter(a => !a.acknowledged);
    $('team-alerts-ackall').disabled = !shown.some(a => !a.acknowledged);
    $('team-alerts-status').textContent = shown.length ? `${shown.filter(a => !a.acknowledged).length} to look at.` : 'Nothing new.';
    $('team-alerts-list').replaceChildren(...shown.slice(0, 200).map(a => el('li', {'data-ack': String(a.acknowledged), 'data-type': a.type},
      el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: a.message || a.type}),
        el('p', {class: 'mem-meta', text: [ALERT_LABEL[a.type] || a.type.replace(/_/g, ' '), a.at ? new Date(a.at).toLocaleString() : '', a.session ? `session ${a.session}` : '', a.acknowledged ? 'acknowledged' : ''].filter(Boolean).join(' · ')})),
      a.acknowledged ? '' : el('div', {class: 'mem-actions'}, button('Acknowledge', 'subtle', () => attempt(async () => { await teamApi.alertAck({id: a.id, home: a.home}); await paintAlerts(); }), {'aria-label': `Acknowledge: ${a.message.slice(0, 60)}`})))));
  }
  async function openAlerts() {
    alertsBack = document.activeElement;
    $('team-alerts').showModal(); $('team-alerts-close').focus();
    $('team-alerts-status').textContent = 'Loading…';
    await paintAlerts();
  }
  const closeAlerts = () => { $('team-alerts').close(); (alertsBack?.isConnected ? alertsBack : $('team-alerts-open')).focus(); };
  $('team-alerts-close').addEventListener('click', closeAlerts);
  $('team-alerts').addEventListener('cancel', event => { event.preventDefault(); closeAlerts(); });
  $('team-alerts-refresh').addEventListener('click', () => paintAlerts());
  $('team-alerts-all').addEventListener('change', () => paintAlerts());
  $('team-alerts-ackall').addEventListener('click', () => attempt(async () => {
    const list = (await teamApi.alerts()).filter(a => !a.acknowledged).slice(0, 200);
    for (const a of list) await teamApi.alertAck({id: a.id, home: a.home});
    announce(`Acknowledged ${list.length} alert${list.length === 1 ? '' : 's'}.`); await paintAlerts();
  }));
  // Plan drift: `overkill drift check` on the open workspace. New
  // divergences become alerts; the result lists every divergence with its
  // evidence and the commitments that were found.
  function paintDrift(report) {
    const box = $('team-alerts-drift-result');
    const divs = report.divergences;
    const head = `${report.commitments.length} commitment${report.commitments.length === 1 ? '' : 's'} from ${report.sources.length} source${report.sources.length === 1 ? '' : 's'} (${report.sources.map(s => s.name).join(', ') || 'none'}), checked against ${report.files} files and ${report.deps} dependencies${report.git ? '' : ' (not a git repository, so new and changed files are unknown)'}${report.truncated ? ', listing cut short by drift.intent_max_files' : ''}.`;
    const items = divs.map(d => el('li', {'data-rule': d.rule},
      el('p', {class: 'mem-title', text: d.message}),
      el('ul', {class: 'drift-evidence'}, ...d.evidence.map(e => el('li', {text: e.detail})))));
    box.replaceChildren(
      el('h3', {text: divs.length ? `Plan drift: ${divs.length} divergence${divs.length === 1 ? '' : 's'}${report.alerted ? `, ${report.alerted} new alert${report.alerted === 1 ? '' : 's'}` : ''}` : 'No plan drift found'}),
      el('p', {class: 'dialog-help', text: [head, report.note].filter(Boolean).join(' ')}),
      divs.length ? el('ul', {class: 'mem-list'}, ...items) : '',
      report.commitments.length ? el('details', {}, el('summary', {text: 'Commitments found'}), el('ul', {}, ...report.commitments.map(c => el('li', {text: `${c.source}${c.line ? `:${c.line}` : ''} (${c.kind === 'exclusive' ? 'only' : 'rules out'} ${c.terms.join(', ')}): ${c.text}`})))) : '',
      el('div', {class: 'mem-actions'}, button('Accept current state as baseline', 'subtle', () => runDrift({rebaseline: true}), {title: 'New dependencies and file types are measured from now on'})));
    box.hidden = false;
  }
  async function runDrift(input = {}) {
    const go = $('team-alerts-drift');
    go.disabled = true; $('team-alerts-status').textContent = 'Checking plan drift…';
    let report = null, failure = null;
    try { report = await teamApi.driftCheck(input); } catch (error) { failure = error; }
    try {
      await paintAlerts();
      if (report) { paintDrift(report); announce(report.divergences.length ? `Plan drift: ${report.divergences.length} found.` : 'No plan drift found.'); }
      if (failure) alertsError(failure);
    } finally { go.disabled = false; }
  }
  $('team-alerts-drift').addEventListener('click', () => runDrift());
  pollAlerts().finally(() => { alertsTimer = setInterval(() => { if (!document.hidden) pollAlerts(); }, 120000); });

  // ------------------------------------------------------------ worktrees --
  let worktreesBack = null;
  const wtError = m => { $('team-worktrees-error').textContent = m ? clean(m) : ''; $('team-worktrees-error').hidden = !m; };
  async function paintWorktrees() {
    wtError('');
    const r = await teamApi.worktrees();
    $('team-worktrees-agents').replaceChildren(r.agentsError ? el('p', {class: 'dialog-help', text: r.agentsError})
      : r.agents.length ? el('ul', {class: 'mem-list'}, ...r.agents.map(w => el('li', {}, el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: `${w.taskId} · ${w.branch || 'no branch'}`}), el('p', {class: 'mem-meta', text: [w.path, w.created ? new Date(w.created).toLocaleString() : 'left over from an earlier run'].join(' · ')})))))
        : el('p', {class: 'side-empty', text: 'No sub-agent worktrees in this workspace.'}));
    $('team-worktrees-prune').disabled = !!r.agentsError || !r.agents.length;
    const live = r.desktop.map(w => el('li', {}, el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: `${w.account} · ${w.branch}`}), el('p', {class: 'mem-meta', text: `${STATUS[w.status] || w.status} · ${w.path}`})),
      el('div', {class: 'mem-actions'}, button('Open', 'subtle', () => { const s = sessions.get(w.session); if (s) { closeWorktrees(); showWorktree(s); } }, {'aria-label': `Worktree actions for ${w.account}`}))));
    const left = r.leftover.map(w => el('li', {}, el('div', {class: 'mem-main'}, el('p', {class: 'mem-title', text: w.name}), el('p', {class: 'mem-meta', text: `No live session · ${w.path}`})),
      el('div', {class: 'mem-actions'}, button('Show folder', 'subtle', () => attempt(() => teamApi.openFolder(w.path)), {'aria-label': `Show the folder ${w.name}`}))));
    $('team-worktrees-desktop').replaceChildren(live.length || left.length ? el('ul', {class: 'mem-list'}, ...live, ...left) : el('p', {class: 'side-empty', text: 'No session worktrees. Start one from an account’s ⋯ menu or with /worktree.'}),
      left.length ? el('p', {class: 'dialog-help', text: 'Folders without a live session are kept so no work is lost. Resume the session from History, or remove the folder with git worktree remove once you are sure.'}) : '');
  }
  async function openWorktrees() {
    worktreesBack = document.activeElement; $('team-worktrees-out').hidden = true;
    $('team-worktrees').showModal(); $('team-worktrees-close').focus();
    try { await paintWorktrees(); } catch (error) { wtError(error); }
  }
  const closeWorktrees = () => { $('team-worktrees').close(); (worktreesBack?.isConnected ? worktreesBack : $('team-worktrees-open')).focus(); };
  $('team-worktrees-close').addEventListener('click', closeWorktrees);
  $('team-worktrees').addEventListener('cancel', event => { event.preventDefault(); closeWorktrees(); });
  $('team-worktrees-refresh').addEventListener('click', () => paintWorktrees().catch(wtError));
  $('team-worktrees-prune').addEventListener('click', async () => {
    const force = $('team-worktrees-force').checked;
    $('team-worktrees').close();
    const ok = await confirmDialog({title: 'Prune sub-agent worktrees?', body: `Every sub-agent worktree in this workspace is released${force ? ', including uncommitted changes in them' : '; ones with uncommitted changes are skipped'}. Branches are kept.`, ok: 'Prune'});
    $('team-worktrees').showModal();
    if (!ok) return;
    try { const r = await teamApi.worktreePrune({force}); $('team-worktrees-out').hidden = false; $('team-worktrees-out').textContent = r.text; await paintWorktrees(); }
    catch (error) { wtError(error); }
  });

  // ------------------------------------------------- config home picker --
  // The chat view's agent runs with its own Overkill home (<userData>/backend);
  // the CLI, daemon and tools use the default one. Agent-facing settings
  // (feature flags, soul.md) default to the chat agent; config to the CLI.
  let homesCache = null;
  async function homePicker(kind, onChange) {
    homesCache ||= await teamApi.homes();
    let current = (() => { try { const v = localStorage.getItem(`overkill.home.${kind}`); return v === 'chat' || v === 'team' ? v : ''; } catch { return ''; } })() || (kind === 'config' ? 'team' : 'chat');
    const id = `home-${kind}-${Math.random().toString(36).slice(2, 7)}`;
    const select = el('select', {id, class: 'home-pick'}, el('option', {value: 'chat', text: `Chat agent (${homesCache.chat})`}), el('option', {value: 'team', text: `CLI, daemon and Overkill tools (${homesCache.team})`}));
    select.value = current;
    select.addEventListener('change', () => { current = select.value; try { localStorage.setItem(`overkill.home.${kind}`, current); } catch {} attempt(() => onChange(current)); });
    return {row: el('div', {class: 'home-row'}, el('label', {for: id, text: 'Applies to'}), select), value: () => current, load: () => onChange(current)};
  }

  // ------------------------------------------- IDE review tabs, restores --
  // When the last live session ends, close the diff tabs its reviews opened.
  hub.onEvent(event => {
    if (event.type !== 'session_event' || event.event?.kind !== 'status' || event.event.status !== 'closed' || !ideConnected) return;
    if ([...sessions.values()].some(x => x.info.id !== event.event.session && x.info.status !== 'closed')) return;
    window.overkill.ide.closeDiffs().catch(() => {});
  });
  // Fan-out and best-of runs keep going across a window reload; pick up their
  // The sidebar's account rail opens a chat as an account without going
  // through the team view; share exactly the code path this view uses.
  window.overkillTeamView = {startSession, reload: reloadAccounts, accounts: () => accounts, statuses};

  // state so later events update the dialogs again.
  hub.fanOutState().then(f => { if (f?.active && !fanout) fanout = f; }).catch(() => {});
  hub.bestOfState().then(g => { if (g?.active && !bestof) bestof = g; }).catch(() => {});

  // ------------------------------------------------------ start-up view --
  // The app always opens on the Overkill chat (Memo, the harness). This view is
  // one click away in the sidebar; with no provider key the chat's welcome
  // screen offers it next to connecting a provider.
  window.overkill.state().then(st => { try { localStorage.setItem('overkill.hasKey', st?.settings?.hasKey ? '1' : '0'); } catch {} }).catch(() => {});
  $('settings-button').addEventListener('click', () => { $('settings').dataset.userOpened = '1'; }, {capture: true});
  $('settings').addEventListener('close', () => { delete $('settings').dataset.userOpened; });
})();
