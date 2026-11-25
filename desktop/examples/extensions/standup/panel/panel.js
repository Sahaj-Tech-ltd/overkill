'use strict';
const list = document.getElementById('sessions');
const empty = document.getElementById('empty');
const errorBox = document.getElementById('error');

async function render() {
  try {
    const sessions = await window.overkill.sessions.list();
    list.replaceChildren(...sessions.map(s => {
      const li = document.createElement('li');
      const name = document.createElement('span');
      name.textContent = `${s.account} (${s.provider})`;
      const status = document.createElement('span');
      status.className = 'status';
      status.textContent = s.status;
      li.append(name, status);
      return li;
    }));
    empty.hidden = sessions.length > 0;
    errorBox.hidden = true;
  } catch (error) {
    errorBox.textContent = error.message;
    errorBox.hidden = false;
  }
}

window.overkill.sessions.onEvent(event => { if (event.type === 'session' || event.type === 'status') render(); });
render();
