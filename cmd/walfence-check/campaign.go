package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"walfence"
)

type expectedRecord struct {
	payload string
	lsn     uint64
	gen     uint64
}

func runFenceCampaign(ctx context.Context, root string, opts Options) (FenceCampaignReport, error) {
	dir := filepath.Join(root, "fence-campaign")
	store, err := walfence.Open(walfence.Config{
		Dir:       dir,
		BatchWait: 250 * time.Microsecond,
		MaxBatch:  256,
		QueueSize: 8192,
	})
	if err != nil {
		return FenceCampaignReport{}, err
	}

	var expectedMu sync.Mutex
	expected := make(map[string]expectedRecord)
	var sequence atomic.Uint64
	var runErr atomic.Pointer[string]

	report := FenceCampaignReport{Cycles: opts.Cycles}
	maxReject := 0.0
	maxLatency := 0.0

	for cycle := 1; cycle <= opts.Cycles; cycle++ {
		writers := make([]*walfence.Writer, opts.Writers)
		for worker := 0; worker < opts.Writers; worker++ {
			writer, acquireErr := store.AcquireWriter(fmt.Sprintf("cycle-%02d-worker-%02d", cycle, worker))
			if acquireErr != nil {
				_ = store.Close()
				return report, acquireErr
			}
			writers[worker] = writer
		}

		var preSuccess, oldAttempts, oldSuccess, staleRejections, switchingRejections atomic.Int64
		stopLoad := make(chan struct{})
		var loadWG sync.WaitGroup
		loadStart := time.Now()
		cycleKeys := make([]string, 0, 64)

		for workerID, writer := range writers {
			loadWG.Add(1)
			go func(id int, current *walfence.Writer) {
				defer loadWG.Done()
				for attempt := 0; ; attempt++ {
					select {
					case <-stopLoad:
						return
					default:
					}
					if time.Since(loadStart) > time.Duration(opts.LoadMilliseconds+250)*time.Millisecond && attempt > 64 {
						return
					}
					seq := sequence.Add(1)
					key := fmt.Sprintf("load-c%02d-w%02d-%09d", cycle, id, seq)
					payload := []byte(fmt.Sprintf("cycle=%d worker=%d attempt=%d seq=%d", cycle, id, attempt, seq))
					ack, commitErr := current.Commit(ctx, key, payload)
					if commitErr == nil {
						expectedMu.Lock()
						expected[key] = expectedRecord{payload: string(payload), lsn: ack.LSN, gen: ack.Generation}
						cycleKeys = append(cycleKeys, key)
						expectedMu.Unlock()
						preSuccess.Add(1)
						continue
					}
					switch {
					case errors.Is(commitErr, walfence.ErrStaleGeneration):
						staleRejections.Add(1)
						oldAttempts.Add(1)
					case errors.Is(commitErr, walfence.ErrFenceInProgress):
						switchingRejections.Add(1)
						oldAttempts.Add(1)
					default:
						message := commitErr.Error()
						runErr.CompareAndSwap(nil, &message)
						return
					}
				}
			}(workerID, writer)
		}

		time.Sleep(time.Duration(opts.LoadMilliseconds/2) * time.Millisecond)
		fenceResult, fenceErr := store.Fence(ctx, fmt.Sprintf("migration-cycle-%02d", cycle))
		if fenceErr != nil {
			close(stopLoad)
			loadWG.Wait()
			_ = store.Close()
			return report, fenceErr
		}
		if fenceResult.RejectWindowMS > maxReject {
			maxReject = fenceResult.RejectWindowMS
		}
		if fenceResult.FenceLatencyMS > maxLatency {
			maxLatency = fenceResult.FenceLatencyMS
		}

		time.Sleep(time.Duration(opts.LoadMilliseconds/2) * time.Millisecond)
		close(stopLoad)
		loadWG.Wait()

		var duplicateAttempts, duplicateSuccesses atomic.Int64
		for writerID, oldWriter := range writers {
			for probe := 0; probe < 12; probe++ {
				key := fmt.Sprintf("old-dup-c%02d-w%02d-p%02d-%09d", cycle, writerID, probe, sequence.Add(1))
				payload := []byte("old-generation-must-not-commit")
				_, commitErr := oldWriter.Commit(ctx, key, payload)
				duplicateAttempts.Add(1)
				if commitErr == nil {
					duplicateSuccesses.Add(1)
					message := "old generation probe committed after fence"
					runErr.CompareAndSwap(nil, &message)
					continue
				}
				if !errors.Is(commitErr, walfence.ErrStaleGeneration) && !errors.Is(commitErr, walfence.ErrFenceInProgress) {
					message := commitErr.Error()
					runErr.CompareAndSwap(nil, &message)
				}
			}
			knownProbes := len(cycleKeys)
			if knownProbes > 8 {
				knownProbes = 8
			}
			for probe := 0; probe < knownProbes; probe++ {
				key := cycleKeys[probe]
				expectedMu.Lock()
				payload := expected[key].payload
				expectedMu.Unlock()
				_, commitErr := oldWriter.Commit(ctx, key, []byte(payload))
				duplicateAttempts.Add(1)
				if commitErr == nil {
					duplicateSuccesses.Add(1)
					message := "old writer reconfirmed an existing key after fence"
					runErr.CompareAndSwap(nil, &message)
				}
			}
		}

		report.OldDuplicateAttempts += duplicateAttempts.Load()
		report.OldDuplicateSuccesses += duplicateSuccesses.Load()
		report.CyclesDetail = append(report.CyclesDetail, FenceCycleResult{
			Cycle:             cycle,
			OldGeneration:     fenceResult.OldGeneration,
			NewGeneration:     fenceResult.NewGeneration,
			BoundaryLSN:       fenceResult.BoundaryLSN,
			RejectWindowMS:    fenceResult.RejectWindowMS,
			FenceLatencyMS:    fenceResult.FenceLatencyMS,
			PreFenceSuccesses: preSuccess.Load(),
			OldAttemptsAfter:  oldAttempts.Load(),
			OldSuccessesAfter: oldSuccess.Load(),
			StaleRejections:   staleRejections.Load(),
			SwitchRejections:  switchingRejections.Load(),
		})
		if fenceResult.NewGeneration == uint64(cycle+1) {
			report.CyclesPassed++
		}
	}

	if err := store.Close(); err != nil {
		return report, err
	}
	if message := runErr.Load(); message != nil {
		return report, fmt.Errorf("%s", *message)
	}

	reopened, err := walfence.Open(walfence.Config{Dir: dir, BatchWait: 100 * time.Microsecond})
	if err != nil {
		return report, err
	}
	defer reopened.Close()

	records := reopened.RecoveredRecords()
	keyCounts := make(map[string]int)
	byKey := make(map[string]walfence.Record)
	latestFenceGeneration := uint64(0)
	for _, record := range records {
		keyCounts[record.Key]++
		if record.Type == walfence.RecordFence {
			latestFenceGeneration = record.Generation
			continue
		}
		if record.Type != walfence.RecordData {
			continue
		}
		byKey[record.Key] = record
		if latestFenceGeneration != 0 && record.Generation != latestFenceGeneration {
			report.OldGenerationVisibleWrites++
		}
	}

	for key, count := range keyCounts {
		if count > 1 && expected[key] != (expectedRecord{}) {
			report.DuplicateWALRecords += count - 1
		}
	}

	expectedMu.Lock()
	report.DurableRecords = len(expected)
	for key, want := range expected {
		record, ok := byKey[key]
		if !ok || string(record.Payload) != want.payload {
			report.PersistentLostRecords++
		}
	}
	expectedMu.Unlock()

	report.MaxRejectWindowMS = maxReject
	report.MaxFenceLatencyMS = maxLatency
	report.FinalGeneration = reopened.Generation()
	if report.FinalGeneration == uint64(opts.Cycles+1) {
		report.CyclesPassed = opts.Cycles
	}
	return report, nil
}
