import { test } from 'node:test';
import assert from 'node:assert/strict';

import { IsolatedScheduler, FifoScheduler } from '../lib/index.js';
import { runScenario } from '../lib/scenario.js';

const options = {
  durationMs: 400,
  baseRatePerSec: 1000,
  burstMultiplier: 2,
  iterationsPerRequest: 200,
  backgroundJobs: 2,
  chunksPerJob: 8,
  timerIntervalMs: 20,
  seed: 42,
  sink: { value: 7 },
};

test('scenario completes every unit with zero timer loss and no errors', async () => {
  for (const Scheduler of [FifoScheduler, IsolatedScheduler]) {
    const report = await runScenario((hooks) => new Scheduler(hooks), options);
    assert.equal(report.errors, 0);
    assert.equal(report.timerMissed, 0);
    assert.ok(report.timerFires >= report.timerExpectedFires - 1);
    assert.equal(
      report.backgroundCompleted,
      report.backgroundSubmitted,
      'all background chunks must finish during drain',
    );
    assert.ok(report.completed > 0);
    assert.ok(report.p99Ms >= 0);
  }
});
