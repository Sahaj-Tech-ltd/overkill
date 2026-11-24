'use strict';
// Integrated terminal: each run is one shell command in the workspace with
// streamed output, optional input, and a kill that takes the whole process
// tree with it. No native pty module, so programs see pipes, not a TTY.
const {spawn, execFile} = require('node:child_process');
const {EventEmitter} = require('node:events');

const MAX_BUFFER = 256 * 1024, MAX_RUNS = 12, MAX_COMMAND = 8000;
const ANSI = /\u001b\[[0-?]*[ -/]*[@-~]|\u001b\][^\u0007\u001b]*(?:\u0007|\u001b\\)|\u001b[@-Z\\-_]/g;
// CRLF becomes LF; a lone CR (progress redraws) starts a new line. A CR at the
// very end of a chunk is dropped so a CRLF split across chunks is not doubled.
const stripAnsi = text => text.replace(ANSI, '').replace(/\r\n/g, '\n').replace(/\r$/, '').replace(/\r/g, '\n');

// PowerShell -Command exits 0/1 only; pass the native program's code through.
const powershellScript = command => `${command}\n$__okStatus = $?; if ($LASTEXITCODE) { exit $LASTEXITCODE } elseif (-not $__okStatus) { exit 1 }`;
function shellFor(platform = process.platform, env = process.env) {
  if (platform === 'win32') return {file: 'powershell.exe', args: command => ['-NoLogo', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', powershellScript(command)], name: 'PowerShell'};
  const file = env.SHELL || '/bin/sh';
  return {file, args: command => ['-lc', command], name: file.split('/').pop()};
}

class Terminals extends EventEmitter {
  constructor({platform = process.platform, shell} = {}) {
    super();
    this.platform = platform; this.shell = shell || shellFor(platform); this.runs = new Map(); this.next = 1;
  }
  run({cwd, command}) {
    command = typeof command === 'string' ? command.trim() : '';
    if (!command) throw new Error('Type a command to run.');
    if (command.length > MAX_COMMAND) throw new Error('That command is too long.');
    if (!cwd) throw new Error('Choose a workspace first.');
    if ([...this.runs.values()].filter(r => r.running).length >= MAX_RUNS) throw new Error(`At most ${MAX_RUNS} commands can run at once. Stop one first.`);
    const id = `t${this.next++}`;
    const env = {...process.env, NO_COLOR: '1', FORCE_COLOR: '0', TERM: 'dumb', CI: process.env.CI || ''};
    delete env.CLAUDECODE; delete env.ELECTRON_RUN_AS_NODE;
    const child = spawn(this.shell.file, this.shell.args(command), {cwd, env, windowsHide: true, detached: this.platform !== 'win32', stdio: ['pipe', 'pipe', 'pipe']});
    const run = {id, command, cwd, pid: child.pid, child, running: true, code: null, signal: null, output: '', started: Date.now(), ended: 0};
    this.runs.set(id, run);
    this.prune();
    const data = stream => chunk => {
      const text = stripAnsi(chunk.toString('utf8'));
      run.output = (run.output + text).slice(-MAX_BUFFER);
      this.emit('event', {type: 'data', id, stream, text});
    };
    child.stdout.on('data', data('stdout'));
    child.stderr.on('data', data('stderr'));
    child.stdin.on('error', () => {});
    child.on('error', error => {
      if (!run.running) return;
      run.running = false; run.code = -1; run.ended = Date.now();
      this.emit('event', {type: 'exit', id, code: -1, error: `Could not start ${this.shell.name}: ${error.message}`});
    });
    child.on('close', (code, signal) => {
      if (!run.running) return;
      run.running = false; run.code = code; run.signal = signal; run.ended = Date.now();
      this.emit('event', {type: 'exit', id, code, signal: signal || null, ms: run.ended - run.started});
    });
    this.emit('event', {type: 'start', ...this.describe(run)});
    return this.describe(run);
  }
  describe(run) { return {id: run.id, command: run.command, cwd: run.cwd, running: run.running, code: run.code, started: run.started, ended: run.ended, shell: this.shell.name}; }
  get(id) { const run = this.runs.get(id); if (!run) throw new Error('That terminal is gone.'); return run; }
  list() { return [...this.runs.values()].map(run => this.describe(run)); }
  output(id) { return this.get(id).output; }
  input({id, text}) {
    const run = this.get(id);
    if (!run.running) throw new Error('That command has finished.');
    if (typeof text !== 'string' || text.length > MAX_COMMAND) throw new Error('Input must be text.');
    run.child.stdin.write(text.endsWith('\n') ? text : `${text}\n`);
    return {sent: true};
  }
  kill(id) {
    const run = this.get(id);
    if (!run.running) return {killed: false};
    if (this.platform === 'win32') execFile('taskkill', ['/pid', String(run.pid), '/T', '/F'], {windowsHide: true}, () => {});
    else { try { process.kill(-run.pid, 'SIGTERM'); } catch { try { run.child.kill('SIGTERM'); } catch {} } }
    return {killed: true};
  }
  remove(id) {
    const run = this.get(id);
    if (run.running) this.kill(id);
    this.runs.delete(id);
    return {removed: true};
  }
  prune() {
    const done = [...this.runs.values()].filter(r => !r.running);
    while (this.runs.size > MAX_RUNS * 2 && done.length) this.runs.delete(done.shift().id);
  }
  closeAll() {
    const running = [...this.runs.values()].filter(r => r.running);
    for (const run of running) this.kill(run.id);
    return Promise.all(running.map(run => new Promise(resolve => {
      if (!run.running) return resolve();
      const timer = setTimeout(resolve, 3000);
      run.child.once('close', () => { clearTimeout(timer); resolve(); });
    })));
  }
}

module.exports = {Terminals, stripAnsi, shellFor};
