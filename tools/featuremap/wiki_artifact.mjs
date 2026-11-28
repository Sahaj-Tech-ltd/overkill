// wiki_artifact.mjs: the shell page and writer for `node tools/featuremap/wiki.mjs --artifact`.
//
// wiki.mjs renders every wiki page body in artifact mode (links become #<slug> or #<slug>--<anchor>, repo-file links
// become text) and hands the bodies here. This module writes docs/wiki-artifact/:
//
//   index.html        one shell page that follows the claude.ai Artifact page rules: no doctype/html/head/body tags,
//                     inline CSS and JS only, no network except same-folder fetch(), theme tokens, safe-area gutters
//   pages/<b>.json    page bundles {"<slug>": {"title", "html"}, ...}: core, sub-<page>, ref-<kind>, feat-NN (50 each)
//   search.json       one array of [title, kind, "#<slug>[--<anchor>]" or "", subtitle, rank penalty]
//
// The router reads location.hash, finds the slug's bundle in the inline manifest, fetch()es and caches the bundle, and
// renders the page; "--<anchor>" scrolls to element id "x-<anchor>" after render. Everything is built from sorted
// inputs with no clock, so two runs write identical bytes. wiki_artifact_check.mjs tests the result without a browser.
import fs from 'node:fs';
import path from 'node:path';

const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
// HTML text outside <script>/<style>: non-ASCII as numeric references, so the shell page is pure ASCII
const ascii = s => s.replace(/[^\x00-\x7f]/gu, c => '&#x' + c.codePointAt(0).toString(16) + ';');
// JSON inside <script type="application/json">: no "<" (so no "</script>") and no non-ASCII
const scriptJSON = v => JSON.stringify(v).replace(/[<>&\u2028\u2029\u007f-\uffff]/g, c => '\\u' + c.charCodeAt(0).toString(16).padStart(4, '0'));

// Light values first on bare :root, then the same names for dark (media query unless data-theme="light", and the
// explicit data-theme="dark"). Component rules below use only these tokens.
const LIGHT = {
  '--bg': '#f6f7f8', '--bg-raised': '#ffffff', '--fg': '#1a1e23', '--fg-muted': '#58616b', '--fg-faint': '#848c96',
  '--line': '#dde1e5', '--line-strong': '#c4cad1', '--panel': '#edf0f2', '--code-bg': '#eaedf0', '--header-bg': '#ffffff',
  '--accent': '#0a6a92', '--accent-soft': '#e1eef4', '--link': '#0a6a92', '--link-line': '#9cc3d5', '--focus': '#0a6a92',
  '--shadow': 'rgba(16, 24, 32, 0.14)',
  '--ok-fg': '#1b6a39', '--ok-bg': '#e1f1e6', '--info-fg': '#1c5a8f', '--info-bg': '#e2ecf6', '--warn-fg': '#7a5200',
  '--warn-bg': '#f7ecd2', '--bad-fg': '#a3221a', '--bad-bg': '#fbe3e0', '--bad-line': '#c9382d', '--chat-fg': '#0e665f',
  '--chat-bg': '#dcefed', '--muted-bg': '#edf0f2', '--muted-fg': '#58616b',
  '--go-fill': '#e5eef6', '--go-stroke': '#5884ad', '--js-fill': '#f3eedd', '--js-stroke': '#a68e3e', '--br-fill': '#ecefe9',
  '--br-stroke': '#788868', '--ui-fill': '#e1f1e6', '--ui-stroke': '#2b884d', '--q-fill': '#fbe3e0', '--q-stroke': '#c9382d',
  '--q-fg': '#a3221a',
};
const DARK = {
  '--bg': '#121417', '--bg-raised': '#181b1f', '--fg': '#e2e5e9', '--fg-muted': '#9aa2ac', '--fg-faint': '#6e7781',
  '--line': '#2a2f35', '--line-strong': '#3b4149', '--panel': '#1d2126', '--code-bg': '#21262c', '--header-bg': '#171a1e',
  '--accent': '#5cb4dd', '--accent-soft': '#16303d', '--link': '#6bbde3', '--link-line': '#2f5d72', '--focus': '#6bbde3',
  '--shadow': 'rgba(0, 0, 0, 0.55)',
  '--ok-fg': '#7fd39c', '--ok-bg': '#163020', '--info-fg': '#8cbbeb', '--info-bg': '#162738', '--warn-fg': '#e7c26c',
  '--warn-bg': '#33290e', '--bad-fg': '#ff9d93', '--bad-bg': '#3c1916', '--bad-line': '#e2655b', '--chat-fg': '#72d1c7',
  '--chat-bg': '#11302d', '--muted-bg': '#22272d', '--muted-fg': '#a3abb4',
  '--go-fill': '#172839', '--go-stroke': '#5f8db8', '--js-fill': '#2a2615', '--js-stroke': '#ab9446', '--br-fill': '#1f251b',
  '--br-stroke': '#88997a', '--ui-fill': '#163020', '--ui-stroke': '#5fc082', '--q-fill': '#3c1916', '--q-stroke': '#e2655b',
  '--q-fg': '#ff9d93',
};
const decl = o => Object.keys(o).map(k => `${k}:${o[k]}`).join(';');

const SANS = '-apple-system,BlinkMacSystemFont,"Segoe UI Variable Text","Segoe UI",system-ui,Roboto,"Helvetica Neue",Arial,sans-serif';
const MONO = 'ui-monospace,"SF Mono",SFMono-Regular,"Cascadia Mono",Consolas,"Liberation Mono",Menlo,monospace';

export const CSS = `:root{${decl(LIGHT)};color-scheme:light;--sans:${SANS};--mono:${MONO};--hh:52px}
@media (prefers-color-scheme: dark){:root:not([data-theme="light"]){${decl(DARK)};color-scheme:dark}}
:root[data-theme="dark"]{${decl(DARK)};color-scheme:dark}
*,*::before,*::after{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font:15px/1.6 var(--sans);-webkit-text-size-adjust:100%;text-rendering:optimizeLegibility}
body::before{content:"";position:fixed;top:0;left:0;right:0;height:env(safe-area-inset-top,0px);background:var(--header-bg);z-index:40}
.app{padding-left:max(16px, env(safe-area-inset-left, 0px));padding-right:max(16px, env(safe-area-inset-right, 0px));padding-block:0 40px}
a{color:var(--link);text-decoration:underline;text-decoration-color:var(--link-line);text-decoration-thickness:1px;text-underline-offset:2px}
a:hover{text-decoration-color:var(--link)}
:focus-visible{outline:2px solid var(--focus);outline-offset:2px;border-radius:2px}
main:focus,h1:focus{outline:none}
h1:focus-visible{outline:2px solid var(--focus)}
code,pre,kbd,.chain text{font-family:var(--mono)}
code{font-size:.86em;background:var(--code-bg);padding:.08em .35em;border-radius:3px;overflow-wrap:anywhere}
pre{font-size:13px;line-height:1.5;background:var(--code-bg);padding:10px 12px;border-radius:4px;overflow-x:auto;max-width:100%}
.vh{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0);white-space:nowrap}

.top{--gl:max(16px, env(safe-area-inset-left, 0px));--gr:max(16px, env(safe-area-inset-right, 0px));position:sticky;top:env(safe-area-inset-top, 0px);z-index:30;background:var(--header-bg);border-bottom:1px solid var(--line);box-shadow:calc(-1 * var(--gl)) -1px 0 var(--header-bg),var(--gr) -1px 0 var(--header-bg),calc(-1 * var(--gl)) 0 0 var(--line),var(--gr) 0 0 var(--line)}
.bar{display:flex;flex-wrap:wrap;align-items:center;gap:8px 16px;min-height:var(--hh);padding-block:8px}
.brand{display:flex;align-items:baseline;gap:6px;color:var(--fg);text-decoration:none;font-weight:650;font-size:15px;letter-spacing:-.005em;white-space:nowrap}
.brand span{font-weight:450;color:var(--fg-muted)}
.brand::before{content:"";align-self:center;width:10px;height:10px;background:var(--accent);border-radius:2px}
.search{position:relative;flex:1 1 320px;min-width:0;max-width:560px}
#q{width:100%;height:34px;padding:0 34px 0 10px;border:1px solid var(--line-strong);border-radius:5px;background:var(--bg);color:var(--fg);font:14px var(--sans)}
#q::placeholder{color:var(--fg-faint)}
.search kbd{position:absolute;right:8px;top:7px;font-size:11px;line-height:18px;padding:0 5px;border:1px solid var(--line-strong);border-radius:3px;color:var(--fg-faint);background:var(--bg-raised);pointer-events:none}
#results{position:absolute;left:0;right:0;top:calc(100% + 4px);max-height:min(70vh, 560px);overflow-y:auto;overflow-x:hidden;background:var(--bg-raised);border:1px solid var(--line-strong);border-radius:5px;box-shadow:0 12px 32px var(--shadow);z-index:35}
#results .r{display:grid;grid-template-columns:72px minmax(0,1fr);column-gap:10px;padding:7px 10px;border-bottom:1px solid var(--line);color:var(--fg);text-decoration:none;font-size:14px}
#results .r:last-child{border-bottom:0}
#results a.r:hover,#results a.r.sel{background:var(--accent-soft)}
#results .k{grid-row:span 2;font:11px/20px var(--mono);text-transform:uppercase;color:var(--fg-faint);overflow:hidden;text-overflow:ellipsis}
#results .t{min-width:0;overflow-wrap:anywhere}
#results .s{min-width:0;font-size:12px;color:var(--fg-muted);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
#results .none{display:block;color:var(--fg-muted)}
#results .more{display:block;font-size:12px;color:var(--fg-faint)}
#navbtn{margin-left:auto;height:32px;padding:0 12px;border:1px solid var(--line-strong);border-radius:5px;background:var(--bg-raised);color:var(--fg);font:500 13px var(--sans);cursor:pointer}
#navbtn[aria-expanded="true"]{background:var(--panel)}

.layout{display:grid;grid-template-columns:236px minmax(0,1fr);gap:40px;align-items:start;max-width:1320px}
.side{min-width:0;position:sticky;top:calc(env(safe-area-inset-top, 0px) + var(--hh) + 1px);max-height:calc(100vh - var(--hh) - 1px - env(safe-area-inset-top, 0px));overflow-y:auto;padding:14px 4px 32px 0;font-size:13.5px}
.side[hidden]{display:none}
.side .st{margin:18px 0 4px;padding-left:8px;font-size:11px;font-weight:650;letter-spacing:.06em;text-transform:uppercase;color:var(--fg-faint)}
.side .sec:first-child .st{margin-top:4px}
.side ul{list-style:none;margin:0;padding:0}
.side a{display:flex;justify-content:space-between;gap:8px;padding:3px 8px;border-left:2px solid transparent;color:var(--fg-muted);text-decoration:none}
.side a>span:first-child{min-width:0}
.side a:hover{color:var(--fg);background:var(--panel)}
.side a[aria-current="page"]{color:var(--fg);font-weight:600;border-left-color:var(--accent);background:var(--accent-soft)}
.side .n{font-variant-numeric:tabular-nums;color:var(--fg-faint);font-weight:400}

main{min-width:0;max-width:980px;padding-block:20px 24px;overflow-wrap:break-word}
main [id]{scroll-margin-top:calc(env(safe-area-inset-top, 0px) + var(--hh) + 12px)}
.crumbs{font-size:13px;color:var(--fg-muted);margin-bottom:2px}
h1{margin:0 0 14px;font-size:28px;line-height:1.2;font-weight:680;letter-spacing:-.015em}
h2{margin:36px 0 10px;padding-bottom:6px;border-bottom:1px solid var(--line);font-size:20px;line-height:1.3;font-weight:650;letter-spacing:-.01em}
h3{margin:26px 0 8px;font-size:16.5px;line-height:1.35;font-weight:640}
h4,h5,h6{margin:20px 0 6px;font-size:15px;font-weight:640}
p,ul,ol{margin:8px 0}
ul,ol{padding-left:22px}
li{margin:2px 0}
.loading,.empty{color:var(--fg-muted)}

.tw{overflow-x:auto;max-width:100%;margin:12px 0;border:1px solid var(--line);border-radius:4px;background:var(--bg-raised)}
table{border-collapse:collapse;font-size:13.5px;line-height:1.45;min-width:50%;font-variant-numeric:tabular-nums}
th,td{padding:5px 10px;text-align:left;vertical-align:top;border-bottom:1px solid var(--line)}
th{position:relative;background:var(--panel);font-size:12px;font-weight:650;letter-spacing:.02em;color:var(--fg-muted);white-space:nowrap}
tbody tr:last-child td{border-bottom:0}
td+td,th+th{border-left:1px solid var(--line)}
table.num td:not(:first-child){text-align:right}
td code{font-size:.92em}

.badge{display:inline-block;padding:0 6px;border-radius:3px;font:600 11.5px/1.65 var(--mono);letter-spacing:.01em;background:var(--muted-bg);color:var(--muted-fg);white-space:nowrap;vertical-align:.08em}
.badge.ok{background:var(--ok-bg);color:var(--ok-fg)}
.badge.info{background:var(--info-bg);color:var(--info-fg)}
.badge.warn{background:var(--warn-bg);color:var(--warn-fg)}
.badge.chat{background:var(--chat-bg);color:var(--chat-fg)}
.badge.muted{background:var(--muted-bg);color:var(--muted-fg)}
.badge.bad{background:var(--bad-bg);color:var(--bad-fg);box-shadow:inset 0 0 0 1px var(--bad-line);font-weight:700}
.badge.bad::before{content:"";display:inline-block;width:6px;height:6px;margin-right:5px;background:currentColor;vertical-align:.1em}
.banner{margin:14px 0;padding:10px 14px;border:1px solid var(--bad-line);border-left-width:4px;background:var(--bad-bg);color:var(--fg);font-size:14px}
.banner strong{color:var(--bad-fg)}
.banner ul{margin:6px 0 0}
.unverified-ref{color:var(--bad-fg);text-decoration:line-through;text-decoration-color:var(--bad-line)}
.note{margin:10px 0;padding:2px 0 2px 12px;border-left:2px solid var(--line-strong);color:var(--fg-muted);font-size:14px}
.prose{margin:10px 0;padding-left:16px;border-left:2px solid var(--accent)}
.src{color:var(--fg-muted)}
.src code{color:inherit}
sup.feats{font-size:11px;margin-left:3px;line-height:0}
sup.feats a{margin-right:4px}
details{margin:10px 0;padding:6px 12px;border:1px solid var(--line);border-radius:4px;background:var(--bg-raised)}
details[open]{padding-bottom:10px}
summary{cursor:pointer;font-weight:600;font-size:14px}
summary:hover{color:var(--accent)}
ul.cols{display:block;columns:2;column-gap:28px;font-size:13.5px}

.chainfig{margin:10px 0 18px}
.chainfig figcaption{margin-top:4px;font-size:12.5px;color:var(--fg-muted)}
.sx{overflow-x:auto;max-width:100%}
.sx svg{display:block;min-width:520px}
.chain text{font-size:12px;fill:var(--fg)}
.chain .kd{font-weight:700;fill:var(--fg-muted)}
.chain .fl{fill:var(--fg-muted)}
.chain .ek{fill:var(--fg-muted);font-size:11px}
.chain rect{stroke-width:1.2}
.chain .ar{stroke:var(--fg-faint)}
.chain .ah{fill:none;stroke:var(--fg-faint)}
.k-go rect{fill:var(--go-fill);stroke:var(--go-stroke)}
.k-js rect{fill:var(--js-fill);stroke:var(--js-stroke)}
.k-bridge rect{fill:var(--br-fill);stroke:var(--br-stroke)}
.k-ui rect{fill:var(--ui-fill);stroke:var(--ui-stroke)}
.k-q rect{fill:var(--q-fill);stroke:var(--q-stroke);stroke-width:2;stroke-dasharray:5 3}
.k-q .kd,.k-q .id,.k-q .fl{fill:var(--q-fg)}

.foot{margin-top:24px;padding-top:12px;border-top:1px solid var(--line);font-size:12.5px;color:var(--fg-faint)}

@media (max-width: 860px){
.layout{grid-template-columns:minmax(0,1fr);gap:0}
.side{position:static;max-height:none;overflow:visible;margin:0;padding:8px 0 14px;border-bottom:1px solid var(--line);columns:2;column-gap:20px}
.side .sec{break-inside:avoid}
.search{order:3;flex-basis:100%;max-width:none}
main{padding-block:14px 20px}
h1{font-size:24px}
h2{font-size:18.5px}
ul.cols{columns:1}
}
@media (min-width: 861px){#navbtn{display:none}}
@media (max-width: 480px){.side{columns:1}}
@media (prefers-reduced-motion: reduce){*,*::before,*::after{animation:none!important;transition:none!important;scroll-behavior:auto!important}}
`;

// The router and search. ASCII only, no external requests except fetch() of files next to index.html.
export const JS = `(function(){
'use strict';
var M=JSON.parse(document.getElementById('wiki-manifest').textContent);
var main=document.getElementById('main'),nav=document.getElementById('nav'),navbtn=document.getElementById('navbtn');
var q=document.getElementById('q'),res=document.getElementById('results');
var cache={},cur=null,seq=0,idx=null,idxLoading=null,sel=-1;
var mq=(typeof window.matchMedia==='function')?window.matchMedia('(max-width: 860px)'):null;
function narrow(){return !!(mq&&mq.matches)}
function esc(t){return String(t).replace(/[&<>"]/g,function(c){return{'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]})}
function setNav(open){nav.hidden=!open;navbtn.setAttribute('aria-expanded',open?'true':'false')}
function syncNav(){setNav(!narrow())}
if(mq){if(mq.addEventListener)mq.addEventListener('change',syncNav);else if(mq.addListener)mq.addListener(syncNav)}
syncNav();
navbtn.addEventListener('click',function(){setNav(nav.hidden)});
function bundle(name){
  if(!cache[name]){
    cache[name]=fetch('pages/'+name+'.json').then(function(r){if(!r.ok)throw new Error('pages/'+name+'.json: HTTP '+r.status);return r.json()});
    cache[name].catch(function(){delete cache[name]});
  }
  return cache[name];
}
function parse(){
  var h=String(location.hash||'').replace(/^#/,''),i=h.indexOf('--');
  var s=i<0?h:h.slice(0,i),a=i<0?'':h.slice(i+2);
  if(!/^[A-Za-z0-9-]*$/.test(s))s='(invalid)';
  if(!/^[A-Za-z0-9-]*$/.test(a))a='';
  return {slug:s||M.home,anchor:a};
}
function markNav(slug){
  var key=M.pages[slug]?M.pages[slug][2]:'',as=nav.querySelectorAll('a[data-slug]');
  for(var i=0;i<as.length;i++){if(as[i].getAttribute('data-slug')===key)as[i].setAttribute('aria-current','page');else as[i].removeAttribute('aria-current')}
}
function scrollToAnchor(a){
  var el=a?document.getElementById('x-'+a):null;
  if(!el){window.scrollTo(0,0);return false}
  for(var p=el.parentNode;p&&p!==main;p=p.parentNode)if(p.tagName==='DETAILS')p.open=true;
  el.scrollIntoView({block:'start'});
  return true;
}
function show(html){main.innerHTML=html;main.removeAttribute('aria-busy')}
function route(moveFocus){
  var r=parse(),ent=M.pages[r.slug];
  if(narrow())setNav(false);
  hideResults();
  if(!ent){seq++;cur=null;markNav('');show('<h1 tabindex="-1">Page not found</h1><p class="empty">No page is called <code>'+esc(r.slug)+'</code>. <a href="#'+M.home+'">Go to the overview</a>.</p>');window.scrollTo(0,0);return Promise.resolve(false)}
  if(cur===r.slug){scrollToAnchor(r.anchor);return Promise.resolve(true)}
  var my=++seq;
  main.setAttribute('aria-busy','true');
  return bundle(ent[0]).then(function(b){
    if(my!==seq)return false;
    var pg=b[r.slug];
    if(!pg)throw new Error('page '+r.slug+' is missing from pages/'+ent[0]+'.json');
    show(pg.html);cur=r.slug;markNav(r.slug);
    var h=main.querySelector('h1');
    if(!scrollToAnchor(r.anchor)&&moveFocus&&h&&h.focus)h.focus({preventScroll:true});
    return true;
  }).catch(function(e){
    if(my!==seq)return false;
    cur=null;
    show('<h1 tabindex="-1">This page did not load</h1><p class="empty">'+esc(e&&e.message||e)+'</p><p><a href="'+esc(location.hash||'#'+M.home)+'" data-retry="1">Try again</a></p>');
    return false;
  });
}
window.addEventListener('hashchange',function(){route(true)});
document.addEventListener('click',function(ev){
  var t=ev.target,a=null;
  while(t&&t!==document){if(t.tagName==='A'&&t.getAttribute&&t.getAttribute('href')){a=t;break}t=t.parentNode}
  if(!a){if(!res.hidden&&!(res.contains&&res.contains(ev.target))&&ev.target!==q)hideResults();return}
  var h=a.getAttribute('href');
  if(h.charAt(0)!=='#')return;
  if(h===location.hash||((h==='#'||h==='#'+M.home)&&!location.hash)){ev.preventDefault();if(a.getAttribute('data-retry'))cur=null;route(false)}
});
// search: search.json is fetched on first use; records are [title, kind, hash, subtitle, rank penalty]
function loadIndex(){
  if(idx)return Promise.resolve(idx);
  if(!idxLoading){
    idxLoading=fetch('search.json').then(function(r){if(!r.ok)throw new Error('search.json: HTTP '+r.status);return r.json()}).then(function(j){idx=j;return j});
    idxLoading.catch(function(){idxLoading=null});
  }
  return idxLoading;
}
function search(v){
  var terms=v.toLowerCase().split(/\\s+/).filter(Boolean),out=[];
  if(!terms.length||!idx)return out;
  var whole=terms.join(' ');
  for(var i=0;i<idx.length;i++){
    var e=idx[i],t=String(e[0]).toLowerCase(),h=t+' '+String(e[3]||'').toLowerCase(),ok=true,sc=0;
    for(var j=0;j<terms.length;j++){var p=h.indexOf(terms[j]);if(p<0){ok=false;break}var tp=t.indexOf(terms[j]);sc+=tp===0?0:(tp>0?1:3)}
    if(!ok)continue;
    if(t===whole)sc-=5;
    sc+=e[4]||0;
    out.push([sc,t.length,i]);
  }
  out.sort(function(a,b){return a[0]-b[0]||a[1]-b[1]||a[2]-b[2]});
  return out;
}
function hideResults(){res.hidden=true;sel=-1;q.setAttribute('aria-expanded','false')}
function renderResults(){
  var v=q.value.trim();sel=-1;
  if(!v){res.innerHTML='';hideResults();return}
  var out=search(v),html='';
  for(var i=0;i<out.length&&i<40;i++){
    var e=idx[out[i][2]],inner='<span class="k">'+esc(e[1])+'</span><span class="t">'+esc(e[0])+'</span><span class="s">'+esc(e[3]||'')+'</span>';
    html+=e[2]?'<a class="r" role="option" href="'+esc(e[2])+'">'+inner+'</a>':'<div class="r" role="option" aria-disabled="true">'+inner+'</div>';
  }
  if(out.length>40)html+='<div class="r more">'+(out.length-40)+' more; add a word to narrow it</div>';
  res.innerHTML=html||'<div class="r none">No match</div>';
  res.hidden=false;q.setAttribute('aria-expanded','true');
}
function indexFailed(e){res.innerHTML='<div class="r none">Search index did not load: '+esc(e&&e.message||e)+'</div>';res.hidden=false}
q.addEventListener('focus',function(){loadIndex().then(function(){if(q.value)renderResults()},indexFailed)});
q.addEventListener('input',function(){loadIndex().then(renderResults,indexFailed)});
q.addEventListener('keydown',function(ev){
  var as=res.querySelectorAll('a.r');
  if(ev.key==='ArrowDown'||ev.key==='ArrowUp'){
    ev.preventDefault();if(!as.length)return;
    sel=(sel+(ev.key==='ArrowDown'?1:-1)+as.length)%as.length;
    for(var i=0;i<as.length;i++){if(i===sel){as[i].classList.add('sel');as[i].scrollIntoView({block:'nearest'})}else as[i].classList.remove('sel')}
  }else if(ev.key==='Enter'){
    var a=as[sel>=0?sel:0];if(!a)return;ev.preventDefault();
    var h=a.getAttribute('href');hideResults();
    if(h===location.hash)route(true);else location.hash=h;
  }else if(ev.key==='Escape'){hideResults()}
});
document.addEventListener('keydown',function(ev){
  var t=ev.target&&ev.target.tagName;
  if(ev.key==='/'&&t!=='INPUT'&&t!=='TEXTAREA'&&!ev.ctrlKey&&!ev.metaKey&&!ev.altKey){ev.preventDefault();q.focus()}
});
window.OverkillWiki={route:route,loadIndex:loadIndex,search:search,renderResults:renderResults};
route(false);
})();
`;

// model: { home, nav: [[section title, [[slug, title, count|null], ...]], ...], pages: [{slug, title, bundle, nav, html}],
//          search: [[title, kind, hash, subtitle, rank], ...], footer }
export function shellHTML(model) {
  const manifest = { home: model.home, pages: {} };
  for (const p of model.pages) manifest.pages[p.slug] = [p.bundle, p.title, p.nav];
  const nav = ['<nav id="nav" class="side" aria-label="Pages">'];
  for (const [title, items] of model.nav) {
    nav.push(`<div class="sec"><div class="st">${esc(title)}</div><ul>`);
    for (const [slug, t, n] of items) nav.push(`<li><a href="#${slug}" data-slug="${slug}"><span>${esc(t)}</span>${n != null ? `<span class="n">${n}</span>` : ''}</a></li>`);
    nav.push('</ul></div>');
  }
  nav.push('</nav>');
  const body = ascii(`<div class="app">
<header class="top"><div class="bar"><a class="brand" href="#${model.home}">Overkill <span>wiki</span></a><button id="navbtn" type="button" aria-controls="nav" aria-expanded="true">Pages</button><div class="search" role="search"><label class="vh" for="q">Search the wiki</label><input id="q" type="search" placeholder="Search pages, features, surfaces, symbols" autocomplete="off" spellcheck="false" role="combobox" aria-controls="results" aria-expanded="false" aria-autocomplete="list"><kbd aria-hidden="true">/</kbd><div id="results" role="listbox" aria-label="Search results" hidden></div></div></div></header>
<div class="layout">
${nav.join('\n')}
<main id="main" tabindex="-1" aria-live="polite"><p class="loading">Loading the overview&hellip;</p></main>
</div>
<div class="foot">${esc(model.footer)}</div>
</div>`);
  return `<title>Overkill Wiki</title>
<meta name="claude:viewport-fit-sides" content="cover">
<style>
${CSS}</style>
${body}
<script type="application/json" id="wiki-manifest">${scriptJSON(manifest)}</script>
<script>
${JS}</script>
`;
}

// Writes the bundle into outDir (emptied first). Returns {files, bytes, largest, bundles}.
export function writeArtifact(outDir, model) {
  if (fs.existsSync(outDir)) for (const e of fs.readdirSync(outDir)) fs.rmSync(path.join(outDir, e), { recursive: true, force: true });
  fs.mkdirSync(path.join(outDir, 'pages'), { recursive: true });
  const written = [];
  const write = (rel, text) => { const p = path.join(outDir, rel); fs.mkdirSync(path.dirname(p), { recursive: true }); fs.writeFileSync(p, text); written.push([rel, Buffer.byteLength(text)]); };
  const bundles = new Map();
  for (const p of model.pages) (bundles.get(p.bundle) || bundles.set(p.bundle, []).get(p.bundle)).push(p);
  const names = [...bundles.keys()].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  for (const b of names) {
    const obj = {};
    for (const p of [...bundles.get(b)].sort((x, y) => (x.slug < y.slug ? -1 : x.slug > y.slug ? 1 : 0))) obj[p.slug] = { title: p.title, html: p.html };
    write(`pages/${b}.json`, JSON.stringify(obj) + '\n');
  }
  write('search.json', JSON.stringify(model.search) + '\n');
  write('index.html', shellHTML(model));
  const bytes = written.reduce((s, x) => s + x[1], 0);
  const largest = written.reduce((m, x) => (x[1] > m[1] ? x : m), ['', 0]);
  return { files: written.length, bytes, largest, bundles: names.length };
}
