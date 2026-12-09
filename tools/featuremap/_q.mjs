// scratch: node tools/featuremap/_q.mjs <regex> [out|in|both]  (reads docs/featuremap/graph.json)
import fs from 'node:fs';
const [re, dir = 'both'] = process.argv.slice(2);
const text = fs.readFileSync('docs/featuremap/graph.json', 'utf8');
const g = JSON.parse(text);
const R = new RegExp(re);
for (const n of g.nodes.filter(n => R.test(n.id)).slice(0, 20)) {
  console.log('NODE', JSON.stringify(n).slice(0, 300));
  if (dir !== 'in') for (const e of g.edges.filter(e => e.from === n.id).slice(0, 15)) console.log('  ->', e.kind, e.to, `${e.file}:${e.line}`);
  if (dir !== 'out') for (const e of g.edges.filter(e => e.to === n.id).slice(0, 15)) console.log('  <-', e.kind, e.from, `${e.file}:${e.line}`);
}
