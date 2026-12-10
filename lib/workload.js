const now = () => performance.now();

/**
 * Deterministic busy-work used as one cooperative unit. The accumulation into
 * an external sink prevents the optimizer from eliminating the loop.
 */
export function spin(iterations, sink = { value: 0 }) {
  let state = sink.value | 0;
  for (let i = 1; i <= iterations; i++) {
    state = (state + Math.imul(i, 2654435761)) ^ (state >>> 13);
  }
  sink.value = state;
  return state;
}

/**
 * Find an iteration count whose spin duration is close to targetMicros on this
 * machine. Bounded bisection keeps startup deterministic and quick.
 */
export function calibrateIterations(targetMicros = 60) {
  const sink = { value: 0x9e3779b9 };
  const targetMs = targetMicros / 1000;

  let upper = 1024;
  while (measureMedian(upper, sink, 3) < targetMs && upper < 4_194_304) {
    upper *= 2;
  }
  let lower = Math.max(1, upper / 2);

  for (let round = 0; round < 8; round += 1) {
    const middle = Math.floor((lower + upper) / 2);
    if (measureMedian(middle, sink, 5) < targetMs) lower = middle;
    else upper = middle;
  }
  return Math.max(1, Math.floor((lower + upper) / 2));
}

function measure(iterations, sink) {
  const startedAt = now();
  spin(iterations, sink);
  return now() - startedAt;
}

function measureMedian(iterations, sink, samples) {
  const durations = [];
  for (let index = 0; index < samples; index += 1) {
    durations.push(measure(iterations, sink));
  }
  durations.sort((a, b) => a - b);
  return durations[Math.floor(durations.length / 2)];
}

/** Small deterministic PRNG (mulberry32) for reproducible arrival patterns. */
export function createRng(seed) {
  let state = seed >>> 0;
  return function rng() {
    state = (state + 0x6d2b79f5) >>> 0;
    let value = state;
    value = Math.imul(value ^ (value >>> 15), value | 1);
    value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
    return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
  };
}
