'use strict';
// Runs in its own process. `overkill` calls go to the app, which checks them
// against "permissions" in extension.json.
const today = () => new Date().toISOString().slice(0, 10);

exports.activate = async overkill => {
  // Count finished turns per day (needs sessions.read and storage).
  overkill.sessions.onEvent(async event => {
    if (event.type !== 'turn_end' || !event.ok) return;
    const key = `turns:${today()}`;
    await overkill.storage.set(key, ((await overkill.storage.get(key)) || 0) + 1);
  });
  await overkill.commands.register('turns', async () => {
    const count = (await overkill.storage.get(`turns:${today()}`)) || 0;
    const sessions = await overkill.sessions.list();
    await overkill.ui.notify(`${count} turn${count === 1 ? '' : 's'} finished today across ${sessions.length} open session${sessions.length === 1 ? '' : 's'}.`);
    return {count, sessions: sessions.length};
  });
};
