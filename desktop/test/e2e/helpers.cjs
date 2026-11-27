'use strict';
// Real-app end-to-end helpers: launch the Electron app with throwaway data,
// accounts and Overkill home folders, add a lead account, and clean up.
const path = require('node:path'), fs = require('node:fs'), os = require('node:os');
const {execFileSync} = require('node:child_process');
const desktop = path.resolve(__dirname, '..', '..');
const {_electron} = require(path.join(desktop, 'node_modules', 'playwright'));
const electronPath = require(path.join(desktop, 'node_modules', 'electron'));

const has = (cmd, args) => { try { execFileSync(cmd, args, {stdio: 'ignore', timeout: 20000}); return true; } catch { return false; } };
const dockerReady = () => has('docker', ['version', '--format', '{{.Server.Version}}']);
const dockerImage = image => has('docker', ['image', 'inspect', image]);
// Agent turns use your real Claude Code sign-in (the "existing" profile), so
// they only run when you opt in.
const agentEnabled = () => process.env.OVERKILL_E2E_AGENT === '1';

async function launch(t, {prefix = 'ok-e2e', env: extra = {}, account = true} = {}) {
  const tmp = name => fs.mkdtempSync(path.join(os.tmpdir(), `${prefix}-${name}-`));
  const dirs = {root: tmp('acc'), data: tmp('data'), home: tmp('home'), ws: fs.realpathSync(tmp('ws'))};
  dirs.project = path.join(os.homedir(), '.claude', 'projects', dirs.ws.replace(/[^a-zA-Z0-9]/g, '-'));
  const env = {...process.env, OVERKILL_AGENT_ACCOUNTS_DIR: dirs.root, OVERKILL_DESKTOP_DATA_DIR: dirs.data, OVERKILL_HOME: dirs.home, ...extra};
  delete env.CLAUDECODE; delete env.ELECTRON_RUN_AS_NODE;
  const app = await _electron.launch({executablePath: electronPath, args: [desktop, `--overkill-profile=${dirs.data}`], cwd: desktop, env});
  const errors = [];
  t.after(async () => {
    await app.close().catch(() => {});
    for (const dir of Object.values(dirs)) fs.rmSync(dir, {recursive: true, force: true, maxRetries: 10, retryDelay: 200});
  });
  const page = await app.firstWindow();
  page.on('pageerror', e => errors.push(e.message));
  await app.evaluate(({BrowserWindow}) => BrowserWindow.getAllWindows()[0].setSize(1300, 950));
  await app.evaluate(({dialog}, dir) => { dialog.showOpenDialog = async () => ({canceled: false, filePaths: [dir]}); }, dirs.ws);
  await page.waitForSelector('#team-button');
  await page.locator('#settings[open]').waitFor({timeout: 15000}).catch(() => {});
  if (account) {
    // With no provider key the app opens the AI accounts view by itself.
    if (await page.locator('#settings[open]').count()) await page.locator('#settings-use-accounts').click(); else if (await page.locator('#team-view').isHidden()) await page.locator('#team-button').click();
    await page.getByRole('button', {name: 'Add an account'}).click();
    await page.locator('input[name=team-add-provider][value=claude]').check();
    await page.locator('#team-add-name').fill('lead');
    await page.locator('#team-add-existing').check();
    await page.locator('#team-add-form button[type=submit]').click();
    await page.locator('#team-pick-workspace').click();
  }
  return {app, page, dirs, errors};
}
const dialogError = async (page, id) => (await page.locator(`#${id}`).isVisible()) ? page.locator(`#${id}`).innerText() : '';
module.exports = {launch, dockerReady, dockerImage, agentEnabled, dialogError, desktop};
