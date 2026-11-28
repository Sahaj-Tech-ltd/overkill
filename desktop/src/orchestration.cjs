'use strict';
// Orchestration exclusives for Overkill's own agent: LATS races (/lats),
// contract children started from the contract editor, and the
// FileStateTracker conflict view. Each call validates its input here so the
// renderer never chooses an RPC method or raw parameters
// (internal/api/orchestration_handlers.go serves them).

const RACE_ID = /^race-[0-9a-f]{8}$/;
const CONTRACT_ID = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/;
const MAX_TASK = 16000;
const MAX_COMMANDS = 20;

// "/lats 3 fix the flaky test" -> {branches: 3, task}; "/lats fix it" uses the
// backend default (orchestration.lats.default_branches).
function parseLatsCommand(text) {
  const match = /^\/lats(?:\s+([\s\S]*))?$/i.exec(typeof text === 'string' ? text.trim() : '');
  if (!match) return null;
  let rest = (match[1] || '').trim(), branches = 0;
  const count = /^(\d{1,2})\s+([\s\S]+)$/.exec(rest);
  if (count) { branches = Number(count[1]); rest = count[2].trim(); }
  if (!rest) return {error: 'Write the task after /lats, for example /lats 3 make the parser tests pass.'};
  if (branches === 1 || branches > 16) return {error: 'A race needs 2 or more branches (the backend caps it at orchestration.lats.max_branches).'};
  if (rest.length > MAX_TASK) return {error: `Keep the task under ${MAX_TASK.toLocaleString('en-US')} characters.`};
  return {branches, task: rest};
}

// Interface contract (coordination contract editor) -> subagent.Contract for
// an autonomous child. Acceptance criteria stay prose in the goal; the
// commands the user lists become acceptance checks that decide completion.
function contractFromSpec(spec, {commands = [], isolate = false, merge = false} = {}) {
  if (!spec || typeof spec !== 'object') throw new Error('Choose a saved contract first.');
  const name = String(spec.name || '').trim(), endpoint = String(spec.endpoint || '').trim();
  if (!name || !endpoint) throw new Error('The contract needs a name and an interface.');
  const lines = value => (Array.isArray(value) ? value : String(value || '').split('\n')).map(line => String(line).trim()).filter(Boolean);
  const checks = lines(commands);
  // An empty scope would let the child write anywhere (subagent.Contract treats
  // no scope as unrestricted), so a run from the editor needs owned paths.
  const scope = lines(spec.owned_paths);
  if (!scope.length) throw new Error('Add at least one owned path: the run may write only inside the owned paths.');
  if (checks.length > MAX_COMMANDS) throw new Error(`Use at most ${MAX_COMMANDS} acceptance commands.`);
  const files = (Array.isArray(spec.artifacts) ? spec.artifacts : []).map(a => String(a?.path || '').trim()).filter(Boolean);
  if (!files.length && !checks.length) throw new Error('Add an artifact path to the contract or at least one acceptance command, so the run can be verified.');
  const criteria = lines(spec.acceptance_criteria);
  const goal = [`Implement the interface contract "${name}" (${endpoint}), schema version ${spec.schema_version || '1'}.`,
    spec.schema ? `Response schema:\n${JSON.stringify(spec.schema, null, 2)}` : '',
    criteria.length ? `Acceptance criteria:\n${criteria.map(c => `- ${c}`).join('\n')}` : ''].filter(Boolean).join('\n\n');
  const acceptance = checks.map((cmd, i) => ({name: `check ${i + 1}`, cmd, expect_exit: 0}));
  const outputs = files.map(path => ({kind: 'file', spec: path}));
  if (!outputs.length) outputs.push({kind: 'behavior', spec: 'acceptance commands pass'});
  const contract = {goal, scope, expected_outputs: outputs, acceptance};
  if (isolate) { contract.isolation = 'worktree'; if (merge) contract.merge_back = true; }
  return contract;
}

const str = (value, max) => (typeof value === 'string' ? value.slice(0, max) : '');
const num = value => (Number.isFinite(Number(value)) ? Number(value) : 0);
const list = (value, max) => (Array.isArray(value) ? value.slice(0, max) : []);

// Only the fields the panel shows, as plain values.
function statusView(raw) {
  if (!raw || raw.ready !== true || !raw.status || typeof raw.status !== 'object') return {ready: false, reason: str(raw?.reason, 300)};
  const s = raw.status;
  const feature = f => ({available: f?.available === true, reason: str(f?.reason, 400)});
  return {
    ready: true,
    lats: feature(s.lats), contracts: feature(s.contracts),
    defaultBranches: num(s.default_branches), maxBranches: num(s.max_branches),
    races: list(s.races, 20).map(r => ({
      id: str(r?.id, 40), task: str(r?.task, 400), status: str(r?.status, 20), winner: str(r?.winner, 20), summary: str(r?.summary, 600), error: str(r?.error, 600),
      branches: list(r?.branches, 16).map(b => ({id: str(b?.id, 10), approach: str(b?.approach, 200), status: str(b?.status, 20), score: num(b?.score), scored: b?.scored === true,
        toolCalls: num(b?.tool_calls), lastTool: str(b?.last_tool, 200), files: list(b?.files_written, 50).map(f => str(f, 400)), error: str(b?.error, 400),
        check: b?.check ? {passed: b.check.passed === true, command: str(b.check.command, 200), output: str(b.check.output, 600)} : null,
        gitBranch: str(b?.git_branch, 200), kept: b?.kept === true, merged: b?.merged === true, note: str(b?.note, 400), winner: b?.winner === true})),
    })),
    contractItems: list(s.contract_items, 50).map(c => ({id: str(c?.id, 128), goal: str(c?.goal, 300), running: c?.running === true,
      status: str(c?.report?.status, 30) || (c?.running ? 'running' : ''), reason: str(c?.report?.reason, 400) || str(c?.error, 400),
      done: list(c?.status?.done, 50).map(d => str(d, 200)), pending: list(c?.status?.pending, 50).map(d => str(d, 200)),
      steps: num(c?.status?.steps_used ?? c?.report?.steps_used),
      acceptance: list(c?.report?.acceptance, 20).map(a => ({name: str(a?.name, 100), passed: a?.passed === true}))})),
    fileState: {reads: num(s.file_state?.reads), writes: num(s.file_state?.writes),
      conflicts: list(s.file_state?.conflicts, 200).map(c => ({kind: str(c?.kind, 40), path: str(c?.path, 600), writer: str(c?.writer, 128), other: str(c?.other, 128), at: str(c?.at, 40)}))},
  };
}

function createOrchestrationCalls({backend, sessionID, admit = () => {}}) {
  const ready = () => { if (!backend.credentials) throw new Error('The chat backend is not connected.'); };
  const object = value => (value && typeof value === 'object' && !Array.isArray(value) ? value : {});
  return {
    status: async input => {
      ready();
      return statusView(await backend.call('orchestration.status', {session_id: sessionID(object(input).sessionID)}));
    },
    latsStart: async input => {
      ready(); admit();
      const value = object(input);
      const parsed = typeof value.command === 'string' ? parseLatsCommand(value.command) : {branches: Number(value.branches) || 0, task: String(value.task || '').trim()};
      if (!parsed || parsed.error) throw new Error(parsed?.error || 'Use /lats N <task>.');
      if (!parsed.task) throw new Error('Write the task to race.');
      const params = {session_id: sessionID(value.sessionID), task: parsed.task};
      if (parsed.branches) params.branches = parsed.branches;
      const result = await backend.call('lats.start', params);
      return {raceID: str(result?.race_id, 40)};
    },
    latsCancel: async input => {
      ready();
      const value = object(input);
      if (!RACE_ID.test(String(value.raceID || ''))) throw new Error('Invalid race.');
      await backend.call('lats.cancel', {session_id: sessionID(value.sessionID), race_id: value.raceID});
      return {cancelled: true};
    },
    contractRun: async input => {
      ready(); admit();
      const value = object(input);
      const contract = contractFromSpec(value.spec, {commands: value.commands, isolate: value.isolate === true, merge: value.merge === true});
      const result = await backend.call('contract.run', {session_id: sessionID(value.sessionID), contract});
      return {contractID: str(result?.contract_id, 128)};
    },
    contractCancel: async input => {
      ready();
      const value = object(input);
      if (!CONTRACT_ID.test(String(value.contractID || ''))) throw new Error('Invalid contract run.');
      await backend.call('contract.cancel', {session_id: sessionID(value.sessionID), contract_id: value.contractID});
      return {cancelled: true};
    },
  };
}

module.exports = {createOrchestrationCalls, parseLatsCommand, contractFromSpec, statusView};
