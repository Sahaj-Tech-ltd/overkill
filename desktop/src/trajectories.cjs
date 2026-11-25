'use strict';
// Trajectory export: saved Claude Code and Codex conversations, tool calls
// included, as JSONL for fine-tuning and RL datasets. Two formats: OpenAI chat
// messages with tool_calls, and ShareGPT conversations. Secrets that look like
// API keys or tokens are replaced with [REDACTED] before anything is written.

const MAX_TEXT = 100000;

// Common key and token shapes. Over-matching is fine here: a dataset with a
// redacted string is better than one that leaks a key.
const SECRET_PATTERNS = [
  /\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,}/g, // Anthropic / OpenAI
  /\bgh[pousr]_[A-Za-z0-9]{30,}/g, /\bgithub_pat_[A-Za-z0-9_]{40,}/g, // GitHub
  /\bxox[abprs]-[A-Za-z0-9-]{10,}/g, /\bxapp-[A-Za-z0-9-]{10,}/g, // Slack
  /\bAKIA[0-9A-Z]{16}\b/g, // AWS access key id
  /\bAIza[0-9A-Za-z_-]{35}\b/g, // Google API key
  /\bglpat-[A-Za-z0-9_-]{20,}/g, // GitLab
  /\b(?:npm|pypi)-[A-Za-z0-9_-]{30,}/g,
  /-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----/g,
  /\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}/g, // JWTs
  /\b((?:api[_-]?key|secret|token|password|passwd)["']?\s*[:=]\s*["']?)[^\s"',]{8,}/gi,
];
function redact(text) {
  let out = String(text ?? '');
  for (const re of SECRET_PATTERNS) out = out.replace(re, (m, prefix) => (typeof prefix === 'string' && re.source.startsWith('\\b((?:api') ? `${prefix}[REDACTED]` : '[REDACTED]'));
  return out.length > MAX_TEXT ? `${out.slice(0, MAX_TEXT)}\n…[truncated]` : out;
}
const flat = value => typeof value === 'string' ? value : Array.isArray(value) ? value.map(v => (typeof v === 'string' ? v : v?.text ?? (v?.type === 'image' ? '[image]' : JSON.stringify(v)))).join('\n') : value == null ? '' : JSON.stringify(value);
const internal = text => /^<(command-name|local-command-stdout|command-message|system-reminder)/.test(String(text).trim());

// Claude Code transcript lines (one JSON object per line) → OpenAI-style messages.
function claudeMessages(lines) {
  const messages = [];
  let model = '';
  for (const m of lines) {
    if (!m || m.isSidechain || m.isMeta) continue;
    const content = m.message?.content;
    if (m.type === 'user') {
      if (typeof content === 'string') { if (content.trim() && !internal(content)) messages.push({role: 'user', content: redact(content)}); continue; }
      const text = [];
      for (const b of Array.isArray(content) ? content : []) {
        if (b.type === 'tool_result') messages.push({role: 'tool', tool_call_id: String(b.tool_use_id || ''), content: redact(flat(b.content)), ...(b.is_error ? {is_error: true} : {})});
        else if (b.type === 'text' && b.text.trim() && !internal(b.text)) text.push(b.text);
        else if (b.type === 'image') text.push('[image]');
      }
      if (text.length) messages.push({role: 'user', content: redact(text.join('\n'))});
    } else if (m.type === 'assistant') {
      model = m.message?.model || model;
      const text = [], calls = [];
      for (const b of Array.isArray(content) ? content : []) {
        if (b.type === 'text' && b.text.trim()) text.push(b.text);
        else if (b.type === 'tool_use') calls.push({id: String(b.id || ''), type: 'function', function: {name: String(b.name || 'tool'), arguments: redact(JSON.stringify(b.input ?? {}))}});
      }
      if (!text.length && !calls.length) continue;
      // Claude Code writes one line per content block; merge consecutive assistant lines into one message.
      const last = messages[messages.length - 1];
      if (last?.role === 'assistant') {
        if (text.length) last.content = [last.content, redact(text.join('\n'))].filter(Boolean).join('\n');
        if (calls.length) last.tool_calls = [...(last.tool_calls || []), ...calls];
      } else messages.push({role: 'assistant', content: redact(text.join('\n')), ...(calls.length ? {tool_calls: calls} : {})});
    }
  }
  return {messages, model};
}

// A Codex thread (thread/read with turns) → OpenAI-style messages.
function codexMessages(thread) {
  const messages = [];
  for (const turn of thread?.turns || []) for (const item of turn.items || []) {
    const call = (name, args, output, failed) => {
      const id = String(item.id || `call_${messages.length}`);
      const last = messages[messages.length - 1];
      const entry = {id, type: 'function', function: {name, arguments: redact(JSON.stringify(args))}};
      if (last?.role === 'assistant') (last.tool_calls ||= []).push(entry);
      else messages.push({role: 'assistant', content: '', tool_calls: [entry]});
      messages.push({role: 'tool', tool_call_id: id, content: redact(output), ...(failed ? {is_error: true} : {})});
    };
    switch (item.type) {
      case 'userMessage': { const text = (item.content || []).filter(c => c.type === 'text').map(c => c.text).join('\n'); if (text.trim()) messages.push({role: 'user', content: redact(text)}); break; }
      case 'agentMessage': if (item.text?.trim()) messages.push({role: 'assistant', content: redact(item.text)}); break;
      case 'commandExecution': call('shell', {command: [].concat(item.command || []).join(' ')}, String(item.aggregatedOutput || ''), !!item.exitCode); break;
      case 'fileChange': call('apply_patch', {files: (item.changes || []).map(c => c.path).filter(Boolean)}, String(item.status || 'completed'), item.status === 'failed'); break;
      case 'mcpToolCall': call(`${item.server || 'mcp'}.${item.tool || 'tool'}`, item.arguments ?? {}, flat(item.error ?? item.result), !!item.error); break;
      default: break;
    }
  }
  return {messages, model: thread?.model || ''};
}

// One record per conversation.
function toRecord(format, {messages, model}, meta) {
  if (format === 'sharegpt') {
    const from = {user: 'human', assistant: 'gpt', tool: 'observation'};
    const conversations = [];
    for (const m of messages) {
      if (m.role === 'assistant' && m.content) conversations.push({from: 'gpt', value: m.content});
      for (const c of m.tool_calls || []) conversations.push({from: 'function_call', value: JSON.stringify({name: c.function.name, arguments: c.function.arguments})});
      if (m.role !== 'assistant') conversations.push({from: from[m.role] || m.role, value: m.content});
    }
    return {conversations, ...meta, ...(model ? {model} : {})};
  }
  return {messages, ...meta, ...(model ? {model} : {})};
}
// Keep conversations that have at least one user message and one assistant reply.
const usable = conv => conv.messages.some(m => m.role === 'user') && conv.messages.some(m => m.role === 'assistant');

module.exports = {redact, claudeMessages, codexMessages, toRecord, usable, SECRET_PATTERNS};
