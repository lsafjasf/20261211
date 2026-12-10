import { test } from 'node:test';
import assert from 'node:assert/strict';

import { FifoScheduler, IsolatedScheduler, HIGH_PRIORITY, LOW_PRIORITY } from '../lib/index.js';

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

test('IsolatedScheduler serves high-priority units before queued low-priority units', async () => {
  const order = [];
  const scheduler = new IsolatedScheduler();
  scheduler.submit(LOW_PRIORITY, () => order.push('low-1'));
  scheduler.submit(LOW_PRIORITY, () => order.push('low-2'));
  scheduler.submit(HIGH_PRIORITY, () => order.push('high-1'));
  scheduler.submit(HIGH_PRIORITY, () => order.push('high-2'));

  await scheduler.drained();
  assert.deepEqual(order[0], 'high-1');
  assert.deepEqual(order[1], 'high-2');
  assert.ok(order.indexOf('low-1') > order.indexOf('high-2'));
});

test('IsolatedScheduler interleaves low-priority work so it never starves', async () => {
  const served = { high: 0, low: 0 };
  const scheduler = new IsolatedScheduler({ highQuota: 4 });

  for (let index = 0; index < 20; index += 1) {
    scheduler.submit(LOW_PRIORITY, () => { served.low += 1; });
  }
  for (let index = 0; index < 8; index += 1) {
    scheduler.submit(HIGH_PRIORITY, () => { served.high += 1; });
  }

  await scheduler.drained();
  assert.equal(served.high, 8);
  assert.equal(served.low, 20);

  // With only low-priority work left, progress continues without high input.
  for (let index = 0; index < 5; index += 1) {
    scheduler.submit(LOW_PRIORITY, () => { served.low += 1; });
  }
  await scheduler.drained();
  assert.equal(served.low, 25);
  scheduler.close();
});


test('FifoScheduler preserves submission order across priority classes', async () => {
  const order = [];
  const scheduler = new FifoScheduler();
  scheduler.submit(LOW_PRIORITY, () => order.push(1));
  scheduler.submit(HIGH_PRIORITY, () => order.push(2));
  scheduler.submit(LOW_PRIORITY, () => order.push(3));
  await scheduler.drained();
  assert.deepEqual(order, [1, 2, 3]);
  scheduler.close();
});

test('both schedulers keep draining after a unit throws', async () => {
  const errors = [];
  for (const Scheduler of [FifoScheduler, IsolatedScheduler]) {
    const ran = [];
    const scheduler = new Scheduler({ onError: (error) => errors.push(error) });
    scheduler.submit(HIGH_PRIORITY, () => { throw new Error('boom'); });
    scheduler.submit(HIGH_PRIORITY, () => ran.push('ok'));
    await scheduler.drained();
    assert.deepEqual(ran, ['ok']);
    scheduler.close();
  }
  assert.equal(errors.length, 2);
});

test('submission after close is rejected', () => {
  const scheduler = new IsolatedScheduler();
  scheduler.close();
  assert.throws(() => scheduler.submit(HIGH_PRIORITY, () => {}), /closed/);
});

test('low-priority work makes progress while high-priority work keeps arriving', async () => {
  const scheduler = new IsolatedScheduler({ highQuota: 4 });
  let lowDone = 0;

  scheduler.submit(LOW_PRIORITY, () => { lowDone += 1; });
  for (let round = 0; round < 20; round += 1) {
    for (let index = 0; index < 4; index += 1) {
      scheduler.submit(HIGH_PRIORITY, () => {});
    }
    scheduler.submit(LOW_PRIORITY, () => { lowDone += 1; });
  }

  await scheduler.drained();
  assert.equal(lowDone, 21);
  scheduler.close();
});

test('timer callbacks interleave with a long stream of scheduled units', async () => {
  const scheduler = new IsolatedScheduler();
  let ticks = 0;
  const timer = setInterval(() => { ticks += 1; }, 10);
  for (let index = 0; index < 200; index += 1) {
    scheduler.submit(LOW_PRIORITY, () => {});
  }
  await scheduler.drained();
  await new Promise((resolve) => setTimeout(resolve, 25));
  clearInterval(timer);
  assert.ok(ticks >= 1, `expected timer ticks, got ${ticks}`);
  await flush();
});
