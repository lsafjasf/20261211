package main

import "time"

type benchmarkConfig struct {
	Dir           string
	ReportPath    string
	Duration      time.Duration
	SmallWriters  int
	SmallKB       int
	SmallInterval time.Duration
	BigWriters    int
	BigKB         int
	BigInterval   time.Duration
	ChunkBytes    int
	CPULimit      int
	Sync          bool
	KeepData      bool
}

type writerReport struct {
	ID        string  `json:"id"`
	SizeBytes int     `json:"size_bytes"`
	Requests  int     `json:"requests"`
	Completed int     `json:"completed"`
	Errors    int     `json:"errors"`
	MaxWaitMS float64 `json:"max_wait_ms"`
	P99WaitMS float64 `json:"p99_wait_ms"`
}

type modeReport struct {
	Mode                string         `json:"mode"`
	SmallRequests       int            `json:"small_requests"`
	BigRequests         int            `json:"big_requests"`
	Requests            int            `json:"requests"`
	Completed           int            `json:"completed"`
	Errors              int            `json:"errors"`
	PayloadBytes        int64          `json:"payload_bytes"`
	ElapsedSeconds      float64        `json:"elapsed_seconds"`
	ThroughputMiBPerSec float64        `json:"throughput_mib_per_s"`
	MaxWaitMS           float64        `json:"max_wait_ms"`
	SmallP50MS          float64        `json:"small_p50_ms"`
	SmallP95MS          float64        `json:"small_p95_ms"`
	SmallP99MS          float64        `json:"small_p99_ms"`
	CPUAvgCores         float64        `json:"cpu_avg_cores"`
	CPUPeakSampleCores  float64        `json:"cpu_peak_sample_cores"`
	RecoveredRecords    int            `json:"recovered_records"`
	RecoverError        string         `json:"recover_error,omitempty"`
	Writers             []writerReport `json:"writers"`
}

type sloCheck struct {
	Name      string  `json:"name"`
	Observed  float64 `json:"observed"`
	Threshold float64 `json:"threshold"`
	Passed    bool    `json:"passed"`
	Detail    string  `json:"detail"`
}

type sloReport struct {
	MaxWaitSeconds      float64    `json:"max_wait_seconds"`
	SmallP99MS          float64    `json:"small_p99_ms"`
	ThroughputRatio     float64    `json:"throughput_ratio_fair_over_fifo"`
	CPUPeakCores        float64    `json:"cpu_peak_cores"`
	AllWritersCompleted bool       `json:"all_writers_completed"`
	RecoveryMatches     bool       `json:"recovery_matches"`
	Passed              bool       `json:"passed"`
	Checks              []sloCheck `json:"checks"`
}

type fullReport struct {
	Task        string         `json:"task"`
	Generated   time.Time      `json:"generated_at"`
	Workload    map[string]any `json:"workload"`
	Baseline    *modeReport    `json:"baseline_fifo,omitempty"`
	Fair        *modeReport    `json:"fair,omitempty"`
	SLO         *sloReport     `json:"slo,omitempty"`
	Environment map[string]any `json:"environment,omitempty"`
}

type writerSample struct {
	id      string
	size    int
	waits   []time.Duration
	maxWait time.Duration
	errors  int
}
