package sls

import (
	"os"
	"sort"
	"testing"
	"time"
)

func TestThroughputBudget(t *testing.T) {
	if os.Getenv("SLS_PERF") == "" {
		t.Skip("set SLS_PERF=1 to run the throughput budget test")
	}
	data := makeBenchStream(1000, 32, 64)
	const iters = 300
	const rounds = 5
	runBaseline := func() time.Duration {
		start := time.Now()
		for i := 0; i < iters; i++ {
			salt := byte(i)
			if err := baselineEvents(data, func(e Event) error {
				if e.Type == EventItem && len(e.Item) > 0 {
					benchSinkByte ^= e.Item[int(salt)%len(e.Item)]
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		return time.Since(start)
	}
	dec := NewDecoder(func(e Event) error {
		if e.Type == EventItem && len(e.Item) > 0 {
			benchSinkByte ^= e.Item[int(saltGlobal)%len(e.Item)]
		}
		return nil
	}, Limits{})
	runIncremental := func() time.Duration {
		start := time.Now()
		for i := 0; i < iters; i++ {
			saltGlobal = byte(i)
			dec.Reset()
			for off := 0; off < len(data); off += 64 << 10 {
				end := off + 64<<10
				if end > len(data) {
					end = len(data)
				}
				if err := dec.Feed(data[off:end]); err != nil {
					t.Fatal(err)
				}
			}
			if err := dec.Finish(); err != nil {
				t.Fatal(err)
			}
		}
		return time.Since(start)
	}
	runBaseline()
	runIncremental()
	ratios := make([]float64, 0, rounds)
	for r := 0; r < rounds; r++ {
		base := runBaseline()
		inc := runIncremental()
		ratios = append(ratios, base.Seconds()/inc.Seconds())
	}
	sort.Float64s(ratios)
	ratio := ratios[len(ratios)/2]
	t.Logf("throughput ratio median: %.4f", ratio)
	if ratio < 0.90 {
		t.Fatalf("incremental throughput is %.2f%% of baseline, budget is 90%%", ratio*100)
	}
}

var saltGlobal byte
