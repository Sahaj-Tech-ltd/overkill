'use strict';
// Runs `overkill daemon start` (cron, alarms, routines, SOPs) as a child of the
// app, with the database URL from overkillEnv, and keeps its recent output.
const {spawn, execFile} = require('node:child_process');

class Daemon {
  constructor({executable, env, spawnImpl = spawn, execFileImpl = execFile, onChange = () => {}}) {
    Object.assign(this, {executable, env, spawnImpl, execFileImpl, onChange});
    this.child = null; this.log = ''; this.startedAt = 0; this.exitCode = null;
  }
  childEnv() { return {...process.env, OVERKILL_NO_UPDATE_CHECK: '1', NO_COLOR: '1', ...this.env}; }
  state() { return {running: !!this.child, pid: this.child?.pid || null, startedAt: this.startedAt || null, exitCode: this.exitCode, log: this.log, database: !!this.env.DATABASE_URL}; }
  note(text) { this.log = (this.log + String(text).replace(/\x1b\[[0-9;]*m/g, '')).slice(-20000); this.onChange(this.state()); }
  start() {
    if (this.child) return this.state();
    if (!this.env.DATABASE_URL) throw new Error('Start the database first; the daemon keeps cron jobs, alarms and routines there.');
    this.log = ''; this.exitCode = null; this.startedAt = Date.now();
    const child = this.spawnImpl(this.executable, ['daemon', 'start'], {windowsHide: true, env: this.childEnv(), stdio: ['ignore', 'pipe', 'pipe']});
    this.child = child;
    child.stdout?.on('data', d => this.note(d));
    child.stderr?.on('data', d => this.note(d));
    child.on('error', error => this.note(`\nCould not start: ${error.message}\n`));
    child.on('close', code => { if (this.child === child) { this.child = null; this.exitCode = code; this.note(`\nDaemon stopped${code ? ` (exit ${code})` : ''}.\n`); } });
    this.onChange(this.state());
    return this.state();
  }
  stop() {
    const child = this.child;
    if (!child) return Promise.resolve(this.state());
    return new Promise(resolve => {
      const done = () => { clearTimeout(timer); resolve(this.state()); };
      child.once('close', done);
      // Ask politely, then end the process tree.
      this.execFileImpl(this.executable, ['daemon', 'stop'], {windowsHide: true, env: this.childEnv(), timeout: 10000}, () => {});
      const timer = setTimeout(() => {
        if (process.platform === 'win32' && child.pid) this.execFileImpl('taskkill', ['/pid', String(child.pid), '/T', '/F'], {windowsHide: true}, () => {});
        else child.kill('SIGTERM');
        setTimeout(done, 3000);
      }, 4000);
    });
  }
  dispose() { const c = this.child; this.child = null; if (!c) return; if (process.platform === 'win32' && c.pid) this.execFileImpl('taskkill', ['/pid', String(c.pid), '/T', '/F'], {windowsHide: true}, () => {}); else c.kill('SIGTERM'); }
}

module.exports = {Daemon};
