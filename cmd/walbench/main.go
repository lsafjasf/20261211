package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func main() {
	cfg := benchmarkConfig{}
	modes := flag.String("modes", "fifo,fair", "comma-separated scheduler modes to run")
	flag.StringVar(&cfg.Dir, "dir", ".walbench-data", "directory for benchmark WAL segments")
	flag.StringVar(&cfg.ReportPath, "report", "artifacts/wal-slo-report.json", "JSON report path; empty disables report")
	flag.DurationVar(&cfg.Duration, "duration", 2*time.Second, "nominal steady-state window used to derive request counts")
	flag.IntVar(&cfg.SmallWriters, "small-writers", 16, "number of small 4KiB writers")
	flag.IntVar(&cfg.SmallKB, "small-kb", 4, "small request size in KiB")
	flag.DurationVar(&cfg.SmallInterval, "small-interval", 5*time.Millisecond, "pacing interval for each small writer")
	flag.IntVar(&cfg.BigWriters, "big-writers", 2, "number of large 512KiB writers")
	flag.IntVar(&cfg.BigKB, "big-kb", 512, "large request size in KiB")
	flag.DurationVar(&cfg.BigInterval, "big-interval", 25*time.Millisecond, "pacing interval for each large writer")
	flag.IntVar(&cfg.ChunkBytes, "chunk-bytes", 32*1024, "maximum payload bytes per WAL chunk")
	flag.IntVar(&cfg.CPULimit, "cpu-limit", 2, "runtime.GOMAXPROCS cap for the benchmark process")
	flag.BoolVar(&cfg.Sync, "sync", true, "enable fsync group commits; use -sync=false for scheduler-only measurement")
	flag.BoolVar(&cfg.KeepData, "keep-data", false, "keep benchmark WAL directories after the run")
	flag.Parse()

	runtime.GOMAXPROCS(cfg.CPULimit)
	smallRequests := maxInt(1, int(cfg.Duration/cfg.SmallInterval))
	bigRequests := maxInt(1, int(cfg.Duration/cfg.BigInterval))
	fmt.Printf("workload: %d small writers x %dKiB @ %s (%d requests/writer), %d large writers x %dKiB @ %s (%d requests/writer), chunk=%dKiB, sync=%v, duration=%s\n",
		cfg.SmallWriters, cfg.SmallKB, cfg.SmallInterval, smallRequests,
		cfg.BigWriters, cfg.BigKB, cfg.BigInterval, bigRequests,
		cfg.ChunkBytes/1024, cfg.Sync, cfg.Duration)

	report := &fullReport{
		Task:      "wal-fair-mixed-write-slo",
		Generated: time.Now().UTC(),
		Workload: map[string]any{
			"duration":                  cfg.Duration.String(),
			"small_writers":             cfg.SmallWriters,
			"small_kib":                 cfg.SmallKB,
			"small_interval":            cfg.SmallInterval.String(),
			"small_requests_per_writer": smallRequests,
			"big_writers":               cfg.BigWriters,
			"big_kib":                   cfg.BigKB,
			"big_interval":              cfg.BigInterval.String(),
			"big_requests_per_writer":   bigRequests,
			"chunk_bytes":               cfg.ChunkBytes,
			"sync":                      cfg.Sync,
			"cpu_limit_gomaxprocs":      cfg.CPULimit,
		},
		Environment: map[string]any{
			"go":         runtime.Version(),
			"os":         runtime.GOOS,
			"arch":       runtime.GOARCH,
			"cpus":       runtime.NumCPU(),
			"gomaxprocs": runtime.GOMAXPROCS(0),
		},
	}

	var baseline, fair *modeReport
	for _, name := range strings.Split(*modes, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		modeReport, err := runMode(name, cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mode %q failed: %v\n", name, err)
			os.Exit(1)
		}
		printMode(modeReport)
		switch name {
		case "fifo":
			baseline = modeReport
			report.Baseline = modeReport
		case "fair":
			fair = modeReport
			report.Fair = modeReport
		}
	}

	if fair == nil {
		fmt.Fprintln(os.Stderr, "fair mode is required for SLO verdict")
		os.Exit(1)
	}

	slo := evaluateSLO(baseline, fair, cfg)
	report.SLO = slo
	printVerdict(slo)

	if cfg.ReportPath != "" {
		if err := writeJSONReport(cfg.ReportPath, report); err != nil {
			fmt.Fprintf(os.Stderr, "write report: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("report: %s\n", cfg.ReportPath)
	}
	if !slo.Passed {
		os.Exit(1)
	}
}

func printMode(report *modeReport) {
	fmt.Printf("\n[%s] requests=%d completed=%d errors=%d throughput=%.1f MiB/s elapsed=%.2fs\n",
		report.Mode, report.Requests, report.Completed, report.Errors,
		report.ThroughputMiBPerSec, report.ElapsedSeconds)
	fmt.Printf("[%s] maxWait=%.3fms smallP50=%.3fms smallP95=%.3fms smallP99=%.3fms cpuAvg=%.2f cores cpuPeak=%.2f cores recovered=%d\n",
		report.Mode, report.MaxWaitMS, report.SmallP50MS, report.SmallP95MS, report.SmallP99MS,
		report.CPUAvgCores, report.CPUPeakSampleCores, report.RecoveredRecords)

	minCompleted := report.Writers[0].Completed
	maxWriterP99 := 0.0
	for _, writer := range report.Writers {
		if writer.Completed < minCompleted {
			minCompleted = writer.Completed
		}
		if writer.P99WaitMS > maxWriterP99 {
			maxWriterP99 = writer.P99WaitMS
		}
	}
	fmt.Printf("[%s] writers=%d minCompletedPerWriter=%d maxWriterP99=%.3fms\n",
		report.Mode, len(report.Writers), minCompleted, maxWriterP99)
}

func evaluateSLO(baseline, fair *modeReport, cfg benchmarkConfig) *sloReport {
	result := &sloReport{
		MaxWaitSeconds:      fair.MaxWaitMS / 1000,
		SmallP99MS:          fair.SmallP99MS,
		CPUPeakCores:        fair.CPUPeakSampleCores,
		AllWritersCompleted: fair.Errors == 0,
		RecoveryMatches:     fair.RecoveredRecords == fair.Completed && fair.RecoverError == "",
	}

	allWriters := len(fair.Writers) == cfg.SmallWriters+cfg.BigWriters
	for _, writer := range fair.Writers {
		if writer.Errors != 0 || writer.Completed != writer.Requests {
			result.AllWritersCompleted = false
		}
	}

	checks := []sloCheck{
		{
			Name: "any_writer_wait_at_most_2s", Observed: result.MaxWaitSeconds, Threshold: 2,
			Passed: result.MaxWaitSeconds <= 2,
			Detail: fmt.Sprintf("max Append wait across all writers = %.3f ms", fair.MaxWaitMS),
		},
		{
			Name: "small_request_p99_at_most_80ms", Observed: result.SmallP99MS, Threshold: 80,
			Passed: result.SmallP99MS <= 80,
			Detail: fmt.Sprintf("small 4KiB p99 = %.3f ms", fair.SmallP99MS),
		},
		{
			Name: "cpu_peak_at_most_2_cores", Observed: result.CPUPeakCores, Threshold: 2,
			Passed: result.CPUPeakCores <= 2.0+1e-6,
			Detail: fmt.Sprintf("25ms /proc/self/stat sample peak = %.3f cores; GOMAXPROCS=%d", fair.CPUPeakSampleCores, cfg.CPULimit),
		},
		{
			Name: "all_writers_complete_without_starvation", Observed: float64(fair.Completed), Threshold: float64(fair.Requests),
			Passed: result.AllWritersCompleted && allWriters,
			Detail: fmt.Sprintf("%d/%d requests completed across %d writers", fair.Completed, fair.Requests, len(fair.Writers)),
		},
		{
			Name: "wal_recovery_record_count_matches", Observed: float64(fair.RecoveredRecords), Threshold: float64(fair.Completed),
			Passed: result.RecoveryMatches,
			Detail: fmt.Sprintf("recovered=%d completed=%d error=%q", fair.RecoveredRecords, fair.Completed, fair.RecoverError),
		},
	}

	if baseline != nil && baseline.ThroughputMiBPerSec > 0 {
		ratio := fair.ThroughputMiBPerSec / baseline.ThroughputMiBPerSec
		result.ThroughputRatio = ratio
		checks = append(checks, sloCheck{
			Name:     "fair_throughput_at_least_85_percent_of_fifo_baseline",
			Observed: ratio, Threshold: 0.85, Passed: ratio >= 0.85,
			Detail: fmt.Sprintf("fair=%.1f MiB/s fifo=%.1f MiB/s ratio=%.1f%%",
				fair.ThroughputMiBPerSec, baseline.ThroughputMiBPerSec, ratio*100),
		})
	}

	result.Checks = checks
	result.Passed = true
	for _, check := range checks {
		if !check.Passed {
			result.Passed = false
		}
	}
	return result
}

func printVerdict(slo *sloReport) {
	fmt.Println("\n=== SLO verdict (fair mode) ===")
	for _, check := range slo.Checks {
		status := "PASS"
		if !check.Passed {
			status = "FAIL"
		}
		fmt.Printf("[%s] %s: observed=%.6g threshold=%.6g (%s)\n",
			status, check.Name, check.Observed, check.Threshold, check.Detail)
	}
	if slo.Passed {
		fmt.Println("OVERALL: PASS")
	} else {
		fmt.Println("OVERALL: FAIL")
	}
}

func writeJSONReport(path string, report *fullReport) error {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
