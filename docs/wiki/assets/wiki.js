(function(){
var root=document.body.getAttribute('data-root')||'';
var btn=document.getElementById('navbtn');if(btn)btn.addEventListener('click',function(){document.body.classList.toggle('nav')});
var q=document.getElementById('q'),res=document.getElementById('results');if(!q||!res)return;
var idx=null,loading=false,sel=-1;
function load(cb){if(idx){cb();return}if(loading)return;loading=true;var s=document.createElement('script');s.src=root+'assets/search-index.js';s.onload=function(){idx=window.WIKI_INDEX||[];cb()};s.onerror=function(){res.hidden=false;res.textContent='Search index failed to load.'};document.head.appendChild(s)}
function esc(t){return String(t).replace(/[&<>"]/g,function(c){return{'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]})}
function run(){var v=q.value.trim().toLowerCase();sel=-1;if(!v){res.hidden=true;res.innerHTML='';return}
var terms=v.split(/\s+/),out=[];
for(var i=0;i<idx.length;i++){var e=idx[i],t=e[0].toLowerCase(),h=t+' '+(e[3]||'').toLowerCase(),ok=true,sc=0;
for(var j=0;j<terms.length;j++){var p=h.indexOf(terms[j]);if(p<0){ok=false;break}sc+=t.indexOf(terms[j])===0?0:(t.indexOf(terms[j])>0?1:3)}
if(!ok)continue;if(t===v)sc-=5;sc+=e[4]||0;out.push([sc,t.length,i])}
out.sort(function(a,b){return a[0]-b[0]||a[1]-b[1]||a[2]-b[2]});
res.innerHTML=out.slice(0,40).map(function(o){var e=idx[o[2]],u=e[2].charAt(0)==='@'?root+'../../'+e[2].slice(1):root+e[2],sub=e[2].charAt(0)==='@'?e[2].slice(1).replace('#L',':')+(e[3]?' · '+e[3]:''):e[3];return '<a href="'+esc(u)+'"><span class="k">'+esc(e[1])+'</span>'+esc(e[0])+(sub?'<span class="s">'+esc(sub)+'</span>':'')+'</a>'}).join('')||'<a>No match</a>';
res.hidden=false}
q.addEventListener('focus',function(){load(function(){if(q.value)run()})});
q.addEventListener('input',function(){load(run)});
q.addEventListener('keydown',function(ev){var as=res.querySelectorAll('a[href]');if(ev.key==='ArrowDown'||ev.key==='ArrowUp'){ev.preventDefault();if(!as.length)return;sel=(sel+(ev.key==='ArrowDown'?1:-1)+as.length)%as.length;as.forEach(function(a,i){a.classList.toggle('sel',i===sel)})}else if(ev.key==='Enter'){var a=as[sel>=0?sel:0];if(a)location.href=a.getAttribute('href')}else if(ev.key==='Escape'){res.hidden=true}});
document.addEventListener('click',function(ev){if(!res.contains(ev.target)&&ev.target!==q)res.hidden=true});
document.addEventListener('keydown',function(ev){if(ev.key==='/'&&document.activeElement!==q){ev.preventDefault();q.focus()}});
})();
