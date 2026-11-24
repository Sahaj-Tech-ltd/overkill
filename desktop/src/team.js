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
  let meta = {roles: {}, labels: {}}, accounts = [], sessions = new Map(), selected = null, loginName = null, lastFocus = null, previousView = null;

  function announce(text) { const region = $('team-announce'); region.textContent = ''; setTimeout(() => { region.textContent = text; }, 30); }
  function showError(message) { $('team-error').textContent = clean(message); $('team-error').hidden = !message; if (message) announce(clean(message)); }
  async function attempt(fn) { try { showError(''); return await fn(); } catch (error) { showError(error); return undefined; } }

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
    const folder = await hub.workspace();
    $('team-workspace').textContent = folder ? `Workspace: ${folder}` : 'No workspace chosen. Sessions run in the workspace you choose.';
    return folder;
  }
  async function refreshAll() {
    await attempt(async () => {
      meta = await hub.roles();
      updateRoleOptions();
      await refreshWorkspace();
      accounts = await hub.accounts();
      renderAccounts();
      for (const info of await hub.sessions()) ensureSession(info);
      renderTabs();
      for (const account of accounts) loadStatus(account.name);
    });
  }

  // -------------------------------------------------------------- accounts --
  function updateRoleOptions() {
    const provider = $('team-add-provider').value, select = $('team-add-role');
    select.replaceChildren(...(meta.roles[provider] || []).map(role => el('option', {value: role, text: meta.labels[role]})));
    $('team-add-existing-label').textContent = provider === 'claude' ? 'Use the Claude Code login already on this computer (~/.claude)' : 'Use the Codex login already on this computer (~/.codex, includes its browser and computer-use plugins)';
  }
  function renderAccounts() {
    const list = $('team-account-list');
    list.replaceChildren();
    if (!accounts.length) { list.append(el('li', {class: 'muted', text: 'No accounts yet. Add your Claude Code and Codex accounts below.'})); return; }
    for (const account of accounts) {
      const roleSelect = el('select', {id: `role-${account.name}`, 'aria-label': `Role for ${account.name}`});
      for (const role of meta.roles[account.provider] || []) roleSelect.append(el('option', {value: role, text: meta.labels[role], selected: role === account.role}));
      roleSelect.addEventListener('change', () => attempt(async () => { await hub.setRole({name: account.name, role: roleSelect.value}); announce(`${account.name} is now ${meta.labels[roleSelect.value]}.`); accounts = await hub.accounts(); renderAccounts(); for (const a of accounts) loadStatus(a.name); }).then(r => { if (r === undefined) roleSelect.value = account.role; }));
      const status = el('p', {class: 'account-status', id: `status-${account.name}`, text: 'Checking sign-in…'});
      const signIn = el('button', {type: 'button', id: `signin-${account.name}`, text: 'Sign in', 'aria-label': `Sign in ${account.name}`});
      signIn.addEventListener('click', () => openLogin(account));
      const start = el('button', {type: 'button', class: 'primary', text: 'Start session', 'aria-label': `Start a session as ${account.name}`});
      start.addEventListener('click', () => startSession(account.name, start));
      const remove = el('button', {type: 'button', class: 'subtle', text: 'Remove', 'aria-label': `Remove ${account.name}`});
      remove.addEventListener('click', () => attempt(async () => {
        if (!confirm(`Remove ${account.name} from Overkill? Its login stays on this computer and can be added again.`)) return;
        await hub.remove(account.name); announce(`${account.name} removed.`); accounts = await hub.accounts(); renderAccounts(); for (const a of accounts) loadStatus(a.name);
      }));
      list.append(el('li', {class: 'account-card', 'data-provider': account.provider},
        el('h3', {text: account.name}),
        el('p', {class: 'muted', text: `${PROVIDER[account.provider]}${account.existingLogin ? ' · this computer’s existing login' : ' · separate profile'}`}),
        status,
        el('label', {for: roleSelect.id, text: 'Role'}), roleSelect,
        el('div', {class: 'account-actions'}, start, signIn, remove)));
    }
  }
  async function loadStatus(name) {
    const result = await hub.status(name).catch(error => ({signedIn: false, detail: clean(error)}));
    const status = $(`status-${name}`), button = $(`signin-${name}`);
    if (!status || !button) return;
    status.textContent = result.signedIn ? `Signed in · ${result.detail}` : `Not signed in${result.detail && result.detail !== 'Not signed in' ? ` · ${result.detail}` : ''}`;
    status.dataset.signedIn = String(result.signedIn);
    const account = accounts.find(a => a.name === name);
    const fresh = button.cloneNode(false);
    fresh.textContent = result.signedIn ? 'Sign out' : 'Sign in';
    fresh.setAttribute('aria-label', `${fresh.textContent} ${name}`);
    fresh.addEventListener('click', () => result.signedIn ? signOut(account) : openLogin(account));
    button.replaceWith(fresh);
  }
  async function signOut(account) {
    const warning = account.existingLogin ? `\n\nThis is the login ${PROVIDER[account.provider]} itself uses on this computer, so it will be signed out there too.` : '';
    if (!confirm(`Sign out ${account.name}?${warning}`)) return;
    await attempt(async () => { const r = await hub.logout(account.name); announce(r.signedOut ? `${account.name} signed out.` : `Sign-out did not finish: ${r.detail}`); loadStatus(account.name); });
  }

  $('team-add-provider').addEventListener('change', updateRoleOptions);
  $('team-add-form').addEventListener('submit', event => {
    event.preventDefault();
    attempt(async () => {
      const account = await hub.add({name: $('team-add-name').value.trim(), provider: $('team-add-provider').value, role: $('team-add-role').value, useExistingLogin: $('team-add-existing').checked});
      $('team-add-name').value = ''; $('team-add-existing').checked = false;
      accounts = await hub.accounts(); renderAccounts(); for (const a of accounts) loadStatus(a.name);
      announce(`Added ${account.name}. Check its sign-in status before starting a session.`);
      $(`signin-${account.name}`)?.focus();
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
    button.disabled = true;
    await attempt(async () => { const info = await hub.start({name}); ensureSession(info); select(info.id, true); announce(`Started a session as ${name}.`); });
    button.disabled = false;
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
    return s;
  }
  function label(info) { return `${info.account} · ${meta.labels[info.role] || info.role}`; }
  function buildPanel(s) {
    const id = s.info.id;
    const status = el('span', {class: 'state-badge', id: `team-state-${id}`});
    const actions = el('div', {class: 'session-actions'});
    const stop = el('button', {type: 'button', text: 'Stop answer'}); stop.addEventListener('click', () => attempt(() => hub.interrupt(id)));
    const end = el('button', {type: 'button', class: 'subtle', text: 'End session'});
    end.addEventListener('click', () => attempt(async () => { await hub.close(id); s.panel.remove(); sessions.delete(id); if (selected === id) selected = null; renderTabs(); announce('Session ended.'); }));
    if (s.info.role === 'main') {
      const check = el('button', {type: 'button', text: 'Check with Codex'});
      check.addEventListener('click', () => runReview(id, 'check'));
      const red = el('button', {type: 'button', text: 'Red-team with Codex'});
      red.addEventListener('click', () => runReview(id, 'redteam'));
      actions.append(check, red);
    }
    if (s.info.role === 'reviewer') {
      const findings = el('button', {type: 'button', text: 'Send findings to lead'});
      findings.addEventListener('click', () => attempt(async () => {
        const lead = [...sessions.values()].find(x => x.info.role === 'main' && x.info.status !== 'closed');
        if (!lead) throw new Error('Start a lead builder session first.');
        await hub.findings({reviewer: id, lead: lead.info.id}); select(lead.info.id, true); announce('Findings sent to the lead.');
      }));
      actions.append(findings);
    }
    actions.append(stop, end);
    s.stop = stop;
    s.log = el('div', {class: 'team-log', role: 'log', 'aria-live': 'off', 'aria-label': `Transcript: ${label(s.info)}`, tabIndex: 0});
    s.approvalsBox = el('div', {class: 'approvals', 'aria-label': 'Waiting for your approval'});
    const textarea = el('textarea', {id: `team-input-${id}`, rows: 3, maxLength: 64000, placeholder: s.info.role === 'operator' ? 'Ask the operator to use the browser or computer…' : 'Message this agent…', 'aria-describedby': `team-hint-${id}`});
    const send = el('button', {type: 'submit', class: 'primary', text: 'Send'});
    const form = el('form', {class: 'team-composer'},
      el('label', {for: textarea.id, class: 'sr-only', text: `Message to ${s.info.account}`}), textarea,
      el('div', {class: 'composer-actions'}, el('span', {class: 'muted', id: `team-hint-${id}`, text: 'Enter sends · Shift+Enter adds a line'}), send));
    textarea.addEventListener('keydown', event => { if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) { event.preventDefault(); form.requestSubmit(); } });
    form.addEventListener('submit', event => {
      event.preventDefault();
      const text = textarea.value;
      if (!text.trim()) return;
      attempt(async () => { await hub.send({session: id, text}); textarea.value = ''; });
    });
    s.textarea = textarea; s.send = send;
    return el('section', {class: 'team-panel', role: 'tabpanel', id: `team-panel-${id}`, 'aria-labelledby': `team-tab-${id}`, hidden: true},
      el('div', {class: 'session-head'}, el('h2', {text: label(s.info)}), el('p', {class: 'muted', text: `${PROVIDER[s.info.provider]} · ${s.info.workspace}`}), status, actions),
      s.log, s.approvalsBox, form);
  }
  function updatePanel(s) {
    const st = s.info.status, badge = $(`team-state-${s.info.id}`);
    if (badge) { badge.textContent = STATUS[st] || st; badge.className = `state-badge ${st === 'running' ? 'running' : st === 'closed' ? 'cancelled' : 'completed'}`; }
    if (s.stop) s.stop.disabled = st !== 'running';
    if (s.send) s.send.disabled = s.textarea.disabled = st === 'running' || st === 'closed' || st === 'starting';
  }
  function renderTabs() {
    const tabs = $('team-tabs');
    tabs.replaceChildren();
    const list = [...sessions.values()];
    $('team-empty').hidden = list.length > 0;
    if (!selected || !sessions.has(selected)) selected = list[0]?.info.id || null;
    for (const s of list) {
      const active = s.info.id === selected;
      const tab = el('button', {type: 'button', role: 'tab', id: `team-tab-${s.info.id}`, 'aria-controls': `team-panel-${s.info.id}`, 'aria-selected': String(active), tabIndex: active ? 0 : -1, text: `${s.info.account}${s.approvals.size ? ` (${s.approvals.size} waiting)` : s.info.status === 'running' ? ' (working)' : ''}`});
      tab.addEventListener('click', () => select(s.info.id, false));
      tabs.append(tab);
      s.panel.hidden = !active;
    }
  }
  $('team-tabs').addEventListener('keydown', event => {
    const tabs = [...$('team-tabs').querySelectorAll('[role=tab]')];
    const index = tabs.indexOf(document.activeElement);
    if (index < 0) return;
    const next = {ArrowRight: index + 1, ArrowLeft: index - 1, Home: 0, End: tabs.length - 1}[event.key];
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
  function entry(s, cls, heading, body) {
    const article = el('article', {class: `team-entry ${cls}`}, heading ? el('h3', {text: heading}) : null, body);
    s.log.append(article);
    if (s.log.scrollHeight - s.log.scrollTop - s.log.clientHeight < 240) s.log.scrollTop = s.log.scrollHeight;
    return article;
  }
  function onSessionEvent(e) {
    const s = sessions.get(e.session);
    if (!s) return;
    const who = s.info.account;
    switch (e.kind) {
      case 'message': s.bubble = null; entry(s, 'user', 'You', el('pre', {text: e.text})); break;
      case 'text_delta':
        if (!s.bubble) { s.bubble = el('pre'); entry(s, 'assistant', who, s.bubble); }
        s.bubble.textContent += e.text;
        if (s.log.scrollHeight - s.log.scrollTop - s.log.clientHeight < 240) s.log.scrollTop = s.log.scrollHeight;
        break;
      case 'text_final':
        if (s.bubble) s.bubble.textContent = e.text; else if (e.text) entry(s, 'assistant', who, el('pre', {text: e.text}));
        s.bubble = null; break;
      case 'tool': {
        s.bubble = null;
        let tool = s.tools.get(e.id);
        if (!tool) {
          tool = {summary: el('summary'), input: el('pre', {class: 'tool-input'}), output: el('pre', {class: 'tool-output'})};
          tool.node = el('details', {class: 'tool team-tool'}, tool.summary, tool.input, tool.output);
          s.log.append(tool.node); s.tools.set(e.id, tool);
        }
        const state = e.status === 'running' ? 'running' : e.status === 'failed' ? 'failed' : 'done';
        tool.summary.textContent = `${e.name} — ${state}`;
        if (e.input) tool.input.textContent = e.input;
        if (e.output !== undefined) tool.output.textContent = e.output || '(no output)';
        break;
      }
      case 'approval': {
        const allow = el('button', {type: 'button', class: 'primary', text: 'Allow'});
        const deny = el('button', {type: 'button', text: 'Deny'});
        const card = el('div', {class: 'approval-card', role: 'group', 'aria-labelledby': `appr-${e.requestId}`},
          el('h3', {id: `appr-${e.requestId}`, text: `${who}: ${e.title}`}), el('pre', {text: e.detail || ''}), el('div', {class: 'account-actions'}, allow, deny));
        const decide = value => { allow.disabled = deny.disabled = true; hub.decide({session: s.info.id, requestId: e.requestId, allow: value}).catch(error => { showError(error); allow.disabled = deny.disabled = false; }); };
        allow.addEventListener('click', () => decide(true)); deny.addEventListener('click', () => decide(false));
        s.approvals.set(e.requestId, card); s.approvalsBox.append(card); renderTabs();
        announce(`${who} is asking: ${e.title}`);
        if (selected === s.info.id && s.panel.contains(document.activeElement)) allow.focus();
        break;
      }
      case 'approval_resolved': {
        const card = s.approvals.get(e.requestId);
        if (card) { const hadFocus = card.contains(document.activeElement); card.remove(); s.approvals.delete(e.requestId); renderTabs(); if (hadFocus) s.textarea.focus(); }
        if (e.decision !== 'cancelled') entry(s, 'note', null, el('p', {class: 'muted', text: `You ${e.decision} a request.`}));
        break;
      }
      case 'turn_end': {
        s.bubble = null;
        if (!e.ok && (e.error || '') !== s.lastError) entry(s, 'error', 'Problem', el('p', {text: e.error || 'The answer did not finish.'}));
        s.lastError = '';
        const cost = typeof e.costUsd === 'number' ? ` · $${e.costUsd.toFixed(2)} equivalent` : '';
        entry(s, 'note', null, el('p', {class: 'muted', text: `${e.ok ? 'Finished' : 'Stopped'}${e.durationMs ? ` in ${(e.durationMs / 1000).toFixed(1)}s` : ''}${cost}`}));
        announce(e.ok ? `${who} finished. ${String(e.text || '').slice(0, 180)}` : `${who} stopped: ${e.error || 'no answer'}`);
        break;
      }
      case 'info': entry(s, 'note', null, el('p', {class: 'muted', text: e.text})); break;
      case 'error':
        if (e.message === s.lastError) break;
        s.lastError = e.message; entry(s, 'error', 'Problem', el('p', {text: e.message})); announce(`${who}: ${e.message}`); break;
      case 'status': s.info.status = e.status; updatePanel(s); renderTabs(); break;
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
  $('team-pick-workspace').addEventListener('click', () => attempt(async () => { await window.overkill.pickWorkspace(); const folder = await refreshWorkspace(); if (folder) announce(`Workspace set to ${folder}.`); }));
  $('team-auto-review').addEventListener('change', event => attempt(async () => { await hub.autoReview(event.target.checked); announce(event.target.checked ? 'Codex will review each lead answer, up to two fix rounds.' : 'Automatic review is off.'); }));
})();
