package rollout

import (
	"sort"
	"sync/atomic"
	"time"
)

const latencySlots = 8192

type latencySnapshot struct {
	Count int
	P50   time.Duration
	P99   time.Duration
}

type latencyRing struct {
	slots  []atomic.Int64
	writes atomic.Uint64
}

func newLatencyRing() *latencyRing {
	return &latencyRing{slots: make([]atomic.Int64, latencySlots)}
}

func (r *latencyRing) record(d time.Duration) {
	if d <= 0 {
		d = time.Nanosecond
	}
	n := r.writes.Add(1)
	r.slots[(n-1)%uint64(len(r.slots))].Store(int64(d))
}

func (r *latencyRing) reset() {
	r.writes.Store(0)
	for i := range r.slots {
		r.slots[i].Store(0)
	}
}

func (r *latencyRing) snapshot() latencySnapshot {
	samples := make([]int64, 0, len(r.slots))
	for i := range r.slots {
		if value := r.slots[i].Load(); value > 0 {
			samples = append(samples, value)
		}
	}
	if len(samples) == 0 {
		return latencySnapshot{}
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	return latencySnapshot{
		Count: len(samples),
		P50:   percentile(samples, 50),
		P99:   percentile(samples, 99),
	}
}

func percentile(sorted []int64, p int) time.Duration {
	idx := (p*len(sorted)+99)/100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return time.Duration(sorted[idx])
}
