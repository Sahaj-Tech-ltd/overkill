(function(root){
 'use strict';
 // Pure helpers for the chat view: slash commands, mode readback from the
 // agent's replies, context and usage text, palette filtering. No DOM here.
 const MODE_LABELS={supervised:'Default',safe:'Safe',yolo:'Yolo',auto:'Auto',plan:'Plan',build:'Build',full:'Full',readonly:'Read-only'};
 // Slash commands the agent itself handles (internal/agent/slash_commands.go),
 // plus /goal, which the desktop turns into a request to use the goal tools.
 const SLASH=Object.freeze([
  {command:'/safe',description:'Ask before every tool call'},
  {command:'/yolo',description:'Ask only for dangerous commands'},
  {command:'/auto',description:'Never ask; the agent checks its own work'},
  {command:'/plan',description:'Read-only; write a plan first'},
  {command:'/plan view',description:'List rendered plans'},
  {command:'/deepplan',description:'Map this workspace: write plan.md, a diagram and an HTML plan'},
  {command:'/build',args:'<plan file>',description:'Run a plan file in auto mode'},
  {command:'/think',description:'Toggle tool preambles and one-by-one mode'},
  {command:'/compact',description:'Compact this chat’s history now'},
  {command:'/variant',args:'<models> -- <prompt>',description:'Ask several models the same thing; answers side by side with cost'},
  {command:'/diff',description:'Show uncommitted changes (add a path to narrow it)'},
  {command:'/goal set',args:'<objective>',description:'Set this chat’s goal'},
  {command:'/goal complete',description:'Mark the goal complete'},
  {command:'/goal blocked',description:'Mark the goal blocked'},
  {command:'/goal pause',description:'Pause this chat’s goal'},
  {command:'/goal resume',description:'Resume this chat’s goal'},
  {command:'/goal clear',description:'Remove this chat’s goal'},
  {command:'/orders',description:'List the standing orders every prompt carries'},
  {command:'/orders add',args:'<text>',description:'Add a standing order'},
  {command:'/orders off',args:'<n>',description:'Turn standing order n off (on, rm work too)'},
  {command:'/introspect',description:'Show this workspace\u2019s introspection notes'},
  {command:'/introspect regenerate',args:'[codebase|architecture|issues|model]',description:'Regenerate the introspection notes in the background'},
  {command:'/harness',description:'Show the harness notes the agent sees next'},
  {command:'/btw',args:'<question>',description:'Read-only side question with this chat’s context'},
  {command:'/btw promote',description:'Add the last side answer to this chat'},
  {command:'/btw drop',description:'Discard the last side answer'},
  {command:'/snapshot',args:'[name]',description:'Git snapshot of the working tree (never your branch)'},
  {command:'/snapshots',description:'List this chat’s git snapshots'},
  {command:'/rollback',args:'<N or hash>',description:'Restore a git snapshot (the current state is saved first)'},
  {command:'/stash',args:'<text>',description:'Stash a draft (Ctrl+S stashes the chat box)'},
  {command:'/stash list',description:'Show stashed drafts'},
  {command:'/stash pop',args:'[n]',description:'Put a stashed draft back in the chat box'},
  {command:'/audit start',description:'Capture the workspace baseline before work (completion audit)'},
  {command:'/audit run',args:'<what was done> [--files a,b] [--tests] [--build]',description:'Check the claimed work against the baseline'},
  {command:'/doom',description:'Play DOOM in its own window'},
  {command:'/permissions',description:'Recent approvals, refusals and overridden blocks'},
  {command:'/lats',args:'[N] <task>',description:'Race N sub-agents on the task in separate git worktrees; the best one wins (LATS)'},
 ]);
 // Commands of the plugins the chat backend runs (plugins.status), shown
 // after the built-in ones. The agent hands "/name args" to the plugin.
 let pluginSlash=Object.freeze([]);
 function setPluginSlash(commands){
  const seen=new Set(SLASH.map(item=>item.command));
  const list=[];
  for(const c of Array.isArray(commands)?commands:[]){
   const name=typeof c?.name==='string'?c.name.toLowerCase():'';
   if(!/^[a-z0-9][\w.:-]{0,63}$/.test(name)||seen.has('/'+name))continue;
   seen.add('/'+name);
   const about=String(c.description||c.title||'Plugin command').slice(0,120);
   list.push(Object.freeze({command:'/'+name,args:'[text]',plugin:String(c.plugin||''),description:`${about} (plugin ${String(c.plugin||'')})`}));
  }
  pluginSlash=Object.freeze(list);
  return pluginSlash.length;
 }
 function allSlash(){return pluginSlash.length?[...SLASH,...pluginSlash]:SLASH;}
 function modeFromReply(text){
  const match=/\*\*(Safe|YOLO|Auto|Plan|Build) mode\*\*/i.exec(typeof text==='string'?text:'');
  return match?match[1].toLowerCase():'';
 }
 function modeFromHistory(messages){
  let mode='';
  for(const item of messages||[]){const role=item.role??item.Role,content=item.content??item.Content;if(role==='assistant'){const found=modeFromReply(content);if(found)mode=found;}}
  return mode;
 }
 function modeLabel(mode){return MODE_LABELS[mode]||(mode?mode[0].toUpperCase()+mode.slice(1):'Default');}
 function slashMatches(text){
  if(typeof text!=='string'||!/^\/[\w.: -]*$/i.test(text)||text.length>40)return [];
  const query=text.toLowerCase();
  return allSlash().filter(item=>item.command.startsWith(query)||(query.startsWith(item.command+' ')&&item.args));
 }
 // The agent ignores /goal (a gateway command), so the desktop asks it to use
 // its create_goal / update_goal tools. Pause, resume and clear use goal.* RPCs.
 function goalMessage(text){
  const match=/^\/goal(?:\s+(\S+))?(?:\s+([\s\S]*))?$/i.exec(typeof text==='string'?text.trim():'');
  if(!match)return null;
  const action=(match[1]||'').toLowerCase(),rest=(match[2]||'').trim();
  if(action==='set'){if(!rest)return {error:'Write the objective after /goal set.'};return {message:`Use the create_goal tool to set this chat’s goal. Objective: ${rest}`};}
  if(action==='complete'||action==='done')return {message:'Use the update_goal tool to mark this chat’s goal as complete.'};
  if(action==='blocked')return {message:'Use the update_goal tool to mark this chat’s goal as blocked.'};
  // Pause, resume and clear go straight to the backend's goal.* calls.
  if(['pause','resume','clear'].includes(action))return {control:action};
  return {error:'Use /goal set <objective>, /goal complete, /goal blocked, /goal pause, /goal resume or /goal clear.'};
 }
 // /deepplan [folder] and /plan deep [folder]: the desktop runs these through
 // the plan.deep backend call. Returns {root} or null for anything else.
 function deepPlanCommand(text){
  const match=/^\/(?:deepplan|plan\s+deep)(?:\s+([\s\S]*))?$/i.exec(typeof text==='string'?text.trim():'');
  return match?{root:(match[1]||'').trim()}:null;
 }
 // A /variant answer (internal/agent/slash_inline.go FormatVariantReport):
 // a summary, then '#### Variant N: <model>' sections whose first line is
 // the cost/tokens/time. Returns null for any other answer.
 function variantSections(text){
  if(typeof text!=='string'||!text.startsWith('**Model comparison**'))return null;
  const parts=text.split(/^#### Variant \d+: (.+)$/m);
  if(parts.length<3)return null;
  const variants=[];
  for(let i=1;i+1<parts.length;i+=2){
   const body=parts[i+1].replace(/^\n+/,'');
   const stats=/^_([^\n]*)_\n?/.exec(body);
   variants.push({model:parts[i].trim(),stats:stats?stats[1]:'',body:(stats?body.slice(stats[0].length):body).trim(),error:/^> Error:/m.test(body)});
  }
  return {summary:parts[0].trim(),variants};
 }
 // Model titles arrive a moment after the first answer; the session list is
 // re-read until the title's source is the model (see session_titles.go).
 function titlePending(session){return !!session&&!session.title_source;}
 // /lats goes to the backend's lats.start, not to the agent (desktop/src/orchestration.cjs parses it).
 function isLatsCommand(text){return typeof text==='string'&&/^\/lats(\s|$)/i.test(text.trim());}
 // /stash is handled by the desktop (stash.* RPCs), never sent to the agent.
 // {action:'save',text} | {action:'list'} | {action:'pop',index} | {error}.
 function stashCommand(text){
  const match=/^\/stash(?:\s+([\s\S]*))?$/i.exec(typeof text==='string'?text.trim():'');
  if(!match)return null;
  const rest=(match[1]||'').trim(),word=rest.split(/\s+/)[0].toLowerCase();
  if(!rest)return {error:'Write the draft after /stash, or press Ctrl+S to stash what is in the chat box.'};
  if(word==='list'&&rest.length===4)return {action:'list'};
  if(word==='pop'){const arg=rest.slice(3).trim();if(!arg)return {action:'pop',index:0};if(!/^\d{1,3}$/.test(arg))return {error:'Use /stash pop or /stash pop <number from /stash list>.'};return {action:'pop',index:Number(arg)};}
  return {action:'save',text:rest};
 }
 // Side answers from /btw start with this marker (agent.BtwPrefix).
 const BTW_PREFIX='💭 **By the way**';
 function isBtwReply(text){return typeof text==='string'&&text.startsWith(BTW_PREFIX);}
 // /audit start | /audit run <claims>: the completion audit (session.audit).
 // run takes a JSON claims array like the CLI, or plain text: the description,
 // optional --files a,b (comma separated), --tests and --build flags.
 function auditMessage(text){
  const match=/^\/audit(?:\s+(\S+))?(?:\s+([\s\S]*))?$/i.exec(typeof text==='string'?text.trim():'');
  if(!match)return null;
  const action=(match[1]||'').toLowerCase(),rest=(match[2]||'').trim();
  const usage='Use /audit start before work, then /audit run <what was done> [--files a,b] [--tests] [--build].';
  if(action==='start')return rest?{error:usage}:{action:'snapshot'};
  if(action!=='run')return {error:usage};
  if(!rest)return {error:'Describe what was done after /audit run.'};
  if(rest.startsWith('[')){
   let claims;try{claims=JSON.parse(rest);}catch{return {error:'The claims JSON could not be read.'};}
   if(!Array.isArray(claims)||!claims.length||claims.length>50)return {error:'Give 1 to 50 claims.'};
   return {action:'run',claims:claims.map(c=>({description:String(c?.description||'').slice(0,2000),files:Array.isArray(c?.files)?c.files.map(String).slice(0,200):[],tests_pass:c?.tests_pass===true,build_pass:c?.build_pass===true}))};
  }
  let description=rest,files=[];const tests=/(^|\s)--tests(?=\s|$)/.test(description),build=/(^|\s)--build(?=\s|$)/.test(description);
  description=description.replace(/(^|\s)--(tests|build)(?=\s|$)/g,' ');
  const filesMatch=/(^|\s)--files\s+(\S+)/.exec(description);
  if(filesMatch){files=filesMatch[2].split(',').map(f=>f.trim()).filter(Boolean).slice(0,200);description=description.replace(filesMatch[0],' ');}
  description=description.replace(/\s+/g,' ').trim();
  if(!description)return {error:'Describe what was done after /audit run.'};
  return {action:'run',claims:[{description:description.slice(0,2000),files,tests_pass:tests,build_pass:build}]};
 }
 // One-line result for the activity bar.
 function auditSummary(result){
  const r=result&&typeof result==='object'?result:{};
  if(r.captured)return `Audit baseline captured: ${Number(r.files)||0} files. Run /audit run when the work is done.`;
  const findings=Array.isArray(r.findings)?r.findings:[];
  const failed=findings.filter(f=>f?.severity==='fail').length,warned=findings.filter(f=>f?.severity==='warn').length;
  const first=findings.find(f=>f?.severity==='fail')||findings.find(f=>f?.severity==='warn');
  const head=r.passed?'Completion audit passed':'Completion audit failed';
  const detail=[failed?`${failed} failed`:'',warned?`${warned} warnings`:'',r.diff_stat?String(r.diff_stat).split('\n').pop().trim():''].filter(Boolean).join(', ');
  const why=first?` — ${String(first.claim||'').slice(0,80)}: ${String(first.actual||first.evidence||'').slice(0,120)}`:'';
  return `${head}${detail?` (${detail})`:''}${why}`;
 }
 function estimateTokens(messages,extra=''){
  let chars=typeof extra==='string'?extra.length:0;
  for(const item of messages||[]){const content=item.content??item.Content;if(typeof content==='string')chars+=content.length;}
  return Math.ceil(chars/4);
 }
 function compactTokens(text){const match=/\*\*Compacted\*\*[^\n]*?(\d+)\s*→\s*(\d+)\s*tokens/.exec(typeof text==='string'?text:'');return match?{before:Number(match[1]),after:Number(match[2])}:null;}
 function shortNumber(value){const n=Number(value)||0;if(n>=1e6)return `${(n/1e6).toFixed(n>=1e7?0:1)}M`;if(n>=1e3)return `${(n/1e3).toFixed(n>=1e4?0:1)}k`;return String(Math.round(n));}
 function contextText(tokens,windowSize){
  if(!windowSize)return {percent:null,label:tokens?`≈${shortNumber(tokens)} tokens in context`:''};
  const percent=Math.min(100,Math.round(tokens/windowSize*100));
  return {percent,label:`≈${percent}% of ${shortNumber(windowSize)} context`};
 }
 function usageText(summary){
  if(!summary||typeof summary!=='object')return '';
  const input=Number(summary.input_tokens)||0,output=Number(summary.output_tokens)||0,cost=Number(summary.total_usd)||0;
  if(!input&&!output&&!cost)return '';
  return `${shortNumber(input)} in · ${shortNumber(output)} out${cost?` · $${cost<0.01?cost.toFixed(4):cost.toFixed(2)}`:''}`;
 }
 function filterActions(actions,query){
  const words=String(query||'').toLowerCase().split(/\s+/).filter(Boolean);
  return actions.filter(action=>words.every(word=>`${action.label} ${action.hint||''}`.toLowerCase().includes(word)));
 }
 // Advisory events and self-evaluation status phases, as short chip text.
 function advisoryText(type,data){
  const value=data&&typeof data==='object'?data:{};
  const detail=[value.content,value.message,value.reason,value.summary,value.prediction,value.note].find(item=>typeof item==='string'&&item.trim());
  const titles={red_team_recommended:'Red-team review recommended',reflexion:'Reflection',speculation_ready:'Suggested next step',self_evaluation:'Self-evaluation',advisory:'Advisory'};
  // The loop detector steered or stopped the agent (loop_detection in config.toml).
  if(type==='status'&&value.phase==='loop_detected'){const note=typeof value.content==='string'&&value.content.trim()?value.content.trim():'Loop detector: the agent is repeating itself.';return {key:'loop_detected',text:note.length>220?note.slice(0,217)+'…':note};}
  if(type==='status'){const phase=String(value.phase||'');const statusTitles={harness_digest:'Harness notes',reflexion:'Reflection',prompt_compressed:'Prompt compressed'};
   if(Object.hasOwn(statusTitles,phase)){const body=typeof value.content==='string'&&value.content.trim()?`${statusTitles[phase]}: ${value.content.trim()}`:statusTitles[phase];return {key:phase,text:body.length>220?body.slice(0,217)+'…':body};}
   if(!phase.startsWith('self_evaluation_'))return null;return {key:'self_evaluation',text:`Self-evaluation: ${phase.slice(16).replace(/_/g,' ')}`};}
  if(!Object.hasOwn(titles,type))return null;
  // Lifecycle notices (blocked tool, budget, compaction, ...) arrive as
  // "advisory" with data.kind and a ready-made content line: one chip per kind.
  const kind=type==='advisory'&&typeof value.kind==='string'&&/^[a-z_]{1,60}$/.test(value.kind)?value.kind:'';
  const text=kind&&detail?detail.trim():detail?`${titles[type]}: ${detail.trim()}`:titles[type];
  return {key:kind?`advisory:${kind}`:type,text:text.length>220?text.slice(0,217)+'…':text};
 }
 const exported={BTW_PREFIX,stashCommand,isBtwReply,SLASH,allSlash,setPluginSlash,MODE_LABELS,modeFromReply,modeFromHistory,modeLabel,slashMatches,goalMessage,auditMessage,auditSummary,isLatsCommand,deepPlanCommand,variantSections,titlePending,estimateTokens,compactTokens,shortNumber,contextText,usageText,filterActions,advisoryText};
 if(typeof module==='object'&&module.exports)module.exports=exported;else root.overkillChatTools=exported;
})(typeof globalThis!=='undefined'?globalThis:this);
