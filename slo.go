package orphan

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

const metadataStatChargeBytes int64 = 4096

// Gate is one machine-checked acceptance threshold.
type Gate struct {
	Name   string  `json:"name"`
	Target string  `json:"target"`
	Actual float64 `json:"actual"`
	Pass   bool    `json:"pass"`
	Detail string  `json:"detail,omitempty"`
}

// IOComparison compares the augmented orphan scan with the baseline LSM
// directory discovery that already performs a full metadata walk.
type IOComparison struct {
	Baseline          IOMetrics `json:"baseline"`
	Orphan            IOMetrics `json:"orphan"`
	BaselineIOBytes   int64     `json:"baseline_io_bytes_equivalent"`
	OrphanIOBytes     int64     `json:"orphan_io_bytes_equivalent"`
	ExtraBytes        int64     `json:"extra_bytes_equivalent"`
	Ratio             float64   `json:"ratio"`
	AllowedExtraRatio float64   `json:"allowed_extra_ratio"`
}

// SafetyAudit verifies protected files after reclaim.
type SafetyAudit struct {
	ActiveReferences       int      `json:"active_references"`
	ActiveMissing          []string `json:"active_missing"`
	FutureRetentionMissing []string `json:"future_retention_missing"`
	ResidualEligibleFiles  int64    `json:"residual_eligible_files"`
	PostScanFailedUploads  int64    `json:"post_scan_failed_uploads"`
	PostScanExpiredHistory int64    `json:"post_scan_expired_history"`
	PostScanRetained       int64    `json:"post_scan_retained"`
	PostScanInProgress     int64    `json:"post_scan_in_progress"`
	PostScanUnknownHolds   int64    `json:"post_scan_unknown_holds"`
}

// AcceptanceReport is the JSON artifact produced by the CLI and tests.
type AcceptanceReport struct {
	GeneratedAt   time.Time      `json:"generated_at"`
	Root          string         `json:"root"`
	Fixture       *FixtureReport `json:"fixture"`
	Scan          *ScanReport    `json:"scan"`
	Reclaim       *ReclaimReport `json:"reclaim"`
	IO            *IOComparison  `json:"io"`
	Safety        *SafetyAudit   `json:"safety"`
	RSSPeakBytes  int64          `json:"rss_peak_bytes"`
	RSSLimitBytes int64          `json:"rss_limit_bytes"`
	Gates         []Gate         `json:"gates"`
	Pass          bool           `json:"pass"`
}

// AcceptanceOptions controls the end-to-end SLO validation.
type AcceptanceOptions struct {
	Root           string
	Cleanup        bool
	Spec           FixtureSpec
	ScanWorkers    int
	ReclaimWorkers int
	StartupTimeout time.Duration
	ReclaimTimeout time.Duration
	Threshold      float64
	IOTolerance    float64
	RSSLimitBytes  int64
}

func defaultAcceptanceOptions() AcceptanceOptions {
	spec := DefaultFixtureSpec()
	return AcceptanceOptions{
		Spec:           spec,
		ScanWorkers:    8,
		ReclaimWorkers: 8,
		StartupTimeout: 20 * time.Second,
		ReclaimTimeout: 5 * time.Minute,
		Threshold:      0.90,
		IOTolerance:    0.10,
		RSSLimitBytes:  256 << 20,
	}
}

// logicalScanIO converts bounded metadata counters into a conservative byte
// equivalent. A stat touches metadata blocks; directory entries and explicitly
// read index bytes are charged at their observed sizes.
func logicalScanIO(metrics IOMetrics) int64 {
	return metrics.StatCalls*metadataStatChargeBytes +
		metrics.DirectoryEntries*64 +
		metrics.DirectoryNameBytes +
		metrics.MetadataReadBytes
}

func measureBaselineIO(ctx context.Context, root string) (IOMetrics, error) {
	collector := &IOCollector{}
	currentBytes, err := os.ReadFile(filepath.Join(root, "CURRENT"))
	if err != nil {
		return IOMetrics{}, err
	}
	collector.addManifestRead(len(currentBytes))
	currentName := trimLine(currentBytes)
	manifestBytes, err := os.ReadFile(filepath.Join(root, string(currentName)))
	if err != nil {
		return IOMetrics{}, err
	}
	collector.addManifestRead(len(manifestBytes))

	err = filepath.WalkDir(root, func(full string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		collector.addDirectoryEntry(entry.Name())
		if entry.IsDir() {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := os.Lstat(full); err != nil {
			return err
		}
		collector.addStat()
		return nil
	})
	if err != nil {
		return IOMetrics{}, err
	}
	return collector.Snapshot(), nil
}
