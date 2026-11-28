const {test} = require('node:test');
const assert = require('node:assert/strict');
const tools = require('../src/chat-tools.js');

test('mode readback follows the agent\'s own mode replies', () => {
  assert.equal(tools.modeFromReply('⚡ **YOLO mode** — only dangerous operations need approval.'), 'yolo');
  assert.equal(tools.modeFromReply('🔨 **Build mode** — full autonomy'), 'build');
  assert.equal(tools.modeFromReply('no mode here'), '');
  assert.equal(tools.modeFromHistory([{role: 'assistant', content: '🔒 **Safe mode** — x'}, {role: 'user', content: '**Auto mode**'}, {Role: 'assistant', Content: '📋 **Plan mode** — y'}]), 'plan');
  assert.equal(tools.modeLabel('supervised'), 'Default');
});

test('slash hints, goal commands and palette filtering', () => {
  assert.deepEqual(tools.slashMatches('/co').map(item => item.command), ['/compact']);
  assert.deepEqual(tools.slashMatches('/').length, tools.SLASH.length);
  assert.deepEqual(tools.slashMatches('hello /safe'), []);
  assert.match(tools.goalMessage('/goal set Ship the parser').message, /create_goal.*Objective: Ship the parser/);
  assert.match(tools.goalMessage('/goal complete').message, /update_goal.*complete/);
  assert.deepEqual(tools.goalMessage('/goal pause'), {control: 'pause'});
  assert.deepEqual(tools.goalMessage('/goal clear'), {control: 'clear'});
  assert.match(tools.goalMessage('/goal wat').error, /goal resume/);
  assert.deepEqual(tools.slashMatches('/do').map(item => item.command), ['/doom']);
  assert.match(tools.goalMessage('/goal set').error, /objective/);
  assert.equal(tools.goalMessage('/goals are great'), null);
  assert.equal(tools.goalMessage('please /goal set x'), null);
  const actions = [{label: 'Compact now', hint: '/compact'}, {label: 'Fork this chat'}];
  assert.deepEqual(tools.filterActions(actions, 'comp').map(item => item.label), ['Compact now']);
  assert.equal(tools.filterActions(actions, '').length, 2);
});

test('context, compaction, usage and advisory text', () => {
  assert.equal(tools.estimateTokens([{content: 'abcd'.repeat(10)}], 'abcd'), 11);
  assert.deepEqual(tools.compactTokens('📦 **Compacted** — 40 → 8 messages, 9000 → 1200 tokens. Saved 87%.'), {before: 9000, after: 1200});
  assert.deepEqual(tools.contextText(64000, 128000), {percent: 50, label: '≈50% of 128k context'});
  assert.equal(tools.contextText(1200, 0).percent, null);
  assert.equal(tools.usageText({input_tokens: 15000, output_tokens: 900, total_usd: 0.25}), '15k in · 900 out · $0.25');
  assert.equal(tools.usageText({}), '');
  assert.deepEqual(tools.advisoryText('red_team_recommended', {reason: 'touches auth'}), {key: 'red_team_recommended', text: 'Red-team review recommended: touches auth'});
  assert.deepEqual(tools.advisoryText('status', {phase: 'self_evaluation_revising'}), {key: 'self_evaluation', text: 'Self-evaluation: revising'});
  assert.equal(tools.advisoryText('status', {phase: 'thinking'}), null);
  assert.equal(tools.advisoryText('text', {content: 'x'}), null);
});

test('session tool slash commands: /btw, /snapshot, /rollback and the desktop-only /stash', () => {
  const commands = tools.SLASH.map(item => item.command);
  for (const command of ['/btw', '/btw promote', '/btw drop', '/snapshot', '/snapshots', '/rollback', '/stash', '/stash list', '/stash pop']) assert.ok(commands.includes(command), command);
  assert.deepEqual(tools.slashMatches('/btw').map(item => item.command), ['/btw', '/btw promote', '/btw drop']);
  assert.deepEqual(tools.stashCommand('/stash fix the parser\nthen tests'), {action: 'save', text: 'fix the parser\nthen tests'});
  assert.deepEqual(tools.stashCommand('/stash list'), {action: 'list'});
  assert.deepEqual(tools.stashCommand('/stash pop'), {action: 'pop', index: 0});
  assert.deepEqual(tools.stashCommand('/stash pop 3'), {action: 'pop', index: 3});
  assert.match(tools.stashCommand('/stash pop x').error, /stash list/);
  assert.match(tools.stashCommand('/stash').error, /Ctrl\+S/);
  assert.deepEqual(tools.stashCommand('/stash listing ideas'), {action: 'save', text: 'listing ideas'});
  assert.equal(tools.stashCommand('/stashed'), null);
  assert.equal(tools.stashCommand('please /stash x'), null);
  assert.equal(tools.isBtwReply(`${tools.BTW_PREFIX} — “q”\n\nanswer`), true);
  assert.equal(tools.isBtwReply('plain answer'), false);
});
