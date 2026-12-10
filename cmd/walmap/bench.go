package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"runtime/debug"
	"syscall"
	"time"

	"walmap/internal/corruptmap"
	"walmap/internal/model"
)

type benchResult struct {
	ReportMillis       float64 `json:"report_ms"`
	Exact              bool    `json:"exact"`
	UnknownBytes       int64   `json:"unknown_bytes"`
	MaxRSSMiB          int64   `json:"max_rss_mib"`
	BaselineBytes      int64   `json:"baseline_bytes"`
	MappedBytes        int64   `json:"mapped_bytes"`
	BaselineMiBPerSec  float64 `json:"baseline_mib_per_sec"`
	MappedMiBPerSec    float64 `json:"mapped_mib_per_sec"`
	ThroughputRetained float64 `json:"throughput_retained"`
	Pass               bool    `json:"pass"`
}

func runBench(args []string) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	dir := fs.String("dir", "./wal", "WAL directory")
	deadline := fs.Duration("deadline", 5*time.Second, "report deadline")
	memoryMB := fs.Int64("memory", 256, "memory budget in MiB")
	repeats := fs.Int("repeats", 3, "replay repetitions")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *repeats < 1 {
		*repeats = 1
	}
	if *memoryMB > 0 {
		debug.SetMemoryLimit(*memoryMB << 20)
	}
	ctx := context.Background()
	started := time.Now()
	report, err := corruptmap.Scan(ctx, *dir, corruptmap.Options{})
	if err != nil {
		return err
	}
	if err := model.WriteReport(io.Discard, report); err != nil {
		return err
	}
	reportElapsed := time.Since(started)

	var base, mapped corruptmap.ReplayResult
	for i := 0; i < *repeats; i++ {
		run, err := corruptmap.ReplayBaseline(ctx, *dir, report, io.Discard)
		if err != nil {
			return err
		}
		if run.BytesPerSecond() > base.BytesPerSecond() {
			base = run
		}
		run, err = corruptmap.ReplayMapped(ctx, *dir, report, io.Discard)
		if err != nil {
			return err
		}
		if run.BytesPerSecond() > mapped.BytesPerSecond() {
			mapped = run
		}
	}
	retained := corruptmap.ThroughputRetention(base, mapped)
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	maxRSS := usage.Maxrss / 1024
	result := benchResult{
		ReportMillis:       float64(reportElapsed.Nanoseconds()) / 1e6,
		Exact:              report.Summary.Exact,
		UnknownBytes:       report.Summary.UnattributedBytes,
		MaxRSSMiB:          maxRSS,
		BaselineBytes:      base.Bytes,
		MappedBytes:        mapped.Bytes,
		BaselineMiBPerSec:  base.BytesPerSecond() / (1 << 20),
		MappedMiBPerSec:    mapped.BytesPerSecond() / (1 << 20),
		ThroughputRetained: retained,
		Pass:               reportElapsed <= *deadline && maxRSS <= *memoryMB && retained >= 0.85 && report.Summary.Exact,
	}
	fmt.Printf("report_ms=%.1f exact=%v unknown_bytes=%d max_rss_mib=%d\n",
		result.ReportMillis, result.Exact, result.UnknownBytes, result.MaxRSSMiB)
	fmt.Printf("replay baseline=%.1fMiB/s mapped=%.1fMiB/s retained=%.1f%% pass=%v\n",
		result.BaselineMiBPerSec, result.MappedMiBPerSec, result.ThroughputRetained*100, result.Pass)
	if !result.Pass {
		return fmt.Errorf("performance budget not met")
	}
	return nil
}
