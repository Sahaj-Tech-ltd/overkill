'use strict';
const api = window.overkill;
const $ = id => document.getElementById(id);
let current = null, running = null, ready = false, loading = false, assistant = null;
let initialization = Promise.resolve();
let evolutionBusy=false;
const evolutionView=window.overkillEvolution.create({api,document,getSession:()=>current,canOperate:()=>ready&&!running&&!loading,onBusyChange:value=>{evolutionBusy=value;controls();}});
const canvasPanel=window.createCanvasPanel({api,getSession:()=>current,isReady:()=>ready,document});
const clarification=window.overkillClarification.create({document,api,getSession:()=>current,isReady:()=>ready,onAnswered:cancel=>{$('activity').textContent=cancel?'Clarification cancelled.':'Answer sent. Continuing…';}});
const flowView = window.overkillFlows.create({api,document,getSession:()=>current,
  canRefresh:()=>ready&&!running&&!loading&&!document.hidden,
  refreshHistory:async(id,stillCurrent)=>{const history=await api.messages(id);if(stillCurrent()){renderSavedHistory(history);scroll();}}
});
// The Overkill harness: Memo's line, the welcome screen, Fun and Exclusives (harness.js).
let backendStarting=true, workspaceFolder='';
const harness=window.overkillHarness.create({api,document,window,getState:()=>({ready,starting:backendStarting,current,running:!!running,settings:chatSettings,workspace:workspaceFolder}),refreshSettings:async()=>applyState(await api.state())});
window.overkillHarnessView=harness; // the team view's palette opens Fun and Exclusives through this
let stoppingAll=false;
let pendingSend=null;
function admitSend(request){
  if(request.accepted)return;request.accepted=true;
  if(current?.id!==request.sessionID)return;
  message('user',request.content);
  if($('message').value===request.draft)$('message').value='';
  $('activity').textContent='Thinking…';harness.turnStarted(request.content);controls();scroll();
}
const sessionEnvelopes=new Map();
const chatTitle=session=>window.overkillHistory.sessionTitle(session.title||session.name,sessionEnvelopes.get(session.id));
const activeTools = new Map();
const readableError = message => String(message || '').replace(/^Error invoking remote method '[^']+': (?:Error: )?/, '');
function error(message = '') { $('error').textContent = readableError(message); $('error').hidden = !message; }
// Overkill's own autonomy levels (internal/agent/auto_mode.go), set per chat with
// the /safe, /yolo, /auto and /plan commands the agent already handles.
const chatModes = new Map();
function controls() {
  evolutionView.controls();
  $('message').disabled = !ready || !current || !!running || loading || evolutionBusy;
  $('send').disabled = $('message').disabled;
  $('chat-mode').disabled = $('message').disabled;
  $('chat-mode').value = (current && chatModes.get(current.id)) || '';
  $('chat-mode').dataset.mode = $('chat-mode').value;
  $('stop').hidden = !running || (pendingSend?.id===running&&!pendingSend.accepted);
  $('emergency-stop').disabled=!ready||stoppingAll;
  $('new-session').disabled = !ready || !!running || loading || evolutionBusy;
  $('refresh').disabled = !ready || !!running || loading || evolutionBusy;
  $('settings-button').disabled = !!running || evolutionBusy;
  for(const button of $('sessions').querySelectorAll('button'))button.disabled=!!running || loading || evolutionBusy;
  agentControls(); chatControls();
}
function scroll() { $('transcript').scrollTop = $('transcript').scrollHeight; }
function message(role, content, {saved=false}={}) {
  const envelope=saved&&role==='user'?window.overkillHistory.parse(content):null;
  if(envelope){
    const sessionID=current?.id;
    const rendered=window.overkillHistory.render(document,envelope,{inspect:id=>{if(current?.id===sessionID)workspaceView.openTask({id});}});
    $('transcript').append(rendered.section);return rendered.body;
  }
  const section = document.createElement('article'); section.className = `message ${role === 'user' ? 'user' : 'assistant'}`;
  const label = document.createElement('h3'); label.textContent = role === 'user' ? 'You' : 'Overkill';
  if (role !== 'user') { const body = document.createElement('div'); body.className = 'answer-body'; renderAnswer(body, content); section.append(label, body); $('transcript').append(section); return body; }
  const text = document.createElement('pre'); text.textContent = content;
  section.append(label, text); $('transcript').append(section); return text;
}
async function refresh() {
  const result = await api.listSessions(); $('sessions').replaceChildren();
  for (const session of result.sessions || []) {
    if (current?.id === session.id) { current = session; $('chat-title').textContent = chatTitle(session); }
    const button = document.createElement('button'); button.textContent = chatTitle(session); button.title = `${button.textContent}\n${session.folder}`;
    button.dataset.sessionId = session.id; button.disabled=!!running || loading || evolutionBusy;
    button.setAttribute('aria-current', String(current?.id === session.id));
    button.addEventListener('click', () => select(session).catch(e => error(e.message))); $('sessions').append(button);
  }
}
function renderSavedHistory(history) {
  $('transcript').replaceChildren();
    for (const item of history.messages || []) {
      const role = item.role ?? item.Role, content = item.content ?? item.Content;
      if (['user', 'assistant'].includes(role) && content) message(role, content, {saved:true});
      if (role === 'tool' && content) {
        const tool = document.createElement('details'); tool.className = 'tool';
        const summary = document.createElement('summary'); summary.textContent = `${item.name || item.Name || 'Tool'} result`;
        let readable = content;
        try { const parsed = JSON.parse(content); readable = parsed.output ?? parsed.error ?? JSON.stringify(parsed, null, 2); } catch {}
        const output = document.createElement('pre'); output.textContent = typeof readable === 'string' ? readable : JSON.stringify(readable, null, 2);
        const raw = document.createElement('details');
        const rawSummary = document.createElement('summary'); rawSummary.textContent = 'Raw result';
        const rawText = document.createElement('pre'); rawText.textContent = content;
        raw.append(rawSummary, rawText); tool.append(summary, output, raw); $('transcript').append(tool);
      }
    }
    decorateLastAnswer();
}
async function select(session) {
  if (running || loading) return;
  loading = true; controls(); error();
  try {
    const history = await api.messages(session.id);
    sessionEnvelopes.set(session.id,(history.messages||[]).filter(item=>(item.role??item.Role)==='user').map(item=>window.overkillHistory.parse(item.content??item.Content)).find(Boolean));
    current = session; evolutionView.reset(); flowView.reset(); clarification.reset();void clarification.sync(); canvasPanel.select(); $('chat-title').textContent = chatTitle(session);
    $('workspace-path').textContent = session.folder; $('transcript').replaceChildren();
    renderSavedHistory(history); chatSelected(session, history); harness.sessionChanged();
    orchestrationPanel.reset();
    workspaceView.reset(); agreementPicker.reset(); $('peer-contract-pins').value = ''; clearReusedRequest(); reuseGeneration++;
    agentSelf = null; agentPeers = []; peerPage = null; peerDraft = null; browsingOlder = false;
    agentError(); agentError('', 'refresh');
    $('agent-name').value = ''; $('agent-role').value = ''; $('agent-repository-scope').checked = false;
    renderPeers(); renderCorrespondence([]);
    await refresh(); await refreshAgents(); scroll();
  } finally { loading = false; controls(); }
}
function applyState(state) {
  const wasReady=ready; ready = state.ready; chatSettings = state.settings || null; backendStarting = !!state.starting; if (state.workspace) workspaceFolder = state.workspace; if (ready && !wasReady) { void loadChatConfig(); void loadPluginCommands(); }
  $('settings-stop-warning').hidden=!state.stopped;$('settings-save').textContent=state.stopped?'Reconnect and allow queued work':'Save and connect';
  if(wasReady!==ready){canvasPanel.connection();if(!ready)clarification.reset();else void clarification.sync();}
  $('connection').textContent = ready ? `${state.settings.provider} · ${state.settings.model} · Local database` : state.starting ? 'Connecting to the local backend…' : 'Connect a provider to begin.';
  if (state.workspace) $('workspace-path').textContent = state.workspace;
  if (state.error) error(state.error); controls(); void harness.stateChanged();
}
async function showSettings() {
  // Startup state can arrive after the user has started editing this dialog.
  if ($('settings').open) return;
  const state = await api.state();
  if ($('settings').open) return;
  $('settings-stop-warning').hidden=!state.stopped;$('settings-save').textContent=state.stopped?'Reconnect and allow queued work':'Save and connect';
  $('provider').value = state.settings?.provider || 'openai'; $('model').value = state.settings?.model || '';
  $('base-url').value = state.settings?.baseURL || ''; $('api-key').value = '';
  $('workspace-instructions').checked=state.settings?.workspaceInstructions===true; $('autonomous-mode').checked=state.settings?.autoMode===true; $('autonomy-level').value=state.settings?.autonomy||(state.settings?.autoMode===true?'auto':'supervised');
  $('api-key').placeholder = state.settings?.hasKey ? 'Leave blank to keep your saved key' : 'Enter API key'; if (typeof fillBehaviour === 'function') { fillBehaviour(state.settings?.behaviour); $('usage-output').textContent = ''; }
  $('settings-error').textContent = ''; if (!$('settings').open) $('settings').showModal();
}
$('settings-button').addEventListener('click', () => showSettings().catch(e => error(e.message)));
$('settings-cancel').addEventListener('click', () => { $('api-key').value = ''; $('settings').close(); });
$('settings').addEventListener('close', () => { $('api-key').value = ''; });
$('settings-form').addEventListener('submit', async event => {
  event.preventDefault(); $('settings-save').disabled = true; $('settings-error').textContent = 'Starting the local database and backend…';
  const input = {provider: $('provider').value, model: $('model').value.trim(), baseURL: $('base-url').value.trim(), apiKey: $('api-key').value, workspaceInstructions:$('workspace-instructions').checked, autoMode:$('autonomy-level').value==='auto', autonomy:$('autonomy-level').value, behaviour: readBehaviour()}; $('api-key').value = '';
  try { applyState(await api.saveSettings(input)); $('emergency-stop-status').hidden=true;$('emergency-stop-status').textContent=''; $('settings').close(); error(); await refresh(); }
  catch (e) { $('settings-error').textContent = readableError(e.message); }
  finally { input.apiKey = ''; $('settings-save').disabled = false; }
});
$('workspace').addEventListener('click', async () => {
  try { const folder = await api.pickWorkspace(); if (folder) { $('workspace-path').textContent = folder; workspaceFolder = folder; harness.sessionChanged(); } } catch (e) { error(e.message); }
});
$('new-session').addEventListener('click', async () => {
  if (running || loading) return;
  try { error(); const result = await api.createSession(); await select(result.session); } catch (e) { error(e.message); }
});
$('refresh').addEventListener('click', () => (current ? select(current) : refresh()).catch(e => error(e.message)));
$('stop').addEventListener('click', async () => {
  const responseID = running, sessionID = current?.id;
  if (!responseID || !sessionID) return;
  try { await api.stop(sessionID); if (running === responseID) $('activity').textContent = 'Stopping…'; }
  catch (e) { if (current?.id === sessionID) error(e.message); }
});
$('composer').addEventListener('submit', event => {
  event.preventDefault(); if (running || !current || !ready) return;
  const content = $('message').value.trim(); if (!content) return;
  hideSlashHint(); void submitMessage(content, $('message').value);
});
// draft: the composer text this send came from (cleared on admission), or null
// for sends that do not come from the composer (mode menu, actions, palette).
async function submitMessage(text, draft = null) {
  if (running || !current || !ready) return false;
  let content = text;
  const clearDraft = () => { if (draft !== null && $('message').value === draft) $('message').value = ''; };
  // /doom opens DOOM in its own window; it never reaches the agent.
  if (harness.handleCommand(content)) { clearDraft(); return true; }
  // /permissions opens this chat's permission ledger.
  if (/^\/permissions\s*$/i.test(content.trim())) { clearDraft(); openPermissions(); return true; }
  // /deepplan and /plan deep run through the backend's plan.deep call.
  const deepPlan = window.overkillChatTools.deepPlanCommand(content);
  if (deepPlan) { if (loading) return false; clearDraft(); return runDeepPlan(deepPlan.root); }
  // /lats N <task> starts a LATS race on the backend; each branch's progress
  // shows in Agents → Sub-agents rather than in the transcript.
  if (window.overkillChatTools.isLatsCommand(content)) {
    try { await orchestrationPanel.startLats(content); } catch (e) { error(e.message); return false; }
    clearDraft(); showSubagents(); $('activity').textContent = 'LATS race started. Follow each branch in Agents → Sub-agents.';
    return true;
  }
  // /stash, /stash list, /stash pop [n]: the draft stash (stash.* RPCs).
  const stash = window.overkillChatTools.stashCommand(content);
  if (stash) { if (stash.error) { error(stash.error); return false; } if (await stashCommand(stash)) clearDraft(); return true; }
  const auditCommand = window.overkillChatTools.auditMessage(content);
  if (auditCommand) { if (auditCommand.error) { error(auditCommand.error); return false; } clearDraft(); await runAudit(auditCommand); return true; }
  const goal = window.overkillChatTools.goalMessage(content);
  if (goal?.control) { clearDraft(); await goalControl(goal.control); return true; }
  if (goal) { if (goal.error) { error(goal.error); return false; } content = goal.message; }
  error(); running = crypto.randomUUID(); assistant = null; reasoningBlock = null; activeTools.clear();
  lastSentLength = content.length;
  const request={id:running,sessionID:current.id,content,draft,accepted:false};pendingSend=request;controls();
  $('activity').textContent='Waiting for backend admission…';
  try {
    const result=await api.send({id:request.id,sessionID:request.sessionID,message:content});
    if(result?.accepted!==true||result.id!==request.id)throw new Error('Backend admission was not confirmed.');
    // The admitted event precedes stream events; this fallback is idempotent.
    admitSend(request);
  } catch (e) {
    if(!request.accepted&&pendingSend===request&&current?.id===request.sessionID){error(e.message);if(running===request.id){running=null;$('activity').textContent='Admission not confirmed. Draft preserved; review the chat before submitting again.';}controls();}
  } finally {if(pendingSend===request)pendingSend=null;}
  return true;
}
$('chat-mode').addEventListener('change', () => {
  const mode = $('chat-mode').value;
  if (!mode || !current || running || !ready) { controls(); return; }
  if (mode === 'build') { void chooseBuildPlan(); return; }
  // The mode command goes out on its own; what the user was typing stays.
  void submitMessage(`/${mode}`);
});
$('message').addEventListener('keydown', event => { if (event.key === 'Enter' && (event.metaKey || event.ctrlKey)) { event.preventDefault(); $('composer').requestSubmit(); } });
api.onEvent(event => {
  if (event.type === 'backend_state') { initialize(event.state).catch(e => error(e.message)); return; }
  if (event.type === 'backend_exit') { clarification.reset();harness.stopped();ready = false; canvasPanel.connection(); running = null; controls(); error(event.message); return; }
  if(event.type==='admitted'){if(pendingSend?.id===event.id&&pendingSend.sessionID===event.data?.sessionID)admitSend(pendingSend);return;}
  if (!running || event.id !== running) return;
  const data = event.data || {};
  if (event.type === 'reasoning') { appendReasoning(data.content || ''); return; }
  if (window.overkillChatTools.advisoryText(event.type, data)) addAdvisory(window.overkillChatTools.advisoryText(event.type, data));
  if (event.type === 'text') { if (!assistant) assistant = message('assistant', ''); appendAnswer(assistant, data.content || ''); }
  if (event.type === 'tool_call') {
    const name = data.name || 'Tool', pending = activeTools.get(name) || [];
    if (data.phase === 'output' || data.output !== undefined) {
      let tool = pending.shift();
      if (!tool) { tool = document.createElement('details'); tool.className = 'tool'; tool.append(document.createElement('summary'), document.createElement('pre')); $('transcript').append(tool); }
      let output = data.output; try { const parsed = JSON.parse(output); output = parsed.output || parsed.error || JSON.stringify(parsed, null, 2); } catch {}
      tool.firstChild.textContent = `${name} · Result`; tool.lastChild.textContent = typeof output === 'string' ? output : JSON.stringify(output, null, 2);
    } else {
      harness.toolEvent(name);
      const tool = document.createElement('details'); tool.className = 'tool';
      const summary = document.createElement('summary'); summary.textContent = `${name} · Running…`;
      const details = document.createElement('pre'); details.textContent = typeof data.input === 'string' ? data.input : JSON.stringify(data.input || {}, null, 2);
      tool.append(summary, details); $('transcript').append(tool); pending.push(tool);
    }
    activeTools.set(name, pending); scroll();
  }
  if (event.type === 'status') $('activity').textContent = data.content || data.phase || 'Working…';
  if (event.type === 'done' || event.type === 'error') {
    if (event.type === 'error') error(data.message || data.error || 'The response failed.');
    else { if (typeof data.response === 'string') { if (assistant) renderAnswer(assistant, data.response); else if (data.response) message('assistant', data.response); } if (data.blocked) error(data.block_reason || 'Agent stopped at a safety limit.'); }
    turnFinished(event.type, data); void harness.turnFinished(event.type);
    if (event.type === 'done' && !data.blocked) void showSpeculation(current?.id);
    for (const [name, pending] of activeTools) for (const tool of pending) tool.firstChild.textContent = `${name} · No result received`;
    activeTools.clear(); running = null; assistant = null; finishReasoning(); $('activity').textContent = 'Ready when you are.'; controls();
    const finishedSession = current?.id;
    refresh().then(() => { if (finishedSession) refreshTitleSoon(finishedSession); }).catch(e => error(e.message)); canvasPanel.refresh(); scroll();
  }
});
function initialize(state) {
  // The app opens on the Overkill chat. With nothing saved yet, the welcome
  // screen offers to connect a provider or use the AI accounts; the provider
  // form opens by itself only when connecting failed or everything was stopped,
  // and never while a saved provider is still connecting.
  initialization = initialization.catch(() => {}).then(async () => { applyState(state); if (ready) await refresh(); else if (!state.starting && $('team-view').hidden && (state.error || state.stopped)) await showSettings(); });
  return initialization;
}
api.state().then(initialize).catch(e => error(e.message));

let agentSelf = null, agentPeers = [], peerPage = null, agentRefreshing = false, agentSending = false, peerDraft = null, browsingOlder = false, refreshPending = false;
const agentErrors = {action: '', refresh: ''};
let reusedRequest = null, reuseGeneration = 0;
function clearReusedRequest() {
  reusedRequest = null; $('peer-reuse-note').hidden = true; $('peer-reuse-clear').hidden = true; agentControls();
}
for (const id of ['peer-recipient', 'peer-message', 'peer-task-name', 'peer-token-limit', 'peer-dependencies', 'peer-contract-pins']) {
  $(id).addEventListener('input', () => {
    reuseGeneration++;
    if (reusedRequest && id === 'peer-task-name' && $('peer-task-name').value.trim() !== reusedRequest.taskID) clearReusedRequest();
  });
}
$('peer-reuse-clear').addEventListener('click', () => { reuseGeneration++; clearReusedRequest(); peerDraft = null; $('peer-task-name').value = ''; $('peer-dependencies').value = ''; $('peer-contract-pins').value = ''; $('agents-status').textContent = 'New request. Review the task name and token limit before sending.'; });
function agentError(value = '', source = 'action') {
  agentErrors[source] = readableError(value);
  const message = Object.values(agentErrors).filter(Boolean).join(' ');
  $('agents-error').textContent = message; $('agents-error').hidden = !message;
}
function agentControls() {
  const available = ready && !!current && !loading;
  $('agents-refresh').disabled = !available || agentRefreshing;
  $('agent-register').disabled = !available || !!running || !!agentSelf;
  $('agent-name').disabled = !available || !!agentSelf;
  $('agent-role').disabled = !available || !!agentSelf;
  $('agent-repository-scope').disabled = !available || !!agentSelf;
  $('peer-send').disabled = !available || !agentSelf || agentSending || !agentPeers.some(peer => peer.id !== agentSelf.id && peer.enabled);
  $('peer-recipient').disabled = $('peer-send').disabled;
  $('peer-message').disabled = $('peer-send').disabled;
  $('peer-task-name').disabled = $('peer-send').disabled;
  $('peer-choose-agreements').disabled = $('peer-send').disabled || !!reusedRequest;
  $('peer-dependencies').disabled = $('peer-send').disabled || !!reusedRequest;
  $('peer-token-limit').disabled = $('peer-send').disabled || !!reusedRequest;
}
function renderPeers() {
  const peerNames=new Map(agentPeers.map(peer=>[peer.id,peer.name]));
  for(const card of $('transcript').querySelectorAll('[data-coordination-id]')){
    card.querySelector('.coordination-route').textContent=window.overkillHistory.route({from:card.dataset.peerFrom,to:card.dataset.peerTo},peerNames);
  }
  $('agent-registration').hidden = !!agentSelf;
  $('agent-identity').hidden = !agentSelf;
  $('agent-identity').textContent = agentSelf ? `${agentSelf.name} · ${agentSelf.role} · ${window.overkillWorkspace.peerScopeLabel(agentSelf)}` : '';
  $('peer-scope-heading').textContent = agentSelf?.project_id?.startsWith('repository:') ? 'REPOSITORY WORKTREES' : 'THIS CHECKOUT';
  $('agents-status').textContent = !current ? 'Select a chat to discover agents.' : agentSelf ? `Registered as ${agentSelf.name}. Registration and project scope are saved with this chat.` : 'This chat is not registered. Choose a unique workspace name and role.';
  const selected = $('peer-recipient').value;
  $('agent-peers').replaceChildren(); $('peer-recipient').replaceChildren();
  for (const peer of agentPeers) {
    const card = document.createElement('div'); card.className = 'peer-card';
    const name = document.createElement('strong'); name.textContent = `${peer.name}${peer.id === agentSelf?.id ? ' · this chat' : ''}`;
    const role = document.createElement('p'); role.className = 'muted'; role.textContent = `${peer.role}${peer.enabled ? '' : ' · disabled'}`;
    const presence=document.createElement('p');presence.className='peer-presence muted';presence.dataset.presencePeer=peer.id;presence.textContent=window.overkillWorkspace.presenceLabel(ready?peer.presence:null);
    if(peer.repository) card.append(Object.assign(document.createElement('p'),{className:'muted',textContent:`${peer.repository.branch || 'Detached checkout'} · ${peer.repository.root}`}));
    card.append(name, role, presence); $('agent-peers').append(card);
    if (peer.id !== agentSelf?.id && peer.enabled) { const option = document.createElement('option'); option.value = peer.name; option.textContent = peer.name; $('peer-recipient').append(option); }
  }
  if ([...$('peer-recipient').options].some(option => option.value === selected)) $('peer-recipient').value = selected;
  if (!agentPeers.length) $('agent-peers').textContent = 'No registered agents in this workspace yet.';
  agentControls();
}
function renderCorrespondence(messages, append = false) {
  if (!append) $('peer-messages').replaceChildren();
  if (!messages.length && !append) $('peer-messages').textContent = agentSelf ? 'No correspondence yet.' : 'Register this chat to view correspondence.';
  const names = new Map(agentPeers.map(peer => [peer.id, peer.name]));
  for (const item of messages) {
    const card = document.createElement('article'); card.className = 'peer-message'; card.dataset.state = item.state;
    const heading = document.createElement('strong'); heading.textContent = `${names.get(item.from) || item.from} → ${names.get(item.to) || item.to}`;
    const state = document.createElement('div'); state.className = `peer-state state-badge ${item.state}`; state.textContent = `${workspaceView.stateLabel(item.state)} · ${item.kind}`;
    const text = document.createElement('pre');
    const response = item.payload && typeof item.payload === 'object' && typeof item.payload.response === 'string' ? item.payload.response : null;
    text.textContent = response ?? (typeof item.payload === 'string' ? item.payload : JSON.stringify(item.payload, null, 2));
    if (response !== null && item.payload.truncated) text.textContent += '\n[Delivery excerpt truncated; full response is in the recipient chat.]';
    const date = document.createElement('small'); date.className = 'muted'; date.textContent = new Date(item.updated_at).toLocaleString();
    if (item.task_id) card.append(Object.assign(document.createElement('p'), {textContent: item.task_id, className: 'task-name'}));
    card.append(heading, state, text, date);
    const inspect = document.createElement('button'); inspect.textContent = 'Inspect task'; inspect.addEventListener('click', () => workspaceView.openTask(item)); card.append(inspect);
    if (item.from === agentSelf?.id && ['failed', 'cancelled', 'blocked'].includes(item.state) && item.kind === 'request') {
      const reuse = document.createElement('button'); reuse.textContent = 'Review and resend';
      reuse.addEventListener('click', async () => {
        const sessionID=current.id, generation=++reuseGeneration; reuse.disabled=true;
        try {
          const result=await api.taskUsage({sessionID,messageID:item.id}); if(current?.id!==sessionID || reuseGeneration!==generation)return;
          $('peer-recipient').value = names.get(item.to) || ''; $('peer-message').value = typeof item.payload === 'string' ? item.payload : JSON.stringify(item.payload, null, 2);
          $('peer-task-name').value = item.task_id || ''; $('peer-token-limit').value = result.usage?.limits?.tokens || '';
          $('peer-dependencies').value = (item.depends_on || []).join(', ');
          $('peer-contract-pins').value = window.overkillRequestAgreements.formatPins(item.required_contracts);
          reusedRequest = {requiredContracts: structuredClone(item.required_contracts || []), dependsOn: [...(item.depends_on || [])], sessionID, conversationID: item.conversation_id, taskID: item.task_id || '', costLimit: result.usage?.limits?.cost_usd || 0};
          $('peer-reuse-note').textContent = `Reusing the original task, prerequisites, agreements and remaining budget.${reusedRequest.costLimit ? ` Cost limit: $${reusedRequest.costLimit}.` : ''}`;
          $('peer-reuse-note').hidden = false; $('peer-reuse-clear').hidden = false; agentControls();
          $('peer-message').focus(); $('agents-status').textContent = 'Review before sending. The existing budget is preserved; previous work may have changed files. A blocked recipient waits for review or cancellation.';
        } catch(e) {if(current?.id===sessionID && reuseGeneration===generation)agentError(e.message);} finally {reuse.disabled=false;}
      });
      card.append(reuse);
    }
    if (item.from === agentSelf?.id && ['accepted', 'started', 'blocked'].includes(item.state)) {
      const cancel = document.createElement('button'); cancel.textContent = 'Cancel request';
      const sessionID = current.id;
      cancel.addEventListener('click', async () => {
        cancel.disabled = true;
        try { await api.cancelPeer({sessionID, messageID: item.id, revision: item.revision}); if (current?.id === sessionID) agentError(); await refreshAgents(); }
        catch (e) { if (current?.id === sessionID) { agentError(e.message); cancel.disabled = false; } }
      });
      card.append(cancel);
    }
    $('peer-messages').append(card);
  }
}
async function refreshAgents(older = false) {
  if (!ready || !current || (older && !peerPage?.has_more)) return;
  if (!older) void orchestrationPanel.refresh();
  if (agentRefreshing) { refreshPending = true; return; }
  const sessionID = current.id;
  browsingOlder = older;
  agentRefreshing = true; agentControls();
  try {
    const peers = await api.peers({sessionID});
    if (current?.id !== sessionID) return;
    agentSelf = peers.self; agentPeers = peers.peers || []; renderPeers();
    if (agentSelf) {
      const page = await api.correspondence({sessionID, ...(older ? {beforeID: peerPage.before_id} : {})});
      if (current?.id !== sessionID) return;
      peerPage = page; renderCorrespondence(page.messages || [], older); $('peer-older').hidden = !page.has_more;
    } else { peerPage = null; renderCorrespondence([]); $('peer-older').hidden = true; }
    agentError('', 'refresh');
    await workspaceView.refresh({registered: !!agentSelf});
  } catch (e) { if (current?.id === sessionID) agentError(e.message, 'refresh'); }
  finally {
    agentRefreshing = false; agentControls();
    if (refreshPending || current?.id !== sessionID) { refreshPending = false; queueMicrotask(() => refreshAgents()); }
  }
}
$('agents-toggle').addEventListener('click', () => { $('agents-panel').hidden = !$('agents-panel').hidden; $('agents-toggle').setAttribute('aria-expanded', String(!$('agents-panel').hidden)); if (!$('agents-panel').hidden) refreshAgents(); });
$('agents-refresh').addEventListener('click', () => { refreshAgents(); workspaceView.refreshReviews(); });
$('peer-older').addEventListener('click', () => refreshAgents(true));
$('agent-registration').addEventListener('submit', async event => {
  event.preventDefault(); if (!current) return;
  const sessionID = current.id; $('agent-register').disabled = true;
  try { await api.registerAgent({sessionID, name: $('agent-name').value.trim(), role: $('agent-role').value.trim(), repositoryScope: $('agent-repository-scope').checked}); if (current?.id === sessionID) agentError(); await refreshAgents(); }
  catch (e) { if (current?.id === sessionID) agentError(e.message); } finally { agentControls(); }
});
$('peer-composer').addEventListener('submit', async event => {
  event.preventDefault(); if (!current || !agentSelf || agentSending) return;
  const input = {sessionID: current.id, to: $('peer-recipient').value, message: $('peer-message').value.trim()};
  if (!input.message || !input.to) return;
  const dependencies = $('peer-dependencies').value.trim().split(/[\s,]+/).filter(Boolean);
  if (dependencies.length) input.dependsOn = dependencies;
  let pins;
  try {pins = window.overkillRequestAgreements.parsePins($('peer-contract-pins').value);} catch(e) {agentError(e.message);return;}
  if (pins.length) input.requiredContracts = pins;
  if ($('peer-task-name').value.trim()) input.taskID = $('peer-task-name').value.trim();
  if ($('peer-token-limit').value !== '') input.tokenLimit = Number($('peer-token-limit').value);
  if (reusedRequest?.sessionID === current.id && (input.taskID || '') === reusedRequest.taskID) {
    input.requiredContracts = structuredClone(reusedRequest.requiredContracts); input.dependsOn = [...reusedRequest.dependsOn]; input.conversationID = reusedRequest.conversationID; input.costLimit = reusedRequest.costLimit;
    input.tokenLimit ??= 0;
  }
  const signature = JSON.stringify(input);
  if (peerDraft?.signature !== signature) peerDraft = {signature, key: crypto.randomUUID()};
  const draft = peerDraft;
  agentSending = true; agentControls();
  try {
    const result = await api.sendPeer({...input, key: draft.key});
    if (current?.id === input.sessionID) { agentError(); $('peer-message').value = ''; $('agents-status').textContent = `Request ${result.message.state}. Refresh to follow delivery.`; }
    if (peerDraft === draft) peerDraft = null;
    if (current?.id === input.sessionID) await refreshAgents();
  } catch (e) { if (current?.id === input.sessionID) agentError(e.message); } finally { agentSending = false; agentControls(); }
});
const agreementPicker = window.overkillRequestAgreements.create({api,document,session:()=>current,getPins:()=>$('peer-contract-pins').value,onApply:pins=>{$('peer-contract-pins').value=window.overkillRequestAgreements.formatPins(pins);reuseGeneration++;}});
$('peer-choose-agreements').addEventListener('click',()=>agreementPicker.open());
const orchestrationPanel = window.overkillOrchestrationPanel.create({api, document, session: () => current});
const workspaceView = window.overkillWorkspace.create({api, document, session: () => current, peers: () => agentPeers, orchestration: orchestrationPanel});
function showSubagents() {
  $('agents-panel').hidden = false; $('agents-toggle').setAttribute('aria-expanded', 'true');
  $('team-tab-subagents').click();
}
setInterval(() => { if (ready && current && !$('agents-panel').hidden && !document.hidden && !browsingOlder) refreshAgents(); }, 3000);

// Update only presence leaves: expiry must remain visible after transport loss,
// without rebuilding peer controls or discarding a request draft.
setInterval(()=>{
  const states=new Map(agentPeers.map(peer=>[peer.id,window.overkillWorkspace.presenceLabel(ready?peer.presence:null)]));
  for(const node of document.querySelectorAll('[data-presence-peer]'))node.textContent=states.get(node.dataset.presencePeer)||'Presence unknown';
},1000);

setInterval(()=>{void clarification.sync();},500);
$('emergency-stop').addEventListener('click',async()=>{if(!ready||stoppingAll)return;stoppingAll=true;controls();$('emergency-stop-status').hidden=false;$('emergency-stop-status').textContent='Stopping agents owned by this app… Earlier effects cannot be undone.';try{const result=await api.emergencyStop();if(result.status!=='stopped'||result.reconnectRequired!==true)throw new Error('Stop outcome is unconfirmed.');clarification.reset();applyState(await api.state());$('emergency-stop-status').textContent='All agents in this app are stopped. Reconnect in Provider settings to resume; queued requests may resume. Earlier effects remain. External agents are unaffected.';}catch(e){$('emergency-stop-status').textContent='Stop request failed: '+readableError(e.message);}finally{stoppingAll=false;controls();}});

setInterval(()=>{void flowView.sync();},1000);

// ---------------------------------------------------------------------------
// Chat controls for Overkill's own agent: mode readback and Build, thinking,
// model, reasoning, Markdown answers, per-answer actions, steer, usage,
// context, goal, checkpoints, agent behaviour settings, palette, advisories.
// `var` keeps these readable from controls() before this block has run.
var lastSentLength = 0, chatSettings = null, chatConfig = null, chatModels = [], reasoningBlock = null, chatBusy = false;
var chatInfo = new Map(); // session id → {chars, compacted, localTokens, goal, backendMode}
var tools = window.overkillChatTools;
var answerText = new WeakMap(), answerQueued = new Set();
function info(id) { if (!chatInfo.has(id)) chatInfo.set(id, {chars: 0, compacted: null, localTokens: 0, goal: null, backendMode: ''}); return chatInfo.get(id); }
function renderAnswer(node, text) {
  answerText.set(node, text);
  const md = window.overkillMarkdown;
  if (!md) { node.classList.add('plain'); node.textContent = text; return; }
  node.classList.remove('plain');
  const onCopy = value => api.copyText(value);
  // /variant answers: summary table, then one column per model.
  const variants = tools?.variantSections(text);
  if (variants) { node.replaceChildren(renderVariants(md, variants, onCopy)); return; }
  node.replaceChildren(md.render(text, {onCopy}));
}
function renderVariants(md, variants, onCopy) {
  const box = document.createElement('div');
  box.append(md.render(variants.summary, {onCopy}));
  const grid = document.createElement('div'); grid.className = 'variant-grid';
  for (const item of variants.variants) {
    const card = document.createElement('section'); card.className = 'variant-card'; card.dataset.error = String(item.error);
    const title = document.createElement('h4'); title.textContent = item.model;
    const stats = document.createElement('p'); stats.className = 'variant-stats'; stats.textContent = item.stats;
    card.append(title, stats, md.render(item.body, {onCopy})); grid.append(card);
  }
  box.append(grid);
  return box;
}
// Deep plan (/deepplan, /plan deep, palette): runs plan.deep for this chat's
// folder and shows where plan.md, the diagram and the HTML plan were written.
async function runDeepPlan(root = '') {
  if (running || loading || !current || !ready) return false;
  const sessionID = current.id;
  loading = true; controls(); error();
  message('user', root ? `/deepplan ${root}` : '/deepplan'); scroll();
  $('activity').textContent = 'Mapping the workspace for a deep plan…';
  try {
    const result = await api.deepPlan({sessionID, root});
    if (current?.id !== sessionID) return true;
    const body = message('assistant', result.message || 'Deep plan written.');
    const actions = document.createElement('div'); actions.className = 'plan-actions';
    for (const [label, file] of [['Open HTML plan', result.html_path], ['Open plan.md', result.plan_path], ['Open diagram', result.diagram_path]]) {
      if (!file) continue;
      const button = document.createElement('button'); button.type = 'button'; button.className = 'md-copy'; button.textContent = label;
      button.addEventListener('click', () => api.openPlanFile(file).catch(e => error(e.message)));
      actions.append(button);
    }
    // No Retry/Undo/Fork bar: this reply is not part of the agent's history,
    // so those actions would act on the previous exchange instead.
    body.append(actions);
    $('activity').textContent = 'Deep plan written.';
  } catch (e) {
    if (current?.id === sessionID) { error(e.message); $('activity').textContent = 'Ready when you are.'; }
  } finally { loading = false; controls(); scroll(); }
  return true;
}
// Model-written session titles land a few seconds after the first answer
// (internal/api/session_titles.go); re-read the list a few times, once per chat.
const TITLE_REFRESH_DELAYS_MS = [2500, 6000, 15000];
const titleRefreshDone = new Set();
let titleRefreshTimer = null;
function refreshTitleSoon(sessionID, attempt = 0) {
  if (titleRefreshDone.has(sessionID) || current?.id !== sessionID || !tools?.titlePending(current)) return;
  if (attempt >= TITLE_REFRESH_DELAYS_MS.length) { titleRefreshDone.add(sessionID); return; }
  clearTimeout(titleRefreshTimer);
  titleRefreshTimer = setTimeout(() => {
    refresh().then(() => refreshTitleSoon(sessionID, attempt + 1)).catch(() => {});
  }, TITLE_REFRESH_DELAYS_MS[attempt]);
}
function appendAnswer(node, chunk) {
  answerText.set(node, (answerText.get(node) || '') + chunk);
  if (answerQueued.has(node)) return;
  answerQueued.add(node);
  requestAnimationFrame(() => { answerQueued.delete(node); renderAnswer(node, answerText.get(node) || ''); scroll(); });
}
$('transcript').addEventListener('click', event => {
  const link = event.target.closest?.('a.md-link');
  if (!link) return;
  event.preventDefault();
  api.copyText(link.dataset.url).then(() => { $('activity').textContent = `Link copied: ${link.dataset.url}`; }).catch(() => {});
});
// Reasoning stream (SSE "reasoning"): one collapsible block per answer.
function appendReasoning(text) {
  if (!text) return;
  if (!reasoningBlock) {
    const block = document.createElement('details'); block.className = 'reasoning';
    const summary = document.createElement('summary'); summary.textContent = 'Thinking…';
    const body = document.createElement('pre'); block.append(summary, body);
    const answer = assistant?.closest?.('article');
    if (answer) answer.before(block); else $('transcript').append(block);
    reasoningBlock = {block, summary, body};
  }
  reasoningBlock.body.textContent += text; scroll();
}
function finishReasoning() { if (reasoningBlock) reasoningBlock.summary.textContent = `Thought process (${tools.shortNumber(reasoningBlock.body.textContent.length)} characters)`; reasoningBlock = null; }
// Idle-time speculation (feature flag "speculation") predicts the next
// request after a turn ends, so it is fetched once the turn is done instead of
// arriving on the turn stream; a ready prediction becomes a chip.
async function showSpeculation(sessionID) {
  if (!sessionID || typeof api.chat?.speculation !== 'function') return;
  try {
    const result = await api.chat.speculation(sessionID);
    if (current?.id !== sessionID || running || result?.state !== 'ready') return;
    const item = window.overkillChatTools.advisoryText('speculation_ready', {content: result.summary});
    if (item && result.summary) addAdvisory(item);
  } catch {}
}
// Advisory chips (dismissible, one per kind).
function addAdvisory(item) {
  const box = $('advisories');
  for (const chip of box.querySelectorAll('.advisory-chip')) if (chip.dataset.key === item.key) chip.remove();
  const chip = document.createElement('span'); chip.className = 'advisory-chip'; chip.dataset.key = item.key;
  const text = document.createElement('span'); text.textContent = item.text; text.title = item.text;
  const close = document.createElement('button'); close.type = 'button'; close.textContent = '×'; close.setAttribute('aria-label', `Dismiss: ${item.text}`);
  close.addEventListener('click', () => { chip.remove(); box.hidden = !box.children.length; });
  chip.append(text, close); box.append(chip);
  while (box.children.length > 5) box.firstChild.remove();
  box.hidden = false;
}
function clearAdvisories() { $('advisories').replaceChildren(); $('advisories').hidden = true; }

// Mode: the backend's mode.get when it exists, else the agent's own replies to
// /safe /yolo /auto /plan /build, else the Settings default.
function effectiveMode() {
  if (!current) return '';
  return chatModes.get(current.id) || chatSettings?.autonomy || (chatSettings?.autoMode ? 'auto' : 'supervised');
}
async function readBackendMode(sessionID) {
  try {
    const result = await api.chat.mode(sessionID);
    if (!result?.available || !result.mode || current?.id !== sessionID) return;
    chatModes.set(sessionID, result.plan ? 'plan' : result.mode); info(sessionID).backendMode = result.mode; controls();
  } catch {}
}
async function chooseBuildPlan() {
  try {
    const file = await api.chat.pickPlan();
    if (!file) { controls(); return; }
    await submitMessage(`/build ${file}`);
  } catch (e) { error(e.message); controls(); }
}

// Per-chat state when a chat opens.
function chatSelected(session, history) {
  const state = info(session.id);
  state.chars = tools.estimateTokens(history.messages) * 4; state.compacted = null;
  const replyMode = tools.modeFromHistory(history.messages);
  if (replyMode) chatModes.set(session.id, replyMode);
  clearAdvisories(); hideGoalForm(); $('steer-input').value = '';
  void readBackendMode(session.id); void refreshUsage(); void refreshGoal();
  renderModels(); renderContext(); controls();
}
function turnFinished(type, data) {
  const sessionID = current?.id;
  if (!sessionID) return;
  const state = info(sessionID);
  const response = typeof data.response === 'string' ? data.response : '';
  const mode = tools.modeFromReply(response);
  if (mode) chatModes.set(sessionID, mode);
  const compacted = tools.compactTokens(response);
  if (compacted) { state.compacted = compacted.after; state.chars = 0; }
  else state.chars += response.length + lastSentLength;
  if (Number(data.tokens) > 0) state.localTokens += Number(data.tokens);
  setTimeout(() => { if (current?.id !== sessionID) return; decorateLastAnswer(); renderContext(); void readBackendMode(sessionID); void refreshUsage(); void refreshGoal(); controls(); }, 0);
}
function chatControls() {
  if (!tools) return;
  const idle = ready && !!current && !running && !loading && !evolutionBusy;
  const mode = effectiveMode();
  $('mode-chip').hidden = !current; $('mode-chip').dataset.mode = mode;
  $('mode-chip').textContent = tools.modeLabel(mode);
  $('mode-chip').title = current && chatModes.has(current.id) ? (info(current.id).backendMode ? 'Mode reported by the backend' : 'Mode from this chat’s last mode reply') : 'Settings default';
  $('thinking-level').disabled = !ready || !!running || chatBusy;
  $('chat-model').disabled = !ready || !!running || chatBusy || !chatModels.length;
  $('compact-now').disabled = !idle; $('checkpoints-open').disabled = !ready || !current; $('permissions-open').disabled = !ready || !current; $('stash-draft').disabled = !ready || !$('message').value.trim(); $('stash-open').disabled = !ready;
  const admitted = !!running && !(pendingSend?.id === running && !pendingSend.accepted);
  $('steer-row').hidden = !admitted || !current;
  $('goal-bar').hidden = !current || !ready;
  for (const id of ['goal-set', 'goal-complete', 'goal-blocked', 'goal-pause', 'goal-resume', 'goal-clear']) $(id).disabled = !idle || chatBusy;
  $('model-default').disabled = !ready || !!running || chatBusy;
  for (const button of $('transcript').querySelectorAll('.msg-actions button')) button.disabled = !idle || chatBusy;
}

// Thinking level and model (backend-wide settings, read back from config.get).
async function loadChatConfig() {
  try {
    chatConfig = await api.chat.config();
    $('thinking-level').value = chatConfig.thinking || 'off';
    const listed = await api.chat.models();
    chatModels = listed.models || [];
    if (chatConfig.model && !chatModels.some(model => model.id === chatConfig.model)) chatModels.unshift({id: chatConfig.model, name: chatConfig.model, contextWindow: 0});
  } catch { chatModels = []; }
  renderModels(); renderContext(); controls();
}
function renderModels() {
  const select = $('chat-model'), chosen = current?.model || chatConfig?.model || '';
  select.replaceChildren();
  const ids = new Set(chatModels.map(model => model.id));
  const list = chosen && !ids.has(chosen) ? [{id: chosen, name: chosen}, ...chatModels] : chatModels;
  for (const model of list) { const option = document.createElement('option'); option.value = model.id; option.textContent = model.name || model.id; select.append(option); }
  select.value = chosen;
  const differs = !!(current && chatConfig?.model && chosen && chosen !== chatConfig.model);
  select.title = differs ? `This chat uses ${chosen}. New chats use ${chatConfig.model}.` : current ? 'Model for this chat' : 'Model for new chats';
  $('model-default').hidden = !differs;
}
// Makes the open chat's model the default for new chats (models.select).
async function makeModelDefault(model = $('chat-model').value) {
  if (!model) return;
  chatBusy = true; controls();
  try { const result = await api.chat.selectModel({provider: chatConfig?.provider || undefined, model}); if (chatConfig) chatConfig.model = result?.model || model; $('activity').textContent = `New chats use ${model}.`; }
  catch (e) { error(e.message); }
  finally { chatBusy = false; renderModels(); controls(); }
}
$('model-default').addEventListener('click', () => { void makeModelDefault(); });
$('thinking-level').addEventListener('change', async () => {
  const level = $('thinking-level').value; chatBusy = true; controls();
  try { await api.chat.thinking(level); if (chatConfig) chatConfig.thinking = level; $('activity').textContent = `Thinking: ${$('thinking-level').selectedOptions[0].textContent} (all chats).`; }
  catch (e) { error(e.message); $('thinking-level').value = chatConfig?.thinking || 'off'; }
  finally { chatBusy = false; controls(); }
});
// The picker switches the open chat's model (session.set_model). With no chat
// open, or on a backend without set_model, it sets the default for new chats.
$('chat-model').addEventListener('change', async () => {
  const model = $('chat-model').value, session = current;
  if (!session) { await makeModelDefault(model); renderContext(); return; }
  if (running) { error('A turn is running in this chat. Switch the model after it finishes or is stopped.'); renderModels(); return; }
  chatBusy = true; controls();
  try {
    const result = await api.chat.setModel({sessionID: session.id, model, provider: chatConfig?.provider || undefined});
    if (result?.available === false) {
      const fallback = await api.chat.selectModel({provider: chatConfig?.provider || undefined, model});
      if (chatConfig) chatConfig.model = fallback?.model || model;
      $('activity').textContent = `New chats use ${model}. This backend can't switch an open chat; start a new chat to use it.`;
    } else {
      session.model = result.model || model;
      $('activity').textContent = `This chat now uses ${session.model}.${result.live === false ? ' It applies from the next message.' : ''}`;
    }
  } catch (e) { error(e.message); }
  finally { chatBusy = false; renderModels(); renderContext(); controls(); }
});

// Context meter (estimated from the transcript; the backend reports no budget).
function renderContext() {
  if (!current) { $('context-meter').hidden = true; $('context-label').textContent = ''; return; }
  const state = info(current.id), tokens = (state.compacted || 0) + Math.ceil(state.chars / 4);
  const model = chatModels.find(item => item.id === (current.model || chatConfig?.model));
  const view = tools.contextText(tokens, model?.contextWindow || 0);
  $('context-meter').hidden = view.percent === null; if (view.percent !== null) $('context-meter').value = view.percent;
  $('context-label').textContent = view.label;
  $('context-label').title = 'Estimated from this chat’s text (about 4 characters per token)';
}
$('compact-now').addEventListener('click', () => { void submitMessage('/compact'); });

// Usage line: session.usage when cost tracking reports this chat, else the
// tokens reported by this app session's finished turns.
async function refreshUsage() {
  const sessionID = current?.id; if (!sessionID || !ready) { $('usage-line').textContent = ''; return; }
  let text = '';
  try { const result = await api.chat.usage({sessionID}); if (result?.available) text = tools.usageText(result.report?.summary); } catch {}
  if (current?.id !== sessionID) return;
  const local = info(sessionID).localTokens;
  $('usage-line').textContent = text || (local ? `${tools.shortNumber(local)} tokens this session` : '');
  $('usage-line').title = text ? 'From the backend cost tracker' : 'Tokens reported by finished answers since the app started; the backend has no cost record for this chat';
}

// Goal bar: read from /api/goal; set and update through the agent's goal tools.
async function refreshGoal() {
  const sessionID = current?.id; if (!sessionID || !ready) return;
  let goal = null, available = true;
  try { const result = await api.chat.goal(sessionID); available = result?.available !== false; if (result?.objective) goal = result; } catch { available = false; }
  if (current?.id !== sessionID) return;
  paintGoal(sessionID, goal, available);
}
// Goal bar from the GET /api/goal or goal.* shape: status, token and time budget use.
function paintGoal(sessionID, goal, available = true) {
  const core = window.overkillHarnessCore;
  info(sessionID).goal = goal;
  const status = core.goalStatus(goal);
  $('goal-text').textContent = goal ? goal.objective : available ? 'No goal set' : 'Goal status unavailable';
  $('goal-text').title = goal ? goal.objective : '';
  $('goal-bar').dataset.status = status;
  $('goal-progress').textContent = status;
  $('goal-budget').textContent = core.goalBudgetText(goal);
  $('goal-budget').title = goal ? 'Token and time budget used' : '';
  $('goal-set').textContent = goal ? 'Change goal' : 'Set goal';
  $('goal-complete').hidden = !goal || status === 'complete'; $('goal-blocked').hidden = !goal || status === 'blocked';
  $('goal-pause').hidden = !goal || status !== 'active';
  $('goal-resume').hidden = !goal || status === 'active' || status === 'complete';
  $('goal-clear').hidden = !goal;
}
// /audit start and /audit run (session.audit). Run executes the project's
// build/test checks, so it can take minutes; the result goes to the activity
// bar and an advisory chip.
async function runAudit(command) {
  const sessionID = current?.id; if (!sessionID || !ready) return;
  if (running) { error('A turn is running in this chat. Stop it or wait, then try again.'); return; }
  chatBusy = true; controls();
  $('activity').textContent = command.action === 'snapshot' ? 'Capturing the audit baseline…' : 'Running the completion audit…';
  try {
    const result = await api.chat.audit({sessionID, action: command.action, ...(command.claims ? {claims: command.claims} : {})});
    if (current?.id !== sessionID) return;
    const text = window.overkillChatTools.auditSummary(result);
    $('activity').textContent = text;
    if (command.action === 'run') addAdvisory({key: 'audit', text: text.length > 220 ? text.slice(0, 217) + '…' : text});
  } catch (e) { error(e.message); $('activity').textContent = ''; }
  finally { chatBusy = false; controls(); }
}
// Pause, resume and clear (goal.pause / goal.resume / goal.clear). The backend
// refuses them while a turn runs in this chat.
async function goalControl(action) {
  const sessionID = current?.id; if (!sessionID || !ready) return;
  if (running) { error('A turn is running in this chat. Stop it or wait, then try again.'); return; }
  const call = {pause: api.chat.goalPause, resume: api.chat.goalResume, clear: api.chat.goalClear}[action];
  if (!call) return;
  chatBusy = true; controls();
  try {
    const result = await call(sessionID);
    if (current?.id !== sessionID) return;
    paintGoal(sessionID, result?.goal || null);
    $('activity').textContent = action === 'clear' ? (result?.cleared === false ? 'This chat had no goal.' : 'Goal cleared.') : action === 'pause' ? 'Goal paused.' : 'Goal resumed.';
  } catch (e) { error(e.message); }
  finally { chatBusy = false; controls(); }
}
$('goal-pause').addEventListener('click', () => { void goalControl('pause'); });
$('goal-resume').addEventListener('click', () => { void goalControl('resume'); });
$('goal-clear').addEventListener('click', () => { void goalControl('clear'); });
function hideGoalForm() { $('goal-form').hidden = true; $('goal-input').value = ''; }
$('goal-set').addEventListener('click', () => { $('goal-form').hidden = false; $('goal-input').value = current ? info(current.id).goal?.objective || '' : ''; $('goal-input').focus(); });
$('goal-cancel').addEventListener('click', hideGoalForm);
$('goal-form').addEventListener('submit', event => { event.preventDefault(); const text = $('goal-input').value.trim(); if (!text) return; hideGoalForm(); void submitMessage(`/goal set ${text}`); });
$('goal-complete').addEventListener('click', () => { void submitMessage('/goal complete'); });
$('goal-blocked').addEventListener('click', () => { void submitMessage('/goal blocked'); });

// Steer: guidance reaches the running agent at its next tool step.
async function steer() {
  const message = $('steer-input').value.trim(), sessionID = current?.id;
  if (!message || !sessionID || !running) return;
  $('steer-send').disabled = true;
  try { await api.chat.steer({sessionID, message}); $('steer-input').value = ''; $('activity').textContent = 'Guidance sent; the agent reads it at its next step.'; }
  catch (e) { error(e.message); } finally { $('steer-send').disabled = false; }
}
$('steer-send').addEventListener('click', () => { void steer(); });
$('steer-input').addEventListener('keydown', event => { if (event.key === 'Enter') { event.preventDefault(); void steer(); } });

// Per-answer actions on the latest answer: Retry, Undo, Fork, Copy.
function decorateLastAnswer() {
  for (const node of $('transcript').querySelectorAll('.msg-actions')) node.remove();
  const answers = $('transcript').querySelectorAll('article.message.assistant');
  const last = answers[answers.length - 1]; if (!last) return;
  const bar = document.createElement('div'); bar.className = 'msg-actions';
  const add = (label, title, fn) => { const button = document.createElement('button'); button.type = 'button'; button.textContent = label; button.title = title; button.addEventListener('click', fn); bar.append(button); };
  add('Retry', 'Remove this exchange and ask again', () => void undoLast(true));
  add('Undo', 'Remove this exchange from the agent’s memory and put your message back in the composer', () => void undoLast(false));
  add('Fork', 'Start a new chat that branches from this point', () => void forkChat());
  const lastText = answerText.get(last.querySelector('.answer-body')) || '';
  if (window.overkillChatTools.isBtwReply(lastText)) {
    add('Promote to chat', 'Add this side question and answer to the chat history (/btw promote)', () => void submitMessage('/btw promote'));
    add('Discard', 'Forget this side answer (/btw drop)', () => void submitMessage('/btw drop'));
  }
  add('Copy', 'Copy this answer', () => { const body = last.querySelector('.answer-body'); api.copyText(answerText.get(body) || body?.textContent || '').then(() => { $('activity').textContent = 'Answer copied.'; }).catch(e => error(e.message)); });
  last.append(bar);
  if (tools) chatControls();
}
function removeLastExchange() {
  const items = [...$('transcript').children], index = items.map(node => node.matches?.('article.message.user')).lastIndexOf(true);
  if (index >= 0) for (const node of items.slice(index)) node.remove();
}
const friendlyUndoError = message => /no active agent/i.test(message) ? 'Undo and retry work on answers given since the app started. Send a message first.' : message;
async function undoLast(retry) {
  const sessionID = current?.id; if (!sessionID || running) return;
  chatBusy = true; controls();
  try {
    const result = await api.chat.undo(sessionID);
    if (current?.id !== sessionID) return;
    const removed = typeof result?.removed_text === 'string' ? result.removed_text : '';
    removeLastExchange(); decorateLastAnswer();
    info(sessionID).chars = Math.max(0, info(sessionID).chars - removed.length); renderContext();
    if (retry && removed) { chatBusy = false; await submitMessage(removed); return; }
    if (removed && !$('message').value) $('message').value = removed;
    $('activity').textContent = 'Removed the last exchange from the agent’s memory. The saved chat updates after your next message.';
  } catch (e) { error(friendlyUndoError(readableError(e.message))); }
  finally { chatBusy = false; controls(); }
}
async function forkChat() {
  const sessionID = current?.id; if (!sessionID || running) return;
  chatBusy = true; controls();
  try { const result = await api.chat.fork(sessionID); chatBusy = false; await select(result.session); $('activity').textContent = 'Forked. This is the new branch; the original chat is unchanged.'; }
  catch (e) { error(e.message); } finally { chatBusy = false; controls(); }
}

// Checkpoints: files the agent saved before destructive tool calls.
async function loadCheckpoints() {
  const sessionID = current?.id; if (!sessionID) return;
  $('checkpoints-status').textContent = 'Loading…'; $('checkpoints-list').replaceChildren();
  try {
    const {checkpoints} = await api.chat.checkpoints(sessionID);
    if (current?.id !== sessionID) return;
    $('checkpoints-status').textContent = checkpoints.length ? '' : 'No checkpoints for this chat yet.';
    for (const item of checkpoints) {
      const row = document.createElement('li'), text = document.createElement('span');
      text.textContent = `${item.created}${item.reason ? ` · ${item.reason}` : ''}`; text.title = item.id;
      const restore = document.createElement('button'); restore.type = 'button'; restore.textContent = 'Restore';
      restore.addEventListener('click', async () => {
        if (restore.dataset.confirm !== 'true') { restore.dataset.confirm = 'true'; restore.textContent = 'Confirm restore'; return; }
        restore.disabled = true; $('checkpoints-status').textContent = 'Restoring…';
        try {
          const result = await api.chat.restoreCheckpoint({sessionID, id: item.id});
          $('checkpoints-status').textContent = `Restored files from ${item.created}.${result.skipped?.length ? ` Skipped (too large): ${result.skipped.join(', ')}` : ''}`;
        } catch (e) { $('checkpoints-status').textContent = readableError(e.message); restore.disabled = false; }
      });
      row.append(text, restore); $('checkpoints-list').append(row);
    }
  } catch (e) { $('checkpoints-status').textContent = readableError(e.message); }
}
function openCheckpoints() { if (!current) return; if (!$('checkpoints-dialog').open) $('checkpoints-dialog').showModal(); void loadCheckpoints(); void loadSnapshots(); }
$('checkpoints-open').addEventListener('click', openCheckpoints);
$('checkpoints-refresh').addEventListener('click', () => { void loadCheckpoints(); });
$('checkpoints-close').addEventListener('click', () => $('checkpoints-dialog').close());

// Permissions: the chat's permission ledger and its read-only (reader) switch.
const PERMISSION_KIND = {approval: 'You answered', unattended: 'Nobody to ask', blocked_command: 'Blocked command', reader_mode: 'Read-only write'};
const PERMISSION_DECISION = {allow_once: 'Allowed once', allow_session: 'Allowed for this chat', allow_global: 'Allowed everywhere', deny: 'Denied'};
async function loadPermissions() {
  const sessionID = current?.id; if (!sessionID) return;
  $('permissions-status').textContent = 'Loading…'; $('permissions-list').replaceChildren();
  try {
    const result = await api.chat.permissions(sessionID);
    if (current?.id !== sessionID) return;
    if (!result.available) { $('permissions-status').textContent = 'This backend does not keep a permission ledger yet.'; $('permissions-reader').disabled = true; return; }
    $('permissions-reader').checked = result.privilegeMode === 'reader';
    $('permissions-reader').disabled = !result.live;
    $('permissions-reader').title = result.live ? '' : 'Send a message in this chat first.';
    $('permissions-status').textContent = result.entries.length ? '' : 'No permission decisions in this chat yet.';
    for (const item of result.entries) {
      const row = document.createElement('li'), text = document.createElement('span');
      const when = item.at ? new Date(item.at).toLocaleString() : '';
      text.textContent = `${when} · ${PERMISSION_DECISION[item.decision] || item.decision} · ${item.tool}${item.kind ? ` · ${PERMISSION_KIND[item.kind] || item.kind}` : ''}${item.reason ? ` · ${item.reason}` : ''}`;
      text.title = item.args;
      row.dataset.decision = item.decision; row.append(text); $('permissions-list').append(row);
    }
  } catch (e) { $('permissions-status').textContent = readableError(e.message); }
}
function openPermissions() { if (!current) return; if (!$('permissions-dialog').open) $('permissions-dialog').showModal(); void loadPermissions(); }
$('permissions-open').addEventListener('click', openPermissions);
$('permissions-refresh').addEventListener('click', () => { void loadPermissions(); });
$('permissions-close').addEventListener('click', () => $('permissions-dialog').close());
$('permissions-reader').addEventListener('change', async event => {
  const box = event.target, sessionID = current?.id; if (!sessionID) return;
  box.disabled = true;
  try { const r = await api.chat.setPrivilege({sessionID, mode: box.checked ? 'reader' : 'writer'}); box.checked = r?.privilege_mode === 'reader'; $('permissions-status').textContent = box.checked ? 'Read-only: the agent asks before changing anything.' : 'Writer mode: tools run as usual.'; }
  catch (e) { box.checked = !box.checked; $('permissions-status').textContent = readableError(e.message); }
  finally { box.disabled = false; }
});
// Git snapshots (snapshots.*), in the Checkpoints dialog under the file checkpoints.
async function loadSnapshots() {
  const sessionID = current?.id; if (!sessionID) return;
  $('snapshots-status').textContent = 'Loading…'; $('snapshots-list').replaceChildren();
  try {
    const result = await api.chat.snapshots(sessionID);
    if (current?.id !== sessionID) return;
    $('snapshots-take').disabled = !result.available || !!running;
    if (!result.available) { $('snapshots-status').textContent = result.reason || 'Git snapshots are not available for this chat.'; return; }
    const auto = result.auto ? `Taken automatically before tools that change files (keeping ${result.keep}).` : 'Automatic snapshots are off (Exclusives → Session Tools); /snapshot and Snapshot now still work.';
    $('snapshots-status').textContent = result.snapshots.length ? auto : `No git snapshots for this chat yet. ${auto}`;
    for (const item of result.snapshots) {
      const row = document.createElement('li'), text = document.createElement('span');
      text.textContent = `${item.created} · ${item.message || 'snapshot'} · ${item.short}`; text.title = item.hash;
      const restore = document.createElement('button'); restore.type = 'button'; restore.textContent = 'Restore'; restore.disabled = !!running;
      restore.addEventListener('click', async () => {
        if (restore.dataset.confirm !== 'true') { restore.dataset.confirm = 'true'; restore.textContent = 'Confirm restore'; return; }
        restore.disabled = true; $('snapshots-status').textContent = 'Restoring…';
        try { const done = await api.chat.restoreSnapshot({sessionID, hash: item.hash}); await loadSnapshots(); $('snapshots-status').textContent = done.message; }
        catch (e) { $('snapshots-status').textContent = readableError(e.message); restore.disabled = false; }
      });
      row.append(text, restore); $('snapshots-list').append(row);
    }
  } catch (e) { $('snapshots-status').textContent = readableError(e.message); }
}
$('snapshots-take').addEventListener('click', async () => {
  const sessionID = current?.id; if (!sessionID) return;
  $('snapshots-take').disabled = true;
  try { const snap = await api.chat.createSnapshot({sessionID}); await loadSnapshots(); $('snapshots-status').textContent = `Snapshot ${snap.hash.slice(0, 10)} saved.`; }
  catch (e) { $('snapshots-status').textContent = readableError(e.message); $('snapshots-take').disabled = false; }
});
$('checkpoints-refresh').addEventListener('click', () => { void loadSnapshots(); });

// Draft stash (stash.*): Stash button, Ctrl+S, /stash, and the Drafts dialog.
async function stashDraft(text, {fromComposer = false} = {}) {
  const draft = typeof text === 'string' ? text : '';
  if (!draft.trim()) { error('There is nothing in the chat box to stash.'); return false; }
  try {
    const result = await api.chat.stashSave({text: draft});
    if (fromComposer && $('message').value === draft) $('message').value = '';
    error(); $('activity').textContent = `Draft stashed (${result.count} in the stash${result.dropped ? `; ${result.dropped} oldest dropped` : ''}). /stash pop or Drafts brings it back.`;
    controls(); return true;
  } catch (e) { error(readableError(e.message)); return false; }
}
async function restoreStash(id) {
  const existing = $('message').value;
  // Restoring never loses what is in the chat box: it is stashed first.
  if (existing.trim()) { const saved = await stashDraft(existing, {fromComposer: true}); if (!saved) return false; }
  const entry = await api.chat.stashPop(id ? {id} : {});
  $('message').value = entry.text; $('message').focus(); controls();
  $('activity').textContent = existing.trim() ? 'Draft restored; what was in the chat box was stashed.' : 'Draft restored from the stash.';
  return true;
}
async function stashCommand(command) {
  if (command.action === 'save') return stashDraft(command.text);
  if (command.action === 'list') { await openStash(); return true; }
  try {
    const {entries} = await api.chat.stashList();
    const entry = entries[command.index];
    if (!entry) { error(entries.length ? `There is no draft ${command.index}; /stash list shows ${entries.length}.` : 'The stash is empty.'); return false; }
    // The /stash pop command itself was in the chat box; replace it.
    if ($('message').value.trim().toLowerCase().startsWith('/stash')) $('message').value = '';
    await restoreStash(entry.id); return false;
  } catch (e) { error(readableError(e.message)); return false; }
}
async function loadStash() {
  $('stash-status').textContent = 'Loading…'; $('stash-list').replaceChildren();
  try {
    const result = await api.chat.stashList();
    if (!result.available) { $('stash-status').textContent = 'This backend does not support the draft stash yet.'; return; }
    $('stash-status').textContent = result.entries.length ? '' : 'No stashed drafts. Press Ctrl+S in the chat box to stash one.';
    result.entries.forEach((item, index) => {
      const row = document.createElement('li'), text = document.createElement('span');
      text.className = 'stash-preview'; text.textContent = `${index}. ${item.text}`; text.title = item.savedAt;
      const restore = document.createElement('button'); restore.type = 'button'; restore.textContent = 'Restore';
      restore.addEventListener('click', async () => { try { await restoreStash(item.id); $('stash-dialog').close(); } catch (e) { $('stash-status').textContent = readableError(e.message); } });
      const drop = document.createElement('button'); drop.type = 'button'; drop.textContent = 'Delete';
      drop.addEventListener('click', async () => {
        if (drop.dataset.confirm !== 'true') { drop.dataset.confirm = 'true'; drop.textContent = 'Confirm delete'; return; }
        try { await api.chat.stashDrop({id: item.id}); await loadStash(); } catch (e) { $('stash-status').textContent = readableError(e.message); }
      });
      row.append(text, restore, drop); $('stash-list').append(row);
    });
  } catch (e) { $('stash-status').textContent = readableError(e.message); }
}
async function openStash() { if (!$('stash-dialog').open) $('stash-dialog').showModal(); await loadStash(); }
$('stash-draft').addEventListener('click', () => { void stashDraft($('message').value, {fromComposer: true}); });
$('stash-open').addEventListener('click', () => { void openStash(); });
$('stash-refresh').addEventListener('click', () => { void loadStash(); });
$('stash-close').addEventListener('click', () => $('stash-dialog').close());
$('message').addEventListener('keydown', event => { if ((event.ctrlKey || event.metaKey) && !event.shiftKey && !event.altKey && event.key.toLowerCase() === 's') { event.preventDefault(); if (ready) void stashDraft($('message').value, {fromComposer: true}); } });
$('message').addEventListener('input', () => { $('stash-draft').disabled = !ready || !$('message').value.trim(); });

// Settings → Agent behaviour and Usage.
var BEHAVIOUR_DEFAULTS = {thinking: 'off', personality: 'subtle', language: 'en', rewriter: false, autoMemory: false, compaction: 'auto', compactSoft: 50, compactHard: 95, fallbackModels: [], safetyProfile: 'yolo', maxSessions: 0, bashValidators: true, promptCompress: false, reflexion: true, harnessDigest: true, standingOrders: true, introspection: true};
// Context-engine checkboxes in Settings → Agent behaviour (docs/context-engines.md).
var CONTEXT_SWITCHES = [['behaviour-compress', 'promptCompress'], ['behaviour-reflexion', 'reflexion'], ['behaviour-harness', 'harnessDigest'], ['behaviour-orders', 'standingOrders'], ['behaviour-introspection', 'introspection']];
function fillBehaviour(saved) {
  const value = {...BEHAVIOUR_DEFAULTS, ...(saved || {})};
  $('behaviour-thinking').value = value.thinking; $('behaviour-personality').value = value.personality; $('behaviour-language').value = value.language;
  $('behaviour-safety').value = value.safetyProfile; $('behaviour-compaction').value = value.compaction;
  $('behaviour-soft').value = String(value.compactSoft); $('behaviour-hard').value = String(value.compactHard);
  $('behaviour-rewriter').checked = value.rewriter; $('behaviour-memory').checked = value.autoMemory;
  $('behaviour-max-sessions').value = String(value.maxSessions); $('behaviour-bash-validators').checked = value.bashValidators;
  $('behaviour-fallbacks').value = value.fallbackModels.join(', ');
  for (const [id, key] of CONTEXT_SWITCHES) if ($(id)) $(id).checked = value[key] === true;
}
function readBehaviour() {
  return {thinking: $('behaviour-thinking').value, personality: $('behaviour-personality').value, language: $('behaviour-language').value.trim() || 'en',
    safetyProfile: $('behaviour-safety').value, compaction: $('behaviour-compaction').value,
    compactSoft: Number($('behaviour-soft').value) || 50, compactHard: Number($('behaviour-hard').value) || 95,
    rewriter: $('behaviour-rewriter').checked, autoMemory: $('behaviour-memory').checked,
    maxSessions: Math.max(0, Math.trunc(Number($('behaviour-max-sessions').value) || 0)), bashValidators: $('behaviour-bash-validators').checked,
    fallbackModels: $('behaviour-fallbacks').value.split(',').map(item => item.trim()).filter(Boolean),
    ...Object.fromEntries(CONTEXT_SWITCHES.map(([id, key]) => [key, $(id) ? $(id).checked : BEHAVIOUR_DEFAULTS[key]]))};
}
async function showUsage(load) {
  $('usage-output').textContent = 'Loading…';
  try { $('usage-output').textContent = await load(); } catch (e) { $('usage-output').textContent = readableError(e.message); }
}
const summaryLine = (title, summary) => `${title}: ${tools.usageText(summary) || 'no recorded usage'}${summary?.request_count ? ` (${summary.request_count} requests)` : ''}`;
$('usage-chat-today').addEventListener('click', () => showUsage(async () => {
  if (!ready) return 'Connect the chat backend first.';
  const result = await api.chat.usage({scope: 'daily'});
  return result.available ? summaryLine('Chat backend today', result.daily) : `Chat cost tracking is off: ${result.message || 'not configured'}.`;
}));
$('usage-chat-all').addEventListener('click', () => showUsage(async () => {
  if (!ready) return 'Connect the chat backend first.';
  const result = await api.chat.usage({scope: 'all'});
  if (!result.available) return `Chat cost tracking is off: ${result.message || 'not configured'}.`;
  const lines = [summaryLine('Chat backend, all time', result.report?.summary)];
  for (const [model, summary] of Object.entries(result.report?.by_model || {})) lines.push(summaryLine(`  ${model}`, summary));
  return lines.join('\n');
}));
// cli.usage: `overkill usage --json` over the shared Overkill home (CLI and team tools).
$('usage-cli').addEventListener('click', () => showUsage(async () => {
  const result = await api.cli.usage(30);
  if (result?.summary) {
    const lines = [summaryLine('Overkill, last 30 days', result.summary)];
    for (const [model, summary] of Object.entries(result.by_model || {})) lines.push(summaryLine(`  ${model}`, summary));
    return lines.join('\n');
  }
  return JSON.stringify(result, null, 2);
}));

// Plugin commands join the "/" hint and the palette once the backend runs.
async function loadPluginCommands() {
  try { const st = await window.overkill.chat.plugins(); tools.setPluginSlash(st?.available && st.enabled ? st.commands : []); }
  catch { tools.setPluginSlash([]); }
}
document.addEventListener('overkill:plugins-changed', () => { if (ready) void loadPluginCommands(); });

// "/" hint in the composer.
var slashIndex = 0;
function hideSlashHint() { $('slash-hint').hidden = true; $('slash-hint').replaceChildren(); }
function renderSlashHint() {
  const matches = tools.slashMatches($('message').value);
  if (!matches.length || $('message').disabled) { hideSlashHint(); return; }
  slashIndex = Math.min(slashIndex, matches.length - 1);
  $('slash-hint').replaceChildren(...matches.map((item, index) => {
    const button = document.createElement('button'); button.type = 'button'; button.setAttribute('role', 'option'); button.setAttribute('aria-selected', String(index === slashIndex));
    const name = document.createElement('span'); name.textContent = item.command + (item.args ? ` ${item.args}` : '');
    const hint = document.createElement('span'); hint.className = 'muted'; hint.textContent = item.description;
    button.append(name, hint);
    button.addEventListener('mousedown', event => event.preventDefault());
    button.addEventListener('click', () => completeSlash(item));
    return button;
  }));
  $('slash-hint').hidden = false;
}
function completeSlash(item) {
  if (item.command === '/build') { hideSlashHint(); $('message').value = ''; void chooseBuildPlan(); return; }
  $('message').value = item.command + (item.args ? ' ' : ''); hideSlashHint(); $('message').focus();
}
$('message').addEventListener('input', () => { slashIndex = 0; renderSlashHint(); });
$('message').addEventListener('blur', () => setTimeout(hideSlashHint, 100));
$('message').addEventListener('keydown', event => {
  if ($('slash-hint').hidden) return;
  const matches = tools.slashMatches($('message').value);
  if (!matches.length) return;
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') { event.preventDefault(); slashIndex = (slashIndex + (event.key === 'ArrowDown' ? 1 : matches.length - 1)) % matches.length; renderSlashHint(); }
  else if (event.key === 'Tab') { event.preventDefault(); completeSlash(matches[slashIndex] || matches[0]); }
  else if (event.key === 'Escape') { event.preventDefault(); hideSlashHint(); }
});

// Ctrl+K: chat actions and slash commands (the team view keeps its own palette).
var paletteItems = [], paletteIndex = 0, paletteBack = null;
function paletteActions() {
  const idle = ready && !!current && !running && !loading;
  const actions = [
    {label: 'New chat', run: () => $('new-session').click(), enabled: !$('new-session').disabled},
    {label: 'Refresh chats', run: () => $('refresh').click(), enabled: !$('refresh').disabled},
    {label: 'Provider and agent behaviour settings', hint: 'thinking personality safety profile usage', run: () => $('settings-button').click(), enabled: !$('settings-button').disabled},
    {label: 'Compact now', hint: '/compact context', run: () => submitMessage('/compact'), enabled: idle},
    {label: 'Set goal…', hint: '/goal', run: () => $('goal-set').click(), enabled: idle},
    {label: 'Checkpoints…', hint: 'restore files git snapshots rollback', run: openCheckpoints, enabled: ready && !!current},
    {label: 'Permissions…', hint: '/permissions approvals ledger read-only', run: openPermissions, enabled: ready && !!current},
    {label: 'Stash draft', hint: 'Ctrl+S /stash', run: () => stashDraft($('message').value, {fromComposer: true}), enabled: ready && !!$('message').value.trim()},
    {label: 'Stashed drafts…', hint: '/stash list /stash pop', run: openStash, enabled: ready},
    {label: 'Promote side answer', hint: '/btw promote', run: () => submitMessage('/btw promote'), enabled: idle},
    {label: 'Retry last answer', run: () => undoLast(true), enabled: idle},
    {label: 'Undo last exchange', run: () => undoLast(false), enabled: idle},
    {label: 'Fork this chat', hint: 'branch', run: forkChat, enabled: idle},
    {label: 'Stop response', run: () => $('stop').click(), enabled: !$('stop').hidden},
    {label: 'Toggle canvas', run: () => $('canvas-toggle').click(), enabled: true},
    {label: 'Toggle agents panel', run: () => $('agents-toggle').click(), enabled: true},
    {label: 'Sub-agents', hint: 'LATS races contract runs file conflicts /lats', run: showSubagents, enabled: ready && !!current},
    {label: 'Exclusives', hint: '32 things nobody else has', run: () => harness.show('exclusives'), enabled: true},
    {label: 'Fun', hint: 'DOOM, fun facts, movie quotes, cooking mode, milestones', run: () => harness.show('fun'), enabled: true},
    {label: 'Play DOOM', hint: '/doom', run: () => harness.openDoom(), enabled: ready},
    {label: 'Back to the chat', run: () => harness.show('chat'), enabled: harness.view !== 'chat'},
    {label: `Use ${$('chat-model').value || 'this model'} for new chats`, hint: 'default model', run: () => makeModelDefault(), enabled: ready && !running && !!$('chat-model').value},
    {label: 'Pause goal', hint: '/goal pause', run: () => goalControl('pause'), enabled: idle && !$('goal-pause').hidden},
    {label: 'Resume goal', hint: '/goal resume', run: () => goalControl('resume'), enabled: idle && !$('goal-resume').hidden},
    {label: 'Clear goal', hint: '/goal clear', run: () => goalControl('clear'), enabled: idle && !$('goal-clear').hidden},
    {label: 'AI accounts & team commands', hint: 'Ctrl+Shift+P', run: () => document.dispatchEvent(new KeyboardEvent('keydown', {key: 'P', ctrlKey: true, shiftKey: true, bubbles: true})), enabled: true},
  ];
  for (const option of $('thinking-level').options) actions.push({label: `Thinking: ${option.textContent}`, hint: 'reasoning level', run: () => { $('thinking-level').value = option.value; $('thinking-level').dispatchEvent(new Event('change')); }, enabled: !$('thinking-level').disabled});
  for (const item of tools.allSlash()) {
    const direct = item.plugin !== undefined || (!item.args && (!item.command.startsWith('/goal') || ['/goal pause', '/goal resume', '/goal clear'].includes(item.command)));
    actions.push({label: item.command, hint: item.description, enabled: idle, run: () => {
      if (item.command === '/build') return chooseBuildPlan();
      if (direct) return submitMessage(item.command);
      $('message').value = item.command + ' '; $('message').focus();
    }});
  }
  return actions;
}
function renderPalette() {
  paletteItems = tools.filterActions(paletteActions(), $('chat-palette-input').value).filter(item => item.enabled);
  paletteIndex = Math.max(0, Math.min(paletteIndex, paletteItems.length - 1));
  $('chat-palette-list').replaceChildren(...paletteItems.map((item, index) => {
    const row = document.createElement('li'); row.setAttribute('role', 'option'); row.setAttribute('aria-selected', String(index === paletteIndex));
    const label = document.createElement('span'); label.textContent = item.label;
    const hint = document.createElement('span'); hint.className = 'muted'; hint.textContent = item.hint || '';
    row.append(label, hint); row.addEventListener('click', () => runPalette(index));
    return row;
  }));
}
function runPalette(index) {
  const item = paletteItems[index]; if (!item) return;
  $('chat-palette').close();
  Promise.resolve().then(item.run).catch(e => error(e.message));
}
function openPalette() {
  paletteBack = document.activeElement; $('chat-palette-input').value = ''; paletteIndex = 0; renderPalette();
  $('chat-palette').showModal(); $('chat-palette-input').focus();
}
$('chat-palette-input').addEventListener('input', () => { paletteIndex = 0; renderPalette(); });
$('chat-palette-input').addEventListener('keydown', event => {
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') { event.preventDefault(); if (paletteItems.length) paletteIndex = (paletteIndex + (event.key === 'ArrowDown' ? 1 : paletteItems.length - 1)) % paletteItems.length; renderPalette(); }
  else if (event.key === 'Enter') { event.preventDefault(); runPalette(paletteIndex); }
});
$('chat-palette').addEventListener('close', () => { if (paletteBack?.isConnected) paletteBack.focus?.(); paletteBack = null; });
// Capture phase, so the team view's document-level Ctrl+K handler does not
// also open its palette while the chat view is showing.
window.addEventListener('keydown', event => {
  if (!(event.ctrlKey || event.metaKey) || event.altKey || event.shiftKey || event.key.toLowerCase() !== 'k') return;
  if (!$('team-view').hidden) return;
  const open = document.querySelector('dialog[open]');
  if (open && open.id !== 'chat-palette') return;
  event.preventDefault(); event.stopPropagation();
  if ($('chat-palette').open) $('chat-palette').close(); else openPalette();
}, true);
// Esc stops the running answer, as Memo's line says (not while a dialog,
// the team view or a Fun / Exclusives page is open).
window.addEventListener('keydown', event => {
  if (event.key !== 'Escape' || event.defaultPrevented || !running || $('stop').hidden) return;
  if (document.querySelector('dialog[open]') || !$('team-view').hidden || harness.view !== 'chat') return;
  event.preventDefault(); $('stop').click();
});
controls();
