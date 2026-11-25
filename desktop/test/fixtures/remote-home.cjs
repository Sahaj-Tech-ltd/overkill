'use strict';
// A temp "remote home" for remote-run tests: ~/.local/bin/claude and codex are
// shell wrappers that record the argv the remote shell handed them (NUL
// separated, before any Windows quoting) and the folder they ran in, then run
// the fake CLI. runScript() runs a script there the way a sandbox exec would.
const fs = require('node:fs'), os = require('node:os'), path = require('node:path'), {spawn} = require('node:child_process');

const bash = process.env.FAKE_BASH || (process.platform === 'win32' ? 'C:\\Program Files\\Git\\bin\\bash.exe' : '/bin/bash');
const posix = p => p.replace(/\\/g, '/');

function makeRemoteHome({setsid = false} = {}) {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), 'overkill-remote-'));
  const bin = path.join(home, '.local', 'bin');
  fs.mkdirSync(bin, {recursive: true});
  for (const [cli, fixture] of [['claude', 'fake-remote-claude.cjs'], ['codex', 'fake-remote-codex.cjs']]) {
    fs.writeFileSync(path.join(bin, cli), [
      '#!/bin/sh',
      'n=$(ls "$HOME"/argv-*.bin 2>/dev/null | wc -l | tr -d " ")',
      `printf '%s\\0' ${cli} "$@" > "$HOME/argv-$n.bin"`,
      'pwd > "$HOME/cwd-$n.txt"',
      `exec "${posix(process.execPath)}" "${posix(path.join(__dirname, fixture))}" "$@"`,
      '',
    ].join('\n'), {mode: 0o755});
  }
  if (setsid) {
    fs.mkdirSync(path.join(home, 'shim'));
    fs.writeFileSync(path.join(home, 'shim', 'setsid'), '#!/bin/sh\necho used > "$HOME/setsid-used"\nexec "$@"\n', {mode: 0o755});
  }
  const argvs = () => fs.readdirSync(home).filter(f => /^argv-\d+\.bin$/.test(f)).sort((a, b) => parseInt(a.slice(5), 10) - parseInt(b.slice(5), 10))
    .map(f => fs.readFileSync(path.join(home, f), 'utf8').split('\0').slice(0, -1));
  const cwd = n => fs.readFileSync(path.join(home, `cwd-${n}.txt`), 'utf8').trim();
  const runScript = script => new Promise(resolve => {
    const child = spawn(bash, ['-c', shimmed(home, script)], {cwd: home, env: {...process.env, HOME: posix(home)}, windowsHide: true});
    const out = [], err = [];
    child.stdout.on('data', d => out.push(d)); child.stderr.on('data', d => err.push(d));
    child.on('close', code => resolve({code, stdout: Buffer.concat(out), stderr: Buffer.concat(err).toString()}));
  });
  const cleanup = () => { try { fs.rmSync(home, {recursive: true, force: true, maxRetries: 5, retryDelay: 100}); } catch {} };
  return {home, argvs, cwd, runScript, cleanup};
}
// Puts ~/shim (a fake setsid) first on PATH when the test asked for one.
function shimmed(home, script) { return fs.existsSync(path.join(home, 'shim')) ? `PATH="$HOME/shim:$PATH"\n${script}` : script; }

module.exports = {bash, makeRemoteHome, shimmed, posix};
