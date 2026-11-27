'use strict';
// IPC for the "Git graph & history" dialog (git-graph.cjs, pr-inbox.cjs).
// main.cjs calls registerGitTools once; every handler is `desktop:gitx:<name>`
// and preload.cjs exposes the same names as window.overkill.gitx.
const path = require('node:path');
const {GitGraph} = require('./git-graph.cjs');
const {PrInbox, parsePrUrl, repoFromRemote} = require('./pr-inbox.cjs');
const {git} = require('./worktrees.cjs');

const ACCOUNT = /^[a-z0-9][a-z0-9_-]{0,39}$/i;
const SHARE_URL = /^https:\/\/(?:github\.com\/[\w.-]+\/[\w.-]+(?:\/(?:pull|commit|issues)\/[0-9a-f]+)?|gist\.github\.com\/[\w.-]+(?:\/[0-9a-f]+)?)\/?$/i;

// Build the handlers. `gitDir(input)` resolves the workspace (or a session's
// worktree); `input.worktree` may instead name another worktree of the same
// repository, which is checked against `git worktree list`.
function gitHandlers({graph, inbox, gitDir, hub = null, prWatcher = () => null, openExternal = null}) {
  const sessions = () => (hub && typeof hub.listSessions === 'function' ? hub.listSessions() : []);
  const dir = async (input = {}) => {
    const base = gitDir(input);
    if (input && typeof input.worktree === 'string' && input.worktree) {
      const top = await graph.root(base);
      return (await graph.worktreeFor(top, input.worktree)).path;
    }
    return base;
  };
  const o = v => (v && typeof v === 'object' ? v : {});
  const on = fn => async input => fn(await dir(o(input)), o(input));
  const handlers = {
    graph: on((d, i) => graph.graph(d, {limit: i.limit, all: i.all !== false})),
    show: on((d, i) => graph.show(d, {hash: i.hash})),
    fileHistory: on((d, i) => graph.fileHistory(d, {path: i.path, start: i.start, end: i.end, limit: i.limit})),
    blame: on((d, i) => graph.blame(d, {path: i.path, rev: i.rev})),
    prForCommit: on((d, i) => graph.prForCommit(d, {hash: i.hash})),
    files: on(async d => {
      const top = await graph.root(d);
      const r = await git(top, ['ls-files', '-z'], {allowFail: true});
      const files = r.stdout.split('\0').filter(Boolean);
      return {root: top, files: files.slice(0, 20000), truncated: files.length > 20000};
    }),
    branches: on(d => graph.branches(d)),
    checkout: on((d, i) => graph.checkout(d, {branch: i.branch, remote: i.remote === true})),
    createBranch: on((d, i) => graph.createBranch(d, {name: i.name, at: i.at, checkout: i.checkout === true})),
    deleteBranch: on((d, i) => graph.deleteBranch(d, {name: i.name, force: i.force === true})),
    createTag: on((d, i) => graph.createTag(d, {name: i.name, at: i.at, message: i.message})),
    deleteTag: on((d, i) => graph.deleteTag(d, {name: i.name})),
    cherryPick: on((d, i) => graph.cherryPick(d, {hashes: Array.isArray(i.hashes) ? i.hashes.slice(0, 50) : [i.hash]})),
    revert: on((d, i) => graph.revert(d, {hash: i.hash})),
    reset: on((d, i) => graph.reset(d, {to: i.to, mode: i.mode})),
    stashes: on(d => graph.stashes(d)),
    stashPush: on((d, i) => graph.stashPush(d, {message: i.message, untracked: i.untracked === true, paths: i.paths})),
    stashApply: on((d, i) => graph.stashApply(d, {index: i.index, hash: i.hash, pop: i.pop === true})),
    stashDrop: on((d, i) => graph.stashDrop(d, {index: i.index, hash: i.hash})),
    stashShow: on((d, i) => graph.stashShow(d, {index: i.index, hash: i.hash})),
    lastAction: on(d => graph.lastAction(d)),
    undo: on((d, i) => graph.undo(d, {expect: i.expect})),
    rebasePlan: on((d, i) => graph.rebasePlan(d, {base: i.base})),
    rebaseApply: on((d, i) => graph.rebaseApply(d, {base: i.base, steps: Array.isArray(i.steps) ? i.steps.slice(0, 200).map(s => ({hash: s?.hash, action: s?.action, ...(typeof s?.message === 'string' ? {message: s.message} : {})})) : [], allowPushed: i.allowPushed === true})),
    worktrees: on(d => graph.worktrees(d, {sessions: sessions()})),
    worktreeAdd: on((d, i) => graph.worktreeAdd(d, {branch: i.branch, newBranch: i.newBranch, base: i.base})),
    worktreeRemove: async input => { const i = o(input); return graph.worktreeRemove(gitDir(i), {path: i.path, force: i.force === true}, {sessions: sessions()}); },
    worktreePrune: on(d => graph.worktreePrune(d)),
    // Start a Claude Code or Codex session that works inside a worktree.
    worktreeSession: async input => {
      const i = o(input);
      if (!hub) throw new Error('Sessions are not available.');
      if (!ACCOUNT.test(String(i.account || ''))) throw new Error('Choose an account.');
      const top = await graph.root(gitDir(i));
      const w = await graph.worktreeFor(top, i.path);
      if (w.prunable || w.bare) throw new Error('That worktree folder is missing.');
      const info = await hub.startSession({name: i.account, workspace: w.path});
      if (typeof i.prompt === 'string' && i.prompt.trim()) await hub.send({session: info.id, text: i.prompt.trim().slice(0, 20000)});
      return info;
    },
    patchCreate: on((d, i) => graph.patchCreate(d, {source: i.source, from: i.from, to: i.to, hash: i.hash, name: i.name})),
    patchList: () => graph.patchList(),
    patchRead: input => graph.patchRead({name: o(input).name}),
    patchApply: on((d, i) => graph.patchApply(d, {name: i.name, text: i.text, check: i.check === true})),
    patchDelete: input => graph.patchDelete({name: o(input).name}),
    patchShare: on((d, i) => graph.patchShare(d, {name: i.name, description: i.description, consent: i.consent})),
    explainCommit: on((d, i) => graph.explainCommit(d, {hash: i.hash})),
    explainBranch: on((d, i) => graph.explainBranch(d, {base: i.base})),
    draftPr: on((d, i) => graph.draftPr(d, {base: i.base})),
    draftStashMessage: on(d => graph.draftStashMessage(d)),
    inbox: async input => inbox.list(gitDir({}) || process.cwd(), {refresh: o(input).refresh === true}),
    inboxPin: input => inbox.pin(o(input)),
    inboxSnooze: input => inbox.snooze(o(input)),
    // Hand a PR in this workspace's repository to the PR agent (pr-watch.cjs).
    inboxWatch: async input => {
      const i = o(input), pr = parsePrUrl(i.url), watcher = prWatcher();
      if (!pr) throw new Error('Invalid pull request.');
      if (!watcher) throw new Error('The PR agent is not available.');
      const workspace = gitDir({});
      await sameRepo(workspace, pr.repo);
      return watcher.add({kind: 'pr', workspace, account: i.account, number: pr.number, allowPush: i.allowPush === true});
    },
    // Start a session on a PR: review it, or fix its CI or review comments.
    inboxAgent: async input => {
      const i = o(input), pr = parsePrUrl(i.url);
      if (!pr) throw new Error('Invalid pull request.');
      if (!hub) throw new Error('Sessions are not available.');
      if (!ACCOUNT.test(String(i.account || ''))) throw new Error('Choose an account.');
      const workspace = gitDir({});
      await sameRepo(workspace, pr.repo);
      const task = i.task === 'fix'
        ? `Pull request ${i.url} needs work. Use gh to read its failing checks (gh pr checks ${pr.number}, gh run view --log-failed) and its review comments (gh pr view ${pr.number} --comments). Check out its branch in a worktree or with gh pr checkout ${pr.number}, fix what is failing or requested, run the tests, and commit. Do not push until I say so.`
        : `Review pull request ${i.url}. Read it with gh pr view ${pr.number} and gh pr diff ${pr.number}. Report bugs, risky changes and missing tests, most important first, with file:line references. Do not post anything to GitHub; tell me here.`;
      const info = await hub.startSession({name: i.account, workspace});
      await hub.send({session: info.id, text: task});
      return info;
    },
    open: async input => {
      const url = String(o(input).url || '');
      if (!SHARE_URL.test(url) || typeof openExternal !== 'function') throw new Error('Only GitHub links open from here.');
      await openExternal(url);
      return {opened: true};
    },
  };
  return handlers;
}

async function sameRepo(workspace, repo) {
  const remote = (await git(workspace, ['remote', 'get-url', 'origin'], {allowFail: true})).stdout.trim();
  if (repoFromRemote(remote).toLowerCase() !== repo.toLowerCase()) throw new Error(`Open ${repo} as the workspace first; this one is ${repoFromRemote(remote) || 'not a GitHub repository'}.`);
}

function registerGitTools({register, gitDir, hub, home, prWatcher, openExternal}) {
  const graph = new GitGraph({
    oneShot: input => hub.oneShot(input),
    patchesDir: path.join(home, 'patches'), worktreesDir: path.join(home, 'worktrees'), helperDir: path.join(home, 'git-helpers'),
  });
  const inbox = new PrInbox({file: path.join(home, 'pr-inbox.json')});
  const handlers = gitHandlers({graph, inbox, gitDir, hub, prWatcher, openExternal});
  for (const [name, fn] of Object.entries(handlers)) register(`desktop:gitx:${name}`, fn);
  return {graph, inbox, handlers};
}

module.exports = {registerGitTools, gitHandlers, sameRepo};
