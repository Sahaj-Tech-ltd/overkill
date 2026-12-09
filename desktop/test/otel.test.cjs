'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const http = require('node:http');
const {EventEmitter} = require('node:events');
const {OtelExporter, validateConfig, DURATION_BOUNDS} = require('../src/otel.cjs');

// A local OTLP/HTTP receiver. `plan` gives the status for each request in turn.
async function receiver(t, plan = []) {
  const requests = [];
  const server = http.createServer((req, res) => {
    let body = '';
    req.on('data', c => { body += c; });
    req.on('end', () => {
      requests.push({path: req.url, headers: req.headers, body: JSON.parse(body)});
      const step = plan.shift() || {status: 200};
      res.writeHead(step.status, {'Content-Type': 'application/json', ...(step.headers || {})});
      res.end(step.status === 200 ? JSON.stringify(step.body || {}) : '');
    });
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => new Promise(resolve => server.close(resolve)));
  return {requests, endpoint: `http://127.0.0.1:${server.address().port}`};
}
class FakeHub extends EventEmitter {}
const attr = (attrs, key) => { const a = attrs.find(x => x.key === key); return a && a.value; };
function turn(hub, session, {tools = [], ok = true, text = 'ANSWER-TEXT', prompt = 'PROMPT-TEXT'} = {}) {
  const send = event => hub.emit('event', {type: 'session_event', event: {session, ...event}});
  send({kind: 'message', role: 'user', text: prompt});
  send({kind: 'status', status: 'running'});
  for (const tool of tools) {
    send({kind: 'tool', id: tool.id, name: tool.name, input: 'TOOL-INPUT cat ~/.ssh/id_rsa', status: 'running'});
    send({kind: 'tool', id: tool.id, name: tool.name, output: 'TOOL-OUTPUT secret', status: tool.status || 'completed'});
  }
  send({kind: 'stats', turn: {costUsd: 0.25, input: 1200, output: 340, cacheRead: 10, cacheWrite: 0, durationMs: 1500}});
  send({kind: 'turn_end', ok, text, error: ok ? '' : 'ERROR-TEXT', costUsd: 0.25, durationMs: 1500, model: 'claude-sonnet'});
}
function makeHub() {
  const hub = new FakeHub();
  hub.emit('event', {type: 'session', session: {id: 's1', account: 'lead', provider: 'claude', status: 'idle'}});
  return hub;
}

test('exports OTLP JSON spans and metrics with the right structure and no content by default', async t => {
  const {requests, endpoint} = await receiver(t);
  const hub = new FakeHub();
  const ex = new OtelExporter({endpoint, headers: {Authorization: 'Bearer test-token'}, serviceVersion: '0.11.0', intervalMs: 60000});
  ex.attach(hub);
  hub.emit('event', {type: 'session', session: {id: 's1', account: 'lead', provider: 'claude', status: 'idle'}});
  turn(hub, 's1', {tools: [{id: 't1', name: 'Bash'}, {id: 't2', name: 'Read', status: 'failed'}]});
  await ex.shutdown();
  const traces = requests.filter(r => r.path === '/v1/traces'), metrics = requests.filter(r => r.path === '/v1/metrics');
  assert.equal(traces.length, 1); assert.equal(metrics.length, 1);
  assert.equal(traces[0].headers['content-type'], 'application/json');
  assert.equal(traces[0].headers.authorization, 'Bearer test-token');
  const rs = traces[0].body.resourceSpans[0];
  assert.deepEqual(attr(rs.resource.attributes, 'service.name'), {stringValue: 'overkill-desktop'});
  assert.deepEqual(attr(rs.resource.attributes, 'service.version'), {stringValue: '0.11.0'});
  assert.equal(rs.scopeSpans[0].scope.name, 'dev.overkill.desktop');
  const spans = rs.scopeSpans[0].spans;
  assert.equal(spans.length, 3);
  const root = spans.find(s => !s.parentSpanId), tools = spans.filter(s => s.parentSpanId);
  assert.equal(root.name, 'invoke_agent lead');
  assert.match(root.traceId, /^[0-9a-f]{32}$/); assert.match(root.spanId, /^[0-9a-f]{16}$/);
  assert.equal(root.kind, 1);
  assert.match(root.startTimeUnixNano, /^\d+$/); assert.match(root.endTimeUnixNano, /^\d+$/);
  assert.equal(BigInt(root.endTimeUnixNano) - BigInt(root.startTimeUnixNano), 1500n * 1000000n);
  assert.deepEqual(root.status, {code: 1});
  assert.deepEqual(attr(root.attributes, 'gen_ai.system'), {stringValue: 'claude'});
  assert.deepEqual(attr(root.attributes, 'gen_ai.response.model'), {stringValue: 'claude-sonnet'});
  assert.deepEqual(attr(root.attributes, 'overkill.account'), {stringValue: 'lead'});
  assert.deepEqual(attr(root.attributes, 'overkill.turn.tool_count'), {intValue: '2'});
  assert.deepEqual(attr(root.attributes, 'overkill.turn.ok'), {boolValue: true});
  assert.deepEqual(attr(root.attributes, 'overkill.cost.usd'), {doubleValue: 0.25});
  assert.deepEqual(attr(root.attributes, 'gen_ai.usage.input_tokens'), {intValue: '1200'});
  assert.deepEqual(attr(root.attributes, 'gen_ai.usage.output_tokens'), {intValue: '340'});
  for (const s of tools) { assert.equal(s.traceId, root.traceId); assert.equal(s.parentSpanId, root.spanId); assert.match(s.spanId, /^[0-9a-f]{16}$/); }
  const bash = tools.find(s => s.name === 'execute_tool Bash'), read = tools.find(s => s.name === 'execute_tool Read');
  assert.deepEqual(attr(bash.attributes, 'gen_ai.tool.name'), {stringValue: 'Bash'});
  assert.deepEqual(bash.status, {code: 1});
  assert.equal(read.status.code, 2);
  const everything = JSON.stringify(requests.map(r => r.body));
  for (const secret of ['TOOL-INPUT', 'TOOL-OUTPUT', 'PROMPT-TEXT', 'ANSWER-TEXT', 'ERROR-TEXT']) assert.ok(!everything.includes(secret), `${secret} must not be exported`);
  // Metrics.
  const sm = metrics[0].body.resourceMetrics[0].scopeMetrics[0];
  assert.equal(sm.scope.name, 'dev.overkill.desktop');
  const byName = Object.fromEntries(sm.metrics.map(m => [m.name, m]));
  assert.deepEqual(Object.keys(byName).sort(), ['overkill.cost', 'overkill.tokens', 'overkill.turn.duration', 'overkill.turns']);
  const turns = byName['overkill.turns'].sum;
  assert.equal(turns.aggregationTemporality, 2); assert.equal(turns.isMonotonic, true);
  assert.equal(turns.dataPoints[0].asInt, '1');
  assert.deepEqual(attr(turns.dataPoints[0].attributes, 'ok'), {boolValue: true});
  assert.match(turns.dataPoints[0].startTimeUnixNano, /^\d+$/);
  const hist = byName['overkill.turn.duration'];
  assert.equal(hist.unit, 's');
  const p = hist.histogram.dataPoints[0];
  assert.equal(p.count, '1'); assert.equal(p.sum, 1.5);
  assert.deepEqual(p.explicitBounds, DURATION_BOUNDS);
  assert.equal(p.bucketCounts.length, DURATION_BOUNDS.length + 1);
  assert.equal(p.bucketCounts[2], '1', '1.5 s falls in the (1, 2] bucket');
  assert.equal(byName['overkill.cost'].sum.dataPoints[0].asDouble, 0.25);
  const tokens = byName['overkill.tokens'].sum.dataPoints.map(d => [attr(d.attributes, 'gen_ai.token.type').stringValue, d.asInt]).sort();
  assert.deepEqual(tokens, [['input', '1200'], ['output', '340']]);
  assert.equal(ex.stats().exportedSpans, 3);
});

test('includeContent adds prompts, answers and tool input/output', async t => {
  const {requests, endpoint} = await receiver(t);
  const hub = makeHub();
  const ex = new OtelExporter({endpoint, includeContent: true, intervalMs: 60000});
  ex.attach(hub);
  hub.emit('event', {type: 'session', session: {id: 's1', account: 'lead', provider: 'claude'}});
  turn(hub, 's1', {tools: [{id: 't1', name: 'Bash'}]});
  await ex.shutdown();
  const spans = requests.find(r => r.path === '/v1/traces').body.resourceSpans[0].scopeSpans[0].spans;
  const root = spans.find(s => !s.parentSpanId), tool = spans.find(s => s.parentSpanId);
  assert.deepEqual(attr(root.attributes, 'overkill.prompt'), {stringValue: 'PROMPT-TEXT'});
  assert.deepEqual(attr(root.attributes, 'overkill.answer'), {stringValue: 'ANSWER-TEXT'});
  assert.match(attr(tool.attributes, 'overkill.tool.input').stringValue, /TOOL-INPUT/);
  assert.match(attr(tool.attributes, 'overkill.tool.output').stringValue, /TOOL-OUTPUT/);
});

test('batches by size, then flushes the rest on shutdown', async t => {
  const {requests, endpoint} = await receiver(t);
  const hub = new FakeHub();
  const ex = new OtelExporter({endpoint, maxBatch: 3, intervalMs: 60000});
  ex.attach(hub);
  for (let i = 0; i < 7; i++) turn(hub, `s${i}`);
  await new Promise(r => setTimeout(r, 200));
  const sizes = () => requests.filter(r => r.path === '/v1/traces').map(r => r.body.resourceSpans[0].scopeSpans[0].spans.length);
  assert.deepEqual(sizes(), [3, 3], 'full batches go without waiting for the interval');
  await ex.shutdown();
  assert.deepEqual(sizes(), [3, 3, 1]);
  assert.equal(ex.stats().exportedSpans, 7);
});

test('flushes on the interval', async t => {
  const {requests, endpoint} = await receiver(t);
  const hub = new FakeHub();
  const ex = new OtelExporter({endpoint, intervalMs: 50});
  ex.attach(hub);
  turn(hub, 's1');
  for (let i = 0; i < 100 && requests.length < 2; i++) await new Promise(r => setTimeout(r, 20));
  assert.deepEqual(requests.map(r => r.path).sort(), ['/v1/metrics', '/v1/traces']);
  await ex.shutdown();
});

test('retries 503 and 429 with backoff (honouring Retry-After), never 400', async t => {
  const {requests, endpoint} = await receiver(t, [{status: 503, headers: {'Retry-After': '0'}}, {status: 429}, {status: 200}, {status: 400}]);
  const hub = new FakeHub();
  const ex = new OtelExporter({endpoint, intervalMs: 60000, retryBaseMs: 10, retryMaxMs: 50});
  ex.attach(hub);
  turn(hub, 's1');
  await ex.flush();
  const traces = requests.filter(r => r.path === '/v1/traces');
  assert.equal(traces.length, 3, '503, 429, then 200');
  assert.deepEqual(traces[0].body, traces[2].body, 'the same batch is resent');
  assert.equal(ex.stats().retries, 2);
  assert.equal(ex.stats().exportedSpans, 1);
  // The metrics request got the 400: dropped without a retry.
  assert.equal(requests.filter(r => r.path === '/v1/metrics').length, 1);
  assert.equal(ex.stats().failedMetricExports, 1);
  assert.match(ex.stats().lastError, /HTTP 400/);
  await ex.shutdown();
});

test('gives up after maxRetries on network errors', async t => {
  const {endpoint} = await receiver(t);
  const dead = endpoint.replace(/:\d+$/, ':1');
  const hub = new FakeHub();
  const ex = new OtelExporter({endpoint: dead, intervalMs: 60000, retryBaseMs: 5, maxRetries: 2, timeoutMs: 2000});
  ex.attach(hub);
  turn(hub, 's1');
  await ex.flush();
  assert.equal(ex.stats().failedSpans, 1);
  assert.equal(ex.stats().retries, 4, 'two retries for traces, two for metrics');
  assert.match(ex.stats().lastError, /export failed/);
  await ex.shutdown({timeoutMs: 200});
});

test('drops spans when the queue is over its cap', async t => {
  const {endpoint} = await receiver(t);
  const ex = new OtelExporter({endpoint, maxQueue: 2, maxBatch: 100, intervalMs: 60000});
  const hub = new FakeHub();
  ex.attach(hub);
  const drops = [];
  ex.on('drop', d => drops.push(d));
  for (let i = 0; i < 5; i++) turn(hub, `s${i}`);
  assert.equal(ex.stats().queued, 2);
  assert.equal(ex.stats().droppedSpans, 3);
  assert.equal(drops.length, 3);
  await ex.shutdown();
});

test('open turns are ended on shutdown; config is validated', async t => {
  const {requests, endpoint} = await receiver(t);
  const hub = new FakeHub();
  const ex = new OtelExporter({endpoint, intervalMs: 60000});
  ex.attach(hub);
  hub.emit('event', {type: 'session_event', event: {session: 's9', kind: 'status', status: 'running'}});
  await ex.shutdown();
  const span = requests.find(r => r.path === '/v1/traces').body.resourceSpans[0].scopeSpans[0].spans[0];
  assert.equal(span.status.code, 2);
  assert.equal(hub.listenerCount('event'), 0, 'detached from the hub');
  assert.throws(() => validateConfig({}), /Set the OTLP endpoint/);
  assert.throws(() => validateConfig({endpoint: 'ftp://x'}), /http:\/\/ or https:\/\//);
  assert.throws(() => validateConfig({endpoint: 'https://user:pw@x'}), /header, not in the URL/);
  assert.throws(() => validateConfig({endpoint: 'https://x', headers: {'X-Key': 'a\r\nInjected: 1'}}), /not valid/);
  assert.throws(() => validateConfig({endpoint: 'https://x', headers: {'Bad Name': 'a'}}), /not a valid header name/);
  assert.throws(() => validateConfig({endpoint: 'https://x', headers: {'Content-Type': 'x'}}), /set by the exporter/);
  assert.deepEqual(validateConfig({endpoint: 'https://otel.example.com/'}), {endpoint: 'https://otel.example.com', tracesEndpoint: 'https://otel.example.com/v1/traces', metricsEndpoint: 'https://otel.example.com/v1/metrics', headers: {}, includeContent: false});
});
