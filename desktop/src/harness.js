(function(root){
 'use strict';
 // The Overkill harness in the desktop app: Memo's line above the composer,
 // the welcome screen, the Fun page (DOOM, fun facts, movie quotes, cooking
 // mode, milestones) and the Exclusives page. Text from the backend is only
 // ever set with textContent.
 function create({api,document,window:win=root,core=root.overkillHarnessCore,getState=()=>({}),refreshSettings=async()=>{},timers={}}){
  const $=id=>document.getElementById(id);
  const setTimer=timers.setInterval||((fn,ms)=>setInterval(fn,ms)),clearTimer=timers.clearInterval||(id=>clearInterval(id));
  const later=timers.setTimeout||((fn,ms)=>setTimeout(fn,ms)),cancel=timers.clearTimeout||(id=>clearTimeout(id));
  const el=(tag,props={},...children)=>{
   const node=document.createElement(tag);
   for(const [key,value] of Object.entries(props)){
    if(value===undefined||value===null||value===false)continue;
    if(key==='class')node.className=value;
    else if(key==='text')node.textContent=value;
    else if(key==='on')for(const [name,fn] of Object.entries(value))node.addEventListener(name,fn);
    else if(key.startsWith('aria-')||key.startsWith('data-')||key==='role'||key==='for')node.setAttribute(key,String(value));
    else node[key]=value;
   }
   for(const child of children)if(child!==null&&child!==undefined&&child!==false)node.append(child);
   return node;
  };
  const clean=message=>String(message?.message||message||'').replace(/^Error invoking remote method '[^']+': (?:Error: )?/,'');
  const chat=api.chat;
  let personalityStatus=null,idleFact=null,quote=null,quoteTimer=0,finishedTurns=0,view='chat',agentsWasOpen=null;
  const state=()=>getState()||{};
  // The Settings dialog's personality level wins; the backend's report covers
  // a desktop with no behaviour settings saved yet.
  const level=()=>core.normalizeLevel(state().settings?.behaviour?.personality||personalityStatus?.level||'subtle');
  const flair=()=>core.flourishes(level());

  // ---------------------------------------------------------- Memo line --
  const memoLine=$('memo-line'),memoText=$('memo-text'),memoMeta=$('memo-meta');
  function paintIdle(){
   if(!memoLine)return;
   const s=state(),f=flair();
   memoLine.dataset.mode='idle';
   if(quote&&f.quoteEvery){memoLine.dataset.mode='quote';memoText.textContent=core.quoteText(quote);memoMeta.textContent=core.quoteSource(quote);memoLine.hidden=false;return;}
   const showFact=f.facts&&idleFact?.fact&&s.ready&&s.current&&!heroShown();
   memoLine.hidden=!showFact;
   if(showFact){memoLine.dataset.mode='fact';memoText.textContent=idleFact.fact;memoMeta.textContent=idleFact.category?`fun fact · ${idleFact.category}`:'fun fact';}
  }
  const memo=core.createMemo({
   fetchPhrase:params=>chat.memo(params),getLevel:level,setTimer,clearTimer,
   render:({running,phrase,plain,elapsed})=>{
    if(!memoLine)return;
    if(!running){paintIdle();return;}
    memoLine.hidden=false;memoLine.dataset.mode=plain?'plain':'thinking';
    memoText.textContent=plain?'Working':phrase;
    memoMeta.textContent=`${elapsed} · Esc to interrupt`;
   },
  });
  async function loadIdleFact(){
   if(!flair().facts||!state().ready)return;
   try{const fact=await chat.funFact({});idleFact=fact?.available?fact:null;}catch{idleFact=null;}
   paintIdle();paintHero();
  }
  async function loadPersonality(){
   if(!state().ready)return null;
   try{const status=await chat.personality();personalityStatus=status?.available?status:null;}catch{personalityStatus=null;}
   return personalityStatus;
  }

  // -------------------------------------------------------- welcome hero --
  const hero=el('section',{class:'hero','data-hero':'true','aria-label':'Welcome'});
  // The logo and subtitle are built once, so the boot sequence plays once per
  // launch; it waits for the first state (the personality level) and is
  // skipped at personality off or with reduced motion.
  const heroBody=el('div',{class:'hero-main'});
  hero.append(el('pre',{class:'hero-logo','aria-hidden':'true'},...core.LOGO_LINES.map((line,index)=>el('span',{class:`logo-line logo-line-${index}`,text:line+'\n'}))),
   el('p',{class:'hero-sub'},el('span',{class:'hero-typed',text:core.SUBTITLE})),heroBody);
  const reducedMotion=()=>!!win?.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches;
  let heroKnown=false;
  function heroReady(){
   if(heroKnown)return;heroKnown=true;
   if(flair().boot&&!reducedMotion()){hero.classList?.add('booting');later(()=>hero.classList?.remove('booting'),2200);}
   hero.classList?.add('known');
  }
  later(heroReady,1500); // no state ever arrived: show the logo anyway
  function heroShown(){const t=$('transcript');return !!(t&&hero.parentNode===t);}
  function paintHero(){
   if(!hero.parentNode)return;
   const s=state(),f=flair();
   const connected=!!s.ready;
   const bar=el('div',{class:'hero-bar','data-state':connected?'ready':s.starting?'starting':'idle','aria-hidden':'true'},el('span',{class:'hero-bar-track'}),el('span',{class:'hero-bar-label',text:connected?'connected':s.starting?'waking the backend':'no provider yet'}));
   let headline,body,actions=[];
   const button=(label,cls,fn)=>el('button',{type:'button',class:cls,text:label,on:{click:fn}});
   if(!connected&&s.starting){headline='Waking the backend…';body='Memo is stretching. Your last provider is connecting.';}
   else if(!connected){
    headline=f.memo?'Memo is ready when you are.':'Connect a provider to start.';
    body='Connect an API key, or use the Claude Code and Codex accounts already on this computer.';
    actions=[button('Connect a provider','primary',()=>$('settings-button')?.click()),button('Use Claude Code or Codex','ghost',()=>$('team-button')?.click())];
   } else if(!s.current){
    headline='What are we building?';body=s.workspace?'Start a chat in this workspace. Type / for commands, Ctrl+K for everything else.':'Choose a folder for the agent to work in, then start a chat.';
    actions=s.workspace?[button('New chat','primary',()=>$('new-session')?.click())]:[button('Choose workspace','primary',()=>$('workspace')?.click())];
   } else {headline=f.memo?'New chat. Memo is listening.':'New chat.';body='Type / for commands, Ctrl+K for everything else.';}
   const children=[bar,el('h2',{class:'hero-title',text:headline}),el('p',{class:'hero-body',text:body})];
   if(actions.length)children.push(el('div',{class:'hero-actions'},...actions));
   if(f.facts&&idleFact?.fact&&connected)children.push(el('figure',{class:'hero-fact'},el('span',{class:'hero-fact-glyph','aria-hidden':'true',text:'🐘'}),el('blockquote',{text:idleFact.fact}),el('figcaption',{},el('span',{text:idleFact.category?`Fun fact · ${idleFact.category}`:'Fun fact'}),button('Another','link',()=>void loadIdleFact()))));
   heroBody.replaceChildren(...children);
  }
  function syncHero(){
   const t=$('transcript');if(!t)return;
   const others=[...t.children].filter(node=>node!==hero);
   if(others.length){if(hero.parentNode)hero.remove();}
   else if(!hero.parentNode){t.append(hero);paintHero();}
   paintIdle();
  }
  if(win?.MutationObserver&&$('transcript')){let queued=false;new win.MutationObserver(()=>{if(queued)return;queued=true;Promise.resolve().then(()=>{queued=false;syncHero();});}).observe($('transcript'),{childList:true});}

  // ---------------------------------------------------------------- views --
  const pages={fun:'fun-view',exclusives:'exclusives-view'};
  const navButtons={fun:'fun-button',exclusives:'exclusives-button'};
  function show(next){
   if(!Object.hasOwn(pages,next))next='chat';
   const team=$('team-view');
   if(team&&!team.hidden)$('team-close')?.click();
   const main=document.querySelector?.('main');
   if(next!=='chat'&&view==='chat'){agentsWasOpen=$('agents-panel')?!$('agents-panel').hidden:null;}
   for(const [name,id] of Object.entries(pages))if($(id))$(id).hidden=name!==next;
   for(const [name,id] of Object.entries(navButtons))$(id)?.setAttribute('aria-current',String(name===next));
   if(main)main.hidden=next!=='chat';
   if($('agents-panel')){if(next!=='chat')$('agents-panel').hidden=true;else if(view!=='chat'&&agentsWasOpen!==null)$('agents-panel').hidden=!agentsWasOpen;}
   view=next;
   if(next==='fun')void refreshFun();
   if(next==='exclusives')void refreshExclusives();
   if(next!=='chat')$(`${next}-heading`)?.focus?.();
   else $('message')?.focus?.();
  }
  // Opening the team view, a chat or a new chat returns the main area to it.
  $('team-button')?.addEventListener('click',()=>{for(const id of Object.values(pages))if($(id))$(id).hidden=true;for(const id of Object.values(navButtons))$(id)?.setAttribute('aria-current','false');view='chat';},true);
  const toChat=()=>{if(view!=='chat')show('chat');else if($('team-view')&&!$('team-view').hidden)$('team-close')?.click();};
  $('sessions')?.addEventListener('click',event=>{if(event.target?.closest?.('button'))toChat();});
  $('new-session')?.addEventListener('click',toChat);
  for(const [name,id] of Object.entries(navButtons))$(id)?.addEventListener('click',()=>show(view===name?'chat':name));
  for(const id of ['fun-back','exclusives-back'])$(id)?.addEventListener('click',()=>show('chat'));
  for(const id of Object.values(pages))$(id)?.addEventListener('keydown',event=>{if(event.key==='Escape'&&!document.querySelector?.('dialog[open]')){event.preventDefault();show('chat');}});

  // ----------------------------------------------------------------- DOOM --
  // The backend serves /doom, but its page needs the js-dos player, which is
  // not bundled yet. DOOM stays off until exclusives.status reports
  // personality.doom as anything but unavailable.
  const DOOM_MISSING='Needs the js-dos player, which isn’t bundled yet.';
  async function doomCheck(){
   if(!state().ready)return {ok:false,message:'DOOM is served by the local backend. Connect a provider first.'};
   try{
    const result=await chat.exclusives();
    const item=result?.available?result.items.find(entry=>entry.id==='personality.doom'):null;
    if(!item)return {ok:false,message:`${DOOM_MISSING} This backend doesn’t report it yet.`};
    if(item.state==='unavailable')return {ok:false,message:DOOM_MISSING,reason:item.reason};
    return {ok:true};
   }catch(error){return {ok:false,message:clean(error)};}
  }
  function paintDoom(check){
   const play=$('fun-doom-play'),status=$('fun-doom-status');
   if(play)play.disabled=!check.ok;
   if(status){status.textContent=check.ok?'':check.message;status.title=check.reason||'';}
   $('fun-doom-card')?.setAttribute('data-available',String(check.ok));
  }
  async function openDoom(){
   const check=await doomCheck();
   if(!check.ok){if(view!=='fun')show('fun');paintDoom(check);return false;}
   const status=$('fun-doom-status');
   try{await chat.openDoom();if(status)status.textContent='DOOM is open in its own window.';return true;}
   catch(error){if(view!=='fun')show('fun');if($('fun-doom-status'))$('fun-doom-status').textContent=clean(error);return false;}
  }
  $('fun-doom-play')?.addEventListener('click',()=>void openDoom());
  // /doom in the composer: handled here, never sent to the agent.
  function handleCommand(text){if(!core.isDoomCommand(text))return false;void openDoom();return true;}

  // ------------------------------------------------------------- Fun page --
  const missingNote=method=>el('p',{class:'page-note',text:`Needs a newer backend (${method} isn't available yet).`});
  const offlineNote=()=>el('p',{class:'page-note',text:'Connect a provider to load this. It comes from the local backend.'});
  async function renderFact(){
   const box=$('fun-fact');if(!box)return;
   if(!state().ready){box.replaceChildren(offlineNote());return;}
   box.replaceChildren(el('p',{class:'page-note',text:'Asking Memo…'}));
   try{
    const fact=await chat.funFact({});
    if(!fact?.available){box.replaceChildren(missingNote('fun.fact'));return;}
    box.replaceChildren(el('blockquote',{class:'fun-quote-text',text:fact.fact}),el('p',{class:'fun-meta',text:fact.category||'trivia'}));
   }catch(error){box.replaceChildren(el('p',{class:'page-error',text:clean(error)}));}
  }
  async function renderQuote(){
   const box=$('fun-quote');if(!box)return;
   if(!state().ready){box.replaceChildren(offlineNote());return;}
   box.replaceChildren(el('p',{class:'page-note',text:'Rewinding the tape…'}));
   try{
    const q=await chat.funQuote({});
    if(q?.missing){box.replaceChildren(missingNote('fun.quote'));return;}
    if(!q?.available){box.replaceChildren(el('p',{class:'page-note',text:'No quote fits right now. Try again.'}));return;}
    box.replaceChildren(el('blockquote',{class:'fun-quote-text',text:core.quoteText(q)}),el('p',{class:'fun-meta',text:[core.quoteSource(q),q.category].filter(Boolean).join(' · ')}));
   }catch(error){box.replaceChildren(el('p',{class:'page-error',text:clean(error)}));}
  }
  function renderPersonality(status){
   const kitchen=$('fun-kitchen'),memoBox=$('fun-memo'),milestones=$('fun-milestones');
   const s=state();
   if(!s.ready){for(const box of [kitchen,memoBox,milestones])box?.replaceChildren(offlineNote());return;}
   if(!status){for(const box of [kitchen,memoBox,milestones])box?.replaceChildren(missingNote('personality.status'));return;}
   kitchen?.replaceChildren(
    el('p',{class:'fun-big','data-on':String(status.cooking.active),text:status.cooking.active?'Heard, chef. Fire in.':'Kitchen is closed.'}),
    el('p',{class:'fun-meta',text:status.cooking.active?`Cooking mode is on${status.cooking.count?` · ${status.cooking.count} ${status.cooking.count===1?'service':'services'}`:''}`:'Cooking mode is off. Switch it on in Exclusives if your backend offers the switch.'}));
   const facts=[['Personality',core.normalizeLevel(status.level)],['Language',status.language||'en']];
   if(status.fingerprint)facts.push(['Model family',status.fingerprint.family||'unknown'],['Context window',status.fingerprint.contextWindow?`${core.shortNumber(status.fingerprint.contextWindow)} tokens`:'unknown']);
   if(status.style)for(const [key,value] of Object.entries(status.style))facts.push([key[0].toUpperCase()+key.slice(1),value]);
   memoBox?.replaceChildren(...[el('dl',{class:'fun-facts'},...facts.flatMap(([term,value])=>[el('dt',{text:term}),el('dd',{text:String(value)})])),
    status.style?null:el('p',{class:'fun-meta',text:'Memo learns your style from how you write. Keep talking.'})].filter(Boolean));
   if(milestones){
    if(!status.milestones.length)milestones.replaceChildren(el('p',{class:'page-note',text:'No milestones yet. Memo is watching.'}));
    else milestones.replaceChildren(el('ol',{class:'timeline'},...status.milestones.slice().reverse().map(m=>{
     const when=Date.parse(m.at);
     return el('li',{},el('strong',{text:core.milestoneLabel(m.kind)}),el('time',{text:Number.isFinite(when)?new Date(when).toLocaleString():m.at,dateTime:m.at}),m.note?el('p',{text:m.note}):null);
    })));
   }
  }
  async function refreshFun(){
   const play=$('fun-doom-play');if(play)play.disabled=true;
   if($('fun-level'))$('fun-level').textContent=`Personality: ${level()}`;
   await Promise.all([doomCheck().then(paintDoom),renderFact(),renderQuote(),(async()=>renderPersonality(await loadPersonality()))()]);
   if($('fun-level'))$('fun-level').textContent=`Personality: ${level()}`;
  }
  $('fun-fact-next')?.addEventListener('click',()=>void renderFact());
  $('fun-quote-next')?.addEventListener('click',()=>void renderQuote());

  // ------------------------------------------------------ Exclusives page --
  let exclusives={items:[],saved:{},live:false,note:''},filter='all';
  const rowNotes=new Map();
  const STATE_TEXT={on:'On',off:'Off',unwired:'Not wired',unavailable:'Unavailable',unknown:'Unknown'};
  async function refreshExclusives(){
   const s=state();
   if(!s.ready){exclusives={items:core.EXCLUSIVES_CATALOG,saved:s.settings?.exclusives||{},live:false,note:'Connect a provider to see which of these are on in your backend.'};paintExclusives();return;}
   if($('exclusives-status'))$('exclusives-status').textContent='Checking the backend…';
   try{
    const result=await chat.exclusives();
    exclusives=result?.available&&result.items.length?{items:result.items,saved:result.saved||{},live:true,note:''}:{items:core.EXCLUSIVES_CATALOG,saved:result?.saved||{},live:false,note:'Needs a newer backend (exclusives.status isn\'t available yet), so live state is unknown.'};
   }catch(error){exclusives={items:core.EXCLUSIVES_CATALOG,saved:{},live:false,note:clean(error)};}
   paintExclusives();
  }
  function paintExclusives(){
   const list=$('exclusives-list');if(!list)return;
   const counts=core.countStates(exclusives.items);
   if($('exclusives-heading'))$('exclusives-heading').textContent=`${exclusives.items.length} things nobody else has.`;
   if($('exclusives-count'))$('exclusives-count').textContent=exclusives.live?`${counts.on}/${exclusives.items.length}`:String(exclusives.items.length);
   if($('exclusives-status'))$('exclusives-status').textContent=exclusives.note||`${counts.on} on · ${counts.off} off · ${counts.unwired} not wired · ${counts.unavailable} unavailable`;
   const filters=$('exclusives-filters');
   if(filters){
    const options=exclusives.live?[['all','All',exclusives.items.length],['on','On',counts.on],['off','Off',counts.off],['unwired','Not wired',counts.unwired],['unavailable','Unavailable',counts.unavailable]]:[];
    if(!options.some(([value])=>value===filter))filter='all';
    filters.replaceChildren(...options.map(([value,label,count])=>el('button',{type:'button',class:'filter','aria-pressed':String(filter===value),on:{click:()=>{filter=value;paintExclusives();}}},label,el('span',{class:'filter-count',text:String(count)}))));
    filters.hidden=!options.length;
   }
   const groups=core.groupExclusives(exclusives.items,filter);
   list.replaceChildren(...groups.map(group=>el('section',{class:'ex-section'},
    el('h3',{class:'ex-section-title'},el('span',{text:group.section}),el('span',{class:'ex-section-count',text:exclusives.live?`${group.counts.on} of ${group.items.length} on`:`${group.items.length}`})),
    el('ul',{class:'ex-rows'},...group.items.map(row)))));
   if(!groups.length)list.replaceChildren(el('p',{class:'page-note',text:'Nothing in this state.'}));
  }
  function row(item){
   const note=rowNotes.get(item.config_key||item.id);
   const sharing=item.config_key?exclusives.items.filter(other=>other!==item&&other.config_key===item.config_key).length:0;
   const pending=core.pendingReconnect(item,exclusives.saved);
   const main=el('div',{class:'ex-main'},el('span',{class:'ex-name',text:item.name}),
    item.reason?el('span',{class:'ex-reason',text:item.reason}):null,
    item.how?el('code',{class:'ex-how',text:item.how}):null,
    sharing&&exclusives.live?el('span',{class:'ex-shared',text:`One switch (${item.config_key}) with ${sharing} other${sharing===1?'':'s'}`}):null,
    note||pending?el('span',{class:`ex-note${note?.error?' error':''}`,role:'status',text:note?.text||'Saved · applies on reconnect'}):null);
   const children=[main,el('span',{class:'ex-state','data-state':item.state,text:STATE_TEXT[item.state]||item.state})];
   if(item.config_key&&exclusives.live){
    const input=el('input',{type:'checkbox',role:'switch',checked:core.switchValue(item,exclusives.saved),'aria-label':`${item.name}: ${core.switchValue(item,exclusives.saved)?'on':'off'}`,disabled:!state().ready});
    input.addEventListener('change',()=>void toggle(item,input));
    children.push(el('label',{class:'switch',title:item.config_key},input,el('span',{class:'switch-track','aria-hidden':'true'})));
   }
   return el('li',{class:'ex-row','data-state':item.state},...children);
  }
  async function toggle(item,input){
   const value=input.checked;input.disabled=true;
   try{
    const result=await chat.setExclusive({key:item.config_key,value});
    exclusives.saved={...exclusives.saved,[item.config_key]:value};
    rowNotes.set(item.config_key,{text:!result.saved?'Applied now':result.applies==='now'?'Saved · applied now':result.applies==='new chats'?'Saved · applies to new chats':'Saved · applies on reconnect'});
    // A personality or compaction switch changes the desktop settings too.
    if(result.saved)await refreshSettings();
    await refreshExclusives();
   }catch(error){input.checked=!value;rowNotes.set(item.config_key,{text:clean(error),error:true});paintExclusives();}
  }
  $('exclusives-refresh')?.addEventListener('click',()=>void refreshExclusives());

  syncHero();
  // ------------------------------------------------------- turn lifecycle --
  return {
   level,show,openDoom,handleCommand,syncHero,refreshExclusives,refreshFun,
   get view(){return view;},
   turnStarted(text){cancel(quoteTimer);quote=null;memo.start(text);},
   toolEvent(name){memo.tool(name);},
   async turnFinished(type){
    memo.stop();
    if(type==='done'){finishedTurns++;if(core.quoteDue(level(),finishedTurns)){try{const q=await chat.funQuote({situation:'success'});quote=q?.available?q:null;}catch{quote=null;}}}
    paintIdle();
    if(quote){cancel(quoteTimer);quoteTimer=later(()=>{quote=null;paintIdle();},15000);}
    if(flair().facts&&state().ready)void loadIdleFact();
   },
   stopped(){memo.stop();quote=null;paintIdle();},
   async stateChanged(){
    const s=state();
    heroReady();
    if(s.ready){await loadPersonality();if(!idleFact)await loadIdleFact();}
    else{personalityStatus=null;}
    paintHero();paintIdle();
    if(view==='fun')void refreshFun();
    if(view==='exclusives')void refreshExclusives();
   },
   sessionChanged(){syncHero();paintHero();},
  };
 }
 const exported={create};
 if(typeof module==='object'&&module.exports)module.exports=exported;else root.overkillHarness=exported;
})(typeof window==='object'?window:globalThis);
