const {app, BrowserWindow, ipcMain, dialog, safeStorage, Menu, shell, clipboard, nativeImage, Notification, protocol, session: electronSession} = require('electron');
const {AgentHub} = require('./agent-hub.cjs');
const path = require('node:path');
const fs = require('node:fs/promises');
const os = require('node:os');
const {allowLocalFiles} = require('./local-files.cjs');
const {Backend} = require('./backend.cjs');
const {validateCanvas} = require('./canvas.cjs');
const {validateUsageReconciliation} = require('./usage-reconciliation-input.cjs');
const {saveCanvasPNG}=require('./canvas-save.cjs');
const {captureCanvasSnapshot,cancelCanvasSnapshots} = require('./canvas-snapshot.cjs');
const {SettingsStore, validExclusiveKey, exclusiveSwitches, EXCLUSIVE_MANAGED} = require('./settings.cjs');
const {createDoomLauncher} = require('./doom-window.cjs');
const {StopMarker,haltOwnedWork}=require('./stop-marker.cjs');
const {validate: coordinationInput, methods: coordinationMethods} = require('./coordination.cjs');
const {profileDirectory} = require('./profile.cjs');
const {BrowserPane, pruneCaptures, normalizeAddress} = require('./browser-pane.cjs');
const {Snapshots} = require('./snapshots.cjs');
const {saveImage} = require('./attachments.cjs');
const {searchFiles} = require('./file-search.cjs');
const {Terminals} = require('./terminal.cjs');
const {Worktrees} = require('./worktrees.cjs');
const {Scheduler} = require('./scheduler.cjs');
const {PrWatcher} = require('./pr-watch.cjs');
const {GitPanel} = require('./git-panel.cjs');
const {PromptLibrary} = require('./prompts.cjs');
const {Gateways} = require('./gateways.cjs');
const {RemoteControl} = require('./remote.cjs');
const {RemoteRuns, checkTarget, publicRuntime} = require('./remote-runs.cjs');
const {ExtensionHost, createProtocolHandler} = require('./extensions.cjs');
const {loadPolicy} = require('./policy.cjs');
const {WorkflowRunner, WorkflowStore} = require('./workflows.cjs');
const {Triggers} = require('./triggers.cjs');
const {IdeBridge} = require('./ide-bridge.cjs');
const {OtelExporter, validateConfig: validateTelemetry} = require('./otel.cjs');
// Extension panels are served from overkill-ext://<name>/... into sandboxed iframes.
protocol.registerSchemesAsPrivileged([{scheme: 'overkill-ext', privileges: {standard: true, secure: true}}]);
const {Voice} = require('./voice.cjs');
const importer = require('./importer.cjs');
const {overkillEnv, ToolsPool, runOverkill, lastJSON} = require('./backend-tools.cjs');
const {LocalDatabase} = require('./database.cjs');
const {Daemon} = require('./daemon.cjs');

app.setName(require('../package.json').productName || 'Overkill');
if (process.platform === 'win32') app.setAppUserModelId('dev.overkill.desktop'); // needed for Windows notifications
try {
  const profile = profileDirectory(process.argv, {packaged: app.isPackaged});
  if (profile) {
    require('node:fs').mkdirSync(profile, {recursive: true, mode: 0o700});
    app.setPath('userData', profile);
  }
} catch (error) { console.error(error.message); app.exit(1); }
let hub, browserPane, attachmentsDir, terminals, scheduler, prWatcher, gateways, toolsPool, remote, voice, database, daemon, remoteRuns, extensions, policy, otel, workflowRunner, triggers, ideBridge;
let ideFolders = null, doom = null;
let window, backend, settings, workspace = '', busy = false, starting = true, quitting = false, quitReady = false, backendError = '';
let stopLatched=false,stopGeneration=0,stopOperation=null;
function requireWorkAdmission(){if(stopLatched)throw new Error('All agents in this app are stopped. Explicitly reconnect in Provider settings; queued requests may resume.');}
const documentPath = path.join(__dirname, 'index.html');
const isDocumentURL = allowLocalFiles([documentPath]);
const isBundledURL = allowLocalFiles(['index.html','renderer.js','history.js','workspace.js','contract-editor.js','orchestration-panel.js','request-review.js','request-agreements.js','style.css','canvas.js','canvas.css','canvas-panel.js','usage-reconciliation.js','clarification.js','flows.js','evolution.js','team.js','team.css','markdown.js','diff-view.js','chat-tools.js','harness-core.js','harness.js','git-graph.js','git-graph.css','codeintel-panel.js'].map(name => path.join(__dirname, name)));
const emit = value => { if (window && !window.isDestroyed()) window.webContents.send('desktop:event', value); };
function trusted(event) {
  if (!window || event.sender !== window.webContents || event.senderFrame !== window.webContents.mainFrame || !isDocumentURL(event.senderFrame.url)) throw new Error('Untrusted desktop request.');
}
function register(channel, fn) {
  ipcMain.handle(channel, async (event, ...args) => { trusted(event); return fn(...args); });
}
function sessionID(value) {
  if (typeof value !== 'string' || !/^[\w-]{1,128}$/.test(value)) throw new Error('Invalid session.');
  return value;
}
async function startBackend({reconnect=false,generation=stopGeneration}={}) {
  if (quitting || (stopLatched&&!reconnect)) return;
  backendError = '';
  const saved = await settings.read();
  if (!saved || quitting || generation!==stopGeneration) return;
  await backend.start(saved);
  if(generation!==stopGeneration){await backend.stop();throw new Error('Backend startup was cancelled by Stop all agents.');}
}
async function state() {
  const publicSettings = await settings.publicSettings();
  return {ready: !!backend.credentials&&!stopLatched, starting:starting&&!stopLatched, settings: publicSettings, workspace, stopped:stopLatched, error: backendError};
}
function makeWindow() {
  window = new BrowserWindow({width: 1180, height: 820, minWidth: 840, minHeight: 600, title: 'Overkill', backgroundColor: '#151719', webPreferences: {preload: path.join(__dirname, 'preload.cjs'), sandbox: true, contextIsolation: true, nodeIntegration: false, webSecurity: true}});
  window.webContents.setWindowOpenHandler(() => ({action: 'deny'}));
  window.webContents.on('will-navigate', event => event.preventDefault());
  window.webContents.on('will-attach-webview', event => event.preventDefault());
  window.webContents.session.setPermissionRequestHandler((_contents, _permission, callback) => callback(false));
  window.webContents.session.setPermissionCheckHandler(() => false);
  window.webContents.session.webRequest.onBeforeRequest((details, callback) => {
    callback({cancel: !isBundledURL(details.url) && !details.url.startsWith('overkill-ext://')});
  });
  // Page zoom (Ctrl/Cmd + = / - / 0 in the page), remembered between launches.
  window.webContents.on('did-finish-load', async () => { try { const {level} = JSON.parse(await fs.readFile(zoomFile(), 'utf8')); if (Number.isFinite(level)) window.webContents.setZoomLevel(Math.max(-3, Math.min(4, level))); } catch {} });
  window.loadFile(documentPath);
  browserPane = new BrowserPane({window, captureDir: attachmentsDir, emit: value => { if (window && !window.isDestroyed()) window.webContents.send('desktop:browser-event', value); }});
  window.on('closed', () => { browserPane = null; doom?.close(); });
}
const zoomFile = () => path.join(app.getPath('userData'), 'zoom.json');
async function applyZoom(change) {
  if (!window || window.isDestroyed()) return {percent: 100};
  const current = window.webContents.getZoomLevel();
  const level = change === 'reset' ? 0 : Math.max(-3, Math.min(4, Math.round((current + (change === 'in' ? 0.5 : -0.5)) * 2) / 2));
  window.webContents.setZoomLevel(level);
  await fs.writeFile(zoomFile(), JSON.stringify({level})).catch(() => {});
  return {percent: Math.round(window.webContents.getZoomFactor() * 100)};
}
const pane = () => { if (!browserPane) throw new Error('The browser is not available.'); return browserPane; };
if (!app.requestSingleInstanceLock()) app.quit();
else {
  app.on('second-instance', () => { if (window) { if (window.isMinimized()) window.restore(); window.show(); window.focus(); } });
  app.whenReady().then(async () => {
    const home = app.getPath('userData');
    await fs.mkdir(home, {recursive: true, mode: 0o700});
    settings = new SettingsStore(home, safeStorage);
    const stopMarker=new StopMarker(home);
    try{stopLatched=await stopMarker.read();if(stopLatched)backendError='All agents in this app remain stopped. Explicitly reconnect in Provider settings; queued requests may resume.';}catch(error){stopLatched=true;backendError='Could not validate the saved stop marker. Automatic startup is blocked; explicitly reconnect in Provider settings. '+error.message;}
    const resources = app.isPackaged ? process.resourcesPath : process.env.OVERKILL_DESKTOP_RESOURCES || path.resolve(__dirname, '../../.cache/desktop-resources');
    backend = new Backend({executable: path.join(resources, 'bin', process.platform === 'win32' ? 'overkill.exe' : 'overkill'), postgresBin: path.join(resources, 'postgres/bin'), home: path.join(home, 'backend'), onExit: () => { backendError = 'The backend stopped. Open settings and reconnect to restart it.'; emit({type: 'backend_exit', message: backendError}); }});
    attachmentsDir = path.join(home, 'attachments');
    void pruneCaptures(attachmentsDir);
    hub = new AgentHub({attachmentsDir, stateDir: path.join(home, 'agent-hub'), snapshots: new Snapshots({root: path.join(home, 'snapshots')}), worktrees: new Worktrees({root: path.join(home, 'worktrees')}), version: app.getVersion(), overkillExecutable: path.join(resources, 'bin', process.platform === 'win32' ? 'overkill.exe' : 'overkill'), openExternal: url => shell.openExternal(url)});
    hub.on('event', value => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', value); });
    // Tell the person when an answer finishes or needs approval while the app is in the background.
    hub.on('event', value => {
      if (value?.type !== 'session_event' || !window || window.isDestroyed() || window.isFocused()) return;
      const e = value.event, s = hub.sessions.get(e.session);
      if (!s) return;
      let title = '', body = '';
      if (e.kind === 'approval') { title = `${s.account.name} needs your approval`; body = String(e.title || 'Approve a tool use'); }
      else if (e.kind === 'turn_end' && !s.queue?.length) { title = e.ok ? `${s.account.name} finished` : `${s.account.name} stopped`; body = String(e.ok ? e.text || 'The answer is ready.' : e.error || 'The answer did not finish.'); }
      else return;
      window.flashFrame(true);
      if (!Notification.isSupported()) return;
      const note = new Notification({title, body: body.replace(/\s+/g, ' ').slice(0, 180), silent: e.kind !== 'approval'});
      note.on('click', () => { if (window && !window.isDestroyed()) { if (window.isMinimized()) window.restore(); window.show(); window.focus(); window.webContents.send('desktop:hub-event', {type: 'focus_session', session: e.session}); } });
      note.show();
    });
    const hubCalls = {
      roles: () => hub.roles(), accounts: () => hub.accounts(), status: name => hub.status(name),
      add: input => hub.addAccount(input), setRole: input => hub.setRole(input), remove: name => hub.removeAccount(name),
      login: input => hub.login(input), loginCode: input => hub.submitLoginCode(input), loginCancel: name => hub.cancelLogin(name),
      openSignIn: url => hub.openSignInPage(url), logout: name => hub.logout(name),
      sessions: () => hub.listSessions(),
      backlog: id => hub.backlog(id), setRestartResume: mode => hub.setRestartResume(mode), accountUsage: () => hub.accountUsage(),
      start: input => hub.startSession({name: input?.name, workspace, worktree: input?.worktree === true, ...(input?.name === 'auto' ? {provider: input?.provider === 'codex' ? 'codex' : 'claude'} : {}), ...(input?.runtime ? {runtime: String(input.runtime)} : {})}),
      runtimes: () => hub.runtimes(), saveRuntime: input => hub.saveRuntime(input && typeof input === 'object' ? {...input} : {}), removeRuntime: name => hub.removeRuntime(String(name || '')), testRuntime: input => hub.testRuntime({runtime: input?.runtime, account: input?.account, workspace}),
      worktreeStatus: id => hub.worktreeStatus(id), worktreeMerge: id => hub.mergeWorktree(id),
      worktreeRemove: input => hub.removeWorktree({session: input?.session, force: input?.force === true}),
      reveal: async id => { const s = hub.session(id); const r = await shell.openPath(s.workspace); if (r) throw new Error(r); return {opened: true}; },
      history: input => hub.history({workspace, archived: input?.archived === true}),
      historyUpdate: input => hub.updateHistory({account: input?.account, id: input?.id, name: input?.name, archived: input?.archived}),
      resume: input => hub.resumeSession({name: input?.name, id: input?.id, workspace}),
      fork: id => hub.forkSession({session: id}),
      files: async query => { if (!workspace) return []; return searchFiles(workspace, typeof query === 'string' ? query : ''); },
      rewindPreview: id => hub.previewRewind({id}), rewind: id => hub.rewindFiles({id}),
      bots: () => hub.bots(), saveBot: input => hub.saveBot(input && typeof input === 'object' ? {...input} : {}), removeBot: name => hub.removeBot(String(name || '')), startBot: input => hub.startBot({bot: input?.bot, workspace}),
      draftSkill: id => hub.draftSkill(id), saveSkill: input => hub.saveSkill({name: input?.name, content: input?.content, scope: input?.scope, session: input?.session, overwrite: input?.overwrite === true}), setAutoSkills: on => hub.setAutoSkills(on === true),
      policies: () => hub.policies(), setPolicy: input => hub.setPolicy(input && typeof input === 'object' ? {...input} : {}),
      toggles: () => hub.toggles(),
      setDefaultModes: input => hub.setDefaultModes(input && typeof input === 'object' ? {claude: input.claude, codex: input.codex} : {}), modeChoices: () => hub.modeChoices(),
      startTeam: input => hub.startTeam({orchestrator: input?.orchestrator, workers: Array.isArray(input?.workers) ? input.workers.map(String) : undefined, approvals: input?.approvals, goal: typeof input?.goal === 'string' ? input.goal : '', workspace}),
      stopTeam: input => hub.stopTeam(String(input?.id || ''), {closeWorkers: input?.closeWorkers === true}), teams: () => hub.teams(),
      startRoom: input => hub.startRoom({members: input?.members, name: input?.name}), roomSay: input => hub.roomSay({room: input?.room, text: input?.text}), stopRoom: id => hub.stopRoom(id),
      startDebate: input => hub.startDebate({a: input?.a, b: input?.b, topic: input?.topic, rounds: input?.rounds}), stopDebate: id => hub.stopDebate(id),
      startLoop: input => hub.startLoop({session: input?.session, prompt: input?.prompt, until: input?.until, max: input?.max, follow: input?.follow}), stopLoop: id => hub.stopLoop(id), loopState: id => hub.loopState(id),
      startGoal: input => hub.startGoal({session: input?.session, goal: input?.goal, max: input?.max}),
      sessionLimits: id => hub.sessionLimits(id), setSessionLimits: input => hub.setSessionLimits({session: input?.session, usd: input?.usd, toolCalls: input?.toolCalls}),
      answer: input => hub.answer({session: input?.session, requestId: input?.requestId, answers: input?.answers, dismiss: input?.dismiss === true}),
      reviewPlan: input => hub.reviewPlan({session: input?.session, requestId: input?.requestId, approve: input?.approve === true, feedback: input?.feedback, mode: input?.mode}),
      setAutoResume: on => hub.setAutoResume(on !== false), cancelResume: id => hub.cancelResume(id), setSafetyHooks: on => hub.setSafetyHooks(on !== false),
      startFanOut: input => hub.startFanOut({prompt: input?.prompt, items: input?.items, accounts: input?.accounts, concurrency: input?.concurrency, worktrees: input?.worktrees === true, workspace}),
      exportTrajectories: async input => {
        const r = await hub.exportTrajectories({workspace, format: input?.format});
        if (!r.count) throw new Error(r.errors.length ? `Nothing to export. ${r.errors[0]}` : 'There are no saved conversations in this workspace yet.');
        const selected = await dialog.showSaveDialog(window, {title: 'Export conversations for training', defaultPath: `overkill-${r.format}.jsonl`, filters: [{name: 'JSON Lines', extensions: ['jsonl']}]});
        if (selected.canceled || !selected.filePath) return {saved: false};
        await fs.writeFile(selected.filePath, r.jsonl, 'utf8');
        return {saved: true, path: selected.filePath, count: r.count, errors: r.errors};
      },
      securityScan: input => hub.securityScan({workspace, audits: input?.audits === true, review: input?.review === true}),
      plugins: input => hub.plugins({account: input?.account}),
      pluginAction: input => hub.pluginAction({account: input?.account, action: input?.action, plugin: input?.plugin, source: input?.source, name: input?.name, scope: input?.scope, acceptCommand: input?.acceptCommand, workspace}),
      fanOutState: id => hub.fanOutState(id), stopFanOut: id => hub.stopFanOut(id), fanOutMarkdown: id => hub.fanOutMarkdown(id),
      startBestOf: input => hub.startBestOf({prompt: input?.prompt, accounts: input?.accounts, workspace}), bestOfState: id => hub.bestOfState(id), pickBestOf: input => hub.pickBestOf({id: input?.id, session: input?.session}), discardBestOf: id => hub.discardBestOf(id),
      compact: id => hub.compact(id), usage: input => hub.usageLedger({days: input?.days}),
      changeDiff: input => hub.changeDiff({id: input?.id, path: input?.path}),
      saveImage: input => saveImage(attachmentsDir, input, {preview: bytes => {
        const image = nativeImage.createFromBuffer(bytes);
        if (image.isEmpty()) return '';
        return image.resize({width: Math.min(240, image.getSize().width)}).toDataURL();
      }}),
      undoChanges: input => hub.undoChanges({id: input?.id, force: input?.force === true, path: typeof input?.path === 'string' ? input.path : null}),
      historySearch: input => hub.searchHistory({workspace, query: input?.query}),
      send: input => hub.send(input), unqueue: input => hub.unqueue({session: input?.session, id: input?.id, steer: input?.steer === true}), interrupt: id => hub.interrupt(id), options: id => hub.sessionOptions(id), configure: input => hub.configure(input), decide: input => hub.decide({session: input?.session, requestId: input?.requestId, allow: input?.allow === true, always: input?.always === true}), removeRule: input => hub.removeRule({session: input?.session, key: input?.key}), close: id => hub.closeSession(id),
      review: input => hub.review(input), findings: input => hub.sendFindings(input), autoReview: value => hub.setAutoReview(value),
      workspace: () => workspace,
    };
    for (const [name, fn] of Object.entries(hubCalls)) register(`desktop:hub:${name}`, fn);
    // Sessions open when the app last quit (or crashed) come back; orphaned CLIs are stopped first.
    // While the stop latch is set nothing continues on its own: sessions come back as resumable.
    hub.recover({autoResume: !stopLatched}).catch(error => console.warn('[agent-hub] recovery failed:', error));
    const browserCalls = {
      bounds: input => pane().setBounds(input), navigate: url => pane().navigate(url),
      go: action => pane().go(String(action)), close: () => pane().close(), capture: () => pane().capture(), state: () => pane().state(),
    };
    for (const [name, fn] of Object.entries(browserCalls)) register(`desktop:browser:${name}`, fn);
    terminals = new Terminals();
    terminals.on('event', value => { if (window && !window.isDestroyed()) window.webContents.send('desktop:terminal-event', value); });
    const termId = id => { if (typeof id !== 'string' || !/^t\d{1,6}$/.test(id)) throw new Error('Unknown terminal.'); return id; };
    const terminalCalls = {
      run: input => terminals.run(typeof input === 'string' ? {cwd: workspace, command: input} : {cwd: hub.session(input?.session).workspace, command: input?.command}), list: () => terminals.list(),
      output: id => terminals.output(termId(id)), input: input => terminals.input({id: termId(input?.id), text: input?.text}),
      kill: id => terminals.kill(termId(id)), remove: id => terminals.remove(termId(id)),
    };
    for (const [name, fn] of Object.entries(terminalCalls)) register(`desktop:terminal:${name}`, fn);
    // Scheduled prompts go to the account's open session in that workspace, or a new one.
    scheduler = new Scheduler({file: path.join(home, 'schedules.json')});
    scheduler.on('change', items => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'schedules', items}); });
    scheduler.on('fire', async item => {
      if (!(await fs.stat(item.workspace).catch(() => null))?.isDirectory()) throw new Error('The workspace folder is gone.');
      const same = s => s.account.name === item.account && s.status !== 'closed' && !s.worktree && path.resolve(s.workspace) === path.resolve(item.workspace);
      let id = [...hub.sessions.values()].find(same)?.id;
      if (!id) id = (await hub.startSession({name: item.account, workspace: item.workspace})).id;
      const r = await hub.send({session: id, text: item.prompt});
      if (Notification.isSupported() && window && !window.isDestroyed() && !window.isFocused()) {
        const note = new Notification({title: `Scheduled prompt sent to ${item.account}`, body: item.prompt.replace(/\s+/g, ' ').slice(0, 160), silent: true});
        note.on('click', () => { if (window && !window.isDestroyed()) { window.show(); window.focus(); window.webContents.send('desktop:hub-event', {type: 'focus_session', session: id}); } });
        note.show();
      }
      return {text: r.queued ? 'queued behind the current answer' : 'sent'};
    });
    await scheduler.load();
    scheduler.start();
    const scheduleId = id => { if (typeof id !== 'string' || !/^s[0-9a-f]{12}$/.test(id)) throw new Error('Unknown schedule.'); return id; };
    const scheduleCalls = {
      list: () => scheduler.list(),
      add: input => scheduler.add({account: input?.account, prompt: input?.prompt, repeat: input?.repeat, at: input?.at, minutes: input?.minutes, time: input?.time, workspace}),
      remove: id => scheduler.remove(scheduleId(id)),
      enable: input => scheduler.setEnabled(scheduleId(input?.id), input?.enabled === true),
      run: id => scheduler.runNow(scheduleId(id)),
    };
    for (const [name, fn] of Object.entries(scheduleCalls)) register(`desktop:schedule:${name}`, fn);
    // PR agent: GitHub events (red CI, review comments, conflicts, new PRs) become
    // prompts for an account's open session in that workspace, or a new one.
    prWatcher = new PrWatcher({file: path.join(home, 'pr-watches.json')});
    prWatcher.on('change', items => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'pr_watches', items}); });
    prWatcher.on('trigger', async e => {
      const say = text => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'notice', text}); };
      if (!['checks_failed', 'review_comments', 'conflict', 'new_pr'].includes(e.event)) { say(`PR #${e.pr?.number} was ${e.event}. Stopped watching it.`); return; }
      try {
        const same = s => s.account.name === e.account && s.status !== 'closed' && path.resolve(s.workspace) === path.resolve(e.workspace);
        let id = [...hub.sessions.values()].find(same)?.id;
        if (!id) id = (await hub.startSession({name: e.account, workspace: e.workspace})).id;
        await hub.send({session: id, text: e.text});
        const what = {checks_failed: 'CI failed', review_comments: 'new review comments', conflict: 'a merge conflict', new_pr: 'a new PR to review'}[e.event];
        say(`PR #${e.pr?.number}: ${what}. Sent to ${e.account}.`);
        if (Notification.isSupported() && window && !window.isDestroyed() && !window.isFocused()) {
          const note = new Notification({title: `PR #${e.pr?.number}: ${what}`, body: `Sent to ${e.account}. ${e.pr?.title || ''}`.slice(0, 160), silent: true});
          note.on('click', () => { if (window && !window.isDestroyed()) { window.show(); window.focus(); window.webContents.send('desktop:hub-event', {type: 'focus_session', session: id}); } });
          note.show();
        }
      } catch (error) { say(`PR #${e.pr?.number}: could not hand it to ${e.account}: ${error.message}`); }
    });
    await prWatcher.load();
    prWatcher.start();
    const watchId = id => { if (typeof id !== 'string' || !prWatcher.get(id)) throw new Error('Unknown watch.'); return id; };
    const prCalls = {
      list: () => prWatcher.list(),
      add: input => prWatcher.add({kind: input?.kind === 'repo' ? 'repo' : 'pr', workspace, account: input?.account, number: input?.number === undefined ? undefined : Number(input.number), allowPush: input?.allowPush === true, includeDrafts: input?.includeDrafts === true}),
      update: input => prWatcher.update(watchId(input?.id), {...(typeof input?.enabled === 'boolean' ? {enabled: input.enabled} : {}), ...(typeof input?.allowPush === 'boolean' ? {allowPush: input.allowPush} : {}), ...(typeof input?.account === 'string' ? {account: input.account} : {})}),
      remove: id => prWatcher.remove(watchId(id)),
      poll: id => prWatcher.pollNow(watchId(id)),
    };
    for (const [name, fn] of Object.entries(prCalls)) register(`desktop:prwatch:${name}`, fn);
    // Dev server check: after a turn changes files, load the workspace's dev
    // server in the browser pane and send console errors and failed requests
    // back to the session (at most 3 automatic rounds in a row).
    const devFile = path.join(home, 'devcheck.json');
    const readDev = async () => { try { return JSON.parse(await fs.readFile(devFile, 'utf8')) || {}; } catch { return {}; } };
    const devFor = async ws => (await readDev())[path.resolve(ws || '')] || {url: '', auto: false};
    const devRounds = new Map();
    const runDevCheck = async url => { const r = await pane().check(url); if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'devcheck', result: {...r, preview: ''}}); return r; };
    hub.on('event', value => {
      const e = value?.event;
      if (value?.type === 'session_event' && e?.kind === 'message' && e.role === 'user' && !String(e.text || '').startsWith('Overkill loaded the dev server')) devRounds.delete(e.session);
      if (value?.type !== 'session_event' || e?.kind !== 'changes') return;
      const s = hub.sessions.get(e.session);
      if (!s || s.role === 'reviewer' || s.fanOut || s.bestOf) return;
      devFor(s.workspace).then(async cfg => {
        if (!cfg.auto || !cfg.url || !browserPane) return;
        const r = await runDevCheck(cfg.url);
        if (r.ok) { s.out({kind: 'info', text: `Dev server check passed: ${r.url}`}); devRounds.delete(s.id); return; }
        const n = (devRounds.get(s.id) || 0) + 1;
        if (n > 3) { s.out({kind: 'info', text: `Dev server still shows ${r.problems.length} problem(s) after 3 automatic rounds; not sending more. Open the browser pane to look.`}); return; }
        devRounds.set(s.id, n);
        const text = `Overkill loaded the dev server at ${r.url} after your changes and found ${r.problems.length} problem(s):\n\n${r.problems.map(p => `- ${p}`).join('\n')}\n\nFix them. A screenshot is attached.`;
        await hub.send({session: s.id, text, ...(r.screenshot ? {images: [r.screenshot]} : {})});
      }).catch(error => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'notice', text: `Dev server check failed: ${error.message}`}); });
    });
    const devCalls = {
      get: () => devFor(workspace),
      set: async input => {
        if (!workspace) throw new Error('Choose a workspace folder first.');
        const url = String(input?.url || '').trim();
        if (url) normalizeAddress(url);
        const all = await readDev();
        all[path.resolve(workspace)] = {url, auto: input?.auto === true && !!url};
        await fs.writeFile(devFile, JSON.stringify(all, null, 2), {mode: 0o600});
        return all[path.resolve(workspace)];
      },
      run: async input => runDevCheck(String(input?.url || (await devFor(workspace)).url || '')),
    };
    for (const [name, fn] of Object.entries(devCalls)) register(`desktop:devcheck:${name}`, fn);
    // Source control for the workspace, or the selected session's worktree.
    const gitPanel = new GitPanel();
    const gitDir = input => input?.session ? hub.session(String(input.session)).workspace : workspace;
    const gitCalls = {
      status: input => gitPanel.status(gitDir(input)),
      diff: input => gitPanel.diff(gitDir(input), typeof input?.path === 'string' ? input.path : undefined),
      discard: input => gitPanel.discard(gitDir(input), input?.path),
      commit: input => gitPanel.commit(gitDir(input), {message: input?.message}),
      pull: input => gitPanel.pull(gitDir(input)),
      push: input => gitPanel.push(gitDir(input)),
      pr: input => gitPanel.createPr(gitDir(input), {title: input?.title, body: input?.body, draft: input?.draft === true}),
      draftMessage: async input => {
        const {text} = await gitPanel.diff(gitDir(input));
        if (!text.trim()) throw new Error('There are no changes to describe.');
        return hub.oneShot({prompt: 'Write a git commit message for the diff on stdin: a short imperative subject line (at most 72 characters), then a blank line and a few short lines on what changed and why if useful. Reply with only the message, no code fences.', input: text.slice(0, 120000)});
      },
    };
    for (const [name, fn] of Object.entries(gitCalls)) register(`desktop:git:${name}`, fn);
    require('./git-ipc.cjs').registerGitTools({register, gitDir, hub, home, prWatcher: () => prWatcher, openExternal: url => shell.openExternal(url)});
    gateways = new Gateways({dir: home, hub, executable: hub.overkillExecutable, encryption: safeStorage});
    gateways.on('event', event => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', event); });
    const gatewayCalls = {
      channels: () => gateways.channels(),
      state: () => gateways.state(),
      save: input => gateways.save(input && typeof input === 'object' ? {account: input.account, workspace: input.workspace, channels: input.channels, vision: input.vision} : {}),
      start: () => { if (policy?.disabled('gateways')) throw new Error("Your administrator's machine policy turns gateways off."); return gateways.start(); },
      stop: () => gateways.stop(),
      pairing: () => gateways.pairing(),
      approve: input => gateways.approve(input),
      deny: input => gateways.deny(input),
      remove: input => gateways.remove(input),
      unblock: input => gateways.unblock(input),
    };
    for (const [name, fn] of Object.entries(gatewayCalls)) register(`desktop:gateway:${name}`, fn);
    // Overkill's own tools for the desktop panels (memory, standing orders, playbooks, journal…).
    toolsPool = new ToolsPool({executable: hub.overkillExecutable, session: 'desktop'});
    const PANEL_TOOLS = new Set(['alarm_set', 'standing_order_list', 'standing_order_add', 'standing_order_remove', 'standing_order_toggle', 'learnings_search', 'record_learning', 'playbook_list', 'segment_list', 'segment_load', 'segment_delete', 'tag_list', 'tag_remove', 'task_list', 'journal_search', 'journal_timeline', 'failhypo_search', 'alarm_list', 'alarm_cancel', 'automation_list', 'cron_list', 'regression_list', 'checkpoint_list', 'skill_extract', 'overkill_introspect']);
    register('desktop:tools:call', input => {
      const name = String(input?.name || '');
      if (!PANEL_TOOLS.has(name)) throw new Error('That tool is not available here.');
      const args = input?.args && typeof input.args === 'object' && !Array.isArray(input.args) ? input.args : {};
      return toolsPool.get(workspace).call(name, args);
    });
    register('desktop:tools:list', async () => (await toolsPool.get(workspace).tools()).map(t => ({name: t.name, description: t.description})));
    // Code search & docs panel (codeintel-panel.cjs): `overkill index|search|docs --json` for the workspace.
    const codeIntel = require('./codeintel-panel.cjs'), codeIntelCalls = codeIntel.CodeIntelPanel.forExecutable(() => hub.overkillExecutable, () => workspace).handlers();
    for (const name of codeIntel.CODEINTEL_METHODS) register(`desktop:codeintel:${name}`, codeIntelCalls[name]);
    // Local database and the automation daemon.
    hub.overkillEnv = overkillEnv;
    const sendAuto = () => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'daemon', state: daemon.state()}); };
    database = new LocalDatabase({dir: home, env: overkillEnv, encryption: safeStorage, ...(process.env.OVERKILL_DESKTOP_DB_CONTAINER ? {container: process.env.OVERKILL_DESKTOP_DB_CONTAINER} : {})});
    daemon = new Daemon({executable: hub.overkillExecutable, env: overkillEnv, onChange: sendAuto});
    const dbChanged = async promise => { const before = overkillEnv.DATABASE_URL; const state = await promise; if (overkillEnv.DATABASE_URL !== before) toolsPool.closeAll(); return state; };
    database.state().then(() => { if (overkillEnv.DATABASE_URL) toolsPool.closeAll(); }).catch(() => {});
    const dbCalls = {
      state: () => dbChanged(database.state()),
      start: () => dbChanged(database.start()),
      stop: async () => { await daemon.stop(); return dbChanged(database.stop()); },
      pull: () => database.pull(),
      useExternal: url => dbChanged(database.useExternal(url)),
      forget: () => dbChanged(database.forget()),
    };
    for (const [name, fn] of Object.entries(dbCalls)) register(`desktop:db:${name}`, fn);
    const daemonCalls = {state: () => daemon.state(), start: () => daemon.start(), stop: () => daemon.stop()};
    for (const [name, fn] of Object.entries(daemonCalls)) register(`desktop:daemon:${name}`, fn);
    const overkillHome = () => process.env.OVERKILL_HOME || (process.platform === 'win32' && process.env.LOCALAPPDATA ? path.join(process.env.LOCALAPPDATA, 'overkill') : path.join(os.homedir(), '.overkill'));
    // Built-in flags (internal/features/builtin.go) plus any in features.toml.
    const FEATURE_INFO = {speculation: 'Predict the next action after each turn of Overkill’s own agent (one extra model call per turn).', impossible_probe: 'The daemon runs honesty probes against the configured model every 15 minutes.', blast_radius: 'Before a plan, list the call sites of the symbols it changes; after edits, warn about references left unedited (Claude Code sessions).'};
    async function readFeatures() {
      let text = ''; try { text = await fs.readFile(path.join(overkillHome(), 'features.toml'), 'utf8'); } catch {}
      const found = {}; let current = '';
      for (const line of text.split(/\r?\n/)) {
        const section = /^\s*\[([a-z][a-z0-9_]*)\]\s*$/.exec(line); if (section) { current = section[1]; found[current] = found[current] || false; continue; }
        const d = /^\s*default\s*=\s*(true|false)\s*$/.exec(line); if (current && d) found[current] = d[1] === 'true';
      }
      const names = [...new Set([...Object.keys(FEATURE_INFO), ...Object.keys(found)])];
      return names.map(name => ({name, on: !!found[name], description: FEATURE_INFO[name] || ''}));
    }
    const soulFile = () => path.join(overkillHome(), 'memories', 'soul.md');
    hub.overkillHome = overkillHome();
    hub.journalDir = path.join(overkillHome(), 'journal');
    register('desktop:import:scan', () => importer.scan({home: os.homedir(), overkillHome: overkillHome()}));
    register('desktop:import:apply', input => importer.apply({items: Array.isArray(input?.items) ? input.items.map(String).slice(0, 500) : [], home: os.homedir(), overkillHome: overkillHome()}));
    register('desktop:soul:read', async () => { try { return {text: await fs.readFile(soulFile(), 'utf8'), path: soulFile()}; } catch { return {text: '', path: soulFile()}; } });
    register('desktop:soul:write', async text => {
      if (typeof text !== 'string' || text.length > 65536) throw new Error('soul.md must be text under 64 KB.');
      await fs.mkdir(path.dirname(soulFile()), {recursive: true});
      await fs.writeFile(soulFile(), text, 'utf8');
      return {ok: true};
    });
    // Extensions, skill store, plugins, health checks and updates through the Overkill CLI.
    const ok = (args, options) => runOverkill(hub.overkillExecutable, args, {cwd: workspace || undefined, ...options});
    const word = (value, what, pattern = /^[A-Za-z0-9][A-Za-z0-9._@\/:-]{0,199}$/) => { const v = String(value || '').trim(); if (!pattern.test(v)) throw new Error(`Invalid ${what}.`); return v; };
    const cliCalls = {
      repomap: async () => { if (!workspace) throw new Error('Choose a workspace folder first.'); return (await ok(['repomap', '--tokens', '2048', workspace], {timeoutMs: 120000})).stdout; },
      extensions: async () => lastJSON((await ok(['extensions', '--json'])).stdout),
      toggleExtension: async input => { await ok(['extensions', input?.enabled ? 'enable' : 'disable', word(input?.kind, 'kind', /^[a-z]{2,20}$/), word(input?.id, 'extension')]); return lastJSON((await ok(['extensions', '--json'])).stdout); },
      doctor: async () => lastJSON((await ok(['doctor', '--json'], {timeoutMs: 180000})).stdout),
      skillSearch: async query => (await ok(['skill', 'search', word(query, 'search', /^[^\x00-\x1f-][^\x00-\x1f]{0,99}$/)])).stdout,
      skillInstall: async slug => { const r = await ok(['skill', 'install', word(slug, 'skill name')], {timeoutMs: 300000}); return r.stdout + r.stderr; },
      skillList: async () => (await ok(['skill', 'list'])).stdout,
      pluginList: async () => (await ok(['plugin', 'list'])).stdout,
      pluginInstall: async url => { const u = String(url || '').trim(); if (!/^https:\/\/[^\s]{4,300}$/.test(u)) throw new Error('Enter an https:// git URL.'); const r = await ok(['plugin', 'install', u], {timeoutMs: 300000}); return r.stdout + r.stderr; },
      pluginRemove: async name => { const r = await ok(['plugin', 'remove', word(name, 'plugin')]); return r.stdout + r.stderr; },
      pluginDoctor: async name => { const r = await ok(['plugin', 'doctor', word(name, 'plugin')]); return r.stdout + r.stderr; },
      updateCheck: async () => { const r = await ok(['update', '--check'], {timeoutMs: 60000, env: {OVERKILL_NO_UPDATE_CHECK: ''}}); return r.stdout + r.stderr; },
      modulesCheck: async () => { const r = await ok(['modules', 'check'], {timeoutMs: 120000}); return r.stdout + r.stderr; },
      features: async () => readFeatures(),
      cronList: async () => lastJSON((await ok(['cron', 'list', '--json'], {timeoutMs: 30000})).stdout) || [],
      cronAdd: async input => {
        const schedule = String(input?.schedule || '').trim(), command = String(input?.command || '').trim(), name = String(input?.name || '').trim();
        if (!/^\S+( \S+){4}$/.test(schedule)) throw new Error('Give five cron fields, e.g. 0 9 * * 1-5.');
        if (!command || command.length > 2000 || /[\r\n]/.test(command)) throw new Error('Give a one-line command.');
        const args = ['cron', 'add', '--schedule', schedule, '--command', command, '--json'];
        if (name) args.push('--name', name.slice(0, 80));
        if (input?.timezone) args.push('--timezone', word(input.timezone, 'timezone', /^[A-Za-z_]+(\/[A-Za-z0-9_+-]+){0,2}$/));
        const r = await ok(args, {timeoutMs: 30000});
        if (!r.ok) throw new Error((r.stderr || r.stdout).trim().split('\n').filter(l => !/\bWRN\b/.test(l)).pop() || 'Could not add the job.');
        return lastJSON(r.stdout);
      },
      cronAction: async input => {
        const action = String(input?.action || ''); if (!['pause', 'resume', 'rm'].includes(action)) throw new Error('Unknown action.');
        const r = await ok(['cron', action, word(input?.id, 'job id', /^[A-Za-z0-9-]{1,64}$/), '--json'], {timeoutMs: 30000});
        if (!r.ok) throw new Error((r.stderr || r.stdout).trim().split('\n').pop() || 'Failed.');
        return lastJSON(r.stdout);
      },
      cronRuns: async id => lastJSON((await ok(['cron', 'runs', word(id, 'job id', /^[A-Za-z0-9-]{1,64}$/), '--limit', '20', '--json'], {timeoutMs: 30000})).stdout) || [],
      // Sessions in the flight recorder over the last two weeks, newest first.
      journalSessions: async () => {
        const raw = path.join(overkillHome(), 'journal', 'raw');
        let files = []; try { files = (await fs.readdir(raw)).filter(f => /^\d{4}-\d{2}-\d{2}\.jsonl$/.test(f)).sort().slice(-14); } catch {}
        const byId = new Map();
        for (const f of files) {
          for (const line of (await fs.readFile(path.join(raw, f), 'utf8')).split('\n')) {
            if (!line.trim()) continue; let e; try { e = JSON.parse(line); } catch { continue; }
            if (!e.session_id) continue;
            const s = byId.get(e.session_id) || {id: e.session_id, entries: 0, first: e.timestamp, last: e.timestamp, title: '', tools: 0, errors: 0, source: e.metadata?.source || 'overkill', account: e.metadata?.account || ''};
            s.entries++; s.last = e.timestamp; if (e.type === 'tool_call') s.tools++; if (e.type === 'error') s.errors++;
            if (!s.title && e.type === 'user_input') s.title = String(e.content).slice(0, 120);
            byId.set(e.session_id, s);
          }
        }
        return [...byId.values()].sort((a, b) => String(b.last).localeCompare(String(a.last))).slice(0, 200);
      },
      journalReplay: async id => { const r = await ok(['journal', 'replay', word(id, 'session'), '--snapshot', '--speed', '0'], {timeoutMs: 60000}); return r.stdout + r.stderr; },
      journalNarrate: async id => { const r = await ok(['journal', 'narrate', word(id, 'session')], {timeoutMs: 180000}); return r.stdout + r.stderr; },
      monitorScan: async id => { const r = await ok(id ? ['monitor', 'scan', word(id, 'session')] : ['monitor', 'scan-day'], {timeoutMs: 120000}); return r.stdout + r.stderr; },
      setFeature: async input => {
        const name = word(input?.name, 'feature', /^[a-z][a-z0-9_]{0,63}$/), on = input?.on === true;
        const file = path.join(overkillHome(), 'features.toml');
        let text = ''; try { text = await fs.readFile(file, 'utf8'); } catch {}
        const lines = text ? text.split(/\r?\n/) : []; let at = lines.findIndex(l => l.trim() === `[${name}]`);
        if (at < 0) { if (lines.length && lines[lines.length - 1] !== '') lines.push(''); lines.push(`[${name}]`, `default = ${on}`); }
        else {
          let end = at + 1; while (end < lines.length && !/^\s*\[/.test(lines[end])) end++;
          const d = lines.slice(at + 1, end).findIndex(l => /^\s*default\s*=/.test(l));
          if (d >= 0) lines[at + 1 + d] = `default = ${on}`; else lines.splice(at + 1, 0, `default = ${on}`);
        }
        await fs.mkdir(path.dirname(file), {recursive: true});
        await fs.writeFile(file, lines.join('\n').replace(/\n*$/, '\n'), 'utf8');
        return readFeatures();
      },
      syncStatus: async () => { const r = await ok(['sync', 'status'], {timeoutMs: 60000}); return r.stdout + r.stderr; },
      syncPush: async () => { const r = await ok(['sync', 'push'], {timeoutMs: 300000}); return r.stdout + r.stderr; },
      syncPull: async () => { const r = await ok(['sync', 'pull'], {timeoutMs: 300000}); return r.stdout + r.stderr; },
      configShow: async () => { const r = await ok(['config', 'show'], {timeoutMs: 30000}); return r.stdout; },
      configSet: async input => {
        const key = word(input?.key, 'setting', /^[a-z][a-z0-9_]*(\.[a-z0-9_]+){0,6}$/);
        const value = String(input?.value ?? '');
        if (value.length > 4000 || /[\r\n]/.test(value)) throw new Error('Keep the value on one line, under 4,000 characters.');
        const r = await ok(['config', 'set', key, value], {timeoutMs: 30000}); return (r.stdout + r.stderr).trim() || `Set ${key}.`;
      },
      usage: async days => lastJSON((await ok(['usage', '--json', '--days', String(Math.max(1, Math.min(365, Number(days) || 30)))])).stdout),
    };
    for (const [name, fn] of Object.entries(cliCalls)) register(`desktop:cli:${name}`, fn);
    // Phone remote control: sessions, approvals and photos from a phone browser, with ntfy push.
    remote = new RemoteControl({hub, dir: home, saveImage: input => saveImage(attachmentsDir, input)});
    const sendRemote = () => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'remote', state: remote.state()}); };
    remote.on('paired', sendRemote);
    remote.on('push-error', error => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'notice', text: `Push notification failed: ${error?.message || error}`}); });
    const remoteCalls = {
      state: () => remote.state(),
      start: input => remote.start({host: input?.lan ? '0.0.0.0' : '127.0.0.1'}).then(r => { sendRemote(); return r; }),
      stop: () => Promise.resolve(remote.stop()).then(() => { sendRemote(); return remote.state(); }),
      links: () => remote.pairingUrls(),
      rotate: () => Promise.resolve(remote.rotateToken()).then(() => remote.state()),
      revoke: id => Promise.resolve(remote.revokeDevice(String(id || ''))).then(() => remote.state()),
      push: () => remote.pushSettings(),
      setPush: input => remote.setPush({ntfyTopic: input?.ntfyTopic, ntfyServer: input?.ntfyServer, enabled: input?.enabled}),
      testPush: () => remote.testPush(),
    };
    for (const [name, fn] of Object.entries(remoteCalls)) register(`desktop:remote:${name}`, fn);
    // Remote runs: a CLI started detached on an SSH host or a cloud sandbox, so it
    // keeps going while this computer is off. Cloud targets (Daytona, E2B) keep
    // their API key encrypted with the OS keychain; runs.json never holds keys.
    const targetsFile = path.join(home, 'cloud-targets.json');
    const readTargets = async () => { try { const list = JSON.parse(await fs.readFile(targetsFile, 'utf8')); return Array.isArray(list) ? list : []; } catch { return []; } };
    const decryptKey = t => { if (!t?.apiKeyEnc) return ''; if (!safeStorage.isEncryptionAvailable()) throw new Error('This computer cannot decrypt saved keys right now.'); return safeStorage.decryptString(Buffer.from(t.apiKeyEnc, 'base64')); };
    const resolveTarget = async name => {
      const cloud = (await readTargets()).find(t => t.name === name);
      if (cloud) { const {apiKeyEnc, ...rest} = cloud; return {...rest, apiKey: decryptKey(cloud)}; }
      const ssh = (await hub.runtimes()).find(r => r.name === name && r.type === 'ssh');
      if (ssh) return ssh;
      throw new Error(`There is no SSH runtime or cloud sandbox called ${name}. Add one first.`);
    };
    remoteRuns = new RemoteRuns({file: path.join(home, 'remote-runs.json'), resolveRuntime: async name => { const t = (await readTargets()).find(x => x.name === name); return t ? {apiKey: decryptKey(t)} : null; }});
    remoteRuns.on('event', event => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'remoterun_event', event}); });
    remoteRuns.on('change', runs => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'remoteruns', runs}); });
    remoteRuns.load().catch(error => console.error('remote runs:', error.message));
    const runCalls = {
      list: () => remoteRuns.list(),
      targets: async () => [
        ...(await hub.runtimes()).filter(r => r.type === 'ssh').map(r => ({name: r.name, type: 'ssh', where: r.host})),
        ...(await readTargets()).map(t => ({name: t.name, type: t.type, where: t.type === 'e2b' ? `E2B template ${t.template}` : `Daytona${t.snapshot ? ` snapshot ${t.snapshot}` : t.image ? ` image ${t.image}` : ''}`})),
      ],
      saveTarget: async input => {
        const list = await readTargets();
        const old = list.find(t => t.name === input?.name);
        const apiKey = String(input?.apiKey || '') || (old ? decryptKey(old) : '');
        const rt = checkTarget({...(input && typeof input === 'object' ? input : {}), apiKey});
        if ((await hub.runtimes()).some(r => r.name === rt.name)) throw new Error(`${rt.name} is already the name of a runtime.`);
        if (!safeStorage.isEncryptionAvailable()) throw new Error('This computer has no keychain to encrypt the API key with, so it is not saved.');
        const saved = {...publicRuntime(rt), apiKeyEnc: safeStorage.encryptString(rt.apiKey).toString('base64')};
        const next = [...list.filter(t => t.name !== rt.name), saved].sort((a, b) => a.name.localeCompare(b.name));
        await fs.writeFile(targetsFile, JSON.stringify(next, null, 2), {mode: 0o600});
        return runCalls.targets();
      },
      removeTarget: async name => {
        if (remoteRuns.list().some(r => r.runtime === name && ['starting', 'running'].includes(r.status))) throw new Error('A run on this sandbox is still going. Stop it first.');
        await fs.writeFile(targetsFile, JSON.stringify((await readTargets()).filter(t => t.name !== name), null, 2), {mode: 0o600});
        return runCalls.targets();
      },
      start: async input => remoteRuns.start({runtime: await resolveTarget(String(input?.target || '')), account: input?.account || 'remote', provider: input?.provider, model: input?.model, permissionMode: input?.permissionMode, workspace: input?.workspace, prompt: input?.prompt}),
      continue: input => remoteRuns.continue(String(input?.id || ''), String(input?.prompt || '')),
      stop: id => remoteRuns.stop(String(id || '')),
      remove: input => remoteRuns.remove(String(input?.id || ''), {force: input?.force === true}),
      history: id => remoteRuns.history(String(id || '')),
    };
    for (const [name, fn] of Object.entries(runCalls)) register(`desktop:remoteruns:${name}`, fn);
    // Workflows: saved multi-step runs (prompts, fan-outs, judges, shell, if)
    // across accounts. Webhook triggers start a workflow or send a prompt when
    // something POSTs to their secret loopback URL.
    const workflowStore = new WorkflowStore({userDir: path.join(home, 'workflows')});
    workflowRunner = new WorkflowRunner({hub});
    workflowRunner.on('run', run => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'workflow_run', run}); });
    const runWorkflow = async ({name, inputs, workspace: ws, allowShell}) => {
      const where = ws || workspace;
      if (!where) throw new Error('Choose a workspace folder first.');
      const {workflow} = await workflowStore.get({workspace: where, name});
      return workflowRunner.run(workflow, {inputs, workspace: where, allowShell: allowShell === true});
    };
    const runPrompt = async ({account, prompt, workspace: ws}) => {
      const where = ws || workspace;
      if (!where || !(await fs.stat(where).catch(() => null))?.isDirectory()) throw new Error('Choose a workspace folder first.');
      const same = s => s.account.name === account && s.status !== 'closed' && !s.worktree && path.resolve(s.workspace) === path.resolve(where);
      let id = [...hub.sessions.values()].find(same)?.id;
      if (!id) id = (await hub.startSession({name: account, workspace: where})).id;
      await hub.send({session: id, text: prompt});
      return {session: id};
    };
    const triggersPortFile = path.join(home, 'triggers-port.json');
    let triggerPort = 8790;
    try { triggerPort = JSON.parse(await fs.readFile(triggersPortFile, 'utf8')).port || 8790; } catch {}
    triggers = new Triggers({file: path.join(home, 'triggers.json'), port: triggerPort, runWorkflow, runPrompt});
    triggers.on('change', list => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'triggers', list}); });
    triggers.on('fire', fire => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'trigger_fire', fire}); });
    const startTriggers = async () => {
      if (triggers.server) return;
      try { await triggers.start(); }
      catch (error) {
        if (error.code !== 'EADDRINUSE') throw error;
        triggers.port = 0; const {port} = await triggers.start();
        await fs.writeFile(triggersPortFile, JSON.stringify({port}), {mode: 0o600});
      }
    };
    triggers.load().then(list => (list.length ? startTriggers() : null)).catch(error => console.error('triggers:', error.message));
    const flowCalls = {
      list: () => workflowStore.list({workspace}),
      get: name => workflowStore.get({workspace, name: String(name || '')}),
      save: input => workflowStore.save({workspace, scope: input?.scope === 'user' ? 'user' : 'project', workflow: input?.workflow}),
      remove: input => workflowStore.remove({workspace, scope: input?.scope === 'user' ? 'user' : 'project', name: input?.name}),
      run: input => runWorkflow({name: String(input?.name || ''), inputs: input?.inputs, allowShell: input?.allowShell === true}),
      stop: id => workflowRunner.stop(String(id || '')),
      runs: () => workflowRunner.list(),
    };
    for (const [name, fn] of Object.entries(flowCalls)) register(`desktop:workflows:${name}`, fn);
    const triggerCalls = {
      list: async () => ({port: triggers.actualPort || 0, triggers: triggers.list()}),
      add: async input => { await startTriggers(); return triggers.add({name: input?.name, target: input?.target, secret: input?.secret, enabled: input?.enabled !== false}); },
      update: input => triggers.update(String(input?.id || ''), input?.patch && typeof input.patch === 'object' ? input.patch : {}),
      remove: id => triggers.remove(String(id || '')),
      rotate: id => triggers.rotateToken(String(id || '')),
    };
    for (const [name, fn] of Object.entries(triggerCalls)) register(`desktop:triggers:${name}`, fn);
    // IDE bridge: VS Code (and forks) connect over a loopback WebSocket found
    // through ~/.overkill/ide/<pid>.json. They share the selection, open files
    // and problems; the app opens files and shows diffs there.
    ideBridge = new IdeBridge({version: app.getVersion(), ...(process.env.OVERKILL_IDE_LOCK_DIR ? {lockDir: process.env.OVERKILL_IDE_LOCK_DIR} : {})});
    ideFolders = () => { const set = new Set([workspace, ...[...hub.sessions.values()].filter(s => s.status !== 'closed').map(s => s.workspace)].filter(Boolean)); Promise.resolve().then(() => ideBridge.setWorkspaceFolders([...set])).catch(() => {}); };
    ideBridge.start().then(() => ideFolders()).catch(error => console.error('ide bridge:', error.message));
    for (const name of ['connected', 'disconnected', 'ask']) ideBridge.on(name, value => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'ide', name, value: name === 'ask' ? value : {clients: ideBridge.clients()}}); });
    hub.on('event', value => { if (value?.type === 'session_event' && value.event?.kind === 'status' && ['idle', 'closed'].includes(value.event.status)) ideFolders(); });
    const ideCalls = {
      clients: () => ideBridge.clients(),
      context: () => (workspace ? ideBridge.contextBlock(workspace, {maxAgeMs: 10 * 60 * 1000}) : ''),
      openFile: input => ideBridge.openFile({path: String(input?.path || ''), line: Number.isInteger(input?.line) ? input.line : undefined}),
      // Review one file a turn changed in the editor's diff view. Accept keeps
      // it (with any edits made in the diff); the renderer undoes a rejection.
      review: async input => {
        const f = await hub.changeFile({id: input?.id, path: input?.path});
        const current = await fs.readFile(f.path, 'utf8').catch(() => '');
        const r = await ideBridge.showDiff({path: f.path, original: f.before, proposed: current, title: `${path.basename(f.path)}: before ↔ after this turn`});
        if (r.accepted && typeof r.text === 'string' && r.text !== current) { await fs.writeFile(f.path, r.text, 'utf8'); return {accepted: true, edited: true}; }
        return {accepted: r.accepted === true, edited: false};
      },
      closeDiffs: () => ideBridge.closeDiffs(),
    };
    for (const [name, fn] of Object.entries(ideCalls)) register(`desktop:ide:${name}`, fn);
    // Machine policy (an administrator's policy.json), desktop extensions and
    // OpenTelemetry export.
    policy = loadPolicy({allowEnvOverride: !app.isPackaged, log: message => console.warn('policy:', message)});
    hub.setMachinePolicy(policy);
    const sendHub = value => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', value); };
    extensions = new ExtensionHost({userDir: path.join(home, 'extensions'), stateDir: home, hub, policy, workspace, log: message => console.warn('extensions:', message)});
    protocol.handle('overkill-ext', createProtocolHandler(extensions));
    for (const name of ['change', 'notify', 'send', 'panel-event']) extensions.on(name, value => sendHub({type: 'ext_event', name, value}));
    extensions.on('notify', value => { if (Notification.isSupported()) new Notification({title: value.extension, body: value.text, silent: true}).show(); });
    extensions.load().catch(error => console.error('extensions:', error.message));
    const extCalls = {
      status: () => extensions.status(),
      reload: () => extensions.load().then(() => extensions.status()),
      enable: name => extensions.enable(String(name || '')).then(() => extensions.status()),
      disable: name => extensions.disable(String(name || '')).then(() => extensions.status()),
      trustWorkspace: () => { if (!workspace) throw new Error('Choose a workspace folder first.'); return extensions.trustWorkspace(workspace).then(() => extensions.status()); },
      untrustWorkspace: () => { if (!workspace) throw new Error('Choose a workspace folder first.'); return extensions.untrustWorkspace(workspace).then(() => extensions.status()); },
      commands: () => extensions.commands(),
      run: input => extensions.runCommand(String(input?.id || ''), {session: input?.session, input: input?.input}),
      slash: () => extensions.slashCommands(),
      runSlash: input => extensions.runSlash(String(input?.name || ''), {session: input?.session, input: input?.input}),
      expandSlash: input => ({text: extensions.expandSlash(String(input?.name || '').replace(/^\//, ''), {session: input?.session, input: input?.input}).text}),
      panels: () => extensions.panels(),
      panelMessage: input => extensions.handlePanelMessage(String(input?.name || ''), input?.message),
      openFolder: async () => { const dir = path.join(home, 'extensions'); await fs.mkdir(dir, {recursive: true}); const r = await shell.openPath(dir); if (r) throw new Error(r); return {opened: dir}; },
    };
    for (const [name, fn] of Object.entries(extCalls)) register(`desktop:ext:${name}`, fn);
    register('desktop:policy', () => policy.summary());
    // Telemetry export: endpoint in telemetry.json, header values encrypted (they usually hold API keys).
    const telemetryFile = path.join(home, 'telemetry.json');
    const readTelemetry = async () => { try { return JSON.parse(await fs.readFile(telemetryFile, 'utf8')) || {}; } catch { return {}; } };
    const startTelemetry = async () => {
      if (otel) { await otel.shutdown({timeoutMs: 3000}).catch(() => {}); otel = null; }
      const saved = await readTelemetry();
      if (!saved.enabled || !saved.endpoint || policy.disabled('telemetryExport')) return;
      const headers = {};
      for (const [k, v] of Object.entries(saved.headersEnc || {})) { try { headers[k] = safeStorage.decryptString(Buffer.from(v, 'base64')); } catch {} }
      const cfg = validateTelemetry({endpoint: saved.endpoint, headers, includeContent: policy.effective('telemetryIncludeContent', saved.includeContent === true)});
      otel = new OtelExporter({...cfg, serviceVersion: app.getVersion()});
      otel.attach(hub);
    };
    startTelemetry().catch(error => console.error('telemetry:', error.message));
    const telemetryCalls = {
      get: async () => { const s = await readTelemetry(); return {enabled: s.enabled === true, endpoint: s.endpoint || '', headerNames: Object.keys(s.headersEnc || {}), includeContent: s.includeContent === true, disabledByPolicy: policy.disabled('telemetryExport'), contentLocked: policy.locked('telemetryIncludeContent')}; },
      save: async input => {
        if (policy.disabled('telemetryExport')) throw new Error("Your administrator's machine policy turns telemetry export off.");
        const old = await readTelemetry();
        const headers = {};
        for (const line of String(input?.headers || '').split(/\r?\n/)) {
          const m = /^\s*([^:\s]+)\s*:\s*(.*)$/.exec(line);
          if (m) headers[m[1]] = m[2].trim();
          else if (line.trim()) throw new Error(`"${line.trim().slice(0, 40)}" is not a header line (Name: value).`);
        }
        const keep = input?.keepHeaders === true && !Object.keys(headers).length;
        const endpoint = String(input?.endpoint || '').trim();
        if (input?.enabled === true || endpoint) validateTelemetry({endpoint, headers, includeContent: input?.includeContent === true});
        if (Object.keys(headers).length && !safeStorage.isEncryptionAvailable()) throw new Error('This computer has no keychain to encrypt the header values with.');
        const headersEnc = keep ? old.headersEnc || {} : Object.fromEntries(Object.entries(headers).map(([k, v]) => [k, safeStorage.encryptString(v).toString('base64')]));
        await fs.writeFile(telemetryFile, JSON.stringify({enabled: input?.enabled === true, endpoint, includeContent: input?.includeContent === true, headersEnc}, null, 2), {mode: 0o600});
        await startTelemetry();
        return telemetryCalls.get();
      },
      stats: () => (otel ? otel.stats() : null),
    };
    for (const [name, fn] of Object.entries(telemetryCalls)) register(`desktop:telemetry:${name}`, fn);
    // Voice: Windows speech recognition (wake word + dictation) and spoken replies.
    voice = new Voice();
    voice.on('event', event => { if (window && !window.isDestroyed()) window.webContents.send('desktop:hub-event', {type: 'voice', event}); });
    const voiceCalls = {
      state: () => voice.state(),
      start: () => voice.start(),
      listen: input => voice.listen({mode: input?.mode === 'wake' ? 'wake' : 'dictate', wake: input?.wake}),
      stop: () => voice.stop(),
      speak: input => voice.speak(String(input?.text || ''), {rate: Number(input?.rate) || 0, voice: input?.voice ? String(input.voice).slice(0, 100) : undefined}),
      stopSpeaking: () => voice.stopSpeaking(),
      voices: () => voice.voices(),
    };
    for (const [name, fn] of Object.entries(voiceCalls)) register(`desktop:voice:${name}`, fn);
    const prompts = new PromptLibrary({file: path.join(home, 'prompts.json')});
    register('desktop:prompts:list', () => prompts.list());
    register('desktop:prompts:save', input => prompts.save({name: input?.name, description: input?.description, text: input?.text, previous: input?.previous}));
    register('desktop:prompts:remove', name => prompts.remove(String(name || '')));
    // The workspace's agent rules files. Only these names, only the workspace root, never through a link.
    const RULES = ['CLAUDE.md', 'AGENTS.md'];
    const rulesPath = async name => {
      if (!RULES.includes(name)) throw new Error('Unknown rules file.');
      if (!workspace) throw new Error('Choose a workspace first.');
      const file = path.join(workspace, name);
      const stat = await fs.lstat(file).catch(() => null);
      if (stat && !stat.isFile()) throw new Error(`${name} is not a regular file; edit it outside the app.`);
      return {file, exists: !!stat};
    };
    register('desktop:zoom', change => { if (!['in', 'out', 'reset'].includes(change)) throw new Error('Unknown zoom.'); return applyZoom(change); });
    register('desktop:rules:read', async name => {
      const {file, exists} = await rulesPath(name);
      if (!exists) return {name, text: '', exists: false, workspace};
      const stat = await fs.stat(file);
      if (stat.size > 512 * 1024) throw new Error(`${name} is too large to edit here.`);
      return {name, text: await fs.readFile(file, 'utf8'), exists: true, workspace};
    });
    register('desktop:rules:write', async input => {
      const {file} = await rulesPath(input?.name);
      if (typeof input?.text !== 'string' || input.text.length > 512 * 1024) throw new Error('Rules must be text of at most 512 KB.');
      await fs.writeFile(file, input.text, 'utf8');
      return {saved: true};
    });
    register('desktop:saveText', async input => {
      const text = input?.text, name = String(input?.defaultName || 'transcript.md').replace(/[\\/:*?"<>|\u0000-\u001f]+/g, ' ').slice(0, 100);
      if (typeof text !== 'string' || text.length > 20 * 1024 * 1024) throw new Error('Nothing to save.');
      const selected = await dialog.showSaveDialog(window, {title: 'Export transcript', defaultPath: name, filters: /\.html?$/i.test(name) ? [{name: 'Web page', extensions: ['html']}] : [{name: 'Markdown', extensions: ['md']}, {name: 'Text', extensions: ['txt']}]});
      if (selected.canceled || !selected.filePath) return {saved: false};
      await fs.writeFile(selected.filePath, text, 'utf8');
      return {saved: true, path: selected.filePath};
    });
    register('desktop:copy', text => {
      if (typeof text !== 'string' || text.length > 1000000) throw new Error('Nothing to copy.');
      clipboard.writeText(text); return {copied: true};
    });
    register('desktop:state', state);
    register('desktop:settings', async input => {
      if (quitting) throw new Error('The application is closing.');
      if(stopOperation)throw new Error('Wait for Stop all agents to finish before reconnecting.');
      const reconnectGeneration=stopGeneration;
      if (busy || backend.streams.size) throw new Error('Stop the current response before changing settings.');
      busy = true;
      try {
        await settings.save(input);
        await backend.stop();
        if(reconnectGeneration!==stopGeneration)throw new Error('Reconnect cancelled by Stop all agents.');
        await startBackend({reconnect:true,generation:reconnectGeneration});
        if(reconnectGeneration!==stopGeneration)throw new Error('Reconnect cancelled by Stop all agents.');
        try{await stopMarker.clear();}catch(error){stopLatched=true;await backend.stop();throw new Error('Reconnect stopped because the saved stop marker could not be cleared. '+error.message);}
        if(reconnectGeneration!==stopGeneration){await stopMarker.write();throw new Error('Reconnect cancelled by Stop all agents.');}
        stopLatched=false;backendError='';
        return await state();
      } catch (error) { if(!stopLatched)backendError = 'Could not start the backend. Check the provider settings and bundled database.'; throw error; }
      finally { busy = false; }
    });
    register('desktop:workspace', async () => {
      const selection = await dialog.showOpenDialog(window, {title: 'Choose workspace', properties: ['openDirectory', 'createDirectory']});
      if (!selection.canceled) {
        const chosen = await fs.realpath(selection.filePaths[0]);
        if (policy && !policy.workspaceAllowed(chosen)) throw new Error("Your administrator's machine policy does not allow agents in that folder.");
        workspace = chosen;
        extensions?.setWorkspace(workspace).catch(error => console.error('extensions:', error.message));
        ideFolders?.();
      }
      return workspace;
    });
    register('desktop:sessions', () => backend.call('session.list', {}));
    // /deepplan: the backend bounds the run with commands.deep_plan_timeout_sec;
    // this longer client limit only guards against a hung backend.
    const DEEP_PLAN_CLIENT_TIMEOUT_MS = 30 * 60 * 1000;
    register('desktop:deepplan', input => {
      requireWorkAdmission();
      if (!input || typeof input !== 'object' || Object.keys(input).some(k => !['sessionID', 'root'].includes(k))) throw new Error('Invalid deep plan request.');
      const root = input.root === undefined ? '' : input.root;
      if (typeof root !== 'string' || root.length > 4096 || root.includes(String.fromCharCode(0))) throw new Error('Invalid folder.');
      return backend.call('plan.deep', {session_id: sessionID(input.sessionID), root}, {timeoutMs: DEEP_PLAN_CLIENT_TIMEOUT_MS});
    });
    // Opens a file the deep planner wrote; only files inside the backend's plans folder.
    register('desktop:openPlanFile', async file => {
      if (typeof file !== 'string' || !file) throw new Error('Invalid plan file.');
      const plans = await fs.realpath(path.join(backend.home, 'plans'));
      const real = await fs.realpath(file);
      if (!real.startsWith(plans + path.sep) || !/\.(md|mmd|html)$/i.test(real)) throw new Error('Only plan files can be opened.');
      const failure = await shell.openPath(real); if (failure) throw new Error(failure);
      return {opened: real};
    });
    register('desktop:create', async () => {
      requireWorkAdmission();
      if (!workspace) throw new Error('Choose a workspace first.');
      const real = await fs.realpath(workspace);
      if (real !== workspace || !(await fs.stat(real)).isDirectory()) throw new Error('Workspace changed. Choose it again.');
      requireWorkAdmission();return backend.call('session.create', {folder: real});
    });
    register('desktop:messages', id => backend.call('session.messages', {id: sessionID(id)}));
    register('desktop:flows', id => backend.call('flow.list', {session_id: sessionID(id)}));
    register('desktop:evolution', input => {
      if (!input || typeof input !== 'object' || Object.keys(input).some(k => !['session_id','operation','id','approve'].includes(k))) throw new Error('Invalid project skill operation.');
      const operations = ['list','generate','review','apply','rollback'];
      if (!operations.includes(input.operation)) throw new Error('Unknown project skill operation.');
      if (input.operation !== 'list') requireWorkAdmission();
      const params = {session_id: sessionID(input.session_id)};
      if (['review','apply','rollback'].includes(input.operation)) {
        if (typeof input.id !== 'string' || !/^[a-z2-7]{26}$/.test(input.id)) throw new Error('Invalid draft ID.');
        params.id = input.id;
      }
      if (input.operation === 'review') {
        if (typeof input.approve !== 'boolean') throw new Error('Choose approve or reject.');
        params.approve = input.approve;
      }
      return backend.call('evolution.'+input.operation, params);
    });
    register('desktop:send', async input => {
      requireWorkAdmission();
      if (!input || typeof input !== 'object' || Object.keys(input).some(k => !['id', 'sessionID', 'message'].includes(k))) throw new Error('Invalid chat request.');
      sessionID(input.id); sessionID(input.sessionID);
      if (typeof input.message !== 'string' || !input.message.trim() || input.message.length > 64000) throw new Error('Enter a message of at most 64,000 characters.');
      // Reserve synchronously before IPC returns, preventing duplicate sends.
      if (!backend.credentials || backend.streams.size) throw new Error('Backend is unavailable or already responding.');
      const started=backend.startStream(input.id,input.sessionID,input.message,emit,()=>emit({id:input.id,type:'admitted',data:{sessionID:input.sessionID}}));
      void started.completion.catch(()=>emit({id:input.id,type:'error',data:{message:'Response stream failed.'}}));
      return await started.admission;
    });
    for (const [operation, method] of Object.entries(coordinationMethods)) {
      register(`desktop:coordination:${operation}`, input => {if(['register','send','review','createContract','updateContract','acknowledge'].includes(operation))requireWorkAdmission();return backend.call(method, coordinationInput(operation, input));});
    }
    for(const [operation,method]of Object.entries({read:'coordination.reconciliation',candidates:'coordination.reconciliation.candidates',write:'coordination.reconcile'}))register('desktop:usage:'+operation,input=>{if(operation==='write')requireWorkAdmission();return backend.call(method,validateUsageReconciliation(operation,input));});
    register('desktop:canvas:state', input => {
      const value=validateCanvas(input); return backend.call('canvas.state',{session_id:value.sessionID});
    });
    let exportingCanvas=false;
    register('desktop:canvas:saveSnapshot', async input => {
      requireWorkAdmission();
      const value=validateCanvas(input,true);
      if(exportingCanvas || quitting || !backend.credentials)throw new Error('Canvas export is unavailable or already running.');
      exportingCanvas=true;
      const epoch=backend.epoch;
      const alive=()=>!quitting && !stopLatched && !!backend.credentials && backend.epoch===epoch && window && !window.isDestroyed();
      try {
        const {state}=await backend.call('canvas.state',{session_id:value.sessionID});
        const surface=state.surfaces.find(item=>item.surfaceId===value.surfaceID);
        if(state.sessionId!==value.sessionID || state.revision!==value.revision)throw new Error('Canvas changed. Refresh before exporting.');
        if(!surface || !surface.rendering)throw new Error('Choose a rendered canvas surface.');
        const png=await captureCanvasSnapshot(state,value.surfaceID,{alive});
        if(!alive())throw new Error('Canvas export was cancelled.');
        const selected=await dialog.showSaveDialog(window,{title:'Save canvas PNG',defaultPath:'canvas.png',filters:[{name:'PNG image',extensions:['png']}]});
        if(selected.canceled || !selected.filePath)return {saved:false,cancelled:true,sessionID:value.sessionID,surfaceID:value.surfaceID,revision:value.revision};
        if(!alive())throw new Error('Canvas export was cancelled.');
        await saveCanvasPNG(selected.filePath,png,alive);
        return {saved:true,sessionID:value.sessionID,surfaceID:value.surfaceID,revision:value.revision};
      } finally {exportingCanvas=false;}
    });
    const {validateQuestionAnswer,validateNoInteractionInput}=require('./interaction-input.cjs');
    register('desktop:clarify:poll',id=>backend.call('clarify.poll',{session_id:sessionID(id)}));
    register('desktop:clarify:answer',input=>{requireWorkAdmission();return backend.call('agent.answer',validateQuestionAnswer(input,sessionID));});
    register('desktop:estop',input=>{
      validateNoInteractionInput(input);
      if(stopOperation)return stopOperation;
      stopLatched=true;stopGeneration++;cancelCanvasSnapshots();
      backendError='Stopping all work owned by this app. Earlier effects cannot be undone.';
      emit({type:'backend_exit',message:backendError});
      stopOperation=(async()=>{
        try{await haltOwnedWork(backend,stopMarker,async()=>{
          try{await fs.stat(path.join(home,'backend/postgres/postmaster.pid'));throw new Error('Owned PostgreSQL is still running.');}catch(error){if(error.code!=='ENOENT')throw error;}
          });
          backendError='All agents in this app are stopped. Reconnect in Provider settings to resume; queued requests may resume. Earlier effects remain. External agents are unaffected.';
          emit({type:'backend_exit',message:backendError});
          return{status:'stopped',reconnectRequired:true};
        }catch(error){backendError='Could not confirm that all owned work stopped. The stop latch remains set. '+error.message;emit({type:'backend_exit',message:backendError});throw new Error(backendError);}
        finally{stopOperation=null;}
      })();return stopOperation;
    });
    register('desktop:stop', id => backend.call('agent.abort', {session_id: sessionID(id)}));
    // Chat window controls (mode, thinking, model, steer/undo/fork, usage, goal,
    // checkpoints) on RPCs the chat backend already serves.
    const {createChatCalls} = require('./chat-controls.cjs');
    const chatCalls = createChatCalls({backend, runOverkill, sessionID, admit: requireWorkAdmission, validExclusiveKey,
      managedExclusive: key => Object.hasOwn(EXCLUSIVE_MANAGED, key),
      saveExclusive: (key, value) => settings.setExclusive(key, value), savedExclusives: async () => exclusiveSwitches(await settings.publicSettings())});
    for (const [name, fn] of Object.entries(chatCalls)) register(`desktop:chat:${name}`, fn);
    // Orchestration exclusives: LATS races (/lats), contract runs from the
    // contract editor, file conflicts (Agents panel).
    const {createOrchestrationCalls} = require('./orchestration.cjs');
    for (const [name, fn] of Object.entries(createOrchestrationCalls({backend, sessionID, admit: requireWorkAdmission}))) register(`desktop:orch:${name}`, fn);
    // DOOM (Fun panel, /doom): its own sandboxed window on the backend's /doom page.
    doom = createDoomLauncher({BrowserWindow, session: electronSession, backend});
    register('desktop:chat:openDoom', () => doom.open());
    // Build mode: choose the plan file to send as `/build <path>`.
    register('desktop:chat:pickPlan', async () => {
      const selection = await dialog.showOpenDialog(window, {title: 'Choose a plan file', defaultPath: workspace || undefined, properties: ['openFile'], filters: [{name: 'Markdown plan', extensions: ['md', 'markdown']}, {name: 'All files', extensions: ['*']}]});
      if (selection.canceled || !selection.filePaths[0]) return '';
      const file = await fs.realpath(selection.filePaths[0]);
      if (/[\r\n\0]/.test(file) || file.length > 4096) throw new Error('Choose a plan file with a simpler path.');
      return file;
    });
    // Raise the window (the IDE bridge's "Ask Overkill" calls this).
    register('desktop:focusWindow', () => { if (!window || window.isDestroyed()) return {focused: false}; if (window.isMinimized()) window.restore(); window.show(); window.focus(); return {focused: true}; });
    // Team view extras (team-extras.cjs): routines, procedures, alerts,
    // worktrees, auto-memory, config-home switch, ACP, doctor backup, share.
    {
      const {createTeamExtras} = require('./team-extras.cjs');
      const teamExtras = createTeamExtras({
        executable: hub.overkillExecutable, workspace: () => workspace, chatHome: path.join(home, 'backend'), teamHome: overkillHome(), hub,
        tools: (name, args) => toolsPool.get(workspace).call(name, args),
        copy: text => clipboard.writeText(text), openPath: dir => shell.openPath(dir),
        pickFile: async options => { const r = await dialog.showOpenDialog(window, {...options, properties: ['openFile']}); return r.canceled ? '' : r.filePaths[0] || ''; },
      });
      for (const [name, fn] of Object.entries(teamExtras.calls)) register(`desktop:teamx:${name}`, fn);
      register('desktop:teamx:whatsappPair', () => gateways.pairWhatsApp());
      register('desktop:teamx:whatsappPairStop', () => gateways.stopPairing());
      register('desktop:teamx:focusWindow', () => { if (window && !window.isDestroyed()) { if (window.isMinimized()) window.restore(); window.show(); window.focus(); } return {focused: true}; });
      app.on('before-quit', () => { try { teamExtras.acp.stop(); } catch {} });
    }
    Menu.setApplicationMenu(Menu.buildFromTemplate([{label: 'Overkill', submenu: [{role: 'about'}, {type: 'separator'}, {role: 'quit'}]}, {label: 'Edit', submenu: [{role: 'undo'}, {role: 'redo'}, {type: 'separator'}, {role: 'cut'}, {role: 'copy'}, {role: 'paste'}, {role: 'selectAll'}]}, {label: 'Window', submenu: [{role: 'minimize'}, {role: 'zoom'}]}]));
    makeWindow();
    busy = true;
    void startBackend().catch(error => { backendError = /^(Keychain|Credential store) did not respond\./.test(error.message || '') ? error.message : 'The backend could not start. Open settings to reconnect.'; }).finally(async () => {
      starting = false; busy = false;
      try { emit({type: 'backend_state', state: await state()}); } catch { emit({type: 'backend_exit', message: 'Saved settings could not be read.'}); }
    });
    app.on('activate', () => { if (BrowserWindow.getAllWindows().length === 0) makeWindow(); });
  }).catch(() => { dialog.showErrorBox('Overkill could not start', 'The desktop application could not initialize its private data directory.'); app.quit(); });
  app.on('window-all-closed', () => app.quit());
  app.on('before-quit', event => {
    if (quitReady) return;
    event.preventDefault();
    // macOS / automation can request quit again while cleanup is pending.
    // Every request must wait for the same owned child shutdown.
    if (quitting) return;
    quitting = true;
    cancelCanvasSnapshots();
    scheduler?.stop(); prWatcher?.stop();
    Promise.all([Promise.resolve(remote?.dispose()).catch(() => {}), Promise.resolve(remoteRuns?.close()).catch(() => {}), Promise.resolve(extensions?.dispose()).catch(() => {}), Promise.resolve(workflowRunner?.dispose()).catch(() => {}), Promise.resolve(triggers?.stop()).catch(() => {}), Promise.resolve(ideBridge?.stop()).catch(() => {}), Promise.resolve(otel?.shutdown({timeoutMs: 3000})).catch(() => {}), Promise.resolve(daemon?.stop()).catch(() => {}), Promise.resolve(voice?.close()).catch(() => {}), Promise.resolve(toolsPool?.closeAll()).catch(() => {}), Promise.resolve(gateways?.close()).catch(() => {}), Promise.resolve(hub?.closeAll()).catch(() => {}), Promise.resolve(terminals?.closeAll()).catch(() => {}), Promise.resolve(backend?.stop())]).finally(() => { quitReady = true; app.quit(); });
  });
}
