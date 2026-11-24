'use strict';
// Fake Claude Code CLI speaking the auth and stream-json protocols.
const fs = require('node:fs'), path = require('node:path');
const args = process.argv.slice(2);
const dir = process.env.CLAUDE_CONFIG_DIR || '';
const out = obj => process.stdout.write(JSON.stringify(obj) + '\n');
if (process.env.ANTHROPIC_API_KEY) { console.error('leaked api key'); process.exit(9); }
if (args[0] === 'auth' && args[1] === 'status') {
  const signedIn = fs.existsSync(path.join(dir, 'signed-in'));
  out({loggedIn: signedIn, email: signedIn ? `${path.basename(dir)}@example.test` : undefined, subscriptionType: signedIn ? 'max' : undefined});
  process.exit(signedIn ? 0 : 1);
}
if (args[0] === 'auth' && args[1] === 'login') {
  process.stdout.write('Opening browser to sign in…\nIf the browser didn\'t open, visit: https://claude.com/cai/oauth/authorize?state=x\nPaste code here if prompted > ');
  let buf = '';
  process.stdin.on('data', d => { buf += d; if (buf.includes('\n')) { if (buf.trim() === 'good-code') { fs.writeFileSync(path.join(dir, 'signed-in'), ''); process.exit(0); } console.log('Invalid code'); process.exit(1); } });
  return;
}
if (args.includes('--input-format')) {
  let buf = '', pendingTool = null;
  process.stdin.on('data', d => {
    buf += d; let i;
    while ((i = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, i); buf = buf.slice(i + 1); if (!line.trim()) continue;
      const m = JSON.parse(line);
      if (m.type === 'control_request' && m.request.subtype === 'initialize') { out({type: 'control_response', response: {subtype: 'success', request_id: m.request_id, response: {}}}); out({type: 'system', subtype: 'init', session_id: 'fake', model: 'fake-model', mcp_servers: args.includes('--mcp-config') ? [{name: 'overkill-accounts'}] : []}); }
      if (m.type === 'control_response' && pendingTool) {
        const allowed = m.response.response.behavior === 'allow';
        out({type: 'assistant', message: {content: [{type: 'tool_use', id: 'tu1', name: 'Write', input: {file_path: 'a.txt'}}]}});
        out({type: 'user', message: {content: [{type: 'tool_result', tool_use_id: 'tu1', content: allowed ? 'wrote a.txt' : 'denied', is_error: !allowed}]}});
        out({type: 'result', subtype: 'success', is_error: false, result: allowed ? 'edited' : 'not edited', total_cost_usd: 0.5, duration_ms: 10});
        pendingTool = null;
      }
      if (m.type === 'user') {
        const text = m.message.content;
        if (/edit/.test(text)) { pendingTool = true; out({type: 'control_request', request_id: 'perm-1', request: {subtype: 'can_use_tool', tool_name: 'Write', input: {file_path: 'a.txt'}}}); continue; }
        for (const part of ['Hel', 'lo']) out({type: 'stream_event', event: {type: 'content_block_delta', delta: {type: 'text_delta', text: part}}});
        out({type: 'assistant', message: {content: [{type: 'text', text: 'Hello'}]}});
        out({type: 'result', subtype: 'success', is_error: false, result: 'Hello', total_cost_usd: 0.01, duration_ms: 5});
      }
    }
  });
  process.stdin.on('end', () => process.exit(0));
  return;
}
process.exit(2);
