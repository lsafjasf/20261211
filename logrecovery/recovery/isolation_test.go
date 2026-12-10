package recovery

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"logrecovery/store"
)

// TestRecoveryDoesNotBlockHealthProbes runs concurrent foreground health
// queries for the entire recovery window and asserts that every probe is
// served (NotFound is a valid, fast answer while the index is empty) and
// that latency stays far inside the 200 ms p99 budget.
func TestRecoveryDoesNotBlockHealthProbes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const n = 5000
	for i := 0; i < n; i++ {
		if err := st.Put(keyFor(i), []byte(valFor(i))); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	fresh, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	var faults atomic.Uint64
	var maxLatency atomic.Int64

	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			i := 0
			for ctx.Err() == nil {
				start := time.Now()
				_, err := fresh.Probe(keyFor(i % n))
				elapsed := time.Since(start).Nanoseconds()
				for {
					cur := maxLatency.Load()
					if elapsed <= cur || maxLatency.CompareAndSwap(cur, elapsed) {
						break
					}
				}
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					faults.Add(1)
				}
				i++
			}
		}()
	}

	runner := NewRunner(fresh, Config{BandwidthFraction: 0.3, Deadline: 30 * time.Second, ReadQuantum: 4096})
	stats, err := runner.Run(context.Background())
	cancel()
	wg.Wait()
	if err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if !stats.Completed || stats.RecordsRecovered != n {
		t.Fatalf("bad stats: %+v", stats)
	}
	if faults.Load() != 0 {
		t.Fatalf("foreground faults during recovery: %d", faults.Load())
	}
	if got := time.Duration(maxLatency.Load()); got > 50*time.Millisecond {
		t.Fatalf("max probe latency %s exceeded 50ms guard", got)
	}
	// After publication every key must be readable.
	for i := 0; i < n; i++ {
		if _, err := fresh.Get(keyFor(i)); err != nil {
			t.Fatalf("post-recovery lookup %d: %v", i, err)
		}
	}
}

// TestRecoveryDeadlineAborts verifies the deadline guard fires without
// publishing a partial index when the budget is exhausted.
func TestRecoveryDeadlineAborts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	st := buildWAL(t, dir, 100)
	st.Close()

	fresh, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// An impossible deadline forces context cancellation mid-scan.
	runner := NewRunner(fresh, Config{BandwidthFraction: 0.3, Deadline: time.Nanosecond, ReadQuantum: 4096})
	_, err = runner.Run(context.Background())
	if err == nil {
		t.Fatal("expected deadline abort")
	}
	if fresh.Snapshot().Len() != 0 {
		t.Fatalf("partial index published after abort: %d", fresh.Snapshot().Len())
	}
}
