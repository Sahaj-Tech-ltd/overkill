'use strict';
// Agents panel → Sub-agents tab: live LATS races (one row per branch),
// contract-driven children and FileStateTracker conflicts for the current
// chat, from orchestration.status (desktop/src/orchestration.cjs).
(function(root) {
  const BRANCH_LABELS = Object.freeze({pending: 'Waiting', running: 'Running', completed: 'Completed', failed: 'Failed', cancelled: 'Cancelled', timeout: 'Timed out'});
  const RACE_LABELS = Object.freeze({running: 'Racing', finished: 'Winner picked', no_winner: 'No branch passed', cancelled: 'Cancelled', failed: 'Failed'});
  const CONFLICT_LABELS = Object.freeze({child_wrote_parent_read: 'Sub-agent changed a file the main agent read', sibling_write: 'Two sub-agents wrote the same file'});
  const branchLabel = status => BRANCH_LABELS[status] || 'Unknown';
  const raceLabel = status => RACE_LABELS[status] || 'Unknown';
  const conflictLabel = kind => CONFLICT_LABELS[kind] || String(kind || 'Conflict').replaceAll('_', ' ');
  const baseName = path => String(path || '').split(/[\\/]/).filter(Boolean).pop() || String(path || '');

  // One line per branch: what the user needs to follow a race at a glance.
  function branchLine(branch) {
    const parts = [`${branch.id} · ${branchLabel(branch.status)}`, `${branch.toolCalls} tool call${branch.toolCalls === 1 ? '' : 's'}`];
    if (branch.status === 'running' && branch.lastTool) parts.push(`last: ${branch.lastTool}`);
    if (branch.scored) parts.push(`score ${branch.score.toFixed(2)}`);
    if (branch.check) parts.push(`check ${branch.check.passed ? 'passed' : 'failed'}`);
    if (branch.winner) parts.push('winner');
    return parts.join(' · ');
  }
  function winnerNote(branch) {
    if (!branch?.winner) return '';
    if (branch.merged) return 'Merged into the current branch.';
    if (branch.kept && branch.gitBranch) return `Committed on ${branch.gitBranch}. Merge it to keep the change.`;
    return branch.note || 'No changes to keep.';
  }

  function create({api, document: doc, session}) {
    const $ = id => doc.getElementById(id);
    const el = (tag, text, className) => { const node = doc.createElement(tag); if (text !== undefined) node.textContent = text; if (className) node.className = className; return node; };
    let generation = 0, busy = false, last = null;
    function reset() { generation++; last = null; $('orchestration-view')?.replaceChildren(); }
    function render(view) {
      const container = $('orchestration-view'); if (!container) return;
      container.replaceChildren();
      if (!view?.ready) { container.append(el('p', `Sub-agents for this chat ${view?.reason || 'start with its first message'}.`, 'muted')); return; }
      // LATS races
      container.append(el('div', 'LATS RACES', 'section-label'));
      container.append(el('p', view.lats.available ? `/lats N <task> races N child agents (default ${view.defaultBranches}, at most ${view.maxBranches}), each in its own git worktree. The first passing branch cancels the rest.` : `LATS is unavailable here: ${view.lats.reason}`, 'muted'));
      if (!view.races.length) container.append(el('p', 'No races in this chat yet.', 'muted'));
      for (const race of view.races) {
        const card = el('article', undefined, 'contract-card'); card.dataset.raceId = race.id; card.dataset.state = race.status;
        card.append(el('strong', race.task), el('p', `${race.id} · ${raceLabel(race.status)}`, 'muted'));
        const branches = el('ol', undefined, 'lats-branches');
        for (const branch of race.branches) {
          const item = el('li', undefined, 'lats-branch'); item.dataset.state = branch.status; item.dataset.branch = branch.id;
          item.append(el('span', branchLine(branch)), el('small', branch.approach, 'muted'));
          if (branch.error && branch.status !== 'cancelled') item.append(el('small', branch.error, 'panel-error'));
          if (branch.files.length) item.append(el('small', `Wrote ${branch.files.map(baseName).join(', ')}`, 'muted'));
          if (branch.winner) item.append(el('small', winnerNote(branch)));
          branches.append(item);
        }
        card.append(branches);
        if (race.summary) card.append(el('p', race.summary, 'muted'));
        if (race.error) card.append(el('p', race.error, 'panel-error'));
        if (race.status === 'running') {
          const cancel = el('button', 'Cancel race'); cancel.type = 'button';
          cancel.addEventListener('click', async () => { cancel.disabled = true; try { await api.orchestration.latsCancel({sessionID: session()?.id, raceID: race.id}); await refresh(); } catch (error) { card.append(el('p', String(error?.message || error), 'panel-error')); cancel.disabled = false; } });
          card.append(cancel);
        }
        container.append(card);
      }
      // Contract children
      container.append(el('div', 'CONTRACT RUNS', 'section-label'));
      container.append(el('p', view.contracts.available ? 'Started by the agent (delegate_task with a contract) or from the contract editor (Run autonomously). Writes outside the contract scope end the run; acceptance commands decide completion.' : `Contract runs are unavailable: ${view.contracts.reason}`, 'muted'));
      if (!view.contractItems.length) container.append(el('p', 'No contract runs in this chat yet.', 'muted'));
      for (const item of view.contractItems) {
        const card = el('article', undefined, 'contract-card'); card.dataset.contractRun = item.id; card.dataset.state = item.status;
        card.append(el('strong', item.goal.split('\n')[0] || item.id), el('p', `${item.id} · ${item.status || 'unknown'} · ${item.steps} turn${item.steps === 1 ? '' : 's'}`, 'muted'));
        if (item.done.length || item.pending.length) card.append(el('small', `Outputs done: ${item.done.join(', ') || 'none'}${item.pending.length ? ` · pending: ${item.pending.join(', ')}` : ''}`, 'muted'));
        for (const check of item.acceptance) card.append(el('small', `${check.name}: ${check.passed ? 'passed' : 'failed'}`));
        if (item.reason) card.append(el('p', item.reason, item.status === 'completed' ? 'muted' : 'panel-error'));
        if (item.running) {
          const cancel = el('button', 'Stop run'); cancel.type = 'button';
          cancel.addEventListener('click', async () => { cancel.disabled = true; try { await api.orchestration.contractCancel({sessionID: session()?.id, contractID: item.id}); await refresh(); } catch (error) { card.append(el('p', String(error?.message || error), 'panel-error')); cancel.disabled = false; } });
          card.append(cancel);
        }
        container.append(card);
      }
      // File conflicts
      const conflicts = view.fileState.conflicts;
      container.append(el('div', 'FILE CONFLICTS', 'section-label'));
      container.append(el('p', `${view.fileState.reads} reads and ${view.fileState.writes} writes tracked across the main agent and its sub-agents. ${conflicts.length ? `${conflicts.length} conflict${conflicts.length === 1 ? '' : 's'}:` : 'No conflicts.'}`, 'muted'));
      for (const conflict of [...conflicts].reverse()) {
        const card = el('article', undefined, 'check-card'); card.dataset.conflict = conflict.kind; card.dataset.state = 'failed';
        card.append(el('strong', `${conflictLabel(conflict.kind)}: ${baseName(conflict.path)}`), el('p', `${conflict.writer} after ${conflict.other} · ${conflict.path}`, 'muted'));
        container.append(card);
      }
    }
    async function refresh() {
      const id = session()?.id; if (!id || !api?.orchestration) return null;
      if (busy) return last;
      busy = true; const request = ++generation;
      try {
        const view = await api.orchestration.status({sessionID: id});
        if (request !== generation || session()?.id !== id) return null;
        last = view; render(view); return view;
      } catch (error) {
        if (request === generation) $('orchestration-view')?.replaceChildren(el('p', String(error?.message || error), 'panel-error'));
        return null;
      } finally { busy = false; }
    }
    // /lats N <task>: start a race and show its progress here.
    async function startLats(command) {
      const id = session()?.id; if (!id) throw new Error('Select a chat first.');
      const result = await api.orchestration.latsStart({sessionID: id, command});
      await refresh();
      return result;
    }
    return {refresh, reset, render, startLats};
  }
  const exported = {create, branchLine, winnerNote, conflictLabel, raceLabel};
  if (typeof module === 'object' && module.exports) module.exports = exported; else root.overkillOrchestrationPanel = exported;
})(typeof window === 'undefined' ? globalThis : window);
