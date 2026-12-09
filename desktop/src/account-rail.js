'use strict';
// Account rail: every Claude Code and Codex account on this computer, by the
// name you gave it, one click from a chat. This is the front door; the team
// view (roles, delegation, contracts) stays behind its sidebar button.
(function () {
  const hub = window.overkillTeam;
  const rail = document.getElementById('account-rail');
  if (!hub || !rail) return;

  const PROVIDER_LABEL = {claude: 'claude', codex: 'codex'};
  let rows = [];
  let selected = '';

  function state(account, status) {
    if (status && status.signedIn === false) return 'signed-out';
    if (status && (status.busy || status.status === 'busy')) return 'busy';
    if (status && status.signedIn === true) return 'ready';
    return 'idle';
  }

  function render(accounts, statuses) {
    rows = accounts;
    rail.replaceChildren();
    if (!accounts.length) {
      const empty = document.createElement('p');
      empty.className = 'account-empty';
      empty.textContent = 'No accounts yet. Add Claude Code or Codex.';
      rail.append(empty);
      return;
    }
    for (const account of accounts) {
      const status = statuses && statuses.get(account.name);
      const row = document.createElement('button');
      row.type = 'button';
      row.className = `account-row is-${account.provider === 'codex' ? 'codex' : 'claude'}`;
      row.dataset.state = state(account, status);
      row.dataset.account = account.name;
      row.setAttribute('aria-current', String(account.name === selected));
      row.title = `${account.name} · ${account.provider}${status && status.detail ? ` · ${status.detail}` : ''}`;

      const dot = document.createElement('span');
      dot.className = 'account-dot';
      dot.setAttribute('aria-hidden', 'true');

      const name = document.createElement('span');
      name.className = 'account-name';
      name.textContent = account.name;

      const provider = document.createElement('span');
      provider.className = 'account-provider';
      provider.textContent = PROVIDER_LABEL[account.provider] || account.provider;

      row.append(dot, name, provider);
      row.addEventListener('click', () => open(account.name));
      rail.append(row);
    }
  }

  async function refresh() {
    try {
      const accounts = await hub.accounts();
      const statuses = new Map();
      await Promise.all((accounts || []).map(async (account) => {
        const status = await hub.status(account.name).catch(() => null);
        if (status) statuses.set(account.name, status);
      }));
      render(accounts || [], statuses);
      // Keep the selected account marked when a session for it is open.
      const active = document.querySelector('#sessions [aria-current="true"]');
      if (active && active.dataset.account) {
        selected = active.dataset.account;
        rail.querySelectorAll('.account-row').forEach((row) => {
          row.setAttribute('aria-current', String(row.dataset.account === selected));
        });
      }
    } catch {
      render([], new Map());
    }
  }

  async function open(name) {
    const team = window.overkillTeamView;
    if (team && typeof team.startSession === 'function') {
      selected = name;
      render(rows, new Map());
      await team.startSession(name);
      refresh();
      return;
    }
    // Team view not wired yet: open its accounts panel instead of failing.
    document.getElementById('team-button')?.click();
  }

  document.getElementById('accounts-add')?.addEventListener('click', () => {
    document.getElementById('team-button')?.click();
    // The add dialog lives in the team view; open it on the next frame.
    requestAnimationFrame(() => {
      const opener = document.getElementById('team-add-open');
      if (opener) opener.click();
      else setTimeout(() => document.getElementById('team-add-open')?.click(), 50);
    });
  });

  document.addEventListener('overkill:accounts', refresh);
  document.addEventListener('overkill:session', (event) => {
    selected = event.detail && event.detail.account ? event.detail.account : '';
    refresh();
  });

  refresh();
  setInterval(refresh, 15000);
})();
