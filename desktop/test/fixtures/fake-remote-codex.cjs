'use strict';
// Fake `codex exec --json ...` and `codex exec ... resume --json <id> <prompt>`
// printing the JSONL events documented for non-interactive mode.
const args = process.argv.slice(2);
const out = obj => process.stdout.write(JSON.stringify(obj) + '\n');
if (args[0] !== 'exec') { process.stderr.write('unexpected codex args\n'); process.exit(2); }
const withValue = new Set(['-s', '-m', '-c', '--sandbox', '--model']);
const positional = [];
for (let i = 1; i < args.length; i++) { if (withValue.has(args[i])) { i++; continue; } if (args[i].startsWith('-')) continue; positional.push(args[i]); }
const resuming = positional[0] === 'resume';
const thread = resuming ? positional[1] : '0199a213-81c0-7800-8aa1-bbab2a035a53';
const prompt = positional[positional.length - 1] || '';
const steps = [
  () => out({type: 'thread.started', thread_id: thread}),
  () => out({type: 'turn.started'}),
  () => out({type: 'item.started', item: {id: 'item_1', type: 'command_execution', command: 'bash -lc ls', status: 'in_progress'}}),
  () => out({type: 'item.completed', item: {id: 'item_1', type: 'command_execution', command: 'bash -lc ls', aggregated_output: 'src\n', exit_code: 0, status: 'completed'}}),
  () => out({type: 'item.completed', item: {id: 'item_2', type: 'todo_list', items: [{text: 'List files', completed: true}, {text: 'Report', completed: false}]}}),
  () => out({type: 'item.completed', item: {id: 'item_3', type: 'agent_message', text: resuming ? `resumed ${thread}` : 'codex finished'}}),
  () => {
    if (/failturn/.test(prompt)) out({type: 'turn.failed', error: {message: 'stream disconnected'}});
    else out({type: 'turn.completed', usage: {input_tokens: 1000, cached_input_tokens: 400, output_tokens: 50, reasoning_output_tokens: 10}});
    process.exit(/failturn/.test(prompt) ? 1 : 0);
  },
];
steps.forEach((step, i) => setTimeout(step, 80 * (i + 1)));
