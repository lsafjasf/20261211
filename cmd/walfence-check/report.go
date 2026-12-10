package main

import (
	"encoding/json"
	"os"
	"runtime"
	"sort"
	"time"
)

type Options struct {
	Records          int
	Writers          int
	ValueBytes       int
	Cycles           int
	LoadMilliseconds int
	IdempotencyKeys  int
	RecoveryRecords  int
	Quick            bool
	Out              string
	KeepData         bool
	RootDir          string
}

type WorkloadResult struct {
	Name       string  `json:"name"`
	Records    int     `json:"records"`
	Writers    int     `json:"writers"`
	ValueBytes int     `json:"value_bytes"`
	DurationMS float64 `json:"duration_ms"`
	Throughput float64 `json:"writes_per_sec"`
	P50MS      float64 `json:"p50_ms"`
	P95MS      float64 `json:"p95_ms"`
	P99MS      float64 `json:"p99_ms"`
	MaxMS      float64 `json:"max_ms"`
	Succeeded  int64   `json:"succeeded"`
	Failed     int64   `json:"failed"`
	Replayed   int64   `json:"replayed"`
	Verified   int     `json:"verified_records"`
	Missing    int     `json:"missing_records"`
}

type FenceCycleResult struct {
	Cycle             int     `json:"cycle"`
	OldGeneration     uint64  `json:"old_generation"`
	NewGeneration     uint64  `json:"new_generation"`
	BoundaryLSN       uint64  `json:"boundary_lsn"`
	RejectWindowMS    float64 `json:"reject_window_ms"`
	FenceLatencyMS    float64 `json:"fence_latency_ms"`
	PreFenceSuccesses int64   `json:"pre_fence_successes"`
	OldAttemptsAfter  int64   `json:"old_attempts_after_fence"`
	OldSuccessesAfter int64   `json:"old_successes_after_fence"`
	StaleRejections   int64   `json:"stale_rejections"`
	SwitchRejections  int64   `json:"switch_rejections"`
}

type FenceCampaignReport struct {
	Cycles                     int                `json:"cycles"`
	CyclesPassed               int                `json:"cycles_passed"`
	MaxRejectWindowMS          float64            `json:"max_reject_window_ms"`
	MaxFenceLatencyMS          float64            `json:"max_fence_latency_ms"`
	OldGenerationVisibleWrites int                `json:"old_generation_visible_writes"`
	OldDuplicateAttempts       int64              `json:"old_duplicate_attempts"`
	OldDuplicateSuccesses      int64              `json:"old_duplicate_successes"`
	DuplicateWALRecords        int                `json:"duplicate_wal_records"`
	DurableRecords             int                `json:"durable_records"`
	PersistentLostRecords      int                `json:"persistent_lost_records"`
	FinalGeneration            uint64             `json:"final_generation"`
	CyclesDetail               []FenceCycleResult `json:"cycles_detail"`
}

type IdempotencyReport struct {
	Keys               int `json:"keys"`
	SequentialRetries  int `json:"sequential_retries"`
	ConcurrentRetries  int `json:"concurrent_retries"`
	DuplicateWALFrames int `json:"duplicate_wal_frames"`
	DifferentLSNAcks   int `json:"different_lsn_acks"`
}

type RecoveryReport struct {
	ExpectedRecords   int    `json:"expected_records"`
	RecoveredRecords  int    `json:"recovered_records"`
	LostRecords       int    `json:"lost_records"`
	TornTailRecovered bool   `json:"torn_tail_recovered"`
	FinalGeneration   uint64 `json:"final_generation"`
	CleanReopenOK     bool   `json:"clean_reopen_ok"`
}

type Gate struct {
	Name     string `json:"name"`
	Required string `json:"required"`
	Actual   any    `json:"actual"`
	Passed   bool   `json:"passed"`
}

type Report struct {
	UID             string              `json:"uid"`
	GeneratedAt     string              `json:"generated_at"`
	GoVersion       string              `json:"go_version"`
	Options         Options             `json:"options"`
	Baseline        WorkloadResult      `json:"baseline"`
	GuardedNormal   WorkloadResult      `json:"guarded_normal"`
	ThroughputRatio float64             `json:"throughput_ratio"`
	FenceCampaign   FenceCampaignReport `json:"fence_campaign"`
	Idempotency     IdempotencyReport   `json:"idempotency"`
	Recovery        RecoveryReport      `json:"recovery"`
	Gates           []Gate              `json:"gates"`
	Passed          bool                `json:"passed"`
	Failures        []string            `json:"failures,omitempty"`
}

func percentileMS(durations []time.Duration, percentile float64) float64 {
	if len(durations) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), durations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	index := int(float64(len(sorted)-1) * percentile)
	return float64(sorted[index].Microseconds()) / 1000.0
}

func writeReport(path string, report *Report) error {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func dirOf(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			if i == 0 {
				return "/"
			}
			return path[:i]
		}
	}
	return "."
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

func goVersion() string { return runtime.Version() }
