#!/usr/bin/env node
// Frontend extractor for the Overkill feature map (desktop/, tui/, internal/web/static/, ide/vscode/, website/).
//
// Dependency-free (node built-ins only). Reads the source with a small hand-written
// tokenizer (strings, comments, template literals with nested ${}, regex literals and
// TSX/JSX are tokenized properly, so nothing inside them is mistaken for code), then
// runs pattern passes over the token stream. No LLM, no timestamps, every map that is
// iterated is either insertion-ordered from a sorted file list or sorted explicitly,
// and the final nodes/edges are sorted and de-duplicated. Same commit -> same bytes.
//
// Usage: node tools/featuremap/jsextract.mjs [--root <repo>] [--out docs/featuremap/raw] [--scip <file.scip>]
// Writes <out>/desktop.json, <out>/tui.json, <out>/web.json, <out>/ide.json, <out>/website.json, <out>/frontend-stats.json
// --scip also writes a SCIP index of the definitions and resolved references (see emitScip below).
//
// Edge conventions (see docs in the stats file "conventions" block):
//   ui -binds-> jsfunc            element wired to a handler (addEventListener, on*, JSX on*, keys)
//   jsfunc -renders-> ui          code that creates, looks up or updates the element
//   jsfunc -invokes-> preload     renderer calls window.overkill.x.y(...)
//   preload -invokes-> ipc        preload API forwards to ipcRenderer.invoke('channel')
//   ipc -handles-> jsfunc         main-process handler registered for the channel
//   jsfunc -invokes-> rpc|http|cli|slash|tool   (-launches-> cli for long-lived spawn/fork children)
//   slash -registers-> jsfunc     command-table handler; http -registers-> jsfunc for local servers
//   jsfunc -emits/listens-> event|ipc
//   jsfunc -writes_cfg-> cfg      TOML template keys, config.update patches, settings tables
//   jsfunc -uses-> jsfunc|cfg|slash   calls, function references, table references
//   x -contains-> y               module/def nesting, UI nesting (html, Ink component tree)
'use strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ARGV = process.argv.slice(2);
const argVal = (name, def) => { const i = ARGV.indexOf(name); return i >= 0 && ARGV[i + 1] ? ARGV[i + 1] : def; };
const ROOT = path.resolve(argVal('--root', path.join(HERE, '..', '..')));
const OUT = path.resolve(ROOT, argVal('--out', 'docs/featuremap/raw'));

const cmp = (a, b) => (a < b ? -1 : a > b ? 1 : 0);
const toPosix = p => p.split(path.sep).join('/');

// ---------------------------------------------------------------- file discovery
function walk(dirRel, exts, out = []) {
  const abs = path.join(ROOT, dirRel);
  let entries;
  try { entries = fs.readdirSync(abs, { withFileTypes: true }); } catch { return out; }
  entries.sort((a, b) => cmp(a.name, b.name));
  for (const e of entries) {
    if (e.name === 'node_modules' || e.name === 'dist' || e.name.startsWith('.')) continue;
    const rel = dirRel ? `${dirRel}/${e.name}` : e.name;
    if (e.isDirectory()) walk(rel, exts, out);
    else if (exts.some(x => e.name.endsWith(x)) && !e.name.endsWith('.d.ts') && !/\.test\.[cm]?[jt]sx?$/.test(e.name)) out.push(rel);
  }
  return out;
}

// ---------------------------------------------------------------- tokenizer
const PUNCTS = ['>>>=', '...', '===', '!==', '**=', '<<=', '>>=', '&&=', '||=', '??=', '>>>', '=>', '==', '!=', '<=', '>=', '&&', '||', '??', '?.', '++', '--', '+=', '-=', '*=', '/=', '%=', '&=', '|=', '^=', '**', '<<', '>>'];
const KW_EXPR = new Set(['return', 'typeof', 'instanceof', 'in', 'of', 'new', 'delete', 'void', 'throw', 'case', 'do', 'else', 'yield', 'await', 'extends', 'export', 'default']);
const isIdStart = c => /[A-Za-z_$\u0080-￿]/.test(c);
const isIdPart = c => /[A-Za-z0-9_$\u0080-￿]/.test(c);
const isWs = c => c === ' ' || c === '\t' || c === '\r' || c === '\f' || c === '\v' || c === '﻿' || c === ' ' || c === ' ' || c === ' ';

function lex(src, jsx) {
  const toks = [];
  const n = src.length;
  let i = 0, line = 1;
  if (src.startsWith('#!')) { while (i < n && src[i] !== '\n') i++; }
  const push = (t, v, ln, extra) => { const tok = { t, v, line: ln }; if (extra) Object.assign(tok, extra); toks.push(tok); return tok; };
  const prev = () => toks[toks.length - 1];
  const exprAllowed = () => {
    const p = prev();
    if (!p) return true;
    switch (p.t) {
      case 'num': case 'str': case 're': case 'tplend': case 'jsxclose': case 'jsxselfclose': return false;
      case 'id': return KW_EXPR.has(p.v);
      case 'p': return !(p.v === ')' || p.v === ']' || p.v === '}' || p.v === '++' || p.v === '--');
      default: return true;
    }
  };
  function readEscape() {
    const c = src[i + 1]; i += 2;
    switch (c) {
      case 'n': return '\n'; case 't': return '\t'; case 'r': return '\r'; case 'b': return '\b';
      case 'f': return '\f'; case 'v': return '\v'; case '0': return '\0';
      case 'x': { const h = src.substr(i, 2); i += 2; return String.fromCharCode(parseInt(h, 16) || 0); }
      case 'u': {
        if (src[i] === '{') { const e = src.indexOf('}', i); const h = src.slice(i + 1, e < 0 ? i + 1 : e); i = e < 0 ? i + 1 : e + 1; try { return String.fromCodePoint(parseInt(h, 16) || 0); } catch { return ''; } }
        const h = src.substr(i, 4); i += 4; return String.fromCharCode(parseInt(h, 16) || 0);
      }
      case '\r': if (src[i] === '\n') i++; line++; return '';
      case '\n': line++; return '';
      case undefined: return '';
      default: return c;
    }
  }
  function readString(q) {
    const ln = line; let out = ''; i++;
    while (i < n) {
      const c = src[i];
      if (c === '\\') { out += readEscape(); continue; }
      if (c === q) { i++; break; }
      if (c === '\n') break;
      out += c; i++;
    }
    push('str', out, ln);
  }
  function readTemplate() {
    const ln = line; i++;
    const quasis = []; const exprs = []; let cur = ''; let startTok = null;
    while (i < n) {
      const c = src[i];
      if (c === '\\') { cur += readEscape(); continue; }
      if (c === '`') { i++; break; }
      if (c === '$' && src[i + 1] === '{') {
        quasis.push(cur); cur = '';
        if (!startTok) startTok = push('tplstart', '', ln);
        else push('tplmid', '', line);
        i += 2;
        const es = toks.length;
        readJS(true);
        exprs.push([es, toks.length]);
        if (src[i] === '}') i++;
        continue;
      }
      if (c === '\n') line++;
      cur += c; i++;
    }
    quasis.push(cur);
    if (!startTok) { push('str', quasis[0], ln, { tplNoSub: true }); return; }
    const tpl = { quasis, exprs, line: ln };
    startTok.tpl = tpl;
    push('tplend', '', line, { tpl });
  }
  function readRegex() {
    const ln = line; const s = i; i++; let inClass = false;
    while (i < n) {
      const c = src[i];
      if (c === '\\') { i += 2; continue; }
      if (c === '\n') break;
      if (inClass) { if (c === ']') inClass = false; }
      else if (c === '[') inClass = true;
      else if (c === '/') { i++; break; }
      i++;
    }
    while (i < n && /[a-z]/i.test(src[i])) i++;
    push('re', src.slice(s, i), ln);
  }
  function skipWsNl() { while (i < n && (isWs(src[i]) || src[i] === '\n')) { if (src[i] === '\n') line++; i++; } }
  function jsxExprContainer() { push('p', '{', line); i++; readJS(true); push('p', '}', line); if (src[i] === '}') i++; }
  function readJSXElement() {
    const ln = line; i++;
    skipWsNl();
    if (src[i] === '>') { i++; push('jsxopen', '', ln); push('jsxgt', '', ln); readJSXChildren(); return; }
    let s = i; while (i < n && /[A-Za-z0-9_$.:\-]/.test(src[i])) i++;
    const name = src.slice(s, i);
    push('jsxopen', name, ln);
    for (;;) {
      skipWsNl();
      if (i >= n) return;
      if (src[i] === '/' && src[i + 1] === '>') { i += 2; push('jsxselfclose', name, line); return; }
      if (src[i] === '>') { i++; push('jsxgt', name, line); readJSXChildren(); return; }
      if (src[i] === '{') { jsxExprContainer(); continue; }
      s = i; while (i < n && /[A-Za-z0-9_$:\-]/.test(src[i])) i++;
      if (i === s) { i++; continue; }
      push('jsxattr', src.slice(s, i), line);
      skipWsNl();
      if (src[i] === '=') {
        i++; skipWsNl();
        if (src[i] === '"' || src[i] === "'") {
          const q = src[i]; const l2 = line; i++; s = i;
          while (i < n && src[i] !== q) { if (src[i] === '\n') line++; i++; }
          push('str', src.slice(s, i), l2); i++;
        } else if (src[i] === '{') jsxExprContainer();
        else if (src[i] === '<') readJSXElement();
      }
    }
  }
  function readJSXChildren() {
    for (;;) {
      if (i >= n) return;
      if (src[i] === '<' && src[i + 1] === '/') {
        i += 2; const s = i; while (i < n && src[i] !== '>') i++;
        push('jsxclose', src.slice(s, i).trim(), line); i++; return;
      }
      if (src[i] === '<') { readJSXElement(); continue; }
      if (src[i] === '{') { jsxExprContainer(); continue; }
      const s = i, l2 = line;
      while (i < n && src[i] !== '<' && src[i] !== '{') { if (src[i] === '\n') line++; i++; }
      const text = src.slice(s, i).replace(/\s+/g, ' ').trim();
      if (text) push('jsxtext', text, l2);
    }
  }
  function readJS(stopAtBrace) {
    let depth = 0;
    while (i < n) {
      const c = src[i];
      if (c === '\n') { line++; i++; continue; }
      if (isWs(c)) { i++; continue; }
      if (c === '/' && src[i + 1] === '/') { while (i < n && src[i] !== '\n') i++; continue; }
      if (c === '/' && src[i + 1] === '*') {
        const e = src.indexOf('*/', i + 2); const end = e < 0 ? n : e + 2;
        for (let k = i; k < end; k++) if (src[k] === '\n') line++;
        i = end; continue;
      }
      if (c === '"' || c === "'") { readString(c); continue; }
      if (c === '`') { readTemplate(); continue; }
      if (isIdStart(c) || (c === '#' && isIdStart(src[i + 1] || ''))) {
        const s = i; i++; while (i < n && isIdPart(src[i])) i++;
        push('id', src.slice(s, i), line, { s }); continue;
      }
      if (/[0-9]/.test(c) || (c === '.' && /[0-9]/.test(src[i + 1] || ''))) {
        const s = i; i++;
        while (i < n && /[0-9A-Za-z_.]/.test(src[i])) { if ((src[i] === 'e' || src[i] === 'E') && (src[i + 1] === '+' || src[i + 1] === '-') && !/^0[xX]/.test(src.slice(s, i))) i++; i++; }
        push('num', src.slice(s, i), line); continue;
      }
      if (c === '/' && exprAllowed()) { readRegex(); continue; }
      if (c === '<' && jsx && exprAllowed() && /[A-Za-z>]/.test(src[i + 1] || '')) { readJSXElement(); continue; }
      if (c === '{') { depth++; push('p', '{', line); i++; continue; }
      if (c === '}') { if (depth === 0 && stopAtBrace) return; depth--; push('p', '}', line); i++; continue; }
      let m = null;
      for (const p of PUNCTS) if (src.startsWith(p, i)) { m = p; break; }
      if (m === '?.' && /[0-9]/.test(src[i + 2] || '')) m = null;
      if (!m) m = c;
      push('p', m, line); i += m.length;
    }
  }
  readJS(false);
  // bracket matching: ( [ { and template start/end
  const st = [];
  for (let k = 0; k < toks.length; k++) {
    const t = toks[k];
    if ((t.t === 'p' && (t.v === '(' || t.v === '[' || t.v === '{')) || t.t === 'tplstart') st.push(k);
    else if ((t.t === 'p' && (t.v === ')' || t.v === ']' || t.v === '}')) || t.t === 'tplend') {
      const o = st.pop();
      if (o !== undefined) { toks[o].m = k; toks[k].m = o; }
    }
  }
  return toks;
}

// ---------------------------------------------------------------- constants
const KEYWORDS = new Set(['if', 'for', 'while', 'switch', 'catch', 'function', 'return', 'typeof', 'new', 'await', 'yield', 'super', 'import', 'delete', 'void', 'in', 'of', 'instanceof', 'class', 'const', 'let', 'var', 'case', 'default', 'do', 'else', 'try', 'finally', 'throw', 'break', 'continue', 'with', 'async', 'as', 'satisfies', 'keyof', 'infer', 'is', 'declare', 'namespace', 'type', 'interface', 'enum', 'this', 'null', 'undefined', 'true', 'false', 'export', 'extends', 'implements', 'static', 'get', 'set', 'from', 'debugger']);
const BUILTINS = new Set(['require', 'setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'setImmediate', 'clearImmediate', 'queueMicrotask', 'structuredClone', 'parseInt', 'parseFloat', 'isNaN', 'isFinite', 'encodeURIComponent', 'decodeURIComponent', 'encodeURI', 'decodeURI', 'String', 'Number', 'Boolean', 'Object', 'Array', 'Symbol', 'BigInt', 'Date', 'RegExp', 'Error', 'TypeError', 'RangeError', 'SyntaxError', 'Promise', 'Map', 'Set', 'WeakMap', 'WeakSet', 'WeakRef', 'JSON', 'Math', 'fetch', 'URL', 'URLSearchParams', 'AbortController', 'AbortSignal', 'TextEncoder', 'TextDecoder', 'Buffer', 'atob', 'btoa', 'alert', 'confirm', 'prompt', 'requestAnimationFrame', 'cancelAnimationFrame', 'requestIdleCallback', 'getComputedStyle', 'Blob', 'File', 'FileReader', 'Image', 'Event', 'CustomEvent', 'KeyboardEvent', 'MouseEvent', 'MutationObserver', 'ResizeObserver', 'IntersectionObserver', 'Intl', 'Proxy', 'Reflect', 'console', 'process', 'eval', 'Function', 'EventSource', 'WebSocket', 'Uint8Array', 'Int32Array', 'Float32Array', 'ArrayBuffer', 'DataView', 'DOMParser', 'XMLSerializer', 'FormData', 'Headers', 'Request', 'Response', 'Worker', 'crypto', 'performance', 'navigator', 'location', 'history', 'document', 'window', 'globalThis', 'self', 'module', 'exports', 'Notification', 'matchMedia', 'scrollTo', 'open', 'close', 'print', 'Element', 'HTMLElement', 'Node', 'NodeFilter', 'DocumentFragment', 'AggregateError', 'escape', 'unescape']);
const BUILTIN_METHODS = new Set(['push', 'pop', 'shift', 'unshift', 'slice', 'splice', 'map', 'filter', 'find', 'findIndex', 'findLast', 'some', 'every', 'reduce', 'forEach', 'includes', 'indexOf', 'lastIndexOf', 'join', 'concat', 'sort', 'reverse', 'flat', 'flatMap', 'fill', 'at', 'keys', 'values', 'entries', 'get', 'set', 'has', 'delete', 'add', 'clear', 'exec', 'test', 'match', 'matchAll', 'replace', 'replaceAll', 'split', 'trim', 'trimEnd', 'trimStart', 'padStart', 'padEnd', 'startsWith', 'endsWith', 'toLowerCase', 'toUpperCase', 'charAt', 'charCodeAt', 'codePointAt', 'normalize', 'repeat', 'substring', 'substr', 'localeCompare', 'toString', 'toFixed', 'toISOString', 'toLocaleString', 'getTime', 'valueOf', 'then', 'catch', 'finally', 'resolve', 'reject', 'emit', 'on', 'off', 'once', 'removeListener', 'removeAllListeners', 'listeners', 'close', 'write', 'end', 'kill', 'destroy', 'pipe', 'unref', 'ref', 'focus', 'blur', 'click', 'append', 'prepend', 'appendChild', 'removeChild', 'replaceChildren', 'replaceWith', 'insertBefore', 'setAttribute', 'getAttribute', 'removeAttribute', 'toggleAttribute', 'hasAttribute', 'contains', 'toggle', 'scrollIntoView', 'scrollTo', 'select', 'showModal', 'preventDefault', 'stopPropagation', 'abort', 'json', 'text', 'arrayBuffer', 'bind', 'call', 'apply', 'assign', 'freeze', 'stringify', 'parse', 'now', 'max', 'min', 'floor', 'ceil', 'round', 'abs', 'random', 'isArray', 'from', 'of', 'fromEntries', 'hasOwn', 'readFile', 'writeFile', 'mkdir', 'stat', 'rm', 'unlink', 'readdir', 'access', 'rename', 'copyFile', 'existsSync', 'readFileSync', 'writeFileSync', 'mkdirSync', 'statSync', 'dirname', 'basename', 'extname', 'relative', 'isAbsolute', 'log', 'warn', 'error', 'info', 'debug', 'trace', 'digest', 'update', 'randomUUID', 'createHash', 'createHmac', 'randomBytes', 'timingSafeEqual', 'encode', 'decode', 'subarray', 'toJSON', 'isFile', 'isDirectory', 'cancel', 'next', 'return', 'throw', 'item', 'setHeader', 'writeHead', 'getReader', 'read', 'releaseLock', 'getContext', 'measureText', 'fillText', 'fillRect', 'drawImage', 'getBoundingClientRect', 'requestSubmit', 'reset', 'checkValidity', 'reportValidity', 'setSelectionRange', 'closest', 'matches', 'querySelector', 'querySelectorAll', 'getElementById', 'createElement', 'createElementNS', 'createTextNode', 'addEventListener', 'removeEventListener', 'dispatchEvent', 'postMessage', 'terminate', 'observe', 'disconnect', 'unobserve', 'deref', 'race', 'all', 'allSettled', 'any', 'useState', 'useEffect', 'useRef', 'useMemo', 'useCallback']);
const RPC_RE = /^[a-z][a-z0-9_]*(\.[a-z0-9_]+)+$/;
const CFG_RE = /^[a-z][a-z0-9_]*(\.[a-z0-9_]+)+$/;
const FUNCISH = new Set(['function', 'arrow', 'method', 'synthetic']);
const LABEL_KEYS = ['id', 'name', 'command', 'key', 'title', 'label'];
// receivers whose `.type` is an event/message discriminant (stream events, IPC payloads, protocol frames).
// Anything else (markdown nodes, settings rows, workflow steps, runtime kinds) is not treated as an event.
const EVENT_RECV = new Set(['event', 'e', 'ev', 'evt', 'msg', 'm', 'message', 'data', 'payload', 'update', 'frame', 'notification', 'item', 'it', 'entry', 'value', 'chunk', 'delta', 'raw', 'parsed', 'json', 'packet', 'obj', 'line', 'note', 'record']);
const TUI_SPECIAL = { return: 'Enter', escape: 'Escape', tab: 'Tab', upArrow: 'Up', downArrow: 'Down', leftArrow: 'Left', rightArrow: 'Right', pageUp: 'PageUp', pageDown: 'PageDown', backspace: 'Backspace', delete: 'Delete', home: 'Home', end: 'End' };
const TUI_MODS = { ctrl: 'Ctrl', meta: 'Meta', shift: 'Shift' };
const DOM_MODS = { ctrlKey: 'Ctrl', metaKey: 'Meta', altKey: 'Alt', shiftKey: 'Shift' };
const MOD_ORDER = ['Ctrl', 'Meta', 'Alt', 'Shift'];
const INK_BUILTIN = new Set(['Box', 'Text', 'Newline', 'Spacer', 'Static', 'Transform', 'Fragment', 'React.Fragment']);

// ---------------------------------------------------------------- graph store
class Graph {
  constructor(source) { this.source = source; this.nodes = new Map(); this.edges = new Map(); }
  node(id, kind, name, file, line, props) {
    let n = this.nodes.get(id);
    if (!n) { n = { id, kind, name: name ?? id, file: file ?? '', line: line ?? 0 }; this.nodes.set(id, n); }
    else if (file && (!n.file || (cmp(file, n.file) < 0 && n.weak)) ) { n.file = file; n.line = line ?? 0; }
    if (props) for (const k of Object.keys(props)) {
      const v = props[k];
      if (v === undefined || v === null) continue;
      if (Array.isArray(v)) { const cur = Array.isArray(n[k]) ? n[k] : []; n[k] = [...new Set([...cur, ...v])].sort(cmp); }
      else if (n[k] === undefined || (k === 'declared' && v === true) || (k === 'registered' && v === true)) n[k] = v;
    }
    return n;
  }
  edge(from, to, kind, file, line) {
    if (!from || !to) return;
    const key = `${from}\u0000${to}\u0000${kind}\u0000${file}\u0000${line}`;
    if (!this.edges.has(key)) this.edges.set(key, { from, to, kind, file, line });
  }
  toJSON() {
    const nodes = [...this.nodes.values()].map(n => {
      const o = { id: n.id, kind: n.kind, name: n.name, file: n.file, line: n.line };
      for (const k of Object.keys(n).sort(cmp)) if (!(k in o) && k !== 'weak') o[k] = n[k];
      return o;
    }).sort((a, b) => cmp(a.id, b.id));
    const edges = [...this.edges.values()].sort((a, b) => cmp(a.from, b.from) || cmp(a.to, b.to) || cmp(a.kind, b.kind) || cmp(a.file, b.file) || a.line - b.line);
    return { source: this.source, nodes, edges };
  }
}

const STATS = {
  callSites: 0, resolvedCalls: 0, builtinCalls: 0, externalCalls: 0, unresolvedBare: 0, unresolvedBareLocal: 0, unresolvedMember: 0, memberUnknownExternal: 0,
  dynamicReceiverCalls: 0, rpcDynamic: 0, ipcDynamic: 0, cfgDynamic: 0, uiDynamicSelectors: 0, preloadUndeclared: 0, ipcUnregistered: 0,
  nonBackendRpcLike: 0, lexedFiles: 0, tokens: 0,
};

// ---------------------------------------------------------------- per-file analysis
class FileCtx {
  constructor(rel, src, surface) {
    this.rel = rel; this.src = src; this.surface = surface;
    this.ext = path.extname(rel);
    this.isTS = this.ext === '.ts' || this.ext === '.tsx';
    this.toks = lex(src, this.ext === '.tsx' || this.ext === '.jsx');
    STATS.lexedFiles++; STATS.tokens += this.toks.length;
    this.defs = [];
    this.defAt = new Map();            // value-start token -> def
    this.claimed = new Set();          // 'function'/'class' keyword / '{' indices already parsed
    this.declNames = new Set();        // token indices that are declaration names
    this.imports = new Map();          // binding -> {mod, name}
    this.aliases = new Map();          // name -> [{type, chain, idx, args}]
    this.constStr = new Map();         // name -> [{v, idx}]
    this.tplConst = new Map();         // name -> [{idx}]  (template literal consts)
    this.exports = new Map();          // name -> desc
    this.exportsObj = null; this.exportsIdent = null; this.exportsDefault = null;
    this.globals = new Map();          // overkillX -> desc  (renderer UMD globals)
    this.typeRanges = [];              // [start, end] TS type-only ranges
    this.loops = [];                   // {start, end, tuples}
    this.synthAt = new Map();          // inline function start -> synthetic def
    this.localNames = new Set();       // declared local/param/pattern names (classifies unresolved calls)
    this.isMainProcess = surface === 'desktop' && this.ext === '.cjs';
    this.isRenderer = false; this.isPreload = false;
    this.moduleDef = { kind: 'module', local: '<module>', start: 0, end: this.toks.length, line: 1, file: rel, owner: null, qual: '<module>', id: `js:${rel}#<module>` };
  }
}

const FILES = new Map();          // rel -> FileCtx
const GLOBALS = new Map();        // overkillX -> {file, desc}
const PRELOAD_GLOBALS = new Set();
const PRELOAD_PATHS = new Map();  // path -> {file, line}
const REGISTERED_IPC = new Map(); // channel -> {file, line}
const PROJECT_MEMBER_NAMES = new Set();
const WEAK_EVENTS = [];          // bare `type === 'x'` sites, kept only if event:x exists from stronger evidence

// ---- token helpers bound per file
function helpers(F) {
  const T = F.toks; const n = T.length;
  const isP = (i, v) => i >= 0 && i < n && T[i].t === 'p' && T[i].v === v;
  const isId = (i, v) => i >= 0 && i < n && T[i].t === 'id' && (v === undefined || T[i].v === v);
  function skipAngle(k) {
    if (!isP(k, '<')) return k;
    let depth = 0; const lim = Math.min(n, k + 300);
    for (let j = k; j < lim; j++) {
      const t = T[j];
      if (t.t === 'p') {
        if (t.v === '<') depth++;
        else if (t.v === '>') depth--;
        else if (t.v === '>>') depth -= 2;
        else if (t.v === '>>>') depth -= 3;
        else if (t.v === '(' || t.v === '[' || t.v === '{') { if (t.m == null) return -1; j = t.m; continue; }
        else if (t.v === ';' || t.v === ')' || t.v === ']' || t.v === '}' || t.v === '=>' && depth <= 0) return -1;
        if (depth <= 0) return j + 1;
      } else if (t.t === 'tplstart') { j = t.m; }
    }
    return -1;
  }
  function skipType(k, stops) {
    while (k < n) {
      const t = T[k];
      if (t.t === 'p') {
        if (stops.has(t.v)) return k;
        if (t.v === '(' || t.v === '[' || t.v === '{') { if (t.m == null) return k; k = t.m + 1; continue; }
        if (t.v === ')' || t.v === ']' || t.v === '}') return k;
        if (t.v === '<') { const e = skipAngle(k); if (e < 0) return k; k = e; continue; }
      }
      if (t.t === 'tplstart') { k = t.m + 1; continue; }
      if (t.t === 'id' && stops.has(t.v)) return k;
      k++;
    }
    return k;
  }
  function skipReturnType(k) {
    while (k < n) {
      const t = T[k];
      if (t.t === 'p') {
        if (t.v === '{') { if (t.m != null && isP(t.m + 1, '{')) { k = t.m + 1; continue; } return k; }
        if (t.v === '(' || t.v === '[') { if (t.m == null) return k; k = t.m + 1; continue; }
        if (t.v === '<') { const e = skipAngle(k); if (e < 0) return k; k = e; continue; }
        if (t.v === ';' || t.v === ')' || t.v === ']' || t.v === '}' || t.v === ',' || t.v === '=') return k;
      }
      k++;
    }
    return k;
  }
  function asiBreak(a, b) {
    const pa = T[a], pb = T[b];
    if (pa.t === 'p' && !(pa.v === ')' || pa.v === ']' || pa.v === '}' || pa.v === '++' || pa.v === '--')) return false;
    if (pa.t === 'id' && (pa.v === 'new' || pa.v === 'typeof' || pa.v === 'await' || pa.v === 'in' || pa.v === 'of' || pa.v === 'instanceof' || pa.v === 'void' || pa.v === 'delete' || pa.v === 'yield' || pa.v === 'as')) return false;
    if (pa.t === 'tplmid' || pa.t === 'tplstart') return false;
    if (pb.t === 'p' && !(pb.v === '{' || pb.v === '++' || pb.v === '--' || pb.v === '!' || pb.v === '~')) return false;
    if (pb.t === 'id' && (pb.v === 'in' || pb.v === 'of' || pb.v === 'instanceof' || pb.v === 'as' || pb.v === 'satisfies')) return false;
    if (pb.t === 'tplmid' || pb.t === 'tplend') return false;
    return true;
  }
  function scanExprEnd(i) {
    let k = i, last = i;
    while (k < n) {
      const t = T[k];
      if (t.t === 'p') {
        if (t.v === ',' || t.v === ';') return k === i ? i : last;
        if (t.v === ')' || t.v === ']' || t.v === '}') return k === i ? i : last;
        if (t.v === '(' || t.v === '[' || t.v === '{') {
          if (k > i && t.line > T[last].line && asiBreak(last, k)) return last;
          if (t.m == null) return last; last = t.m; k = t.m + 1; continue;
        }
      }
      if (t.t === 'tplmid' || t.t === 'tplend') return k === i ? i : last;
      if (k > i && t.line > T[last].line && asiBreak(last, k)) return last;
      if (t.t === 'tplstart') { last = t.m; k = t.m + 1; continue; }
      last = k; k++;
    }
    return last;
  }
  const endsExprAt = k => {
    if (k >= n) return true;
    const t = T[k];
    if (t.t === 'p' && (t.v === ',' || t.v === ';' || t.v === ')' || t.v === ']' || t.v === '}')) return true;
    if (t.t === 'tplmid' || t.t === 'tplend') return true;
    return k > 0 && t.line > T[k - 1].line && asiBreak(k - 1, k);
  };
  function isArrowAt(k) {
    if (isId(k, 'async') && T[k + 1] && T[k + 1].line === T[k].line && (isId(k + 1) || isP(k + 1, '('))) k++;
    if (isP(k, '<') && F.isTS) { const e = skipAngle(k); if (e < 0) return false; k = e; }
    if (isId(k) && !KEYWORDS.has(T[k].v)) return isP(k + 1, '=>');
    if (isP(k, '(')) {
      const m = T[k].m; if (m == null) return false;
      if (isP(m + 1, '=>')) return true;
      if (isP(m + 1, ':') && F.isTS) { const e = skipType(m + 2, new Set(['=>', ';', ',', '='])); return isP(e, '=>'); }
    }
    return false;
  }
  function splitArgs(open) {
    const close = T[open].m; const out = [];
    if (close == null || close === open + 1) return out;
    let s = open + 1;
    for (let k = open + 1; k < close; k++) {
      const t = T[k];
      if ((t.t === 'p' && (t.v === '(' || t.v === '[' || t.v === '{')) || t.t === 'tplstart') { if (t.m != null) k = t.m; continue; }
      if (t.t === 'p' && t.v === ',') { if (k > s) out.push([s, k - 1]); s = k + 1; }
    }
    if (s < close) out.push([s, close - 1]);
    return out;
  }
  // chain of identifiers ending at token i (an id): a.b?.c -> ['a','b','c']
  function chainBack(i) {
    const segs = [T[i].v]; let k = i - 1;
    for (;;) {
      if (isP(k, '!') && (isId(k - 1) || isP(k - 1, ')') || isP(k - 1, ']'))) k--;
      if (!(isP(k, '.') || isP(k, '?.'))) break;
      k--;
      if (isP(k, '!')) k--;
      if (isId(k)) { segs.unshift(T[k].v); k--; continue; }
      if (isP(k, ')') || isP(k, ']')) return { segs, dynamic: true, recvClose: k, start: k + 1 };
      return { segs, dynamic: true, start: k + 1 };
    }
    return { segs, start: k + 1 };
  }
  function callOpenAfter(i) {
    if (isP(i + 1, '(')) return i + 1;
    if (isP(i + 1, '?.') && isP(i + 2, '(')) return i + 2;
    if (F.isTS && isP(i + 1, '<')) { const e = skipAngle(i + 1); if (e > 0 && isP(e, '(')) return e; }
    return -1;
  }
  function pureChain(a, b) { // tokens a..b form a.b.c chain?
    const segs = [];
    for (let k = a; k <= b; k++) {
      if ((k - a) % 2 === 0) { if (!isId(k)) return null; segs.push(T[k].v); }
      else if (!(isP(k, '.') || isP(k, '?.'))) return null;
    }
    return (b - a) % 2 === 0 ? segs : null;
  }
  function tokText(a, b) {
    let s = '';
    for (let k = a; k <= b && k < n; k++) {
      const t = T[k];
      let v;
      if (t.t === 'str') v = JSON.stringify(t.v);
      else if (t.t === 'tplstart') v = '`';
      else if (t.t === 'tplend') v = '`';
      else if (t.t === 'tplmid') v = '}${';
      else v = t.v;
      s += (s && /[\w$]$/.test(s) && /^[\w$]/.test(v) ? ' ' : '') + v;
    }
    return s.length > 120 ? s.slice(0, 117) + '...' : s;
  }
  return { T, n, isP, isId, skipAngle, skipType, skipReturnType, scanExprEnd, endsExprAt, isArrowAt, splitArgs, chainBack, callOpenAfter, pureChain, tokText };
}

// ---------------------------------------------------------------- pass 1: definitions
function pass1(F) {
  const H = helpers(F); F.H = H;
  const { T, n, isP, isId, skipAngle, skipType, skipReturnType, scanExprEnd, endsExprAt, isArrowAt } = H;

  function addDef(d) {
    d.file = F.rel;
    F.defs.push(d);
    if (d.valueStart != null && !F.defAt.has(d.valueStart)) F.defAt.set(d.valueStart, d);
    if (d.kind !== 'object' && d.kind !== 'array') PROJECT_MEMBER_NAMES.add(d.local);
    return d;
  }
  function parseFunction(j, ctx, startIdx) {
    let k = j + 1; if (isP(k, '*')) k++;
    let name = null, nameIdx = -1;
    if (isId(k) && !isP(k, '(')) { name = T[k].v; nameIdx = k; k++; }
    if (isP(k, '<')) { const e = skipAngle(k); if (e < 0) return null; k = e; }
    if (!isP(k, '(')) return null;
    const pOpen = k, pClose = T[k].m; if (pClose == null) return null;
    k = pClose + 1;
    if (isP(k, ':')) k = skipReturnType(k + 1);
    if (!isP(k, '{') || T[k].m == null) return null;
    F.claimed.add(j);
    if (nameIdx >= 0) F.declNames.add(nameIdx);
    const local = ctx.local ?? name;
    if (!local) return { anon: true, end: T[k].m };
    return addDef({ kind: 'function', local, start: startIdx, end: T[k].m, bodyStart: k, paramsStart: pOpen, paramsEnd: pClose, line: T[j].line, owner: ctx.owner ?? null, forceTop: ctx.forceTop, binding: ctx.binding ?? (!!name && !ctx.local), valueStart: startIdx, transparent: false });
  }
  function parseArrow(j, ctx, startIdx) {
    let k = j; if (isId(k, 'async')) k++;
    if (isP(k, '<')) { const e = skipAngle(k); if (e < 0) return null; k = e; }
    let pOpen, pClose;
    if (isId(k)) { pOpen = pClose = k; k++; }
    else if (isP(k, '(')) { pOpen = k; pClose = T[k].m; k = pClose + 1; }
    else return null;
    if (isP(k, ':')) k = skipType(k + 1, new Set(['=>']));
    if (!isP(k, '=>')) return null;
    k++;
    const bodyStart = k;
    const end = isP(k, '{') && T[k].m != null ? T[k].m : scanExprEnd(k);
    if (!ctx.local) return { anon: true, end, bodyStart, paramsStart: pOpen, paramsEnd: pClose };
    return addDef({ kind: 'arrow', local: ctx.local, start: startIdx, end, bodyStart, paramsStart: pOpen, paramsEnd: pClose, line: T[startIdx].line, owner: ctx.owner ?? null, forceTop: ctx.forceTop, binding: ctx.binding ?? false, valueStart: startIdx });
  }
  function parseClass(j, ctx, startIdx) {
    let k = j + 1; let name = null;
    if (isId(k) && !isId(k, 'extends') && !isId(k, 'implements')) { name = T[k].v; F.declNames.add(k); k++; }
    if (isP(k, '<')) { const e = skipAngle(k); if (e > 0) k = e; }
    let superChain = null;
    if (isId(k, 'extends')) {
      k++; const s = k;
      while (k < n && (isId(k) || isP(k, '.'))) k++;
      superChain = H.pureChain(s, k - 1);
    }
    while (k < n && !isP(k, '{')) { const t = T[k]; if (t.t === 'p' && (t.v === '(' || t.v === '[') && t.m != null) k = t.m; k++; }
    if (!isP(k, '{') || T[k].m == null) return null;
    F.claimed.add(j);
    const local = ctx.local ?? name;
    const end = T[k].m;
    if (!local) return { anon: true, end };
    const d = addDef({ kind: 'class', local, start: startIdx, end, bodyStart: k, line: T[j].line, owner: ctx.owner ?? null, forceTop: ctx.forceTop, binding: ctx.binding ?? true, members: new Map(), fieldTypes: new Map(), superChain, valueStart: startIdx });
    const MODS = new Set(['static', 'async', 'get', 'set', 'public', 'private', 'protected', 'readonly', 'override', 'abstract', 'declare', 'accessor']);
    let m = k + 1;
    while (m < end) {
      if (isP(m, ';') || isP(m, ',')) { m++; continue; }
      if (isP(m, '@')) { m++; while (isId(m) || isP(m, '.')) m++; if (isP(m, '(') && T[m].m != null) m = T[m].m + 1; continue; }
      if (isId(m, 'static') && isP(m + 1, '{') && T[m + 1].m != null) { m = T[m + 1].m + 1; continue; }
      while (isId(m) && MODS.has(T[m].v) && !(isP(m + 1, '(') || isP(m + 1, '=') || isP(m + 1, ';') || isP(m + 1, ':') || isP(m + 1, '?') || isP(m + 1, '!') || isP(m + 1, '<'))) m++;
      if (isP(m, '*')) m++;
      let key = null; const keyIdx = m;
      if (T[m] && (T[m].t === 'id' || T[m].t === 'str' || T[m].t === 'num')) { key = T[m].v; m++; }
      else if (isP(m, '[') && T[m].m != null) { m = T[m].m + 1; }
      else { m++; continue; }
      if (isP(m, '?') || isP(m, '!')) m++;
      if (isP(m, '<')) { const e = skipAngle(m); if (e > 0) m = e; }
      if (isP(m, '(') && T[m].m != null) {
        const pOpen = m, pClose = T[m].m; let b = pClose + 1;
        if (isP(b, ':')) b = skipReturnType(b + 1);
        if (isP(b, '{') && T[b].m != null) {
          if (key) { F.declNames.add(keyIdx); const md = addDef({ kind: 'method', local: key, start: keyIdx, end: T[b].m, bodyStart: b, paramsStart: pOpen, paramsEnd: pClose, line: T[keyIdx].line, owner: d, valueStart: keyIdx }); d.members.set(key, md); }
          m = T[b].m + 1;
        } else m = b + 1;
        continue;
      }
      if (isP(m, ':')) m = skipType(m + 1, new Set(['=', ';']));
      if (isP(m, '=')) {
        const r = parseValue(m + 1, { local: key, owner: d });
        if (key && r.desc?.def) d.members.set(key, r.desc.def);
        if (key && r.desc?.expr) { const nc = newCallee(r.desc.expr[0], r.desc.expr[1]); if (nc) d.fieldTypes.set(key, nc); }
        m = r.end + 1; continue;
      }
    }
    return d;
  }
  function newCallee(a, b) {
    if (!isId(a, 'new')) return null;
    let k = a + 1; const s = k;
    while (k <= b && (isId(k) || isP(k, '.'))) k++;
    return H.pureChain(s, k - 1);
  }
  function objLabel(o) {
    const end = T[o].m; const found = {};
    for (let k = o + 1; k < end; k++) {
      const t = T[k];
      if ((t.t === 'p' && (t.v === '(' || t.v === '[' || t.v === '{')) || t.t === 'tplstart') { if (t.m != null) k = t.m; continue; }
      if ((t.t === 'id' || t.t === 'str') && LABEL_KEYS.includes(t.v) && isP(k + 1, ':') && T[k + 2] && T[k + 2].t === 'str' && endsExprAt(k + 3) && (isP(k - 1, '{') || isP(k - 1, ','))) found[t.v] ??= T[k + 2].v;
    }
    for (const key of LABEL_KEYS) if (found[key]) return found[key].replace(/[\s\[\]]+/g, ' ').trim().slice(0, 60);
    return null;
  }
  function parseObject(o, ctx) {
    const end = T[o].m;
    F.claimed.add(o);
    const d = addDef({ kind: 'object', local: ctx.local ?? '{}', start: o, end, bodyStart: o, line: T[o].line, owner: ctx.owner ?? null, forceTop: ctx.forceTop, transparent: !!ctx.transparent, binding: ctx.binding ?? false, entries: [], valueStart: ctx.valueStart ?? o });
    let k = o + 1;
    while (k < end) {
      if (isP(k, ',')) { k++; continue; }
      if (isP(k, '...')) { const se = scanExprEnd(k + 1); spreadFromEntries(d, k + 1, se); k = se + 1; continue; }
      while ((isId(k, 'async') || isId(k, 'get') || isId(k, 'set') || isP(k, '*')) && !(isP(k + 1, ':') || isP(k + 1, '(') || isP(k + 1, ',') || k + 1 === end)) k++;
      let key = null; const keyIdx = k;
      const t = T[k];
      if (!t) break;
      if (t.t === 'id' || t.t === 'num' || t.t === 'str') key = t.v;
      else if (isP(k, '[') && t.m != null) { k = t.m; }
      else { k = scanExprEnd(k) + 1; continue; }
      k++;
      if (isP(k, '(') && T[k].m != null) {
        const pOpen = k, pClose = T[k].m; let b = pClose + 1;
        if (isP(b, ':')) b = skipReturnType(b + 1);
        if (isP(b, '{') && T[b].m != null && key != null) {
          F.declNames.add(keyIdx);
          const md = addDef({ kind: 'method', local: String(key), start: keyIdx, end: T[b].m, bodyStart: b, paramsStart: pOpen, paramsEnd: pClose, line: T[keyIdx].line, owner: d, valueStart: keyIdx });
          d.entries.push({ key: String(key), line: T[keyIdx].line, desc: { def: md }, keyIdx });
          k = T[b].m + 1;
        } else k = scanExprEnd(k) + 1;
        continue;
      }
      if (isP(k, ':')) {
        if (key == null) { k = scanExprEnd(k + 1) + 1; continue; }
        const r = parseValue(k + 1, { local: String(key), owner: d });
        d.entries.push({ key: String(key), line: T[keyIdx].line, desc: r.desc, keyIdx, valueStart: k + 1, valueEnd: r.end });
        k = r.end + 1; continue;
      }
      if (isP(k, ',') || k >= end) { if (key != null && t.t === 'id') d.entries.push({ key: String(key), line: T[keyIdx].line, desc: { ref: String(key), idx: keyIdx }, keyIdx, shorthand: true }); continue; }
      k = scanExprEnd(k) + 1;
    }
    return d;
  }
  // ...Object.fromEntries(['a', 'b'].map(x => [`goal${x[0].toUpperCase()}${x.slice(1)}`, fn])) inside an
  // object literal: one entry per literal, keys evaluated with evalStrings, all sharing one parsed value
  function spreadFromEntries(d, a, b) {
    if (!(isId(a, 'Object') && isP(a + 1, '.') && isId(a + 2, 'fromEntries') && isP(a + 3, '(') && T[a + 3].m === b)) return;
    const arrOpen = a + 4; if (!isP(arrOpen, '[') || T[arrOpen].m == null) return;
    const arrClose = T[arrOpen].m;
    if (!(isP(arrClose + 1, '.') && isId(arrClose + 2, 'map') && isP(arrClose + 3, '(') && T[arrClose + 3].m === b - 1)) return;
    const strs = [];
    for (let j = arrOpen + 1; j < arrClose; j++) { if (isP(j, ',')) continue; if (T[j].t !== 'str') return; strs.push({ v: T[j].v, line: T[j].line }); }
    let c = arrClose + 4, pv = null;
    if (isId(c) && isP(c + 1, '=>')) { pv = T[c].v; c += 2; } else if (isP(c, '(') && isId(c + 1) && isP(c + 2, ')') && isP(c + 3, '=>')) { pv = T[c + 1].v; c += 4; }
    if (!pv || !isP(c, '[') || T[c].m == null || T[c].m !== b - 2) return;
    let comma = -1;
    for (let j = c + 1; j < T[c].m; j++) { const t = T[j]; if ((t.t === 'p' && '([{'.includes(t.v)) || t.t === 'tplstart') { if (t.m != null) j = t.m; continue; } if (isP(j, ',')) { comma = j; break; } }
    if (comma < 0) return;
    const ka = c + 1, kb = comma - 1, va = comma + 1;
    const local = T[ka].t === 'tplstart' && T[ka].tpl ? T[ka].tpl.quasis.join('*').replace(/\*+/g, '*') : `[${pv}]`;
    const r = parseValue(va, { local, owner: d });
    for (const sv of strs) {
      const keys = evalStrings(F, ka, kb, new Map([[pv, { str: sv.v }]]));
      if (!keys || keys.length !== 1 || keys[0].includes('\u0001')) continue;
      d.entries.push({ key: keys[0], line: T[ka].line, desc: r.desc, keyIdx: ka, valueStart: va, valueEnd: r.end });
    }
  }
  function parseArray(o, ctx) {
    const end = T[o].m;
    const d = addDef({ kind: 'array', local: ctx.local ?? '[]', start: o, end, bodyStart: o, line: T[o].line, owner: ctx.owner ?? null, forceTop: ctx.forceTop, transparent: !!ctx.transparent, binding: ctx.binding ?? false, elements: [], valueStart: ctx.valueStart ?? o });
    let k = o + 1, idx = 0;
    while (k < end) {
      if (isP(k, ',')) { k++; idx++; continue; }
      if (isP(k, '...')) { k = scanExprEnd(k + 1) + 1; continue; }
      let label = String(idx);
      if (isP(k, '{')) label = objLabel(k) ?? label;
      const r = parseValue(k, { local: `[${label}]`, owner: d });
      d.elements.push({ desc: r.desc, start: k, end: r.end, line: T[k].line });
      k = r.end + 1;
    }
    if (d.elements.length && d.elements.every(e => e.desc && e.desc.str !== undefined)) d.strings = d.elements.map(e => ({ v: e.desc.str, line: e.line, idx: e.start }));
    return d;
  }
  function isFreezeAt(j) { return isId(j, 'Object') && isP(j + 1, '.') && (isId(j + 2, 'freeze') || isId(j + 2, 'seal')) && isP(j + 3, '('); }
  function parseValue(i, ctx) {
    if (i >= n) return { end: i, desc: null };
    if (F.defAt.has(i)) { const d = F.defAt.get(i); return { end: d.end, desc: { def: d } }; }
    let j = i;
    if (isId(j, 'async') && (isId(j + 1, 'function') || isArrowAt(j))) { if (isId(j + 1, 'function')) j++; }
    if (isId(j, 'function')) { const d = parseFunction(j, ctx, i); if (d) return { end: d.end, desc: d.anon ? null : { def: d } }; return { end: scanExprEnd(i), desc: null }; }
    if (isArrowAt(j)) { const d = parseArrow(j, ctx, i); if (d) return { end: d.end, desc: d.anon ? null : { def: d } }; }
    if (isId(j, 'class')) { const d = parseClass(j, ctx, i); if (d) return { end: d.end, desc: d.anon ? null : { def: d } }; return { end: scanExprEnd(i), desc: null }; }
    if (isP(j, '{') && T[j].m != null) { const d = parseObject(j, { ...ctx, valueStart: i }); const e = T[j].m; if (endsExprAt(e + 1)) return { end: e, desc: { def: d } }; return { end: scanExprEnd(i), desc: { def: d } }; }
    if (isP(j, '[') && T[j].m != null) {
      const e = T[j].m;
      if (endsExprAt(e + 1)) { const d = parseArray(j, { ...ctx, valueStart: i }); return { end: e, desc: { def: d } }; }
    }
    if (isFreezeAt(j)) {
      const open = j + 3, close = T[open].m;
      if (close != null && endsExprAt(close + 1) && (isP(open + 1, '{') || isP(open + 1, '['))) { const r = parseValue(open + 1, ctx); return { end: close, desc: r.desc }; }
    }
    if (T[j].t === 'str' && endsExprAt(j + 1)) return { end: j, desc: { str: T[j].v, idx: j } };
    if (T[j].t === 'tplstart' && T[j].m != null && endsExprAt(T[j].m + 1)) return { end: T[j].m, desc: { tpl: j } };
    if (isId(j) && !KEYWORDS.has(T[j].v) && endsExprAt(j + 1)) return { end: j, desc: { ref: T[j].v, idx: j } };
    const end = scanExprEnd(i);
    return { end, desc: { expr: [i, end] } };
  }
  F.parseValue = parseValue;

  function addAlias(name, rec) { if (!F.aliases.has(name)) F.aliases.set(name, []); F.aliases.get(name).push(rec); }
  function requireAt(a) { // require ( 'x' ) at a
    if (isId(a, 'require') && isP(a + 1, '(') && T[a + 2] && T[a + 2].t === 'str' && isP(a + 3, ')')) return { spec: T[a + 2].v, end: a + 3 };
    return null;
  }
  function analyzeExpr(name, idx, a, b) {
    let k = a;
    if (isId(k, 'await')) k++;
    const rq = requireAt(k);
    if (rq) {
      if (rq.end === b) { F.imports.set(name, { spec: rq.spec, name: '(module)', idx }); return; }
      const rest = H.pureChain(rq.end + 2, b);
      if (isP(rq.end + 1, '.') && rest && rest.length === 1) { F.imports.set(name, { spec: rq.spec, name: rest[0], idx }); return; }
    }
    if (isId(k, 'new')) { const nc = newCallee(k, b); if (nc) addAlias(name, { type: 'new', chain: nc, idx }); return; }
    const pc = H.pureChain(k, b);
    if (pc) { addAlias(name, { type: 'chain', chain: pc, idx }); return; }
    // CHAIN ( ... )  [whole expr is one call]
    let e = k; while (e <= b && (isId(e) || isP(e, '.') || isP(e, '?.'))) e++;
    if (e > k && isP(e, '(') && T[e].m === b) { const cc = H.pureChain(k, e - 1); if (cc) addAlias(name, { type: 'call', chain: cc, idx, open: e }); return; }
    if (e > k && F.isTS && isP(e, '<')) { const g = skipAngle(e); if (g > 0 && isP(g, '(') && T[g].m === b) { const cc = H.pureChain(k, e - 1); if (cc) addAlias(name, { type: 'call', chain: cc, idx, open: g }); } }
  }
  function recordBinding(name, nameIdx, vs, r) {
    const d = r.desc;
    if (!d) return;
    if (d.str !== undefined) { if (!F.constStr.has(name)) F.constStr.set(name, []); F.constStr.get(name).push({ v: d.str, idx: nameIdx }); return; }
    if (d.tpl !== undefined) { if (!F.tplConst.has(name)) F.tplConst.set(name, []); F.tplConst.get(name).push({ idx: d.tpl, nameIdx }); return; }
    if (d.ref) { addAlias(name, { type: 'chain', chain: [d.ref], idx: nameIdx }); return; }
    if (d.expr) {
      // cond ? `template` : ''  -> template const (the template branch)
      const [a, b] = d.expr; let q = -1, c = -1;
      for (let k = a; k <= b; k++) { const t = T[k]; if ((t.t === 'p' && '([{'.includes(t.v)) || t.t === 'tplstart') { if (t.m != null) k = t.m; continue; } if (isP(k, '?') && q < 0) q = k; else if (isP(k, ':') && q >= 0 && c < 0) c = k; }
      if (q > 0 && c > q) for (const [x, y] of [[q + 1, c - 1], [c + 1, b]]) if (T[x].t === 'tplstart' && T[x].m === y) { if (!F.tplConst.has(name)) F.tplConst.set(name, []); F.tplConst.get(name).push({ idx: x, nameIdx }); }
      analyzeExpr(name, nameIdx, d.expr[0], d.expr[1]);
    }
  }
  // const X = useCallback(fn, deps) / useEvent(fn): X is fn.
  // const X = useMemo(() => new C(...), deps): X is an instance of C.
  // const X = opts.run || ((args) => ...): X is the fallback function (the default the code ships).
  function hookOrDefault(name, nameIdx, a, b) {
    let k = a;
    if (isId(k, 'React') && isP(k + 1, '.')) k += 2;
    if (isId(k) && (T[k].v === 'useCallback' || T[k].v === 'useEvent' || T[k].v === 'useMemo') && isP(k + 1, '(') && T[k + 1].m === b) {
      const args = H.splitArgs(k + 1); if (!args.length) return;
      const [fa, fb] = args[0];
      if (T[k].v === 'useMemo') {
        if (isP(fa, '(') && T[fa].m === fa + 1 && isP(fa + 2, '=>')) { let s = fa + 3; if (isP(s, '(') && T[s].m === fb) s++; const nc = newCallee(s, fb); if (nc) addAlias(name, { type: 'new', chain: nc, idx: nameIdx }); }
        return;
      }
      if (!F.defAt.has(fa) && (isArrowAt(fa) || isId(fa, 'function') || (isId(fa, 'async') && (isId(fa + 1, 'function') || isArrowAt(fa))))) parseValue(fa, { local: name, binding: true });
      return;
    }
    for (let j = a; j <= b; j++) {
      const t = T[j];
      if ((t.t === 'p' && '([{'.includes(t.v) && !(isP(j - 1, '||') || isP(j - 1, '??'))) || t.t === 'tplstart') { if (t.m != null) j = t.m; continue; }
      if ((isP(j, '||') || isP(j, '??')) && j < b) {
        let s = j + 1, e = b;
        while (isP(s, '(') && T[s].m === e) { s++; e--; }
        if (!F.defAt.has(s) && (isArrowAt(s) || isId(s, 'function') || isId(s, 'async'))) { const r = parseValue(s, { local: name, binding: true }); if (r.desc?.def) return; }
      }
    }
  }
  function recordPattern(po, pc, vs, ve) {
    if (!isP(po, '{')) return;
    const pairs = [];
    let k = po + 1;
    while (k < pc) {
      if (isP(k, ',')) { k++; continue; }
      if (isP(k, '...')) { k += 2; continue; }
      if (!(isId(k) || T[k].t === 'str')) { k = scanExprEnd(k) + 1; continue; }
      const key = T[k].v; let local = key, localIdx = k; k++;
      if (isP(k, ':')) { k++; if (isId(k)) { local = T[k].v; localIdx = k; k++; } else { k = scanExprEnd(k) + 1; continue; } }
      if (isP(k, '=')) k = scanExprEnd(k + 1) + 1;
      F.declNames.add(localIdx);
      pairs.push([key, local, localIdx]);
    }
    let a = vs; if (isId(a, 'await')) a++;
    const rq = requireAt(a);
    if (rq && rq.end === ve) { for (const [key, local, li] of pairs) F.imports.set(local, { spec: rq.spec, name: key, idx: li }); return; }
    const pcn = H.pureChain(a, ve);
    if (pcn) { for (const [key, local, li] of pairs) addAlias(local, { type: 'chain', chain: [...pcn, key], idx: li }); return; }
    // const {sendMessage, cancelMessage} = useChat(...): members of the object the function returns
    let e = a; while (e <= ve && (isId(e) || isP(e, '.') || isP(e, '?.'))) e++;
    if (F.isTS && isP(e, '<')) { const g = skipAngle(e); if (g > 0) e = g; }
    if (e > a && isP(e, '(') && T[e].m === ve) { let ce = e - 1; while (ce > a && !isId(ce)) ce--; const cc = H.pureChain(a, ce); if (cc) for (const [key, local, li] of pairs) addAlias(local, { type: 'callmember', chain: cc, key, idx: li }); }
  }
  function parseDeclarators(i) {
    let k = i + 1;
    const exported = isId(i - 1, 'export');
    for (;;) {
      let name = null, nameIdx = -1, pattern = null;
      if (isId(k) && !KEYWORDS.has(T[k].v)) { name = T[k].v; nameIdx = k; k++; }
      else if ((isP(k, '{') || isP(k, '[')) && T[k].m != null) { pattern = [k, T[k].m]; k = T[k].m + 1; }
      else return;
      if (isP(k, '!')) k++;
      if (isP(k, ':')) k = skipType(k + 1, new Set(['=', ',', ';', 'of', 'in']));
      if (name) { F.declNames.add(nameIdx); F.localNames.add(name); }
      if (name && exported) F.exports.set(name, { ref: name, idx: nameIdx });
      if (!isP(k, '=')) { if (isP(k, ',')) { k++; continue; } return; }
      const vs = k + 1;
      if (name) {
        const r = parseValue(vs, { local: name, binding: true });
        if (r.desc && r.desc.expr) hookOrDefault(name, nameIdx, r.desc.expr[0], r.desc.expr[1]);
        recordBinding(name, nameIdx, vs, r);
        k = r.end + 1;
      } else {
        for (let q = pattern[0] + 1; q < pattern[1]; q++) if (isId(q) && !isP(q + 1, ':') && !isP(q - 1, '.')) { F.localNames.add(T[q].v); F.declNames.add(q); }
        const ve = scanExprEnd(vs);
        recordPattern(pattern[0], pattern[1], vs, ve);
        k = ve + 1;
      }
      if (isP(k, ',')) { k++; continue; }
      return;
    }
  }
  function moduleSpecAfterFrom(k) { while (k < n && !isId(k, 'from') && !isP(k, ';')) k++; if (isId(k, 'from') && T[k + 1]?.t === 'str') return { spec: T[k + 1].v, end: k + 1 }; return null; }
  function parseImport(i) {
    let k = i + 1;
    if (isP(k, '(') || isP(k, '.')) return; // dynamic import / import.meta
    if (isId(k, 'type') && !isP(k + 1, ',') && !isId(k + 1, 'from')) { const e = moduleSpecAfterFrom(k); if (e) F.typeRanges.push([i, e.end]); return; }
    if (T[k]?.t === 'str') return;
    const binds = [];
    if (isId(k) && !isP(k, '{')) { binds.push(['default', T[k].v, k]); k++; if (isP(k, ',')) k++; }
    if (isP(k, '*') && isId(k + 1, 'as') && isId(k + 2)) { binds.push(['(module)', T[k + 2].v, k + 2]); k += 3; }
    if (isP(k, '{') && T[k].m != null) {
      const end = T[k].m; let j = k + 1;
      while (j < end) {
        if (isP(j, ',')) { j++; continue; }
        if (isId(j, 'type') && (isId(j + 1) || T[j + 1]?.t === 'str') && !isP(j + 1, ',') && !isId(j + 1, 'as')) { j += 2; if (isId(j, 'as')) j += 2; continue; }
        const name = T[j]?.v; let local = name, li = j; j++;
        if (isId(j, 'as')) { local = T[j + 1]?.v; li = j + 1; j += 2; }
        if (name) binds.push([name, local, li]);
      }
      k = end + 1;
    }
    const e = moduleSpecAfterFrom(k); if (!e) return;
    for (const [name, local, li] of binds) { F.imports.set(local, { spec: e.spec, name, idx: li }); F.declNames.add(li); }
  }
  function parseExport(i) {
    let k = i + 1;
    if (isId(k, 'default')) {
      k++;
      if (isId(k, 'function') || isId(k, 'class') || (isId(k, 'async') && isId(k + 1, 'function'))) {
        const kk = isId(k, 'async') ? k + 1 : k;
        const r = isId(kk, 'class') ? parseClass(kk, {}, k) : parseFunction(kk, {}, k);
        if (r && !r.anon) { F.exports.set('default', { def: r }); F.exportsDefault = r; if (r.binding) F.exports.set(r.local, { def: r }); }
        return;
      }
      if (isId(k) && endsExprAt(k + 1)) { F.exports.set('default', { ref: T[k].v, idx: k }); return; }
      const r = parseValue(k, { local: 'default' }); if (r.desc) F.exports.set('default', r.desc);
      return;
    }
    if (isId(k, 'type') || isId(k, 'interface')) return;
    if (isP(k, '*')) { const e = moduleSpecAfterFrom(k); if (e) { if (!F.reexportAll) F.reexportAll = []; F.reexportAll.push(e.spec); } return; }
    if (isP(k, '{') && T[k].m != null) {
      const end = T[k].m; const pairs = []; let j = k + 1;
      while (j < end) {
        if (isP(j, ',')) { j++; continue; }
        if (isId(j, 'type') && isId(j + 1)) { j++; }
        const name = T[j]?.v; let as = name; j++;
        if (isId(j, 'as')) { as = T[j + 1]?.v; j += 2; }
        if (name) pairs.push([name, as, j]);
      }
      const e = moduleSpecAfterFrom(end + 1);
      for (const [name, as] of pairs) F.exports.set(as, e ? { reexport: e.spec, name } : { ref: name, idx: k });
    }
  }
  function assignmentAt(i) { // T[i] is '='
    let k = i - 1;
    if (!(isId(k) || T[k]?.t === 'id')) return;
    let s = k;
    while (isP(s - 1, '.') && isId(s - 2)) s -= 2;
    if (isP(s - 1, '.') || isP(s - 1, '?.')) return;
    if (isId(s - 1) && (T[s - 1].v === 'const' || T[s - 1].v === 'let' || T[s - 1].v === 'var')) return;
    const chain = []; for (let j = s; j <= k; j += 2) chain.push(T[j].v);
    const vs = i + 1;
    if (vs >= n || F.defAt.has(vs)) return;
    if (chain.length === 1) {
      const prevT = T[s - 1];
      const stmtStart = !prevT || (prevT.t === 'p' && (prevT.v === ';' || prevT.v === '{' || prevT.v === '}')) || prevT.line < T[s].line;
      if (!stmtStart) return;
    }
    const head = chain[0], last = chain[chain.length - 1];
    if (/^on[a-z]+$/.test(last) && chain.length > 1) return; // DOM on* handler: synthetic pass
    let j = vs; if (isId(j, 'async')) j++;
    const funcLike = isId(j, 'function') || isArrowAt(vs) || isId(j, 'class');
    const objLike = isP(vs, '{') || isP(vs, '[') || isFreezeAt(vs);
    if (head === 'module' && chain[1] === 'exports') {
      if (chain.length === 2) {
        if (objLike) { const r = parseValue(vs, { local: 'module.exports', transparent: true, forceTop: true }); if (r.desc?.def) { F.exportsObj = r.desc.def; r.desc.def.exportish = true; } }
        else if (isId(vs) && endsExprAt(vs + 1)) F.exportsIdent = T[vs].v;
        else if (funcLike) { const r = parseValue(vs, { local: path.basename(F.rel).replace(/\..*$/, ''), forceTop: true }); if (r.desc?.def) F.exportsDefault = r.desc.def; }
        return;
      }
      if (chain.length === 3) { const r = parseValue(vs, { local: chain[2], forceTop: true }); F.exports.set(chain[2], r.desc ?? { other: true }); return; }
      return;
    }
    if (head === 'exports' && chain.length === 2) { const r = parseValue(vs, { local: chain[1], forceTop: true }); F.exports.set(chain[1], r.desc ?? { other: true }); return; }
    if ((head === 'root' || head === 'window' || head === 'globalThis' || head === 'self') && chain.length === 2 && /^overkill/.test(chain[1])) {
      if (isId(vs) && endsExprAt(vs + 1)) { F.globals.set(chain[1], { ref: T[vs].v, idx: vs }); return; }
      if (objLike) { const r = parseValue(vs, { local: chain[1], transparent: true, forceTop: true }); if (r.desc?.def) { r.desc.def.exportish = true; F.globals.set(chain[1], { def: r.desc.def }); } return; }
      const r = parseValue(vs, { local: chain[1], forceTop: true }); if (r.desc) F.globals.set(chain[1], r.desc);
      return;
    }
    if (head === 'this' && chain.length === 2) {
      const cls = innermostClass(i);
      if (!cls) return;
      if (funcLike) { const r = parseValue(vs, { local: last, owner: cls }); if (r.desc?.def) cls.members.set(last, r.desc.def); return; }
      const e = scanExprEnd(vs); const nc = newCallee(vs, e); if (nc) cls.fieldTypes.set(last, nc);
      return;
    }
    if (funcLike) { const r = parseValue(vs, { local: chain.join('.'), binding: chain.length === 1 }); return; }
    if (chain.length === 1) { const e = scanExprEnd(vs); analyzeExpr(head, s, vs, e); }
    // obj.prop = el('select', {...}): an alias under the dotted name, for element receivers (s.pickMode.addEventListener)
    else if (chain.length === 2 && head !== 'window' && head !== 'document' && head !== 'globalThis' && head !== 'self') { const e = scanExprEnd(vs); analyzeExpr(chain.join('.'), s, vs, e); }
  }
  function innermostClass(i) {
    let best = null;
    for (const d of F.defs) if (d.kind === 'class' && d.bodyStart < i && i < d.end && (!best || d.bodyStart > best.bodyStart)) best = d;
    return best;
  }
  F.innermostClass = innermostClass;

  // parameters of every function (named or anonymous) and catch bindings
  const addParamIds = (a, b) => { for (let k = a; k <= b; k++) { if (!isId(k) || KEYWORDS.has(T[k].v) || isP(k - 1, '.')) continue; if (isP(k + 1, ':') && !isP(k - 1, ':')) continue; F.localNames.add(T[k].v); } };
  for (let i = 0; i < n; i++) {
    if (isP(i, '=>')) { if (isId(i - 1)) F.localNames.add(T[i - 1].v); else if (isP(i - 1, ')') && T[i - 1].m != null) addParamIds(T[i - 1].m + 1, i - 2); }
    else if (isId(i, 'function') || isId(i, 'catch')) { let k = i + 1; if (isP(k, '*')) k++; if (isId(k)) k++; if (isP(k, '(') && T[k].m != null) addParamIds(k + 1, T[k].m - 1); }
  }
  for (let i = 0; i < n; i++) {
    const t = T[i];
    if (t.t === 'id') {
      const pd = isP(i - 1, '.') || isP(i - 1, '?.');
      if (pd) continue;
      switch (t.v) {
        case 'function': if (!F.claimed.has(i)) { const start = isId(i - 1, 'async') ? i - 1 : i; const r = parseFunction(i, {}, start); if (r && !r.anon && isId(start - 1, 'export')) F.exports.set(r.local, { def: r }); } break;
        case 'class': if (!F.claimed.has(i)) { const r = parseClass(i, {}, i); if (r && !r.anon && isId(i - 1, 'export')) F.exports.set(r.local, { def: r }); } break;
        case 'const': case 'let': case 'var': parseDeclarators(i); break;
        case 'return': {
          const v = i + 1;
          if (T[v] && T[v].line === t.line && (isP(v, '{') || isP(v, '[') || isFreezeAt(v)) && !F.defAt.has(v) && !F.claimed.has(v)) parseValue(v, { transparent: true, local: '<return>' });
          break;
        }
        case 'import': if (!pd) parseImport(i); break;
        case 'export': parseExport(i); break;
        case 'interface': if (F.isTS && isId(i + 1)) { let k = i + 2; while (k < n && !isP(k, '{')) k++; if (T[k]?.m != null) F.typeRanges.push([i, T[k].m]); } break;
        case 'type': if (F.isTS && isId(i + 1) && (isP(i + 2, '=') || isP(i + 2, '<')) && (i === 0 || T[i - 1].line < t.line || isP(i - 1, ';') || isP(i - 1, '}') || isId(i - 1, 'export') || isId(i - 1, 'declare'))) { let k = i + 2; if (isP(k, '<')) { const e = skipAngle(k); if (e > 0) k = e; } if (isP(k, '=')) { const e = skipType(k + 1, new Set([';'])); F.typeRanges.push([i, e]); } } break;
        case 'declare': if (F.isTS && (isId(i + 1, 'module') || isId(i + 1, 'global') || isId(i + 1, 'namespace'))) { let k = i + 1; while (k < n && !isP(k, '{')) k++; if (T[k]?.m != null) F.typeRanges.push([i, T[k].m]); } break;
        default: break;
      }
    } else if (t.t === 'p' && t.v === '=') assignmentAt(i);
  }
}

// ---------------------------------------------------------------- module resolution
function resolveSpec(fromRel, spec) {
  if (!spec || !(spec.startsWith('./') || spec.startsWith('../'))) return null;
  const base = path.posix.normalize(path.posix.join(path.posix.dirname(fromRel), spec));
  const stripped = base.replace(/\.(js|mjs|cjs|jsx)$/, '');
  const cands = [base, `${base}.js`, `${base}.cjs`, `${base}.mjs`, `${base}.ts`, `${base}.tsx`, `${stripped}.ts`, `${stripped}.tsx`, `${base}/index.ts`, `${base}/index.tsx`, `${base}/index.js`];
  for (const c of cands) if (FILES.has(c)) return c;
  return null;
}

// ---------------------------------------------------------------- ownership, ids
function finalizeDefs(F) {
  const defs = F.defs.slice().sort((a, b) => a.start - b.start || b.end - a.end);
  const stack = [];
  for (const d of defs) {
    while (stack.length && stack[stack.length - 1].end < d.start) stack.pop();
    if (d.forceTop) d.owner = null;
    else if (!d.owner) d.owner = stack.length ? stack[stack.length - 1] : null;
    stack.push(d);
  }
  const qual = d => {
    if (d.qual !== undefined) return d.qual;
    d.qual = '…'; // cycle guard
    const o = d.owner ? qual(d.owner) : '';
    let q;
    if (d.transparent) q = o;
    else if (!o) q = d.local;
    else q = d.local.startsWith('[') ? o + d.local : `${o}.${d.local}`;
    d.qual = q || d.local;
    return d.qual;
  };
  for (const d of defs) qual(d);
  const byQual = new Map();
  for (const d of defs) { if (d.transparent) continue; if (!byQual.has(d.qual)) byQual.set(d.qual, []); byQual.get(d.qual).push(d); }
  for (const [q, list] of byQual) {
    if (list.length < 2) continue;
    list.sort((a, b) => a.start - b.start);
    const seenLine = new Map();
    for (let k = 1; k < list.length; k++) {
      const ln = list[k].line; const c = (seenLine.get(ln) || 0) + 1; seenLine.set(ln, c);
      list[k].qual = `${q}@L${ln}${c > 1 ? '.' + c : ''}`;
    }
  }
  for (const d of defs) d.id = `js:${F.rel}#${d.qual}`;
  // function-ish defs contain others? mark which object/array/class defs hold functions (emitted)
  for (const d of defs) if (FUNCISH.has(d.kind)) { let o = d.owner; while (o) { o.holdsFn = true; o = o.owner; } }
  // site map: innermost function-ish def per token
  const T = F.toks; const site = new Array(T.length).fill(null);
  for (const d of defs) if (FUNCISH.has(d.kind)) for (let k = d.start; k <= d.end && k < T.length; k++) site[k] = d;
  F.site = site;
  // container map (class/object) for `this`
  const cont = new Array(T.length).fill(null);
  for (const d of defs) if ((d.kind === 'class' || d.kind === 'object') && !d.transparent) for (let k = d.start; k <= d.end && k < T.length; k++) cont[k] = d;
  F.cont = cont;
  // scope range for bindings
  for (const d of defs) {
    let o = d.owner; while (o && !(FUNCISH.has(o.kind) || o.kind === 'class')) o = o.owner;
    d.scope = o ? [o.start, o.end] : [0, T.length];
  }
  F.bindings = new Map();
  for (const d of defs) if (d.binding && !d.transparent) { if (!F.bindings.has(d.local)) F.bindings.set(d.local, []); F.bindings.get(d.local).push(d); }
  // returned objects of functions
  for (const d of defs) if (d.transparent && d.local === '<return>' && d.owner && FUNCISH.has(d.owner.kind) && !d.owner.retObj) d.owner.retObj = d;
  // exportish marking (objects whose shorthand refs are export lists)
  const markExportish = name => { for (const d of F.bindings.get(name) || []) if (d.kind === 'object') d.exportish = true; };
  if (F.exportsIdent) markExportish(F.exportsIdent);
  for (const g of F.globals.values()) if (g.ref) markExportish(g.ref);
  // TS type ranges as a lookup
  F.inType = new Uint8Array(T.length);
  for (const [a, b] of F.typeRanges) for (let k = a; k <= b && k < T.length; k++) F.inType[k] = 1;
}

// ---------------------------------------------------------------- symbol resolution
function siteOf(F, i) { return F.site[i] || F.moduleDef; }
function lookupBinding(F, name, i) {
  const list = F.bindings.get(name);
  if (!list) return null;
  let best = null;
  for (const d of list) {
    if (d.scope[0] <= i && i <= d.scope[1]) { if (!best || d.scope[0] > best.scope[0] || (d.scope[0] === best.scope[0] && d.start <= i && d.start > best.start)) best = d; }
  }
  return best;
}
const tgtOfDef = d => {
  if (!d) return null;
  if (d.kind === 'class') return { type: 'class', def: d };
  if (d.kind === 'object' || d.kind === 'array') return { type: 'obj', def: d };
  return { type: 'def', def: d };
};
function resolveRef(F, name, i, depth = 0) {
  if (depth > 8) return null;
  const b = lookupBinding(F, name, i);
  if (b) return tgtOfDef(b);
  const imp = F.imports.get(name);
  if (imp) {
    const mod = resolveSpec(F.rel, imp.spec);
    if (!mod) return { type: 'external', spec: imp.spec };
    if (imp.name === '(module)') return { type: 'module', file: mod };
    return resolveExport(mod, imp.name, depth + 1);
  }
  const al = F.aliases.get(name);
  if (al) {
    let rec = null;
    for (const r of al) if (r.idx <= i && (!rec || r.idx > rec.idx)) rec = r;
    rec ||= al[0];
    if (rec.type === 'chain') { if (rec.chain.length === 1 && rec.chain[0] === name) return null; return resolveChain(F, rec.chain, rec.idx, depth + 1); }
    if (rec.type === 'new') { const c = resolveChain(F, rec.chain, rec.idx, depth + 1); if (c && c.type === 'class') return { type: 'instance', def: c.def }; if (c && c.type === 'external') return c; return null; }
    if (rec.type === 'callmember') {
      const c = resolveChain(F, rec.chain, rec.idx, depth + 1);
      if (c && c.type === 'def' && c.def.retObj) return memberOf({ type: 'obj', def: c.def.retObj }, rec.key, depth + 1);
      return null;
    }
    if (rec.type === 'call') {
      const c = resolveChain(F, rec.chain, rec.idx, depth + 1);
      if (c && c.type === 'def') return { type: 'callresult', def: c.def };
      if (c && c.type === 'external') return c;
      if (c && c.type === 'getter') return { type: 'element', file: F, idx: rec.idx, open: rec.open };
      return null;
    }
  }
  if (name === 'api' && F.isRenderer && PRELOAD_GLOBALS.has('overkill')) return { type: 'preload', path: 'overkill' };
  return null;
}
function resolveExport(mod, name, depth = 0) {
  if (depth > 10) return null;
  const M = FILES.get(mod); if (!M) return null;
  if (name === '(module)') return { type: 'module', file: mod };
  const desc = M.exports.get(name);
  if (desc) return descToTarget(M, desc, depth + 1);
  if (M.exportsObj) { const e = M.exportsObj.entries.find(x => x.key === name); if (e) return descToTarget(M, e.desc, depth + 1, e.keyIdx); }
  if (M.exportsIdent) { const base = resolveRef(M, M.exportsIdent, M.toks.length - 1, depth + 1); if (base) return memberOf(base, name, depth + 1); }
  if (name === 'default' && M.exportsDefault) return tgtOfDef(M.exportsDefault);
  for (const spec of M.reexportAll || []) { const m2 = resolveSpec(mod, spec); if (m2) { const r = resolveExport(m2, name, depth + 1); if (r) return r; } }
  return null;
}
function descToTarget(F, desc, depth = 0, idx = null) {
  if (!desc || depth > 10) return null;
  if (desc.def) return tgtOfDef(desc.def);
  if (desc.ref) return resolveRef(F, desc.ref, desc.idx ?? idx ?? F.toks.length - 1, depth + 1);
  if (desc.reexport) { const m = resolveSpec(F.rel, desc.reexport); if (!m) return { type: 'external' }; return resolveExport(m, desc.name, depth + 1); }
  if (desc.str !== undefined) return { type: 'str', v: desc.str };
  if (desc.chain) return resolveChain(FILES.get(desc.srcFile) || F, desc.chain, desc.idx ?? idx ?? F.toks.length - 1, depth + 1);
  return null;
}
function memberOf(tgt, name, depth = 0) {
  if (!tgt || depth > 12) return null;
  switch (tgt.type) {
    case 'obj': {
      const d = tgt.def;
      if (d.entries) { const e = d.entries.find(x => x.key === name); if (e) return descToTarget(FILES.get(d.file), e.desc, depth + 1, e.keyIdx); }
      return null;
    }
    case 'class': case 'instance': {
      let c = tgt.def; let guard = 0;
      while (c && guard++ < 5) {
        const m = c.members.get(name);
        if (m) return tgtOfDef(m);
        if (c.fieldTypes.has(name)) { const ch = resolveChain(FILES.get(c.file), c.fieldTypes.get(name), c.start, depth + 1); if (ch && ch.type === 'class') return { type: 'instance', def: ch.def }; return null; }
        if (!c.superChain) break;
        const s = resolveChain(FILES.get(c.file), c.superChain, c.start, depth + 1);
        c = s && s.type === 'class' ? s.def : null;
      }
      return null;
    }
    case 'module': return resolveExport(tgt.file, name, depth + 1);
    case 'preload': return { type: 'preload', path: `${tgt.path}.${name}` };
    case 'callresult': { const r = tgt.def.retObj; if (r) return memberOf({ type: 'obj', def: r }, name, depth + 1); return null; }
    case 'global': return null;
    case 'external': return tgt;
    default: return null;
  }
}
function resolveChain(F, chain, i, depth = 0) {
  if (!chain || !chain.length || depth > 12) return null;
  let tgt; let k = 1;
  const head = chain[0];
  if (head === 'this') {
    const c = F.cont ? F.cont[i] : null;
    if (c && c.kind === 'class') tgt = { type: 'instance', def: c };
    else if (c && c.kind === 'object') tgt = { type: 'obj', def: c };
    else return null;
  } else if (head === 'window' || head === 'root' || head === 'globalThis' || head === 'self') {
    if (chain.length < 2) return { type: 'external' };
    const g = chain[1];
    if (PRELOAD_GLOBALS.has(g)) { tgt = { type: 'preload', path: g }; k = 2; }
    else if (GLOBALS.has(g)) { const G = GLOBALS.get(g); tgt = descToTarget(FILES.get(G.file), G.desc, depth + 1); k = 2; if (!tgt) return null; }
    else return { type: 'external' };
  } else if (head === 'document' || head === 'console' || head === 'process' || head === 'Math' || head === 'JSON' || head === 'Object' || head === 'Array' || head === 'Promise' || head === 'navigator') {
    if (head === 'document' && (chain[1] === 'getElementById' || chain[1] === 'querySelector' || chain[1] === 'querySelectorAll')) return { type: 'getter', kind: chain[1] };
    return { type: 'external' };
  } else {
    tgt = resolveRef(F, head, i, depth + 1);
    if (!tgt) return null;
  }
  for (; k < chain.length; k++) {
    tgt = memberOf(tgt, chain[k], depth + 1);
    if (!tgt) return null;
    if (tgt.type === 'external') return tgt;
  }
  return tgt;
}

// ---------------------------------------------------------------- forwarders
const RPC_CALLS = new Set(['call', 'streamCall', 'callStream', 'stream']);
// the def a call at token i (callee name token) resolves to, or null
function calleeDefAt(F, i, ch) {
  const { T, isP } = F.H;
  const member = isP(i - 1, '.') || isP(i - 1, '?.');
  let r = null;
  if (!member) r = resolveRef(F, T[i].v, i);
  else { ch ||= F.H.chainBack(i); if (!ch.dynamic) r = resolveChain(F, ch.segs, i); }
  return r && r.type === 'def' ? r.def : null;
}
// receivers of backend RPC calls: anything in the TUI; *backend / *client / this in a Backend/Client class elsewhere
function rpcRecvOK(F, segs, i) {
  if (surfaceOfFile(F.rel) === 'tui') return true;
  const s = segs.slice(0, -1); if (!s.length) return false;
  const last = s[s.length - 1];
  if (/backend$/i.test(last) || /client$/i.test(last)) return true;
  if (last === 'this') { const c = F.cont[i]; return !!(c && c.kind === 'class' && /Backend|Client/.test(c.local)); }
  return false;
}
// X.call({name: ...}) on an agent-tools receiver (otools, overkillTools, tools): the name's token range,
// lit=true when it is not a bare identifier (then a literal or expression to evaluate)
function toolCallName(F, i, ch, args) {
  const { T, isP, isId, scanExprEnd } = F.H;
  if (!(isP(i - 1, '.') && T[i].v === 'call' && args[0] && isP(args[0][0], '{') && T[args[0][0]].m === args[0][1])) return null;
  ch ||= F.H.chainBack(i);
  const recv = ch.segs.length > 1 ? ch.segs[ch.segs.length - 2] : null;
  if (!recv || !/tools$/i.test(recv)) return null;
  const [a, b] = args[0];
  for (let k = a + 1; k < b; k++) {
    if (isId(k, 'name') && (isP(k - 1, '{') || isP(k - 1, ','))) {
      if (isP(k + 1, ',') || isP(k + 1, '}')) return { a: k, b: k, ident: 'name', lit: false };
      if (isP(k + 1, ':')) { const e = scanExprEnd(k + 2); return { a: k + 2, b: e, ident: e === k + 2 && isId(k + 2) ? T[k + 2].v : null, lit: !(e === k + 2 && isId(k + 2)) }; }
    }
    const tk = T[k]; if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
  }
  return null;
}
// F.forwarders: def -> [{kind: 'rpc'|'tool', index}] for functions that pass parameter `index` on as
// an RPC method name or agent tool name, directly or through another forwarder.
function computeForwarders() {
  for (const F of FILES.values()) F.forwarders = new Map();
  const add = (F, d, kind, index) => { if (!F.forwarders.has(d)) F.forwarders.set(d, []); const l = F.forwarders.get(d); if (l.some(x => x.kind === kind && x.index === index)) return false; l.push({ kind, index }); return true; };
  for (let round = 0; round < 5; round++) {
    let changed = false;
    for (const F of FILES.values()) {
      const { T, isP, isId, splitArgs, callOpenAfter } = F.H;
      for (const d of F.defs) {
        if (!FUNCISH.has(d.kind)) continue;
        const ps = d.params || paramNames(F, d);
        if (!ps.length) continue;
        const pIdx = (a, b) => (a === b && isId(a) && ps.includes(T[a].v) ? ps.indexOf(T[a].v) : -1);
        for (let k = d.bodyStart ?? d.start; k <= d.end; k++) {
          if (!isId(k)) continue;
          const open = callOpenAfter(k); if (open < 0 || T[open].m == null) continue;
          const args = splitArgs(open); if (!args.length) continue;
          const member = isP(k - 1, '.') || isP(k - 1, '?.');
          const ch = member ? F.H.chainBack(k) : null;
          if (member && RPC_CALLS.has(T[k].v) && !ch.dynamic && rpcRecvOK(F, ch.segs, k)) { const p = pIdx(args[0][0], args[0][1]); if (p >= 0 && add(F, d, 'rpc', p)) changed = true; }
          const tn = toolCallName(F, k, ch, args);
          if (tn && tn.ident && ps.includes(tn.ident) && add(F, d, 'tool', ps.indexOf(tn.ident))) changed = true;
          const cd = calleeDefAt(F, k, ch);
          const fws = cd && cd !== d ? FILES.get(cd.file).forwarders.get(cd) : null;
          if (fws) for (const fw of fws) if (args[fw.index]) { const p = pIdx(args[fw.index][0], args[fw.index][1]); if (p >= 0 && add(F, d, fw.kind, p)) changed = true; }
        }
      }
    }
    if (!changed) break;
  }
}

// ---------------------------------------------------------------- prototype mixins
// Object.assign(C.prototype, OBJ) adds OBJ's functions to class C. When C is a parameter of the
// enclosing function (installTeams(Hub) { Object.assign(Hub.prototype, methods) }), every call
// of that function (installTeams(AgentHub), require('./x.cjs').installTeams(AgentHub)) mixes
// OBJ into the class passed. Existing members win.
function computeMixins() {
  const installers = new Map(); // def -> [{index, obj}]
  const mix = (cls, obj) => { for (const e of obj.entries || []) { const t = descToTarget(FILES.get(obj.file), e.desc, 0, e.keyIdx); if (t && t.type === 'def' && !cls.members.has(e.key)) cls.members.set(e.key, t.def); } };
  for (const F of FILES.values()) {
    const { T, n, isP, isId, splitArgs } = F.H;
    for (let k = 0; k < n; k++) {
      if (!(isId(k, 'Object') && isP(k + 1, '.') && isId(k + 2, 'assign') && isP(k + 3, '('))) continue;
      const args = splitArgs(k + 3); if (args.length < 2) continue;
      const [a, b] = args[0];
      if (!(b === a + 2 && isId(a) && isP(a + 1, '.') && isId(b, 'prototype'))) continue;
      const objT = args[1][0] === args[1][1] && isId(args[1][0]) ? resolveRef(F, T[args[1][0]].v, args[1][0]) : null;
      if (!objT || objT.type !== 'obj') continue;
      const c = resolveRef(F, T[a].v, a);
      if (c && c.type === 'class') { mix(c.def, objT.def); continue; }
      const d = F.site[k]; const ps = d ? (d.params || paramNames(F, d)) : [];
      if (d && ps.includes(T[a].v)) { if (!installers.has(d)) installers.set(d, []); installers.get(d).push({ index: ps.indexOf(T[a].v), obj: objT.def }); }
    }
  }
  if (!installers.size) return;
  for (const F of FILES.values()) {
    const { T, n, isP, isId, splitArgs } = F.H;
    for (let k = 0; k < n; k++) {
      if (!(isId(k) && isP(k + 1, '(') && T[k + 1].m != null)) continue;
      let d = null;
      if (isP(k - 1, '.') && isP(k - 2, ')') && T[k - 2].m != null && isId(T[k - 2].m - 1, 'require') && T[T[k - 2].m + 1]?.t === 'str') {
        const mod = resolveSpec(F.rel, T[T[k - 2].m + 1].v); const r = mod ? resolveExport(mod, T[k].v) : null; if (r && r.type === 'def') d = r.def;
      } else d = calleeDefAt(F, k, null);
      if (!d || !installers.has(d)) continue;
      const args = splitArgs(k + 1);
      for (const ins of installers.get(d)) {
        const arg = args[ins.index]; if (!arg || arg[0] !== arg[1] || !isId(arg[0])) continue;
        const c = resolveRef(F, T[arg[0]].v, arg[0]);
        if (c && c.type === 'class') mix(c.def, ins.obj);
      }
    }
  }
}

// ---------------------------------------------------------------- overkill CLI launches
const LAUNCH_RE = /^(spawn|execFile|fork)(Sync|Impl|Process)?$/;
const EXE_RE = /^(overkill)?executable$/i;
// spawn/execFile(...)(EXE, ARGS, ...) at token k with EXE naming the overkill executable: {args: [a, b]} or null
function launchArgs(F, k) {
  const { T, isP, isId, splitArgs, pureChain } = F.H;
  if (!(isId(k) && LAUNCH_RE.test(T[k].v) && isP(k + 1, '(') && T[k + 1].m != null)) return null;
  const args = splitArgs(k + 1); if (args.length < 2) return null;
  const pc = pureChain(args[0][0], args[0][1]);
  if (!pc || !EXE_RE.test(pc[pc.length - 1])) return null;
  return { args: args[1], long: /^(spawn|fork)(Impl|Process)?$/.test(T[k].v) };
}
// the overkill sub-command words an argument list expression can hold: ['cron', 'add', ...] ->
// [['cron', 'add']]. Elements are evaluated (ternaries give alternatives); the words stop at
// the first flag or unknown element. A ternary of two lists and a const bound to a list
// literal are followed.
function cliWordLists(F, a, b, env, depth = 0) {
  const { T, isP, isId, splitArgs } = F.H;
  if (a > b || depth > 4) return [];
  while (isP(a, '(') && T[a].m === b) { a++; b--; }
  let q = -1, c = -1;
  for (let k = a; k <= b; k++) { const t = T[k]; if ((t.t === 'p' && '([{'.includes(t.v)) || t.t === 'tplstart') { if (t.m != null) k = t.m; continue; } if (isP(k, '?') && q < 0) q = k; else if (isP(k, ':') && q >= 0 && c < 0) c = k; }
  if (q > a && c > q) return [...cliWordLists(F, q + 1, c - 1, env, depth + 1), ...cliWordLists(F, c + 1, b, env, depth + 1)];
  if (a === b && isId(a)) { const d = lookupBinding(F, T[a].v, a); if (d && d.kind === 'array' && d.start != null && T[d.start].m === d.end) return cliWordLists(F, d.start, d.end, env, depth + 1); return []; }
  if (!(isP(a, '[') && T[a].m === b)) return [];
  const els = splitArgs(a); // works on '[' too: same bracket matching
  let lists = [[]];
  for (const [ea, eb] of els) {
    if (isP(ea, '...')) break;
    const vals = evalStrings(F, ea, eb, env);
    if (!vals || !vals.length || vals.some(v => v.includes('\u0001') || v.startsWith('-') || !/^[A-Za-z0-9][\w.:-]*$/.test(v))) break;
    const next = []; for (const l of lists) for (const v of vals) next.push([...l, v]);
    lists = next.slice(0, 16);
  }
  return lists.filter(l => l.length);
}

// ---------------------------------------------------------------- pass 1b/1c: builders, loops, synthetic handlers
function paramNames(F, d) {
  const { T, isP, isId } = F.H; const out = [];
  if (d.paramsStart == null) return out;
  if (d.paramsStart === d.paramsEnd) { out.push(T[d.paramsStart].v); return out; }
  let depth = 0; let expectName = true;
  for (let k = d.paramsStart + 1; k < d.paramsEnd; k++) {
    const t = T[k];
    if (t.t === 'p' && (t.v === '(' || t.v === '[' || t.v === '{')) { if (depth === 0 && expectName) { out.push(null); expectName = false; } if (t.m != null) k = t.m; continue; }
    if (t.t === 'p' && t.v === ',') { expectName = true; continue; }
    if (expectName && t.t === 'id' && t.v !== 'this') { out.push(t.v); expectName = false; continue; }
    if (expectName && isP(k, '...')) continue;
  }
  return out;
}
function computeBuildersAndGetters(F) {
  const { T, n, isP, isId } = F.H;
  F.builders = new Map(); F.getters = new Map(); F.registrars = new Set(); F.fetchers = new Set(); F.cliRunners = new Set();
  const funcDefs = F.defs.filter(d => FUNCISH.has(d.kind));
  const containsTok = (d, pred) => { for (let k = d.bodyStart ?? d.start; k <= d.end; k++) if (pred(k)) return true; return false; };
  for (const d of funcDefs) {
    const params = paramNames(F, d); d.params = params;
    if (containsTok(d, k => isId(k, 'createElement') || isId(k, 'createElementNS'))) F.builders.set(d, { level: 1 });
    // getters: (id) => document.getElementById(id)  |  (sel) => document.querySelector(sel)
    if (params.length && containsTok(d, k => isId(k, 'getElementById') && isP(k + 1, '(') && isId(k + 2, params[0]) && isP(k + 3, ')'))) F.getters.set(d, 'id');
    else if (params.length && containsTok(d, k => isId(k, 'querySelector') && isP(k - 1, '.') && isP(k + 1, '(') && isId(k + 2, params[0]) && isP(k + 3, ')'))) F.getters.set(d, 'sel');
    if (params.length && containsTok(d, k => isId(k, 'ipcMain') && isP(k + 1, '.') && (isId(k + 2, 'handle') || isId(k + 2, 'on')) && isP(k + 3, '(') && isId(k + 4, params[0]))) F.registrars.add(d);
    if (params.length && containsTok(d, k => isId(k, 'fetch') && !isP(k - 1, '.') && isP(k + 1, '(') && isId(k + 2, params[0]))) F.fetchers.add(d);
  }
  // level-n builders: call a builder of a lower level by bare name (el -> button -> busyButton)
  const byName = new Map();
  for (let level = 2; level <= 5; level++) {
    const known = new Set([...F.builders.keys()].map(d => d.local));
    let added = false;
    for (const d of funcDefs) if (!F.builders.has(d) && containsTok(d, k => isId(k) && known.has(T[k].v) && isP(k + 1, '(') && !isP(k - 1, '.'))) { F.builders.set(d, { level }); added = true; }
    if (!added) break;
  }
  for (const d of F.builders.keys()) if (!byName.has(d.local)) byName.set(d.local, d);
  for (const [d, info] of F.builders) {
    info.handlerParams = new Map();
    const ps = d.params || [];
    for (let k = d.bodyStart ?? d.start; k <= d.end; k++) {
      if (isId(k, 'addEventListener') && isP(k + 1, '(') && T[k + 2]?.t === 'str' && isP(k + 3, ',') && isId(k + 4) && ps.includes(T[k + 4].v)) info.handlerParams.set(ps.indexOf(T[k + 4].v), T[k + 2].v);
      if ((T[k].t === 'id' || T[k].t === 'str') && /^on[a-z]*$/i.test(T[k].v) && isP(k + 1, ':') && isId(k + 2) && ps.includes(T[k + 2].v) && (isP(k + 3, ',') || isP(k + 3, '}'))) info.handlerParams.set(ps.indexOf(T[k + 2].v), T[k].v.replace(/^on/i, '').toLowerCase() || 'click');
      if ((T[k].t === 'id' || T[k].t === 'str') && /^on[a-z]*$/i.test(T[k].v) && isP(k + 1, ':') && isP(k + 2, '{') && T[k + 2].m != null) {
        for (let j = k + 3; j < T[k + 2].m; j++) if ((T[j].t === 'id' || T[j].t === 'str') && isP(j + 1, ':') && isId(j + 2) && ps.includes(T[j + 2].v)) info.handlerParams.set(ps.indexOf(T[j + 2].v), T[j].v);
      }
    }
  }
  // a builder passing its own parameter (or an inline function that calls it) into another
  // builder's handler slot takes that slot's event: busyButton(label, run) -> button(label, '', async () => { ... await run(); })
  for (let round = 0; round < 4; round++) {
    let changed = false;
    for (const [d, info] of F.builders) {
      const ps = d.params || [];
      if (!ps.length) continue;
      for (let k = d.bodyStart ?? d.start; k <= d.end; k++) {
        if (!(isId(k) && isP(k + 1, '(') && !isP(k - 1, '.') && T[k + 1].m != null && byName.has(T[k].v))) continue;
        const B = byName.get(T[k].v); if (B === d) continue;
        const binfo = F.builders.get(B); if (!binfo.handlerParams.size) continue;
        const args = F.H.splitArgs(k + 1);
        for (const [pi, evt] of binfo.handlerParams) {
          const arg = args[pi]; if (!arg) continue;
          let p = -1;
          if (arg[0] === arg[1] && isId(arg[0]) && ps.includes(T[arg[0]].v)) p = ps.indexOf(T[arg[0]].v);
          else for (let j = arg[0]; j <= arg[1]; j++) if (isId(j) && !isP(j - 1, '.') && isP(j + 1, '(') && ps.includes(T[j].v)) { p = ps.indexOf(T[j].v); break; }
          if (p >= 0 && !info.handlerParams.has(p)) { info.handlerParams.set(p, evt); changed = true; }
        }
      }
    }
    if (!changed) break;
  }
}

// collection resolution for loops. Each item is {key, desc, vals}: `key` is the string a
// single loop variable takes (Object.entries/keys keys, string array elements), `desc` the
// value (Object.entries value, Object.values value, array element), `vals` the positional
// descs a destructuring pattern takes (`for (const [k, v] of Object.entries(X))`,
// `for (const [id, key] of [['a', 'b'], ...])`). Returns null when the collection is unknown.
// env: the loop variables already bound by enclosing loops (a collection such as
// `spec.fields` depends on the outer `spec`).
function resolveCollection(F, a, b, i, env = null) {
  const { T, isP, isId, pureChain } = F.H;
  if (isId(a, 'Object') && isP(a + 1, '.') && (isId(a + 2, 'entries') || isId(a + 2, 'keys') || isId(a + 2, 'values')) && isP(a + 3, '(') && T[a + 3].m === b) {
    const mode = T[a + 2].v;
    const inner = resolveObjectExpr(F, a + 4, b - 1, i, env);
    if (!inner) return null;
    if (inner.type === 'obj' && inner.def.entries) return inner.def.entries.map(e => {
      const kd = { str: e.key, line: e.line, file: inner.def.file };
      const vd = e.desc ? { ...e.desc, srcFile: inner.def.file, keyIdx: e.keyIdx } : null;
      if (mode === 'entries') return { key: e.key, desc: vd, vals: [kd, vd], line: e.line, file: inner.def.file, keyIdx: e.keyIdx };
      if (mode === 'keys') return { key: e.key, desc: kd, vals: null, line: e.line, file: inner.def.file };
      return { key: vd && vd.str !== undefined ? vd.str : undefined, desc: vd, vals: arrayVals(vd), line: e.line, file: inner.def.file };
    });
    return null;
  }
  const t = resolveObjectExpr(F, a, b, i, env);
  if (t && t.type === 'obj' && t.def.kind === 'array') {
    if (t.def.strings) return t.def.strings.map(s => ({ key: s.v, desc: { str: s.v, line: s.line, file: t.def.file }, vals: null, line: s.line, file: t.def.file }));
    if (t.def.elements && t.def.elements.length) return t.def.elements.map(e => {
      const d = e.desc ? { ...e.desc, srcFile: t.def.file } : null;
      return { key: d && d.str !== undefined ? d.str : undefined, desc: d, vals: arrayVals(d), line: e.line, file: t.def.file };
    });
  }
  return null;
}
// the positional element descs of an array value (for destructuring loop variables)
function arrayVals(desc) {
  if (!desc) return null;
  if (desc.items) return desc.items;
  if (desc.def && desc.def.kind === 'array' && desc.def.elements) return desc.def.elements.map(e => (e.desc ? { ...e.desc, srcFile: desc.def.file } : null));
  return null;
}
// desc of one inline expression token range (inline array elements are not parsed in pass 1)
function inlineDesc(F, a, b) {
  const { T, isP, isId, pureChain } = F.H;
  if (a > b) return null;
  if (a === b && T[a].t === 'str') return { str: T[a].v, line: T[a].line, file: F.rel };
  if (F.defAt && F.defAt.has(a)) return { def: F.defAt.get(a) };
  if (a === b && isId(a) && !KEYWORDS.has(T[a].v)) return { ref: T[a].v, idx: a, srcFile: F.rel };
  const pc = pureChain(a, b); if (pc) return { chain: pc, idx: a, srcFile: F.rel };
  if (isP(a, '[') && T[a].m === b) { const r = resolveObjectExpr(F, a, b, a); if (r && r.def.elements) return { items: r.def.elements.map(e => e.desc), def: r.def }; return null; }
  if (isP(a, '{') && T[a].m === b) { const r = resolveObjectExpr(F, a, b, a); if (r) return { def: r.def }; return null; }
  return { expr: [a, b], srcFile: F.rel };
}
function resolveObjectExpr(F, a, b, i, env = null) {
  const { T, isP, isId, pureChain } = F.H;
  if (isP(a, '[') && T[a].m === b) {
    const d = F.defs.find(x => x.kind === 'array' && x.start === a);
    if (d) return { type: 'obj', def: d };
    // inline array literal (not parsed in pass 1): one desc per element
    const strs = []; const elements = []; let allStr = true;
    let s = a + 1;
    for (let k = a + 1; k <= b; k++) {
      const t = T[k];
      if (k < b && ((t.t === 'p' && '([{'.includes(t.v)) || t.t === 'tplstart')) { if (t.m != null) k = t.m; continue; }
      if (k === b || isP(k, ',')) {
        if (k > s) {
          if (isP(s, '...')) return null;
          const desc = inlineDesc(F, s, k - 1);
          elements.push({ desc, start: s, end: k - 1, line: T[s].line });
          if (desc && desc.str !== undefined) strs.push({ v: desc.str, line: T[s].line, idx: s }); else allStr = false;
        }
        s = k + 1;
      }
    }
    return { type: 'obj', def: { kind: 'array', file: F.rel, strings: allStr && strs.length ? strs : null, elements, entries: null, start: a } };
  }
  if (env) {
    const pc = pureChain(a, b);
    if (pc && env.has(pc[0])) {
      let tgt = descToTarget(FILES.get(env.get(pc[0]).srcFile) || F, env.get(pc[0]));
      for (let k = 1; tgt && k < pc.length; k++) tgt = memberOf(tgt, pc[k]);
      if (tgt && tgt.type === 'obj') return tgt;
      return null;
    }
  }
  if (isP(a, '{') && T[a].m === b) {
    const d = F.defs.find(x => x.kind === 'object' && x.start === a); if (d) return { type: 'obj', def: d };
    // inline object literal (not parsed in pass 1): simple `key: 'str'` / `key: ident` pairs
    const entries = []; let k = a + 1;
    while (k < b) {
      if (isP(k, ',')) { k++; continue; }
      if ((T[k].t === 'id' || T[k].t === 'str') && isP(k + 1, ':')) { const e = F.H.scanExprEnd(k + 2); const desc = e === k + 2 ? (T[k + 2].t === 'str' ? { str: T[k + 2].v } : isId(k + 2) ? { ref: T[k + 2].v, idx: k + 2 } : null) : null; entries.push({ key: T[k].v, desc, line: T[k].line, keyIdx: k }); k = e + 1; continue; }
      return null;
    }
    return { type: 'obj', def: { kind: 'object', file: F.rel, entries, start: a } };
  }
  const pc = pureChain(a, b);
  if (pc) { const t = resolveChain(F, pc, i); if (t && t.type === 'callresult' && t.def.retObj) return { type: 'obj', def: t.def.retObj }; return t; }
  return null;
}
// one loop-variable environment per collection item. pattern: the loop variables are
// destructured (`[a, b]`), else vars[0] takes the item itself.
function loopTuples(items, vars, pattern) {
  return items.map(it => {
    const m = new Map();
    if (pattern) {
      if (it.vals) vars.forEach((v, j) => { if (v && it.vals[j]) m.set(v, it.vals[j]); });
    } else if (vars[0]) {
      if (it.key !== undefined && (!it.desc || it.desc.str !== undefined || it.vals === null)) m.set(vars[0], { str: it.key, line: it.line, file: it.file });
      else if (it.desc) m.set(vars[0], it.desc);
    }
    return m;
  });
}
function computeLoops(F) {
  const { T, n, isP, isId, scanExprEnd } = F.H;
  for (let i = 0; i < n; i++) {
    // for (const [K, V] of Object.entries(X)) BODY   |   for (const K of X) BODY
    if (isId(i, 'for') && isP(i + 1, '(') && T[i + 1].m != null && (isId(i + 2, 'const') || isId(i + 2, 'let') || isId(i + 2, 'var'))) {
      const close = T[i + 1].m; let k = i + 3; let vars = []; let pattern = false;
      if (isP(k, '[') && T[k].m != null) { pattern = true; for (let j = k + 1; j < T[k].m; j++) if (isId(j)) vars.push(T[j].v); else if (isP(j, '[') || isP(j, '{')) { vars.push(null); j = T[j].m; } k = T[k].m + 1; }
      else if (isId(k)) { vars = [T[k].v]; k++; }
      else continue;
      if (!isId(k, 'of')) continue;
      let bs = close + 1; const be = isP(bs, '{') && T[bs].m != null ? T[bs].m : scanExprEnd(bs);
      const items = resolveCollection(F, k + 1, close - 1, i);
      // a collection that names an enclosing loop's variable (`spec.fields`) is resolved per outer item
      if (!items) { if (isId(k + 1)) F.loops.push({ start: bs, end: be, tuples: null, vars, pattern, a: k + 1, b: close - 1, at: i }); continue; }
      F.loops.push({ start: bs, end: be, tuples: loopTuples(items, vars, pattern), vars, pattern });
    }
    // X.map(P => ...) / forEach / flatMap
    if (isP(i, '.') && (isId(i + 1, 'map') || isId(i + 1, 'forEach') || isId(i + 1, 'flatMap')) && isP(i + 2, '(') && T[i + 2].m != null) {
      const open = i + 2; let recvEnd = i - 1; let recvStart;
      if (isP(recvEnd, ')') || isP(recvEnd, ']')) recvStart = T[recvEnd].m;
      else { let s = recvEnd; while (isId(s) && (isP(s - 1, '.') && isId(s - 2))) s -= 2; recvStart = s; }
      if (recvStart == null || recvStart < 0) continue;
      if (isP(recvEnd, ')')) { // Object.entries(X) form: back up to Object
        const o = recvStart; if (isId(o - 1) && isP(o - 2, '.') && isId(o - 3, 'Object')) recvStart = o - 3; else continue;
      }
      const items = resolveCollection(F, recvStart, recvEnd, i);
      let k = open + 1; let vars = []; let pattern = false;
      if (isId(k) && isP(k + 1, '=>')) { vars = [T[k].v]; k += 2; }
      else if (isP(k, '(') && T[k].m != null && isP(T[k].m + 1, '=>')) {
        const pc = T[k].m;
        if (isP(k + 1, '[') && T[k + 1].m != null) { pattern = true; for (let j = k + 2; j < T[k + 1].m; j++) if (isId(j)) vars.push(T[j].v); else if (isP(j, '[') || isP(j, '{')) { vars.push(null); j = T[j].m; } }
        else if (isId(k + 1)) vars = [T[k + 1].v];
        k = pc + 2;
      } else continue;
      const be = isP(k, '{') && T[k].m != null ? T[k].m : scanExprEnd(k);
      if (!items) { if (isId(recvStart)) F.loops.push({ start: k, end: be, tuples: null, vars, pattern, a: recvStart, b: recvEnd, at: i }); continue; }
      F.loops.push({ start: k, end: be, tuples: loopTuples(items, vars, pattern), vars, pattern });
    }
  }
}
// The loop-variable environments at token i: the product of every enclosing loop's items.
// A loop whose collection is unknown statically is resolved under each outer environment
// (dependent loops such as `for (const f of spec.fields)` inside a loop over specs); if it
// still cannot be resolved, its variables stay unbound.
function tuplesAt(F, i) {
  let res = [new Map()];
  for (const L of F.loops) {
    if (L.start <= i && i <= L.end) {
      const next = [];
      for (const a of res) {
        const tuples = L.tuples || (() => { const items = resolveCollection(F, L.a, L.b, L.at, a); return items ? loopTuples(items, L.vars, L.pattern) : [new Map()]; })();
        if (!tuples.length) next.push(a);
        for (const b of tuples) { const m = new Map(a); for (const [k, v] of b) m.set(k, v); next.push(m); if (next.length > 2000) break; }
        if (next.length > 2000) break;
      }
      res = next;
    }
  }
  return res;
}
// evaluate a token range to possible strings under one tuple env. returns array or null. '\u0001' marks unknown parts.
function evalStrings(F, a, b, env, depth = 0) {
  const { T, isP, isId } = F.H;
  if (a > b || depth > 6) return null;
  if (isP(a, '(') && T[a].m === b) return evalStrings(F, a + 1, b - 1, env, depth + 1);
  // a member of a loop variable bound to an object: `t.id` while t walks MEMORY_TABS
  if (env && a < b && isId(a) && env.has(T[a].v) && env.get(T[a].v).str === undefined) {
    const pc = F.H.pureChain(a, b);
    if (pc) {
      const v = env.get(pc[0]);
      let tgt = descToTarget(FILES.get(v.srcFile) || F, v);
      for (let k = 1; tgt && k < pc.length; k++) tgt = memberOf(tgt, pc[k]);
      if (tgt && tgt.type === 'str') return [tgt.v];
      return null;
    }
  }
  // ternary at depth 0
  let q = -1, c = -1, plus = [];
  for (let k = a; k <= b; k++) {
    const t = T[k];
    if ((t.t === 'p' && (t.v === '(' || t.v === '[' || t.v === '{')) || t.t === 'tplstart') { if (t.m != null) k = t.m; continue; }
    if (t.t === 'p' && t.v === '?' && q < 0) q = k;
    else if (t.t === 'p' && t.v === ':' && q >= 0 && c < 0) c = k;
    else if (t.t === 'p' && t.v === '+' && q < 0) plus.push(k);
    else if (t.t === 'p' && (t.v === '||' || t.v === '??' || t.v === '&&') && q < 0) return null;
  }
  if (q >= 0 && c > q) { const l = evalStrings(F, q + 1, c - 1, env, depth + 1) || []; const r = evalStrings(F, c + 1, b, env, depth + 1) || []; const all = [...l, ...r]; return all.length ? all : null; }
  if (plus.length) {
    let acc = ['']; let s = a;
    for (const p of [...plus, b + 1]) {
      const part = evalStrings(F, s, p - 1, env, depth + 1) || ['\u0001'];
      const nx = []; for (const x of acc) for (const y of part) nx.push(x + y);
      acc = nx.slice(0, 200); s = p + 1;
    }
    return acc;
  }
  // string-method chains on a known string: x[0].toUpperCase(), x.slice(1), x.toLowerCase(), x.charAt(0)
  if (a < b && isId(a) && env && env.has(T[a].v) && env.get(T[a].v).str !== undefined) {
    let v = env.get(T[a].v).str, k = a + 1, ok = true;
    const num = j => (T[j] && T[j].t === 'num' ? Number(T[j].v) : NaN);
    while (k <= b && ok) {
      if (isP(k, '[') && T[k].m === k + 2 && !Number.isNaN(num(k + 1))) { v = v.charAt(num(k + 1)); k += 3; continue; }
      if (isP(k, '.') && isId(k + 1) && isP(k + 2, '(') && T[k + 2].m != null && T[k + 2].m <= b) {
        const m = T[k + 1].v, close = T[k + 2].m, argv = [];
        for (let j = k + 3; j < close; j++) { if (isP(j, ',')) continue; const x = num(j); if (Number.isNaN(x)) { ok = false; break; } argv.push(x); }
        if (!ok) break;
        if (m === 'toUpperCase' && !argv.length) v = v.toUpperCase();
        else if (m === 'toLowerCase' && !argv.length) v = v.toLowerCase();
        else if (m === 'trim' && !argv.length) v = v.trim();
        else if (m === 'slice' && argv.length >= 1 && argv.length <= 2) v = v.slice(...argv);
        else if (m === 'charAt' && argv.length === 1) v = v.charAt(argv[0]);
        else { ok = false; break; }
        k = close + 1; continue;
      }
      ok = false;
    }
    if (ok && k === b + 1) return [v];
  }
  if (a === b) {
    const t = T[a];
    if (t.t === 'str') return [t.v];
    if (t.t === 'id') {
      if (env && env.has(t.v) && env.get(t.v).str !== undefined) return [env.get(t.v).str];
      const cs = F.constStr.get(t.v); if (cs && cs.length === 1) return [cs[0].v];
      // a template const declared earlier in the same function (`const id = \`home-${kind}\``)
      if (F.site) {
        const here = F.site[a];
        const tc = (F.tplConst.get(t.v) || []).filter(x => x.nameIdx < a && F.site[x.nameIdx] === here && x.idx !== a);
        if (tc.length) { const x = tc[tc.length - 1]; return evalStrings(F, x.idx, T[x.idx].m, env, depth + 1); }
      }
      return null;
    }
    return null;
  }
  if (T[a].t === 'tplstart' && T[a].m === b) {
    const tpl = T[a].tpl; let acc = [tpl.quasis[0]];
    tpl.exprs.forEach(([es, ee], idx) => {
      const part = evalStrings(F, es, ee - 1, env, depth + 1) || ['\u0001'];
      const nx = []; for (const x of acc) for (const y of part) nx.push(x + y + tpl.quasis[idx + 1]);
      acc = nx.slice(0, 200);
    });
    return acc;
  }
  return null;
}

function computeSynthetic(F) {
  const { T, n, isP, isId, isArrowAt, scanExprEnd, splitArgs, chainBack, callOpenAfter } = F.H;
  const inlineFnAt = (a) => {
    let j = a; if (isId(j, 'async') && isId(j + 1, 'function')) j++;
    if (isId(j, 'function')) {
      let k = j + 1; if (isP(k, '*')) k++; if (isId(k)) k++;
      if (!isP(k, '(') || T[k].m == null) return null;
      let b = T[k].m + 1; if (isP(b, ':')) b = F.H.skipReturnType(b + 1);
      if (!isP(b, '{') || T[b].m == null) return null;
      return { start: a, end: T[b].m, bodyStart: b, paramsStart: k, paramsEnd: T[k].m };
    }
    if (isArrowAt(a)) {
      let k = a; if (isId(k, 'async')) k++;
      if (isP(k, '<')) { const e = F.H.skipAngle(k); if (e < 0) return null; k = e; }
      let ps, pe;
      if (isId(k)) { ps = pe = k; k++; } else { ps = k; pe = T[k].m; k = pe + 1; }
      if (isP(k, ':')) k = F.H.skipType(k + 1, new Set(['=>']));
      if (!isP(k, '=>')) return null; k++;
      const end = isP(k, '{') && T[k].m != null ? T[k].m : scanExprEnd(k);
      return { start: a, end, bodyStart: k, paramsStart: ps, paramsEnd: pe };
    }
    return null;
  };
  const mk = (fn, local, synth) => {
    if (!fn) return null;
    const existing = F.defAt.get(fn.start);
    if (existing) { existing.synth ||= synth; F.synthAt.set(fn.start, existing); return existing; }
    if (F.synthAt.has(fn.start)) return F.synthAt.get(fn.start);
    const d = { kind: 'synthetic', local, start: fn.start, end: fn.end, bodyStart: fn.bodyStart, paramsStart: fn.paramsStart, paramsEnd: fn.paramsEnd, line: T[fn.start].line, owner: null, synth, file: F.rel, valueStart: fn.start };
    F.defs.push(d); F.synthAt.set(fn.start, d); F.defAt.set(fn.start, d);
    PROJECT_MEMBER_NAMES.add(local);
    return d;
  };
  const strOf = (a, b) => { const v = evalStrings(F, a, b, null); return v && v.length === 1 ? v[0].replace(/\u0001/g, '*') : F.H.tokText(a, b); };
  const targetText = (recvClose, chain) => {
    if (recvClose != null) {
      const open = T[recvClose].m; const ci = open - 1;
      if (isId(ci) && T[open + 1]?.t === 'str') return T[open + 1].v.replace(/^#/, '');
      return 'el';
    }
    const segs = chain.segs.slice(0, -1);
    return segs.length ? segs.join('.') : 'el';
  };
  const builderNames = new Map(); for (const [d, info] of F.builders) if (d.binding) builderNames.set(d.local, info);
  for (let i = 0; i < n; i++) {
    const t = T[i];
    if (t.t === 'id' && !KEYWORDS.has(t.v)) {
      const open = callOpenAfter(i); if (open < 0) continue;
      const isMember = isP(i - 1, '.') || isP(i - 1, '?.');
      const name = t.v; const args = splitArgs(open);
      if (!args.length) continue;
      if (!isMember && (name === 'register') || (isMember && (name === 'handle' || name === 'handleOnce') && isId(i - 2, 'ipcMain'))) {
        if (args[1]) mk(inlineFnAt(args[1][0]), `ipc:${strOf(args[0][0], args[0][1])}`, { type: 'ipc' });
        continue;
      }
      if (isMember && name === 'addEventListener' && args[1]) {
        const ch = chainBack(i);
        const evt = T[args[0][0]].t === 'str' ? T[args[0][0]].v : 'event';
        mk(inlineFnAt(args[1][0]), `on:${targetText(ch.recvClose, ch)}:${evt}`, { type: 'dom', evt });
        continue;
      }
      if (isMember && (name === 'on' || name === 'once' || name === 'addListener') && args[1] && T[args[0][0]].t === 'str') {
        mk(inlineFnAt(args[1][0]), `on:${T[args[0][0]].v}`, { type: 'emitter', evt: T[args[0][0]].v });
        continue;
      }
      if (name === 'onEvent' && args[0]) { mk(inlineFnAt(args[0][0]), `on:${chainBack(i).segs.join('.')}`, { type: 'onEvent' }); continue; }
      if (isMember && name === 'registerCommand' && args[1] && T[args[0][0]].t === 'str') { mk(inlineFnAt(args[1][0]), `cmd:${T[args[0][0]].v}`, { type: 'command' }); continue; }
      if (!isMember && name === 'useInput') { mk(inlineFnAt(args[0][0]), 'useInput', { type: 'useInput' }); continue; }
      if (!isMember && name === 'useKeybindings' && isP(args[0][0], '{')) {
        const o = args[0][0]; const end = T[o].m;
        for (let k = o + 1; k < end; k++) {
          if ((T[k].t === 'str' || T[k].t === 'id') && isP(k + 1, ':') && (isP(k - 1, '{') || isP(k - 1, ','))) { mk(inlineFnAt(k + 2), `kb:${T[k].v}`, { type: 'keybinding', action: T[k].v }); }
          const tk = T[k]; if ((tk.t === 'p' && (tk.v === '(' || tk.v === '[' || tk.v === '{')) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
        }
        continue;
      }
      // builder calls and any call-arg objects with on*/handler props
      const binfo = !isMember ? builderNames.get(name) : null;
      let label = null; for (const [a] of args) if (T[a].t === 'str') { label = T[a].v.slice(0, 40); break; }
      let idProp = null;
      for (const [a, b] of args) {
        if (isP(a, '{') && T[a].m === b) {
          for (let k = a + 1; k < b; k++) {
            const tk = T[k];
            if ((tk.t === 'id' || tk.t === 'str') && tk.v === 'id' && isP(k + 1, ':') && (isP(k - 1, '{') || isP(k - 1, ','))) { const v = evalStrings(F, k + 2, F.H.scanExprEnd(k + 2), null); if (v && v.length === 1) idProp = v[0].replace(/\u0001/g, '*'); }
            if ((tk.t === 'p' && (tk.v === '(' || tk.v === '[' || tk.v === '{')) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
          }
        }
      }
      const tgt = idProp || `${name}${label ? ':' + label : ''}`;
      if (binfo) for (const [pi, evt] of binfo.handlerParams) if (args[pi]) mk(inlineFnAt(args[pi][0]), `on:${tgt}:${evt}`, { type: 'builder', evt });
      for (const [a, b] of args) {
        if (!(isP(a, '{') && T[a].m === b)) continue;
        for (let k = a + 1; k < b; k++) {
          const tk = T[k];
          if ((tk.t === 'id' || tk.t === 'str') && (isP(k - 1, '{') || isP(k - 1, ',')) && isP(k + 1, ':')) {
            if (/^on[A-Za-z]*$/.test(tk.v) && isP(k + 2, '{') && T[k + 2].m != null && tk.v === 'on') {
              const o2 = k + 2; for (let j = o2 + 1; j < T[o2].m; j++) { if ((T[j].t === 'id' || T[j].t === 'str') && isP(j + 1, ':') && (isP(j - 1, '{') || isP(j - 1, ','))) mk(inlineFnAt(j + 2), `on:${tgt}:${T[j].v}`, { type: 'prop', evt: T[j].v }); const tj = T[j]; if ((tj.t === 'p' && (tj.v === '(' || tj.v === '[' || tj.v === '{')) || tj.t === 'tplstart') { if (tj.m != null) j = tj.m; } }
            } else if (/^on[A-Z]?[A-Za-z]*$/.test(tk.v) && tk.v.length > 2) mk(inlineFnAt(k + 2), `on:${tgt}:${tk.v.slice(2).toLowerCase()}`, { type: 'prop', evt: tk.v.slice(2).toLowerCase() });
          }
          if ((tk.t === 'p' && (tk.v === '(' || tk.v === '[' || tk.v === '{')) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
        }
      }
    } else if (t.t === 'p' && t.v === '=' && isId(i - 1) && /^on[a-z]+$/.test(T[i - 1].v) && (isP(i - 2, '.') || isP(i - 2, '?.'))) {
      const ch = chainBack(i - 1);
      mk(inlineFnAt(i + 1), `on:${targetText(ch.recvClose, ch)}:${T[i - 1].v.slice(2)}`, { type: 'dom', evt: T[i - 1].v.slice(2) });
    } else if (t.t === 'jsxattr' && /^on[A-Z]/.test(t.v) && isP(i + 1, '{') && T[i + 1].m != null) {
      let k = i; while (k > 0 && T[k].t !== 'jsxopen') k--;
      mk(inlineFnAt(i + 2), `on:${T[k]?.v || 'jsx'}.${t.v}`, { type: 'jsx', evt: t.v });
    }
  }
}

// ---------------------------------------------------------------- HTML parsing
const VOID = new Set(['area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta', 'param', 'source', 'track', 'wbr']);
function parseHTML(src) {
  const root = { tag: '#root', attrs: new Map(), children: [], line: 1, parent: null };
  let cur = root; let i = 0, line = 1; const n = src.length; const all = [];
  const adv = to => { for (let k = i; k < to; k++) if (src[k] === '\n') line++; i = to; };
  while (i < n) {
    if (src.startsWith('<!--', i)) { const e = src.indexOf('-->', i + 4); adv(e < 0 ? n : e + 3); continue; }
    if (src[i] === '<' && src[i + 1] === '/') {
      const e = src.indexOf('>', i); const name = src.slice(i + 2, e < 0 ? n : e).trim().toLowerCase();
      let c = cur; while (c && c !== root && c.tag !== name) c = c.parent;
      if (c && c !== root) cur = c.parent;
      adv(e < 0 ? n : e + 1); continue;
    }
    if (src[i] === '<' && /[A-Za-z!]/.test(src[i + 1] || '')) {
      if (src[i + 1] === '!') { const e = src.indexOf('>', i); adv(e < 0 ? n : e + 1); continue; }
      const ln = line; let k = i + 1; while (k < n && /[A-Za-z0-9-]/.test(src[k])) k++;
      const tag = src.slice(i + 1, k).toLowerCase(); const attrs = new Map();
      let selfClose = false;
      for (;;) {
        while (k < n && /\s/.test(src[k])) k++;
        if (k >= n) break;
        if (src[k] === '>') { k++; break; }
        if (src[k] === '/' && src[k + 1] === '>') { selfClose = true; k += 2; break; }
        let s = k; while (k < n && !/[\s=>]/.test(src[k]) && !(src[k] === '/' && src[k + 1] === '>')) k++;
        const an = src.slice(s, k).toLowerCase(); let av = '';
        while (k < n && /\s/.test(src[k])) k++;
        if (src[k] === '=') {
          k++; while (k < n && /\s/.test(src[k])) k++;
          if (src[k] === '"' || src[k] === "'") { const q = src[k]; const e = src.indexOf(q, k + 1); av = src.slice(k + 1, e < 0 ? n : e); k = e < 0 ? n : e + 1; }
          else { s = k; while (k < n && !/[\s>]/.test(src[k])) k++; av = src.slice(s, k); }
        }
        if (an && !attrs.has(an)) attrs.set(an, decodeEntities(av));
        if (k === s) k++;
      }
      const el = { tag, attrs, children: [], line: ln, parent: cur, text: [] };
      cur.children.push(el); all.push(el);
      adv(k);
      if (tag === 'script' || tag === 'style') { const e = src.toLowerCase().indexOf(`</${tag}`, i); el.raw = src.slice(i, e < 0 ? n : e); adv(e < 0 ? n : e); const e2 = src.indexOf('>', i); adv(e2 < 0 ? n : e2 + 1); continue; }
      if (!selfClose && !VOID.has(tag)) cur = el;
      continue;
    }
    const e = src.indexOf('<', i + 1); const end = e < 0 ? n : e;
    const text = src.slice(i, end);
    if (text.trim()) cur.children.push({ tag: '#text', text: decodeEntities(text), line, parent: cur });
    adv(end);
  }
  return { root, all };
}
function decodeEntities(s) {
  return s.replace(/&(#x[0-9a-f]+|#[0-9]+|[a-z]+);/gi, (m, e) => {
    if (e[0] === '#') { const cp = e[1] === 'x' || e[1] === 'X' ? parseInt(e.slice(2), 16) : parseInt(e.slice(1), 10); try { return String.fromCodePoint(cp); } catch { return m; } }
    const map = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: ' ', mdash: '—', ndash: '–', hellip: '…', rarr: '→', larr: '←', middot: '·', copy: '©', times: '×' };
    return map[e.toLowerCase()] ?? m;
  });
}
const textOf = el => {
  if (el.tag === '#text') return el.text;
  if (el.tag === 'script' || el.tag === 'style' || el.tag === 'svg') return '';
  return (el.children || []).map(textOf).join(' ');
};
const clean = s => String(s || '').replace(/\s+/g, ' ').trim();
const slug = (s, max = 60) => clean(s).toLowerCase().normalize('NFKD').replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, max).replace(/-+$/g, '') || 'x';

// ---------------------------------------------------------------- the frontend extractor (call pass etc.)
function surfaceOfFile(rel) {
  if (rel.startsWith('desktop/src/remote-page/')) return 'remote';
  if (rel.startsWith('tui/')) return 'tui';
  if (rel.startsWith('internal/web/static/')) return 'web';
  if (rel.startsWith('ide/')) return 'ide';
  return 'desktop';
}
function uiId(F, sel) { return `ui:${surfaceOfFile(F.rel)}#${sel}`; }
// path templates a route regex literal matches: literal segments, `([^/]+)`-style groups as {},
// alternation groups of words as one route each ({path, alt} with alt the last alternation word)
function regexRoutes(src) {
  const m = /^\/\^(.*)\$\/[a-z]*$/.exec(src); if (!m) return [];
  const body = m[1]; let acc = [{ path: '', alt: '' }]; let i = 0;
  while (i < body.length) {
    const c = body[i];
    if (c === '\\' && body[i + 1] === '/') { acc = acc.map(a => ({ ...a, path: a.path + '/' })); i += 2; continue; }
    if (c === '(') {
      const e = body.indexOf(')', i); if (e < 0) return [];
      const g = body.slice(i + 1, e).replace(/^\?:/, ''); i = e + 1;
      if (body[i] === '?' || body[i] === '*') return [];
      if (/^[A-Za-z0-9_-]+(\|[A-Za-z0-9_-]+)+$/.test(g) || /^[A-Za-z0-9_-]+$/.test(g)) { const alts = g.split('|'); const nx = []; for (const a of acc) for (const w of alts) nx.push({ path: a.path + w, alt: w }); acc = nx; continue; }
      if (/^(\[\^\/\]|\\w|\.|\[[^\]]+\])[+*]$/.test(g)) { acc = acc.map(a => ({ ...a, path: a.path + '{}' })); continue; }
      return [];
    }
    if (/[A-Za-z0-9_.-]/.test(c)) { if (c === '.') return []; acc = acc.map(a => ({ ...a, path: a.path + c })); i++; continue; }
    return [];
  }
  return acc.filter(a => a.path.startsWith('/'));
}
function selectorToUi(sel) {
  sel = String(sel).trim();
  let m = /^#([A-Za-z_][\w-]*)/.exec(sel); if (m) return m[1];
  m = /#([A-Za-z_][\w-]*)/.exec(sel); if (m) return m[1];
  m = /\[([\w-]+)\s*=\s*["']?([^"'\]]+)["']?\]/.exec(sel); if (m) return `[${m[1]}=${m[2]}]`;
  return null;
}
function keyCombo(mods, key) {
  const ms = MOD_ORDER.filter(m => mods.has(m));
  let k = key;
  if (k.length === 1) k = k === ' ' ? 'Space' : k.toUpperCase();
  return [...ms, k].join('+');
}

function extractFrontend(G, F) {
  const { T, n, isP, isId, splitArgs, chainBack, callOpenAfter, scanExprEnd, tokText, pureChain } = F.H;
  const rel = F.rel; const surface = surfaceOfFile(rel);
  const nodeFor = d => {
    if (!d || d === F.moduleDef) return G.node(F.moduleDef.id, 'jsfunc', `${rel}#<module>`, rel, 1, { jsKind: 'module' }).id;
    const D = FILES.get(d.file);
    return G.node(d.id, 'jsfunc', d.qual, d.file, d.line, { jsKind: d.kind, exported: d.exportedFlag || undefined }).id;
  };
  const siteNode = i => nodeFor(siteOf(F, i));
  const line = i => T[i]?.line ?? 0;
  const unresolved = (nm, i, kind = 'uses', reason) => {
    const id = `js:?unresolved#${nm}`;
    G.node(id, 'jsfunc', nm, '', 0, { unresolved: true, reason: reason ? [reason] : undefined });
    G.edge(siteNode(i), id, kind, rel, line(i));
  };
  const uiNode = (sel, i, props) => G.node(uiId(F, sel), 'ui', sel, rel, line(i), { declared: false, ...props, weakFile: undefined });
  const handlerTarget = (a, b, env) => {
    if (a == null) return null;
    if (F.synthAt.has(a)) return F.synthAt.get(a);
    if (F.defAt.has(a)) return F.defAt.get(a);
    if (a === b && isId(a)) {
      const v = env && env.get(T[a].v);
      if (v && v.def) return v.def;
      if (v && v.ref) { const SF = FILES.get(v.srcFile) || F; const r = resolveRef(SF, v.ref, v.keyIdx ?? SF.toks.length - 1); if (r && r.type === 'def') return r.def; }
      const r = resolveRef(F, T[a].v, a); if (r && r.type === 'def') return r.def;
      return null;
    }
    const pc = pureChain(a, b);
    if (pc) { const r = resolveChain(F, pc, a); if (r && r.type === 'def') return r.def; }
    return null;
  };
  // the `id` prop of a builder call's options object (`{id: 'x'}` or shorthand `{id}`), or null
  const builderIdProp = (args, env) => {
    for (const [a, b] of args) if (isP(a, '{') && T[a].m === b) for (let k = a + 1; k < b; k++) {
      if ((T[k].t === 'id' || T[k].t === 'str') && T[k].v === 'id' && (isP(k - 1, '{') || isP(k - 1, ','))) {
        let v = null;
        if (isP(k + 1, ':')) v = evalStrings(F, k + 2, scanExprEnd(k + 2), env);
        else if (T[k].t === 'id' && (isP(k + 1, ',') || isP(k + 1, '}'))) v = evalStrings(F, k, k, env);
        if (v && v.length === 1) return v[0].replace(/\u0001/g, '*');
      }
      const tk = T[k]; if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
    }
    return null;
  };
  // element variable resolution: receiver -> ui selector
  const uiOfCallAt = (open, env = null) => {
    const ci = open - 1; if (!isId(ci)) return null;
    const nm = T[ci].v; const args = splitArgs(open);
    const isMember = isP(ci - 1, '.') || isP(ci - 1, '?.');
    let getter = null;
    if (nm === 'getElementById') getter = 'id';
    else if (nm === 'querySelector' || nm === 'querySelectorAll' || nm === 'closest') getter = 'sel';
    else if (!isMember) { const r = resolveRef(F, nm, ci); if (r && r.type === 'def' && FILES.get(r.def.file).getters.has(r.def)) getter = FILES.get(r.def.file).getters.get(r.def); }
    if (getter && args[0]) {
      const vals = evalStrings(F, args[0][0], args[0][1], env);
      if (!vals || vals.length !== 1) return { dynamic: true };
      const v = vals[0].replace(/\u0001/g, '*');
      if (getter === 'id') return { sel: v };
      const s = selectorToUi(v); return s ? { sel: s } : { dynamic: true, raw: v };
    }
    // builder call with id prop
    if (!isMember) {
      const r = resolveRef(F, nm, ci);
      if (r && r.type === 'def' && FILES.get(r.def.file).builders?.has(r.def)) {
        const idv = builderIdProp(args, env);
        if (idv) return { sel: idv };
        return { builder: nm };
      }
      if (nm === 'createElement' || nm === 'createElementNS') return { created: true };
    }
    if (nm === 'createElement') return { created: true };
    return null;
  };
  // the alias record of a (possibly dotted) name visible at i: declared before i, inside a
  // function that encloses i (or at module level)
  const aliasAt = (name, i) => {
    const al = F.aliases.get(name); if (!al) return null;
    let rec = null;
    for (const r of al) {
      if (r.idx > i) continue;
      const s = F.site[r.idx]; if (s && !(s.start <= i && i <= s.end)) continue;
      if (!rec || r.idx > rec.idx) rec = r;
    }
    return rec;
  };
  const uiOfReceiver = (ch, i, env = null, depth = 0) => {
    if (ch.recvClose != null) { const open = T[ch.recvClose].m; if (open != null && isP(open, '(')) return uiOfCallAt(open, env); return null; }
    const segs = ch.segs.slice(0, -1);
    if (segs.length === 1) {
      const v = segs[0];
      if (v === 'document' || v === 'window') return { sel: v };
      // a loop variable: the element the current item names (`for (const [select] of [[s.pickMode], ...])`)
      if (env && env.has(v) && depth < 3) {
        const e = env.get(v);
        if (e.chain && FILES.get(e.srcFile) === F) return uiOfReceiver({ segs: [...e.chain, '_'] }, e.idx, null, depth + 1);
        if (e.ref && FILES.get(e.srcFile) === F) return uiOfReceiver({ segs: [e.ref, '_'] }, e.idx, null, depth + 1);
        if (e.expr && FILES.get(e.srcFile) === F) { const [a, b] = e.expr; let c = a; while (c < b && (isId(c) || isP(c, '.'))) c++; if (isP(c, '(') && T[c].m === b) { const u = uiOfCallAt(c, null); if (u) return u.sel ? u : { ...u, dyn: v }; } }
        return { dyn: v };
      }
      const rec = aliasAt(v, i);
      if (rec && rec.type === 'call' && rec.open != null) { const u = uiOfCallAt(rec.open, env); if (u) return u.sel ? u : { ...u, dyn: v }; }
      return { dyn: v };
    }
    if (segs.length === 2 && (segs[0] === 'document' && (segs[1] === 'body' || segs[1] === 'documentElement'))) return { sel: 'document' };
    if (segs.length >= 2) {
      // s.pickMode = el('select', {...}) recorded under the dotted name
      const rec = aliasAt(segs.join('.'), i);
      if (rec && rec.type === 'call' && rec.open != null) { const u = uiOfCallAt(rec.open, env); if (u && u.sel) return u; }
      // els.cancelBtn where const els = {cancelBtn: $('#cancel-btn'), ...}
      if (segs.length === 2) {
        const r = resolveRef(F, segs[0], i);
        if (r && r.type === 'obj' && r.def.file === F.rel && r.def.entries) {
          const e = r.def.entries.find(x => x.key === segs[1]);
          if (e && e.valueStart != null && e.valueEnd != null) { let c = e.valueStart; while (c < e.valueEnd && (isId(c) || isP(c, '.'))) c++; if (isP(c, '(') && T[c].m === e.valueEnd) { const u = uiOfCallAt(c, null); if (u && u.sel) return u; } }
        }
      }
    }
    if (segs.length) return { dyn: segs.join('.') };
    return null;
  };
  const dynUi = (i, label) => `dyn:${path.posix.basename(rel)}:${siteOf(F, i).qual}/${label}`;
  const PICK = new Set(['find', 'findLast', 'at']);
  const elementMembers = (ch, segs, i, name) => {
    let arr = null, pick = null;
    const arrayAt = (chainSegs, at) => { if (!chainSegs.length) return null; const t = resolveChain(F, chainSegs, at); return t && t.type === 'obj' && t.def.kind === 'array' && t.def.elements ? t.def : null; };
    if (ch.recvClose != null) {
      const o = T[ch.recvClose].m;
      if (isP(ch.recvClose, ')') && o != null && isId(o - 1) && PICK.has(T[o - 1].v) && isP(o - 2, '.')) { const c2 = chainBack(o - 1); if (!c2.dynamic) { arr = arrayAt(c2.segs.slice(0, -1), o - 1); pick = o; } }
      else if (isP(ch.recvClose, ']') && o != null && isId(o - 1)) { const c2 = chainBack(o - 1); if (!c2.dynamic) arr = arrayAt(c2.segs, o - 1); }
    } else if (segs.length === 2) {
      const rec = aliasAt(segs[0], i);
      if (rec && rec.type === 'call' && PICK.has(rec.chain[rec.chain.length - 1])) { arr = arrayAt(rec.chain.slice(0, -1), rec.idx); pick = rec.open; }
    }
    if (!arr) return [];
    // find(t => t.id === V): when V evaluates (loop items included), only the elements whose key matches
    let want = null;
    if (pick != null && T[pick].m != null) {
      const a0 = splitArgs(pick)[0];
      if (a0 && isId(a0[0]) && isP(a0[0] + 1, '=>') && isId(a0[0] + 2, T[a0[0]].v) && isP(a0[0] + 3, '.') && isId(a0[0] + 4) && (isP(a0[0] + 5, '===') || isP(a0[0] + 5, '=='))) {
        const key = T[a0[0] + 4].v; const vals = new Set(); let ok = true;
        for (const env of tuplesAt(F, pick)) { const vs = evalStrings(F, a0[0] + 6, a0[1], env); if (!vs || vs.some(v => v.includes('\u0001'))) { ok = false; break; } vs.forEach(v => vals.add(v)); }
        if (ok && vals.size) want = { key, vals };
      }
    }
    const out = [];
    for (const e of arr.elements) {
      const o = e.desc?.def; if (!o || o.kind !== 'object') continue;
      if (want) { const ke = o.entries?.find(x => x.key === want.key); if (!ke || ke.desc?.str === undefined || !want.vals.has(ke.desc.str)) continue; }
      const m = memberOf({ type: 'obj', def: o }, name);
      if (m && m.type === 'def' && !out.includes(m.def)) out.push(m.def);
    }
    return out;
  };
  // functions an inline handler reaches through loop variables bound to them
  // (`() => run()` while run walks the values of an id -> handler map)
  const loopDefsIn = (h, env) => {
    const out = [];
    if (!h || !env || !env.size || FILES.get(h.file) !== F) return out;
    for (let k = h.bodyStart ?? h.start; k <= h.end; k++) {
      if (!isId(k) || isP(k - 1, '.') || isP(k - 1, '?.') || !env.has(T[k].v)) continue;
      const v = env.get(T[k].v); let d = null;
      if (v.def && FUNCISH.has(v.def.kind)) d = v.def;
      else if (v.ref) { const SF = FILES.get(v.srcFile) || F; const r = resolveRef(SF, v.ref, v.keyIdx ?? v.idx ?? SF.toks.length - 1); if (r && r.type === 'def') d = r.def; }
      if (d && !out.includes(d)) out.push(d);
    }
    return out;
  };
  const bindKeys = (uiSel, handler, mode) => {
    // scan if-conditions in the handler for key combos
    if (!handler || !FUNCISH.has(handler.kind)) return;
    const HF = FILES.get(handler.file); if (HF !== F) return;
    const ps = paramNames(F, handler);
    const p0 = ps[0], p1 = ps[1];
    for (let k = handler.bodyStart ?? handler.start; k <= handler.end; k++) {
      if (!(isId(k, 'if') && isP(k + 1, '(') && T[k + 1].m != null)) continue;
      const a = k + 2, b = T[k + 1].m - 1; const mods = new Set(); const keys = [];
      for (let j = a; j <= b; j++) {
        if (mode === 'tui') {
          if (isId(j, p1) && isP(j + 1, '.') && isId(j + 2)) { const pr = T[j + 2].v; if (TUI_MODS[pr] && !isP(j - 1, '!')) mods.add(TUI_MODS[pr]); if (TUI_SPECIAL[pr] && !isP(j - 1, '!')) keys.push(TUI_SPECIAL[pr]); }
          if (isId(j, p0) && (isP(j + 1, '===') || isP(j + 1, '==')) && T[j + 2]?.t === 'str') keys.push(T[j + 2].v);
          if (T[j].t === 'str' && (isP(j + 1, '===') || isP(j + 1, '==')) && isId(j + 2, p0)) keys.push(T[j].v);
        } else {
          if (isId(j, p0) && isP(j + 1, '.') && isId(j + 2)) {
            const pr = T[j + 2].v;
            if (DOM_MODS[pr] && !isP(j - 1, '!')) mods.add(DOM_MODS[pr]);
            if ((pr === 'key' || pr === 'code') && (isP(j + 3, '===') || isP(j + 3, '==')) && T[j + 4]?.t === 'str') keys.push(T[j + 4].v.replace(/^Key([A-Z])$/, '$1'));
          }
        }
      }
      for (const key of keys) {
        const combo = keyCombo(mods, key);
        const kid = `${uiSel}/key:${combo}`;
        G.node(uiId(F, kid), 'ui', `${uiSel} ${combo}`, rel, line(k), { combo, uiKind: 'key' });
        G.edge(uiId(F, uiSel), uiId(F, kid), 'contains', rel, line(k));
        G.edge(uiId(F, kid), nodeFor(handler), 'binds', rel, line(k));
      }
    }
  };
  const emitEventPayloads = (args, i) => {
    for (const [a, b] of args) {
      if (!(isP(a, '{') && T[a].m === b)) continue;
      for (let k = a + 1; k < b; k++) {
        const tk = T[k];
        if ((tk.t === 'id' || tk.t === 'str') && tk.v === 'type' && isP(k + 1, ':') && (isP(k - 1, '{') || isP(k - 1, ',')) && T[k + 2]?.t === 'str' && F.H.endsExprAt(k + 3)) {
          const ev = T[k + 2].v; G.node(`event:${ev}`, 'event', ev, rel, line(k), { via: ['{type} payload'] }); G.edge(siteNode(i), `event:${ev}`, 'emits', rel, line(k));
        }
        if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
      }
    }
  };
  const rpcReceiverOK = (ch, i) => {
    if (surface === 'tui') return true;
    const segs = ch.segs.slice(0, -1);
    if (!segs.length) return false;
    const last = segs[segs.length - 1];
    if (/backend$/i.test(last) || /client$/i.test(last)) return true;
    if (last === 'this') { const c = F.cont[i]; return !!(c && c.kind === 'class' && /Backend|Client/.test(c.local)); }
    return false;
  };
  const cfgWrite = (key, i, value) => {
    G.node(`cfg:${key}`, 'cfg', key, rel, line(i), value ? { values: [value] } : undefined);
    G.edge(siteNode(i), `cfg:${key}`, 'writes_cfg', rel, line(i));
  };
  const flattenPatch = (o, prefix, i) => {
    const end = T[o].m; let k = o + 1; let any = false;
    while (k < end) {
      const tk = T[k];
      if ((tk.t === 'id' || tk.t === 'str') && isP(k + 1, ':') && (isP(k - 1, '{') || isP(k - 1, ','))) {
        const key = prefix ? `${prefix}.${tk.v}` : tk.v;
        if (isP(k + 2, '{') && T[k + 2].m != null) { flattenPatch(k + 2, key, i); k = T[k + 2].m + 1; any = true; continue; }
        cfgWrite(key, k, tokText(k + 2, scanExprEnd(k + 2))); any = true; k = scanExprEnd(k + 2) + 1; continue;
      }
      if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) { k = tk.m + 1; continue; } }
      k++;
    }
    return any;
  };
  // patch: someBuilder(['a', 'b'], value) -> a.b
  const patchFromPathCall = (v, k) => {
    if (!(isId(v) && isP(v + 1, '(') && isP(v + 2, '[') && T[v + 2].m != null)) return false;
    const ws = [];
    for (let q = v + 3; q < T[v + 2].m; q++) { if (T[q].t === 'str') ws.push(T[q].v); else if (!isP(q, ',')) return false; }
    if (!ws.length) return false;
    cfgWrite(ws.join('.'), k, tokText(v, scanExprEnd(v)));
    return true;
  };
  const forwardEdge = (kind, v, k) => {
    if (v.includes('\u0001')) return;
    if (kind === 'rpc' && (RPC_RE.test(v) || /^[a-z][\w.\-]*$/.test(v))) { G.node(`rpc:${v}`, 'rpc', v, rel, line(k)); G.edge(siteNode(k), `rpc:${v}`, 'invokes', rel, line(k)); }
    if (kind === 'tool' && /^[a-z][a-z0-9_]*$/.test(v)) { G.node(`tool:${v}`, 'tool', v, rel, line(k)); G.edge(siteNode(k), `tool:${v}`, 'invokes', rel, line(k)); }
  };
  let invokesConfigUpdate = false;
  const isCliRunnerDef = d => d && (d.local === 'runOverkill' || d.local === 'runCli' || FILES.get(d.file).cliRunners.has(d));

  // ---- module node always
  nodeFor(F.moduleDef);

  // ---- HTTP routes of local servers (desktop remote/trigger servers)
  const hasServer = F.toks.some((t, k) => t.t === 'id' && t.v === 'createServer');
  // regex routes: /^\/api\/sessions\/([^/]+)\/(events|send)$/.exec(p) -> /api/sessions/{}/events, ...
  // The method of each alternative comes from `<x> === 'events' && method === 'GET'` in the same
  // function, else from a `method !== 'POST'` guard there, else ANY.
  if (hasServer) for (let i = 0; i < n; i++) {
    if (T[i].t !== 're' || !(isP(i + 1, '.') && (isId(i + 2, 'exec') || isId(i + 2, 'test')) && isP(i + 3, '('))) continue;
    const arg = splitArgs(i + 3)[0]; const pc = arg ? pureChain(arg[0], arg[1]) : null;
    if (!pc || !['p', 'pathname', 'path', 'url', 'route'].includes(pc[pc.length - 1])) continue;
    const routes = regexRoutes(T[i].v); if (!routes.length) continue;
    const fn = siteOf(F, i); const fa = fn.bodyStart ?? fn.start, fb = fn.end;
    let guard = null;
    for (let k = i; k <= fb; k++) if (isId(k, 'method') && isP(k + 1, '!==') && T[k + 2]?.t === 'str') { guard = T[k + 2].v; break; }
    for (const r of routes) {
      let method = null;
      for (let k = fa; k <= fb && !method; k++) {
        if (!(T[k].t === 'str' && T[k].v === r.alt && r.alt && (isP(k - 1, '===') || isP(k + 1, '===')))) continue;
        let a = k; while (a > fa && !(isP(a, '(') && T[a].m > k)) a--;
        for (let j = a; j <= (T[a].m ?? k); j++) if (isId(j, 'method') && isP(j + 1, '===') && T[j + 2]?.t === 'str') { method = T[j + 2].v; break; }
      }
      method ||= guard || 'ANY';
      const hid = `http:${method} ${r.path}`;
      G.node(hid, 'http', `${method} ${r.path}`, rel, line(i), { server: 'desktop-local' });
      G.edge(hid, siteNode(i), 'registers', rel, line(i));
    }
  }

  for (let i = 0; i < n; i++) {
    if (F.inType[i]) continue;
    const t = T[i];
    // ------------------------------------------------ comparisons: events, http routes
    if (t.t === 'p' && (t.v === '===' || t.v === '==' || t.v === '!==' || t.v === '!=')) {
      let strIdx = -1, other = -1;
      if (T[i + 1]?.t === 'str') { strIdx = i + 1; other = i - 1; } else if (T[i - 1]?.t === 'str') { strIdx = i - 1; other = i + 1; }
      if (strIdx >= 0 && isId(other)) {
        const v = T[strIdx].v;
        let recv = null, prop = T[other].v;
        if (other === i - 1 && (isP(other - 1, '.') || isP(other - 1, '?.')) && isId(other - 2)) recv = T[other - 2].v;
        if (other === i + 1 && (isP(other + 1, '.') || isP(other + 1, '?.')) && isId(other + 2)) { recv = prop; prop = T[other + 2].v; }
        const bareType = recv === null && !(other === i - 1 ? (isP(other - 1, '.') || isP(other - 1, '?.')) : false) && !(other === i + 1 && (isP(other + 1, '.') || isP(other + 1, '?.')));
        const chStart = other === i - 1 ? chainBack(other).start : other;
        if (prop === 'type' && v && /^[A-Za-z][\w.:-]*$/.test(v) && (bareType || EVENT_RECV.has(recv)) && !isId(chStart - 1, 'typeof')) {
          if (bareType) WEAK_EVENTS.push({ G, v, from: siteNode(i), rel, line: line(i) });
          else { G.node(`event:${v}`, 'event', v, rel, line(i), { via: [`${recv}.type`] }); G.edge(siteNode(i), `event:${v}`, 'listens', rel, line(i)); }
        }
        if (hasServer && v.startsWith('/') && (prop === 'p' || prop === 'pathname' || prop === 'path' || prop === 'url' || prop === 'route')) {
          // find method in the same parenthesized condition
          let a = i, b = i; while (a > 0 && !(isP(a, '(') && T[a].m > i)) a--; b = T[a]?.m ?? i;
          let method = 'ANY';
          for (let k = a; k <= b; k++) if (isId(k, 'method') && (isP(k + 1, '===') || isP(k + 1, '==')) && T[k + 2]?.t === 'str') method = T[k + 2].v;
          const hid = `http:${method} ${v}`;
          G.node(hid, 'http', `${method} ${v}`, rel, line(i), { server: 'desktop-local' });
          G.edge(hid, siteNode(i), 'registers', rel, line(i));
        }
      }
      continue;
    }
    if (t.t === 'id' && t.v === 'case' && T[i + 1]?.t === 'str') {
      // find enclosing switch discriminant
      let k = i; let depth = 0;
      while (k > 0) { k--; const tk = T[k]; if (tk.t === 'p' && tk.v === '}' ) { if (tk.m != null) k = tk.m; continue; } if (tk.t === 'p' && tk.v === '{') { if (isP(k - 1, ')') && T[k - 1].m != null && isId(T[k - 1].m - 1, 'switch')) break; depth++; if (depth > 0) { k = -1; break; } } }
      if (k > 0) {
        const open = T[k - 1].m; const a = open + 1, b = k - 2;
        const segs = pureChain(a, b);
        if (segs && segs[segs.length - 1] === 'type' && (segs.length === 1 || EVENT_RECV.has(segs[segs.length - 2]))) {
          const v = T[i + 1].v; G.node(`event:${v}`, 'event', v, rel, line(i), { via: [`switch ${segs.join('.')}`] }); G.edge(siteNode(i), `event:${v}`, 'listens', rel, line(i));
        }
      }
      continue;
    }
    // ------------------------------------------------ JSX
    if (t.t === 'jsxopen' && t.v) {
      const nm = t.v;
      if (/^[A-Z]/.test(nm) && !INK_BUILTIN.has(nm)) {
        const r = nm.includes('.') ? resolveChain(F, nm.split('.'), i) : resolveRef(F, nm, i);
        if (r && r.type === 'def') {
          const child = r.def; const childUi = COMPONENT_UI.get(child) || null;
          G.edge(siteNode(i), nodeFor(child), 'uses', rel, line(i));
          if (childUi) {
            G.edge(siteNode(i), childUi, 'renders', rel, line(i));
            const parentUi = COMPONENT_UI.get(siteOf(F, i)) || COMPONENT_UI.get(componentOwner(siteOf(F, i)));
            if (parentUi) G.edge(parentUi, childUi, 'contains', rel, line(i));
            // handler props
            for (let k = i + 1; k < n && T[k].t !== 'jsxgt' && T[k].t !== 'jsxselfclose'; k++) {
              if (T[k].t === 'jsxattr' && /^on[A-Z]/.test(T[k].v) && isP(k + 1, '{') && T[k + 1].m != null) {
                const h = handlerTarget(k + 2, T[k + 1].m - 1, null);
                if (h) G.edge(childUi, nodeFor(h), 'binds', rel, line(k));
              }
              if (isP(k, '{') && T[k].m != null) k = T[k].m;
            }
          }
        } else if (!r || r.type !== 'external') { /* unknown component */ }
      }
      continue;
    }
    // keywords are names too after a dot (backend.get('/api/goal'), map.delete(k))
    if (t.t !== 'id' || (KEYWORDS.has(t.v) && !isP(i - 1, '.') && !isP(i - 1, '?.'))) continue;
    if (F.declNames.has(i)) continue;
    const isMember = isP(i - 1, '.') || isP(i - 1, '?.');
    const open = callOpenAfter(i);
    const name = t.v;
    if (open < 0) {
      // ---- non-call references
      if (isMember) {
        // DOM on* = handler / .id = 'x' / .innerHTML = `...`
        if (isP(i + 1, '=') && /^on[a-z]+$/.test(name)) {
          const ch = chainBack(i); const u = uiOfReceiver(ch, i);
          const h = F.synthAt.get(i + 2) || handlerTarget(i + 2, scanExprEnd(i + 2), null);
          const sel = u?.sel || dynUi(i, (u?.dyn || 'el'));
          uiNode(sel, i, u?.sel ? undefined : { dynamic: true });
          if (h) { G.edge(uiId(F, sel), nodeFor(h), 'binds', rel, line(i)); if (name === 'onkeydown' || name === 'onkeyup') bindKeys(sel, h, 'dom'); }
          continue;
        }
        if (isP(i + 1, '=') && name === 'id' && (T[i + 2]?.t === 'str' || T[i + 2]?.t === 'tplstart')) {
          const v = evalStrings(F, i + 2, scanExprEnd(i + 2), null);
          if (v && v.length === 1) { const sel = v[0].replace(/\u0001/g, '*'); uiNode(sel, i, { created: true }); G.edge(siteNode(i), uiId(F, sel), 'renders', rel, line(i)); }
          continue;
        }
        if (!isP(i + 1, '.') && !isP(i + 1, '?.') && !isP(i + 1, '=')) {
          const chp = chainBack(i);
          if (!chp.dynamic && chp.segs.length >= 2) { const r = resolveChain(F, chp.segs, i); if (r && r.type === 'preload' && PRELOAD_PATHS.has(r.path)) { G.node(`preload:${r.path}`, 'preload', r.path, PRELOAD_PATHS.get(r.path).file, PRELOAD_PATHS.get(r.path).line, { declared: true }); G.edge(siteNode(i), `preload:${r.path}`, 'invokes', rel, line(i)); continue; } }
        }
        if ((name === 'innerHTML' || name === 'outerHTML') && isP(i + 1, '=')) {
          const e = scanExprEnd(i + 2); const vals = evalStrings(F, i + 2, e, null) || [];
          for (const v of vals) for (const m of v.matchAll(/\b(id|data-action|data-page)\s*=\s*["']([^"'\u0001]+)["']/g)) { const sel = m[1] === 'id' ? m[2] : `[${m[1]}=${m[2]}]`; uiNode(sel, i, { created: true }); G.edge(siteNode(i), uiId(F, sel), 'renders', rel, line(i)); }
          continue;
        }
        continue;
      }
      // bare reference
      if (isP(i + 1, ':') && (isP(i - 1, '{') || isP(i - 1, ','))) {
        // object key (not shorthand). Skip unless value-less (shorthand handled below)
        // {command: <overkill executable>, args: ['claude', 'mcp']}: a process spec (MCP server entries)
        if (name === 'args') {
          let o = i - 1; while (o > 0 && !(isP(o, '{') && T[o].m > i)) { const tk = T[o]; if (tk.t === 'p' && (tk.v === '}' || tk.v === ')' || tk.v === ']') && tk.m != null) o = tk.m; o--; }
          if (isP(o, '{')) {
            let exe = false;
            for (let k = o + 1; k < T[o].m; k++) {
              if (isId(k, 'command') && isP(k + 1, ':') && (isP(k - 1, '{') || isP(k - 1, ','))) { const e = scanExprEnd(k + 2); const pc = pureChain(k + 2, e); if (pc && EXE_RE.test(pc[pc.length - 1])) exe = true; }
              const tk = T[k]; if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
            }
            if (exe) for (const env of tuplesAt(F, i)) for (const words of cliWordLists(F, i + 2, scanExprEnd(i + 2), env)) { const cid = `cli:overkill ${words.join(' ')}`; G.node(cid, 'cli', `overkill ${words.join(' ')}`, rel, line(i)); G.edge(siteNode(i), cid, 'launches', rel, line(i)); }
          }
        }
        continue;
      }
      if (isP(i - 1, '...') || isId(i - 1, 'function') || isId(i - 1, 'class')) { if (!isP(i - 1, '...')) continue; }
      const r = resolveRef(F, name, i);
      { const c = F.cont[i]; if (c && c.kind === 'object' && c.exportish) continue; }
      if (F.exportsObj && i >= F.exportsObj.start && i <= F.exportsObj.end) continue;
      if (r && (r.type === 'def' || r.type === 'class' || (r.type === 'obj' && r.def.holdsFn))) {
        const target = r.def; if (target === siteOf(F, i)) continue;
        G.edge(siteNode(i), nodeFor(target), 'uses', rel, line(i));
        if (r.type === 'obj' && TABLE_TARGETS.has(target)) for (const tid of TABLE_TARGETS.get(target)) G.edge(siteNode(i), tid, 'uses', rel, line(i));
      } else if (r && r.type === 'obj' && TABLE_TARGETS.has(r.def)) {
        for (const tid of TABLE_TARGETS.get(r.def)) G.edge(siteNode(i), tid, 'uses', rel, line(i));
      }
      continue;
    }
    // ================================================ calls
    STATS.callSites++;
    const close = T[open].m; const args = splitArgs(open);
    const ch = isMember ? chainBack(i) : { segs: [name], start: i };
    const segs = ch.segs; const recv = segs.length > 1 ? segs[segs.length - 2] : null;
    let handled = false;
    // ---- IPC registration
    const bareDef = !isMember ? lookupBinding(F, name, i) : null;
    if ((bareDef && F.registrars.has(bareDef)) || (isMember && recv === 'ipcMain' && (name === 'handle' || name === 'on' || name === 'handleOnce' || name === 'once'))) {
      const enclosing = siteOf(F, i);
      const isParamForward = enclosing && F.registrars.has(enclosing);
      if (!isParamForward && args[0]) {
        for (const env of tuplesAt(F, i)) {
          const chans = evalStrings(F, args[0][0], args[0][1], env);
          const h = args[1] ? handlerTarget(args[1][0], args[1][1], env) : null;
          if (!chans) { STATS.ipcDynamic++; unresolved(`ipc:${tokText(args[0][0], args[0][1])}`, i, 'invokes'); continue; }
          for (const c of chans) {
            if (c.includes('\u0001')) { STATS.ipcDynamic++; unresolved(`ipc:${c.replace(/\u0001/g, '*')}`, i, 'invokes'); continue; }
            G.node(`ipc:${c}`, 'ipc', c, rel, line(i), { registered: true });
            REGISTERED_IPC.set(c, { file: rel, line: line(i) });
            if (h) G.edge(`ipc:${c}`, nodeFor(h), 'handles', rel, line(i));
            else if (args[1]) { const hid = `js:?unresolved#ipc-handler:${c}`; G.node(hid, 'jsfunc', `ipc-handler:${c}`, '', 0, { unresolved: true }); G.edge(`ipc:${c}`, hid, 'handles', rel, line(i)); }
          }
        }
      }
      handled = !!bareDef ? false : true;
    }
    // ---- ipcRenderer / webContents
    if (isMember && recv === 'ipcRenderer' && !F.isPreload && args[0]) {
      const chans = evalStrings(F, args[0][0], args[0][1], tuplesAt(F, i)[0]) || [];
      for (const c of chans) { if (c.includes('\u0001')) continue; G.node(`ipc:${c}`, 'ipc', c, rel, line(i)); G.edge(siteNode(i), `ipc:${c}`, name === 'on' || name === 'once' ? 'listens' : 'invokes', rel, line(i)); }
      handled = true;
    }
    if (isMember && name === 'send' && segs.includes('webContents') && args[0]) {
      const chans = evalStrings(F, args[0][0], args[0][1], null) || [];
      for (const c of chans) { if (c.includes('\u0001')) continue; G.node(`ipc:${c}`, 'ipc', c, rel, line(i)); G.edge(siteNode(i), `ipc:${c}`, 'emits', rel, line(i)); }
      emitEventPayloads(args.slice(1), i);
      handled = true;
    }
    // ---- RPC
    if (isMember && (name === 'call' || name === 'streamCall' || name === 'callStream' || name === 'stream') && args[0] && rpcReceiverOK(ch, i)) {
      let any = false;
      for (const env of tuplesAt(F, i)) {
        const ms = evalStrings(F, args[0][0], args[0][1], env);
        if (!ms) continue;
        for (const m of ms) {
          if (!(RPC_RE.test(m) || /^[a-z][\w.\-]*$/.test(m))) continue;
          any = true;
          G.node(`rpc:${m}`, 'rpc', m, rel, line(i));
          G.edge(siteNode(i), `rpc:${m}`, 'invokes', rel, line(i));
          if ((m === 'config.update' || m === 'config.set' || m === 'config.patch') && args[1]) {
            invokesConfigUpdate = true;
            const [pa, pb] = args[1];
            if (isP(pa, '{') && T[pa].m === pb) {
              let found = false;
              for (let k = pa + 1; k < pb; k++) {
                if ((T[k].t === 'id' || T[k].t === 'str') && (isP(k - 1, '{') || isP(k - 1, ',')) && isP(k + 1, ':')) {
                  if (T[k].v === 'patch' && isP(k + 2, '{') && T[k + 2].m != null) { if (flattenPatch(k + 2, '', i)) found = true; }
                  else if (T[k].v === 'patch' && patchFromPathCall(k + 2, k)) found = true;
                  else if (T[k].v === 'patch') { STATS.cfgDynamic++; unresolved(`cfg:${tokText(k + 2, scanExprEnd(k + 2))}`, i, 'writes_cfg'); found = true; }
                  else if (T[k].v === 'key' && T[k + 2]?.t === 'str' && CFG_RE.test(T[k + 2].v)) { cfgWrite(T[k + 2].v, k, null); found = true; }
                }
                const tk = T[k]; if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
              }
              if (!found) { STATS.cfgDynamic++; unresolved(`cfg:${tokText(pa, pb)}`, i, 'writes_cfg'); }
            } else { STATS.cfgDynamic++; unresolved(`cfg:${tokText(pa, pb)}`, i, 'writes_cfg'); }
          }
        }
      }
      if (!any) {
        const enc = siteOf(F, i);
        const fwd = enc && isId(args[0][0]) && args[0][0] === args[0][1] && (enc.params || paramNames(F, enc)).includes(T[args[0][0]].v);
        if (!fwd) { STATS.rpcDynamic++; unresolved(`rpc:${tokText(args[0][0], args[0][1])}`, i, 'invokes'); }
      }
      handled = true;
    } else if (isMember && name === 'call' && args[0] && T[args[0][0]].t === 'str' && RPC_RE.test(T[args[0][0]].v)) STATS.nonBackendRpcLike++;
    // ---- forwarders: a function that passes its parameter on as an RPC method or agent tool name
    // (useSessionStatus(backend, id, 'tests.results'), memCall('tag_list', ...)) and direct tool calls
    {
      const cd = calleeDefAt(F, i, ch);
      const fws = cd ? FILES.get(cd.file).forwarders?.get(cd) : null;
      if (fws) for (const fw of fws) if (args[fw.index]) for (const env of tuplesAt(F, i)) for (const v of evalStrings(F, args[fw.index][0], args[fw.index][1], env) || []) forwardEdge(fw.kind, v, i);
      const tn = toolCallName(F, i, ch, args);
      if (tn && tn.lit) for (const env of tuplesAt(F, i)) for (const v of evalStrings(F, tn.a, tn.b, env) || []) forwardEdge('tool', v, i);
    }
    if (isMember && name === 'set' && recv === 'searchParams' && args[0] && T[args[0][0]].t === 'str' && T[args[0][0]].v === 'method' && args[1] && T[args[1][0]].t === 'str' && RPC_RE.test(T[args[1][0]].v)) {
      const m = T[args[1][0]].v; G.node(`rpc:${m}`, 'rpc', m, rel, line(i), { transport: 'stream' }); G.edge(siteNode(i), `rpc:${m}`, 'invokes', rel, line(i)); handled = true;
    }
    // ---- HTTP
    const httpEdge = (method, p, k) => {
      if (surface === 'web') {
        // pages served by the Go web server call that server's method-less ServeMux routes; a dynamic
        // segment goes to the subtree route (`/api/sessions/${id}` -> `/api/sessions/`)
        p = p.replace(/[?#].*$/, '');
        const u = p.indexOf('\u0001'); if (u >= 0) p = p.slice(0, p.lastIndexOf('/', u) + 1);
        method = 'ANY';
      }
      p = p.replace(/\u0001/g, '{}').replace(/[?#].*$/, '');
      if (!p.startsWith('/')) return;
      const hid = `http:${method} ${p}`; G.node(hid, 'http', `${method} ${p}`, rel, line(k)); G.edge(siteNode(k), hid, 'invokes', rel, line(k));
    };
    const methodFromOpts = (r, def) => { if (!r) return def; const [a, b] = r; for (let k = a; k <= b; k++) if ((isId(k, 'method') || T[k].t === 'str' && T[k].v === 'method') && isP(k + 1, ':') && T[k + 2]?.t === 'str') return T[k + 2].v.toUpperCase(); return def; };
    if (isMember && /^(get|post|put|delete|patch)$/.test(name) && args[0] && T[args[0][0]].t === 'str' && T[args[0][0]].v.startsWith('/') && recv && /backend$|client$/i.test(recv)) { httpEdge(name.toUpperCase(), T[args[0][0]].v, i); handled = true; }
    {
      const fd = bareDef || (isMember ? calleeDefAt(F, i, ch) : null);
      if (fd && FILES.get(fd.file).fetchers.has(fd) && args[0]) { const vs = evalStrings(F, args[0][0], args[0][1], null) || []; for (const v of vs) httpEdge(methodFromOpts(args[1], 'GET'), v, i); handled = true; }
    }
    if ((name === 'fetch' || name === 'loadURL') && args[0] && T[args[0][0]].t === 'tplstart') {
      const tpl = T[args[0][0]].tpl; const [es, ee] = tpl.exprs[0] || [];
      if (tpl.quasis[0] === '' && es != null && /address|origin|base/i.test(tokText(es, ee - 1)) && tpl.quasis[1]?.startsWith('/')) {
        const p = tpl.quasis.slice(1).join('\u0001'); httpEdge(name === 'loadURL' ? 'GET' : methodFromOpts(args[1], 'GET'), p, i);
      }
      handled = true;
    }
    if (name === 'EventSource' && isId(i - 1, 'new') && args[0]) { const vs = evalStrings(F, args[0][0], args[0][1], null) || []; for (const v of vs) httpEdge('GET', v, i); }
    if (name === 'URL' && isId(i - 1, 'new') && args[0] && T[args[0][0]].t === 'tplstart') {
      const tpl = T[args[0][0]].tpl; const [es, ee] = tpl.exprs[0] || [];
      if (tpl.quasis[0] === '' && es != null && /address|origin|base/i.test(tokText(es, ee - 1)) && tpl.quasis[1]?.startsWith('/')) httpEdge('GET', tpl.quasis.slice(1).join('\u0001'), i);
    }
    // ---- CLI
    {
      let runner = null;
      if (!isMember) { const r = resolveRef(F, name, i); if (r && r.type === 'def' && isCliRunnerDef(r.def)) runner = r.def; else if (name === 'runOverkill' || name === 'runCli') runner = { local: name }; }
      else if (!ch.dynamic) { const r = resolveChain(F, segs, i); if (r && r.type === 'def' && isCliRunnerDef(r.def)) runner = r.def; }
      let lists = [];
      const la = launchArgs(F, i);
      if (la) for (const env of tuplesAt(F, i)) lists.push(...cliWordLists(F, la.args[0], la.args[1], env));
      else if (runner) for (const [a, b] of args) { for (const env of tuplesAt(F, i)) lists.push(...cliWordLists(F, a, b, env)); if (lists.length) break; }
      for (const words of lists) { const cid = `cli:overkill ${words.join(' ')}`; G.node(cid, 'cli', `overkill ${words.join(' ')}`, rel, line(i)); G.edge(siteNode(i), cid, la && la.long ? 'launches' : 'invokes', rel, line(i)); }
    }
    // ---- DOM lookups
    {
      const u = uiOfCallAt(open);
      const lookup = name === 'getElementById' || name === 'querySelector' || name === 'querySelectorAll' || name === 'closest' || (!isMember && bareDef && F.getters.has(bareDef));
      if (u && u.sel && lookup) {
        uiNode(u.sel, i); G.edge(siteNode(i), uiId(F, u.sel), 'renders', rel, line(i)); handled = true;
      } else if (u && u.dynamic && lookup && name !== 'closest') { STATS.uiDynamicSelectors++; handled = true; }
      // a lookup inside a loop also names each item's element: $(`team-tab-${name}`) over ['tasks', ...]
      if (lookup && u && (u.sel || u.dynamic)) {
        const envs = tuplesAt(F, i);
        if (envs.length > 1 || envs[0].size) for (const env of envs) { const ue = uiOfCallAt(open, env); if (ue && ue.sel && ue.sel !== u.sel && !ue.sel.includes('*')) { uiNode(ue.sel, i); G.edge(siteNode(i), uiId(F, ue.sel), 'renders', rel, line(i)); } }
      }
    }
    // ---- addEventListener / emitter
    if (isMember && name === 'addEventListener' && args[1]) {
      const evt = T[args[0][0]].t === 'str' ? T[args[0][0]].v : 'event';
      const envs = tuplesAt(F, i);
      const u = uiOfReceiver(ch, i);
      const h = handlerTarget(args[1][0], args[1][1], envs[0]);
      let sel = u?.sel;
      if (!sel) sel = dynUi(i, u?.dyn || (u?.builder ? `${u.builder}` : 'el'));
      uiNode(sel, i, u?.sel ? undefined : { dynamic: true });
      if (!u?.sel || u.created) G.edge(siteNode(i), uiId(F, sel), 'renders', rel, line(i));
      if (h) { G.edge(uiId(F, sel), nodeFor(h), 'binds', rel, line(i)); if (evt === 'keydown' || evt === 'keyup' || evt === 'keypress') bindKeys(sel, h, 'dom'); }
      // inside loops: the element each item names, bound to the item's handler (SIDE_ACTIONS-style id -> handler maps)
      if (envs.length > 1 || envs[0].size) for (const env of envs) {
        const ue = uiOfReceiver(ch, i, env);
        if (!ue?.sel || ue.sel === sel) continue;
        uiNode(ue.sel, i);
        G.edge(siteNode(i), uiId(F, ue.sel), 'renders', rel, line(i));
        const he = handlerTarget(args[1][0], args[1][1], env);
        for (const hd of [he, ...loopDefsIn(he, env)]) if (hd) { G.edge(uiId(F, ue.sel), nodeFor(hd), 'binds', rel, line(i)); if (evt === 'keydown' || evt === 'keyup' || evt === 'keypress') bindKeys(ue.sel, hd, 'dom'); }
      }
      handled = true;
    }
    if (isMember && (name === 'on' || name === 'once' || name === 'addListener' || name === 'removeListener') && recv !== 'ipcRenderer' && recv !== 'ipcMain' && args[0] && T[args[0][0]].t === 'str' && name !== 'removeListener') {
      const ev = T[args[0][0]].v; const h = args[1] ? handlerTarget(args[1][0], args[1][1], null) : null;
      G.node(`event:${ev}`, 'event', ev, rel, line(i), { via: ['emitter.on'] });
      G.edge(h ? nodeFor(h) : siteNode(i), `event:${ev}`, 'listens', rel, line(i));
      handled = true;
    }
    if (isMember && name === 'emit' && args[0] && T[args[0][0]].t === 'str') { const ev = T[args[0][0]].v; G.node(`event:${ev}`, 'event', ev, rel, line(i), { via: ['emitter.emit'] }); G.edge(siteNode(i), `event:${ev}`, 'emits', rel, line(i)); emitEventPayloads(args.slice(1), i); }
    if (/^(emit|send|post|dispatch|broadcast|notify|publish|enqueue|forward|deliver|fire|onEvent|callback|cb|reply|respond)/i.test(name)) emitEventPayloads(args, i);
    // emitter.listeners('fire')[0](view) / rawListeners('x'): calling the registered listeners is emitting
    if (isMember && (name === 'listeners' || name === 'rawListeners') && args[0] && T[args[0][0]].t === 'str' && args[0][0] === args[0][1]) { const ev = T[args[0][0]].v; G.node(`event:${ev}`, 'event', ev, rel, line(i), { via: ['emitter.listeners'] }); G.edge(siteNode(i), `event:${ev}`, 'emits', rel, line(i)); }
    // editor command registration (VS Code: vscode.commands.registerCommand('overkill.connect', fn)):
    // a command-palette entry is a UI element bound to its handler
    if (isMember && name === 'registerCommand' && segs.includes('commands') && args[1] && T[args[0][0]].t === 'str') {
      const sel = `command:${T[args[0][0]].v}`; const h = handlerTarget(args[1][0], args[1][1], null);
      uiNode(sel, i, { uiKind: 'command', declared: true }); G.edge(siteNode(i), uiId(F, sel), 'renders', rel, line(i));
      if (h) G.edge(uiId(F, sel), nodeFor(h), 'binds', rel, line(i));
    }
    // TYPES.includes(event.type) with TYPES a list of strings: listens to each
    if (isMember && name === 'includes' && args.length === 1 && !ch.dynamic && segs.length >= 2) {
      const pc = pureChain(args[0][0], args[0][1]);
      if (pc && pc.length >= 2 && pc[pc.length - 1] === 'type' && EVENT_RECV.has(pc[pc.length - 2])) {
        const t2 = resolveChain(F, segs.slice(0, -1), i);
        if (t2 && t2.type === 'obj' && t2.def.kind === 'array' && t2.def.strings) for (const s of t2.def.strings) { G.node(`event:${s.v}`, 'event', s.v, rel, line(i), { via: [`${segs.slice(0, -1).join('.')}.includes`] }); G.edge(siteNode(i), `event:${s.v}`, 'listens', rel, line(i)); }
      }
    }
    // configSet({key: 'sync.backend', value}) / setConfig / configUpdate: a literal dotted key is a config write
    if (/^(config(Set|Update|Patch|Write)|setConfig)$/.test(name) && args[0] && isP(args[0][0], '{') && T[args[0][0]].m === args[0][1]) {
      for (let k = args[0][0] + 1; k < args[0][1]; k++) {
        if (isId(k, 'key') && isP(k + 1, ':') && (isP(k - 1, '{') || isP(k - 1, ',')) && T[k + 2]?.t === 'str' && F.H.endsExprAt(k + 3) && CFG_RE.test(T[k + 2].v)) cfgWrite(T[k + 2].v, k, null);
        const tk = T[k]; if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
      }
    }
    // ---- builder calls: ui creation + bindings
    if (!isMember) {
      const r = bareDef || (resolveRef(F, name, i)?.def);
      const BF = r ? FILES.get(r.file) : null;
      if (r && BF?.builders?.has(r)) {
        const info = BF.builders.get(r);
        let idSel = null; let label = null; const props = {};
        for (const [a] of args) if (T[a].t === 'str') { label = T[a].v.slice(0, 40); break; }
        for (const [a, b] of args) if (isP(a, '{') && T[a].m === b) {
          for (let k = a + 1; k < b; k++) {
            const tk = T[k];
            if ((tk.t === 'id' || tk.t === 'str') && (isP(k - 1, '{') || isP(k - 1, ',')) && isP(k + 1, ':')) {
              const ve = scanExprEnd(k + 2);
              if (tk.v === 'id') { const v = evalStrings(F, k + 2, ve, null); if (v && v.length === 1) idSel = v[0].replace(/\u0001/g, '*'); }
              else if (/^data-/.test(tk.v) || tk.v === 'aria-label' || tk.v === 'title') { const v = evalStrings(F, k + 2, ve, null); if (v && v.length === 1) props[tk.v] = v[0].replace(/\u0001/g, '*'); }
            }
            if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
          }
        }
        idSel ||= builderIdProp(args, null);
        const dataKey = Object.keys(props).find(k => k.startsWith('data-'));
        const sel = idSel || (dataKey ? `[${dataKey}=${props[dataKey]}]` : null);
        // handlers
        const hs = [];
        for (const [pi, evt] of info.handlerParams || []) if (args[pi]) { const h = handlerTarget(args[pi][0], args[pi][1], tuplesAt(F, i)[0]); if (h) hs.push([h, evt]); }
        for (const [a, b] of args) if (isP(a, '{') && T[a].m === b) {
          for (let k = a + 1; k < b; k++) {
            const tk = T[k];
            if ((tk.t === 'id' || tk.t === 'str') && (isP(k - 1, '{') || isP(k - 1, ',')) && isP(k + 1, ':')) {
              if (tk.v === 'on' && isP(k + 2, '{') && T[k + 2].m != null) {
                for (let j = k + 3; j < T[k + 2].m; j++) { if ((T[j].t === 'id' || T[j].t === 'str') && isP(j + 1, ':') && (isP(j - 1, '{') || isP(j - 1, ','))) { const h = handlerTarget(j + 2, scanExprEnd(j + 2), null); if (h) hs.push([h, T[j].v]); } const tj = T[j]; if ((tj.t === 'p' && '([{'.includes(tj.v)) || tj.t === 'tplstart') { if (tj.m != null) j = tj.m; } }
              } else if (/^on[A-Za-z]+$/.test(tk.v)) { const h = handlerTarget(k + 2, scanExprEnd(k + 2), null); if (h) hs.push([h, tk.v.slice(2).toLowerCase()]); }
            }
            if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
          }
        }
        // an element with neither id, data-* attribute nor handler is still named by its aria-label
        const ariaSel = !sel && !hs.length && props['aria-label'] && !props['aria-label'].includes('*') ? `[aria-label=${props['aria-label']}]` : null;
        if (sel || hs.length || ariaSel) {
          const s = sel || ariaSel || dynUi(i, `${name}${label ? ':' + label : ''}`);
          uiNode(s, i, { created: true, dynamic: sel || ariaSel ? undefined : true, label: label || undefined, ...props });
          G.edge(siteNode(i), uiId(F, s), 'renders', rel, line(i));
          for (const [h, evt] of hs) { G.edge(uiId(F, s), nodeFor(h), 'binds', rel, line(i)); if (evt === 'keydown') bindKeys(s, h, 'dom'); }
          // inside loops: each item's own id (`mem-tab-${t.id}` while t walks MEMORY_TABS)
          const envs = tuplesAt(F, i);
          if (idSel && (envs.length > 1 || envs[0].size)) for (const env of envs) {
            const se = builderIdProp(args, env);
            if (!se || se === idSel || se.includes('*')) continue;
            uiNode(se, i, { created: true, label: label || undefined, ...props, instanceOf: [uiId(F, idSel)] });
            G.edge(siteNode(i), uiId(F, se), 'renders', rel, line(i));
            for (const [pi, evt] of info.handlerParams || []) if (args[pi]) { const h = handlerTarget(args[pi][0], args[pi][1], env); for (const hd of [h, ...loopDefsIn(h, env)]) if (hd) { G.edge(uiId(F, se), nodeFor(hd), 'binds', rel, line(i)); if (evt === 'keydown') bindKeys(se, hd, 'dom'); } }
          }
        }
      }
    }
    // ---- TUI keys
    if (!isMember && name === 'useInput' && args[0]) {
      const comp = componentOwner(siteOf(F, i));
      const h = handlerTarget(args[0][0], args[0][1], null);
      if (comp && h) { const cu = COMPONENT_UI.get(comp); const sel = cu.slice(cu.indexOf('#') + 1); G.edge(cu, nodeFor(h), 'binds', rel, line(i)); bindKeys(sel, h, 'tui'); }
    }
    if (!isMember && name === 'useKeybindings' && args[0] && isP(args[0][0], '{')) {
      const o = args[0][0]; const end = T[o].m; const comp = componentOwner(siteOf(F, i));
      for (let k = o + 1; k < end; k++) {
        if ((T[k].t === 'str' || T[k].t === 'id') && isP(k + 1, ':') && (isP(k - 1, '{') || isP(k - 1, ','))) {
          const action = T[k].v; const h = handlerTarget(k + 2, scanExprEnd(k + 2), null);
          const kid = uiId(F, `key:${action}`);
          G.node(kid, 'ui', action, rel, line(k), { uiKind: 'keybinding', combo: KEY_DEFAULTS.get(action) });
          if (comp) G.edge(COMPONENT_UI.get(comp), kid, 'contains', rel, line(k));
          if (h) G.edge(kid, nodeFor(h), 'binds', rel, line(k));
        }
        const tk = T[k]; if ((tk.t === 'p' && '([{'.includes(tk.v)) || tk.t === 'tplstart') { if (tk.m != null) k = tk.m; }
      }
    }
    // ---- generic resolution
    if (BUILTINS.has(name) && !isMember) { if (!lookupBinding(F, name, i) && !F.imports.has(name)) { STATS.builtinCalls++; continue; } }
    let r = null;
    if (!isMember) r = resolveRef(F, name, i);
    else if (!ch.dynamic) r = resolveChain(F, segs, i);
    if (r && (r.type === 'def' || r.type === 'class')) {
      STATS.resolvedCalls++;
      const target = r.type === 'class' ? (r.def.members.get('constructor') || r.def) : r.def;
      if (target !== siteOf(F, i)) G.edge(siteNode(i), nodeFor(target), 'uses', rel, line(i));
      if (r.type === 'def' && TABLE_TARGETS.has(r.def)) for (const tid of TABLE_TARGETS.get(r.def)) G.edge(siteNode(i), tid, 'uses', rel, line(i));
      continue;
    }
    if (r && r.type === 'preload') {
      STATS.resolvedCalls++;
      const pid = `preload:${r.path}`;
      if (!PRELOAD_PATHS.has(r.path)) { STATS.preloadUndeclared++; G.node(pid, 'preload', r.path, rel, line(i), { declared: false }); }
      else G.node(pid, 'preload', r.path, PRELOAD_PATHS.get(r.path).file, PRELOAD_PATHS.get(r.path).line, { declared: true });
      G.edge(siteNode(i), pid, 'invokes', rel, line(i));
      continue;
    }
    if (r && r.type === 'external') { STATS.externalCalls++; continue; }
    // a method of an element picked from a table of objects: TABS.find(t => ...).render(pane),
    // const tab = TABS.find(...); tab.render(pane), TABS[i].render() -> every element's method
    if (isMember && !r) {
      const ms = elementMembers(ch, segs, i, name);
      if (ms.length) { STATS.resolvedCalls++; for (const d of ms) G.edge(siteNode(i), nodeFor(d), 'uses', rel, line(i)); continue; }
    }
    if (handled) { STATS.resolvedCalls++; continue; }
    if (!isMember) {
      if (F.imports.has(name)) { STATS.externalCalls++; continue; }
      if (F.localNames.has(name) || F.aliases.has(name)) { STATS.unresolvedBareLocal++; unresolved(name, i, 'uses', 'local-binding'); }
      else { STATS.unresolvedBare++; unresolved(name, i, 'uses', 'unknown'); }
      continue;
    }
    if (ch.dynamic) STATS.dynamicReceiverCalls++;
    if (PROJECT_MEMBER_NAMES.has(name) && !BUILTIN_METHODS.has(name) && !(segs[0] === 'document' || segs[0] === 'console' || segs[0] === 'Math' || segs[0] === 'JSON' || segs[0] === 'Object' || segs[0] === 'process')) { STATS.unresolvedMember++; unresolved(`.${name}`, i, 'uses', 'member'); }
    else STATS.memberUnknownExternal++;
  }

  // ---- settings tables in config.update files (TUI ConfigTab style)
  if (invokesConfigUpdate) {
    for (const d of F.defs) {
      if (d.kind !== 'object' || !d.entries) continue;
      const idE = d.entries.find(e => e.key === 'id' && e.desc && e.desc.str !== undefined && CFG_RE.test(e.desc.str));
      if (!idE) continue;
      if (!d.entries.some(e => ['label', 'onChange', 'type', 'value'].includes(e.key))) continue;
      cfgWrite(idE.desc.str, idE.keyIdx, null);
    }
  }
}

// Data-driven TOML writers: lines pushed one by one into an array (`lines.push(`[gateways.${name}]`)`,
// `lines.push(`${f.key} = ${v}`)`) inside loops over a table (CHANNELS and each spec's fields).
// Every pushed string is evaluated under each loop environment; a `key = value` line belongs to the
// nearest header pushed before it into the same array, evaluated under the same environment. An
// environment is skipped when an earlier `if (item.prop) { ... continue; }` in the loop body would
// skip it (fields written to a sub-table instead).
function extractTomlPushes(G, F) {
  const { T, n, isP, isId, splitArgs, pureChain } = F.H;
  const HEADER = /^\[([A-Za-z0-9_.-]+)\]$/, KV = /^([A-Za-z0-9_-]+) = /;
  const groups = new Map();
  for (let i = 0; i < n; i++) {
    if (!(isId(i) && isP(i + 1, '.') && isId(i + 2, 'push') && isP(i + 3, '(') && !isP(i - 1, '.') && !isP(i - 1, '?.'))) continue;
    const key = `${siteOf(F, i).id}\u0000${T[i].v}`;
    for (const [a, b] of splitArgs(i + 3)) if (T[a].t === 'str' || (T[a].t === 'tplstart' && T[a].m === b)) { if (!groups.has(key)) groups.set(key, []); groups.get(key).push([a, b]); }
  }
  const guarded = (p, env) => {
    let L = null; for (const x of F.loops) if (x.start <= p && p <= x.end && (!L || x.start > L.start)) L = x;
    if (!L) return false;
    for (let k = L.start + 1; k < p; k++) {
      const t = T[k];
      if (isId(k, 'if') && isP(k + 1, '(') && T[k + 1].m != null && isP(T[k + 1].m + 1, '{') && T[T[k + 1].m + 1].m != null) {
        const c0 = k + 2, c1 = T[k + 1].m - 1, bo = T[k + 1].m + 1, bc = T[bo].m;
        if (bc < p) {
          let cont = false; for (let j = bo + 1; j < bc; j++) { if (isId(j, 'continue')) { cont = true; break; } const tj = T[j]; if ((tj.t === 'p' && '([{'.includes(tj.v)) || tj.t === 'tplstart') { if (tj.m != null) j = tj.m; } }
          const neg = isP(c0, '!'); const pc = pureChain(neg ? c0 + 1 : c0, c1);
          if (cont && pc && pc.length >= 2 && env.has(pc[0])) {
            const v = env.get(pc[0]); let tg = descToTarget(FILES.get(v.srcFile) || F, v);
            for (let q = 1; tg && q < pc.length; q++) tg = memberOf(tg, pc[q]);
            const truthy = !!tg && !(tg.type === 'str' && tg.v === '');
            if (truthy !== neg) return true;
          }
        }
        k = bc; continue;
      }
      if ((t.t === 'p' && '([{'.includes(t.v)) || t.t === 'tplstart') { if (t.m != null) k = t.m; }
    }
    return false;
  };
  for (const items of groups.values()) {
    const heads = items.filter(([a, b]) => (T[a].t === 'tplstart' ? T[a].tpl.quasis[0] : T[a].v).startsWith('['));
    if (!heads.length) continue;
    for (const [a, b] of items) {
      if (heads.some(h => h[0] === a)) continue;
      const head = heads.filter(h => h[0] < a).pop(); if (!head) continue;
      for (const env of tuplesAt(F, a)) {
        if (guarded(a, env)) continue;
        const kv = evalStrings(F, a, b, env); const hv = evalStrings(F, head[0], head[1], env);
        if (!kv || !hv || kv.length !== 1 || hv.length !== 1) continue;
        const hm = HEADER.exec(hv[0]); const km = KV.exec(kv[0]);
        if (!hm || !km || hv[0].includes('\u0001') || km[1].includes('\u0001')) continue;
        const key = `${hm[1]}.${km[1]}`;
        G.node(`cfg:${key}`, 'cfg', key, F.rel, T[a].line, { writtenAs: ['toml'] });
        G.edge(siteNode0(F, a), `cfg:${key}`, 'writes_cfg', F.rel, T[a].line);
      }
    }
  }
}
const siteNode0 = (F, i) => { const s = siteOf(F, i); return s === F.moduleDef ? F.moduleDef.id : s.id; };
// TOML writers: templates whose lines carry [section] headers and key = value pairs
function extractToml(G, F) {
  const { T, n, tokText } = F.H;
  const bySite = new Map();
  for (let i = 0; i < n; i++) if (T[i].t === 'tplstart' || (T[i].t === 'str' && T[i].v.includes('\n'))) { const s = siteOf(F, i); if (!bySite.has(s)) bySite.set(s, []); bySite.get(s).push(i); }
  const HEADER = /^\s*\[\[?([A-Za-z0-9_.-]+)\]\]?\s*$/;
  const KV = /^\s*([A-Za-z0-9_-]+)\s*=\s*(.*)$/;
  for (const [site, idxs] of bySite) {
    const consumed = new Set();
    const render = (i, depth) => {
      const t = T[i];
      if (t.t === 'str') return t.v;
      const tpl = t.tpl; let s = tpl.quasis[0];
      tpl.exprs.forEach(([es, ee], k) => {
        let piece = null;
        if (ee - es === 1 && T[es].t === 'id' && depth < 3) {
          const tc = (F.tplConst.get(T[es].v) || []).filter(x => siteOf(F, x.idx) === site && x.idx < i);
          if (tc.length) { const x = tc[tc.length - 1]; consumed.add(x.idx); piece = render(x.idx, depth + 1); }
        }
        if (piece === null) piece = '\u0002' + tokText(es, ee - 1) + '\u0003';
        s += piece + tpl.quasis[k + 1];
      });
      return s;
    };
    const texts = idxs.map(i => [i, render(i, 0)]);
    if (!texts.some(([, s]) => s.split('\n').some(l => HEADER.test(l)))) continue;
    // [[a.b]] declares an array of tables: keys under it are a[].b[].key, the
    // spelling the Go extractor gives slice fields. Collected over every text
    // at this site first, because a fragment (`${extraModels}`) can come
    // before the template that declares its parent array.
    const arrays = new Set();
    for (const [, s] of texts) for (const l of s.split(/\n|(?=\[\[)/)) { const m = /^\s*\[\[([A-Za-z0-9_.-]+)\]\]\s*$/.exec(l.replace(/^(\u0002[^\u0003]*\u0003)+/, '')); if (m) arrays.add(m[1]); }
    const sectionKey = name => { let acc = ''; return name.split('.').map(p => { acc = acc ? `${acc}.${p}` : p; return arrays.has(acc) ? `${p}[]` : p; }).join('.'); };
    for (const [i, text0] of texts) {
      if (consumed.has(i)) continue;
      let section = '';
      // a placeholder that is not a template const (e.g. `${extraModels}`) may hold whole lines: split around it
      const text = text0.replace(/\u0002[^\u0003]*\u0003(?=\[)/g, m => m + '\n');
      const lines = text.split('\n').map(l => l.replace(/^(\u0002[^\u0003]*\u0003)+(?=\s*\[)/, ''));
      if (!lines.some(l => HEADER.test(l) || (KV.test(l) && / = /.test(l)))) continue;
      for (const l of lines) {
        const h = HEADER.exec(l); if (h) { section = sectionKey(h[1]); continue; }
        const kv = KV.exec(l);
        if (kv && / = /.test(l)) {
          const key = section ? `${section}.${kv[1]}` : kv[1];
          G.node(`cfg:${key}`, 'cfg', key, F.rel, T[i].line, { values: [kv[2].trim().replace(/\u0002/g, '${').replace(/\u0003/g, '}').slice(0, 160)], writtenAs: ['toml'] });
          G.edge(site === F.moduleDef ? F.moduleDef.id : site.id, `cfg:${key}`, 'writes_cfg', F.rel, T[i].line);
        }
      }
    }
  }
}

// ---------------------------------------------------------------- tables: slash commands, cfg key tables, key defaults
const TABLE_TARGETS = new Map(); // def (array/object/function) -> [node ids]
const COMPONENT_UI = new Map();  // component def -> ui id
const KEY_DEFAULTS = new Map();  // tui action -> combo
function componentOwner(d) { let o = d; while (o) { if (COMPONENT_UI.has(o)) return o; o = o.owner; } return null; }

function extractTables(G, F) {
  const surface = surfaceOfFile(F.rel); const { T } = F.H;
  const nodeFor = d => G.node(d.id, 'jsfunc', d.qual, d.file, d.line, { jsKind: d.kind }).id;
  for (const d of F.defs) {
    if (d.kind === 'array' && d.elements && d.elements.length) {
      const objs = d.elements.map(e => e.desc?.def).filter(x => x && x.kind === 'object');
      if (!objs.length) continue;
      const get = (o, k) => o.entries.find(e => e.key === k);
      const fnOf = o => { for (const k of ['run', 'action', 'handler', 'execute', 'onSelect', 'callback']) { const e = get(o, k); if (e?.desc?.def && FUNCISH.has(e.desc.def.kind)) return e.desc.def; } return null; };
      const cmdStyle = objs.filter(o => get(o, 'command')?.desc?.str?.startsWith('/')).length >= 2;
      const ownerName = (d.local === '<return>' || d.transparent) && d.owner ? d.owner.local : d.local;
      const namedStyle = /commands?$/i.test(ownerName) && objs.filter(o => (get(o, 'name')?.desc?.str || get(o, 'id')?.desc?.str) && fnOf(o)).length >= 2;
      if (!cmdStyle && !namedStyle) continue;
      const ids = [];
      for (const o of objs) {
        let cmd = cmdStyle ? get(o, 'command')?.desc?.str : (get(o, 'name')?.desc?.str || get(o, 'id')?.desc?.str);
        if (!cmd) continue;
        cmd = cmd.replace(/^\//, '');
        const sid = `slash:${surface === 'tui' ? 'tui' : 'desktop'}:/${cmd}`;
        const desc = get(o, 'description')?.desc?.str || get(o, 'title')?.desc?.str;
        G.node(sid, 'slash', `/${cmd}`, F.rel, o.line, { description: desc ? desc.slice(0, 200) : undefined, table: `${F.rel}#${ownerName}` });
        ids.push(sid);
        const h = fnOf(o);
        if (h) G.edge(sid, nodeFor(h), 'registers', F.rel, o.line);
        else if (cmdStyle) G.edge(sid, `slash:core:/${cmd.split(' ')[0]}`, 'invokes', F.rel, o.line);
        const kb = get(o, 'keybind')?.desc?.str || get(o, 'shortcut')?.desc?.str;
        if (kb && h) { const kid = `ui:${surface}#cmd-key:${kb}`; G.node(kid, 'ui', kb, F.rel, o.line, { uiKind: 'keybinding', combo: kb }); G.edge(kid, nodeFor(h), 'binds', F.rel, o.line); }
      }
      const holder = d.transparent && d.owner ? d.owner : d;
      if (!TABLE_TARGETS.has(holder)) TABLE_TARGETS.set(holder, []);
      TABLE_TARGETS.get(holder).push(...ids);
      if (holder !== d) for (const sid of ids) G.edge(nodeFor(holder), sid, 'uses', F.rel, holder.line);
    }
    if (d.kind === 'object' && d.entries && d.entries.length >= 2 && d.binding) {
      // cfg key tables: every key a dotted config path
      const keys = d.entries.map(e => e.key);
      if (keys.every(k => CFG_RE.test(k))) {
        const ids = keys.map(k => { const id = `cfg:${k}`; G.node(id, 'cfg', k, F.rel, d.line, { table: [`${F.rel}#${d.qual}`] }); return id; });
        if (!TABLE_TARGETS.has(d)) TABLE_TARGETS.set(d, []);
        TABLE_TARGETS.get(d).push(...ids);
      }
      // key binding defaults (TUI DefaultBindings): values are {key|special, ctrl, shift, meta}
      const combos = d.entries.map(e => {
        const o = e.desc?.def; if (!o || o.kind !== 'object' || !o.entries) return null;
        const g = k => o.entries.find(x => x.key === k)?.desc;
        const key = g('key')?.str ?? g('special')?.str; if (key === undefined) return null;
        const mods = new Set(); for (const [k, m] of [['ctrl', 'Ctrl'], ['meta', 'Meta'], ['shift', 'Shift']]) if (g(k)?.ref === 'true') mods.add(m);
        return [e.key, keyCombo(mods, key.length === 1 ? key : key[0].toUpperCase() + key.slice(1))];
      });
      if (combos.length && combos.every(Boolean)) for (const [a, c] of combos) KEY_DEFAULTS.set(a, c);
    }
  }
}

function extractComponents(G, F) {
  if (surfaceOfFile(F.rel) !== 'tui') return;
  const { T } = F.H;
  for (const d of F.defs) {
    if (!(d.kind === 'function' || d.kind === 'arrow') || !/^[A-Z]/.test(d.local)) continue;
    let hasJsx = false;
    for (let k = d.start; k <= d.end; k++) if (T[k].t === 'jsxopen') { hasJsx = true; break; }
    if (!hasJsx) continue;
    COMPONENT_UI.set(d, null);
  }
}
function assignComponentIds(G) {
  const byName = new Map();
  for (const d of COMPONENT_UI.keys()) { if (!byName.has(d.local)) byName.set(d.local, []); byName.get(d.local).push(d); }
  for (const [nm, list] of byName) {
    for (const d of list) {
      const id = list.length > 1 ? `ui:tui#${nm}@${d.file.replace(/^tui\/src\//, '')}` : `ui:tui#${nm}`;
      COMPONENT_UI.set(d, id);
      G.node(id, 'ui', nm, d.file, d.line, { uiKind: 'component' });
      G.edge(d.id, id, 'renders', d.file, d.line);
    }
  }
}

// ---------------------------------------------------------------- preload API surface
function extractPreload(G, F) {
  const { T, n, isP, isId, splitArgs, scanExprEnd, isArrowAt } = F.H;
  for (let i = 0; i < n; i++) {
    if (!(isId(i, 'exposeInMainWorld') && isP(i + 1, '('))) continue;
    const args = splitArgs(i + 1); if (args.length < 2 || T[args[0][0]].t !== 'str') continue;
    F.isPreload = true;
    const root = T[args[0][0]].v; PRELOAD_GLOBALS.add(root);
    walkPreload(G, F, args[1][0], args[1][1], root, new Map(), T[args[0][0]].line);
  }
}
function walkPreload(G, F, a, b, p, env, ln) {
  const { T, isP, isId, splitArgs, scanExprEnd, isArrowAt } = F.H;
  if (isId(a, 'Object') && isP(a + 1, '.') && (isId(a + 2, 'freeze') || isId(a + 2, 'seal')) && isP(a + 3, '(') && T[a + 3].m === b) return walkPreload(G, F, a + 4, b - 1, p, env, ln);
  if (isP(a, '{') && T[a].m === b) {
    let k = a + 1;
    while (k < b) {
      if (isP(k, ',')) { k++; continue; }
      if ((T[k].t === 'id' || T[k].t === 'str') && isP(k + 1, ':')) {
        const key = T[k].v; const vs = k + 2; const ve = scanExprEnd(vs);
        if (isArrowAt(vs) || isId(vs, 'function') || isId(vs, 'async')) preloadFunc(G, F, `${p}.${key}`, vs, ve, env, T[k].line);
        else walkPreload(G, F, vs, ve, `${p}.${key}`, env, T[k].line);
        k = ve + 1; continue;
      }
      k = scanExprEnd(k) + 1;
    }
    return;
  }
  if (isId(a, 'Object') && isP(a + 1, '.') && isId(a + 2, 'fromEntries') && isP(a + 3, '(') && T[a + 3].m === b) {
    const ia = a + 4, ib = b - 1;
    // find `.map(` and `.concat(` at depth 0 inside [ia, ib]
    let mapDot = -1, concatDot = -1;
    for (let k = ia; k <= ib; k++) {
      const t = T[k];
      if ((t.t === 'p' && '([{'.includes(t.v)) || t.t === 'tplstart') { if (t.m != null) k = t.m; continue; }
      if (isP(k, '.') && isId(k + 1, 'map') && mapDot < 0) mapDot = k;
      if (isP(k, '.') && isId(k + 1, 'concat')) concatDot = k;
    }
    if (mapDot > 0) {
      const arr = resolveObjectExpr(F, ia, mapDot - 1, ia);
      const open = mapDot + 2; const cb = splitArgs(open)[0];
      if (arr && arr.def.strings && cb) {
        let k = cb[0]; let pv = null; if (isId(k) && isP(k + 1, '=>')) { pv = T[k].v; k += 2; } else if (isP(k, '(') && isId(k + 1) && isP(k + 2, ')') && isP(k + 3, '=>')) { pv = T[k + 1].v; k += 4; }
        if (pv && isP(k, '[') && T[k].m != null) {
          const parts = splitArgs(k).length ? null : null; // unused
          const inner = []; let s = k + 1; for (let j = k + 1; j < T[k].m; j++) { const t = T[j]; if ((t.t === 'p' && '([{'.includes(t.v)) || t.t === 'tplstart') { if (t.m != null) j = t.m; continue; } if (isP(j, ',')) { inner.push([s, j - 1]); s = j + 1; } } inner.push([s, T[k].m - 1]);
          if (inner.length >= 2) for (const sv of arr.def.strings) { const e2 = new Map(env); e2.set(pv, { str: sv.v }); preloadFunc(G, F, `${p}.${sv.v}`, inner[1][0], inner[1][1], e2, sv.line); }
        }
      }
    }
    if (concatDot > 0) {
      const open = concatDot + 2; const arg = splitArgs(open)[0];
      if (arg && isP(arg[0], '[')) {
        for (let k = arg[0] + 1; k < T[arg[0]].m; k++) {
          if (isP(k, '[') && T[k].m != null) { if (T[k + 1]?.t === 'str' && isP(k + 2, ',')) preloadFunc(G, F, `${p}.${T[k + 1].v}`, k + 3, T[k].m - 1, env, T[k + 1].line); k = T[k].m; }
        }
      }
    }
  }
}
function preloadFunc(G, F, p, a, b, env, ln) {
  const { T, isP, isId, splitArgs } = F.H;
  const pid = `preload:${p}`;
  PRELOAD_PATHS.set(p, { file: F.rel, line: ln });
  G.node(pid, 'preload', p, F.rel, ln, { declared: true });
  for (let k = a; k <= b; k++) {
    if (isId(k, 'ipcRenderer') && isP(k + 1, '.') && isId(k + 2) && isP(k + 3, '(')) {
      const m = T[k + 2].v; const args = splitArgs(k + 3); if (!args[0]) continue;
      const chans = evalStrings(F, args[0][0], args[0][1], env) || [];
      for (const c of chans) {
        if (c.includes('\u0001')) { STATS.ipcDynamic++; continue; }
        G.node(`ipc:${c}`, 'ipc', c, F.rel, T[k].line);
        G.edge(pid, `ipc:${c}`, m === 'on' || m === 'once' ? 'listens' : m === 'removeListener' ? 'listens' : 'invokes', F.rel, T[k].line);
      }
    }
  }
}

// ---------------------------------------------------------------- HTML UI + website claims
function extractHtmlUi(G, rel, src, surface, prefix) {
  const { all } = parseHTML(src);
  const labelsFor = new Map();
  for (const el of all) if (el.tag === 'label' && el.attrs.get('for')) labelsFor.set(el.attrs.get('for'), clean(textOf(el)).slice(0, 80));
  const scripts = [];
  const idOf = el => {
    if (el.attrs.get('id')) return prefix + el.attrs.get('id');
    for (const [k, v] of el.attrs) if (/^data-(action|page|view|tab|group|provider|rt|pane|count-for)$/.test(k)) return `${prefix}[${k}=${v}]`;
    return null;
  };
  for (const el of all) {
    if (el.tag === 'script' && el.attrs.get('src')) scripts.push(el.attrs.get('src'));
    const sel = idOf(el); if (!sel) continue;
    const id = `ui:${surface}#${sel}`;
    const props = { tag: el.tag, declared: true };
    for (const k of ['type', 'role', 'aria-label', 'title', 'placeholder', 'for', 'name']) if (el.attrs.get(k)) props[k] = el.attrs.get(k).slice(0, 120);
    for (const [k, v] of el.attrs) if (k.startsWith('data-')) props[k] = v.slice(0, 120);
    const own = el.attrs.get('id') && labelsFor.get(el.attrs.get('id'));
    const txt = clean(textOf(el)).slice(0, 80);
    const label = props['aria-label'] || own || (['button', 'a', 'label', 'summary', 'h1', 'h2', 'h3', 'h4', 'option', 'legend'].includes(el.tag) ? txt : '') || props.title || props.placeholder || '';
    if (label) props.label = label;
    const n = G.node(id, 'ui', label ? `${el.tag} ${label}`.slice(0, 120) : `${el.tag}#${sel}`, rel, el.line, props);
    n.declared = true; n.file = rel; n.line = el.line; n.name = label ? `${el.tag} ${label}`.slice(0, 120) : `${el.tag}#${sel}`;
    let p = el.parent; while (p && p.tag !== '#root' && !idOf(p)) p = p.parent;
    if (p && p.tag !== '#root') G.edge(`ui:${surface}#${idOf(p)}`, id, 'contains', rel, el.line);
  }
  return scripts;
}
function extractClaims(G, rel, src) {
  const page = path.posix.basename(rel).replace(/\.html$/, '');
  const { root } = parseHTML(src);
  let section = '';
  const used = new Map();
  const cls = el => (el.attrs?.get('class') || '').split(/\s+/).filter(Boolean);
  const childByClass = (el, c) => { const stack = [...(el.children || [])]; while (stack.length) { const x = stack.shift(); if (x.attrs && cls(x).includes(c)) return x; if (x.children) stack.push(...x.children); } return null; };
  const PAIRS = [['gw', 'gmark', 'gtxt'], ['prov', 'pmark', 'ptag'], ['strip-item', 'strip-l', 'strip-n'], ['oss-fact', 'oss-fact-l', 'oss-fact-n']];
  const claim = (name, text, el, rule) => {
    name = clean(name); text = clean(text); if (!name) return;
    // parenthetical counts ("(10 exclusives)") are stripped so ids survive count changes
    let s = `${slug(section.replace(/\([^)]*\)/g, ' '), 40)}/${slug(name)}`;
    const c = (used.get(s) || 0) + 1; used.set(s, c); if (c > 1) s += `-${c}`;
    G.node(`site:${page}#${s}`, 'claim', name.slice(0, 200), rel, el.line, { text: text.slice(0, 600), page, section: clean(section).slice(0, 120), rule });
  };
  const visit = el => {
    if (!el.children && el.tag !== '#root') return;
    if (/^h[1-3]$/.test(el.tag)) { section = textOf(el); }
    const c = cls(el);
    for (const [pc, nc, tc] of PAIRS) if (c.includes(pc)) {
      const ne = childByClass(el, nc), te = childByClass(el, tc);
      if (ne) { const tn = textOf(ne); claim(tn, pc === 'strip-item' || pc === 'oss-fact' ? `${clean(te ? textOf(te) : '')} ${clean(tn)}` : (te ? textOf(te) : ''), el, `pair:${pc}`); return; }
    }
    if (el.tag === 'tr') {
      const cells = el.children.filter(x => x.tag === 'td').map(textOf).map(clean);
      if (cells.length >= 2) { const numFirst = /^\d+$/.test(cells[0]); claim(numFirst ? cells[1] : cells[0], (numFirst ? cells.slice(2) : cells.slice(1)).join(' — '), el, 'table-row'); }
      return;
    }
    const kids = (el.children || []).filter(x => x.tag !== '#text');
    const heads = kids.filter(x => /^h[2-4]$/.test(x.tag));
    const ps = kids.filter(x => x.tag === 'p');
    if (heads.length === 1 && ps.length >= 1 && el.tag !== '#root' && el.tag !== 'section' && el.tag !== 'main') {
      const prevSection = section;
      claim(textOf(heads[0]), ps.map(textOf).join(' '), el, 'heading+p');
      section = prevSection;
    }
    for (const k of el.children || []) visit(k);
  };
  visit(root);
}

// ---------------------------------------------------------------- SCIP index (--scip)
// A SCIP index (scip.proto, github.com/scip-code/scip) of what this extractor resolves, for
// internal/codeintel's precise navigation: one document per lexed code file (desktop/src, tui/src,
// internal/web/static, ide/vscode), a definition occurrence at the name token of every named function,
// arrow, method, class and object/array literal def, and a reference occurrence at every identifier
// that resolves to one of those defs (bare names through scope bindings and imports, member chains such
// as this.x / obj.y / mod.z through resolveChain). Import bindings are references with the Import role.
// Plain variables, parameters and names the resolver cannot follow get no occurrence: the index is
// precise where it speaks, not complete. Positions are exact (token offsets, UTF-16 code units).
// Symbols: "scip-typescript npm <package> . <dir>/`<file>`/<descriptors>", e.g.
//   scip-typescript npm overkill-desktop . src/`main.cjs`/createWindow().
//   scip-typescript npm overkill-tui . src/`app.tsx`/App().
// Classes end in '#', functions and methods in '().', object/array literals in '.'; duplicate names in
// one file carry the extractor's @L<line> suffix.
const SCIP_PACKAGES = [['desktop/', 'desktop'], ['tui/', 'tui'], ['internal/web/static/', 'internal/web/static'], ['ide/vscode/', 'ide/vscode']];
function scipPackageOf(rel) {
  for (const [prefix, dir] of SCIP_PACKAGES) {
    if (!rel.startsWith(prefix)) continue;
    let name = dir;
    try { const pj = JSON.parse(fs.readFileSync(path.join(ROOT, dir, 'package.json'), 'utf8')); if (typeof pj.name === 'string' && pj.name) name = pj.name; } catch { /* no package.json */ }
    return { dir, name, sub: rel.slice(prefix.length) };
  }
  return { dir: '', name: '.', sub: rel };
}
function scipEscape(name) {
  return /^[A-Za-z0-9_+\-$]+$/.test(name) ? name : '`' + String(name).replace(/`/g, '``') + '`';
}
function scipFilePrefix(rel) {
  const p = scipPackageOf(rel);
  const parts = p.sub.split('/');
  const file = parts.pop();
  return `scip-typescript npm ${p.name.replace(/ /g, '  ')} . ` + parts.map(d => scipEscape(d) + '/').join('') + scipEscape(file) + '/';
}
function scipSymbolOf(d) {
  if (!d || d.transparent || d.kind === 'synthetic' || d.kind === 'module' || !d.local) return '';
  if (d.scipSym !== undefined) return d.scipSym;
  d.scipSym = '';
  let o = d.owner; while (o && o.transparent) o = o.owner;
  let base;
  if (o) { base = scipSymbolOf(o); if (!base) return ''; }
  else base = scipFilePrefix(d.file);
  const m = /@L\d+(?:\.\d+)?$/.exec(d.qual || '');
  const name = scipEscape(d.local + (m ? m[0] : ''));
  const suffix = d.kind === 'class' ? '#' : FUNCISH.has(d.kind) ? '().' : '.';
  d.scipSym = base + name + suffix;
  return d.scipSym;
}
// SCIP SymbolInformation.Kind
const SCIP_KIND = { class: 7, function: 17, arrow: 17, method: 26, object: 61, array: 61 };

class PB {
  constructor() { this.parts = []; this.len = 0; }
  raw(buf) { this.parts.push(buf); this.len += buf.length; return this; }
  uv(v) { const out = []; v = Math.max(0, Math.floor(v)); while (v > 127) { out.push((v & 127) | 128); v = Math.floor(v / 128); } out.push(v); return this.raw(Buffer.from(out)); }
  tag(num, typ) { return this.uv(num * 8 + typ); }
  varint(num, v) { return this.tag(num, 0).uv(v); }
  bytes(num, buf) { return this.tag(num, 2).uv(buf.length).raw(buf); }
  str(num, s) { return this.bytes(num, Buffer.from(s, 'utf8')); }
  msg(num, pb) { return this.bytes(num, pb.done()); }
  packed(num, vs) { const p = new PB(); for (const v of vs) p.uv(v); return this.bytes(num, p.done()); }
  done() { return Buffer.concat(this.parts, this.len); }
}

function emitScip(outFile) {
  const docs = [];
  let nOcc = 0, nSym = 0;
  for (const rel of [...FILES.keys()].sort(cmp)) {
    const F = FILES.get(rel);
    const T = F.toks, src = F.src;
    const lineStarts = [0];
    for (let k = 0; k < src.length; k++) if (src.charCodeAt(k) === 10) lineStarts.push(k + 1);
    const posOf = off => { let lo = 0, hi = lineStarts.length - 1; while (lo < hi) { const mid = (lo + hi + 1) >> 1; if (lineStarts[mid] <= off) lo = mid; else hi = mid - 1; } return [lo, off - lineStarts[lo]]; };
    const lineLen = ln => { const a = lineStarts[ln] ?? src.length; const b = ln + 1 < lineStarts.length ? lineStarts[ln + 1] - 1 : src.length; return Math.max(0, b - a); };
    const occs = [];
    const syms = new Map();
    const isIdTok = k => T[k] && T[k].t === 'id' && T[k].s !== undefined;
    const add = (k, sym, roles, enc) => { const [ln, col] = posOf(T[k].s); occs.push({ ln, col, end: col + T[k].v.length, sym, roles, enc }); };
    // definitions: the name token of each named def
    const defTok = new Set();
    for (const d of F.defs) {
      const sym = scipSymbolOf(d);
      if (!sym) continue;
      // the name token: an identifier spelled d.local near the def start, declaration names first,
      // then the closest one at or before the start (methods, 'const x = () =>'), then after it ('function x')
      let best = -1, bestScore = Infinity;
      for (let k = Math.max(0, d.start - 8); k <= Math.min(T.length - 1, d.start + 3); k++) {
        if (!isIdTok(k) || T[k].v !== d.local) continue;
        const score = (F.declNames.has(k) ? 0 : 100) + (k <= d.start ? d.start - k : k - d.start + 10);
        if (score < bestScore) { best = k; bestScore = score; }
      }
      if (best < 0 || defTok.has(best)) continue;
      defTok.add(best);
      const startOff = Math.min(T[best].s, T[d.start] && T[d.start].s !== undefined ? T[d.start].s : T[best].s);
      const sl = posOf(startOff)[0];
      const el = Math.max(sl, ((T[Math.min(d.end, T.length - 1)] || {}).line || sl + 1) - 1);
      add(best, sym, 1, [sl, 0, el, lineLen(el)]);
      if (!syms.has(sym)) syms.set(sym, { sym, display: d.local, kind: SCIP_KIND[d.kind] || 0 });
    }
    // import bindings
    const importTok = new Set();
    for (const [local, imp] of F.imports) {
      const k = imp.idx;
      if (k == null || !isIdTok(k) || T[k].v !== local) continue;
      importTok.add(k);
      const r = resolveRef(F, local, k);
      if (r && (r.type === 'def' || r.type === 'class' || r.type === 'obj')) { const sym = scipSymbolOf(r.def); if (sym) add(k, sym, 2); }
    }
    // references
    for (let k = 0; k < T.length; k++) {
      if (!isIdTok(k) || defTok.has(k) || importTok.has(k) || F.declNames.has(k)) continue;
      const v = T[k].v;
      if (KEYWORDS.has(v)) continue;
      const prev = T[k - 1], next = T[k + 1];
      const member = prev && prev.t === 'p' && (prev.v === '.' || prev.v === '?.');
      let r = null;
      if (member) {
        const ch = F.H.chainBack(k);
        if (ch.dynamic) continue;
        r = resolveChain(F, ch.segs, k);
      } else {
        if (next && next.t === 'p' && next.v === ':' && prev && prev.t === 'p' && (prev.v === '{' || prev.v === ',')) continue; // object key
        if (prev && prev.t === 'id' && (prev.v === 'function' || prev.v === 'class' || prev.v === 'get' || prev.v === 'set')) continue;
        r = resolveRef(F, v, k);
      }
      if (!r || !(r.type === 'def' || r.type === 'class' || r.type === 'obj')) continue;
      const sym = scipSymbolOf(r.def);
      if (!sym) continue;
      let roles = 0;
      if (next && next.t === 'p' && /^(=|\+=|-=|\*=|\/=|%=|\|\|=|&&=|\?\?=)$/.test(next.v)) roles |= 4;
      add(k, sym, roles);
    }
    if (!occs.length) continue;
    occs.sort((a, b) => a.ln - b.ln || a.col - b.col || a.end - b.end || cmp(a.sym, b.sym) || a.roles - b.roles);
    const doc = new PB();
    doc.str(1, rel);
    let last = null;
    for (const o of occs) {
      if (last && last.ln === o.ln && last.col === o.col && last.end === o.end && last.sym === o.sym && last.roles === o.roles) continue;
      last = o;
      const ob = new PB();
      ob.packed(1, [o.ln, o.col, o.end]);
      ob.str(2, o.sym);
      if (o.roles) ob.varint(3, o.roles);
      if (o.enc) ob.packed(7, o.enc);
      doc.msg(2, ob);
      nOcc++;
    }
    for (const s of [...syms.keys()].sort(cmp)) {
      const info = syms.get(s);
      const sb = new PB();
      sb.str(1, info.sym);
      if (info.kind) sb.varint(5, info.kind);
      sb.str(6, info.display);
      doc.msg(3, sb);
      nSym++;
    }
    doc.str(4, F.isTS ? (F.ext === '.tsx' ? 'typescriptreact' : 'typescript') : (F.ext === '.jsx' ? 'javascriptreact' : 'javascript'));
    doc.varint(6, 2); // position_encoding: UTF16CodeUnitOffsetFromLineStart
    docs.push(doc.done());
  }
  const idx = new PB();
  const meta = new PB();
  meta.msg(2, new PB().str(1, 'overkill-jsextract').str(2, '1'));
  meta.str(3, 'file:///' + toPosix(ROOT).replace(/^\/+/, '').split('/').map(encodeURIComponent).join('/').replace(/^([A-Za-z])%3A/, '$1:'));
  meta.varint(4, 1);
  idx.msg(1, meta);
  for (const d of docs) idx.bytes(2, d);
  fs.mkdirSync(path.dirname(outFile), { recursive: true });
  fs.writeFileSync(outFile + '.tmp', idx.done());
  fs.renameSync(outFile + '.tmp', outFile);
  process.stderr.write(`jsextract: wrote ${toPosix(path.relative(ROOT, outFile))} (documents=${docs.length} occurrences=${nOcc} symbols=${nSym})\n`);
}

// ---------------------------------------------------------------- driver
function selfcheck() {
  let bad = 0;
  for (const rel of [...walk('desktop/src', ['.js', '.cjs', '.mjs']), ...walk('tui/src', ['.ts', '.tsx', '.js', '.mjs']), ...walk('internal/web/static', ['.js']), ...walk('ide/vscode', ['.js'])]) {
    const src = fs.readFileSync(path.join(ROOT, rel), 'utf8').replace(/\r\n?/g, '\n');
    const toks = lex(src, /\.[jt]sx$/.test(rel));
    const unmatched = toks.filter(t => ((t.t === 'p' && '([{)]}'.includes(t.v)) || t.t === 'tplstart' || t.t === 'tplend') && t.m == null).length;
    const lines = src.split('\n').length; const last = toks.length ? toks[toks.length - 1].line : 0;
    if (unmatched || lines - last > 3) { bad++; process.stdout.write(`${rel}: unmatched=${unmatched} lastTokenLine=${last} lines=${lines}\n`); }
  }
  process.stdout.write(`selfcheck: ${bad} file(s) with lexing problems\n`);
  process.exitCode = bad ? 1 : 0;
}

function main() {
  const desktopFiles = walk('desktop/src', ['.js', '.cjs', '.mjs', '.html']);
  const tuiFiles = walk('tui/src', ['.ts', '.tsx', '.js', '.mjs']);
  const siteFiles = walk('website', ['.html']);
  // the browser SPA `overkill web` serves (internal/web/server.go embeds static/) and the VS Code extension
  const webFiles = walk('internal/web/static', ['.js', '.html']);
  const ideFiles = walk('ide/vscode', ['.js']);
  const Gd = new Graph('desktop'), Gt = new Graph('tui'), Gw = new Graph('website'), Gweb = new Graph('web'), Gide = new Graph('ide');
  const graphOf = rel => (rel.startsWith('tui/') ? Gt : rel.startsWith('internal/web/static/') ? Gweb : rel.startsWith('ide/') ? Gide : Gd);
  const codeFiles = [...desktopFiles, ...tuiFiles, ...webFiles, ...ideFiles].filter(f => !f.endsWith('.html'));
  // HTML ui (desktop + remote + web) first, so declared elements carry their html position
  const rendererScripts = new Set();
  for (const rel of [...desktopFiles, ...webFiles].filter(f => f.endsWith('.html'))) {
    const src = fs.readFileSync(path.join(ROOT, rel), 'utf8');
    const surface = surfaceOfFile(rel);
    const prefix = surface === 'desktop' && path.posix.basename(rel) !== 'index.html' ? `${path.posix.basename(rel)}:` : '';
    const scripts = extractHtmlUi(graphOf(rel), rel, src, surface, prefix);
    if (rel === 'desktop/src/index.html') for (const s of scripts) rendererScripts.add(path.posix.join('desktop/src', s));
  }
  for (const rel of codeFiles) {
    const src = fs.readFileSync(path.join(ROOT, rel), 'utf8').replace(/\r\n?/g, '\n');
    const F = new FileCtx(rel, src, surfaceOfFile(rel) === 'tui' ? 'tui' : surfaceOfFile(rel) === 'remote' ? 'desktop' : surfaceOfFile(rel));
    F.isRenderer = rendererScripts.has(rel);
    FILES.set(rel, F);
  }
  for (const F of FILES.values()) pass1(F);
  for (const F of FILES.values()) for (const [g, desc] of F.globals) if (!GLOBALS.has(g)) GLOBALS.set(g, { file: F.rel, desc });
  for (const F of FILES.values()) extractPreload(graphOf(F.rel), F);
  for (const F of FILES.values()) computeBuildersAndGetters(F);
  for (const F of FILES.values()) computeSynthetic(F);
  for (const F of FILES.values()) finalizeDefs(F);
  // cli runners: defs that call runOverkill/runCli (by resolution) passing a parameter
  // Base runners are the functions named runOverkill / runCli (they spawn the overkill binary);
  // a wrapper is any function that calls a runner (resolved by name) and passes one of its own
  // parameters into it. Two rounds catch wrappers of wrappers (e.g. main.cjs `ok`, team-extras `cli`).
  // A base runner also is any function that launches the overkill binary itself with one of
  // its parameters as the argument list: spawn/execFile/fork(-Sync|-Impl|-Process)(EXE, args)
  // where EXE names the executable (`executable`, `this.executable`, `hub.overkillExecutable`).
  // Wrappers are found through bare and member calls (this.cli(args) -> execFile(this.executable, args)).
  const isRunner = d => d && (d.local === 'runOverkill' || d.local === 'runCli' || FILES.get(d.file).cliRunners.has(d));
  for (const F of FILES.values()) {
    const { T, isP, isId } = F.H;
    for (const d of F.defs) {
      if (!FUNCISH.has(d.kind)) continue;
      const ps = d.params || paramNames(F, d);
      if (!ps.length) continue;
      for (let k = d.bodyStart ?? d.start; k <= d.end; k++) {
        const a = launchArgs(F, k); if (!a) continue;
        if (a.args[0] === a.args[1] && isId(a.args[0]) && ps.includes(T[a.args[0]].v)) { F.cliRunners.add(d); break; }
      }
    }
  }
  for (let round = 0; round < 6; round++) {
    let changed = false;
    for (const F of FILES.values()) {
      const { T, isP, isId } = F.H;
      for (const d of F.defs) {
        if (!FUNCISH.has(d.kind) || F.cliRunners.has(d) || d.local === 'runOverkill' || d.local === 'runCli') continue;
        const ps = d.params || paramNames(F, d);
        if (!ps.length) continue;
        for (let k = d.bodyStart ?? d.start; k <= d.end; k++) {
          if (!(isId(k) && isP(k + 1, '(') && T[k + 1].m != null)) continue;
          const member = isP(k - 1, '.') || isP(k - 1, '?.');
          let r = null;
          if (!member) r = resolveRef(F, T[k].v, k);
          else { const ch = F.H.chainBack(k); if (!ch.dynamic) r = resolveChain(F, ch.segs, k); }
          if (!(r && r.type === 'def' && r.def !== d && isRunner(r.def))) continue;
          let hit = false;
          for (let j = k + 2; j < T[k + 1].m; j++) if (isId(j) && !isP(j - 1, '.') && ps.includes(T[j].v)) { hit = true; break; }
          if (hit) { F.cliRunners.add(d); changed = true; break; }
        }
      }
    }
    if (!changed) break;
  }
  for (const F of FILES.values()) computeLoops(F);
  computeMixins();
  computeForwarders();
  for (const F of FILES.values()) for (const d of F.defs) if (F.exports) for (const [, desc] of F.exports) if (desc.def === d) d.exportedFlag = true;
  for (const F of FILES.values()) extractComponents(graphOf(F.rel), F);
  assignComponentIds(Gt);
  for (const F of FILES.values()) extractTables(graphOf(F.rel), F);
  for (const F of FILES.values()) extractFrontend(graphOf(F.rel), F);
  for (const F of FILES.values()) extractToml(graphOf(F.rel), F);
  for (const F of FILES.values()) extractTomlPushes(graphOf(F.rel), F);
  // contains edges + emitted def nodes for every function-ish def (and objects/classes holding functions)
  for (const F of FILES.values()) {
    const G = graphOf(F.rel);
    for (const d of F.defs) {
      const emit = FUNCISH.has(d.kind) || ((d.kind === 'class' || d.kind === 'object' || d.kind === 'array') && (d.holdsFn || TABLE_TARGETS.has(d)) && !d.transparent);
      if (!emit) continue;
      G.node(d.id, 'jsfunc', d.qual, d.file, d.line, { jsKind: d.kind, exported: d.exportedFlag || undefined });
      let o = d.owner; while (o && o.transparent) o = o.owner;
      const parent = o ? o.id : F.moduleDef.id;
      if (!o) G.node(F.moduleDef.id, 'jsfunc', `${F.rel}#<module>`, F.rel, 1, { jsKind: 'module' });
      G.edge(parent, d.id, 'contains', F.rel, d.line);
    }
  }
  for (const w of WEAK_EVENTS) if (w.G.nodes.has(`event:${w.v}`)) { w.G.node(`event:${w.v}`, 'event', w.v, w.rel, w.line, { via: ['type'] }); w.G.edge(w.from, `event:${w.v}`, 'listens', w.rel, w.line); }
  // ui bookkeeping: code-defined TUI ui is declared; document/window are globals; attribute-only selectors;
  // static ids looked up in code but created from a template id get `instanceOf` the pattern node
  for (const G of [Gd, Gt, Gweb, Gide]) {
    const patterns = [...G.nodes.values()].filter(nd => nd.kind === 'ui' && nd.id.includes('*') && !nd.dynamic && nd.id.slice(nd.id.indexOf('#') + 1).replace(/[^A-Za-z0-9]/g, '').length >= 3).map(nd => [nd.id, new RegExp('^' + nd.id.replace(/[.+?^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.+') + '$')]);
    for (const nd of G.nodes.values()) {
      if (nd.kind !== 'ui') continue;
      if (nd.uiKind === 'component' || nd.uiKind === 'key' || nd.uiKind === 'keybinding') nd.declared = true;
      if (/#(document|window)$/.test(nd.id)) { nd.uiKind = 'global'; nd.declared = true; }
      else if (!nd.uiKind && /#\[(role|type|aria-selected|aria-pressed|name)=/.test(nd.id)) nd.uiKind = 'selector';
      if (!nd.declared && !nd.dynamic && !nd.id.includes('*')) { const m = patterns.filter(([pid, re]) => pid !== nd.id && re.test(nd.id)).map(([pid]) => pid); if (m.length) nd.instanceOf = m.sort(cmp); }
    }
  }
  // ipc registered / preload declared flags
  for (const G of [Gd, Gt, Gweb, Gide]) for (const nd of G.nodes.values()) {
    if (nd.kind === 'ipc') { nd.registered = REGISTERED_IPC.has(nd.name); if (!nd.registered) STATS.ipcUnregistered++; }
  }
  // website
  for (const rel of siteFiles) extractClaims(Gw, rel, fs.readFileSync(path.join(ROOT, rel), 'utf8').replace(/\r\n?/g, '\n'));
  // clean transient props
  for (const G of [Gd, Gt, Gw, Gweb, Gide]) for (const nd of G.nodes.values()) { delete nd.weakFile; if (nd.kind === 'ui' && nd.declared === undefined) nd.declared = false; }

  fs.mkdirSync(OUT, { recursive: true });
  const write = (name, obj) => fs.writeFileSync(path.join(OUT, name), JSON.stringify(obj, null, 1) + '\n');
  const outs = { 'desktop.json': Gd.toJSON(), 'tui.json': Gt.toJSON(), 'website.json': Gw.toJSON(), 'web.json': Gweb.toJSON(), 'ide.json': Gide.toJSON() };
  for (const [k, v] of Object.entries(outs)) write(k, v);
  const count = (arr, f) => { const m = {}; for (const x of arr) m[f(x)] = (m[f(x)] || 0) + 1; return Object.fromEntries(Object.entries(m).sort((a, b) => cmp(a[0], b[0]))); };
  const stats = {
    files: { desktop: desktopFiles.length, tui: tuiFiles.length, website: siteFiles.length, web: webFiles.length, ide: ideFiles.length },
    graphs: Object.fromEntries(Object.entries(outs).map(([k, v]) => [k, { nodes: v.nodes.length, edges: v.edges.length, nodesByKind: count(v.nodes, x => x.kind), edgesByKind: count(v.edges, x => x.kind) }])),
    calls: { ...STATS },
    unresolvedTargets: Object.fromEntries(Object.entries(outs).map(([k, v]) => [k, v.nodes.filter(x => x.unresolved).length])),
    conventions: {
      preloadToIpc: 'invokes (preload -> ipc); ipcRenderer.on in preload is listens (preload -> ipc)',
      ipcToHandler: 'handles (ipc -> jsfunc main-process handler)',
      uiEdges: 'binds = ui -> handler jsfunc; renders = jsfunc -> ui (creates, looks up via $/getElementById/querySelector, or updates)',
      synthetic: 'inline handler functions get synthetic ids: on:<target>:<event>, ipc:<channel>, useInput, kb:<action>, on:<Tag>.<prop>',
      unresolved: 'js:?unresolved#<name> (bare call), #.<name> (member call whose name is a project function), #rpc:/ipc:/cfg:<expr> (dynamic strings)',
      dynamicUi: 'ui:<surface>#dyn:<file>:<def>/<var|builder:label> for elements created without a static id',
    },
  };
  write('frontend-stats.json', stats);
  const scipOut = argVal('--scip', '');
  if (scipOut) emitScip(path.resolve(ROOT, scipOut));
  process.stdout.write(JSON.stringify(stats.graphs, null, 1) + '\n' + JSON.stringify(stats.calls) + '\n');
}

if (ARGV.includes('--selfcheck')) selfcheck(); else main();
