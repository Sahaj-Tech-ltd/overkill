'use strict';
// Portions adapted from T3 Code (https://github.com/pingdotgg/t3code), MIT License, Copyright (c) 2026 T3 Tools Inc.
// (apps/server/src/process/providerProcesses.ts)
//
// A record of every CLI process the hub starts: pid, the start time the OS
// reports for it, its process group (POSIX) or tree root (Windows), its kind
// and the session it serves. When the app starts again after a crash, records
// left by an instance that is no longer running are checked: a process is
// stopped (with its whole tree) only when its pid is alive AND the OS still
// reports the same start time, so a pid the OS has since reused for something
// else is never killed. A record without a start time never authorizes a kill.
//
// Start times come from the OS without admin rights: /proc/<pid>/stat plus the
// boot id on Linux, `ps -o lstart=` on macOS, and Win32_Process.CreationDate
// (Get-CimInstance, readable by a normal user) on Windows.
const {execFile, spawn} = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const crypto = require('node:crypto');

const run = (file, args, timeout = 20000) => new Promise(resolve => {
  execFile(file, args, {windowsHide: true, timeout, maxBuffer: 4 * 1024 * 1024}, (error, stdout) => resolve(error && !stdout ? '' : String(stdout || '')));
});

let bootId = null;
function linuxBootId() {
  if (bootId === null) { try { bootId = fs.readFileSync('/proc/sys/kernel/random/boot_id', 'utf8').trim(); } catch { bootId = ''; } }
  return bootId;
}

// pid -> {pid, ppid, startTime} for the pids that are alive; missing ones are absent.
async function osIdentities(pids) {
  const list = [...new Set(pids.map(Number).filter(p => Number.isInteger(p) && p > 1))];
  const out = new Map();
  if (!list.length) return out;
  if (process.platform === 'win32') {
    const filter = list.map(p => `ProcessId=${p}`).join(' OR ');
    const script = `Get-CimInstance Win32_Process -Filter '${filter}' | ForEach-Object { '{0} {1} {2}' -f $_.ProcessId, $_.ParentProcessId, $_.CreationDate.ToUniversalTime().ToString('o') }`;
    const text = await run('powershell.exe', ['-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', script]);
    for (const line of text.split(/\r?\n/)) {
      const m = /^(\d+) (\d+) (\S+)$/.exec(line.trim());
      if (m) out.set(Number(m[1]), {pid: Number(m[1]), ppid: Number(m[2]), startTime: `win:${m[3]}`});
    }
    return out;
  }
  if (process.platform === 'linux') {
    const boot = linuxBootId();
    for (const pid of list) {
      try {
        const stat = fs.readFileSync(`/proc/${pid}/stat`, 'utf8');
        const fields = stat.slice(stat.lastIndexOf(')') + 2).split(' ');
        if (fields[0] === 'Z') continue; // a zombie is already dead
        out.set(pid, {pid, ppid: Number(fields[1]), pgid: Number(fields[2]), startTime: `linux:${boot}:${fields[19]}`});
      } catch {}
    }
    return out;
  }
  const text = await run('ps', ['-o', 'pid=,ppid=,pgid=,lstart=', '-p', list.join(',')]);
  for (const line of text.split(/\r?\n/)) {
    const m = /^\s*(\d+)\s+(\d+)\s+(\d+)\s+(.+)$/.exec(line);
    if (m) out.set(Number(m[1]), {pid: Number(m[1]), ppid: Number(m[2]), pgid: Number(m[3]), startTime: `ps:${m[4].trim()}`});
  }
  return out;
}

const pidExists = pid => { try { process.kill(pid, 0); return true; } catch (error) { return error.code === 'EPERM'; } };

// Stops a process and everything it started.
function killTreeByPid(pid, pgid) {
  return new Promise(resolve => {
    if (process.platform === 'win32') {
      const child = spawn('taskkill', ['/pid', String(pid), '/T', '/F'], {windowsHide: true, stdio: 'ignore'});
      child.on('error', () => { try { process.kill(pid); } catch {} resolve(); });
      child.on('close', () => resolve());
      return;
    }
    try { if (pgid && pgid === pid) process.kill(-pgid, 'SIGKILL'); else process.kill(pid, 'SIGKILL'); } catch {}
    resolve();
  });
}

class ProcessRegistry {
  // store: a HubStore (its process table). identities/kill are injectable so
  // tests can simulate pid reuse; they default to the real OS.
  constructor({store, identities = osIdentities, kill = killTreeByPid, hostname = os.hostname(), log = () => {}} = {}) {
    this.store = store; this.identities = identities; this.kill = kill; this.hostname = hostname; this.log = log;
    this.ownerId = crypto.randomUUID();
    this.owner = {pid: process.pid, startTime: ''};
    this.pending = new Set();
  }
  // Learns this app's own start time, so a later instance can tell it is still alive.
  // The same OS query also covers the records an earlier run left, for
  // cleanupOrphans() right after (each query is slow on Windows).
  async init() {
    const left = this.foreign();
    const asked = [process.pid, ...left.map(r => r.pid), ...left.map(r => r.ownerPid)];
    const seen = await this.identities(asked);
    this.startSeen = {seen, asked: new Set(asked), at: Date.now()};
    const me = seen.get(process.pid);
    this.owner = {pid: process.pid, startTime: me?.startTime || ''};
    this.store.setOwner?.({ownerId: this.ownerId, pid: this.owner.pid, startTime: this.owner.startTime, hostname: this.hostname});
    return this.owner;
  }
  // Records a child as soon as it is spawned; its OS start time follows
  // asynchronously and is only accepted when its parent is this process.
  register(child, {kind, session = ''}) {
    const pid = child?.pid;
    if (!Number.isInteger(pid) || !this.store) return;
    const pgid = process.platform === 'win32' || child.processGroup ? pid : 0;
    const id = `${this.ownerId}:${pid}`;
    this.store.recordProcess({id, pid, startTime: '', pgid, kind, session, ownerId: this.ownerId, ownerPid: this.owner.pid, ownerStart: this.owner.startTime, hostname: this.hostname});
    const forget = () => { this.store.forgetProcess(id); };
    child.once('exit', forget);
    const fill = this.identities([pid]).then(found => {
      const identity = found.get(pid);
      if (!identity || child.exitCode !== null || child.signalCode !== null) return;
      if (identity.ppid !== process.pid) return; // a reused pid would have another parent: never trust it
      this.store.updateProcessStart(id, identity.startTime, identity.pgid && identity.pgid === pid ? pid : pgid);
    }).catch(() => {}).finally(() => this.pending.delete(fill));
    this.pending.add(fill);
    return id;
  }
  settled() { return Promise.all([...this.pending]); }
  // Records left by other instances of the app on this computer.
  foreign() { return this.store.listProcesses().filter(r => r.ownerId !== this.ownerId && r.hostname === this.hostname); }
  // Stops what an earlier instance of the app left running. Returns what was done.
  async cleanupOrphans() {
    const records = this.foreign();
    const report = {killed: [], skipped: [], kept: []};
    const early = this.startSeen; this.startSeen = null;
    if (!records.length) return report;
    const wanted = [...records.map(r => r.pid), ...records.map(r => r.ownerPid)];
    const seen = early && Date.now() - early.at < 60000 && wanted.every(p => early.asked.has(p)) ? early.seen : await this.identities(wanted);
    const ownerAlive = r => { const o = seen.get(r.ownerPid); return !!(r.ownerStart && o && o.startTime === r.ownerStart && r.ownerPid !== process.pid); };
    for (const r of records) {
      if (ownerAlive(r)) { report.kept.push(r); continue; } // another live instance owns it
      const now = seen.get(r.pid);
      if (!r.startTime || !now || now.startTime !== r.startTime || r.pid === process.pid) {
        // Gone, never identified, or the pid now belongs to another process: forget it, never signal it.
        report.skipped.push({...r, reason: !r.startTime ? 'no start time recorded' : !now ? 'not running' : 'pid reused'});
        this.store.forgetProcess(r.id);
        continue;
      }
      await this.kill(r.pid, r.pgid);
      let gone = false;
      for (let attempt = 0; attempt < 50 && !gone; attempt++) {
        // A pid that no longer exists needs no OS query (which is slow on Windows).
        if (this.identities === osIdentities && !pidExists(r.pid)) { gone = true; break; }
        const again = (await this.identities([r.pid])).get(r.pid);
        gone = !again || again.startTime !== r.startTime;
        if (!gone) await new Promise(resolve => setTimeout(resolve, 100));
      }
      if (gone) { report.killed.push(r); this.store.forgetProcess(r.id); }
      else { report.kept.push(r); this.log(`Could not stop ${r.kind} (pid ${r.pid}) left by an earlier run; will retry next start.`); }
    }
    return report;
  }
}

module.exports = {ProcessRegistry, osIdentities, killTreeByPid};
