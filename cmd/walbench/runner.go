package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"sort"
	"sync"
	"time"

	"walcap"
)

func runMode(mode string, cfg config, useExpansion bool) (result, error) {
	out := result{
		Mode:         mode,
		Records:      cfg.Records,
		PayloadBytes: cfg.PayloadBytes,
		Writers:      cfg.Writers,
	}
	dir, err := mkTempDir()
	if err != nil {
		return out, err
	}
	defer removeTempDir(dir)

	initial := int64(cfg.Records) * int64(cfg.PayloadBytes+24) * 2
	if initial < 64<<20 {
		initial = 64 << 20
	}
	if useExpansion {
		initial = cfg.InitialCapacity
	}
	opts := walcap.Options{
		Dir:                  dir,
		InitialCapacityBytes: initial,
		ExpandStepBytes:      cfg.ExpandStep,
		SegmentBytes:         cfg.SegmentBytes,
		MaxRecordBytes:       int64(cfg.PayloadBytes),
		MaxQueueWait:         500 * time.Millisecond,
		CommitBatchBytes:     cfg.CommitBatch,
	}
	w, err := walcap.Open(opts)
	if err != nil {
		return out, err
	}

	stopExpander := make(chan struct{})
	expanderDone := make(chan struct{})
	expanderErr := make(chan error, 1)
	if useExpansion {
		go func() {
			defer close(expanderDone)
			ticker := time.NewTicker(500 * time.Microsecond)
			defer ticker.Stop()
			threshold := initial / 4
			if threshold > 1<<20 {
				threshold = 1 << 20
			}
			for {
				select {
				case <-stopExpander:
					return
				case <-ticker.C:
					stats := w.Stats()
					if stats.CapacityBytes-stats.AdmittedBytes >= threshold {
						continue
					}
					if _, err := w.Expand(cfg.ExpandStep); err != nil {
						select {
						case expanderErr <- err:
						default:
						}
						return
					}
				}
			}
		}()
	} else {
		close(expanderDone)
	}

	perWriter := (cfg.Records + cfg.Writers - 1) / cfg.Writers
	latencies := make([][]time.Duration, cfg.Writers)
	errs := make(chan error, cfg.Writers)
	start := make(chan struct{})
	var appWG sync.WaitGroup
	appWG.Add(cfg.Writers)

	started := time.Now()
	for writer := 0; writer < cfg.Writers; writer++ {
		go func(id int) {
			defer appWG.Done()
			<-start
			local := make([]time.Duration, 0, perWriter)
			for i := 0; i < perWriter; i++ {
				record := id*perWriter + i
				if record >= cfg.Records {
					break
				}
				payload := makePayload(id, i, cfg.PayloadBytes)
				begin := time.Now()
				_, err := w.Append(context.Background(), payload)
				local = append(local, time.Since(begin))
				if err != nil {
					errs <- fmt.Errorf("writer %d record %d: %w", id, record, err)
					return
				}
			}
			latencies[id] = local
		}(writer)
	}
	close(start)
	appWG.Wait()
	elapsed := time.Since(started)
	close(stopExpander)
	<-expanderDone
	close(errs)
	select {
	case err := <-expanderErr:
		_ = w.Crash()
		return out, fmt.Errorf("expander: %w", err)
	default:
	}
	for err := range errs {
		_ = w.Crash()
		return out, err
	}

	successful := 0
	for _, items := range latencies {
		successful += len(items)
	}
	stats := w.Stats()
	if err := w.Crash(); err != nil {
		return out, fmt.Errorf("crash: %w", err)
	}

	reopened, err := walcap.Open(opts)
	if err != nil {
		return out, fmt.Errorf("reopen: %w", err)
	}
	var recovered, partial int
	perWriterRecords := perWriter
	readStats, readErr := reopened.ReadCommitted(context.Background(),
		func(seq uint64, payload []byte) error {
			recovered++
			if len(payload) != cfg.PayloadBytes {
				partial++
				return nil
			}
			if binary.LittleEndian.Uint64(payload[0:8]) >= uint64(cfg.Writers) {
				partial++
				return nil
			}
			if int(binary.LittleEndian.Uint64(payload[8:16])) >= perWriterRecords {
				partial++
			}
			return nil
		})
	if readErr == nil {
		recovered = readStats.Records
	}
	closeErr := reopened.Close()

	out.ElapsedMS = float64(elapsed) / float64(time.Millisecond)
	out.Successful = successful
	out.ThroughputRPS = float64(successful) / elapsed.Seconds()
	out.P50MS, out.P95MS, out.P99MS, out.MaxLatencyMS = latencyStats(latencies)
	out.Expansions = stats.Expansions
	out.MaxExpansionMS = float64(stats.MaxExpansion) / float64(time.Millisecond)
	out.MaxQueueWaitMS = float64(stats.MaxQueueWait) / float64(time.Millisecond)
	out.TemporaryBytes = stats.TemporaryBytes
	out.TemporaryRatio = stats.TemporaryRatio
	out.TemporaryLimitMet = stats.TemporaryLimitMet
	out.CapacityBytes = stats.CapacityBytes
	out.AdmittedBytes = stats.AdmittedBytes
	out.SegmentCount = stats.SegmentCount
	out.RecoveredRecords = recovered
	out.PartialRecords = partial
	if successful > recovered {
		out.LostRecords = successful - recovered
	}
	if recovered > successful {
		out.ExtraRecords = recovered - successful
	}
	if readErr != nil {
		out.RecoveryError = readErr.Error()
		out.PartialRecords++
	}
	if closeErr != nil {
		return out, fmt.Errorf("close reopened wal: %w", closeErr)
	}
	return out, nil
}

func makePayload(writer, iteration, size int) []byte {
	payload := make([]byte, size)
	binary.LittleEndian.PutUint64(payload[0:8], uint64(writer))
	binary.LittleEndian.PutUint64(payload[8:16], uint64(iteration))
	for i := 16; i < size; i++ {
		payload[i] = byte(writer + iteration + i)
	}
	return payload
}

func latencyStats(latencies [][]time.Duration) (p50, p95, p99, maxMS float64) {
	total := 0
	for _, items := range latencies {
		total += len(items)
	}
	if total == 0 {
		return 0, 0, 0, 0
	}
	all := make([]time.Duration, 0, total)
	for _, items := range latencies {
		all = append(all, items...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	at := func(fraction float64) float64 {
		index := int(float64(len(all)-1) * fraction)
		return float64(all[index]) / float64(time.Millisecond)
	}
	return at(0.50), at(0.95), at(0.99),
		float64(all[len(all)-1]) / float64(time.Millisecond)
}
