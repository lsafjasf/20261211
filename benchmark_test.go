package orphan

import (
	"context"
	"testing"
	"time"
)

func BenchmarkStreamingScan(b *testing.B) {
	now := time.Now()
	root := b.TempDir()
	spec := FixtureSpec{
		Now:                  now,
		ActiveFiles:          500,
		ActiveFileBytes:      4096,
		WALBytes:             4096,
		FailedUploadFiles:    800,
		FailedFileBytes:      4096,
		HistoryRetainedFiles: 200,
		HistoryExpiredFiles:  400,
		HistoryFileBytes:     4096,
		UnknownHoldFiles:     100,
		RecentUploadFiles:    8,
	}
	if _, err := BuildFixture(root, spec); err != nil {
		b.Fatal(err)
	}
	cfg := DefaultConfig(root)
	cfg.Now = now
	cfg.ScanWorkers = 16
	scanner, err := NewScanner(cfg)
	if err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		report, err := scanner.Scan(context.Background())
		if err != nil {
			b.Fatal(err)
		}
		if report.EligibleFiles != int64(spec.FailedUploadFiles+spec.HistoryExpiredFiles) {
			b.Fatalf("eligible=%d", report.EligibleFiles)
		}
	}
}
