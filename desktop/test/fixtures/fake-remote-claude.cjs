'use strict';
// Fake `claude -p <prompt> --output-format stream-json --verbose ...` that
// writes its events over a few hundred milliseconds, like a real headless run.
const args = process.argv.slice(2);
const at = flag => (args.includes(flag) ? args[args.indexOf(flag) + 1] : '');
const prompt = at('-p'), resume = at('--resume');
const sid = resume || `sess-${process.pid}`;
const out = obj => process.stdout.write(JSON.stringify(obj) + '\n');
const later = (steps, gap) => steps.forEach((step, i) => setTimeout(step, gap * (i + 1)));
const result = (text, cost, isError = false) => out({type: 'result', subtype: isError ? 'error_during_execution' : 'success', is_error: isError, result: text, total_cost_usd: cost, duration_ms: 40, usage: {input_tokens: 100, output_tokens: 20, cache_read_input_tokens: 5, cache_creation_input_tokens: 1}, session_id: sid});

if (/nologin/.test(prompt)) { result('Invalid API key · Please run /login', 0, true); process.exit(1); }
if (/crash/.test(prompt)) { process.stderr.write('fatal: the model exploded\n'); setTimeout(() => process.exit(3), 50); return; }
out({type: 'system', subtype: 'init', session_id: sid, model: 'fake-remote-model', mcp_servers: []});
if (/hang/.test(prompt)) {
  out({type: 'assistant', message: {content: [{type: 'text', text: 'Starting a long job'}]}});
  setInterval(() => out({type: 'assistant', message: {content: [{type: 'text', text: 'still going'}]}}), 150);
  setTimeout(() => process.exit(4), 10 * 60 * 1000);
  return;
}
if (resume) {
  later([
    () => out({type: 'assistant', message: {content: [{type: 'text', text: `Continued ${sid}`}]}}),
    () => { result(`Continued ${sid}`, 0.05); process.exit(0); },
  ], 120);
  return;
}
// "slow" prompts hold after the first message until the test creates ~/release,
// so the test can see output arrive across several polls however slow the machine is.
const gate = /slow/.test(prompt) ? () => new Promise(resolve => {
  const file = require('node:path').join(process.env.HOME || '.', 'release');
  const giveUp = Date.now() + 10 * 60 * 1000;
  const check = () => (require('node:fs').existsSync(file) ? resolve() : Date.now() > giveUp ? process.exit(4) : setTimeout(check, 50));
  check();
}) : () => Promise.resolve();
out({type: 'assistant', message: {content: [{type: 'text', text: 'Looking at the code'}]}});
gate().then(() => later([
  () => out({type: 'assistant', message: {content: [{type: 'tool_use', id: 'tu1', name: 'Bash', input: {command: 'npm test'}}]}}),
  () => out({type: 'user', message: {content: [{type: 'tool_result', tool_use_id: 'tu1', content: '12 passing'}]}}),
  () => out({type: 'assistant', message: {content: [{type: 'tool_use', id: 'todo', name: 'TodoWrite', input: {todos: [{content: 'Fix it', status: 'completed'}]}}]}}),
  () => out({type: 'assistant', message: {content: [{type: 'text', text: 'All tests pass.'}]}}),
  () => { result('All tests pass.', 0.12); process.exit(0); },
], 100));
