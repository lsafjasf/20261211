package orphan

import (
	"context"
	"testing"
	"time"
)

func TestRunAcceptanceSmallScenarioPassesAllSLOGates(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	options := AcceptanceOptions{
		Root:           root,
		Cleanup:        false,
		ScanWorkers:    2,
		ReclaimWorkers: 2,
		StartupTimeout: 20 * time.Second,
		ReclaimTimeout: 5 * time.Minute,
		Threshold:      0.90,
		IOTolerance:    0.10,
		RSSLimitBytes:  256 << 20,
		Spec: FixtureSpec{
			Now:                  now,
			ActiveFiles:          8,
			ActiveFileBytes:      4096,
			WALBytes:             4096,
			FailedUploadFiles:    12,
			FailedFileBytes:      4096,
			HistoryRetainedFiles: 4,
			HistoryExpiredFiles:  6,
			HistoryFileBytes:     4096,
			UnknownHoldFiles:     2,
			RecentUploadFiles:    1,
		},
	}

	report, err := RunAcceptance(context.Background(), options)
	if err != nil {
		t.Fatalf("RunAcceptance() error: %v", err)
	}
	if report == nil {
		t.Fatal("nil acceptance report")
	}
	for _, gate := range report.Gates {
		if !gate.Pass {
			t.Errorf("gate %s failed: actual=%g target=%s detail=%s", gate.Name, gate.Actual, gate.Target, gate.Detail)
		}
	}
	if !report.Pass {
		t.Fatal("acceptance report did not pass")
	}
	if len(report.Safety.ActiveMissing) != 0 {
		t.Fatalf("active files missing after reclaim: %v", report.Safety.ActiveMissing)
	}
	if report.Reclaim == nil || report.Reclaim.DeletedFiles != report.Scan.EligibleFiles {
		t.Fatalf("not all eligible files deleted: scan=%+v reclaim=%+v", report.Scan, report.Reclaim)
	}
	if report.RSSPeakBytes > options.RSSLimitBytes {
		t.Fatalf("RSS peak %d exceeds %d", report.RSSPeakBytes, options.RSSLimitBytes)
	}
}

func TestAcceptanceRejectsUnsafeOversizedRSSGate(t *testing.T) {
	options := defaultAcceptanceOptions()
	options.Root = t.TempDir()
	options.Cleanup = false
	options.RSSLimitBytes = 1
	options.Spec = FixtureSpec{
		Now:                  time.Now(),
		ActiveFiles:          2,
		ActiveFileBytes:      128,
		WALBytes:             128,
		FailedUploadFiles:    2,
		FailedFileBytes:      128,
		HistoryRetainedFiles: 1,
		HistoryExpiredFiles:  1,
		HistoryFileBytes:     128,
	}
	report, err := RunAcceptance(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	foundRSSGate := false
	for _, gate := range report.Gates {
		if gate.Name == "rss_within_256mb" {
			foundRSSGate = true
			if gate.Pass {
				t.Fatal("1-byte RSS budget should fail")
			}
		}
	}
	if !foundRSSGate || report.Pass {
		t.Fatalf("expected overall failure from RSS gate, report=%+v", report)
	}
}
