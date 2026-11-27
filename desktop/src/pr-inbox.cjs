'use strict';
// One inbox of open pull requests across every repository, through the
// GitHub CLI the person is signed in to: PRs waiting for their review, their
// own PRs with failing CI, changes requested, conflicts, ready to merge,
// waiting on reviewers, drafts, and PRs assigned to them. Pins and snoozes
// are kept on this computer. Nothing is written to GitHub from here.
const fsp = require('node:fs/promises');
const path = require('node:path');
const {runGh} = require('./git-graph.cjs');

const FIELDS = `... on PullRequest { number title url isDraft updatedAt createdAt
  repository { nameWithOwner } author { login } reviewDecision mergeable
  headRefName baseRefName additions deletions
  commits(last: 1) { nodes { commit { statusCheckRollup { state } } } } }`;
const QUERY = `query {
  review: search(type: ISSUE, first: 40, query: "is:open is:pr review-requested:@me archived:false") { nodes { ${FIELDS} } }
  mine: search(type: ISSUE, first: 40, query: "is:open is:pr author:@me archived:false") { nodes { ${FIELDS} } }
  assigned: search(type: ISSUE, first: 40, query: "is:open is:pr assignee:@me archived:false") { nodes { ${FIELDS} } }
  viewer { login }
}`;
const GROUPS = [
  ['needs_review', 'Needs your review'],
  ['ci_failing', 'CI failing'],
  ['changes_requested', 'Changes requested'],
  ['conflicts', 'Has conflicts'],
  ['ready_to_merge', 'Ready to merge'],
  ['waiting', 'Waiting on reviewers'],
  ['drafts', 'Drafts'],
  ['assigned', 'Assigned to you'],
];

function item(node, reason) {
  const rollup = node?.commits?.nodes?.[0]?.commit?.statusCheckRollup?.state || '';
  return {
    number: node.number, title: String(node.title || ''), url: String(node.url || ''), repo: node.repository?.nameWithOwner || '',
    author: node.author?.login || '', draft: !!node.isDraft, updated: node.updatedAt || '', created: node.createdAt || '',
    review: node.reviewDecision || '', mergeable: node.mergeable || '', checks: rollup, head: node.headRefName || '', base: node.baseRefName || '',
    additions: node.additions || 0, deletions: node.deletions || 0, reason,
  };
}

// Sorts GraphQL search results into the inbox groups. Each PR lands in the
// first group that fits, so it appears once.
function bucket(data) {
  const seen = new Set(), groups = Object.fromEntries(GROUPS.map(([key]) => [key, []]));
  const add = (key, it) => { if (!it.url || seen.has(it.url)) return; seen.add(it.url); groups[key].push(it); };
  for (const n of data?.review?.nodes || []) if (n?.url) add('needs_review', item(n, 'review'));
  for (const n of data?.mine?.nodes || []) {
    if (!n?.url) continue;
    const it = item(n, 'mine');
    if (it.draft) add('drafts', it);
    else if (it.checks === 'FAILURE' || it.checks === 'ERROR') add('ci_failing', it);
    else if (it.review === 'CHANGES_REQUESTED') add('changes_requested', it);
    else if (it.mergeable === 'CONFLICTING') add('conflicts', it);
    else if (it.review === 'APPROVED' && (it.checks === 'SUCCESS' || !it.checks)) add('ready_to_merge', it);
    else add('waiting', it);
  }
  for (const n of data?.assigned?.nodes || []) if (n?.url) add('assigned', item(n, 'assigned'));
  for (const list of Object.values(groups)) list.sort((a, b) => String(b.updated).localeCompare(String(a.updated)));
  return GROUPS.map(([key, title]) => ({key, title, items: groups[key]}));
}

class PrInbox {
  constructor({file, gh = runGh, now = () => Date.now(), cacheMs = 60000} = {}) {
    this.file = file; this.gh = gh; this.now = now; this.cacheMs = cacheMs; this.cache = null; this.marks = null;
  }
  async loadMarks() {
    if (this.marks) return this.marks;
    try { const j = JSON.parse(await fsp.readFile(this.file, 'utf8')); this.marks = {pinned: Array.isArray(j.pinned) ? j.pinned : [], snoozed: j.snoozed && typeof j.snoozed === 'object' ? j.snoozed : {}}; }
    catch { this.marks = {pinned: [], snoozed: {}}; }
    return this.marks;
  }
  async saveMarks() {
    await fsp.mkdir(path.dirname(this.file), {recursive: true});
    const tmp = `${this.file}.${process.pid}.tmp`;
    await fsp.writeFile(tmp, JSON.stringify(this.marks, null, 2), {mode: 0o600});
    await fsp.rename(tmp, this.file);
  }
  async fetch(cwd) {
    const r = await this.gh(cwd, ['api', 'graphql', '-f', `query=${QUERY}`], {timeout: 60000});
    if (r.missing) throw new Error('The PR inbox needs the GitHub CLI (gh). Install it and run gh auth login.');
    if (!r.ok) {
      if (/auth login|not logged|authentication/i.test(r.stderr)) throw new Error('Sign in to GitHub with gh auth login first.');
      throw new Error(String(r.stderr).trim().split('\n').slice(-2).join(' ').slice(0, 400) || 'GitHub did not answer.');
    }
    let j;
    try { j = JSON.parse(r.stdout); } catch { throw new Error('GitHub sent an answer the inbox could not read.'); }
    if (j.errors?.length && !j.data) throw new Error(String(j.errors[0].message || 'GitHub query failed.').slice(0, 300));
    return j.data || {};
  }
  async list(cwd, input = {}) {
    if (!this.cache || input.refresh === true || this.now() - this.cache.at > this.cacheMs) {
      const data = await this.fetch(cwd);
      this.cache = {at: this.now(), groups: bucket(data), login: data.viewer?.login || ''};
    }
    const marks = await this.loadMarks();
    const now = this.now();
    let changed = false;
    for (const [url, until] of Object.entries(marks.snoozed)) if (!(until > now)) { delete marks.snoozed[url]; changed = true; }
    if (changed) await this.saveMarks();
    const pinned = new Set(marks.pinned);
    const groups = this.cache.groups.map(g => ({...g, items: g.items.filter(i => !marks.snoozed[i.url]).map(i => ({...i, pinned: pinned.has(i.url)})).sort((a, b) => b.pinned - a.pinned)}));
    const snoozed = this.cache.groups.flatMap(g => g.items).filter(i => marks.snoozed[i.url]).map(i => ({...i, until: marks.snoozed[i.url]}));
    return {login: this.cache.login, fetched: this.cache.at, groups, snoozed, total: groups.reduce((n, g) => n + g.items.length, 0)};
  }
  validUrl(url) {
    if (typeof url !== 'string' || !/^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/pull\/\d+$/.test(url)) throw new Error('Invalid pull request.');
    return url;
  }
  async pin(input = {}) {
    const url = this.validUrl(input.url), marks = await this.loadMarks();
    marks.pinned = marks.pinned.filter(u => u !== url);
    if (input.pinned !== false) marks.pinned.unshift(url);
    marks.pinned = marks.pinned.slice(0, 200);
    await this.saveMarks();
    return {pinned: input.pinned !== false};
  }
  async snooze(input = {}) {
    const url = this.validUrl(input.url), marks = await this.loadMarks();
    const hours = Number(input.hours);
    if (input.hours === 0 || input.hours === null) delete marks.snoozed[url];
    else {
      if (!Number.isFinite(hours) || hours <= 0 || hours > 24 * 90) throw new Error('Snooze for up to 90 days.');
      marks.snoozed[url] = this.now() + hours * 3600000;
    }
    await this.saveMarks();
    return {snoozed: !!marks.snoozed[url], until: marks.snoozed[url] || 0};
  }
}

// "https://github.com/o/r/pull/12" → {repo: 'o/r', number: 12}
function parsePrUrl(url) {
  const m = /^https:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/pull\/(\d+)$/.exec(String(url || ''));
  return m ? {repo: m[1], number: Number(m[2])} : null;
}
// "git@github.com:o/r.git" or "https://github.com/o/r" → "o/r"
function repoFromRemote(remote) {
  const m = /github\.com[:/]([\w.-]+\/[\w.-]+?)(?:\.git)?\/?$/.exec(String(remote || '').trim());
  return m ? m[1] : '';
}

module.exports = {PrInbox, bucket, parsePrUrl, repoFromRemote, QUERY, GROUPS};
