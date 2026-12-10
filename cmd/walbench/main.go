package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

type config struct {
	Records         int   `json:"records"`
	Writers         int   `json:"writers"`
	PayloadBytes    int   `json:"payload_bytes"`
	SegmentBytes    int64 `json:"segment_bytes"`
	InitialCapacity int64 `json:"expansion_initial_capacity_bytes"`
	ExpandStep      int64 `json:"expand_step_bytes"`
	CommitBatch     int64 `json:"commit_batch_bytes"`
}

type result struct {
	Mode              string  `json:"mode"`
	Records           int     `json:"records"`
	Successful        int     `json:"successful"`
	PayloadBytes      int     `json:"payload_bytes"`
	Writers           int     `json:"writers"`
	ElapsedMS         float64 `json:"elapsed_ms"`
	ThroughputRPS     float64 `json:"throughput_records_per_sec"`
	P50MS             float64 `json:"p50_ms"`
	P95MS             float64 `json:"p95_ms"`
	P99MS             float64 `json:"p99_ms"`
	MaxLatencyMS      float64 `json:"max_latency_ms"`
	Expansions        uint64  `json:"expansions"`
	MaxExpansionMS    float64 `json:"max_expansion_ms"`
	MaxQueueWaitMS    float64 `json:"max_queue_wait_ms"`
	TemporaryBytes    int64   `json:"temporary_bytes"`
	TemporaryRatio    float64 `json:"temporary_ratio"`
	CapacityBytes     int64   `json:"capacity_bytes"`
	AdmittedBytes     int64   `json:"admitted_bytes"`
	RecoveredRecords  int     `json:"recovered_records"`
	LostRecords       int     `json:"lost_records"`
	ExtraRecords      int     `json:"extra_records"`
	PartialRecords    int     `json:"partial_records"`
	RecoveryError     string  `json:"recovery_error,omitempty"`
	SegmentCount      int     `json:"segment_count"`
	TemporaryLimitMet bool    `json:"temporary_limit_met"`
}

type gates struct {
	ZeroWriteLoss      bool `json:"zero_write_loss"`
	ZeroPartialRecords bool `json:"zero_partial_records"`
	ExpansionUnder10s  bool `json:"expansion_under_10s"`
	QueueUnder500ms    bool `json:"queue_under_500ms"`
	ThroughputGE80Pct  bool `json:"throughput_at_least_80_percent_baseline"`
	TemporaryLE5Pct    bool `json:"temporary_at_most_5_percent"`
	AllPassed          bool `json:"all_passed"`
}

type report struct {
	Schema          string  `json:"schema"`
	GeneratedAtUTC  string  `json:"generated_at_utc"`
	GoOS            string  `json:"goos"`
	GoArch          string  `json:"goarch"`
	Config          config  `json:"config"`
	Baseline        result  `json:"baseline"`
	Expansion       result  `json:"expansion"`
	ThroughputRatio float64 `json:"throughput_ratio_expansion_over_baseline"`
	Gates           gates   `json:"gates"`
}

func main() {
	var cfg config
	out := flag.String("out", "artifacts/benchmark.json", "JSON report path")
	flag.IntVar(&cfg.Records, "records", 200000, "records per run")
	flag.IntVar(&cfg.Writers, "writers", 16, "concurrent writers")
	flag.IntVar(&cfg.PayloadBytes, "payload", 256, "payload bytes per record")
	flag.Int64Var(&cfg.SegmentBytes, "segment-bytes", 8<<20, "segment file bound")
	flag.Int64Var(&cfg.InitialCapacity, "initial-capacity", 8<<20,
		"initial capacity for the expansion run")
	flag.Int64Var(&cfg.ExpandStep, "expand-step", 4<<20,
		"capacity added per online expansion")
	flag.Int64Var(&cfg.CommitBatch, "commit-batch", 8<<20,
		"bytes per group-commit fsync")
	flag.Parse()
	if cfg.Records <= 0 || cfg.Writers <= 0 || cfg.PayloadBytes < 16 {
		fail("records and writers must be positive; payload must be at least 16 bytes")
	}
	if cfg.SegmentBytes <= 0 || cfg.InitialCapacity <= 0 ||
		cfg.ExpandStep <= 0 || cfg.CommitBatch <= 0 {
		fail("segment, capacity, expansion step and commit batch must be positive")
	}

	baseline, err := runMode("baseline", cfg, false)
	if err != nil {
		fail("baseline: " + err.Error())
	}
	expanded, err := runMode("online_expansion", cfg, true)
	if err != nil {
		fail("expansion: " + err.Error())
	}
	ratio := expanded.ThroughputRPS / baseline.ThroughputRPS
	g := gates{
		ZeroWriteLoss:      baseline.LostRecords == 0 && expanded.LostRecords == 0,
		ZeroPartialRecords: baseline.PartialRecords == 0 && expanded.PartialRecords == 0,
		ExpansionUnder10s:  expanded.Expansions > 0 && expanded.MaxExpansionMS <= 10000,
		QueueUnder500ms:    expanded.MaxQueueWaitMS <= 500,
		ThroughputGE80Pct:  ratio >= 0.80,
		TemporaryLE5Pct:    baseline.TemporaryRatio <= 0.05 && expanded.TemporaryRatio <= 0.05,
	}
	g.AllPassed = g.ZeroWriteLoss && g.ZeroPartialRecords && g.ExpansionUnder10s &&
		g.QueueUnder500ms && g.ThroughputGE80Pct && g.TemporaryLE5Pct
	rep := report{
		Schema:          "walcap-online-expansion-benchmark/v1",
		GeneratedAtUTC:  time.Now().UTC().Format(time.RFC3339),
		GoOS:            runtime.GOOS,
		GoArch:          runtime.GOARCH,
		Config:          cfg,
		Baseline:        baseline,
		Expansion:       expanded,
		ThroughputRatio: ratio,
		Gates:           g,
	}
	if err := writeReport(*out, rep); err != nil {
		fail("write report: " + err.Error())
	}
	fmt.Printf("baseline %.0f rec/s p99 %.3f ms; expansion %.0f rec/s (%.1f%%), %d expansions, p99 %.3f ms, queue %.3f ms\n",
		baseline.ThroughputRPS, baseline.P99MS, expanded.ThroughputRPS, ratio*100,
		expanded.Expansions, expanded.P99MS, expanded.MaxQueueWaitMS)
	if !g.AllPassed {
		fail("one or more acceptance gates failed")
	}
}

func fail(message string) {
	fmt.Fprintln(os.Stderr, "walbench:", message)
	os.Exit(1)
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
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

