package main

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"walfence"
)

func workloadConfig(dir string) walfence.Config {
	return walfence.Config{
		Dir:       dir,
		BatchWait: 500 * time.Microsecond,
		MaxBatch:  512,
		QueueSize: 8192,
	}
}

func runWorkload(ctx context.Context, dir, name string, opts Options, preFences int) (WorkloadResult, error) {
	cfg := workloadConfig(dir)
	store, err := walfence.Open(cfg)
	if err != nil {
		return WorkloadResult{}, err
	}

	writer, err := store.AcquireWriter("bench-writer")
	if err != nil {
		_ = store.Close()
		return WorkloadResult{}, err
	}
	for fenceIndex := 0; fenceIndex < preFences; fenceIndex++ {
		if _, err := store.Fence(ctx, fmt.Sprintf("prework-%s-%d", name, fenceIndex)); err != nil {
			_ = store.Close()
			return WorkloadResult{}, err
		}
		writer, err = writer.Renew()
		if err != nil {
			_ = store.Close()
			return WorkloadResult{}, err
		}
	}

	latencies := make([]time.Duration, opts.Records)
	var succeeded, failed, replayed atomic.Int64
	var wg sync.WaitGroup
	started := time.Now()
	for worker := 0; worker < opts.Writers; worker++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for index := workerID; index < opts.Records; index += opts.Writers {
				key := fmt.Sprintf("%s-key-%08d", name, index)
				payload := make([]byte, opts.ValueBytes)
				copy(payload, fmt.Sprintf("%s-payload-%08d", name, index))
				before := time.Now()
				ack, commitErr := writer.Commit(ctx, key, payload)
				latencies[index] = time.Since(before)
				if commitErr != nil {
					failed.Add(1)
					continue
				}
				succeeded.Add(1)
				if ack.Replayed {
					replayed.Add(1)
				}
			}
		}(worker)
	}
	wg.Wait()
	duration := time.Since(started)

	if err := store.Close(); err != nil {
		return WorkloadResult{}, err
	}

	verified, missing, err := verifyWorkload(dir, name, opts)
	if err != nil {
		return WorkloadResult{}, err
	}

	return WorkloadResult{
		Name:       name,
		Records:    opts.Records,
		Writers:    opts.Writers,
		ValueBytes: opts.ValueBytes,
		DurationMS: float64(duration.Microseconds()) / 1000.0,
		Throughput: float64(opts.Records) / duration.Seconds(),
		P50MS:      percentileMS(latencies, 0.50),
		P95MS:      percentileMS(latencies, 0.95),
		P99MS:      percentileMS(latencies, 0.99),
		MaxMS:      percentileMS(latencies, 1.0),
		Succeeded:  succeeded.Load(),
		Failed:     failed.Load(),
		Replayed:   replayed.Load(),
		Verified:   verified,
		Missing:    missing,
	}, nil
}

func verifyWorkload(dir, name string, opts Options) (int, int, error) {
	store, err := walfence.Open(workloadConfig(dir))
	if err != nil {
		return 0, 0, err
	}
	defer store.Close()

	records := store.RecoveredRecords()
	byKey := make(map[string]walfence.Record, len(records))
	for _, record := range records {
		if record.Type == walfence.RecordData {
			byKey[record.Key] = record
		}
	}

	verified := 0
	missing := 0
	for index := 0; index < opts.Records; index++ {
		key := fmt.Sprintf("%s-key-%08d", name, index)
		wantPayload := make([]byte, opts.ValueBytes)
		copy(wantPayload, fmt.Sprintf("%s-payload-%08d", name, index))
		record, ok := byKey[key]
		if !ok || string(record.Payload) != string(wantPayload) {
			missing++
			continue
		}
		verified++
	}
	return verified, missing, nil
}
