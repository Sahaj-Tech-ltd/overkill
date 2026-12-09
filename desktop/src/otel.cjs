'use strict';
// OpenTelemetry export over OTLP/HTTP with the JSON encoding (no protobuf, no
// dependencies). Spans for session turns and tool calls, plus metrics (turn
// counter, turn duration histogram, cost and token sums), sent to an endpoint
// the person configures. Tool input/output, prompts and answers are never
// exported unless includeContent is set.
//
// Encoding per https://opentelemetry.io/docs/specs/otlp/ (JSON): lowerCamelCase
// keys, trace/span ids as hex strings, enums as integers, 64-bit integers as
// decimal strings. Retries on 429/502/503/504 and network errors with
// exponential backoff (honouring Retry-After); other errors drop the batch.
const {EventEmitter} = require('node:events');
const crypto = require('node:crypto');

const SCOPE = {name: 'dev.overkill.desktop', version: '1'};
const SPAN_KIND_INTERNAL = 1;
const STATUS_UNSET = 0, STATUS_OK = 1, STATUS_ERROR = 2;
const TEMPORALITY_CUMULATIVE = 2;
const RETRYABLE = new Set([429, 502, 503, 504]);
const DURATION_BOUNDS = [0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600, 1200, 3600];
const CONTENT_MAX = 4096;
const HEADER_NAME = /^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,128}$/;

function validateConfig(input = {}) {
  const out = {};
  const url = (value, label) => {
    let u;
    try { u = new URL(String(value)); } catch { throw new Error(`${label} is not a valid URL.`); }
    if (u.protocol !== 'http:' && u.protocol !== 'https:') throw new Error(`${label} must start with http:// or https://.`);
    if (u.username || u.password) throw new Error(`Put credentials for ${label} in a header, not in the URL.`);
    return u.toString();
  };
  if (!input.endpoint && !(input.tracesEndpoint && input.metricsEndpoint)) throw new Error('Set the OTLP endpoint (for example http://localhost:4318).');
  if (input.endpoint) out.endpoint = url(input.endpoint, 'The endpoint').replace(/\/+$/, '');
  out.tracesEndpoint = input.tracesEndpoint ? url(input.tracesEndpoint, 'The traces endpoint') : `${out.endpoint}/v1/traces`;
  out.metricsEndpoint = input.metricsEndpoint ? url(input.metricsEndpoint, 'The metrics endpoint') : `${out.endpoint}/v1/metrics`;
  const headers = input.headers || {};
  if (typeof headers !== 'object' || Array.isArray(headers)) throw new Error('Headers must be name: value pairs.');
  out.headers = {};
  for (const [name, value] of Object.entries(headers)) {
    if (!HEADER_NAME.test(name)) throw new Error(`"${name}" is not a valid header name.`);
    if (/^(content-type|content-length|host|transfer-encoding|connection)$/i.test(name)) throw new Error(`The ${name} header is set by the exporter.`);
    if (typeof value !== 'string' || value.length > 8192 || /[\r\n\0]/.test(value)) throw new Error(`The ${name} header value is not valid.`);
    out.headers[name] = value;
  }
  out.includeContent = input.includeContent === true;
  return out;
}

const nanos = ms => `${Math.max(0, Math.round(ms))}000000`;
const hex = bytes => crypto.randomBytes(bytes).toString('hex');
const clip = (s, n = CONTENT_MAX) => { const t = String(s ?? ''); return t.length > n ? `${t.slice(0, n)}…` : t; };
function anyValue(v) {
  if (typeof v === 'boolean') return {boolValue: v};
  if (typeof v === 'number') return Number.isInteger(v) ? {intValue: String(v)} : {doubleValue: v};
  if (v && typeof v === 'object' && 'double' in v) return {doubleValue: Number(v.double) || 0};
  return {stringValue: String(v)};
}
function attributes(obj) {
  return Object.entries(obj).filter(([, v]) => v !== undefined && v !== null && v !== '').map(([key, v]) => ({key, value: anyValue(v)}));
}
const attrKey = obj => JSON.stringify(Object.entries(obj).sort(([a], [b]) => a.localeCompare(b)));
function retryAfterMs(header, now) {
  if (!header) return null;
  const secs = Number(header);
  if (Number.isFinite(secs)) return Math.max(0, secs * 1000);
  const at = Date.parse(header);
  return Number.isFinite(at) ? Math.max(0, at - now) : null;
}

class OtelExporter extends EventEmitter {
  constructor(options = {}) {
    super();
    const config = validateConfig(options);
    Object.assign(this, config);
    this.serviceName = options.serviceName || 'overkill-desktop';
    this.serviceVersion = options.serviceVersion || '';
    this.resourceAttributes = options.resourceAttributes || {};
    this.intervalMs = options.intervalMs ?? 5000;
    this.maxBatch = options.maxBatch ?? 256;
    this.maxQueue = options.maxQueue ?? 2048;
    this.maxRetries = options.maxRetries ?? 5;
    this.retryBaseMs = options.retryBaseMs ?? 500;
    this.retryMaxMs = options.retryMaxMs ?? 30000;
    this.timeoutMs = options.timeoutMs ?? 10000;
    this.fetch = options.fetch || globalThis.fetch;
    this.now = options.now || (() => Date.now());
    this.sessionInfo = options.sessionInfo || null;
    this.startedAt = this.now();
    this.queue = []; this.turns = new Map(); this.sessions = new Map();
    this.metrics = {turns: new Map(), duration: new Map(), cost: new Map(), tokens: new Map()};
    this.metricsDirty = false;
    this.counters = {exportedSpans: 0, droppedSpans: 0, failedSpans: 0, metricExports: 0, failedMetricExports: 0, retries: 0};
    this.lastError = '';
    this.timer = null; this.flushing = null; this.pendingFlush = false; this.closed = false; this.deadline = 0;
  }

  // ------------------------------------------------------------ wiring --
  attach(hub) {
    this.hub = hub;
    const listener = value => { try { this.onHubEvent(value); } catch (error) { this.lastError = error.message; } };
    hub.on('event', listener);
    this.detach = () => { hub.off?.('event', listener) ?? hub.removeListener?.('event', listener); this.detach = null; };
    this.start();
    return this.detach;
  }
  start() {
    if (this.timer || this.closed) return;
    this.timer = setInterval(() => { this.flush().catch(() => {}); }, this.intervalMs);
    this.timer.unref?.();
  }
  info(id) {
    if (this.sessions.has(id)) return this.sessions.get(id);
    let info = null;
    try { info = this.sessionInfo ? this.sessionInfo(id) : this.hub?.sessions?.get?.(id)?.info?.(); } catch {}
    if (info) this.sessions.set(id, info);
    return info || {id};
  }

  onHubEvent(value) {
    if (this.closed || !value || typeof value !== 'object') return;
    if (value.type === 'session' && value.session?.id) { this.sessions.set(value.session.id, value.session); return; }
    if (value.type !== 'session_event' || !value.event?.session) return;
    const e = value.event, id = e.session, now = this.now();
    switch (e.kind) {
      case 'message': if (e.role === 'user') { const t = this.turn(id, now); if (this.includeContent && !t.prompt) t.prompt = clip(e.text); } break;
      case 'status':
        if (e.status === 'running') this.turn(id, now);
        if (e.status === 'closed' && this.turns.has(id)) this.endTurn(id, {ok: false, error: 'session closed'}, now);
        if (e.status === 'closed') this.sessions.delete(id);
        break;
      case 'tool': this.tool(id, e, now); break;
      case 'stats': if (e.turn) this.turn(id, now).stats = e.turn; break;
      case 'turn_end': this.endTurn(id, e, now); break;
    }
  }
  turn(id, now) {
    let t = this.turns.get(id);
    if (!t) { t = {traceId: hex(16), spanId: hex(8), start: now, tools: new Map(), toolCount: 0, stats: null, prompt: ''}; this.turns.set(id, t); }
    return t;
  }
  tool(id, e, now) {
    const t = this.turn(id, now), key = String(e.id || `${e.name}-${t.toolCount}`);
    let call = t.tools.get(key);
    if (!call) { call = {spanId: hex(8), start: now, name: String(e.name || 'Tool'), input: ''}; t.tools.set(key, call); t.toolCount++; }
    if (this.includeContent && e.input !== undefined && !call.input) call.input = clip(typeof e.input === 'string' ? e.input : JSON.stringify(e.input));
    if (e.status === 'completed' || e.status === 'failed') {
      t.tools.delete(key);
      this.pushSpan(this.toolSpan(t, key, call, now, e.status, this.includeContent && e.output !== undefined ? clip(e.output) : ''));
    }
  }
  toolSpan(t, key, call, end, status, output = '') {
    return {
      traceId: t.traceId, spanId: call.spanId, parentSpanId: t.spanId, name: `execute_tool ${call.name}`, kind: SPAN_KIND_INTERNAL,
      startTimeUnixNano: nanos(call.start), endTimeUnixNano: nanos(Math.max(end, call.start)),
      attributes: attributes({'gen_ai.operation.name': 'execute_tool', 'gen_ai.tool.name': call.name, 'gen_ai.tool.call.id': key, 'overkill.tool.status': status, 'overkill.tool.duration_ms': Math.max(0, end - call.start), ...(this.includeContent ? {'overkill.tool.input': call.input, 'overkill.tool.output': output} : {})}),
      status: status === 'failed' ? {code: STATUS_ERROR, message: 'tool failed'} : status === 'completed' ? {code: STATUS_OK} : {code: STATUS_UNSET},
    };
  }
  endTurn(id, e, now) {
    const durationMs = Number(e.durationMs) > 0 ? Number(e.durationMs) : null;
    const t = this.turns.get(id) || this.turn(id, durationMs ? now - durationMs : now);
    this.turns.delete(id);
    for (const [key, call] of t.tools) this.pushSpan(this.toolSpan(t, key, call, now, 'unfinished'));
    const info = this.info(id), ok = e.ok === true, stats = t.stats || {};
    const duration = durationMs ?? Math.max(0, now - t.start);
    const start = Math.min(t.start, now - duration);
    const cost = Number(e.costUsd ?? stats.costUsd);
    const model = String(e.model || '');
    const span = {
      traceId: t.traceId, spanId: t.spanId, name: `invoke_agent ${info.account || 'session'}`, kind: SPAN_KIND_INTERNAL,
      startTimeUnixNano: nanos(start), endTimeUnixNano: nanos(start + duration),
      attributes: attributes({
        'gen_ai.operation.name': 'invoke_agent', 'gen_ai.system': info.provider, 'gen_ai.response.model': model,
        'overkill.session.id': id, 'overkill.account': info.account, 'overkill.bot': info.bot, 'overkill.runtime': info.runtime?.type,
        'overkill.turn.ok': ok, 'overkill.turn.limit': e.limit === true, 'overkill.turn.tool_count': t.toolCount, 'overkill.turn.duration_ms': Math.round(duration),
        'overkill.cost.usd': Number.isFinite(cost) ? {double: cost} : undefined,
        'gen_ai.usage.input_tokens': Number.isFinite(stats.input) ? stats.input : undefined, 'gen_ai.usage.output_tokens': Number.isFinite(stats.output) ? stats.output : undefined,
        'overkill.usage.cache_read_tokens': stats.cacheRead || undefined, 'overkill.usage.cache_write_tokens': stats.cacheWrite || undefined,
        ...(this.includeContent ? {'overkill.prompt': t.prompt, 'overkill.answer': clip(e.text), 'overkill.error': clip(e.error, 1000)} : {}),
      }),
      status: ok ? {code: STATUS_OK} : {code: STATUS_ERROR, ...(this.includeContent && e.error ? {message: clip(e.error, 1000)} : {message: e.limit ? 'usage limit' : 'turn failed'})},
    };
    this.pushSpan(span);
    this.record({account: info.account || '', provider: info.provider || '', model}, ok, duration / 1000, Number.isFinite(cost) ? cost : 0, stats);
  }

  // ----------------------------------------------------------- metrics --
  record(base, ok, seconds, cost, stats) {
    const bump = (map, attrs, fn, init) => { const k = attrKey(attrs); let v = map.get(k); if (!v) { v = {attrs, ...init()}; map.set(k, v); } fn(v); };
    bump(this.metrics.turns, {...base, ok}, v => { v.value++; }, () => ({value: 0}));
    bump(this.metrics.duration, base, v => {
      v.count++; v.sum += seconds; v.min = Math.min(v.min, seconds); v.max = Math.max(v.max, seconds);
      let i = DURATION_BOUNDS.findIndex(b => seconds <= b); if (i < 0) i = DURATION_BOUNDS.length; v.buckets[i]++;
    }, () => ({count: 0, sum: 0, min: Infinity, max: -Infinity, buckets: new Array(DURATION_BOUNDS.length + 1).fill(0)}));
    if (cost > 0) bump(this.metrics.cost, base, v => { v.value += cost; }, () => ({value: 0}));
    for (const type of ['input', 'output']) if (Number(stats?.[type]) > 0) bump(this.metrics.tokens, {...base, 'gen_ai.token.type': type}, v => { v.value += Number(stats[type]); }, () => ({value: 0}));
    this.metricsDirty = true;
  }
  metricsBody() {
    const start = nanos(this.startedAt), time = nanos(this.now());
    const point = (v, value) => ({attributes: attributes(v.attrs), startTimeUnixNano: start, timeUnixNano: time, ...value});
    const metrics = [
      {name: 'overkill.turns', description: 'Finished agent turns', unit: '{turn}', sum: {aggregationTemporality: TEMPORALITY_CUMULATIVE, isMonotonic: true, dataPoints: [...this.metrics.turns.values()].map(v => point(v, {asInt: String(v.value)}))}},
      {name: 'overkill.turn.duration', description: 'Agent turn duration', unit: 's', histogram: {aggregationTemporality: TEMPORALITY_CUMULATIVE, dataPoints: [...this.metrics.duration.values()].map(v => point(v, {count: String(v.count), sum: v.sum, min: v.min, max: v.max, bucketCounts: v.buckets.map(String), explicitBounds: DURATION_BOUNDS}))}},
      {name: 'overkill.cost', description: 'Reported model cost', unit: 'USD', sum: {aggregationTemporality: TEMPORALITY_CUMULATIVE, isMonotonic: true, dataPoints: [...this.metrics.cost.values()].map(v => point(v, {asDouble: v.value}))}},
      {name: 'overkill.tokens', description: 'Tokens used by agent turns', unit: '{token}', sum: {aggregationTemporality: TEMPORALITY_CUMULATIVE, isMonotonic: true, dataPoints: [...this.metrics.tokens.values()].map(v => point(v, {asInt: String(v.value)}))}},
    ].filter(m => (m.sum || m.histogram).dataPoints.length);
    return {resourceMetrics: [{resource: this.resource(), scopeMetrics: [{scope: SCOPE, metrics}]}]};
  }
  resource() {
    return {attributes: attributes({'service.name': this.serviceName, 'service.version': this.serviceVersion, 'telemetry.sdk.name': 'overkill-otlp-json', 'telemetry.sdk.language': 'nodejs', 'os.type': process.platform, ...this.resourceAttributes})};
  }

  // ---------------------------------------------------------- batching --
  pushSpan(span) {
    if (this.queue.length >= this.maxQueue) { this.counters.droppedSpans++; this.emit('drop', {spans: 1}); return; }
    this.queue.push(span);
    if (this.queue.length >= this.maxBatch && !this.pendingFlush) { this.pendingFlush = true; setImmediate(() => { this.pendingFlush = false; this.flush({fullOnly: true}).catch(() => {}); }); }
  }
  // Sends queued spans in batches of maxBatch, then the metrics. A flush
  // triggered by a full queue sends only full batches and leaves the rest
  // (and the metrics) to the interval or shutdown.
  flush({fullOnly = false} = {}) {
    if (this.flushing) return this.flushing.then(() => (this.queue.length >= (fullOnly ? this.maxBatch : 1) || (!fullOnly && this.metricsDirty) ? this.flush({fullOnly}) : undefined));
    this.flushing = (async () => {
      try {
        while (this.queue.length >= (fullOnly ? this.maxBatch : 1)) {
          const batch = this.queue.splice(0, this.maxBatch);
          const r = await this.post(this.tracesEndpoint, {resourceSpans: [{resource: this.resource(), scopeSpans: [{scope: SCOPE, spans: batch}]}]});
          if (r.ok) this.counters.exportedSpans += batch.length - (r.rejected || 0);
          else this.counters.failedSpans += batch.length;
        }
        if (this.metricsDirty && !fullOnly) {
          this.metricsDirty = false;
          const r = await this.post(this.metricsEndpoint, this.metricsBody());
          if (r.ok) this.counters.metricExports++; else { this.counters.failedMetricExports++; this.metricsDirty = !this.closed; }
        }
      } finally { this.flushing = null; }
    })();
    return this.flushing;
  }
  async post(url, body) {
    const payload = JSON.stringify(body);
    for (let attempt = 0; ; attempt++) {
      let status = 0, wait = null;
      try {
        const res = await this.fetch(url, {method: 'POST', headers: {...this.headers, 'Content-Type': 'application/json'}, body: payload, signal: AbortSignal.timeout(this.timeoutMs)});
        status = res.status;
        if (status >= 200 && status < 300) {
          let rejected = 0;
          try { const j = await res.json(); const p = j?.partialSuccess; if (p) { rejected = Number(p.rejectedSpans || p.rejectedDataPoints || 0); if (p.errorMessage) this.lastError = `partial success: ${clip(p.errorMessage, 300)}`; } } catch {}
          return {ok: true, rejected};
        }
        try { await res.arrayBuffer(); } catch {}
        this.lastError = `HTTP ${status} from ${new URL(url).host}`;
        if (!RETRYABLE.has(status)) return {ok: false, status};
        wait = retryAfterMs(res.headers?.get?.('retry-after'), this.now());
      } catch (error) {
        this.lastError = `export failed: ${clip(error?.cause?.code || error?.name || error?.message, 200)}`;
      }
      if (attempt >= this.maxRetries) return {ok: false, status};
      const backoff = Math.min(this.retryMaxMs, this.retryBaseMs * 2 ** attempt) * (0.75 + Math.random() * 0.25);
      const delay = Math.min(this.retryMaxMs, wait ?? backoff);
      if (this.deadline && this.now() + delay > this.deadline) return {ok: false, status};
      this.counters.retries++;
      await new Promise(resolve => { const t = setTimeout(resolve, delay); t.unref?.(); });
    }
  }
  // Ends open turns as unfinished, sends what is queued, stops the timer.
  async shutdown({timeoutMs = 5000} = {}) {
    if (this.closed) return this.stats();
    this.detach?.();
    clearInterval(this.timer); this.timer = null;
    const now = this.now();
    for (const id of [...this.turns.keys()]) this.endTurn(id, {ok: false, error: 'app closed'}, now);
    this.deadline = now + timeoutMs;
    let timer;
    await Promise.race([this.flush().catch(() => {}), new Promise(resolve => { timer = setTimeout(resolve, timeoutMs); timer.unref?.(); })]);
    clearTimeout(timer);
    this.closed = true;
    return this.stats();
  }
  stats() { return {queued: this.queue.length, openTurns: this.turns.size, ...this.counters, lastError: this.lastError}; }
}

module.exports = {OtelExporter, validateConfig, DURATION_BOUNDS};
