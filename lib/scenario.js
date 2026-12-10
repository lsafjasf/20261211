import { HIGH_PRIORITY, LOW_PRIORITY } from './scheduler.js';
import { createRng, spin } from './workload.js';

const now = () => performance.now();

export function percentile(samples, p) {
  if (samples.length === 0) return 0;
  const sorted = [...samples].sort((a, b) => a - b);
  const index = Math.min(sorted.length - 1, Math.ceil((p / 100) * sorted.length) - 1);
  return sorted[index];
}

function createMetrics() {
  return {
    latencies: [],
    completed: 0,
    backgroundCompleted: 0,
    backgroundSubmitted: 0,
    startedAt: now(),
    finishedAt: 0,
    starvationCount: 0,
    longJobFirstDelay: 0,
    timerFires: 0,
    timerExpectedFires: 0,
    timerMissed: 0,
    timerMaxLatenessMs: 0,
    errors: [],
  };
}

/**
 * Run one paired workload against a scheduler factory.
 *
 * @param {Function} createScheduler builds the scheduler for this run
 * @param {object} options workload shape
 */
export function runScenario(createScheduler, options) {
  const {
    durationMs,
    baseRatePerSec,
    burstMultiplier,
    iterationsPerRequest,
    backgroundJobs,
    chunksPerJob,
    timerIntervalMs,
    seed,
    sink,
  } = options;

  const metrics = createMetrics();
  const scheduler = createScheduler({
    onUnit: (meta, waitMs) => {
      if (meta.kind === 'short') {
        metrics.completed += 1;
        metrics.latencies.push(waitMs);
      } else if (meta.kind === 'bg-chunk' && meta.chunk === 0) {
        metrics.backgroundCompleted += 1;
        metrics.longJobFirstDelay = Math.max(metrics.longJobFirstDelay, waitMs);
        if (waitMs > meta.starvationThresholdMs) metrics.starvationCount += 1;
      } else if (meta.kind === 'bg-chunk') {
        metrics.backgroundCompleted += 1;
      }
    },
    onError: (error) => metrics.errors.push(error),
  });
  const rng = createRng(seed);
  const timers = [];

  const starvationThresholdMs = options.starvationThresholdMs ?? 1000;

  function submitShort() {
    const submittedAt = now();
    scheduler.submit(
      HIGH_PRIORITY,
      () => spin(iterationsPerRequest, sink),
      { kind: 'short', submittedAt },
    );
  }

  function submitBackgroundJob(jobId) {
    const submittedAt = now();
    metrics.backgroundSubmitted += chunksPerJob;
    for (let chunk = 0; chunk < chunksPerJob; chunk += 1) {
      scheduler.submit(
        LOW_PRIORITY,
        () => spin(iterationsPerRequest, sink),
        { kind: 'bg-chunk', jobId, chunk, submittedAt, starvationThresholdMs },
      );
    }
  }

  // Periodic callbacks must keep firing on the same shared event loop.
  const timerStartedAt = now();
  const periodic = setInterval(() => {
    metrics.timerFires += 1;
    const lateness = now() - (timerStartedAt + metrics.timerFires * timerIntervalMs);
    if (lateness > metrics.timerMaxLatenessMs) metrics.timerMaxLatenessMs = lateness;
  }, timerIntervalMs);
  timers.push(periodic);

  // Poisson-like arrivals, scaled up by burstMultiplier for the burst window.
  // Timer resolution is ~1 ms, so the sub-millisecond rate is realized as
  // per-millisecond batches driven by wall-clock ticks (self-correcting drift).
  const tickMs = 1;
  const meanBatch = (baseRatePerSec * burstMultiplier) / (1000 / tickMs);
  const expectedArrivals = Math.ceil((durationMs / 1000) * baseRatePerSec * burstMultiplier);
  let arrivalsLeft = expectedArrivals;
  let nextArrivalAt = metrics.startedAt + tickMs;

  function poissonBatch(mean) {
    const limit = Math.exp(-mean);
    let count = 0;
    let product = rng();
    while (product > limit && count < mean * 8) {
      product *= rng();
      count += 1;
    }
    return count;
  }

  const arrivalTimer = setInterval(() => {
    const currentAt = now();
    while (nextArrivalAt <= currentAt && arrivalsLeft > 0) {
      const ticksLeft = Math.max(1, (metrics.startedAt + durationMs - nextArrivalAt) / tickMs);
      const guaranteed = Math.ceil(arrivalsLeft / ticksLeft);
      const batch = Math.min(arrivalsLeft, Math.max(guaranteed, poissonBatch(meanBatch)));
      for (let index = 0; index < batch; index += 1) submitShort();
      arrivalsLeft -= batch;
      nextArrivalAt += tickMs;
    }
  }, tickMs);
  timers.push(arrivalTimer);

  for (let jobId = 0; jobId < backgroundJobs; jobId += 1) {
    timers.push(setTimeout(() => submitBackgroundJob(jobId), 40 + jobId * 120));
  }

  return new Promise((resolve) => {
    const stop = setTimeout(async () => {
      for (const handle of timers) clearTimeout(handle);
      clearInterval(periodic);
      await scheduler.drained();
      metrics.finishedAt = now();
      metrics.timerExpectedFires =
        Math.max(0, Math.floor((durationMs - 1) / timerIntervalMs));
      metrics.timerMissed = Math.max(0, metrics.timerExpectedFires - metrics.timerFires);
      scheduler.close();
      resolve(buildReport(metrics));
    }, durationMs);
  });
}

function buildReport(metrics) {
  const elapsedSec = Math.max(0.001, (metrics.finishedAt - metrics.startedAt) / 1000);
  return {
    p99Ms: percentile(metrics.latencies, 99),
    p50Ms: percentile(metrics.latencies, 50),
    throughputPerSec: metrics.completed / elapsedSec,
    starvationCount: metrics.starvationCount,
    longJobFirstDelayMs: metrics.longJobFirstDelay,
    timerFires: metrics.timerFires,
    timerExpectedFires: metrics.timerExpectedFires,
    timerMissed: metrics.timerMissed,
    timerMaxLatenessMs: metrics.timerMaxLatenessMs,
    errors: metrics.errors.length,
    completed: metrics.completed,
    backgroundCompleted: metrics.backgroundCompleted,
    backgroundSubmitted: metrics.backgroundSubmitted,
  };
}
