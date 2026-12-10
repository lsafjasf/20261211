// Command demo builds a WAL, simulates a crash/restart, then runs isolated
// recovery while a foreground health-query load continues. It reports the
// three SLOs (success rate, p99 latency, recovery duration) and the observed
// bandwidth cap.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"logrecovery/recovery"
	"logrecovery/store"
)

func main() {
	records := flag.Int("records", 20000, "number of log records to write")
	fraction := flag.Float64("fraction", 0.30, "recovery bandwidth fraction")
	probers := flag.Int("probers", 8, "concurrent health-query goroutines")
	flag.Parse()

	dir := filepath.Join(os.TempDir(), "logrecovery-demo")
	removeIfExists(dir)

	fmt.Printf("== Writing %d durable records ==\n", *records)
	primary, err := store.Open(dir)
	must(err)
	// Sentinel health key that exists for the whole life of the store, so a
	// probe is a genuine point lookup rather than a guaranteed NotFound.
	must(primary.Put("health:sentinel", []byte("ok")))
	for i := 0; i < *records; i++ {
		must(primary.Put(fmt.Sprintf("key-%06d", i), []byte(fmt.Sprintf("value-%06d", i))))
	}
	must(primary.Close())

	// Restart: empty in-memory index over the same on-disk WAL.
	fresh, err := store.Open(dir)
	must(err)
	defer fresh.Close()

	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	var wg sync.WaitGroup
	var samples []uint64
	var sampleMu sync.Mutex
	var totalProbes, failedProbes atomic.Uint64
	var recovering atomic.Bool
	var inWindow []uint64

	fmt.Printf("== Starting %d concurrent health probers ==\n", *probers)
	for g := 0; g < *probers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			i := 0
			for ctx.Err() == nil {
				key := "health:sentinel"
				start := time.Now()
				_, err := fresh.Probe(key)
				latency := uint64(time.Since(start).Nanoseconds())
				sampleMu.Lock()
				samples = append(samples, latency)
				if recovering.Load() {
					inWindow = append(inWindow, latency)
				}
				sampleMu.Unlock()
				totalProbes.Add(1)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					failedProbes.Add(1)
				}
				i++
			}
		}(g)
	}

	cfg := recovery.DefaultConfig()
	cfg.BandwidthFraction = *fraction
	runner := recovery.NewRunner(fresh, cfg)

	fmt.Printf("== Running isolated recovery (mode=%s, cap=%.0f%%) ==\n", recovery.Mode, *fraction*100)
	recovering.Store(true)
	recStart := time.Now()
	stats, err := runner.Run(context.Background())
	recDuration := time.Since(recStart)
	recovering.Store(false)
	stop()
	wg.Wait()

	if err != nil {
		fmt.Printf("\nRECOVERY ABORTED (integrity preserved, old index retained): %v\n", err)
		os.Exit(1)
	}

	total := totalProbes.Load()
	failed := failedProbes.Load()
	successRate := 100.0
	if total > 0 {
		successRate = float64(total-failed) / float64(total) * 100
	}

	fmt.Println("\n================ SLO REPORT ================")
	fmt.Printf("Recovery mode:          %s\n", stats.Mode)
	fmt.Printf("Records recovered:      %d (index size %d)\n", stats.RecordsRecovered, fresh.Snapshot().Len())
	fmt.Printf("Torn bytes surfaced:    %d\n", stats.TornBytes)
	fmt.Printf("Frames rejected:        %d\n", stats.FramesRejected)
	fmt.Printf("Recovery duration:      %s  (SLO <= 30s)\n", recDuration.Round(time.Microsecond))
	fmt.Printf("Baseline throughput:    %.2f MB/s\n", stats.BaselineBPS/1e6)
	fmt.Printf("Capped throughput:      %.2f MB/s (%.0f%% of baseline)\n",
		stats.CappedBPS/1e6, *fraction*100)
	fmt.Printf("Health probes:          %d total, %d failed\n", total, failed)
	fmt.Printf("Success rate:           %.4f%%  (SLO >= 99.9%%)\n", successRate)
	if len(samples) > 0 {
		sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
		fmt.Printf("Latency p50 (all):      %s\n", ns(samples[len(samples)/2]))
		fmt.Printf("Latency p99 (all):      %s\n", ns(percentile(samples, 0.99)))
		fmt.Printf("Latency max (all):      %s\n", ns(samples[len(samples)-1]))
	}
	if len(inWindow) > 0 {
		sort.Slice(inWindow, func(i, j int) bool { return inWindow[i] < inWindow[j] })
		fmt.Printf("Probes during recovery: %d\n", len(inWindow))
		fmt.Printf("Latency p99 (recovery): %s  (SLO <= 200ms)\n", ns(percentile(inWindow, 0.99)))
	}

	verifyIntegrity(fresh, *records)

	pass := successRate >= 99.9 &&
		recDuration <= 30*time.Second &&
		(len(inWindow) == 0 || percentile(inWindow, 0.99) <= uint64(200*time.Millisecond))
	if pass {
		fmt.Println("\nRESULT: ALL SLOs PASS")
	} else {
		fmt.Println("\nRESULT: SLO BREACH")
		os.Exit(2)
	}
}

func verifyIntegrity(st *store.Store, n int) {
	missing, corrupted := 0, 0
	for i := 0; i < n; i++ {
		rec, err := st.Get(fmt.Sprintf("key-%06d", i))
		if err != nil {
			missing++
			continue
		}
		if string(rec.Value) != fmt.Sprintf("value-%06d", i) || !rec.Committed {
			corrupted++
		}
	}
	fmt.Printf("Integrity check:        %d verified, %d missing, %d corrupted\n",
		n-missing-corrupted, missing, corrupted)
	if missing > 0 || corrupted > 0 {
		fmt.Println("RESULT: INTEGRITY FAILURE")
		os.Exit(3)
	}
}

func percentile(sorted []uint64, p float64) uint64 {
	idx := int(float64(len(sorted)) * p)
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func ns(v uint64) time.Duration { return time.Duration(v) }

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func removeIfExists(dir string) {
	if _, err := os.Stat(dir); err == nil {
		_ = os.RemoveAll(dir)
	}
}
