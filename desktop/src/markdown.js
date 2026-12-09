'use strict';
// Small Markdown renderer for agent answers. It builds DOM nodes directly and
// sets all text through textContent, so nothing a model writes is ever parsed
// as HTML. Covers what coding agents actually emit: headings, paragraphs,
// lists (nested by indent, with task boxes), fenced code, inline code, bold,
// italic, strikethrough, links, block quotes, rules and pipe tables.
(() => {
  const h = (tag, cls, text) => { const n = document.createElement(tag); if (cls) n.className = cls; if (text !== undefined) n.textContent = text; return n; };
  const safeLink = url => { try { const u = new URL(url); return u.protocol === 'http:' || u.protocol === 'https:' ? u.href : null; } catch { return null; } };

  // ------------------------------------------------------------ inline --
  const INLINE = /(`+)([\s\S]*?[^`])\1(?!`)|\*\*([^*\n]+?)\*\*|__([^_\n]+?)__|~~([^~\n]+?)~~|\*([^*\s][^*\n]*?)\*|(?<![\w])_([^_\s][^_\n]*?)_(?![\w])|\[([^\]\n]+)\]\(([^)\s]+)(?:\s+"[^"]*")?\)|<(https?:\/\/[^>\s]+)>|(https?:\/\/[^\s<>()]+[^\s<>().,;:!?'"\]])/g;
  function inline(parent, text) {
    let last = 0;
    for (const m of text.matchAll(INLINE)) {
      if (m.index > last) parent.append(text.slice(last, m.index));
      last = m.index + m[0].length;
      if (m[2] !== undefined) parent.append(h('code', 'md-code', m[2].replace(/^ (.*) $/, '$1')));
      else if (m[3] !== undefined || m[4] !== undefined) { const b = h('strong'); inline(b, m[3] ?? m[4]); parent.append(b); }
      else if (m[5] !== undefined) { const s = h('del'); inline(s, m[5]); parent.append(s); }
      else if (m[6] !== undefined || m[7] !== undefined) { const i = h('em'); inline(i, m[6] ?? m[7]); parent.append(i); }
      else if (m[8] !== undefined) link(parent, m[8], m[9]);
      else link(parent, m[10] ?? m[11], m[10] ?? m[11]);
    }
    if (last < text.length) parent.append(text.slice(last));
  }
  function link(parent, label, href) {
    const url = safeLink(href);
    if (!url) { parent.append(label === href ? label : `${label} (${href})`); return; }
    const a = h('a', 'md-link'); a.href = url; a.dataset.url = url; a.title = url;
    // A bare URL is its own label; parsing it again would match itself forever.
    if (label === href) a.textContent = label; else inline(a, label);
    parent.append(a);
  }

  // ------------------------------------------------------------- blocks --
  const FENCE = /^(\s*)(`{3,}|~{3,})\s*([\w+#.-]*)[^`]*$/;
  const LIST = /^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/;
  const HEADING = /^(#{1,6})\s+(.*?)\s*#*\s*$/;
  const RULE = /^\s{0,3}([-*_])(\s*\1){2,}\s*$/;
  const TABLE_SEP = /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/;
  const cells = line => line.trim().replace(/^\|/, '').replace(/\|$/, '').split(/(?<!\\)\|/).map(c => c.trim().replace(/\\\|/g, '|'));

  function render(text, {onCopy} = {}) {
    const root = h('div', 'md');
    const lines = String(text ?? '').replace(/\r\n?/g, '\n').split('\n');
    blocks(root, lines, onCopy);
    return root;
  }
  function blocks(root, lines, onCopy) {
    let i = 0, para = [];
    const flush = () => { if (para.length) { const p = h('p'); inline(p, para.join('\n').trim()); root.append(p); para = []; } };
    while (i < lines.length) {
      const line = lines[i];
      let m;
      if (!line.trim()) { flush(); i++; continue; }
      if ((m = FENCE.exec(line))) {
        flush();
        const fence = m[2], lang = m[3], body = [];
        i++;
        while (i < lines.length && !new RegExp(`^\\s*${fence[0] === '`' ? '`' : '~'}{${fence.length},}\\s*$`).test(lines[i])) body.push(lines[i++]);
        i++; // closing fence (or end of a still-streaming answer)
        root.append(codeBlock(body.join('\n'), lang, onCopy));
        continue;
      }
      if ((m = HEADING.exec(line))) { flush(); const n = h(`h${Math.min(6, m[1].length + 2)}`, 'md-h'); inline(n, m[2]); root.append(n); i++; continue; }
      if (RULE.test(line)) { flush(); root.append(h('hr')); i++; continue; }
      if (/^\s*>/.test(line)) {
        flush();
        const quote = [];
        while (i < lines.length && /^\s*>/.test(lines[i])) quote.push(lines[i++].replace(/^\s*> ?/, ''));
        const q = h('blockquote'); blocks(q, quote, onCopy); root.append(q);
        continue;
      }
      if (line.includes('|') && i + 1 < lines.length && TABLE_SEP.test(lines[i + 1])) {
        flush();
        const head = cells(line); i += 2;
        const rows = [];
        while (i < lines.length && lines[i].includes('|') && lines[i].trim()) rows.push(cells(lines[i++]));
        root.append(table(head, rows));
        continue;
      }
      if (LIST.test(line)) { flush(); i = list(root, lines, i, onCopy); continue; }
      para.push(line); i++;
    }
    flush();
  }
  function list(root, lines, start, onCopy) {
    const first = LIST.exec(lines[start]);
    const indent = first[1].length, ordered = /\d/.test(first[2]);
    const node = h(ordered ? 'ol' : 'ul', 'md-list');
    if (ordered && parseInt(first[2], 10) !== 1) node.start = parseInt(first[2], 10);
    let i = start, item = null;
    while (i < lines.length) {
      const line = lines[i];
      const m = LIST.exec(line);
      if (m && m[1].length === indent && /\d/.test(m[2]) === ordered) {
        item = h('li');
        const task = /^\[([ xX])\]\s+(.*)$/.exec(m[3]);
        if (task) {
          item.className = 'md-task'; item.dataset.done = String(task[1] !== ' ');
          item.append(h('span', 'md-box', task[1] !== ' ' ? '✓' : ''), h('span', 'sr-only', task[1] !== ' ' ? 'Done: ' : 'To do: '));
          inline(item, task[2]);
        } else inline(item, m[3]);
        node.append(item); i++; continue;
      }
      if (m && m[1].length > indent && item) { i = list(item, lines, i, onCopy); continue; }
      if (m) break; // outdented, or a different kind of list
      if (!line.trim()) {
        // A blank line ends the list unless the next line continues it.
        const next = lines[i + 1];
        const nm = next !== undefined && LIST.exec(next);
        if (nm && nm[1].length >= indent) { i++; continue; }
        if (next !== undefined && item && /^\s+\S/.test(next) && next.match(/^\s*/)[0].length > indent) { i++; continue; }
        break;
      }
      if (item && !FENCE.test(line) && !HEADING.test(line) && !/^\s*>/.test(line)) { item.append(' '); inline(item, line.trim()); i++; continue; }
      break;
    }
    root.append(node);
    return i;
  }
  function table(head, rows) {
    const wrap = h('div', 'md-table-wrap'), t = h('table', 'md-table');
    const thead = h('thead'), tr = h('tr');
    for (const c of head) { const th = h('th'); th.scope = 'col'; inline(th, c); tr.append(th); }
    thead.append(tr); t.append(thead);
    const tbody = h('tbody');
    for (const row of rows) { const r = h('tr'); head.forEach((_, k) => { const td = h('td'); inline(td, row[k] ?? ''); r.append(td); }); tbody.append(r); }
    t.append(tbody); wrap.append(t);
    return wrap;
  }
  function codeBlock(code, lang, onCopy) {
    const wrap = h('div', 'md-pre');
    const bar = h('div', 'md-pre-bar');
    bar.append(h('span', 'md-lang', lang || 'text'));
    const copy = h('button', 'md-copy', 'Copy'); copy.type = 'button';
    copy.setAttribute('aria-label', `Copy ${lang || 'code'}`);
    copy.addEventListener('click', async () => {
      try { await onCopy?.(code); copy.textContent = 'Copied'; } catch { copy.textContent = 'Copy failed'; }
      setTimeout(() => { copy.textContent = 'Copy'; }, 1500);
    });
    bar.append(copy);
    const pre = h('pre'); pre.tabIndex = 0; pre.setAttribute('aria-label', `${lang || 'Code'} block`);
    const diffView = lang === 'diff' && window.overkillDiffView;
    if (!diffView) { pre.append(h('code', lang ? `lang-${lang}` : '', code)); wrap.append(bar, pre); return wrap; }
    // Diffs: coloured unified view, with a Side by side toggle.
    const unified = h('code', 'lang-diff');
    code.split('\n').forEach((line, i, all) => { const kind = diffView.lineKind(line); unified.append(h('span', `diff-line diff-${kind}`, line + (i < all.length - 1 ? '\n' : ''))); });
    pre.append(unified);
    let split = null;
    const toggle = h('button', 'md-copy diff-toggle', 'Side by side'); toggle.type = 'button';
    toggle.setAttribute('aria-pressed', 'false');
    toggle.addEventListener('click', () => {
      if (!split) split = sideBySideTable(diffView.sideBySide(code));
      const showSplit = !split.isConnected;
      if (showSplit) pre.replaceWith(split); else split.replaceWith(pre);
      toggle.textContent = showSplit ? 'Unified' : 'Side by side';
      toggle.setAttribute('aria-pressed', String(showSplit));
    });
    bar.insertBefore(toggle, copy);
    wrap.append(bar, pre);
    return wrap;
  }
  function sideBySideTable(files) {
    const wrap = h('div', 'diff-sbs-wrap'); wrap.tabIndex = 0; wrap.setAttribute('aria-label', 'Side-by-side diff');
    const t = h('table', 'diff-sbs');
    const cell = (side, cls) => {
      const num = h('td', `diff-num ${cls}`, side ? String(side.num) : '');
      const text = h('td', `diff-text ${cls}`, side ? side.text : '');
      return [num, text];
    };
    for (const file of files) {
      const head = h('tr', 'diff-file'); const th = h('th', '', file.file || 'Changes'); th.colSpan = 4; th.scope = 'colgroup'; head.append(th); t.append(head);
      for (const row of file.rows) {
        const tr = h('tr');
        if (row.type === 'hunk' || row.type === 'meta') { const td = h('td', `diff-${row.type}`, row.text); td.colSpan = 4; tr.append(td); }
        else tr.append(...cell(row.left, row.left ? `diff-${row.left.kind}` : 'diff-empty'), ...cell(row.right, row.right ? `diff-${row.right.kind}` : 'diff-empty'));
        t.append(tr);
      }
    }
    if (!files.length) { const tr = h('tr'); tr.append(h('td', 'diff-meta', 'No changes to show.')); t.append(tr); }
    wrap.append(t);
    return wrap;
  }

  window.overkillMarkdown = Object.freeze({render});
})();
