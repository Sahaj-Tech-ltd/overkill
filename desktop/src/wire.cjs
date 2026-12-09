'use strict';
// Wire safety for the CLIs' stdout protocols.
//
// - lineReader: a bounded line reader. A line longer than maxLine is dropped and
//   reported (with its size) instead of growing the buffer without limit or
//   silently wiping it; reading carries on at the next newline.
// - decodeClaude / decodeRpc: every Claude Code stream-json line and every Codex
//   app-server JSON-RPC message goes through a small structural validator before
//   the session acts on it. Invalid JSON, or a known message with the wrong
//   shape, comes back as {ok: false, reason} so the caller can log it and show a
//   warning in the session. Unknown message types pass through untouched: both
//   CLIs add new ones over time.
//
// The checks mirror the schema-checked decoding in T3 Code's Claude and Codex
// adapters (https://github.com/pingdotgg/t3code, MIT), reduced to the fields
// this app reads.
const {StringDecoder} = require('node:string_decoder');

const DEFAULT_MAX_LINE = 32 * 1024 * 1024;

function lineReader(stream, {onLine, onOversize = () => {}, maxLine = DEFAULT_MAX_LINE} = {}) {
  const decoder = new StringDecoder('utf8');
  let buffer = '', dropping = false, dropped = 0;
  const take = text => {
    let start = 0, index;
    while ((index = text.indexOf('\n', start)) >= 0) {
      const piece = text.slice(start, index);
      start = index + 1;
      if (dropping) { dropped += piece.length; onOversize({chars: dropped, complete: true}); dropping = false; dropped = 0; buffer = ''; continue; }
      const line = (buffer + piece).trim();
      buffer = '';
      if (line.length > maxLine) { onOversize({chars: line.length, complete: true}); continue; }
      if (line) onLine(line);
    }
    const rest = text.slice(start);
    if (dropping) { dropped += rest.length; return; }
    buffer += rest;
    if (buffer.length > maxLine) { dropping = true; dropped = buffer.length; buffer = ''; }
  };
  stream.on('data', chunk => take(typeof chunk === 'string' ? chunk : decoder.write(chunk)));
  stream.on('end', () => {
    const rest = decoder.end();
    if (rest) take(rest);
    if (dropping) { onOversize({chars: dropped, complete: false}); dropping = false; }
    else if (buffer.trim()) { const line = buffer.trim(); buffer = ''; onLine(line); }
  });
}

const isObj = v => v !== null && typeof v === 'object' && !Array.isArray(v);
const isStr = v => typeof v === 'string';
const optObj = v => v === undefined || v === null || isObj(v);
const optArr = v => v === undefined || v === null || Array.isArray(v);

function parse(line) {
  try { const value = JSON.parse(line); return isObj(value) ? {ok: true, value} : {ok: false, reason: 'not a JSON object'}; }
  catch (error) { return {ok: false, reason: `invalid JSON (${String(error.message).slice(0, 80)})`}; }
}

// Content blocks in assistant/user messages: only the kinds the app reads are checked.
function badBlock(block) {
  if (!isObj(block) || !isStr(block.type)) return 'a content block without a type';
  if (block.type === 'text' && !isStr(block.text)) return 'a text block without text';
  if (block.type === 'tool_use' && (!isStr(block.id) || !isStr(block.name))) return 'a tool_use block without id or name';
  if (block.type === 'tool_result' && !isStr(block.tool_use_id)) return 'a tool_result block without tool_use_id';
  return '';
}
function badContent(content) {
  if (content === undefined || content === null || isStr(content)) return '';
  if (!Array.isArray(content)) return 'message content that is neither text nor a list';
  for (const block of content) { const bad = badBlock(block); if (bad) return bad; }
  return '';
}

const CLAUDE = {
  control_response: m => isObj(m.response) && isStr(m.response.subtype) && (m.response.request_id === undefined || isStr(m.response.request_id)) ? '' : 'control_response without response.subtype',
  control_request: m => isStr(m.request_id) && isObj(m.request) && isStr(m.request.subtype) ? '' : 'control_request without request_id or request.subtype',
  control_cancel_request: m => isStr(m.request_id) ? '' : 'control_cancel_request without request_id',
  system: m => isStr(m.subtype) ? (m.subtype === 'init' && m.session_id !== undefined && !isStr(m.session_id) ? 'system init with a non-text session_id' : '') : 'system message without subtype',
  assistant: m => isObj(m.message) ? badContent(m.message.content) : 'assistant message without message',
  user: m => isObj(m.message) ? badContent(m.message.content) : 'user message without message',
  stream_event: m => isObj(m.event) && isStr(m.event.type) ? '' : 'stream_event without event.type',
  result: m => isStr(m.subtype) && (m.usage === undefined || isObj(m.usage)) && optObj(m.modelUsage) ? '' : 'result without subtype',
  rate_limit_event: m => isObj(m.rate_limit_info) ? '' : 'rate_limit_event without rate_limit_info',
};

function decodeClaude(line) {
  const parsed = parse(line);
  if (!parsed.ok) return parsed;
  const m = parsed.value;
  if (!isStr(m.type)) return {ok: false, reason: 'a message without a type'};
  const check = CLAUDE[m.type];
  if (!check) return {ok: true, message: m, unknown: true};
  const bad = check(m);
  return bad ? {ok: false, reason: bad} : {ok: true, message: m};
}

// Codex app-server: responses {id, result|error}, server requests {id, method,
// params} and notifications {method, params}. Known notifications have their
// params checked for the fields the session reads.
const RPC_PARAMS = {
  'turn/completed': p => isObj(p.turn) ? '' : 'turn/completed without turn',
  'turn/started': p => optObj(p.turn) ? '' : 'turn/started with a bad turn',
  'item/started': p => isObj(p.item) && isStr(p.item.type) ? '' : 'item/started without item.type',
  'item/completed': p => isObj(p.item) && isStr(p.item.type) ? '' : 'item/completed without item.type',
  'item/agentMessage/delta': p => p.delta === undefined || isStr(p.delta) ? '' : 'item/agentMessage/delta with a non-text delta',
  'item/reasoning/summaryTextDelta': p => p.delta === undefined || isStr(p.delta) ? '' : 'reasoning delta with a non-text delta',
  'turn/plan/updated': p => optArr(p.plan) ? '' : 'turn/plan/updated with a bad plan',
  'account/rateLimits/updated': p => isObj(p.rateLimits) ? '' : 'account/rateLimits/updated without rateLimits',
  'thread/tokenUsage/updated': p => isObj(p.tokenUsage) ? '' : 'thread/tokenUsage/updated without tokenUsage',
  error: p => isObj(p.error) ? '' : 'error notification without error',
};

function decodeRpc(line) {
  const parsed = parse(line);
  if (!parsed.ok) return parsed;
  const m = parsed.value;
  const hasId = m.id !== undefined && m.id !== null;
  if (hasId && (typeof m.id !== 'number' && typeof m.id !== 'string')) return {ok: false, reason: 'a message whose id is neither a number nor text'};
  if (m.method !== undefined && !isStr(m.method)) return {ok: false, reason: 'a message whose method is not text'};
  if (hasId && m.method === undefined) {
    if (m.error !== undefined) return isObj(m.error) ? {ok: true, message: m, kind: 'response'} : {ok: false, reason: 'a response with a malformed error'};
    if (!('result' in m)) return {ok: false, reason: 'a response with neither result nor error'};
    return {ok: true, message: m, kind: 'response'};
  }
  if (!isStr(m.method)) return {ok: false, reason: 'a message with neither id nor method'};
  if (!optObj(m.params)) return {ok: false, reason: `${m.method} with params that are not an object`};
  if (hasId) return {ok: true, message: m, kind: 'request'};
  const check = RPC_PARAMS[m.method];
  const bad = check ? check(m.params || {}) : '';
  return bad ? {ok: false, reason: bad} : {ok: true, message: m, kind: 'notification'};
}

// A short, safe excerpt of a bad line for logs and warnings.
function excerpt(line, max = 160) {
  const text = String(line ?? '').replace(/\s+/g, ' ');
  return text.length > max ? `${text.slice(0, max)}…` : text;
}

module.exports = {lineReader, decodeClaude, decodeRpc, excerpt, DEFAULT_MAX_LINE};
