package memtable

import (
	"bytes"
	"fmt"
	"sort"
	"testing"
	"time"
)

func TestThousandRotationsDoNotAmplifyPauses(t *testing.T) {
	opts := testOptions(t)
	opts.MemtableBytes = 4 << 20
	opts.MaxInMemoryBytes = 128 << 20
	opts.WALSegmentBytes = 16 << 20
	e, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	value := bytes.Repeat([]byte("r"), 256)
	latencies := make([]time.Duration, 0, 1000)
	for generation := 0; generation < 1000; generation++ {
		for i := 0; i < 32; i++ {
			key := fmt.Sprintf("g-%04d-k-%02d", generation, i)
			if _, err := e.Put([]byte(key), value); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		if _, err := e.Rotate(); err != nil {
			t.Fatal(err)
		}
		latencies = append(latencies, time.Since(start))
	}
	stats := e.Stats()
	if stats.Rotations != 1000 {
		t.Fatalf("rotations=%d", stats.Rotations)
	}

	first := append([]time.Duration(nil), latencies[:100]...)
	last := append([]time.Duration(nil), latencies[900:]...)
	sort.Slice(first, func(i, j int) bool { return first[i] < first[j] })
	sort.Slice(last, func(i, j int) bool { return last[i] < last[j] })
	p95First := first[94]
	p95Last := last[94]
	if p95Last > 5*p95First+2*time.Millisecond {
		t.Fatalf("rotation pause amplified: first p95=%s last p95=%s", p95First, p95Last)
	}
	if p95Last > 50*time.Millisecond {
		t.Fatalf("rotation p95 too high: %s", p95Last)
	}
}
