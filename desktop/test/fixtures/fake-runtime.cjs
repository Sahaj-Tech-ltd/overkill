'use strict';
// Fake ssh / docker: logs its argv, decodes the CLI it was asked to run and
// runs the matching fake CLI in its place.
const fs = require('node:fs'), path = require('node:path'), {spawn} = require('node:child_process');
const argv = process.argv.slice(2);
if (process.env.FAKE_RUNTIME_LOG) fs.appendFileSync(process.env.FAKE_RUNTIME_LOG, JSON.stringify({argv, configDir: process.env.CLAUDE_CONFIG_DIR || null}) + '\n');
let cli, args;
if (argv[0] === 'exec' || argv[0] === 'run') {
  const withValue = new Set(['-w', '-v', '-e', '-p', '--name']);
  let i = 1;
  while (i < argv.length && argv[i].startsWith('-')) i += withValue.has(argv[i]) ? 2 : 1;
  [cli, ...args] = argv.slice(i + 1);
} else {
  let i = 0;
  while (i < argv.length && argv[i].startsWith('-')) i += argv[i] === '-o' || argv[i] === '-p' ? 2 : 1;
  const remote = argv[i + 1] || '';
  const m = /^cd '(?:[^']|'\\'')*' && exec (\S+) ?(.*)$/s.exec(remote);
  if (!m) { console.error(`bad remote command: ${remote}`); process.exit(3); }
  cli = m[1];
  args = [...m[2].matchAll(/'((?:[^']|'\\'')*)'/g)].map(x => x[1].replace(/'\\''/g, "'"));
}
const fixture = {claude: 'fake-claude.cjs', codex: 'fake-codex.cjs'}[path.basename(cli || '')];
if (!fixture) { console.error(`${cli}: command not found`); process.exit(127); }
const child = spawn(process.execPath, [path.join(__dirname, fixture), ...args], {stdio: 'inherit'});
child.on('close', code => process.exit(code ?? 1));
