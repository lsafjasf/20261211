package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "walfence-check:", err)
		os.Exit(2)
	}
}

func run() error {
	var (
		dir             = flag.String("dir", "", "data root (default: temporary directory)")
		out             = flag.String("out", "artifacts/walfence-report.json", "JSON report path")
		records         = flag.Int("records", 12000, "records per throughput workload")
		writers         = flag.Int("writers", 16, "concurrent writers per workload")
		valueSize       = flag.Int("value-size", 128, "payload bytes per record")
		cycles          = flag.Int("cycles", 12, "generation fence cycles in chaos campaign")
		loadMS          = flag.Int("load-ms", 40, "concurrent load duration around each fence")
		idempotencyKeys = flag.Int("idempotency-keys", 200, "sequential idempotency keys")
		recoveryRecords = flag.Int("recovery-records", 800, "records across recovery generations")
		quick           = flag.Bool("quick", false, "run a smaller local smoke campaign")
		keepData        = flag.Bool("keep-data", false, "keep the temporary WAL data directory")
	)
	flag.Parse()

	opts := Options{
		Records:          *records,
		Writers:          *writers,
		ValueBytes:       *valueSize,
		Cycles:           *cycles,
		LoadMilliseconds: *loadMS,
		IdempotencyKeys:  *idempotencyKeys,
		RecoveryRecords:  *recoveryRecords,
		Quick:            *quick,
		Out:              *out,
		KeepData:         *keepData,
	}
	if opts.Quick {
		opts.Records = 2000
		opts.Writers = 8
		opts.ValueBytes = 128
		opts.Cycles = 4
		opts.LoadMilliseconds = 20
		opts.IdempotencyKeys = 40
		opts.RecoveryRecords = 160
	}
	if opts.Records <= 0 || opts.Writers <= 0 || opts.ValueBytes < 0 || opts.Cycles <= 0 {
		return fmt.Errorf("records, writers, and cycles must be positive; value-size must be non-negative")
	}

	root := *dir
	if root == "" {
		tempRoot, err := os.MkdirTemp("", "walfence-check-")
		if err != nil {
			return err
		}
		root = tempRoot
		if !opts.KeepData {
			defer os.RemoveAll(root)
		}
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	opts.RootDir = root
	ctx := context.Background()

	fmt.Printf("WAL generation-fence acceptance: root=%s quick=%v\n", root, opts.Quick)
	baseline, err := runWorkload(ctx, filepath.Join(root, "baseline"), "baseline", opts, 0)
	if err != nil {
		return fmt.Errorf("baseline workload: %w", err)
	}
	fmt.Printf("baseline: %.0f writes/s p99=%.3fms verified=%d/%d missing=%d\n",
		baseline.Throughput, baseline.P99MS, baseline.Verified, baseline.Records, baseline.Missing)

	guarded, err := runWorkload(ctx, filepath.Join(root, "guarded"), "guarded", opts, 1)
	if err != nil {
		return fmt.Errorf("guarded workload: %w", err)
	}
	fmt.Printf("fenced normal: %.0f writes/s p99=%.3fms verified=%d/%d missing=%d\n",
		guarded.Throughput, guarded.P99MS, guarded.Verified, guarded.Records, guarded.Missing)

	campaign, err := runFenceCampaign(ctx, root, opts)
	if err != nil {
		return fmt.Errorf("fence campaign: %w", err)
	}
	fmt.Printf("fence campaign: cycles=%d max-reject=%.3fms max-latency=%.3fms old-visible=%d dup-frames=%d lost=%d\n",
		campaign.Cycles, campaign.MaxRejectWindowMS, campaign.MaxFenceLatencyMS,
		campaign.OldGenerationVisibleWrites, campaign.DuplicateWALRecords, campaign.PersistentLostRecords)

	idempotency, err := runIdempotencyScenario(ctx, root, opts)
	if err != nil {
		return fmt.Errorf("idempotency scenario: %w", err)
	}
	fmt.Printf("idempotency: keys=%d retries=%d duplicate-frames=%d different-lsn=%d\n",
		idempotency.Keys, idempotency.SequentialRetries+idempotency.ConcurrentRetries,
		idempotency.DuplicateWALFrames, idempotency.DifferentLSNAcks)

	recovery, err := runRecoveryScenario(ctx, root, opts)
	if err != nil {
		return fmt.Errorf("recovery scenario: %w", err)
	}
	fmt.Printf("recovery: expected=%d recovered=%d lost=%d torn=%v reopen=%v gen=%d\n",
		recovery.ExpectedRecords, recovery.RecoveredRecords, recovery.LostRecords,
		recovery.TornTailRecovered, recovery.CleanReopenOK, recovery.FinalGeneration)

	report := buildReport(opts, baseline, guarded, campaign, idempotency, recovery)
	if err := writeReport(opts.Out, report); err != nil {
		return err
	}
	fmt.Printf("report written to %s; passed=%v failures=%d\n", opts.Out, report.Passed, len(report.Failures))
	for _, failure := range report.Failures {
		fmt.Fprintf(os.Stderr, "GATE FAIL: %s\n", failure)
	}
	if !report.Passed {
		os.Exit(1)
	}
	return nil
}
