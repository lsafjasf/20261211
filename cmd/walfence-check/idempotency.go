package main

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"walfence"
)

func runIdempotencyScenario(ctx context.Context, root string, opts Options) (IdempotencyReport, error) {
	dir := filepath.Join(root, "idempotency")
	store, err := walfence.Open(walfence.Config{Dir: dir, BatchWait: 100 * time.Microsecond})
	if err != nil {
		return IdempotencyReport{}, err
	}
	writer, err := store.AcquireWriter("idempotency-writer")
	if err != nil {
		_ = store.Close()
		return IdempotencyReport{}, err
	}

	report := IdempotencyReport{Keys: opts.IdempotencyKeys}
	firstLSN := make(map[string]uint64, opts.IdempotencyKeys)
	for keyIndex := 0; keyIndex < opts.IdempotencyKeys; keyIndex++ {
		key := fmt.Sprintf("idem-%04d", keyIndex)
		first, err := writer.Commit(ctx, key, []byte("idempotent-payload"))
		if err != nil {
			_ = store.Close()
			return report, err
		}
		firstLSN[key] = first.LSN
		for retry := 0; retry < 3; retry++ {
			ack, err := writer.Commit(ctx, key, []byte("idempotent-payload"))
			if err != nil {
				_ = store.Close()
				return report, err
			}
			report.SequentialRetries++
			if ack.LSN != first.LSN {
				report.DifferentLSNAcks++
			}
		}
	}

	const concurrentKeys = 24
	const concurrentWriters = 8
	for keyIndex := 0; keyIndex < concurrentKeys; keyIndex++ {
		key := fmt.Sprintf("concurrent-idem-%04d", keyIndex)
		var wg sync.WaitGroup
		lsns := make(chan uint64, concurrentWriters)
		errs := make(chan error, concurrentWriters)
		for worker := 0; worker < concurrentWriters; worker++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ack, commitErr := writer.Commit(ctx, key, []byte("concurrent-idempotent-payload"))
				if commitErr != nil {
					errs <- commitErr
					return
				}
				lsns <- ack.LSN
			}()
		}
		wg.Wait()
		close(lsns)
		close(errs)
		for err := range errs {
			if err != nil {
				_ = store.Close()
				return report, err
			}
		}
		var want uint64
		for lsn := range lsns {
			report.ConcurrentRetries++
			if want == 0 {
				want = lsn
			} else if lsn != want {
				report.DifferentLSNAcks++
			}
		}
	}

	if err := store.Close(); err != nil {
		return report, err
	}

	reopened, err := walfence.Open(walfence.Config{Dir: dir, BatchWait: 100 * time.Microsecond})
	if err != nil {
		return report, err
	}
	defer reopened.Close()

	counts := make(map[string]int)
	for _, record := range reopened.RecoveredRecords() {
		if record.Type == walfence.RecordData {
			counts[record.Key]++
		}
	}
	for _, count := range counts {
		if count > 1 {
			report.DuplicateWALFrames += count - 1
		}
	}
	return report, nil
}
