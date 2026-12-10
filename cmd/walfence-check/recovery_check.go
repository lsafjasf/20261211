package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"walfence"
)

func runRecoveryScenario(ctx context.Context, root string, opts Options) (RecoveryReport, error) {
	dir := filepath.Join(root, "recovery")
	cfg := walfence.Config{Dir: dir, BatchWait: 100 * time.Microsecond, MaxBatch: 128}
	store, err := walfence.Open(cfg)
	if err != nil {
		return RecoveryReport{}, err
	}
	writer, err := store.AcquireWriter("recovery-writer")
	if err != nil {
		_ = store.Close()
		return RecoveryReport{}, err
	}

	expected := make(map[string]string)
	writeRange := func(prefix string, count int) error {
		for index := 0; index < count; index++ {
			key := fmt.Sprintf("%s-%04d", prefix, index)
			payload := fmt.Sprintf("%s-payload-%04d", prefix, index)
			if _, commitErr := writer.Commit(ctx, key, []byte(payload)); commitErr != nil {
				return commitErr
			}
			expected[key] = payload
		}
		return nil
	}

	quarter := opts.RecoveryRecords / 4
	if quarter < 1 {
		quarter = 1
	}
	if err := writeRange("recovery-gen1", quarter*2); err != nil {
		_ = store.Close()
		return RecoveryReport{}, err
	}
	for fenceIndex := 1; fenceIndex <= 3; fenceIndex++ {
		if _, err := store.Fence(ctx, fmt.Sprintf("recovery-fence-%d", fenceIndex)); err != nil {
			_ = store.Close()
			return RecoveryReport{}, err
		}
		writer, err = writer.Renew()
		if err != nil {
			_ = store.Close()
			return RecoveryReport{}, err
		}
		prefix := fmt.Sprintf("recovery-gen%d", fenceIndex+1)
		if err := writeRange(prefix, quarter); err != nil {
			_ = store.Close()
			return RecoveryReport{}, err
		}
	}
	if err := store.Close(); err != nil {
		return RecoveryReport{}, err
	}

	tornPath := walfence.ActiveWALPath(dir)
	tornFile, err := os.OpenFile(tornPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return RecoveryReport{}, err
	}
	if _, err := tornFile.Write([]byte("WALFENCE\x01\x09partial-torn-frame")); err != nil {
		_ = tornFile.Close()
		return RecoveryReport{}, err
	}
	if err := tornFile.Close(); err != nil {
		return RecoveryReport{}, err
	}

	recovered, err := walfence.Open(cfg)
	if err != nil {
		return RecoveryReport{}, err
	}
	report := RecoveryReport{
		ExpectedRecords:   len(expected),
		TornTailRecovered: recovered.Metrics().TornTailsRecovered.Load() == 1,
		FinalGeneration:   recovered.Generation(),
	}
	dataRecords := recoveredDataMap(recovered)
	report.RecoveredRecords = len(dataRecords)
	for key, payload := range expected {
		record, ok := dataRecords[key]
		if !ok || string(record.Payload) != payload {
			report.LostRecords++
		}
	}
	if err := recovered.Close(); err != nil {
		return report, err
	}

	again, err := walfence.Open(cfg)
	if err != nil {
		return report, err
	}
	defer again.Close()
	secondMap := recoveredDataMap(again)
	secondLost := 0
	for key, payload := range expected {
		record, ok := secondMap[key]
		if !ok || string(record.Payload) != payload {
			secondLost++
		}
	}
	report.CleanReopenOK = secondLost == 0 && again.Generation() == report.FinalGeneration
	if secondLost != 0 {
		report.LostRecords += secondLost
	}
	return report, nil
}

func recoveredDataMap(store *walfence.Store) map[string]walfence.Record {
	out := make(map[string]walfence.Record)
	for _, record := range store.RecoveredRecords() {
		if record.Type == walfence.RecordData {
			out[record.Key] = record
		}
	}
	return out
}
