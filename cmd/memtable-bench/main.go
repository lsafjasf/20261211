package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"memtablebench"
)

type workloadConfig struct {
	Dir        string
	Prefix     string
	Records    int
	Writers    int
	ValueSize  int
	Rotations  int
	Memtable   int64
	MaxMemory  int64
	WALSegment int64
}

type workloadResult struct {
	Name            string  `json:"name"`
	Records         int     `json:"records"`
	DurationMS      float64 `json:"duration_ms"`
	Throughput      float64 `json:"writes_per_sec"`
	WriteP99MS      float64 `json:"write_p99_ms"`
	WriteMaxMS      float64 `json:"write_max_ms"`
	Rotations       uint64  `json:"rotations"`
	Flushes         uint64  `json:"flushes"`
	FlushedBytes    uint64  `json:"flushed_bytes"`
	RotationP95MS   float64 `json:"rotation_p95_ms"`
	RotationP99MS   float64 `json:"rotation_p99_ms"`
	RotationMaxMS   float64 `json:"rotation_max_ms"`
	RotationTailP95 float64 `json:"rotation_tail_p95_ms"`
	Amplification   float64 `json:"rotation_pause_amplification"`
	Loss            int     `json:"acknowledged_writes_lost"`
}

type report struct {
	Writers         int            `json:"writers"`
	RecordsPerRun   int            `json:"records_per_run"`
	ValueBytes      int            `json:"value_bytes"`
	Rotations       int            `json:"requested_rotations"`
	Baseline        workloadResult `json:"baseline"`
	Rotated         workloadResult `json:"rotated"`
	ThroughputRatio float64        `json:"throughput_ratio"`
	MaxRSSMiB       float64        `json:"max_rss_mib"`
	Passed          bool           `json:"passed"`
	Failures        []string       `json:"failures,omitempty"`
	GeneratedAt     string         `json:"generated_at"`
	GoVersion       string         `json:"go_version"`
	OutputJSON      string         `json:"output_json,omitempty"`
}

type rssSampler struct {
	stop chan struct{}
	done chan struct{}
	max  atomic.Int64
}

func startRSSSampler() *rssSampler {
	s := &rssSampler{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			if rss := currentRSSBytes(); rss > s.max.Load() {
				s.max.Store(rss)
			}
			select {
			case <-s.stop:
				return
			case <-ticker.C:
			}
		}
	}()
	return s
}

func (s *rssSampler) finish() float64 {
	close(s.stop)
	<-s.done
	return float64(s.max.Load()) / (1 << 20)
}

func currentRSSBytes() int64 {
	raw, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return pages * int64(os.Getpagesize())
}

func main() {
	var (
		dir       = flag.String("dir", "", "working directory (default: temporary)")
		records   = flag.Int("records", 1200000, "records per measured workload")
		writers   = flag.Int("writers", 16, "concurrent writer goroutines")
		valueSize = flag.Int("value-size", 128, "value bytes")
		rotations = flag.Int("rotations", 1000, "rotate the active memtable this many times")
		memtable  = flag.Int64("memtable-bytes", 4<<20, "active memtable threshold")
		maxMemory = flag.Int64("max-memory-bytes", 128<<20, "live memtable budget")
		walSeg    = flag.Int64("wal-segment-bytes", 32<<20, "WAL segment size")
		out       = flag.String("out", "artifacts/benchmark.json", "JSON report path")
		keep      = flag.Bool("keep", false, "keep the benchmark data directory")
	)
	flag.Parse()
	if *records <= 0 || *writers <= 0 || *valueSize < 0 || *rotations <= 0 {
		fmt.Fprintln(os.Stderr, "records, writers, and rotations must be positive; value-size must be non-negative")
		os.Exit(2)
	}

	root := *dir
	if root == "" {
		var err error
		root, err = os.MkdirTemp("", "memtable-bench-")
		if err != nil {
			fatal(err)
		}
	}
	if !*keep && *dir == "" {
		defer os.RemoveAll(root)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		fatal(err)
	}

	sampler := startRSSSampler()
	baseline := runWorkload(workloadConfig{
		Dir: filepath.Join(root, "baseline"), Prefix: "base", Records: *records,
		Writers: *writers, ValueSize: *valueSize, Rotations: 0,
		Memtable: *memtable, MaxMemory: *maxMemory, WALSegment: *walSeg,
	})
	runtime.GC()
	rotated := runWorkload(workloadConfig{
		Dir: filepath.Join(root, "rotated"), Prefix: "rot", Records: *records,
		Writers: *writers, ValueSize: *valueSize, Rotations: *rotations,
		Memtable: *memtable, MaxMemory: *maxMemory, WALSegment: *walSeg,
	})
	maxRSS := sampler.finish()

	rep := report{
		Writers:         *writers,
		RecordsPerRun:   *records,
		ValueBytes:      *valueSize,
		Rotations:       *rotations,
		Baseline:        baseline,
		Rotated:         rotated,
		ThroughputRatio: rotated.Throughput / baseline.Throughput,
		MaxRSSMiB:       maxRSS,
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
		GoVersion:       runtime.Version(),
	}
	evaluate(&rep)
	raw, _ := json.MarshalIndent(rep, "", "  ")
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Dir(*out), 0o700); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(*out, raw, 0o644); err != nil {
		fatal(err)
	}
	fmt.Print(string(raw))
	if !rep.Passed {
		os.Exit(1)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "memtable-bench:", err)
	os.Exit(1)
}

func runWorkload(cfg workloadConfig) workloadResult {
	if err := os.RemoveAll(cfg.Dir); err != nil {
		fatal(err)
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		fatal(err)
	}
	e, err := memtable.Open(memtable.Options{
		Dir:              cfg.Dir,
		MemtableBytes:    cfg.Memtable,
		MaxInMemoryBytes: cfg.MaxMemory,
		WALSegmentBytes:  cfg.WALSegment,
	})
	if err != nil {
		fatal(err)
	}
	latencies := make([]time.Duration, cfg.Records)
	acked := make([]bool, cfg.Records)
	rotations := make([]time.Duration, cfg.Rotations)
	var progress atomic.Int64
	var failed atomic.Bool
	errCh := make(chan error, 1)
	reportErr := func(err error) {
		if err == nil || !failed.CompareAndSwap(false, true) {
			return
		}
		errCh <- err
	}

	start := time.Now()
	rotatorStop := make(chan struct{})
	rotatorDone := make(chan struct{})
	go func() {
		defer close(rotatorDone)
		for n := 1; n <= cfg.Rotations; n++ {
			target := int64(n) * int64(cfg.Records) / int64(cfg.Rotations)
			if target < 1 {
				target = 1
			}
			for progress.Load() < target {
				select {
				case <-rotatorStop:
					return
				default:
				}
				if failed.Load() {
					return
				}
				time.Sleep(20 * time.Microsecond)
			}
			started := time.Now()
			if _, err := e.Rotate(); err != nil {
				reportErr(fmt.Errorf("rotate: %w", err))
				return
			}
			rotations[n-1] = time.Since(started)
		}
	}()

	var wg sync.WaitGroup
	value := workloadValue(cfg.ValueSize)
	for w := 0; w < cfg.Writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				idx := int(progress.Add(1) - 1)
				if idx >= cfg.Records {
					return
				}
				key := fmt.Sprintf("%s-%08d", cfg.Prefix, idx)
				started := time.Now()
				_, err := e.Put([]byte(key), value)
				latencies[idx] = time.Since(started)
				if err != nil {
					reportErr(fmt.Errorf("put %s: %w", key, err))
					return
				}
				acked[idx] = true
			}
		}()
	}
	wg.Wait()
	close(rotatorStop)
	<-rotatorDone
	duration := time.Since(start)
	select {
	case err := <-errCh:
		fatal(err)
	default:
	}
	if err := e.Close(); err != nil {
		fatal(err)
	}
	stats := e.Stats()

	loss, verifyErr := verifyAcknowledged(cfg, acked)
	if verifyErr != nil {
		fatal(verifyErr)
	}
	res := workloadResult{
		Name:         cfg.Prefix,
		Records:      cfg.Records,
		DurationMS:   float64(duration.Microseconds()) / 1000,
		Throughput:   float64(cfg.Records) / duration.Seconds(),
		Rotations:    stats.Rotations,
		Flushes:      stats.Flushes,
		FlushedBytes: stats.BytesFlushed,
		Loss:         loss,
	}
	res.WriteP99MS, res.WriteMaxMS = quantileMillis(latencies, 0.99), maxMillis(latencies)
	if cfg.Rotations > 0 {
		res.RotationP95MS = quantileMillis(rotations, 0.95)
		res.RotationP99MS = quantileMillis(rotations, 0.99)
		res.RotationMaxMS = maxMillis(rotations)
		tail := cfg.Rotations / 10
		if tail < 1 {
			tail = 1
		}
		first, last := rotations[:tail], rotations[cfg.Rotations-tail:]
		res.RotationTailP95 = quantileMillis(last, 0.95)
		firstP95 := quantileMillis(first, 0.95)
		if firstP95 < 0.1 {
			firstP95 = 0.1
		}
		res.Amplification = res.RotationTailP95 / firstP95
	}
	return res
}

func workloadValue(size int) []byte {
	value := make([]byte, size)
	for i := range value {
		value[i] = byte('a' + i%26)
	}
	return value
}

func verifyAcknowledged(cfg workloadConfig, acked []bool) (int, error) {
	e, err := memtable.Open(memtable.Options{
		Dir:              cfg.Dir,
		MemtableBytes:    cfg.Memtable,
		MaxInMemoryBytes: cfg.MaxMemory,
		WALSegmentBytes:  cfg.WALSegment,
	})
	if err != nil {
		return 0, err
	}
	defer e.Close()
	seen := make([]bool, cfg.Records)
	expected := workloadValue(cfg.ValueSize)
	err = e.Walk(func(key string, value []byte) error {
		suffix := strings.TrimPrefix(key, cfg.Prefix+"-")
		if suffix == key {
			return nil
		}
		idx, err := strconv.Atoi(suffix)
		if err != nil || idx < 0 || idx >= len(seen) {
			return nil
		}
		seen[idx] = true
		if !bytes.Equal(value, expected) {
			return fmt.Errorf("value mismatch for %s", key)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	lost := 0
	for i, wasAcked := range acked {
		if wasAcked && !seen[i] {
			lost++
		}
	}
	return lost, nil
}

func quantileMillis(values []time.Duration, q float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := int(float64(len(sorted)-1) * q)
	return float64(sorted[idx].Microseconds()) / 1000
}

func maxMillis(values []time.Duration) float64 {
	var max time.Duration
	for _, d := range values {
		if d > max {
			max = d
		}
	}
	return float64(max.Microseconds()) / 1000
}

func evaluate(rep *report) {
	fail := func(format string, args ...any) {
		rep.Failures = append(rep.Failures, fmt.Sprintf(format, args...))
	}
	if rep.Baseline.Loss != 0 || rep.Rotated.Loss != 0 {
		fail("acknowledged write loss: baseline=%d rotated=%d", rep.Baseline.Loss, rep.Rotated.Loss)
	}
	if rep.Rotated.WriteP99MS > 120 {
		fail("rotated write p99 %.3f ms > 120 ms", rep.Rotated.WriteP99MS)
	}
	if rep.ThroughputRatio < 0.70 {
		fail("throughput ratio %.3f < 0.70", rep.ThroughputRatio)
	}
	if rep.Rotated.Rotations < uint64(rep.Rotations) {
		fail("observed only %d rotations, requested %d", rep.Rotated.Rotations, rep.Rotations)
	}
	if rep.Rotated.Amplification > 4.0 {
		fail("rotation pause amplification %.2fx > 4.0x", rep.Rotated.Amplification)
	}
	if rep.MaxRSSMiB > 1024 {
		fail("max RSS %.1f MiB > 1024 MiB", rep.MaxRSSMiB)
	}
	rep.Passed = len(rep.Failures) == 0
}
