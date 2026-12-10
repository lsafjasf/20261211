package engine

import (
	"fmt"
	"sort"
)

// SLO thresholds from the requirements.
const (
	SLOPointP99Ms       = 80.0  // random point query p99 <= 80 ms
	SLOScanThroughput   = 0.95  // >= 95% of baseline scan throughput
	SLOCacheBytes       = 512 << 20 // cache memory <= 512 MB
	SLOCompressDrop     = 0.15  // compression throughput may drop <= 15%
	SLOFalsePrefetchMax = 0.05  // false prefetch rate <= 5%
)

// WorkloadResult captures one run's metrics.
type WorkloadResult struct {
	Name            string
	Queries         int
	P50Ms           float64
	P99Ms           float64
	ThroughputQPS   float64 // queries per simulated second
	CachePeakBytes  int64
	FalsePrefRate   float64
	CompressMBps    float64 // real wall-clock compression throughput
	FinalShape      Shape
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(p * float64(len(sorted)-1))
	return sorted[idx]
}

func runWorkload(name string, e *Engine, keys []uint64) WorkloadResult {
	lats := make([]float64, 0, len(keys))
	for _, k := range keys {
		lats = append(lats, e.Read(k))
	}
	e.Finish()

	sort.Float64s(lats)
	simSec := e.SimTimeMs() / 1000.0
	var qps float64
	if simSec > 0 {
		qps = float64(len(keys)) / simSec
	}
	// Compression throughput: compressed bytes per second of real codec
	// CPU time (compaction + read-path decompression). This isolates the
	// overhead prefetch injects into the compression path, independent
	// of machine load elsewhere in the benchmark.
	var mbps float64
	if codecMs := e.Store().CodecWallMs(); codecMs > 0 {
		mbps = float64(e.Store().CompressBytes) / (1024 * 1024) / (codecMs / 1000.0)
	}
	return WorkloadResult{
		Name:           name,
		Queries:        len(keys),
		P50Ms:          percentile(lats, 0.50),
		P99Ms:          percentile(lats, 0.99),
		ThroughputQPS:  qps,
		CachePeakBytes: e.Cache().PeakBytes(),
		FalsePrefRate:  e.Cache().FalsePrefetchRate(),
		CompressMBps:   mbps,
		FinalShape:     e.Shape(),
	}
}

// RandomPointKeys builds n uniformly random keys (deterministic seed).
func RandomPointKeys(n int, numBlocks, recordsPerBlk int, seed uint64) []uint64 {
	keys := make([]uint64, n)
	x := seed
	space := uint64(numBlocks * recordsPerBlk)
	for i := range keys {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		keys[i] = x % space
	}
	return keys
}

// SequentialKeys builds keys 0..n-1 (a full forward scan).
func SequentialKeys(n int) []uint64 {
	keys := make([]uint64, n)
	for i := range keys {
		keys[i] = uint64(i)
	}
	return keys
}

// MixedKeys interleaves sequential runs with random jumps.
func MixedKeys(n int, numBlocks, recordsPerBlk int, seed uint64) []uint64 {
	keys := make([]uint64, 0, n)
	x := seed
	space := uint64(numBlocks * recordsPerBlk)
	var cur uint64
	for len(keys) < n {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		if x%2 == 0 { // sequential run of 8
			cur = (x / 2) % space
			for i := 0; i < 8 && len(keys) < n; i++ {
				keys = append(keys, cur%space)
				cur++
			}
		} else { // random point
			keys = append(keys, (x / 2) % space)
		}
	}
	return keys
}

// RunBenchmark executes all workloads under the given policy and returns
// per-workload results. Baseline (PolicyOff) numbers are taken separately
// by the caller for ratio-based SLOs.
func RunBenchmark(cfg Config) (point, scan, mixed WorkloadResult) {
	// 1. Random point queries.
	e1 := NewEngine(cfg)
	point = runWorkload("random-point", e1,
		RandomPointKeys(20000, cfg.NumBlocks, cfg.RecordsPerBlk, 42))

	// 2. Full sequential scan.
	e2 := NewEngine(cfg)
	scan = runWorkload("sequential-scan", e2,
		SequentialKeys(cfg.NumBlocks*cfg.RecordsPerBlk))

	// 3. Mixed shape-shifting workload.
	e3 := NewEngine(cfg)
	mixed = runWorkload("mixed", e3,
		MixedKeys(30000, cfg.NumBlocks, cfg.RecordsPerBlk, 7))
	return
}

// CheckSLOs compares adaptive results against baseline and prints a report.
// It returns true when every SLO holds.
func CheckSLOs(base, adapt struct{ Point, Scan, Mixed WorkloadResult }) bool {
	ok := true
	check := func(name string, pass bool, detail string) {
		mark := "PASS"
		if !pass {
			mark = "FAIL"
			ok = false
		}
		fmt.Printf("  [%s] %-28s %s\n", mark, name, detail)
	}

	fmt.Println("SLO report (adaptive vs baseline):")
	check("point p99 <= 80ms",
		adapt.Point.P99Ms <= SLOPointP99Ms,
		fmt.Sprintf("p99=%.2fms (baseline %.2fms)", adapt.Point.P99Ms, base.Point.P99Ms))

	scanRatio := adapt.Scan.ThroughputQPS / base.Scan.ThroughputQPS
	check("scan throughput >= 95% baseline",
		scanRatio >= SLOScanThroughput,
		fmt.Sprintf("ratio=%.1f%% (%.0f vs %.0f qps)", scanRatio*100,
			adapt.Scan.ThroughputQPS, base.Scan.ThroughputQPS))

	check("cache peak <= 512MB",
		adapt.Point.CachePeakBytes <= SLOCacheBytes &&
			adapt.Scan.CachePeakBytes <= SLOCacheBytes &&
			adapt.Mixed.CachePeakBytes <= SLOCacheBytes,
		fmt.Sprintf("peak=%.1fMB",
			float64(max3(adapt.Point.CachePeakBytes, adapt.Scan.CachePeakBytes,
				adapt.Mixed.CachePeakBytes))/(1024*1024)))

	compDrop := 1 - adapt.Scan.CompressMBps/base.Scan.CompressMBps
	check("compression drop <= 15%",
		compDrop <= SLOCompressDrop,
		fmt.Sprintf("drop=%.1f%% (%.1f vs %.1f MB/s)", compDrop*100,
			adapt.Scan.CompressMBps, base.Scan.CompressMBps))

	worstFalse := maxf(adapt.Point.FalsePrefRate,
		maxf(adapt.Scan.FalsePrefRate, adapt.Mixed.FalsePrefRate))
	check("false prefetch <= 5%",
		worstFalse <= SLOFalsePrefetchMax,
		fmt.Sprintf("worst=%.2f%% (point %.2f%%, scan %.2f%%, mixed %.2f%%)",
			worstFalse*100, adapt.Point.FalsePrefRate*100,
			adapt.Scan.FalsePrefRate*100, adapt.Mixed.FalsePrefRate*100))
	return ok
}

func max3(a, b, c int64) int64 {
	m := a
	if b > m {
		m = b
	}
	if c > m {
		m = c
	}
	return m
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
