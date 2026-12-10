package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"lsmorphan"
)

func main() {
	root := flag.String("root", "", "generated LSM fixture root; empty uses a temporary directory")
	output := flag.String("output", "artifacts/orphan-acceptance-report.json", "JSON report output path")
	keep := flag.Bool("keep", false, "keep the generated fixture root after the run")

	active := flag.Int("active", 1200, "active SST files in generated fixture")
	failed := flag.Int("failed", 1600, "failed/interrupted upload artifacts")
	retained := flag.Int("retained", 400, "still-protected historical retention files")
	expired := flag.Int("expired", 1000, "expired historical retention files")
	unknown := flag.Int("unknown", 100, "conservatively held unknown orphan files")
	recent := flag.Int("recent", 4, "recent temp artifacts inside grace period")
	fileBytes := flag.Int64("file-bytes", 1<<20, "logical size per generated data file")
	workers := flag.Int("workers", 8, "scan and reclaim worker count")
	startupTimeout := flag.Duration("startup-timeout", 20*time.Second, "startup scan budget")
	reclaimTimeout := flag.Duration("reclaim-timeout", 5*time.Minute, "reclaim budget")
	threshold := flag.Float64("threshold", 0.90, "required released-space ratio")
	ioTolerance := flag.Float64("io-tolerance", 0.10, "allowed extra scan I/O ratio")
	rssMB := flag.Int64("rss-mb", 256, "RSS limit in MiB")
	flag.Parse()

	spec := orphan.FixtureSpec{
		Now:                  time.Now(),
		ActiveFiles:          *active,
		ActiveFileBytes:      *fileBytes,
		WALBytes:             *fileBytes,
		FailedUploadFiles:    *failed,
		FailedFileBytes:      *fileBytes,
		HistoryRetainedFiles: *retained,
		HistoryExpiredFiles:  *expired,
		HistoryFileBytes:     *fileBytes,
		UnknownHoldFiles:     *unknown,
		RecentUploadFiles:    *recent,
	}
	options := orphan.AcceptanceOptions{
		Root:           *root,
		Cleanup:        !*keep,
		Spec:           spec,
		ScanWorkers:    *workers,
		ReclaimWorkers: *workers,
		StartupTimeout: *startupTimeout,
		ReclaimTimeout: *reclaimTimeout,
		Threshold:      *threshold,
		IOTolerance:    *ioTolerance,
		RSSLimitBytes:  *rssMB << 20,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	report, err := orphan.RunAcceptance(ctx, options)
	if report != nil && *output != "" {
		if writeErr := writeReport(*output, report); writeErr != nil {
			fmt.Fprintf(os.Stderr, "write report %s: %v\n", *output, writeErr)
		} else {
			fmt.Printf("report written: %s\n", *output)
		}
		printSummary(report)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "acceptance run failed: %v\n", err)
		os.Exit(2)
	}
	if report == nil || !report.Pass {
		os.Exit(1)
	}
}

func writeReport(path string, report *orphan.AcceptanceReport) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}

func printSummary(report *orphan.AcceptanceReport) {
	if report.Scan != nil {
		fmt.Printf("scan: files=%d eligible=%d bytes=%d duration=%s\n",
			report.Scan.FilesScanned, report.Scan.EligibleFiles, report.Scan.EligibleBytes,
			report.Scan.Duration.Round(time.Millisecond))
	}
	if report.Reclaim != nil {
		fmt.Printf("reclaim: deleted=%d released=%d ratio=%.4f timeTo90=%s threshold=%v failures=%d\n",
			report.Reclaim.DeletedFiles, report.Reclaim.ReleasedBytes, report.Reclaim.ReleaseRatio,
			report.Reclaim.TimeToThreshold.Round(time.Millisecond), report.Reclaim.ThresholdReached,
			report.Reclaim.FailedFiles)
	}
	if report.IO != nil {
		fmt.Printf("io ratio: %.4f (limit %.2f)\n", report.IO.Ratio, 1+report.IO.AllowedExtraRatio)
	}
	fmt.Printf("rss peak: %.1f MiB (limit %d MiB)\n",
		float64(report.RSSPeakBytes)/(1024*1024), report.RSSLimitBytes/(1024*1024))
	for _, gate := range report.Gates {
		status := "PASS"
		if !gate.Pass {
			status = "FAIL"
		}
		fmt.Printf("[%s] %s actual=%s target=%s\n", status, gate.Name, formatGateActual(gate), gate.Target)
	}
	fmt.Printf("overall: %v\n", report.Pass)
}

func formatGateActual(gate orphan.Gate) string {
	switch gate.Name {
	case "startup_within_20s", "reclaim_90_within_5m":
		return fmt.Sprintf("%.3fs", gate.Actual)
	case "rss_within_256mb":
		return fmt.Sprintf("%.2fMiB", gate.Actual)
	case "scan_io_overhead_within_10pct", "reclaim_90_percent":
		return fmt.Sprintf("%.4f", gate.Actual)
	default:
		return fmt.Sprintf("%g", gate.Actual)
	}
}
