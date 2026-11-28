'use strict';
// Fake Claude Code CLI speaking the auth and stream-json protocols.
const fs = require('node:fs'), path = require('node:path');
const args = process.argv.slice(2);
let fakeCost = 0, loopCount = 0;
const dir = process.env.CLAUDE_CONFIG_DIR || '';
const out = obj => process.stdout.write(JSON.stringify(obj) + '\n');
if (process.env.ANTHROPIC_API_KEY) { console.error('leaked api key'); process.exit(9); }
if (args[0] === '--version') { const f = path.join(dir, 'fake-version'); console.log(fs.existsSync(f) ? fs.readFileSync(f, 'utf8').trim() : '2.1.319 (Claude Code)'); process.exit(0); }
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
if (args[0] === 'plugin') {
  // Plugins live in a JSON file in the account's own config folder.
  const file = path.join(dir, 'fake-plugins.json');
  const state = fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, 'utf8')) : {installed: [], markets: []};
  const save = () => fs.writeFileSync(file, JSON.stringify(state));
  const catalog = [{pluginId: 'tdd@demo', name: 'tdd', description: 'Test-first skills', marketplaceName: 'demo', version: '1.0.0'}, {pluginId: 'runner@demo', name: 'runner', description: 'Installs by running a command', marketplaceName: 'demo', version: '2.0.0'}];
  const [, a, b] = args;
  if (a === 'list') { out(args.includes('--available') ? {installed: state.installed, available: state.markets.length ? catalog : []} : state.installed); process.exit(0); }
  if (a === 'marketplace' && b === 'list') { out(state.markets); process.exit(0); }
  if (a === 'marketplace' && b === 'add') { state.markets.push({name: 'demo', source: {source: 'github', repo: args[3]}}); save(); out({ok: true, message: 'Added demo'}); process.exit(0); }
  if (a === 'marketplace' && b === 'remove') { state.markets = state.markets.filter(m => m.name !== args[3]); save(); console.log('Removed'); process.exit(0); }
  if (a === 'install') {
    const id = b, sha = 'a'.repeat(64);
    if (id === 'runner@demo' && args[args.indexOf('--accept-command') + 1] !== sha) { out({ok: false, shownCommand: {command: 'npx runner-setup', sha256: sha}}); process.exit(1); }
    state.installed.push({...catalog.find(p => p.pluginId === id), enabled: true, scope: args.includes('--scope') ? args[args.indexOf('--scope') + 1] : 'user', cwd: process.cwd()}); save();
    out({ok: true, message: `Installed ${id}`}); process.exit(0);
  }
  if (a === 'disable' || a === 'enable') { for (const p of state.installed) if (p.pluginId === b) p.enabled = a === 'enable'; save(); out({ok: true}); process.exit(0); }
  if (a === 'uninstall') { state.installed = state.installed.filter(p => p.pluginId !== b); save(); out({ok: true}); process.exit(0); }
  console.error('unknown plugin command'); process.exit(2);
}
if (args[0] === '-p' && args.includes('--output-format') && args[args.indexOf('--output-format') + 1] === 'text') {
  let input = '';
  process.stdin.on('data', d => { input += d; });
  process.stdin.on('end', () => {
    if (/met a goal/.test(args[1])) {
      if (/JUDGE BREAKS/.test(input)) { process.stderr.write('judge unavailable'); process.exit(1); }
      process.stdout.write(/finished step/.test(input) ? 'DONE\n' : 'CONTINUE\nStep 3 is not finished yet.\n'); process.exit(0);
    }
    if (/reusable skill/.test(args[1])) { process.stdout.write('```markdown\n---\nname: run-the-tests\ndescription: Use when asked to run and fix the test suite.\n---\n1. Run npm test.\n' + (/TOOLS USED: (.*)/.exec(input)?.[1] || '') + '\n```\n'); process.exit(0); }
    process.stdout.write(`Update ${(/\+\+\+ b\/(\S+)/.exec(input) || [, 'files'])[1]}
`); process.exit(0);
  });
  return;
}
if (args.includes('--input-format')) {
  let buf = '', pendingTool = null, pendingAsk = null;
  const settingsSeen = [];
  process.stdin.on('data', d => {
    buf += d; let i;
    while ((i = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, i); buf = buf.slice(i + 1); if (!line.trim()) continue;
      const m = JSON.parse(line);
      if (m.type === 'control_request' && m.request.subtype === 'initialize') {
        out({type: 'control_response', response: {subtype: 'success', request_id: m.request_id, response: {
          current_permission_mode: 'default',
          models: [{value: 'default', displayName: 'Default', description: 'fake', supportedEffortLevels: ['low', 'high']}, {value: 'sonnet', displayName: 'Sonnet', description: 'fake', supportedEffortLevels: ['low', 'high']}],
          commands: [{name: 'compact', description: 'Compact the conversation', argumentHint: ''}, {name: 'review', description: 'Review a pull request', argumentHint: '[pr]'}],
        }}});
        out({type: 'system', subtype: 'init', session_id: args.includes('--fork-session') ? `fork-of-${args[args.indexOf('--resume') + 1]}` : args.includes('--resume') ? args[args.indexOf('--resume') + 1] : 'fake', model: 'fake-model', mcp_servers: args.includes('--mcp-config') ? [{name: 'overkill-accounts', status: 'connected'}, {name: 'broken-server', status: 'failed'}] : []});
      }
      if (m.type === 'control_request' && ['set_model', 'set_permission_mode', 'apply_flag_settings'].includes(m.request.subtype)) {
        const noBypass = m.request.subtype === 'set_permission_mode' && m.request.mode === 'bypassPermissions' && !args.includes('--allow-dangerously-skip-permissions') && !args.includes('--dangerously-skip-permissions');
        const bad = (m.request.subtype === 'set_permission_mode' && m.request.mode === 'auto') || noBypass;
        const error = noBypass ? 'Cannot set permission mode to bypassPermissions because the session was not launched with --dangerously-skip-permissions' : 'auto mode unavailable';
        out({type: 'control_response', response: bad ? {subtype: 'error', request_id: m.request_id, error} : {subtype: 'success', request_id: m.request_id, response: {}}});
        settingsSeen.push(m.request);
      }
      if (m.type === 'control_response' && pendingAsk) {
        const r = m.response.response, kind = pendingAsk; pendingAsk = null;
        const reply = kind === 'question'
          ? (r.behavior === 'allow' ? `answers: ${JSON.stringify(r.updatedInput.answers)}` : `no answer: ${r.message}`)
          : (r.behavior === 'allow' ? 'building the plan' : `revising: ${r.message}`);
        out({type: 'assistant', message: {content: [{type: 'text', text: reply}]}});
        out({type: 'result', subtype: 'success', is_error: false, result: reply, total_cost_usd: 0, duration_ms: 1});
        continue;
      }
      if (m.type === 'control_response' && pendingTool) {
        const allowed = m.response.response.behavior === 'allow';
        out({type: 'assistant', message: {content: [{type: 'tool_use', id: 'tu1', name: 'Write', input: {file_path: 'a.txt'}}]}});
        out({type: 'user', message: {content: [{type: 'tool_result', tool_use_id: 'tu1', content: allowed ? 'wrote a.txt' : 'denied', is_error: !allowed}]}});
        out({type: 'result', subtype: 'success', is_error: false, result: allowed ? 'edited' : 'not edited', total_cost_usd: 0.5, duration_ms: 10});
        pendingTool = null;
      }
      if (m.type === 'user') {
        const content = m.message.content;
        if (Array.isArray(content)) {
          const t = JSON.stringify(content.map(part => part.type === 'image' ? {type: 'image', media_type: part.source.media_type, bytes: Buffer.from(part.source.data, 'base64').length} : part));
          out({type: 'assistant', message: {content: [{type: 'text', text: t}]}}); out({type: 'result', subtype: 'success', is_error: false, result: t, total_cost_usd: 0, duration_ms: 1}); continue;
        }
        const text = content;
        if (text === '/compact') {
          out({type: 'system', subtype: 'compact_boundary'});
          out({type: 'result', subtype: 'success', is_error: false, result: 'Compacted', total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/loop task|Keep going with the task/.test(text)) {
          loopCount += 1;
          const reply = loopCount >= 3 ? `finished step ${loopCount}. ALL DONE` : `did step ${loopCount}`;
          out({type: 'assistant', message: {content: [{type: 'text', text: reply}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: reply, total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/cost please/.test(text)) {
          fakeCost += 0.25;
          out({type: 'assistant', message: {content: [{type: 'text', text: 'priced'}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: 'priced', total_cost_usd: fakeCost, duration_ms: 20, usage: {input_tokens: 10, output_tokens: 30, cache_read_input_tokens: 500, cache_creation_input_tokens: 60}});
          continue;
        }
        if (/context please/.test(text)) {
          out({type: 'stream_event', event: {type: 'message_start', message: {usage: {input_tokens: 1000, cache_creation_input_tokens: 2000, cache_read_input_tokens: 47000, output_tokens: 1}}}});
          out({type: 'stream_event', event: {type: 'message_delta', usage: {output_tokens: 500}}});
          out({type: 'assistant', message: {content: [{type: 'text', text: 'ok'}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: 'ok', total_cost_usd: 0, duration_ms: 1, usage: {input_tokens: 9999, output_tokens: 9999}, modelUsage: {'fake-model': {outputTokens: 500, contextWindow: 200000}}});
          continue;
        }
        if (/^who are you/.test(text)) {
          const sp = args.includes('--append-system-prompt') ? args[args.indexOf('--append-system-prompt') + 1] : '';
          const reply = `persona: ${sp.split('\n').pop()}`;
          out({type: 'assistant', message: {content: [{type: 'text', text: reply}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: reply, total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/^use a subagent/.test(text)) {
          out({type: 'assistant', message: {content: [{type: 'tool_use', id: 'task1', name: 'Task', input: {description: 'Explore', prompt: 'find the bug'}}]}});
          out({type: 'stream_event', parent_tool_use_id: 'task1', event: {type: 'content_block_delta', delta: {type: 'text_delta', text: 'sub partial'}}});
          out({type: 'assistant', parent_tool_use_id: 'task1', message: {content: [{type: 'tool_use', id: 'sub1', name: 'Grep', input: {pattern: 'bug'}}]}});
          out({type: 'user', parent_tool_use_id: 'task1', message: {content: [{type: 'tool_result', tool_use_id: 'sub1', content: 'a.go:3'}]}});
          out({type: 'assistant', parent_tool_use_id: 'task1', message: {content: [{type: 'text', text: 'The bug is in a.go.'}]}});
          out({type: 'user', message: {content: [{type: 'tool_result', tool_use_id: 'task1', content: 'The bug is in a.go.'}]}});
          out({type: 'assistant', message: {content: [{type: 'text', text: 'main answer'}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: 'main answer', total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/^show args/.test(text)) {
          const at = args.indexOf('--settings'), file = at >= 0 ? args[at + 1] : '';
          const reply = JSON.stringify({settings: file ? JSON.parse(fs.readFileSync(file, 'utf8')) : null});
          out({type: 'assistant', message: {content: [{type: 'text', text: reply}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: reply, total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/^ask me a question/.test(text)) {
          pendingAsk = 'question';
          out({type: 'control_request', request_id: 'ask-1', request: {subtype: 'can_use_tool', tool_name: 'AskUserQuestion', input: {questions: [
            {question: 'Which database?', header: 'Database', multiSelect: false, options: [{label: 'Postgres', description: 'relational'}, {label: 'SQLite', description: 'file'}]},
            {question: 'Which extras?', header: 'Extras', multiSelect: true, options: [{label: 'Tests', description: ''}, {label: 'Docs', description: ''}]},
          ]}}});
          continue;
        }
        if (/^plan it/.test(text)) {
          pendingAsk = 'plan';
          out({type: 'control_request', request_id: 'plan-1', request: {subtype: 'can_use_tool', tool_name: 'ExitPlanMode', input: {plan: '1. Add the table\n2. Write tests'}}});
          continue;
        }
        if (/^limit resets soon/.test(text)) {
          const at = Math.floor(Date.now() / 1000) + 1;
          out({type: 'rate_limit_event', rate_limit_info: {status: 'rejected', resetsAt: at, rateLimitType: 'five_hour', unifiedWindows: {five_hour: {utilization: 1, resetsAt: at, status: 'rejected'}}}});
          out({type: 'result', subtype: 'error_during_execution', is_error: true, result: 'You have hit your usage limit.', total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/^Your usage limit has reset/.test(text)) {
          out({type: 'assistant', message: {content: [{type: 'text', text: 'resumed the task'}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: 'resumed the task', total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/^fan item /.test(text)) {
          const item = text.slice('fan item '.length);
          if (item === 'boom') { out({type: 'result', subtype: 'error_during_execution', is_error: true, result: 'item failed', total_cost_usd: 0, duration_ms: 1}); continue; }
          setTimeout(() => {
            out({type: 'assistant', message: {content: [{type: 'text', text: `did ${item}`}]}});
            out({type: 'result', subtype: 'success', is_error: false, result: `did ${item}`, total_cost_usd: 0, duration_ms: 1});
          }, 40);
          continue;
        }
        if (/^please hit the limit/.test(text)) {
          out({type: 'result', subtype: 'error_during_execution', is_error: true, result: 'You have hit your usage limit. Resets 5pm.', total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/taking over from another agent/.test(text)) {
          const reply = `continued: ${/The last request was:\n\n([^\n]*)/.exec(text)?.[1] || '?'}`;
          out({type: 'assistant', message: {content: [{type: 'text', text: reply}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: reply, total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/^Group chat "/.test(text)) {
          const me = /You are @(\S+);/.exec(text)?.[1] || '?', said = /said:\n\n([\s\S]*)\n\nReply to the group/.exec(text)?.[1] || '';
          const reply = /ask (\w+)/.test(said) && !/^@/.test(/ (\S+) said:/.exec(text)?.[1] || '') ? `${me} here. @${/ask (\w+)/.exec(said)[1]} what do you think?` : `${me} agrees.`;
          out({type: 'assistant', message: {content: [{type: 'text', text: reply}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: reply, total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/^Debate\.|replied:/.test(text)) {
          const reply = /debate is over/.test(text) ? 'SUMMARY: we agree on tests' : /^Debate\. Question/.test(text) && !/argued:/.test(text) ? 'POSITION: use tests' : 'COUNTER: also lint';
          out({type: 'assistant', message: {content: [{type: 'text', text: reply}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: reply, total_cost_usd: 0.1, duration_ms: 1});
          continue;
        }
        if (/slow/.test(text)) {
          setTimeout(() => {
            out({type: 'assistant', message: {content: [{type: 'text', text: `done: ${text}`}]}});
            out({type: 'rate_limit_event', rate_limit_info: {status: 'allowed', resetsAt: 1900000000, rateLimitType: 'seven_day', unifiedWindows: {five_hour: {utilization: 0.12, resetsAt: 1890000000, status: 'allowed'}, seven_day: {utilization: 0.69, resetsAt: 1900000000, status: 'allowed'}}}});
            out({type: 'result', subtype: 'success', is_error: false, result: `done: ${text}`, total_cost_usd: 0, duration_ms: 1});
          }, 300);
          continue;
        }
        if (/edit files/.test(text)) {
          fs.writeFileSync('a.txt', 'one\ntwo\n'); fs.writeFileSync('new.txt', 'fresh\n'); fs.rmSync('gone.txt', {force: true}); fs.writeFileSync('ignored.log', 'noise');
          out({type: 'assistant', message: {content: [{type: 'text', text: 'edited'}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: 'edited', total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/use two tools/.test(text)) {
          for (const id of ['b1', 'b2']) {
            out({type: 'assistant', message: {content: [{type: 'tool_use', id, name: 'Bash', input: {command: `echo ${id}`}}]}});
            out({type: 'user', message: {content: [{type: 'tool_result', tool_use_id: id, content: id}]}});
          }
          out({type: 'assistant', message: {content: [{type: 'text', text: 'used tools'}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: 'used tools', total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/make a plan/.test(text)) {
          out({type: 'stream_event', event: {type: 'content_block_delta', delta: {type: 'thinking_delta', thinking: 'Weighing the steps.'}}});
          out({type: 'assistant', message: {content: [{type: 'tool_use', id: 'todo1', name: 'TodoWrite', input: {todos: [{content: 'Read code', activeForm: 'Reading code', status: 'completed'}, {content: 'Fix bug', activeForm: 'Fixing bug', status: 'in_progress'}, {content: 'Test', activeForm: 'Testing', status: 'pending'}]}}]}});
          out({type: 'user', message: {content: [{type: 'tool_result', tool_use_id: 'todo1', content: 'Todos updated'}]}});
          out({type: 'assistant', message: {content: [{type: 'text', text: 'planned'}]}});
          out({type: 'result', subtype: 'success', is_error: false, result: 'planned', total_cost_usd: 0, duration_ms: 1});
          continue;
        }
        if (/settings/.test(text)) { const t = JSON.stringify(settingsSeen); out({type: 'assistant', message: {content: [{type: 'text', text: t}]}}); out({type: 'result', subtype: 'success', is_error: false, result: t, total_cost_usd: 0, duration_ms: 1}); continue; }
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
