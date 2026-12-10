package seqalloc

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestLatencyBudget(t *testing.T) {
	delay := func(Op) time.Duration { return 500 * time.Microsecond }
	a := NewMemoryReplica(ReplicaOptions{Initial: initialSnapshot(), Delay: delay})
	b := NewMemoryReplica(ReplicaOptions{Initial: initialSnapshot(), Delay: delay})
	alloc, err := New(a, b, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer alloc.Close()

	const samples = 40
	var maxWait time.Duration
	for i := 0; i < samples; i++ {
		start := time.Now()
		allocOne(t, alloc, fmt.Sprintf("latency-%d", i))
		if wait := time.Since(start); wait > maxWait {
			maxWait = wait
		}
	}
	if maxWait > MaxExtraWait {
		t.Fatalf("allocation wait %v exceeds 20ms budget", maxWait)
	}
}

func TestThroughputBudget(t *testing.T) {
	const requests = 1024
	const replicaDelay = 200 * time.Microsecond
	delay := func(Op) time.Duration { return replicaDelay }

	baseline := timeDirectAllocations(t, requests, delay)
	dual := timeDualAllocations(t, requests, delay)
	ratio := float64(requests) / dual.Seconds() / (float64(requests) / baseline.Seconds())
	if ratio < 0.80 {
		t.Fatalf("throughput ratio %.3f is below 0.80 (baseline=%v dual=%v)", ratio, baseline, dual)
	}
	t.Logf("throughput ratio=%.2f baseline=%v dual=%v", ratio, baseline, dual)
}

func timeDirectAllocations(t *testing.T, n int, delay func(Op) time.Duration) time.Duration {
	t.Helper()
	r := NewMemoryReplica(ReplicaOptions{Initial: initialSnapshot(), Delay: delay})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	current := initialSnapshot()
	start := time.Now()
	for i := 0; i < n; i++ {
		id := uint64(i + 1)
		proposal := current
		proposal.Next++
		proposal.Revision++
		if err := r.Prepare(ctx, id, current.Revision, proposal); err != nil {
			t.Fatal(err)
		}
		if err := r.Commit(ctx, id); err != nil {
			t.Fatal(err)
		}
		current = proposal
	}
	return time.Since(start)
}

func timeDualAllocations(t *testing.T, n int, delay func(Op) time.Duration) time.Duration {
	t.Helper()
	a := NewMemoryReplica(ReplicaOptions{Initial: initialSnapshot(), Delay: delay})
	b := NewMemoryReplica(ReplicaOptions{Initial: initialSnapshot(), Delay: delay})
	alloc, err := New(a, b, Options{MaxBatch: 512, BatchDelay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer alloc.Close()

	const workers = 32
	var wg sync.WaitGroup
	errs := make(chan error, n)
	start := time.Now()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := worker; i < n; i += workers {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				_, err := alloc.Allocate(ctx, fmt.Sprintf("perf-%d", i))
				cancel()
				if err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(start)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	return elapsed
}
