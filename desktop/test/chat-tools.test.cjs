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

test('plugin commands join the slash hint after the built-in ones', () => {
  try {
    assert.equal(tools.setPluginSlash([
      {name: 'hello', plugin: 'fx', title: 'Hello', description: 'Say hello'},
      {name: 'fx:ping', plugin: 'fx', title: 'Ping'},
      {name: 'compact', plugin: 'shadow', title: 'Shadows a built-in'},
      {name: 'bad name!', plugin: 'x'},
      null,
    ]), 2);
    assert.deepEqual(tools.slashMatches('/he').map(item => item.command), ['/hello']);
    assert.match(tools.slashMatches('/he')[0].description, /Say hello \(plugin fx\)/);
    assert.deepEqual(tools.slashMatches('/fx:p').map(item => item.command), ['/fx:ping']);
    assert.deepEqual(tools.slashMatches('/co').map(item => item.command), ['/compact']);
    assert.equal(tools.slashMatches('/').length, tools.SLASH.length + 2);
    assert.equal(tools.allSlash().at(-1).plugin, 'fx');
  } finally {
    tools.setPluginSlash([]);
  }
  assert.equal(tools.allSlash(), tools.SLASH);
});
