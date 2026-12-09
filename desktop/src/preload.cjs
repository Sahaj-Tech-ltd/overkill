const {contextBridge, ipcRenderer} = require('electron');

contextBridge.exposeInMainWorld('overkill', Object.freeze({
  usageReconciliation: input => ipcRenderer.invoke('desktop:usage:read',input),
  usageCandidates: input => ipcRenderer.invoke('desktop:usage:candidates',input),
  reconcileUsage: input => ipcRenderer.invoke('desktop:usage:write',input),
  canvasState: input => ipcRenderer.invoke('desktop:canvas:state',input),
  saveCanvasSnapshot: input => ipcRenderer.invoke('desktop:canvas:saveSnapshot',input),
  resetCanvas: input => ipcRenderer.invoke('desktop:canvas:reset',input),
  state: () => ipcRenderer.invoke('desktop:state'),
  saveSettings: settings => ipcRenderer.invoke('desktop:settings', settings),
  pickWorkspace: () => ipcRenderer.invoke('desktop:workspace'),
  listSessions: () => ipcRenderer.invoke('desktop:sessions'),
  deepPlan: input => ipcRenderer.invoke('desktop:deepplan', input),
  openPlanFile: file => ipcRenderer.invoke('desktop:openPlanFile', file),
  createSession: () => ipcRenderer.invoke('desktop:create'),
  messages: id => ipcRenderer.invoke('desktop:messages', id),
  flows: id => ipcRenderer.invoke('desktop:flows', id),
  evolution: input => ipcRenderer.invoke('desktop:evolution', input),
  send: input => ipcRenderer.invoke('desktop:send', input),
  clarifyPoll: sessionID => ipcRenderer.invoke('desktop:clarify:poll',sessionID),
  answerQuestion: input => ipcRenderer.invoke('desktop:clarify:answer',input),
  emergencyStop: () => ipcRenderer.invoke('desktop:estop'),
  stop: sessionID => ipcRenderer.invoke('desktop:stop', sessionID),
  registerAgent: input => ipcRenderer.invoke('desktop:coordination:register', input),
  peers: input => ipcRenderer.invoke('desktop:coordination:peers', input),
  correspondence: input => ipcRenderer.invoke('desktop:coordination:messages', input),
  sendPeer: input => ipcRenderer.invoke('desktop:coordination:send', input),
  cancelPeer: input => ipcRenderer.invoke('desktop:coordination:cancel', input),
  peerTask: input => ipcRenderer.invoke('desktop:coordination:message', input),
  taskGraph: input => ipcRenderer.invoke('desktop:coordination:graph', input),
  reviewRequest: input => ipcRenderer.invoke('desktop:coordination:review', input),
  taskUsage: input => ipcRenderer.invoke('desktop:coordination:usage', input),
  escalations: input => ipcRenderer.invoke('desktop:coordination:escalations', input),
  contracts: input => ipcRenderer.invoke('desktop:coordination:contracts', input),
  contractReadiness: input => ipcRenderer.invoke('desktop:coordination:readiness', input),
  acknowledgeContract: input => ipcRenderer.invoke('desktop:coordination:acknowledge', input),
  createContract: input => ipcRenderer.invoke('desktop:coordination:createContract', input),
  updateContract: input => ipcRenderer.invoke('desktop:coordination:updateContract', input),
  verification: input => ipcRenderer.invoke('desktop:coordination:verification', input),
  evaluation: input => ipcRenderer.invoke('desktop:coordination:evaluation', input),
  hub: Object.freeze(Object.fromEntries(['roles', 'accounts', 'status', 'add', 'setRole', 'remove', 'login', 'loginCode', 'loginCancel', 'openSignIn', 'logout', 'sessions', 'backlog', 'setRestartResume', 'accountUsage', 'start', 'history', 'historySearch', 'historyUpdate', 'resume', 'fork', 'files', 'compact', 'usage', 'startLoop', 'stopLoop', 'loopState', 'startGoal', 'sessionLimits', 'setSessionLimits', 'answer', 'reviewPlan', 'setAutoResume', 'setSafetyHooks', 'cancelResume', 'startFanOut', 'fanOutState', 'exportTrajectories', 'securityScan', 'plugins', 'pluginAction', 'stopFanOut', 'fanOutMarkdown', 'startBestOf', 'bestOfState', 'pickBestOf', 'discardBestOf', 'policies', 'setPolicy', 'setDefaultModes', 'modeChoices', 'toggles', 'startTeam', 'stopTeam', 'teams', 'startDebate', 'stopDebate', 'startRoom', 'roomSay', 'stopRoom', 'bots', 'saveBot', 'removeBot', 'startBot', 'runtimes', 'saveRuntime', 'removeRuntime', 'testRuntime', 'draftSkill', 'saveSkill', 'setAutoSkills', 'rewindPreview', 'rewind', 'changeDiff', 'undoChanges', 'saveImage', 'worktreeStatus', 'worktreeMerge', 'worktreeRemove', 'reveal', 'send', 'unqueue', 'interrupt', 'options', 'configure', 'decide', 'removeRule', 'close', 'review', 'findings', 'autoReview', 'workspace']
    .map(name => [name, input => ipcRenderer.invoke(`desktop:hub:${name}`, input)]).concat([['onEvent', callback => {
      const listener = (_event, value) => callback(value);
      ipcRenderer.on('desktop:hub-event', listener);
      return () => ipcRenderer.removeListener('desktop:hub-event', listener);
    }]]))),
  ide: Object.freeze(Object.fromEntries(['clients', 'context', 'openFile', 'review', 'closeDiffs'].map(name => [name, input => ipcRenderer.invoke(`desktop:ide:${name}`, input)]))),
  workflows: Object.freeze(Object.fromEntries(['list', 'get', 'save', 'remove', 'run', 'stop', 'runs'].map(name => [name, input => ipcRenderer.invoke(`desktop:workflows:${name}`, input)]))),
  triggers: Object.freeze(Object.fromEntries(['list', 'add', 'update', 'remove', 'rotate'].map(name => [name, input => ipcRenderer.invoke(`desktop:triggers:${name}`, input)]))),
  extensions: Object.freeze(Object.fromEntries(['status', 'reload', 'enable', 'disable', 'trustWorkspace', 'untrustWorkspace', 'commands', 'run', 'slash', 'runSlash', 'expandSlash', 'panels', 'panelMessage', 'openFolder'].map(name => [name, input => ipcRenderer.invoke(`desktop:ext:${name}`, input)]))),
  policy: () => ipcRenderer.invoke('desktop:policy'),
  telemetry: Object.freeze(Object.fromEntries(['get', 'save', 'stats'].map(name => [name, input => ipcRenderer.invoke(`desktop:telemetry:${name}`, input)]))),
  remoteRuns: Object.freeze(Object.fromEntries(['list', 'targets', 'saveTarget', 'removeTarget', 'start', 'continue', 'stop', 'remove', 'history'].map(name => [name, input => ipcRenderer.invoke(`desktop:remoteruns:${name}`, input)]))),
  devCheck: Object.freeze(Object.fromEntries(['get', 'set', 'run'].map(name => [name, input => ipcRenderer.invoke(`desktop:devcheck:${name}`, input)]))),
  prWatch: Object.freeze(Object.fromEntries(['list', 'add', 'update', 'remove', 'poll'].map(name => [name, input => ipcRenderer.invoke(`desktop:prwatch:${name}`, input)]))),
  copyText: text => ipcRenderer.invoke('desktop:copy', text),
  saveText: input => ipcRenderer.invoke('desktop:saveText', input),
  zoom: change => ipcRenderer.invoke('desktop:zoom', change),
  readRules: name => ipcRenderer.invoke('desktop:rules:read', name),
  writeRules: input => ipcRenderer.invoke('desktop:rules:write', input),
  browser: Object.freeze(Object.fromEntries(['bounds', 'navigate', 'go', 'close', 'capture', 'state']
    .map(name => [name, input => ipcRenderer.invoke(`desktop:browser:${name}`, input)]).concat([['onEvent', callback => {
      const listener = (_event, value) => callback(value);
      ipcRenderer.on('desktop:browser-event', listener);
      return () => ipcRenderer.removeListener('desktop:browser-event', listener);
    }]]))),
  prompts: Object.freeze(Object.fromEntries(['list', 'save', 'remove'].map(name => [name, input => ipcRenderer.invoke(`desktop:prompts:${name}`, input)]))),
  git: Object.freeze(Object.fromEntries(['status', 'diff', 'discard', 'commit', 'pull', 'push', 'pr', 'draftMessage'].map(name => [name, input => ipcRenderer.invoke(`desktop:git:${name}`, input)]))),
  gitx: Object.freeze(Object.fromEntries(['graph', 'show', 'fileHistory', 'blame', 'prForCommit', 'files', 'branches', 'checkout', 'createBranch', 'deleteBranch', 'createTag', 'deleteTag', 'cherryPick', 'revert', 'reset', 'stashes', 'stashPush', 'stashApply', 'stashDrop', 'stashShow', 'lastAction', 'undo', 'rebasePlan', 'rebaseApply', 'worktrees', 'worktreeAdd', 'worktreeRemove', 'worktreePrune', 'worktreeSession', 'patchCreate', 'patchList', 'patchRead', 'patchApply', 'patchDelete', 'patchShare', 'explainCommit', 'explainBranch', 'draftPr', 'draftStashMessage', 'inbox', 'inboxPin', 'inboxSnooze', 'inboxWatch', 'inboxAgent', 'open'].map(name => [name, input => ipcRenderer.invoke(`desktop:gitx:${name}`, input)]))),
  // soul.md, feature flags, config show/set and focusWindow live on window.overkillTeam
  // (team-extras.cjs, per config home), which the Team view uses.
  overkillTools: Object.freeze({call: input => ipcRenderer.invoke('desktop:tools:call', input), list: () => ipcRenderer.invoke('desktop:tools:list')}),
  cli: Object.freeze(Object.fromEntries(['repomap', 'extensions', 'toggleExtension', 'doctor', 'skillSearch', 'skillInstall', 'skillList', 'pluginList', 'pluginInstall', 'pluginRemove', 'pluginDoctor', 'updateCheck', 'modulesCheck', 'usage', 'cronList', 'cronAdd', 'cronAction', 'cronRuns', 'syncStatus', 'syncPush', 'syncPull', 'journalSessions', 'journalReplay', 'journalNarrate', 'monitorScan'].map(name => [name, input => ipcRenderer.invoke(`desktop:cli:${name}`, input)]))),
  codeintel: Object.freeze(Object.fromEntries(['status', 'reindex', 'search', 'symbol', 'refs', 'callers', 'slice', 'docsResolve', 'docsQuery'].map(name => [name, input => ipcRenderer.invoke(`desktop:codeintel:${name}`, input)]))),
  remote: Object.freeze(Object.fromEntries(['state', 'start', 'stop', 'links', 'rotate', 'revoke', 'push', 'setPush', 'testPush'].map(name => [name, input => ipcRenderer.invoke(`desktop:remote:${name}`, input)]))),
  voice: Object.freeze(Object.fromEntries(['state', 'start', 'listen', 'stop', 'speak', 'stopSpeaking', 'voices'].map(name => [name, input => ipcRenderer.invoke(`desktop:voice:${name}`, input)]))),
  importer: Object.freeze({scan: () => ipcRenderer.invoke('desktop:import:scan'), apply: input => ipcRenderer.invoke('desktop:import:apply', input)}),
  database: Object.freeze(Object.fromEntries(['state', 'start', 'stop', 'pull', 'useExternal', 'forget'].map(name => [name, input => ipcRenderer.invoke(`desktop:db:${name}`, input)]))),
  daemon: Object.freeze(Object.fromEntries(['state', 'start', 'stop'].map(name => [name, input => ipcRenderer.invoke(`desktop:daemon:${name}`, input)]))),
  gateways: Object.freeze(Object.fromEntries(['channels', 'state', 'save', 'start', 'stop', 'pairing', 'approve', 'deny', 'remove', 'unblock'].map(name => [name, input => ipcRenderer.invoke(`desktop:gateway:${name}`, input)]))),
  schedules: Object.freeze(Object.fromEntries(['list', 'add', 'remove', 'enable', 'run'].map(name => [name, input => ipcRenderer.invoke(`desktop:schedule:${name}`, input)]))),
  terminal: Object.freeze(Object.fromEntries(['run', 'list', 'output', 'input', 'kill', 'remove']
    .map(name => [name, input => ipcRenderer.invoke(`desktop:terminal:${name}`, input)]).concat([['onEvent', callback => {
      const listener = (_event, value) => callback(value);
      ipcRenderer.on('desktop:terminal-event', listener);
      return () => ipcRenderer.removeListener('desktop:terminal-event', listener);
    }]]))),
  orchestration: Object.freeze(Object.fromEntries(['status', 'latsStart', 'latsCancel', 'contractRun', 'contractCancel'].map(name => [name, input => ipcRenderer.invoke(`desktop:orch:${name}`, input)]))),
  chat: Object.freeze(Object.fromEntries(['mode', 'config', 'plugins', 'pluginToggle', 'thinking', 'models', 'selectModel', 'steer', 'undo', 'fork', 'usage', 'goal', 'checkpoints', 'restoreCheckpoint', 'snapshots', 'createSnapshot', 'restoreSnapshot', 'stashSave', 'stashList', 'stashPop', 'stashDrop', 'permissions', 'setPrivilege', 'pickPlan', 'setModel', 'goalPause', 'goalResume', 'goalClear', 'audit', 'speculation', 'memo', 'funFact', 'funQuote', 'personality', 'exclusives', 'setExclusive', 'openDoom'].map(name => [name, input => ipcRenderer.invoke(`desktop:chat:${name}`, input)]))),
  focusWindow: () => ipcRenderer.invoke('desktop:focusWindow'),
  onEvent: callback => {
    const listener = (_event, value) => callback(value);
    ipcRenderer.on('desktop:event', listener);
    return () => ipcRenderer.removeListener('desktop:event', listener);
  },
}));

// Team view extras (team-extras.cjs in the main process): routines, procedures,
// alerts, worktrees, auto-memory, config-home switch, ACP server, doctor
// backup/restore, share links. A separate global keeps window.overkill unchanged.
contextBridge.exposeInMainWorld('overkillTeam', Object.freeze(Object.fromEntries(['homes', 'features', 'setFeature', 'soulRead', 'soulWrite', 'ordersList', 'ordersAdd', 'ordersSet', 'ordersRemove', 'configShow', 'configSet', 'routines', 'routineAdd', 'routineToggle', 'routineRemove', 'procedures', 'procedureCreate', 'procedureAction', 'alerts', 'alertAck', 'driftCheck', 'worktrees', 'worktreePrune', 'openFolder', 'autoMemory', 'securityLast', 'acpStatus', 'acpStart', 'acpStop', 'acpToken', 'doctorBackup', 'doctorRestore', 'share', 'focusWindow', 'whatsappPair', 'whatsappPairStop']
  .map(name => [name, input => ipcRenderer.invoke(`desktop:teamx:${name}`, input)]))));
