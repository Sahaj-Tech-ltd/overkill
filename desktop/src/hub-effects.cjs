'use strict';
// Portions adapted from T3 Code (https://github.com/pingdotgg/t3code), MIT License, Copyright (c) 2026 T3 Tools Inc.
// (apps/server/src/orchestration-v2/EffectWorker.ts)
//
// Runs the side effects the hub committed to its store (hub-store.cjs effects
// table) after the transaction that called for them: claim the next due
// effect, run its handler, then mark it succeeded, retry it later, or fail it.
// Effects with a future available_at (a usage-limit resume at the reset time)
// wait on one timer, so they survive restarts: the row is still pending when
// the app starts again. One effect runs at a time.
//
// A handler returns undefined (done), {retryAt: ms} or {retryInMs: n} (try
// again later without counting as an error), or throws (retried with backoff,
// then failed after maxAttempts).
class EffectWorker {
  constructor(store, {handlers = {}, now = () => Date.now(), maxAttempts = 5, backoffMs = attempt => Math.min(60000, 1000 * 2 ** (attempt - 1)), log = () => {}} = {}) {
    this.store = store; this.handlers = handlers; this.now = now; this.maxAttempts = maxAttempts; this.backoffMs = backoffMs; this.log = log;
    this.running = false; this.stopped = true; this.timer = null; this.loop = null; this.wanted = false; this.idleWaiters = [];
  }
  start() {
    if (!this.stopped) return;
    this.stopped = false;
    this.kick();
  }
  stop() {
    this.stopped = true;
    clearTimeout(this.timer); this.timer = null;
    return this.loop || Promise.resolve();
  }
  // Something was enqueued or became due: run what is due now and re-arm the timer.
  kick() {
    if (this.stopped || !this.store.isOpen) return;
    if (this.loop) { this.wanted = true; return; }
    this.loop = this.runDue().catch(error => this.log(`effect worker: ${error.message}`)).finally(() => {
      this.loop = null;
      if (this.wanted) { this.wanted = false; this.kick(); return; }
      this.arm();
      const waiters = this.idleWaiters; this.idleWaiters = [];
      for (const resolve of waiters) resolve();
    });
  }
  arm() {
    clearTimeout(this.timer); this.timer = null;
    if (this.stopped || !this.store.isOpen) return;
    const next = this.store.nextEffectAt();
    if (next === null || next === undefined) return;
    const delay = Math.max(0, Math.min(2 ** 31 - 1, next - this.now()));
    this.timer = setTimeout(() => { this.timer = null; this.kick(); }, delay);
    this.timer.unref?.();
  }
  // Resolves when everything due right now has run (tests and shutdown use it).
  drain() {
    if (this.stopped) return Promise.resolve();
    return new Promise(resolve => { this.idleWaiters.push(resolve); this.kick(); });
  }
  async runDue() {
    while (!this.stopped && this.store.isOpen) {
      const effect = this.store.claimNext(this.now());
      if (!effect) return;
      const handler = this.handlers[effect.type];
      if (!handler) { this.store.settleEffect(effect.id, 'failed', `No handler for ${effect.type}.`); continue; }
      try {
        const result = await handler(effect);
        if (!this.store.isOpen) return;
        const retryAt = result?.retryAt ?? (result?.retryInMs !== undefined ? this.now() + result.retryInMs : null);
        if (retryAt !== null) this.store.settleEffect(effect.id, 'pending', null, retryAt);
        else this.store.settleEffect(effect.id, 'succeeded');
      } catch (error) {
        if (!this.store.isOpen) return;
        const message = String(error?.message || error).slice(0, 1000);
        if (effect.attempts >= this.maxAttempts) { this.store.settleEffect(effect.id, 'failed', message); this.log(`effect ${effect.type} failed: ${message}`); }
        else this.store.settleEffect(effect.id, 'pending', message, this.now() + this.backoffMs(effect.attempts));
      }
    }
  }
}

module.exports = {EffectWorker};
