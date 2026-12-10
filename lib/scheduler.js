import { setImmediate } from 'node:timers';

export const HIGH_PRIORITY = 'high';
export const LOW_PRIORITY = 'low';

export const DEFAULT_SLICE_BUDGET_MS = 4;
export const HIGH_QUOTA_PER_CYCLE = 8;

const now = () => performance.now();

function runUnit(unit, onUnit, onError) {
  const dequeuedAt = now();
  onUnit?.(unit.meta, dequeuedAt - unit.enqueuedAt, dequeuedAt);
  try {
    unit.fn();
  } catch (error) {
    onError?.(error, unit.meta);
  }
}

function makeUnit(fn, meta) {
  return { fn, meta: { ...meta }, enqueuedAt: now() };
}

/**
 * Shared FIFO queue over the real event loop. Each setImmediate callback drains
 * as many units as fit into the slice budget, then yields so timers and I/O can
 * interleave. Used as the non-isolated baseline.
 */
export class FifoScheduler {
  constructor({ sliceBudgetMs = DEFAULT_SLICE_BUDGET_MS, onUnit, onError } = {}) {
    this.sliceBudgetMs = sliceBudgetMs;
    this.queue = [];
    this.pumping = false;
    this.closed = false;
    this.onUnit = onUnit;
    this.onError = onError;
    this.drainWaiters = new Set();
  }

  submit(priority, fn, meta = {}) {
    if (this.closed) throw new Error('scheduler is closed');
    this.queue.push(makeUnit(fn, { ...meta, priority }));
    this.#arm();
  }

  drained() {
    return new Promise((resolve) => {
      if (this.queue.length === 0 && !this.pumping) resolve();
      else this.drainWaiters.add(resolve);
    });
  }

  close() {
    this.closed = true;
  }

  #arm() {
    if (this.pumping || this.queue.length === 0) return;
    this.pumping = true;
    setImmediate(this.#pump);
  }

  #pump = () => {
    this.pumping = false;
    const stopAt = now() + this.sliceBudgetMs;
    while (this.queue.length > 0 && now() < stopAt) {
      runUnit(this.queue.shift(), this.onUnit, this.onError);
    }
    if (this.queue.length > 0) this.#arm();
    else this.#resolveDrained();
  };

  #resolveDrained() {
    if (this.drainWaiters.size === 0) return;
    const waiters = [...this.drainWaiters];
    this.drainWaiters.clear();
    for (const resolve of waiters) resolve();
  }
}

/**
 * Priority isolation on the same event loop.
 *
 * Each setImmediate cycle serves up to HIGH_QUOTA_PER_CYCLE high-priority units
 * and then exactly one low-priority unit. High-priority interactive work is
 * never queued behind a long background job, while the guaranteed low slot keeps
 * background work free of indefinite starvation. Cycles stay far shorter than
 * the slice budget so libuv timers are never postponed enough to miss a tick.
 */
export class IsolatedScheduler {
  constructor({
    sliceBudgetMs = DEFAULT_SLICE_BUDGET_MS,
    highQuota = HIGH_QUOTA_PER_CYCLE,
    onUnit,
    onError,
  } = {}) {
    this.sliceBudgetMs = sliceBudgetMs;
    this.highQuota = highQuota;
    this.high = [];
    this.low = [];
    this.pumping = false;
    this.closed = false;
    this.onUnit = onUnit;
    this.onError = onError;
    this.drainWaiters = new Set();
  }

  submit(priority, fn, meta = {}) {
    if (this.closed) throw new Error('scheduler is closed');
    const unit = makeUnit(fn, { ...meta, priority });
    if (priority === LOW_PRIORITY) this.low.push(unit);
    else this.high.push(unit);
    this.#arm();
  }

  get pending() {
    return this.high.length + this.low.length;
  }

  drained() {
    return new Promise((resolve) => {
      if (this.pending === 0 && !this.pumping) resolve();
      else this.drainWaiters.add(resolve);
    });
  }

  close() {
    this.closed = true;
  }

  #arm() {
    if (this.pumping || this.pending === 0) return;
    this.pumping = true;
    setImmediate(this.#pump);
  }

  #pump = () => {
    this.pumping = false;
    const stopAt = now() + this.sliceBudgetMs;

    let servedHigh = 0;
    while (
      servedHigh < this.highQuota &&
      this.high.length > 0 &&
      now() < stopAt
    ) {
      runUnit(this.high.shift(), this.onUnit, this.onError);
      servedHigh += 1;
    }

    if (this.low.length > 0 && now() < stopAt) {
      runUnit(this.low.shift(), this.onUnit, this.onError);
    }

    if (this.pending > 0) this.#arm();
    else this.#resolveDrained();
  };

  #resolveDrained() {
    if (this.drainWaiters.size === 0) return;
    const waiters = [...this.drainWaiters];
    this.drainWaiters.clear();
    for (const resolve of waiters) resolve();
  }
}
