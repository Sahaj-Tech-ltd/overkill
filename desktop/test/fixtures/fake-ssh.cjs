'use strict';
// Fake `ssh [options] host <command>`: runs <command> with bash on this
// computer, in a temp "remote home". Leading --fake-home DIR and
// --fake-log FILE come from the test's binaries() prefix, before ssh's own args.
const fs = require('node:fs'), {spawn} = require('node:child_process');
const {bash, shimmed} = require('./remote-home.cjs');
let argv = process.argv.slice(2), home = '', log = '';
while (argv[0] === '--fake-home' || argv[0] === '--fake-log') { if (argv[0] === '--fake-home') home = argv[1]; else log = argv[1]; argv = argv.slice(2); }
let i = 0;
while (i < argv.length && argv[i].startsWith('-')) i += argv[i] === '-o' || argv[i] === '-p' ? 2 : 1;
const host = argv[i], command = argv.slice(i + 1).join(' ');
if (log) fs.appendFileSync(log, JSON.stringify({argv}) + '\n');
if (!host || !command) { process.stderr.write('usage: ssh host command\n'); process.exit(255); }
if (host === 'down-host') { process.stderr.write(`ssh: connect to host ${host} port 22: Connection refused\n`); process.exit(255); }
// `sh -s` (what remote-runs sends) runs as `bash -s` directly: one process fewer on slow Windows spawns.
const shim = shimmed(home, '');
const child = spawn(bash, command === 'sh -s' && !shim ? ['-s'] : ['-c', shimmed(home, command)], {cwd: home, env: {...process.env, HOME: home.replace(/\\/g, '/')}, stdio: 'inherit', windowsHide: true});
child.on('close', code => process.exit(code ?? 255));
