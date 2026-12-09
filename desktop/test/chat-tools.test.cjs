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
  // Context engines: harness notes, reflexion and prompt compression chips.
  assert.deepEqual(tools.advisoryText('status', {phase: 'harness_digest', content: '2 harness notes added to context: red-team recommended'}), {key: 'harness_digest', text: 'Harness notes: 2 harness notes added to context: red-team recommended'});
  assert.deepEqual(tools.advisoryText('status', {phase: 'reflexion', content: 'after bash failed (env)'}), {key: 'reflexion', text: 'Reflection: after bash failed (env)'});
  assert.equal(tools.advisoryText('status', {phase: 'prompt_compressed'}).key, 'prompt_compressed');
  assert.deepEqual(['/orders', '/introspect', '/harness'].filter(c => !tools.SLASH.some(item => item.command === c)), []);
  assert.deepEqual(tools.advisoryText('status', {phase: 'loop_detected', content: 'Loop detector: you called shell with the same arguments 3 times this turn (ls).'}), {key: 'loop_detected', text: 'Loop detector: you called shell with the same arguments 3 times this turn (ls).'});
  assert.equal(tools.advisoryText('status', {phase: 'loop_detected'}).key, 'loop_detected');
  assert.equal(tools.advisoryText('text', {content: 'x'}), null);
  assert.deepEqual(tools.advisoryText('advisory', {kind: 'tool_call_blocked', content: 'Blocked bash: rm -rf /'}), {key: 'advisory:tool_call_blocked', text: 'Blocked bash: rm -rf /'});
  assert.deepEqual(tools.advisoryText('advisory', {kind: 'Bad Kind!', content: 'x'}), {key: 'advisory', text: 'Advisory: x'});
  assert.deepEqual(tools.advisoryText('speculation_ready', {kind: 'speculation_ready', content: 'Run the tests'}), {key: 'speculation_ready', text: 'Suggested next step: Run the tests'});
});

test('/audit parses start, plain-text run with flags and JSON claims', () => {
  const tools = require('../src/chat-tools.js');
  assert.deepEqual(tools.auditMessage('/audit start'), {action: 'snapshot'});
  assert.deepEqual(tools.auditMessage('/audit run Added retries to the client --files a.go,b.go --tests'),
    {action: 'run', claims: [{description: 'Added retries to the client', files: ['a.go', 'b.go'], tests_pass: true, build_pass: false}]});
  assert.deepEqual(tools.auditMessage('/audit run [{"description":"x","files":["c.go"],"build_pass":true}]'),
    {action: 'run', claims: [{description: 'x', files: ['c.go'], tests_pass: false, build_pass: true}]});
  assert.match(tools.auditMessage('/audit').error, /audit start/);
  assert.match(tools.auditMessage('/audit run').error, /Describe/);
  assert.match(tools.auditMessage('/audit run [oops').error, /JSON/);
  assert.equal(tools.auditMessage('/goal set x'), null);
  assert.ok(tools.SLASH.some(item => item.command === '/audit start') && tools.SLASH.some(item => item.command === '/audit run'));
  assert.equal(tools.auditSummary({captured: true, files: 12}), 'Audit baseline captured: 12 files. Run /audit run when the work is done.');
  assert.equal(tools.auditSummary({passed: false, findings: [{severity: 'fail', claim: 'Added retries', actual: 'a.go unchanged'}, {severity: 'warn'}]}),
    'Completion audit failed (1 failed, 1 warnings) — Added retries: a.go unchanged');
  assert.equal(tools.auditSummary({passed: true, findings: [], diff_stat: ' 2 files changed, 10 insertions(+)'}), 'Completion audit passed (2 files changed, 10 insertions(+))');
});

test('planning and chat commands: /deepplan, /variant, /diff and model titles', () => {
  for (const command of ['/deepplan', '/variant', '/diff']) assert.ok(tools.SLASH.some(item => item.command === command), `${command} missing from the command list`);
  assert.deepEqual(tools.slashMatches('/dee').map(item => item.command), ['/deepplan']);
  assert.deepEqual(tools.slashMatches('/va').map(item => item.command), ['/variant']);
  assert.deepEqual(tools.slashMatches('/di').map(item => item.command), ['/diff']);
  assert.deepEqual(tools.deepPlanCommand('/deepplan'), {root: ''});
  assert.deepEqual(tools.deepPlanCommand('/plan deep  internal/api '), {root: 'internal/api'});
  assert.deepEqual(tools.deepPlanCommand('/DeepPlan My Folder'), {root: 'My Folder'});
  assert.equal(tools.deepPlanCommand('/plan'), null);
  assert.equal(tools.deepPlanCommand('/deepplanner'), null);
  const answer = [
    '**Model comparison** — 2 models · total $0.0020 · answers are not added to the conversation.', '',
    '| # | Model | Cost | Tokens | Time |', '|---|---|---|---|---|', '| 1 | `a` | $0.0020 | 1,500 tokens | 1.0 s |', '',
    '#### Variant 1: a', '', '_$0.0020 · 1,500 tokens · 1.0 s_', '', 'First **answer**', '#### not a variant heading', '',
    '#### Variant 2: b', '', '_error · — · 0.2 s_', '', '> Error: boom', '',
  ].join('\n');
  const parsed = tools.variantSections(answer);
  assert.match(parsed.summary, /^\*\*Model comparison\*\*/);
  assert.deepEqual(parsed.variants.map(item => [item.model, item.stats, item.error]), [['a', '$0.0020 · 1,500 tokens · 1.0 s', false], ['b', 'error · — · 0.2 s', true]]);
  assert.match(parsed.variants[0].body, /^First \*\*answer\*\*\n#### not a variant heading$/);
  assert.equal(tools.variantSections('#### Variant 1: a\nx'), null);
  assert.equal(tools.titlePending({title: 'please fix…'}), true);
  assert.equal(tools.titlePending({title: 'Fix login', title_source: 'model'}), false);
  assert.equal(tools.titlePending(null), false);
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
