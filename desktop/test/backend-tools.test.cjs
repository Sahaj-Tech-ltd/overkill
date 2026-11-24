'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const {spawn} = require('node:child_process');
const os = require('node:os');
const {ToolsClient, ToolsPool} = require('../src/backend-tools.cjs');

// A stand-in for `overkill tools-mcp`, run with node.
const FAKE = `
const rl = require('readline').createInterface({input: process.stdin});
const orders = [];
rl.on('line', line => {
  const m = JSON.parse(line);
  if (m.id === undefined) return;
  const reply = result => process.stdout.write(JSON.stringify({jsonrpc: '2.0', id: m.id, result}) + '\\n');
  const text = (t, isError = false) => reply({content: [{type: 'text', text: t}], isError});
  if (m.method === 'initialize') return reply({protocolVersion: '2025-06-18', capabilities: {tools: {}}, serverInfo: {name: 'fake'}});
  if (m.method === 'tools/list') return reply({tools: [{name: 'standing_order_add'}, {name: 'standing_order_list'}]});
  const {name, arguments: args} = m.params;
  if (name === 'standing_order_add') { orders.push(args.text); return text(JSON.stringify({ok: true, id: 'o' + orders.length})); }
  if (name === 'standing_order_list') return text(JSON.stringify({orders}));
  if (name === 'plain') return text('just text');
  return text('Unknown tool: ' + name, true);
});`;

const fakeSpawn = (cmd, args, opts) => spawn(process.execPath, ['-e', FAKE, ...args], {...opts, stdio: ['pipe', 'pipe', 'pipe']});

test('calls Overkill tools over MCP and parses JSON answers', async t => {
  const client = new ToolsClient({executable: process.execPath, workspace: os.tmpdir(), spawnImpl: fakeSpawn});
  t.after(() => client.close());
  assert.deepEqual((await client.tools()).map(x => x.name), ['standing_order_add', 'standing_order_list']);
  assert.deepEqual(await client.call('standing_order_add', {text: 'Always run tests'}), {ok: true, id: 'o1'});
  assert.deepEqual(await client.call('standing_order_list'), {orders: ['Always run tests']});
  assert.equal(await client.call('plain'), 'just text');
  await assert.rejects(client.call('nope'), /Unknown tool: nope/);
});

test('pool keeps one client per workspace and refuses a missing binary', async t => {
  const pool = new ToolsPool({executable: process.execPath, spawnImpl: fakeSpawn});
  t.after(() => pool.closeAll());
  assert.equal(pool.get('C:\\a'), pool.get('C:\\a'));
  assert.notEqual(pool.get('C:\\a'), pool.get('C:\\b'));
  assert.throws(() => pool.get(''), /workspace/);
  const missing = new ToolsClient({executable: 'C:\\nope\\overkill.exe', workspace: os.tmpdir()});
  await assert.rejects(missing.call('x'), /binary is missing/);
});
