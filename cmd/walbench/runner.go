package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"walfair/wal"
)

const MiB = 1024 * 1024

func runMode(mode string, cfg benchmarkConfig) (*modeReport, error) {
	smallSize := cfg.SmallKB * 1024
	bigSize := cfg.BigKB * 1024
	smallRequests := maxInt(1, int(cfg.Duration/cfg.SmallInterval))
	bigRequests := maxInt(1, int(cfg.Duration/cfg.BigInterval))

	modeDir := filepath.Join(cfg.Dir, mode)
	if err := os.RemoveAll(modeDir); err != nil {
		return nil, fmt.Errorf("clean mode directory: %w", err)
	}
	if err := os.MkdirAll(modeDir, 0o755); err != nil {
		return nil, fmt.Errorf("create mode directory: %w", err)
	}
	segmentPath := filepath.Join(modeDir, "segment.wal")

	wcfg := wal.DefaultConfig(segmentPath)
	wcfg.Mode = wal.Mode(mode)
	wcfg.Sync = cfg.Sync
	wcfg.ChunkBytes = cfg.ChunkBytes

	cpuBefore := rusageCPUSeconds()
	started := time.Now()
	w, err := wal.Open(wcfg)
	if err != nil {
		return nil, err
	}
	sampler := startCPUSampler()

	smallPayload := make([]byte, smallSize)
	bigPayload := make([]byte, bigSize)
	fillPattern(smallPayload, 0x5a)
	fillPattern(bigPayload, 0xa5)

	samples := make([]*writerSample, 0, cfg.SmallWriters+cfg.BigWriters)
	var wg sync.WaitGroup
	launch := func(id string, size int, payload []byte, interval time.Duration, requests int) {
		sample := &writerSample{id: id, size: size}
		samples = append(samples, sample)
		wg.Add(1)
		go func() {
			defer wg.Done()
			runWriter(w, sample, payload, interval, requests)
		}()
	}

	for i := 0; i < cfg.SmallWriters; i++ {
		launch(fmt.Sprintf("small-%02d", i), smallSize, smallPayload, cfg.SmallInterval, smallRequests)
	}
	for i := 0; i < cfg.BigWriters; i++ {
		launch(fmt.Sprintf("big-%02d", i), bigSize, bigPayload, cfg.BigInterval, bigRequests)
	}
	wg.Wait()

	closeErr := w.Close()
	elapsed := time.Since(started)
	cpuAfter := rusageCPUSeconds()
	peakCores := sampler.stopAndMax()
	if closeErr != nil {
		return nil, fmt.Errorf("close WAL: %w", closeErr)
	}

	records, recoverErr := wal.Recover(segmentPath)
	recoverText := ""
	if recoverErr != nil {
		recoverText = recoverErr.Error()
	}
	if !cfg.KeepData {
		_ = os.RemoveAll(modeDir)
	}

	report := &modeReport{
		Mode:               mode,
		SmallRequests:      cfg.SmallWriters * smallRequests,
		BigRequests:        cfg.BigWriters * bigRequests,
		ElapsedSeconds:     elapsed.Seconds(),
		CPUAvgCores:        (cpuAfter - cpuBefore) / elapsed.Seconds(),
		CPUPeakSampleCores: peakCores,
		RecoveredRecords:   len(records),
		RecoverError:       recoverText,
		Writers:            make([]writerReport, 0, len(samples)),
	}

	var smallWaits []time.Duration
	var maxWait time.Duration
	var payloadBytes int64
	for _, sample := range samples {
		completed := len(sample.waits) - sample.errors
		report.Requests += len(sample.waits)
		report.Completed += completed
		report.Errors += sample.errors
		payloadBytes += int64(sample.size) * int64(completed)
		if sample.maxWait > maxWait {
			maxWait = sample.maxWait
		}
		writerReport := writerReport{
			ID:        sample.id,
			SizeBytes: sample.size,
			Requests:  len(sample.waits),
			Completed: completed,
			Errors:    sample.errors,
			MaxWaitMS: ms(sample.maxWait),
			P99WaitMS: ms(percentile(sample.waits, 0.99)),
		}
		report.Writers = append(report.Writers, writerReport)
		if sample.size == smallSize {
			smallWaits = append(smallWaits, sample.waits...)
		}
	}

	report.PayloadBytes = payloadBytes
	report.ThroughputMiBPerSec = float64(payloadBytes) / elapsed.Seconds() / MiB
	report.MaxWaitMS = ms(maxWait)
	report.SmallP50MS = ms(percentile(smallWaits, 0.50))
	report.SmallP95MS = ms(percentile(smallWaits, 0.95))
	report.SmallP99MS = ms(percentile(smallWaits, 0.99))
	return report, nil
}

func runWriter(w *wal.WAL, sample *writerSample, payload []byte, interval time.Duration, requests int) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for i := 0; i < requests; i++ {
		if i > 0 {
			<-ticker.C
		}
		started := time.Now()
		err := w.Append(sample.id, payload)
		waited := time.Since(started)
		sample.waits = append(sample.waits, waited)
		if waited > sample.maxWait {
			sample.maxWait = waited
		}
		if err != nil {
			sample.errors++
			fmt.Fprintf(os.Stderr, "writer %s Append failed: %v\n", sample.id, err)
		}
	}
}

func fillPattern(buffer []byte, seed byte) {
	for i := range buffer {
		buffer[i] = byte(i*17 + int(seed))
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
