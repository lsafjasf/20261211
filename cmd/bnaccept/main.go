package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

type report struct {
	UID         string          `json:"uid"`
	GeneratedAt string          `json:"generated_at"`
	GoVersion   string          `json:"go_version"`
	Format      string          `json:"format"`
	Limits      limitsReport    `json:"limits"`
	Legal       legalReport     `json:"legal_arrays"`
	Malformed   malformedReport `json:"malformed_inputs"`
	OOB         oobReport       `json:"out_of_bounds_access"`
	Memory      memoryReport    `json:"memory"`
	Performance performance     `json:"performance"`
	Allocation  allocation      `json:"hostile_allocation"`
	Gates       map[string]bool `json:"gates"`
	AllPassed   bool            `json:"all_passed"`
}

type limitsReport struct {
	MaxInputBytes  uint64 `json:"max_input_bytes"`
	MaxMemoryBytes uint64 `json:"max_memory_bytes"`
	MaxDepth       uint32 `json:"max_depth"`
	MaxNodes       uint64 `json:"max_nodes"`
	MaxChildren    uint64 `json:"max_children"`
	MaxElements    uint64 `json:"max_elements"`
	MaxLeafBytes   uint64 `json:"max_leaf_bytes"`
	HardLimitBytes uint64 `json:"hard_memory_limit_bytes"`
}

type legalReport struct {
	Samples            int     `json:"samples"`
	Parsed             int     `json:"parsed"`
	SuccessRate        float64 `json:"success_rate"`
	ChecksumMismatches int     `json:"checksum_mismatches"`
	ParseErrors        int     `json:"parse_errors"`
	MaxObservedDepth   int     `json:"max_observed_depth"`
}

type malformedReport struct {
	Samples          int            `json:"samples"`
	Rejected         int            `json:"rejected"`
	Accepted         int            `json:"accepted"`
	Panics           int            `json:"panics"`
	FamilyCounts     map[string]int `json:"family_counts"`
	ObservedCodes    map[string]int `json:"observed_codes"`
	UnexpectedAccept int            `json:"unexpected_accepts"`
}

type oobReport struct {
	Attempts   int `json:"attempts"`
	Violations int `json:"violations"`
}

type memoryReport struct {
	PeakRSSBytes uint64  `json:"peak_rss_bytes"`
	PeakRSSMiB   float64 `json:"peak_rss_mib"`
	LimitBytes   uint64  `json:"limit_bytes"`
	WithinLimit  bool    `json:"within_limit"`
	Source       string  `json:"source"`
}

type performance struct {
	Inputs                  int     `json:"inputs"`
	Iterations              int     `json:"iterations_per_measurement"`
	ParallelWorkers         int     `json:"parallel_workers"`
	Repeats                 int     `json:"repeats"`
	BaselineSequentialMS    float64 `json:"baseline_sequential_ms_median"`
	BoundedSequentialMS     float64 `json:"bounded_sequential_ms_median"`
	BaselineParallelMS      float64 `json:"baseline_parallel_ms_median"`
	BoundedParallelMS       float64 `json:"bounded_parallel_ms_median"`
	SequentialTimeRatio     float64 `json:"sequential_time_ratio"`
	ParallelTimeRatio       float64 `json:"parallel_time_ratio"`
	BaselineSpeedup         float64 `json:"baseline_parallel_speedup"`
	BoundedSpeedup          float64 `json:"bounded_parallel_speedup"`
	ConcurrencyRatio        float64 `json:"concurrency_ratio"`
	MaxAllowedTimeRatio     float64 `json:"max_allowed_time_ratio"`
	MinAllowedConcurrency   float64 `json:"min_allowed_concurrency_ratio"`
	WithinTimeBudget        bool    `json:"within_time_budget"`
	WithinConcurrencyBudget bool    `json:"within_concurrency_budget"`
}

type allocation struct {
	HostileParses  int     `json:"hostile_parses"`
	AllocsPerParse float64 `json:"allocs_per_parse"`
	MaxAllowed     float64 `json:"max_allowed_allocs_per_parse"`
	Bounded        bool    `json:"bounded"`
}

func main() {
	var (
		legalSamples = flag.Int("legal", 100_000, "legal arrays to round-trip")
		hostileCount = flag.Int("hostile", 100_000, "malformed inputs to reject")
		repeats      = flag.Int("repeats", 3, "performance measurement repeats")
		targetMS     = flag.Int("target-ms", 60, "target duration per timing sample")
		output       = flag.String("output", "artifacts/acceptance-report.json", "report path")
		uid          = flag.String("uid", "4-0050", "task UID")
	)
	flag.Parse()

	start := time.Now()
	rep := run(*legalSamples, *hostileCount, *repeats, *targetMS)
	rep.UID = *uid
	rep.GeneratedAt = time.Now().UTC().Format(time.RFC3339Nano)
	rep.GoVersion = runtime.Version()
	rep.Format = "BNA1: magic + width:u8 + count:u64be + recursive payload"
	limits := defaultLimits()
	rep.Limits = limitsReport{
		MaxInputBytes:  limits.MaxInputBytes,
		MaxMemoryBytes: limits.MaxMemoryBytes,
		MaxDepth:       limits.MaxDepth,
		MaxNodes:       limits.MaxNodes,
		MaxChildren:    limits.MaxChildren,
		MaxElements:    limits.MaxElements,
		MaxLeafBytes:   limits.MaxLeafBytes,
		HardLimitBytes: hardMemoryLimit(),
	}

	rep.AllPassed = true
	for _, passed := range rep.Gates {
		if !passed {
			rep.AllPassed = false
		}
	}
	if err := writeReport(*output, rep); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("acceptance: all_passed=%v elapsed=%s report=%s\n",
		rep.AllPassed, time.Since(start).Round(time.Millisecond), *output)
	if !rep.AllPassed {
		os.Exit(1)
	}
}

func writeReport(path string, rep report) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}

func peakRSS() (uint64, error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, err
	}
	return uint64(usage.Maxrss) * 1024, nil
}
