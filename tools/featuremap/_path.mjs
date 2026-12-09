// scratch: shortest forward path between two ids in graph.json over every edge kind except contains
// node tools/featuremap/_path.mjs <fromId> <toId>
import fs from 'node:fs';
const [a, b] = process.argv.slice(2);
const g = JSON.parse(fs.readFileSync('docs/featuremap/graph.json', 'utf8'));
const out = new Map();
for (const e of g.edges) { if (e.kind === 'contains' || e.to.startsWith('js:?')) continue; if (!out.has(e.from)) out.set(e.from, []); out.get(e.from).push(e); }
const par = new Map([[a, null]]); let q = [a];
while (q.length && !par.has(b)) { const nx = []; for (const x of q.sort()) for (const e of (out.get(x) || [])) if (!par.has(e.to)) { par.set(e.to, e); nx.push(e.to); } q = nx; }
if (!par.has(b)) { console.log('no path'); process.exit(0); }
const steps = []; let c = b; while (par.get(c)) { const e = par.get(c); steps.unshift(`${e.from} -${e.kind}-> ${e.to}   @ ${e.file}:${e.line}`); c = e.from; }
console.log(steps.join('\n'));
