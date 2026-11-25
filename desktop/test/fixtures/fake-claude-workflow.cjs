'use strict';
// Fake Claude Code CLI (stream-json) for workflow tests. Replies depend on the prompt:
//   "count …"      → "count N", N counting turns in this process (session continuation)
//   "build it …"   → "first version", or "fixed version with tests" when the prompt carries judge notes
//   "JUDGE: …"     → PASS when the prompt contains "fixed version", else FAIL with notes
//   "fan item X"   → "did X" after a short delay; "fan item boom" fails
//   "pick …"       → "B" when the prompt says "prefer B", else "A"
//   "hang …"       → never answers; an interrupt ends the turn with an error
//   "show mode"    → the permission mode last set over the control channel
//   anything else  → "echo: <prompt>"
const args = process.argv.slice(2);
const out = obj => process.stdout.write(JSON.stringify(obj) + '\n');
if (args[0] === '--version') { console.log('2.1.0 (Claude Code)'); process.exit(0); }
if (!args.includes('--input-format')) process.exit(2);

let buf = '', turns = 0, mode = 'default', hanging = false;
const answer = (text, isError = false) => {
  if (!isError) out({type: 'assistant', message: {content: [{type: 'text', text}]}});
  out({type: 'result', subtype: isError ? 'error_during_execution' : 'success', is_error: isError, result: text, total_cost_usd: 0, duration_ms: 1});
};
process.stdin.on('data', d => {
  buf += d; let i;
  while ((i = buf.indexOf('\n')) >= 0) {
    const line = buf.slice(0, i); buf = buf.slice(i + 1);
    if (!line.trim()) continue;
    const m = JSON.parse(line);
    if (m.type === 'control_request') {
      const sub = m.request.subtype;
      if (sub === 'initialize') {
        out({type: 'control_response', response: {subtype: 'success', request_id: m.request_id, response: {current_permission_mode: mode, models: [{value: 'default', displayName: 'Default', description: 'fake'}], commands: []}}});
        out({type: 'system', subtype: 'init', session_id: `wf-${process.pid}`, model: 'fake-model', mcp_servers: []});
        continue;
      }
      if (sub === 'set_permission_mode') mode = m.request.mode;
      if (sub === 'interrupt' && hanging) { hanging = false; answer('interrupted', true); }
      out({type: 'control_response', response: {subtype: 'success', request_id: m.request_id, response: {}}});
      continue;
    }
    if (m.type !== 'user') continue;
    turns++;
    const text = String(m.message.content);
    if (/^count/.test(text) || /The task was:\s+count/.test(text)) answer(`count ${turns}`);
    else if (/^build it/.test(text) || /The task was:\s+build it/.test(text)) answer(/not done yet/.test(text) ? 'fixed version with tests' : 'first version');
    else if (/^JUDGE:/.test(text)) answer(/fixed version/.test(text) ? 'PASS\nlooks good' : 'FAIL\nmissing tests');
    else if (/^fan item /.test(text)) {
      const item = text.slice('fan item '.length).split('\n')[0];
      if (item === 'boom') answer('item failed', true);
      else setTimeout(() => answer(`did ${item}`), 30);
    }
    else if (/^pick/.test(text)) answer(/prefer B/.test(text) ? 'B\nB is simpler' : 'A\nA is simpler');
    else if (/^hang/.test(text)) hanging = true;
    else if (/^show mode/.test(text)) answer(`mode ${mode}`);
    else answer(`echo: ${text}`);
  }
});
process.stdin.on('end', () => process.exit(0));
