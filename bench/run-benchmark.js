import { mkdirSync, writeFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

import { FifoScheduler, IsolatedScheduler, calibrateIterations } from '../lib/index.js';
import { runScenario } from '../lib/scenario.js';

const here = dirname(fileURLToPath(import.meta.url));
const rounds = Number(process.env.BENCH_ROUNDS ?? 3);

const LIMITS = {
  p99Ms: 80,
  throughputRatio: 0.75,
  longJobDelayMs: 30_000,
  timerLatenessWarnMs: 250,
};

const WORKLOAD = {
  durationMs: 2500,
  baseRatePerSec: 4000,
  burstMultiplier: 2,
  backgroundJobs: 30,
  chunksPerJob: 80,
  timerIntervalMs: 20,
};

function median(values) {
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.floor(sorted.length / 2)];
}

async function main() {
  const iterations = calibrateIterations(Number(process.env.UNIT_MICROS ?? 100));
  const sink = { value: 0x9e3779b9 };
  const pairedRounds = [];

  for (let round = 1; round <= rounds; round += 1) {
    const seed = 0x51a7 + round * 7919;
    const common = { ...WORKLOAD, iterationsPerRequest: iterations, seed, sink };

    const baseline = await runScenario(
      (hooks) => new FifoScheduler(hooks),
      common,
    );
    const isolated = await runScenario(
      (hooks) => new IsolatedScheduler(hooks),
      common,
    );

    pairedRounds.push({ round, baseline, isolated });
    console.log(`round ${round}/${rounds}`);
    console.log(
      `  fifo baseline : p99=${baseline.p99Ms.toFixed(3)}ms throughput=${baseline.throughputPerSec.toFixed(3)}/s`,
    );
    console.log(
      `  isolated      : p99=${isolated.p99Ms.toFixed(3)}ms throughput=${isolated.throughputPerSec.toFixed(3)}/s starvation=${isolated.starvationCount} timersLost=${isolated.timerMissed}`,
    );
  }

  const summary = summarize(pairedRounds);
  printSummary(summary);

  const reportPath = resolve(here, 'results/priority-benchmark.json');
  mkdirSync(dirname(reportPath), { recursive: true });
  writeFileSync(reportPath, JSON.stringify({ generatedAt: new Date().toISOString(), limits: LIMITS, workload: WORKLOAD, rounds: pairedRounds, summary }, null, 2));

  const failed = summary.checks.filter((check) => !check.pass);
  console.log(failed.length === 0 ? 'RESULT: PASS' : `RESULT: FAIL (${failed.length} check(s))`);
  console.log(`Report written to bench/results/priority-benchmark.json`);
  if (failed.length > 0) process.exitCode = 1;
}

function summarize(pairedRounds) {
  const baselineThroughput = median(pairedRounds.map((entry) => entry.baseline.throughputPerSec));
  const isolatedThroughput = median(pairedRounds.map((entry) => entry.isolated.throughputPerSec));
  const ratio = isolatedThroughput / baselineThroughput;

  const worst = (key) => Math.max(...pairedRounds.map((entry) => entry.isolated[key]));
  const total = (key) => pairedRounds.reduce((sum, entry) => sum + entry.isolated[key], 0);

  const p99Ms = worst('p99Ms');
  const starvation = total('starvationCount');
  const timerMissed = total('timerMissed');
  const errors = total('errors');
  const longDelay = worst('longJobFirstDelayMs');
  const timerMaxLateness = worst('timerMaxLatenessMs');

  const checks = [
    check(
      `两倍突发短请求 p99 <= ${LIMITS.p99Ms} ms`,
      p99Ms <= LIMITS.p99Ms,
      `(${p99Ms.toFixed(3)} ms / limit ${LIMITS.p99Ms} ms)`,
    ),
    check('后台饥饿次数为零', starvation === 0, `(actual=${starvation}, expected=0)`),
    check(
      `隔离模式总吞吐 >= FIFO 基线 75%`,
      ratio >= LIMITS.throughputRatio,
      `(${ratio.toFixed(3)} / minimum ${LIMITS.throughputRatio})`,
    ),
    check(
      `长任务首次分片延后 <= 30 s`,
      longDelay <= LIMITS.longJobDelayMs,
      `(${longDelay.toFixed(3)} ms / limit ${LIMITS.longJobDelayMs} ms)`,
    ),
    check('定时回调零漏执行且无错误', timerMissed === 0 && errors === 0, `(missed=${timerMissed}, errors=${errors})`),
    check('场景任务无异常', errors === 0, `(errors=${errors})`),
  ];

  return {
    baselineThroughputPerSec: baselineThroughput,
    isolatedThroughputPerSec: isolatedThroughput,
    throughputRatio: ratio,
    p99Ms,
    starvationCount: starvation,
    longJobFirstDelayMs: longDelay,
    timerMissed,
    timerMaxLatenessMs: timerMaxLateness,
    errors,
    checks,
  };
}

function check(name, pass, detail) {
  return { name, pass, detail };
}

function printSummary(summary) {
  console.log('');
  console.log('Priority isolation benchmark');
  console.log(`Node ${process.version} · ${process.platform} · ${rounds} paired round(s)`);
  console.log(
    `Throughput: baseline ${summary.baselineThroughputPerSec.toFixed(3)} u/s, isolated ${summary.isolatedThroughputPerSec.toFixed(3)} u/s, ratio ${summary.throughputRatio.toFixed(3)}`,
  );
  for (const item of summary.checks) {
    console.log(`${item.pass ? 'PASS' : 'FAIL'}  ${item.name} ${item.detail}`);
  }
  console.log(`Timer max lateness: ${summary.timerMaxLatenessMs.toFixed(2)} ms (warning above ${LIMITS.timerLatenessWarnMs} ms)`);
  if (summary.timerMaxLatenessMs > LIMITS.timerLatenessWarnMs) {
    console.log('WARN  timer lateness exceeded warning threshold');
  }
}

main().catch((error) => {
  console.error(error);
  process.exit(1);
});
