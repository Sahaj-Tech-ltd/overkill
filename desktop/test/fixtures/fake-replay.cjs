'use strict';
// Replays a recorded-style transcript as Claude Code (stream-json) or as the
// Codex app-server (JSON-RPC, when run with `app-server`). The transcript is
// replay.jsonl in the account folder (CLAUDE_CONFIG_DIR / CODEX_HOME), or
// $OVERKILL_REPLAY. Each line is a step:
//   {"on": "initialize", "send": {...}}          Claude: written when the trigger arrives
//   {"on": "user:hello", "send": {...}}          Claude: a user message starting with "hello"
//   {"on": "thread/start", "result": {...}}      Codex: the reply to that request
//   {"on": "turn/start:hello", "notify": "item/completed", "params": {...}}
//   {"raw": "{not json"} / {"oversize": 5000}    a malformed or over-long line
//   {"hang": true}                               stop here (the turn never ends)
// Strings "$session", "$thread", "$id", "$mode" (Claude --permission-mode) and "$now+N" (epoch seconds) are filled in.
// Every start and request is appended to replay-log.jsonl next to the transcript.
const fs = require('node:fs'), path = require('node:path');
const args = process.argv.slice(2);
const codex = args[0] === 'app-server';
const home = (codex ? process.env.CODEX_HOME : process.env.CLAUDE_CONFIG_DIR) || process.cwd();
const log = entry => fs.appendFileSync(path.join(home, 'replay-log.jsonl'), JSON.stringify({pid: process.pid, ...entry}) + '\n');
if (args[0] === '--version') { const f = path.join(home, 'fake-version'); console.log(fs.existsSync(f) ? fs.readFileSync(f, 'utf8').trim() : codex ? 'codex-cli 0.171.0' : '2.1.319 (Claude Code)'); process.exit(0); }
const file = process.env.OVERKILL_REPLAY || path.join(home, 'replay.jsonl');
const steps = fs.readFileSync(file, 'utf8').split('\n').filter(l => l.trim()).map(l => JSON.parse(l));
log({start: args});
const resume = args.includes('--resume') ? args[args.indexOf('--resume') + 1] : '';
const mode = args.includes('--permission-mode') ? args[args.indexOf('--permission-mode') + 1] : 'default';
let thread = '';
const fill = (value, vars) => {
  if (typeof value === 'string') {
    const now = /^\$now\+(\d+)$/.exec(value);
    if (now) return Math.floor(Date.now() / 1000) + Number(now[1]);
    return value.replace(/\$session/g, vars.session).replace(/\$thread/g, vars.thread).replace(/\$id/g, String(vars.id ?? '')).replace(/\$mode/g, mode);
  }
  if (Array.isArray(value)) return value.map(v => fill(v, vars));
  if (value && typeof value === 'object') return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, fill(v, vars)]));
  return value;
};
const write = text => process.stdout.write(text + '\n');
// Plays every step for a trigger, in order; returns false when a step says hang.
function play(trigger, vars, matches) {
  for (const step of steps) {
    if (!matches(step.on)) continue;
    if (step.hang) return false;
    if (step.raw !== undefined) write(step.raw);
    else if (step.oversize) write(JSON.stringify({type: 'assistant', message: {content: [{type: 'text', text: 'x'.repeat(step.oversize)}]}}));
    else if (step.send) write(JSON.stringify(fill(step.send, vars)));
    else if (step.notify) write(JSON.stringify({jsonrpc: '2.0', method: step.notify, params: fill(step.params || {}, vars)}));
    else if (step.result !== undefined && vars.id !== undefined) write(JSON.stringify({jsonrpc: '2.0', id: vars.id, result: fill(step.result, vars)}));
  }
  return true;
}
let buffer = '';
process.stdin.setEncoding('utf8');
process.stdin.on('data', chunk => {
  buffer += chunk; let i;
  while ((i = buffer.indexOf('\n')) >= 0) {
    const line = buffer.slice(0, i); buffer = buffer.slice(i + 1);
    if (!line.trim()) continue;
    const m = JSON.parse(line);
    if (codex) {
      if (m.method === undefined) continue; // answers to our server requests
      log({method: m.method, params: m.params});
      if (m.method === 'thread/resume' || m.method === 'thread/fork') thread = m.params.threadId;
      const vars = {session: '', thread: thread || 'thr-replay-1', id: m.id};
      const text = m.method === 'turn/start' ? (m.params.input || []).map(p => p.text || '').join('\n') : '';
      const exact = steps.some(s => s.on === m.method && s.result !== undefined);
      if (m.id !== undefined && !exact) write(JSON.stringify({jsonrpc: '2.0', id: m.id, error: {code: -32601, message: `replay has no ${m.method}`}}));
      play(m.method, vars, on => on === m.method);
      if (m.method === 'thread/start') thread = 'thr-replay-1';
      if (text) {
        const prefixes = steps.map(s => s.on).filter(on => typeof on === 'string' && on.startsWith('turn/start:')).map(on => on.slice(11));
        const hit = prefixes.find(p => text.startsWith(p)) ?? prefixes.find(p => text.includes(p));
        play('turn', {...vars, id: undefined}, on => hit !== undefined && on === `turn/start:${hit}`);
      }
      continue;
    }
    log({type: m.type, subtype: m.request?.subtype, text: typeof m.message?.content === 'string' ? m.message.content : undefined});
    const vars = {session: resume || 'replay-session-1', thread: '', id: m.request_id};
    if (m.type === 'control_request' && m.request?.subtype === 'initialize') { play('initialize', vars, on => on === 'initialize'); continue; }
    if (m.type === 'control_request') { write(JSON.stringify({type: 'control_response', response: {subtype: 'success', request_id: m.request_id, response: {}}})); continue; }
    if (m.type === 'user') {
      const text = typeof m.message.content === 'string' ? m.message.content : '';
      const prefixes = steps.map(s => s.on).filter(on => typeof on === 'string' && on.startsWith('user:')).map(on => on.slice(5));
      const hit = prefixes.find(p => text.startsWith(p)) ?? prefixes.find(p => text.includes(p));
      if (hit === undefined) { write(JSON.stringify({type: 'result', subtype: 'success', is_error: false, result: `no step for: ${text.slice(0, 40)}`, total_cost_usd: 0, duration_ms: 1})); continue; }
      play('user', vars, on => on === `user:${hit}`);
    }
  }
});
process.stdin.on('end', () => process.exit(0));
