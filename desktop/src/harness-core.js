(function(root){
 'use strict';
 // Overkill's personality in the desktop chat, without the DOM: personality
 // levels, Memo's rotating thinking line, quote cadence, the Exclusives list.
 // The phrases themselves come from the backend (memo.phrase, the same engine
 // as the terminal UI); the few here are only for when a call fails.

 const LEVELS=['off','subtle','witty','full'];
 function normalizeLevel(value){
  const level=String(value||'').toLowerCase().trim();
  if(LEVELS.includes(level))return level;
  if(['none','disabled','false','0','quiet'].includes(level))return 'off';
  return 'subtle';
 }
 // What each personality level shows. Off means no flourishes at all.
 function flourishes(value){
  const level=normalizeLevel(value);
  return {level,memo:level!=='off',facts:level!=='off',boot:level!=='off',quoteEvery:{off:0,subtle:0,witty:2,full:1}[level]};
 }
 // Quote on the nth finished turn: witty every second turn, full every turn.
 function quoteDue(level,finishedTurns){const every=flourishes(level).quoteEvery;return every>0&&finishedTurns>0&&finishedTurns%every===0;}

 // memo-banner.tsx fallbacks, used only when memo.phrase cannot be reached.
 const FALLBACK_PHRASES=Object.freeze(['Remembering everything...','Trunk-deep in thought...','Two elephants, one problem...','Never forgetting a detail...','Consulting the herd...']);
 const fallbackPhrase=index=>FALLBACK_PHRASES[Math.abs(index|0)%FALLBACK_PHRASES.length];
 function elapsed(seconds){const s=Math.max(0,Math.floor(seconds||0));return s<60?`${s}s`:`${Math.floor(s/60)}m ${s%60}s`;}

 // Memo's line while a turn runs: a phrase for the user's message at the start,
 // one for each tool the agent reaches for, re-asked every few seconds so it
 // rotates. Late answers from an older context are dropped.
 function createMemo({fetchPhrase,getLevel,render,setTimer=setInterval,clearTimer=clearInterval,now=Date.now,rotateMs=4000,toolGapMs=1200}){
  let running=false,seq=0,context=null,startedAt=0,lastToolAt=0,phrase='',misses=0;
  const timers=[];
  const off=()=>normalizeLevel(getLevel())==='off';
  const paint=()=>render({running,phrase:off()?'':phrase,plain:off(),elapsed:running?elapsed((now()-startedAt)/1000):''});
  async function ask(params){
   const mine=++seq;
   let next='';
   try{const result=await fetchPhrase(params);next=typeof result?.phrase==='string'?result.phrase.trim():'';}catch{}
   if(mine!==seq||!running)return;
   phrase=next||fallbackPhrase(misses++);
   paint();
  }
  function stopTimers(){while(timers.length)clearTimer(timers.pop());}
  return {
   start(input){
    stopTimers();running=true;startedAt=now();lastToolAt=0;misses=0;
    context={input:typeof input==='string'?input.slice(0,2000):''};
    phrase=fallbackPhrase(0);paint();
    if(!off())void ask(context.input?{input:context.input}:{action:'thinking'});
    timers.push(setTimer(()=>{if(running&&!off())void ask(context.action?{action:context.action}:context.input?{input:context.input}:{action:'thinking'});},rotateMs));
    timers.push(setTimer(()=>{if(running)paint();},1000));
   },
   tool(name){
    if(!running||typeof name!=='string'||!name)return;
    const at=now();
    if(context.action===name&&at-lastToolAt<toolGapMs)return;
    context={...context,action:name};lastToolAt=at;
    if(!off())void ask({action:name});
   },
   stop(){running=false;seq++;stopTimers();phrase='';paint();},
   get running(){return running;},
  };
 }

 // The rows of overkill.my/exclusives, shown (state unknown) when the
 // backend cannot report live state yet. The page's DriftDetector row is two
 // rows here: the plan-vs-codebase detector and the behaviour baseline.
 const EXCLUSIVES_CATALOG=Object.freeze([
  ['Personality & Soul',['Memo thinking indicator with context-matched elephant phrases','Cooking mode: full kitchen brigade personality','Frustration detection and tone mirroring','Caveman mode auto-escalation as the token budget tightens','DOOM via js-dos','Fun facts engine (actual trivia, not hallucinations)','Relationship Engine: style inference and cold start','Model Fingerprint Tracker and BootCalibrate','Movie Quotes Engine','BeatRecorder: relationship milestones']],
  ['Situational Awareness',['Pre-action situational reflection','Adaptive modality selection per content type']],
  ['Security & Trust',['Ouroboros wall: adversarial code review','Time-based deploy blocking (deploy-hours wall)','Execution sandbox (Docker)','Receipt chain: cryptographic append-only audit','Injection scanner with encoded-bypass detection','AES-256-GCM encryption at rest for sessions','Prompt rewriter: anti-bloat and sycophancy reduction','Test-quality walls','ImpossibleBench probe']],
  ['Multi-Agent & Orchestration',['LATS multi-branch exploration with winner-cancel','Contract-driven autonomy with acceptance tests','FileStateTracker: subagent conflict detection','playbook_* tools: versioned procedure templates']],
  ['Memory & Context',['Seahorse hierarchical DAG summarization']],
  ['Execution & Control',['Emergency stop broadcasting to all in-flight runs','Loop detection']],
  ['Diagnostics & Observability',['Diagnostic Escalator: 10-tier error ladder','Credit and correlation analysis','DriftDetector: plan vs codebase','Behaviour drift baseline (tool calls, errors, session length)']],
  ['Speculative Execution & Tooling',['Speculative execution engine','segment_* tools: codebase segmentation by labeled globs','features.Manager: feature flags for prompt behaviour']],
  ['Agent Architecture',['Two-step forethought']],
 ].flatMap(([section,names])=>names.map((name,index)=>Object.freeze({id:`${section}:${index}`,section,name,state:'unknown',reason:'',how:''}))));

 const STATES=['on','off','unwired','unavailable'];
 function countStates(items){const counts={on:0,off:0,unwired:0,unavailable:0,unknown:0};for(const item of items||[])counts[Object.hasOwn(counts,item.state)?item.state:'unavailable']++;return counts;}
 // Sections in the order the backend lists them, rows in their own order.
 function groupExclusives(items,filter='all'){
  const groups=new Map();
  for(const item of items||[]){
   if(filter!=='all'&&item.state!==filter)continue;
   if(!groups.has(item.section))groups.set(item.section,[]);
   groups.get(item.section).push(item);
  }
  return [...groups].map(([section,rows])=>({section,items:rows,counts:countStates(rows)}));
 }
 // The switch shows the saved choice first, then the live state.
 function switchValue(item,saved){return item.config_key&&saved&&Object.hasOwn(saved,item.config_key)?saved[item.config_key]===true:item.state==='on';}
 function pendingReconnect(item,saved){return !!(item.config_key&&saved&&Object.hasOwn(saved,item.config_key)&&(saved[item.config_key]===true)!==(item.state==='on')&&['on','off'].includes(item.state));}

 const isDoomCommand=text=>/^\/doom\s*$/i.test(typeof text==='string'?text.trim():'');
 function quoteText(quote){if(!quote?.line)return '';return `“${quote.line}”`;}
 function quoteSource(quote){if(!quote?.film)return '';return quote.year?`${quote.film} (${quote.year})`:quote.film;}
 function shortNumber(n){n=Number(n)||0;return n>=1e6?`${(n/1e6).toFixed(n>=1e7?0:1)}M`:n>=1e3?`${(n/1e3).toFixed(n>=1e4?0:1)}k`:String(Math.round(n));}
 function duration(seconds){const s=Math.max(0,Math.round(Number(seconds)||0));if(s<60)return `${s}s`;if(s<3600)return `${Math.floor(s/60)}m${s%60?` ${s%60}s`:''}`;return `${Math.floor(s/3600)}h${Math.floor(s%3600/60)?` ${Math.floor(s%3600/60)}m`:''}`;}
 // Token and time budget use from the goal.* / GET /api/goal shape.
 function goalBudgetText(goal){
  if(!goal)return '';
  const parts=[];
  if(Number(goal.token_budget)>0)parts.push(`${shortNumber(goal.tokens_used)} / ${shortNumber(goal.token_budget)} tokens`);
  else if(Number(goal.tokens_used)>0)parts.push(`${shortNumber(goal.tokens_used)} tokens`);
  if(Number(goal.time_budget_s)>0)parts.push(`${duration(goal.time_used_s)} / ${duration(goal.time_budget_s)}`);
  else if(Number(goal.time_used_s)>=1)parts.push(duration(goal.time_used_s));
  return parts.join(' · ');
 }
 function goalStatus(goal){if(!goal)return '';return goal.status||(goal.active?'active':'paused');}

 // boot-animation.tsx, the terminal UI's opening logo.
 const LOGO_LINES=Object.freeze([
  '  _____   _____ ___ _  _____ _    _    ',
  ' / _ \\ \\ / / __| _ \\ |/ /_ _| |  | |   ',
  '| (_) \\ V /| _||   / \' < | || |__| |__ ',
  ' \\___/ \\_/ |___|_|_\\_|\\_\\___|____|____|',
 ]);
 const SUBTITLE='The vibe-coding agent';
 const MILESTONE_LABELS={first_failure:'First failure',first_success:'First success',first_late_night:'First late-night session',late_night:'Late-night session',streak:'Streak',first_session:'First session'};
 const milestoneLabel=kind=>MILESTONE_LABELS[kind]||String(kind||'').replace(/[_-]+/g,' ').replace(/^./,c=>c.toUpperCase());

 const exported={LEVELS,normalizeLevel,flourishes,quoteDue,FALLBACK_PHRASES,fallbackPhrase,elapsed,createMemo,EXCLUSIVES_CATALOG,STATES,countStates,groupExclusives,switchValue,pendingReconnect,isDoomCommand,quoteText,quoteSource,shortNumber,duration,goalBudgetText,goalStatus,LOGO_LINES,SUBTITLE,milestoneLabel};
 if(typeof module==='object'&&module.exports)module.exports=exported;else root.overkillHarnessCore=exported;
})(typeof globalThis!=='undefined'?globalThis:this);
