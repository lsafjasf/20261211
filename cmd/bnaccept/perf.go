package main

import (
	"math/rand"
	"runtime"
	"sort"
	"sync"
	"time"

	"boundednested"
	"boundednested/internal/baseline"
	"boundednested/internal/corpus"
)

type parseFunc func([]byte) (uint64, error)

var perfSink uint64

func measurePerformance(repeats, targetMS int) performance {
	if repeats < 1 {
		repeats = 1
	}
	if targetMS < 5 {
		targetMS = 5
	}
	inputs := performanceInputs(512)
	workers := 4
	if runtime.GOMAXPROCS(0) < workers {
		workers = runtime.GOMAXPROCS(0)
	}
	previousProcs := runtime.GOMAXPROCS(workers)
	defer runtime.GOMAXPROCS(previousProcs)

	const startIterations = 4_000
	start := time.Now()
	perfSink ^= runSequential(inputs, startIterations, boundedCount)
	elapsed := time.Since(start)
	iterations := int(float64(startIterations) * float64(targetMS) /
		(float64(elapsed) / float64(time.Millisecond)))
	if iterations < 1_000 {
		iterations = 1_000
	}
	if iterations > 2_000_000 {
		iterations = 2_000_000
	}

	perfSink ^= runSequential(inputs, iterations, baselineCount)
	perfSink ^= runSequential(inputs, iterations, boundedCount)
	perfSink ^= runParallel(inputs, iterations, workers, baselineCount)
	perfSink ^= runParallel(inputs, iterations, workers, boundedCount)

	baselineSeq := median(repeats, func() time.Duration {
		begin := time.Now()
		perfSink ^= runSequential(inputs, iterations, baselineCount)
		return time.Since(begin)
	})
	boundedSeq := median(repeats, func() time.Duration {
		begin := time.Now()
		perfSink ^= runSequential(inputs, iterations, boundedCount)
		return time.Since(begin)
	})
	baselinePar := median(repeats, func() time.Duration {
		begin := time.Now()
		perfSink ^= runParallel(inputs, iterations, workers, baselineCount)
		return time.Since(begin)
	})
	boundedPar := median(repeats, func() time.Duration {
		begin := time.Now()
		perfSink ^= runParallel(inputs, iterations, workers, boundedCount)
		return time.Since(begin)
	})

	seqRatio := durationRatio(boundedSeq, baselineSeq)
	parRatio := durationRatio(boundedPar, baselinePar)
	baselineSpeedup := durationRatio(baselineSeq, baselinePar)
	boundedSpeedup := durationRatio(boundedSeq, boundedPar)
	concurrencyRatio := float64(1)
	if baselineSpeedup > 0 {
		concurrencyRatio = boundedSpeedup / baselineSpeedup
	}

	const maxTimeRatio = 1.25
	const minConcurrencyRatio = 0.75
	return performance{
		Inputs:                  len(inputs),
		Iterations:              iterations,
		ParallelWorkers:         workers,
		Repeats:                 repeats,
		BaselineSequentialMS:    milliseconds(baselineSeq),
		BoundedSequentialMS:     milliseconds(boundedSeq),
		BaselineParallelMS:      milliseconds(baselinePar),
		BoundedParallelMS:       milliseconds(boundedPar),
		SequentialTimeRatio:     seqRatio,
		ParallelTimeRatio:       parRatio,
		BaselineSpeedup:         baselineSpeedup,
		BoundedSpeedup:          boundedSpeedup,
		ConcurrencyRatio:        concurrencyRatio,
		MaxAllowedTimeRatio:     maxTimeRatio,
		MinAllowedConcurrency:   minConcurrencyRatio,
		WithinTimeBudget:        seqRatio <= maxTimeRatio && parRatio <= maxTimeRatio,
		WithinConcurrencyBudget: concurrencyRatio >= minConcurrencyRatio,
	}
}

func performanceInputs(count int) [][]byte {
	r := rand.New(rand.NewSource(0x50_ace))
	inputs := make([][]byte, count)
	for i := range inputs {
		root, err := corpus.Legal(r)
		if err != nil {
			panic(err)
		}
		data, err := boundednested.Encode(root)
		if err != nil {
			panic(err)
		}
		inputs[i] = data
	}
	return inputs
}

func boundedCount(data []byte) (uint64, error) {
	root, err := boundednested.Parse(data)
	if err != nil {
		return 0, err
	}
	return root.Count(), nil
}

func baselineCount(data []byte) (uint64, error) {
	root, err := baseline.Parse(data)
	if err != nil {
		return 0, err
	}
	return root.Count, nil
}

func runSequential(inputs [][]byte, iterations int, parse parseFunc) uint64 {
	var sink uint64
	for i := 0; i < iterations; i++ {
		value, err := parse(inputs[i%len(inputs)])
		if err != nil {
			panic(err)
		}
		sink ^= value + uint64(i)
	}
	return sink
}

func runParallel(inputs [][]byte, iterations, workers int, parse parseFunc) uint64 {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		sink uint64
	)
	for worker := 0; worker < workers; worker++ {
		start := iterations * worker / workers
		end := iterations * (worker + 1) / workers
		wg.Add(1)
		go func(start, end int) {
			defer wg.Done()
			var local uint64
			for i := start; i < end; i++ {
				value, err := parse(inputs[i%len(inputs)])
				if err != nil {
					panic(err)
				}
				local ^= value + uint64(i)
			}
			mu.Lock()
			sink ^= local
			mu.Unlock()
		}(start, end)
	}
	wg.Wait()
	return sink
}

func median(repeats int, sample func() time.Duration) time.Duration {
	values := make([]time.Duration, repeats)
	for i := range values {
		values[i] = sample()
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	return values[len(values)/2]
}

func durationRatio(numerator, denominator time.Duration) float64 {
	if denominator <= 0 {
		return 0
	}
	return float64(numerator) / float64(denominator)
}

func milliseconds(duration time.Duration) float64 {
	return float64(duration) / float64(time.Millisecond)
}
