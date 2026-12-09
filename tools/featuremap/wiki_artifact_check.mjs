#!/usr/bin/env node
// wiki_artifact_check.mjs: test docs/wiki-artifact/ (node tools/featuremap/wiki.mjs --artifact) without a browser.
//
//   node tools/featuremap/wiki_artifact_check.mjs [dir]   (default docs/wiki-artifact; run.mjs calls it after the build)
//
// 1. index.html follows the Artifact page rules: it starts with the title, the viewport-fit meta and <style>; it has no
//    doctype/html/head/body tags, no external scripts, stylesheets, fonts or URLs, no alert/confirm/prompt/print and
//    no storage access; it is ASCII; every colour is a token defined on :root and redefined for both dark selectors,
//    and no component rule holds a literal colour; body uses the tokens; the outer wrapper carries the safe-area gutter.
// 2. Every page bundle parses, every manifest slug is in its bundle and every bundle page is in the manifest; every
//    href in every page is #<slug> or #<slug>--<anchor> and resolves to a page (and the anchor to an element id in it);
//    no page holds scripts, external links or src attributes; every search.json target resolves the same way.
// 3. Runs the page's inline script in a stand-in DOM (node:vm; fetch reads files from the folder): the overview renders
//    with no hash, every page renders through the router, an anchor link scrolls to its element, an unknown slug shows
//    "Page not found", and a search for "rewriter" returns hits.
// 4. File count under 255 (one publish call), each file under 16 MB, the folder under 40 MB.
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, '..', '..');
const DIR = path.resolve(ROOT, process.argv[2] || path.join('docs', 'wiki-artifact'));
const fail = [];
const notes = [];
const need = (cond, msg) => { if (!cond) fail.push(msg); return !!cond; };

if (!fs.existsSync(path.join(DIR, 'index.html'))) { console.error(`wiki_artifact_check: no ${path.join(DIR, 'index.html')}; run node tools/featuremap/wiki.mjs --artifact`); process.exit(1); }

// ---------------------------------------------------------------- files
const files = [];
const walk = d => { for (const e of fs.readdirSync(d, { withFileTypes: true }).sort((a, b) => (a.name < b.name ? -1 : 1))) { const p = path.join(d, e.name); if (e.isDirectory()) walk(p); else files.push([path.relative(DIR, p).split(path.sep).join('/'), fs.statSync(p).size]); } };
walk(DIR);
const total = files.reduce((s, f) => s + f[1], 0);
need(files.length < 255, `${files.length} files; one publish call takes at most 255`);
for (const [f, b] of files) need(b < 16 * 1048576, `${f} is ${(b / 1048576).toFixed(1)} MB (limit 16 MB)`);
need(total < 40 * 1048576, `folder is ${(total / 1048576).toFixed(1)} MB (limit 40 MB)`);

// ---------------------------------------------------------------- index.html rules
const html = fs.readFileSync(path.join(DIR, 'index.html'), 'utf8');
need(html.startsWith('<title>Overkill Wiki</title>\n<meta name="claude:viewport-fit-sides" content="cover">\n<style>'), 'index.html must start with <title>Overkill Wiki</title>, the viewport-fit meta, then <style>');
need(!/<!doctype|<\/?html[\s>]|<\/?head[\s>]|<\/?body[\s>]/i.test(html), 'index.html has a doctype/html/head/body tag');
need(!/[^\x00-\x7f]/.test(html), 'index.html has non-ASCII characters');
need(!/https?:|\/\/[a-z0-9.-]+\.[a-z]{2,}\//i.test(html), 'index.html mentions an absolute URL');
need(!/<link[\s>]|<script[^>]*\ssrc=|@import|url\(|<iframe|<img|<object|<embed/i.test(html), 'index.html loads an external resource');
const styles = [...html.matchAll(/<style>([\s\S]*?)<\/style>/g)].map(m => m[1]);
const scripts = [...html.matchAll(/<script(?: type="([^"]+)")?(?: id="([^"]+)")?>([\s\S]*?)<\/script>/g)];
need(styles.length === 1, `${styles.length} <style> blocks (want 1)`);
const code = scripts.filter(m => !m[1]).map(m => m[3]);
need(code.length === 1, `${code.length} inline scripts (want 1)`);
const js = code[0] || '';
need(!/\b(alert|confirm|prompt|print)\s*\(/.test(js.replace(/window\.print/g, 'X')) && !/window\.print/.test(js), 'script calls alert/confirm/prompt/print');
need(!/localStorage|sessionStorage|indexedDB|document\.cookie/.test(js), 'script uses browser storage (none is needed; if added, it must be a try/catch convenience)');
need(!/\.style\.display|\.style\[/.test(js), 'script toggles style.display (use el.hidden)');
need(!/download=|createObjectURL/.test(html), 'index.html offers a download');
need(/fetch\('pages\/'\+/.test(js) && /fetch\('search\.json'\)/.test(js), 'script does not fetch pages/<bundle>.json and search.json by relative URL');

// CSS: tokens on :root, the dark media block, the explicit dark block; literal colours only inside those three
const css = (styles[0] || '').trim();
const COLOR_RE = /#[0-9a-fA-F]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch)\(|(?<![\w-])(?:white|black|red|green|blue|gray|grey|silver|maroon|purple|orange|yellow|navy|teal|aqua|fuchsia|lime|olive)(?![\w-])/;
const rootM = /^:root\{([^}]*)\}/.exec(css);
const darkM = /@media \(prefers-color-scheme: dark\)\{:root:not\(\[data-theme="light"\]\)\{([^}]*)\}\}/.exec(css);
const explM = /:root\[data-theme="dark"\]\{([^}]*)\}/.exec(css);
const tokens = s => { const m = new Map(); for (const d of (s || '').split(';')) { const i = d.indexOf(':'); if (i > 0) m.set(d.slice(0, i).trim(), d.slice(i + 1).trim()); } return m; };
if (need(rootM && darkM && explM, 'CSS lacks the :root / dark media / [data-theme="dark"] token blocks')) {
  const L = tokens(rootM[1]), Dm = tokens(darkM[1]), De = tokens(explM[1]);
  const colorTokens = [...L.keys()].filter(k => k.startsWith('--') && COLOR_RE.test(L.get(k)));
  need(colorTokens.length >= 20, `only ${colorTokens.length} colour tokens on :root`);
  for (const k of colorTokens) { need(Dm.has(k), `dark media block does not redefine ${k}`); need(De.has(k) && De.get(k) === Dm.get(k), `[data-theme="dark"] does not repeat ${k} from the dark media block`); }
  for (const [k] of [...Dm, ...De]) if (k.startsWith('--')) need(L.has(k), `${k} is defined for dark but not first on bare :root`);
  need(Dm.get('color-scheme') === 'dark' && De.get('color-scheme') === 'dark', 'dark blocks must set color-scheme: dark');
  need(css.indexOf(rootM[0]) < css.indexOf(darkM[0]) && css.indexOf(darkM[0]) < css.indexOf(explM[0]), 'token blocks out of order');
  const rest = css.replace(rootM[0], '').replace(darkM[0], '').replace(explM[0], '');
  const lit = rest.split('}').filter(r => COLOR_RE.test(r.replace(/var\(--[\w-]+\)/g, '')));
  need(!lit.length, `component rules with literal colours: ${lit.slice(0, 3).join(' | ')}`);
  // every var() names a property defined somewhere: a :root token, or a local (non-colour) helper such as the header's gutter
  const local = new Set([...rest.matchAll(/[{;](--[\w-]+):([^;}]*)/g)].filter(m => !COLOR_RE.test(m[2])).map(m => m[1]));
  for (const v of rest.matchAll(/var\((--[\w-]+)\)/g)) need(L.has(v[1]) || local.has(v[1]), `var(${v[1]}) is not defined`);
}
need(/(^|\n)body\{[^}]*background:var\(--bg\)[^}]*color:var\(--fg\)/.test(css), 'body must set background: var(--bg); color: var(--fg)');
need(/padding-left:max\(16px, env\(safe-area-inset-left, 0px\)\);padding-right:max\(16px, env\(safe-area-inset-right, 0px\)\);padding-block:/.test(css), 'outer wrapper lacks the safe-area side gutter and padding-block');
need(!/(^|\n|\})\s*:root\{[^}]*padding/.test(css), ':root padding is overridden');
need(/position:sticky;top:env\(safe-area-inset-top, 0px\)/.test(css) && /body::before\{[^}]*position:fixed[^}]*height:env\(safe-area-inset-top,0px\)[^}]*background:var\(--header-bg\)/.test(css), 'sticky header without the safe-area top and the body::before band');
need(/:focus-visible\{outline:/.test(css), 'no visible keyboard focus style');
need(/@media \(prefers-reduced-motion: reduce\)/.test(css), 'no prefers-reduced-motion rule');
need(/@media \(max-width: 860px\)/.test(css) && /\.side\[hidden\]\{display:none\}/.test(css), 'no narrow layout / hidden nav drawer');
need(/\.tw\{overflow-x:auto/.test(css) && /\.sx\{overflow-x:auto/.test(css) && /pre\{[^}]*overflow-x:auto/.test(css), 'tables, chain SVGs and pre need their own overflow-x:auto container');
need(/font-variant-numeric:tabular-nums/.test(css), 'counts need tabular-nums');

// ---------------------------------------------------------------- manifest, bundles, links
const manM = scripts.find(m => m[1] === 'application/json' && m[2] === 'wiki-manifest');
let M = null;
try { M = JSON.parse(manM[3]); } catch (e) { fail.push(`manifest does not parse: ${e.message}`); }
const SLUG_RE = /^[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*$/;
const bundles = new Map();
const pageHTML = new Map();
if (M) {
  need(M.pages[M.home], `home slug ${M.home} has no page`);
  for (const [slug, [b]] of Object.entries(M.pages)) {
    need(SLUG_RE.test(slug), `slug "${slug}" is not ASCII letters, digits and single hyphens`);
    if (!bundles.has(b)) {
      let j = null;
      try { j = JSON.parse(fs.readFileSync(path.join(DIR, 'pages', b + '.json'), 'utf8')); } catch (e) { fail.push(`pages/${b}.json: ${e.message}`); }
      bundles.set(b, j);
      if (j) for (const [s, pg] of Object.entries(j)) { need(M.pages[s] && M.pages[s][0] === b, `pages/${b}.json holds ${s}, which the manifest does not place there`); need(pg && typeof pg.title === 'string' && typeof pg.html === 'string', `pages/${b}.json: ${s} lacks title/html`); if (pg) pageHTML.set(s, pg.html); }
    }
    const j = bundles.get(b);
    need(j && j[slug], `${slug}: missing from pages/${b}.json`);
  }
  const bundleFiles = files.filter(f => f[0].startsWith('pages/')).map(f => f[0].slice(6, -5));
  for (const b of bundleFiles) need(bundles.has(b), `pages/${b}.json is not referenced by the manifest`);
  for (const a of html.replace(/<script[\s\S]*?<\/script>/g, '').matchAll(/href="([^"]*)"/g)) need(/^#/.test(a[1]) && M.pages[a[1].slice(1) || M.home], `shell link ${a[1]} does not resolve`);
}
const idsOf = new Map();
const ids = slug => { if (!idsOf.has(slug)) idsOf.set(slug, new Set([...(pageHTML.get(slug) || '').matchAll(/\sid="([^"]+)"/g)].map(m => m[1]))); return idsOf.get(slug); };
const resolve = (h, where) => {
  if (!need(h.startsWith('#'), `${where}: link ${h} is not a #hash link`)) return false;
  const v = h.slice(1), i = v.indexOf('--');
  const slug = i < 0 ? v : v.slice(0, i), anc = i < 0 ? '' : v.slice(i + 2);
  if (!need(M && M.pages[slug] && pageHTML.has(slug), `${where}: ${h} names no page`)) return false;
  if (anc) return need(/^[A-Za-z0-9-]+$/.test(anc) && ids(slug).has('x-' + anc), `${where}: ${h} has no element x-${anc} on ${slug}`);
  return true;
};
let links = 0, anchored = 0, svgs = 0;
for (const [slug, h] of pageHTML) {
  need(!/<(script|link|iframe|img|object|embed|style|video|audio|source)[\s>]|<[a-z][^>]*\s(src|srcset|action|formaction)=/i.test(h), `${slug}: page holds a script, stylesheet or embedded resource`);
  need(!/<!doctype|<\/?html[\s>]|<\/?head[\s>]|<\/?body[\s>]/i.test(h), `${slug}: page holds a document tag`);
  need(/^(<div class="crumbs">[\s\S]*?<\/div>)?<h1 tabindex="-1">/.test(h), `${slug}: page does not start with crumbs and an h1`);
  for (const m of h.matchAll(/href="([^"]*)"/g)) { links++; if (m[1].includes('--')) anchored++; resolve(m[1].replace(/&amp;/g, '&'), slug); }
  for (const s of h.matchAll(/<svg\b[^>]*>[\s\S]*?<\/svg>/g)) { svgs++; need(!/\s(fill|stroke|color|style)="[^"]*(#[0-9a-f]{3,8}|rgb|hsl)/i.test(s[0]), `${slug}: SVG with a literal colour`); }
}
need(svgs > 0, 'no inline chain SVG in any page');
let search = null;
try { search = JSON.parse(fs.readFileSync(path.join(DIR, 'search.json'), 'utf8')); } catch (e) { fail.push(`search.json: ${e.message}`); }
let searchLinked = 0;
if (search) {
  need(Array.isArray(search) && search.length > 1000, 'search.json is not one array of records');
  for (const [i, r] of search.entries()) { if (!need(Array.isArray(r) && r.length === 5 && typeof r[0] === 'string' && typeof r[2] === 'string', `search.json[${i}] malformed`)) break; if (r[2]) { searchLinked++; resolve(r[2], `search.json[${i}] ${r[0]}`); } }
}

// ---------------------------------------------------------------- run the script in a stand-in DOM
const fetched = [];
const scrolled = [];
class El {
  constructor(tag, id, parent) { this.tagName = tag.toUpperCase(); this.id = id || ''; this.attrs = {}; this.listeners = {}; this._html = ''; this.hidden = false; this.parentNode = parent || null; this.textContent = ''; this.value = ''; this.open = false; const cl = new Set(); this.classList = { add: c => cl.add(c), remove: c => cl.delete(c), toggle: (c, f) => ((f ?? !cl.has(c)) ? cl.add(c) : cl.delete(c)), contains: c => cl.has(c) }; }
  get innerHTML() { return this._html; }
  set innerHTML(v) { this._html = String(v); }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null; }
  removeAttribute(k) { delete this.attrs[k]; }
  hasAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k); }
  addEventListener(t, f) { (this.listeners[t] ||= []).push(f); }
  emit(t, ev = {}) { for (const f of this.listeners[t] || []) f({ preventDefault() {}, target: this, ...ev }); }
  contains(x) { return x === this; }
  focus() { doc.activeElement = this; }
  scrollIntoView() { scrolled.push(this.id); }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  querySelectorAll(sel) {
    if (sel === 'a[data-slug]') return navLinks;
    if (sel === 'h1') return /<h1[\s>]/.test(this._html) ? [new El('h1', '', this)] : [];
    if (sel === 'a.r') return [...this._html.matchAll(/<a class="r"[^>]*href="([^"]*)"/g)].map(m => { const a = new El('a', '', this); a.attrs.href = m[1].replace(/&amp;/g, '&'); return a; });
    throw new Error(`stub querySelectorAll does not know ${sel}`);
  }
}
const navLinks = [...html.matchAll(/<a href="#([^"]+)" data-slug="([^"]+)"/g)].map(m => { const a = new El('a'); a.attrs.href = '#' + m[1]; a.attrs['data-slug'] = m[2]; return a; });
const known = new Map();
const doc = {
  activeElement: null, listeners: {},
  getElementById(id) {
    if (known.has(id)) return known.get(id);
    if (id.startsWith('x-') && main._html.includes(` id="${id}"`)) { const e = new El('span', id, main); return e; }
    return null;
  },
  addEventListener(t, f) { (this.listeners[t] ||= []).push(f); },
};
const manifestEl = new El('script', 'wiki-manifest'); manifestEl.textContent = manM ? manM[3] : '{}';
const main = new El('main', 'main'), nav = new El('nav', 'nav'), navbtn = new El('button', 'navbtn'), q = new El('input', 'q'), res = new El('div', 'results');
res.hidden = true;
for (const e of [manifestEl, main, nav, navbtn, q, res]) known.set(e.id, e);
const winListeners = {};
const location = { hash: '' };
const sandbox = {
  document: doc, location, console, JSON, Promise, setTimeout, Error, String, Object, Array,
  fetch(url) {
    fetched.push(url);
    if (/^[a-z]+:|^\/|\.\./i.test(url)) return Promise.reject(new Error(`absolute or parent URL ${url}`));
    const p = path.join(DIR, url);
    if (!fs.existsSync(p)) return Promise.resolve({ ok: false, status: 404, json: () => Promise.reject(new Error('404')) });
    const text = fs.readFileSync(p, 'utf8');
    return Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(JSON.parse(text)) });
  },
  addEventListener(t, f) { (winListeners[t] ||= []).push(f); },
  scrollTo() { scrolled.push('(top)'); },
};
sandbox.window = sandbox;
const flush = async () => { for (let i = 0; i < 20; i++) await new Promise(r => setImmediate(r)); };
const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
let rendered = 0, searchHits = 0, searchShown = 0;
try {
  vm.runInNewContext(js, sandbox, { filename: 'index.html#script', timeout: 10000 });
  await flush();
  const W = sandbox.OverkillWiki;
  need(W && typeof W.route === 'function', 'script does not expose its router');
  need(main.innerHTML.includes('<h1 tabindex="-1">Overview</h1>'), `overview did not render with no hash: ${main.innerHTML.slice(0, 120)}`);
  need(navLinks.some(a => a.getAttribute('data-slug') === M.home && a.getAttribute('aria-current') === 'page'), 'overview nav link not marked current');
  need(navbtn.getAttribute('aria-expanded') === 'true' && nav.hidden === false, 'nav should be open at desktop width');
  // every page through the router
  for (const [slug, [, title]] of Object.entries(M.pages)) {
    location.hash = '#' + slug;
    await W.route(false);
    if (need(main.innerHTML.includes(`<h1 tabindex="-1">${esc(title)}</h1>`), `#${slug} did not render "${title}"`)) rendered++;
  }
  // an anchor link from some page body
  const withAnchor = [...pageHTML.values()].map(h => /href="#([A-Za-z0-9-]+)--([A-Za-z0-9-]+)"/.exec(h)).find(Boolean);
  if (need(withAnchor, 'no #slug--anchor link in any page')) {
    location.hash = `#${withAnchor[1]}--${withAnchor[2]}`;
    scrolled.length = 0;
    for (const f of winListeners.hashchange || []) f({});
    await flush();
    need(scrolled.includes('x-' + withAnchor[2]), `#${withAnchor[1]}--${withAnchor[2]} did not scroll to x-${withAnchor[2]} (scrolled: ${scrolled.join(',')})`);
    notes.push(`anchor ${location.hash} scrolled to x-${withAnchor[2]}`);
  }
  location.hash = '#no-such-page';
  await W.route(false);
  need(main.innerHTML.includes('Page not found'), 'unknown slug did not show "Page not found"');
  location.hash = '#bad..slug';
  await W.route(false);
  need(main.innerHTML.includes('Page not found'), 'malformed hash did not show "Page not found"');
  // search: typing fetches search.json once, then renders hits
  need(!fetched.includes('search.json'), 'search.json fetched before search was used');
  q.value = 'rewriter';
  q.emit('input');
  await flush();
  searchHits = W.search('rewriter').length;
  searchShown = (res.innerHTML.match(/class="r"/g) || []).length;
  need(searchHits > 0 && searchShown > 0 && !res.hidden, `search for "rewriter" found ${searchHits} (shown ${searchShown})`);
  for (const m of res.innerHTML.matchAll(/<a class="r"[^>]*href="([^"]*)"/g)) resolve(m[1].replace(/&amp;/g, '&'), 'search result');
  need(fetched.filter(u => u === 'search.json').length === 1, 'search.json fetched more than once');
  need(fetched.every(u => /^(pages\/[a-z0-9-]+\.json|search\.json)$/.test(u)), `unexpected fetches: ${fetched.filter(u => !/^(pages\/[a-z0-9-]+\.json|search\.json)$/.test(u)).join(', ')}`);
  need(new Set(fetched).size === fetched.length, 'a bundle was fetched twice (cache miss)');
} catch (e) {
  fail.push(`script threw: ${e && e.stack || e}`);
}

const summary = `${files.length} files, ${(total / 1048576).toFixed(1)} MB; ${M ? Object.keys(M.pages).length : 0} pages in ${bundles.size} bundles; ${links} links (${anchored} with anchors) and ${searchLinked} search targets resolved; ${svgs} chain SVGs; ${rendered} pages rendered by the router; search "rewriter": ${searchHits} hits, ${searchShown} shown`;
if (fail.length) {
  console.error(`wiki_artifact_check: FAIL (${fail.length})\n  ${[...new Set(fail)].slice(0, 40).join('\n  ')}\n${summary}`);
  process.exit(1);
}
console.log(`wiki_artifact_check: ok: ${summary}${notes.length ? '; ' + notes.join('; ') : ''}`);
