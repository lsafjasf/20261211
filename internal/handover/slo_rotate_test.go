package handover

import (
	"fmt"
	"os"
	"sort"
	"testing"
	"time"
)

func countFDs(pid int) int {
	entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		return 0
	}
	return len(entries)
}

func processTreeFDs(root int) int {
	// One /proc scan builds the parent map; descendants are then expanded as
	// a set so each pid is visited exactly once.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return countFDs(root)
	}
	childrenOf := make(map[int][]int)
	for _, e := range entries {
		pid, err := strconvAtoi(e.Name())
		if err != nil {
			continue
		}
		ppid := readPPID(pid)
		childrenOf[ppid] = append(childrenOf[ppid], pid)
	}

	descendants := map[int]struct{}{root: {}}
	queue := []int{root}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		for _, child := range childrenOf[pid] {
			if _, seen := descendants[child]; seen {
				continue
			}
			descendants[child] = struct{}{}
			queue = append(queue, child)
		}
	}

	total := 0
	for pid := range descendants {
		total += countFDs(pid)
	}
	return total
}

func TestRotationSLOs(t *testing.T) {
	if raceEnabled {
		t.Skip("SLO measurements are invalid under the race detector's overhead")
	}
	sup, err := NewSupervisor("127.0.0.1:0", 2)
	if err != nil {
		t.Fatalf("new supervisor: %v", err)
	}
	sup.WithWorkerBinary(workerBinary)
	if err := sup.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = sup.Close() })

	stop := make(chan struct{})
	stats := startLoad(t, sup.Addr(), 64, stop)

	// Let the load ramp up fully, then sample the steady state. The median
	// (not min) is used so a transient between-requests dip cannot inflate
	// the peak/baseline ratio.
	time.Sleep(800 * time.Millisecond)
	var baselineSamples []int
	for range 10 {
		baselineSamples = append(baselineSamples, processTreeFDs(os.Getpid()))
		time.Sleep(20 * time.Millisecond)
	}
	baselineFDs := medianInt(baselineSamples)

	const rotations = 4
	reports := make([]RotationReport, 0, rotations)
	peakFDs := baselineFDs

	for i := range rotations {
		report, err := sup.Rotate()
		if err != nil {
			t.Fatalf("rotation %d: %v", i+1, err)
		}
		reports = append(reports, report)

		// Sample during the overlap/drain window where two generations coexist.
		for range 12 {
			if fd := processTreeFDs(os.Getpid()); fd > peakFDs {
				peakFDs = fd
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(150 * time.Millisecond)
	}

	close(stop)
	time.Sleep(300 * time.Millisecond) // let in-flight requests finish

	total := stats.total.Load()
	failed := stats.failed.Load()
	dups := stats.duplicates.Load()
	failRate := float64(failed) / float64(total)

	p50, p99, p999 := percentiles(stats.queueMS)

	t.Logf("requests=%d failed=%d fail_rate=%.5f%% duplicates=%d", total, failed, failRate*100, dups)
	t.Logf("queue_ms p50=%d p99=%d p99.9=%d", p50, p99, p999)
	t.Logf("fd baseline=%d peak=%d ratio=%.3f", baselineFDs, peakFDs, float64(peakFDs)/float64(baselineFDs))
	for i, r := range reports {
		t.Logf("rotation %d: gen %d -> %d switch=%dms drain=%dms total=%dms",
			i+1, r.OldGeneration, r.NewGeneration, r.SwitchMS, r.DrainMS, r.TotalMS)
	}

	if total < 20000 {
		t.Fatalf("sample too small: %d requests", total)
	}
	if failRate >= 0.001 {
		t.Fatalf("failure rate %.5f%% exceeds 0.1%% budget", failRate*100)
	}
	if dups != 0 {
		t.Fatalf("detected %d duplicated requests", dups)
	}
	for i, r := range reports {
		if r.SwitchMS > 3000 {
			t.Fatalf("rotation %d switch %dms exceeds 3000ms", i+1, r.SwitchMS)
		}
	}
	if p999 > 500 {
		t.Fatalf("p99.9 queue time %dms exceeds 500ms", p999)
	}
	if ratio := float64(peakFDs) / float64(baselineFDs); ratio > 1.20 {
		t.Fatalf("FD peak ratio %.3f exceeds 1.20 baseline", ratio)
	}
}

func percentiles(samples []int64) (p50, p99, p999 int64) {
	sorted := append([]int64(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	if len(sorted) == 0 {
		return 0, 0, 0
	}
	pick := func(p float64) int64 {
		idx := int(float64(len(sorted)-1) * p)
		return sorted[idx]
	}
	return pick(0.50), pick(0.99), pick(0.999)
}

func medianInt(samples []int) int {
	sorted := append([]int(nil), samples...)
	sort.Ints(sorted)
	if len(sorted) == 0 {
		return 0
	}
	return sorted[len(sorted)/2]
}
