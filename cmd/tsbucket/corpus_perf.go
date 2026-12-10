package main

import (
	"time"

	"tsbucket"
)

// buildLargeBlock creates a single block holding n timestamps with mixed
// deltas and periodic bucket crossings, then returns its encoded bytes.
func buildLargeBlock(n int) ([]byte, []int64) {
	width := tsbucket.DefaultBucketWidth
	values := make([]int64, n)
	values[0] = 1_000_000_000
	for i := 1; i < n; i++ {
		step := int64(1_000)
		if i%7 == 0 {
			step = width // force a bucket boundary crossing
		}
		if i%11 == 0 {
			step = -500 // occasional negative delta
		}
		next := values[i-1] + step
		if next < 0 {
			next = values[i-1] + 1
		}
		values[i] = next
	}
	block, _, err := tsbucket.EncodeBlock(values,
		tsbucket.WithEncodeLimits(tsbucket.Limits{MaxCount: tsbucket.HardMaxCount}))
	if err != nil {
		panic(err)
	}
	return block, values
}

// timeRecovery runs the single-block decode three times and reports the
// per-run wall-clock durations in milliseconds.
func timeRecovery(block []byte) []float64 {
	runs := make([]float64, 3)
	for i := range runs {
		start := time.Now()
		if _, _, err := tsbucket.DecodeBlock(block,
			tsbucket.WithDecodeLimits(tsbucket.Limits{MaxCount: tsbucket.HardMaxCount})); err != nil {
			panic(err)
		}
		runs[i] = float64(time.Since(start).Microseconds()) / 1000.0
	}
	return runs
}
