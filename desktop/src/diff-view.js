(function(root){
 'use strict';
 // Unified diff -> side-by-side rows, for the chat's /diff answers (and any
 // ```diff block). Pure data here; markdown.js builds the DOM. A run of
 // removed lines followed by added lines is paired row by row, so a changed
 // line sits next to its replacement.
 const HUNK=/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@(.*)$/;
 function lineKind(line){
  if(line.startsWith('+++ ')||line.startsWith('--- '))return 'meta';
  if(line.startsWith('diff --git ')||line.startsWith('index ')||line.startsWith('new file mode')||line.startsWith('deleted file mode')||line.startsWith('similarity index')||line.startsWith('rename ')||line.startsWith('old mode')||line.startsWith('new mode')||line.startsWith('Binary files'))return 'meta';
  if(line.startsWith('@@'))return 'hunk';
  if(line.startsWith('+'))return 'add';
  if(line.startsWith('-'))return 'del';
  if(line.startsWith('\\'))return 'note';
  return 'context';
 }
 // Returns [{file, rows:[{type:'hunk'|'pair'|'meta', left, right, text}]}].
 // left/right are {num, text, kind} or null (blank cell).
 function sideBySide(text){
  const files=[];let file=null,oldNo=0,newNo=0,dels=[],adds=[];
  const flush=()=>{
   if(!file){dels=[];adds=[];return;}
   const n=Math.max(dels.length,adds.length);
   for(let i=0;i<n;i++)file.rows.push({type:'pair',left:dels[i]||null,right:adds[i]||null});
   dels=[];adds=[];
  };
  const ensure=name=>{if(!file){file={file:name||'',rows:[]};files.push(file);}};
  for(const line of String(text??'').replace(/\r\n?/g,'\n').split('\n')){
   const kind=lineKind(line);
   if(line.startsWith('diff --git ')){
    flush();const m=/ b\/(.*)$/.exec(line);file={file:m?m[1]:line.slice(11),rows:[]};files.push(file);continue;
   }
   if(kind==='meta'){
    if(line.startsWith('+++ ')){ensure(line.slice(4).replace(/^b\//,''));if(!file.file||file.file==='/dev/null')file.file=line.slice(4).replace(/^b\//,'');}
    else if(line.startsWith('Binary files')){ensure('');flush();file.rows.push({type:'meta',text:line});}
    continue;
   }
   if(kind==='hunk'){
    ensure('');flush();const m=HUNK.exec(line);oldNo=m?Number(m[1]):0;newNo=m?Number(m[2]):0;
    file.rows.push({type:'hunk',text:line});continue;
   }
   if(!file)continue; // text before the first header
   if(kind==='del'){dels.push({num:oldNo++,text:line.slice(1),kind:'del'});continue;}
   if(kind==='add'){adds.push({num:newNo++,text:line.slice(1),kind:'add'});continue;}
   if(kind==='note')continue;
   if(line===''&&!dels.length&&!adds.length)continue; // trailing newline of the block
   flush();
   const body=line.startsWith(' ')?line.slice(1):line;
   file.rows.push({type:'pair',left:{num:oldNo++,text:body,kind:'context'},right:{num:newNo++,text:body,kind:'context'}});
  }
  flush();
  return files;
 }
 const exported={lineKind,sideBySide};
 if(typeof module==='object'&&module.exports)module.exports=exported;else root.overkillDiffView=exported;
})(typeof globalThis!=='undefined'?globalThis:this);
