// scratch query: node tools/featuremap/_jsq.mjs <file> <regex> [out|in|both]
import fs from 'node:fs';
const [f, re, dir='both'] = process.argv.slice(2);
const g = JSON.parse(fs.readFileSync(`docs/featuremap/raw/${f}.json`,'utf8'));
const R = new RegExp(re);
for (const n of g.nodes.filter(n=>R.test(n.id)).slice(0,40)) {
  console.log('NODE', JSON.stringify(n));
  if (dir!=='in') for (const e of g.edges.filter(e=>e.from===n.id).slice(0,25)) console.log('  ->', e.kind, e.to, `${e.file}:${e.line}`);
  if (dir!=='out') for (const e of g.edges.filter(e=>e.to===n.id).slice(0,25)) console.log('  <-', e.kind, e.from, `${e.file}:${e.line}`);
}
