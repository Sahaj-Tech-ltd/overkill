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
  const clean = message => String(message?.message || message || '').replace(/^Error invoking remote method '[^']+': (?:Error: )?/, '');
  const PROVIDER = {claude: 'Claude Code', codex: 'Codex'};
  const STATUS = {starting: 'Starting', idle: 'Ready', running: 'Working', closed: 'Ended'};
  const ROLE_HELP = {
    main: 'Builds in the workspace and can hand tasks to your helper accounts.',
    sub: 'Takes tasks the lead builder delegates to it.',
    reviewer: 'Checks or red-teams the lead’s changes in a read-only sandbox.',
    operator: 'Uses Codex’s own browser and computer-use tools.',
  };
  let meta = {roles: {}, labels: {}}, accounts = [], sessions = new Map(), statuses = new Map(), folder = '';
  let selected = null, loginName = null, lastFocus = null, previousView = null;
  const openPanels = new Set();

  function announce(text) { const region = $('team-announce'); region.textContent = ''; setTimeout(() => { region.textContent = text; }, 30); }
  function showError(message) { $('team-error').textContent = clean(message); $('team-error').hidden = !message; if (message) announce(clean(message)); }
  async function attempt(fn) { try { showError(''); return await fn(); } catch (error) { showError(error); return undefined; } }
  const avatar = (name, provider) => el('span', {class: 'avatar', 'data-provider': provider, 'aria-hidden': 'true', text: name.slice(0, 1).toUpperCase()});
  const folderName = () => folder.split(/[\\/]/).filter(Boolean).pop() || folder;
  const liveSession = name => [...sessions.values()].find(s => s.info.account === name && s.info.status !== 'closed');

  // ----------------------------------------------------------- view toggle --
  function openView() {
    previousView = document.activeElement;
    $('team-view').hidden = false;
    document.querySelector('main').hidden = true; $('agents-panel').hidden = true;
    $('team-button').setAttribute('aria-pressed', 'true');
    $('team-heading').focus();
    refreshAll();
  }
  function closeView() {
    $('team-view').hidden = true;
    document.querySelector('main').hidden = false; $('agents-panel').hidden = $('agents-toggle').getAttribute('aria-expanded') === 'false';
    $('team-button').setAttribute('aria-pressed', 'false');
    (previousView && previousView.isConnected ? previousView : $('team-button')).focus();
  }

  async function refreshWorkspace() {
    folder = (await hub.workspace()) || '';
    const label = $('team-workspace');
    label.textContent = folder ? folderName() : 'Choose workspace';
    $('team-pick-workspace').title = folder ? `${folder}\nChoose a different folder` : '';
    $('team-pick-workspace').dataset.empty = String(!folder);
    for (const chip of document.querySelectorAll('.chip-folder')) chip.lastChild.textContent = folder ? folderName() : 'No folder';
    renderSteps();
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
    });
  }
  async function reloadAccounts() {
    accounts = await hub.accounts();
    renderAccounts();
    for (const account of accounts) loadStatus(account.name);
  }

  // --------------------------------------------------- getting-started steps --
  function renderSteps() {
    const lead = accounts.find(a => a.role === 'main');
    const leadStatus = lead && statuses.get(lead.name);
    const steps = [
      {done: !!folder, text: 'Choose the workspace folder the agents work in.', action: folder ? null : ['Choose workspace', () => $('team-pick-workspace').click()]},
      {done: !!lead, text: 'Add a Claude Code account as the lead builder.', action: lead ? null : ['Add account', openAdd]},
      {done: !!leadStatus?.signedIn, text: lead ? `Sign in ${lead.name}.` : 'Sign the lead in.', action: lead && leadStatus && !leadStatus.signedIn ? ['Sign in', () => openLogin(lead)] : null},
      {done: false, text: 'Start the lead’s session, then add Codex to review its work.', action: lead && leadStatus?.signedIn && folder ? ['Start session', () => startSession(lead.name)] : null},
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
      const more = el('button', {type: 'button', id: `more-${account.name}`, class: 'icon-btn acct-more', text: '⋯', 'aria-expanded': String(openPanels.has(account.name)), 'aria-controls': panelId, 'aria-label': `Options for ${account.name}`, title: 'Options'});
      const panel = el('div', {class: 'acct-panel', id: panelId, hidden: !openPanels.has(account.name)},
        el('p', {class: 'account-status', id: `status-${account.name}`, 'data-signed-in': known ? String(known.signedIn) : 'unknown', text: known ? statusText(known) : 'Checking sign-in…'}),
        el('p', {class: 'acct-detail', text: `${PROVIDER[account.provider]} · ${account.existingLogin ? 'this computer’s login' : 'separate profile'}`}),
        el('label', {for: roleSelect.id, text: 'Role'}), roleSelect,
        el('div', {class: 'acct-actions', id: `actions-${account.name}`}));
      more.addEventListener('click', () => {
        const open = panel.hidden;
        panel.hidden = !open; more.setAttribute('aria-expanded', String(open));
        if (open) openPanels.add(account.name); else openPanels.delete(account.name);
      });
      list.append(el('li', {class: 'acct', 'data-provider': account.provider},
        el('div', {class: 'acct-row'}, avatar(account.name, account.provider),
          el('div', {class: 'acct-text'}, el('h3', {text: account.name}),
            el('p', {class: 'acct-sub', id: `sub-${account.name}`, 'data-signed-in': known ? String(known.signedIn) : 'unknown', text: shortStatus(account, known)})),
          el('span', {class: 'acct-primary', id: `primary-${account.name}`}), more),
        panel));
      renderAccountActions(account);
    }
    renderSteps();
  }
  function shortStatus(account, known) {
    const role = meta.labels[account.role] || account.role;
    return known ? `${role} · ${known.signedIn ? 'signed in' : 'signed out'}` : role;
  }
  function statusText(result) { return result.signedIn ? `Signed in · ${result.detail}` : `Not signed in${result.detail && result.detail !== 'Not signed in' ? ` · ${result.detail}` : ''}`; }
  function renderAccountActions(account) {
    const box = $(`actions-${account.name}`), primaryBox = $(`primary-${account.name}`);
    if (!box || !primaryBox) return;
    const status = statuses.get(account.name), signedIn = status?.signedIn, live = liveSession(account.name);
    const focused = (box.contains(document.activeElement) || primaryBox.contains(document.activeElement)) ? document.activeElement.getAttribute('aria-label') : null;
    let primary = null;
    if (signedIn === false) {
      primary = el('button', {type: 'button', id: `signin-${account.name}`, class: 'pill', text: 'Sign in', 'aria-label': `Sign in ${account.name}`});
      primary.addEventListener('click', () => openLogin(account));
    } else if (signedIn) {
      primary = el('button', {type: 'button', class: live ? 'pill ghost' : 'pill', text: live ? 'Open' : 'Start', 'aria-label': live ? `Open the session for ${account.name}` : `Start a session as ${account.name}`});
      primary.addEventListener('click', () => live ? select(live.info.id, true) : startSession(account.name, primary));
    }
    primaryBox.replaceChildren(...(primary ? [primary] : []));
    const buttons = [];
    if (signedIn) {
      const out = el('button', {type: 'button', id: `signin-${account.name}`, class: 'subtle', text: 'Sign out', 'aria-label': `Sign out ${account.name}`});
      out.addEventListener('click', () => signOut(account));
      buttons.push(out);
    }
    const remove = el('button', {type: 'button', class: 'subtle', text: 'Remove', 'aria-label': `Remove ${account.name}`});
    remove.addEventListener('click', () => attempt(async () => {
      if (!confirm(`Remove ${account.name} from Overkill? Its login stays on this computer and can be added again.`)) return;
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
    if (sub && account) { sub.textContent = shortStatus(account, result); sub.dataset.signedIn = String(result.signedIn); }
    if (account) renderAccountActions(account);
    renderSteps();
  }
  async function signOut(account) {
    const warning = account.existingLogin ? `\n\nThis is the login ${PROVIDER[account.provider]} itself uses on this computer, so it will be signed out there too.` : '';
    if (!confirm(`Sign out ${account.name}?${warning}`)) return;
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
  function openLogin(account) {
    loginName = account.name; lastFocus = document.activeElement;
    $('team-login-title').textContent = `Sign in ${account.name} (${PROVIDER[account.provider]})`;
    $('team-login-steps').textContent = account.provider === 'claude'
      ? 'Claude Code opens its sign-in page. Sign in with the Claude account you want for this profile. If the page shows a code, paste it below.'
      : 'Codex opens the ChatGPT sign-in page in your browser. Sign in with the ChatGPT account you want for this profile; this window updates when it finishes.';
    $('team-login-status').textContent = 'Starting sign-in…';
    $('team-login-open').hidden = true; $('team-login-code-form').hidden = true; $('team-login-device').hidden = true;
    $('team-login-device-option').hidden = account.provider !== 'codex';
    $('team-login').showModal();
    $('team-login-close').focus();
    hub.login({name: account.name}).catch(error => { $('team-login-status').textContent = clean(error); });
  }
  function closeLogin() {
    if (loginName) hub.loginCancel(loginName).catch(() => {});
    const name = loginName; loginName = null;
    if ($('team-login').open) $('team-login').close();
    if (name) loadStatus(name);
    (lastFocus && lastFocus.isConnected ? lastFocus : $('team-button')).focus();
  }
  $('team-login-close').addEventListener('click', closeLogin);
  $('team-login').addEventListener('cancel', event => { event.preventDefault(); closeLogin(); });
  $('team-login-open').addEventListener('click', () => attempt(() => hub.openSignIn($('team-login-open').dataset.url)));
  $('team-login-device-option').addEventListener('click', () => {
    if (!loginName) return;
    const name = loginName;
    hub.loginCancel(name).then(() => new Promise(r => setTimeout(r, 400))).then(() => hub.login({name, method: 'device'})).catch(error => { $('team-login-status').textContent = clean(error); });
    $('team-login-status').textContent = 'Getting a device code…';
  });
  $('team-login-code-form').addEventListener('submit', event => {
    event.preventDefault();
    hub.loginCode({name: loginName, code: $('team-login-code').value}).then(() => { $('team-login-status').textContent = 'Code sent. Finishing sign-in…'; $('team-login-code').value = ''; }).catch(error => { $('team-login-status').textContent = clean(error); });
  });
  function onLogin(event) {
    if (event.name !== loginName) return;
    const status = $('team-login-status');
    if (event.state === 'url') {
      const open = $('team-login-open'); open.dataset.url = event.url; open.hidden = false;
      status.textContent = event.needsCode ? 'Sign-in page ready. If it did not open, choose Open sign-in page. Paste the code it shows below.' : 'Your browser should show the sign-in page. If it did not, choose Open sign-in page.';
      if (event.needsCode) { $('team-login-code-form').hidden = false; $('team-login-code').focus(); } else open.focus();
    } else if (event.state === 'device') {
      const open = $('team-login-open'); open.dataset.url = event.url; open.hidden = false;
      $('team-login-device').hidden = false; $('team-login-code-display').textContent = event.userCode;
      status.textContent = `Open the sign-in page and enter the code ${event.userCode.split('').join(' ')}.`;
      open.focus();
    } else if (event.state === 'done') {
      status.textContent = `Signed in. ${event.detail || ''}`;
      announce(`${event.name} signed in.`);
      const name = loginName; loginName = null; setTimeout(() => { if ($('team-login').open) $('team-login').close(); loadStatus(name); (lastFocus?.isConnected ? lastFocus : $('team-button')).focus(); }, 900);
    } else if (event.state === 'failed') status.textContent = `Sign-in did not finish. ${event.message || ''}`;
  }

  // --------------------------------------------------------------- sessions --
  async function startSession(name, button) {
    if (!(await refreshWorkspace())) {
      showError('Choose a workspace folder first.');
      $('team-pick-workspace').focus(); return;
    }
    if (button) button.disabled = true;
    await attempt(async () => { const info = await hub.start({name}); ensureSession(info); select(info.id, true); announce(`Started a session as ${name}.`); });
    if (button?.isConnected) button.disabled = false;
  }
  function ensureSession(info) {
    let s = sessions.get(info.id);
    if (!s) {
      s = {info, bubble: null, tools: new Map(), approvals: new Map()};
      s.panel = buildPanel(s);
      $('team-panels').append(s.panel);
      sessions.set(info.id, s);
    }
    s.info = info;
    updatePanel(s);
    renderTabs();
    const account = accounts.find(a => a.name === info.account);
    if (account) renderAccountActions(account);
    return s;
  }
  const roleLabel = info => meta.labels[info.role] || info.role;
  function button(text, cls, onClick, props = {}) { const b = el('button', {type: 'button', class: cls, text, ...props}); b.addEventListener('click', onClick); return b; }
  function buildPanel(s) {
    const id = s.info.id;
    const actions = el('div', {class: 'session-actions'});
    if (s.info.role === 'main') actions.append(
      button('Check with Codex', 'accent', () => runReview(id, 'check')),
      button('Red-team with Codex', '', () => runReview(id, 'redteam')));
    if (s.info.role === 'reviewer') actions.append(button('Send findings to lead', 'accent', () => attempt(async () => {
      const lead = [...sessions.values()].find(x => x.info.role === 'main' && x.info.status !== 'closed');
      if (!lead) throw new Error('Start a lead builder session first.');
      await hub.findings({reviewer: id, lead: lead.info.id}); select(lead.info.id, true); announce('Findings sent to the lead.');
    })));
    s.stop = button('Stop', 'danger', () => attempt(() => hub.interrupt(id)), {'aria-label': 'Stop answer'});
    actions.append(s.stop, button('End', 'subtle', () => attempt(async () => {
      await hub.close(id); s.panel.remove(); sessions.delete(id); if (selected === id) selected = null; renderTabs();
      const account = accounts.find(a => a.name === s.info.account); if (account) renderAccountActions(account);
      announce('Session ended.');
    }), {'aria-label': 'End session', title: 'End session'}));
    s.log = el('div', {class: 'team-log', role: 'log', 'aria-live': 'off', 'aria-label': `Transcript: ${s.info.account}, ${roleLabel(s.info)}`, tabIndex: 0});
    s.approvalsBox = el('div', {class: 'approvals'});
    s.working = el('p', {class: 'team-working', hidden: true, 'aria-hidden': 'true'}, el('span', {class: 'pulse'}), el('span', {text: 'Working…'}));
    const textarea = el('textarea', {id: `team-input-${id}`, rows: 2, maxLength: 64000, placeholder: s.info.role === 'operator' ? 'Ask the operator to use the browser or computer' : s.info.role === 'reviewer' ? 'Ask for a review or a red-team pass' : 'Ask the team to build something', 'aria-describedby': `team-hint-${id}`});
    const send = el('button', {type: 'submit', class: 'send-btn', 'aria-label': 'Send', title: 'Send'}, el('span', {'aria-hidden': 'true', text: '↑'}));
    const form = el('form', {class: 'team-composer'},
      el('label', {for: textarea.id, class: 'sr-only', text: `Message to ${s.info.account}`}), textarea,
      el('div', {class: 'composer-actions'},
        el('span', {class: 'composer-mode', text: s.info.role === 'reviewer' ? 'Read-only' : 'Asks before tools'}),
        el('span', {class: 'composer-hint', id: `team-hint-${id}`, text: 'Enter to send · Shift+Enter for a new line'}), send));
    textarea.addEventListener('keydown', event => { if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) { event.preventDefault(); form.requestSubmit(); } });
    form.addEventListener('submit', event => {
      event.preventDefault();
      const text = textarea.value;
      if (!text.trim()) return;
      attempt(async () => { await hub.send({session: id, text}); textarea.value = ''; });
    });
    s.textarea = textarea; s.send = send;
    const chips = el('div', {class: 'context-chips'},
      el('span', {class: 'chip', 'data-provider': s.info.provider}, el('span', {class: 'chip-dot', 'aria-hidden': 'true'}), el('span', {text: PROVIDER[s.info.provider]})),
      el('span', {class: 'chip chip-folder'}, el('span', {class: 'sr-only', text: 'Workspace: '}), el('span', {text: folder ? folderName() : 'No folder'})));
    return el('section', {class: 'team-panel', role: 'tabpanel', id: `team-panel-${id}`, 'aria-labelledby': `team-tab-${id}`, hidden: true, 'data-provider': s.info.provider},
      el('div', {class: 'panel-top'},
        el('div', {class: 'panel-title'}, el('h2', {text: s.info.account}), el('span', {class: 'panel-role', text: roleLabel(s.info)}),
          el('span', {class: 'state-badge', id: `team-state-${id}`})),
        actions),
      s.log,
      el('div', {class: 'dock'}, s.approvalsBox, s.working, chips, form));
  }
  function updatePanel(s) {
    const st = s.info.status, badge = $(`team-state-${s.info.id}`);
    if (badge) { badge.textContent = STATUS[st] || st; badge.dataset.state = st; }
    if (s.stop) s.stop.hidden = st !== 'running';
    if (s.working) s.working.hidden = st !== 'running' || s.approvals.size > 0;
    if (s.send) s.send.disabled = s.textarea.disabled = st === 'running' || st === 'closed' || st === 'starting';
  }
  function renderTabs() {
    const tabs = $('team-tabs');
    const focusedTab = tabs.contains(document.activeElement) ? document.activeElement.id : null;
    tabs.replaceChildren();
    const list = [...sessions.values()];
    $('team-empty').hidden = list.length > 0;
    $('team-no-sessions').hidden = list.length > 0;
    if (!selected || !sessions.has(selected)) selected = list[0]?.info.id || null;
    for (const s of list) {
      const active = s.info.id === selected, waiting = s.approvals.size;
      const tab = el('button', {type: 'button', role: 'tab', id: `team-tab-${s.info.id}`, 'aria-controls': `team-panel-${s.info.id}`, 'aria-selected': String(active), tabIndex: active ? 0 : -1, 'data-state': waiting ? 'waiting' : s.info.status, 'data-provider': s.info.provider},
        el('span', {class: 'dot', 'aria-hidden': 'true'}),
        el('span', {class: 'tab-text'}, el('span', {class: 'tab-name', text: s.info.account}), el('span', {class: 'tab-role', text: ` ${roleLabel(s.info)}`})),
        waiting ? el('span', {class: 'count', text: String(waiting)}) : null,
        el('span', {class: 'sr-only', text: waiting ? `, ${waiting} waiting for approval` : s.info.status === 'running' ? ', working' : ''}));
      tab.addEventListener('click', () => select(s.info.id, false));
      tabs.append(tab);
      s.panel.hidden = !active;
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
  function select(id, focusInput) {
    selected = id; renderTabs();
    if (focusInput) sessions.get(id)?.textarea.focus();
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
  function entry(s, cls, heading, body) {
    const stick = nearBottom(s);
    const quiet = cls === 'user' || cls === 'assistant';
    const article = el('article', {class: `team-entry ${cls}`}, heading ? el('h3', {class: quiet ? 'sr-only' : '', text: heading}) : null, body);
    s.log.append(article);
    if (stick) s.log.scrollTop = s.log.scrollHeight;
    return article;
  }
  function onSessionEvent(e) {
    const s = sessions.get(e.session);
    if (!s) return;
    const who = s.info.account;
    switch (e.kind) {
      case 'message': s.bubble = null; entry(s, 'user', 'You', el('pre', {text: e.text})); break;
      case 'text_delta': {
        const stick = nearBottom(s);
        if (!s.bubble) { s.bubble = el('pre'); entry(s, 'assistant', who, s.bubble); }
        s.bubble.textContent += e.text;
        if (stick) s.log.scrollTop = s.log.scrollHeight;
        break;
      }
      case 'text_final':
        if (s.bubble) s.bubble.textContent = e.text; else if (e.text) entry(s, 'assistant', who, el('pre', {text: e.text}));
        s.bubble = null; break;
      case 'tool': {
        s.bubble = null;
        let tool = s.tools.get(e.id);
        if (!tool) {
          tool = {verb: el('span', {class: 'tool-verb'}), name: el('span', {class: 'tool-name'}), state: el('span', {class: 'tool-state'}), input: el('pre', {class: 'tool-input'}), output: el('pre', {class: 'tool-output'})};
          tool.node = el('details', {class: 'team-tool'}, el('summary', {}, el('span', {class: 'tool-icon', 'aria-hidden': 'true'}), tool.verb, tool.name, tool.state), tool.input, tool.output);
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
      case 'approval': {
        const allow = el('button', {type: 'button', class: 'primary', text: 'Allow'});
        const deny = el('button', {type: 'button', text: 'Deny'});
        const card = el('div', {class: 'approval-card', role: 'group', 'aria-labelledby': `appr-${e.requestId}`},
          el('div', {class: 'approval-text'},
            el('h3', {id: `appr-${e.requestId}`, text: `${who} asks: ${e.title}`}),
            e.detail ? el('pre', {text: e.detail}) : null),
          el('div', {class: 'approval-actions'}, deny, allow));
        const decide = value => { allow.disabled = deny.disabled = true; hub.decide({session: s.info.id, requestId: e.requestId, allow: value}).catch(error => { showError(error); allow.disabled = deny.disabled = false; }); };
        allow.addEventListener('click', () => decide(true)); deny.addEventListener('click', () => decide(false));
        s.approvals.set(e.requestId, {card, title: e.title});
        s.approvalsBox.append(card);
        updatePanel(s); renderTabs();
        announce(`${who} is asking: ${e.title}`);
        if (selected === s.info.id && s.panel.contains(document.activeElement)) allow.focus();
        break;
      }
      case 'approval_resolved': {
        const pending = s.approvals.get(e.requestId);
        if (pending) {
          const hadFocus = pending.card.contains(document.activeElement);
          s.approvals.delete(e.requestId);
          const verb = {allowed: 'Allowed', denied: 'Denied', cancelled: 'Cancelled'}[e.decision] || e.decision;
          pending.card.remove();
          entry(s, 'note', null, el('p', {'data-decision': e.decision, text: `${verb}: ${String(pending.title).replace(/^Allow\s+/i, '').replace(/\?$/, '')}`}));
          updatePanel(s); renderTabs();
          if (hadFocus) s.textarea.focus();
        }
        break;
      }
      case 'turn_end': {
        s.bubble = null;
        if (!e.ok && (e.error || '') !== s.lastError) entry(s, 'error', 'Problem', el('p', {text: e.error || 'The answer did not finish.'}));
        s.lastError = '';
        const cost = typeof e.costUsd === 'number' ? ` · $${e.costUsd.toFixed(2)} equivalent` : '';
        entry(s, 'note', null, el('p', {text: `${e.ok ? 'Finished' : 'Stopped'}${e.durationMs ? ` in ${(e.durationMs / 1000).toFixed(1)}s` : ''}${cost}`}));
        announce(e.ok ? `${who} finished. ${String(e.text || '').slice(0, 180)}` : `${who} stopped: ${e.error || 'no answer'}`);
        break;
      }
      case 'info': entry(s, 'note', null, el('p', {text: e.text})); break;
      case 'error':
        if (e.message === s.lastError) break;
        s.lastError = e.message; entry(s, 'error', 'Problem', el('p', {text: e.message})); announce(`${who}: ${e.message}`); break;
      case 'status': {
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
  });

  $('team-button').addEventListener('click', () => ($('team-view').hidden ? openView() : closeView()));
  $('team-close').addEventListener('click', closeView);
  $('settings-use-accounts').addEventListener('click', () => { $('api-key').value = ''; $('settings').close(); openView(); });
  $('team-pick-workspace').addEventListener('click', () => attempt(async () => { await window.overkill.pickWorkspace(); const chosen = await refreshWorkspace(); if (chosen) announce(`Workspace set to ${chosen}.`); }));
  $('team-auto-review').addEventListener('change', event => attempt(async () => { await hub.autoReview(event.target.checked); announce(event.target.checked ? 'Codex will review each lead answer, up to two fix rounds.' : 'Automatic review is off.'); }));
})();
