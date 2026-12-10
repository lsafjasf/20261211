package main

import (
	"math/rand"
	"sort"
	"time"

	"leb128strict/leb128"
)

// ThroughputResult compares the strict decoder against the lenient baseline.
type ThroughputResult struct {
	OpsPerMeasurement int     `json:"operations_per_measurement"`
	Repeats           int     `json:"repeats"`
	BaselineNsPerOp   float64 `json:"baseline_ns_per_op_median"`
	StrictNsPerOp     float64 `json:"strict_ns_per_op_median"`
	BaselineMiBPerS   float64 `json:"baseline_mib_per_s_median"`
	StrictMiBPerS     float64 `json:"strict_mib_per_s_median"`
	Ratio             float64 `json:"strict_to_baseline_ratio"`
	MaxSlowdown       float64 `json:"max_allowed_slowdown"`
	WithinGate        bool    `json:"within_gate"`
}

const (
	opsPerMeasurement = 200000
	throughputRepeats = 3
)

// benchmarkCorpus is a fixed, representative mix of canonical varint lengths.
func benchmarkCorpus() [][]byte {
	rng := rand.New(rand.NewSource(777))
	corpus := make([][]byte, 256)
	for i := range corpus {
		corpus[i] = leb128.EncodeUvarint(rng.Uint64())
	}
	return corpus
}

func measureThroughput() ThroughputResult {
	corpus := benchmarkCorpus()

	strict := make([]float64, throughputRepeats)
	baseline := make([]float64, throughputRepeats)
	var strictBytes, baselineBytes uint64

	for r := 0; r < throughputRepeats; r++ {
		start := time.Now()
		var sink uint64
		for op := 0; op < opsPerMeasurement; op++ {
			buf := corpus[op%len(corpus)]
			v, n, status := leb128.DecodeUvarint(buf)
			if status != leb128.StatusValid {
				panic("benchmark corpus must be valid")
			}
			sink += v
			strictBytes += uint64(n)
		}
		strict[r] = float64(time.Since(start).Nanoseconds()) / opsPerMeasurement
		consume(sink)

		start = time.Now()
		var baseSink uint64
		for op := 0; op < opsPerMeasurement; op++ {
			buf := corpus[op%len(corpus)]
			v, n, _ := leb128.BaselineDecodeUvarint(buf)
			baseSink += v
			baselineBytes += uint64(n)
		}
		baseline[r] = float64(time.Since(start).Nanoseconds()) / opsPerMeasurement
		consume(baseSink)
	}

	sort.Float64s(strict)
	sort.Float64s(baseline)
	strictMedian := strict[throughputRepeats/2]
	baselineMedian := baseline[throughputRepeats/2]

	return ThroughputResult{
		OpsPerMeasurement: opsPerMeasurement,
		Repeats:           throughputRepeats,
		BaselineNsPerOp:   baselineMedian,
		StrictNsPerOp:     strictMedian,
		BaselineMiBPerS:   mibPerSecond(baselineMedian, baselineBytes/throughputRepeats),
		StrictMiBPerS:     mibPerSecond(strictMedian, strictBytes/throughputRepeats),
		Ratio:             baselineMedian / strictMedian,
		MaxSlowdown:       0.25,
		WithinGate:        strictMedian <= baselineMedian*1.25,
	}
}

func mibPerSecond(nsPerOp float64, bytesPerRun uint64) float64 {
	secondsPerOp := nsPerOp / 1e9
	return (float64(bytesPerRun) / (1 << 20)) / (secondsPerOp * opsPerMeasurement)
}

// consume keeps the benchmark loops from being optimized away.
func consume(x uint64) {
	if x == ^uint64(0) {
		panic("unreachable")
	}
}
