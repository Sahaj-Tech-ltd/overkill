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
  {command:'/build',args:'<plan file>',description:'Run a plan file in auto mode'},
  {command:'/think',description:'Toggle tool preambles and one-by-one mode'},
  {command:'/compact',description:'Compact this chat’s history now'},
  {command:'/goal set',args:'<objective>',description:'Set this chat’s goal'},
  {command:'/goal complete',description:'Mark the goal complete'},
  {command:'/goal blocked',description:'Mark the goal blocked'},
  {command:'/goal pause',description:'Pause this chat’s goal'},
  {command:'/goal resume',description:'Resume this chat’s goal'},
  {command:'/goal clear',description:'Remove this chat’s goal'},
  {command:'/audit start',description:'Capture the workspace baseline before work (completion audit)'},
  {command:'/audit run',args:'<what was done> [--files a,b] [--tests] [--build]',description:'Check the claimed work against the baseline'},
  {command:'/doom',description:'Play DOOM in its own window'},
 ]);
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
  if(typeof text!=='string'||!/^\/[a-z ]*$/i.test(text)||text.length>20)return [];
  const query=text.toLowerCase();
  return SLASH.filter(item=>item.command.startsWith(query)||(query.startsWith(item.command+' ')&&item.args));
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
  if(type==='status'){const phase=String(value.phase||'');if(!phase.startsWith('self_evaluation_'))return null;return {key:'self_evaluation',text:`Self-evaluation: ${phase.slice(16).replace(/_/g,' ')}`};}
  if(!Object.hasOwn(titles,type))return null;
  // Lifecycle notices (blocked tool, budget, compaction, ...) arrive as
  // "advisory" with data.kind and a ready-made content line: one chip per kind.
  const kind=type==='advisory'&&typeof value.kind==='string'&&/^[a-z_]{1,60}$/.test(value.kind)?value.kind:'';
  const text=kind&&detail?detail.trim():detail?`${titles[type]}: ${detail.trim()}`:titles[type];
  return {key:kind?`advisory:${kind}`:type,text:text.length>220?text.slice(0,217)+'…':text};
 }
 const exported={SLASH,MODE_LABELS,modeFromReply,modeFromHistory,modeLabel,slashMatches,goalMessage,auditMessage,auditSummary,estimateTokens,compactTokens,shortNumber,contextText,usageText,filterActions,advisoryText};
 if(typeof module==='object'&&module.exports)module.exports=exported;else root.overkillChatTools=exported;
})(typeof globalThis!=='undefined'?globalThis:this);
