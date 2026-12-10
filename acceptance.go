package orphan

import (
	"context"
	"os"
	"strconv"
	"time"
)

// RunAcceptance builds a deterministic scenario, runs startup classification
// and asynchronous-style reclaim through the same public path used by the CLI,
// audits protected files and evaluates every numeric SLO gate.
func RunAcceptance(ctx context.Context, opts AcceptanceOptions) (*AcceptanceReport, error) {
	if opts.StartupTimeout <= 0 {
		opts.StartupTimeout = 20 * time.Second
	}
	if opts.ReclaimTimeout <= 0 {
		opts.ReclaimTimeout = 5 * time.Minute
	}
	if opts.Threshold <= 0 || opts.Threshold > 1 {
		opts.Threshold = 0.90
	}
	if opts.IOTolerance < 0 {
		opts.IOTolerance = 0.10
	}
	if opts.RSSLimitBytes <= 0 {
		opts.RSSLimitBytes = 256 << 20
	}
	if opts.ScanWorkers <= 0 {
		opts.ScanWorkers = 8
	}
	if opts.ReclaimWorkers <= 0 {
		opts.ReclaimWorkers = 8
	}
	if opts.Spec.Now.IsZero() {
		opts.Spec = DefaultFixtureSpec()
	}

	createdTempRoot := false
	if opts.Root == "" {
		root, err := os.MkdirTemp("", "lsmorphan-acceptance-")
		if err != nil {
			return nil, err
		}
		opts.Root = root
		opts.Cleanup = true
		createdTempRoot = true
	}

	report := &AcceptanceReport{
		GeneratedAt:   time.Now(),
		Root:          opts.Root,
		RSSLimitBytes: opts.RSSLimitBytes,
	}

	fixture, err := BuildFixture(opts.Root, opts.Spec)
	if err != nil {
		return report, err
	}
	report.Fixture = fixture

	baselineIO, err := measureBaselineIO(ctx, opts.Root)
	if err != nil {
		return report, err
	}

	sampler := StartRSSSampler(25 * time.Millisecond)
	cfg := DefaultConfig(opts.Root)
	cfg.Now = opts.Spec.Now
	cfg.ScanWorkers = opts.ScanWorkers
	cfg.ReclaimWorkers = opts.ReclaimWorkers
	cfg.StartupTimeout = opts.StartupTimeout
	cfg.ReclaimTimeout = opts.ReclaimTimeout
	cfg.Threshold = opts.Threshold
	cfg.IOTolerance = opts.IOTolerance
	cfg.RSSLimitBytes = opts.RSSLimitBytes

	startup, err := OpenStartup(ctx, cfg)
	if err != nil {
		sampler.Stop()
		return report, err
	}
	defer func() { _ = startup.Close() }()
	report.Scan = startup.Report

	reclaim, err := startup.Reclaim(ctx)
	if reclaim != nil {
		report.Reclaim = reclaim
	}
	peakRSS := sampler.Stop()
	report.RSSPeakBytes = peakRSS

	safety, auditErr := auditAfterReclaim(ctx, cfg, startup.Scanner.References())
	if auditErr != nil {
		return report, auditErr
	}
	report.Safety = safety

	baselineBytes := logicalScanIO(baselineIO)
	orphanBytes := logicalScanIO(startup.Report.IO)
	ratio := 0.0
	if baselineBytes > 0 {
		ratio = float64(orphanBytes) / float64(baselineBytes)
	}
	report.IO = &IOComparison{
		Baseline:          baselineIO,
		Orphan:            startup.Report.IO,
		BaselineIOBytes:   baselineBytes,
		OrphanIOBytes:     orphanBytes,
		ExtraBytes:        orphanBytes - baselineBytes,
		Ratio:             ratio,
		AllowedExtraRatio: opts.IOTolerance,
	}

	report.Gates = evaluateGates(opts, report)
	report.Pass = true
	for _, gate := range report.Gates {
		if !gate.Pass {
			report.Pass = false
			break
		}
	}

	if opts.Cleanup || createdTempRoot {
		_ = os.RemoveAll(opts.Root)
	}
	return report, err
}

func auditAfterReclaim(ctx context.Context, cfg Config, refs *References) (*SafetyAudit, error) {
	audit := &SafetyAudit{ActiveReferences: len(refs.Active)}
	for rel := range refs.Active {
		full, err := JoinRoot(cfg.Root, rel)
		if err != nil {
			audit.ActiveMissing = append(audit.ActiveMissing, rel+": "+err.Error())
			continue
		}
		if _, err := os.Lstat(full); err != nil {
			audit.ActiveMissing = append(audit.ActiveMissing, rel)
		}
	}
	for rel, record := range refs.Retention {
		if record.RetainUntil.After(cfg.Now) || record.RetainUntil.Equal(cfg.Now) {
			full, err := JoinRoot(cfg.Root, rel)
			if err != nil {
				audit.FutureRetentionMissing = append(audit.FutureRetentionMissing, rel+": "+err.Error())
				continue
			}
			if _, err := os.Lstat(full); err != nil {
				audit.FutureRetentionMissing = append(audit.FutureRetentionMissing, rel)
			}
		}
	}

	postScanner, err := NewScanner(cfg)
	if err != nil {
		return audit, err
	}
	post, err := postScanner.Scan(ctx)
	if err != nil {
		return audit, err
	}
	audit.ResidualEligibleFiles = post.EligibleFiles
	audit.PostScanFailedUploads = post.FilesByClass[ClassFailedUpload]
	audit.PostScanExpiredHistory = post.FilesByClass[ClassHistoryExpired]
	audit.PostScanRetained = post.FilesByClass[ClassHistoryRetained]
	audit.PostScanInProgress = post.FilesByClass[ClassUploadInProgress]
	audit.PostScanUnknownHolds = post.FilesByClass[ClassUnknownHold]
	return audit, nil
}

func evaluateGates(opts AcceptanceOptions, report *AcceptanceReport) []Gate {
	gates := make([]Gate, 0, 14)
	scan := report.Scan
	reclaim := report.Reclaim
	safety := report.Safety

	expectedActive := int64(opts.Spec.ActiveFiles + 5)
	addCountGate(&gates, "classify_active_files", "exact active count", float64(expectedActive), float64(scan.FilesByClass[ClassActive]),
		scan.FilesByClass[ClassActive] == expectedActive,
		"manifest files + WAL + CURRENT/MANIFEST/LOCK + previous MANIFEST pattern")
	addCountGate(&gates, "classify_failed_uploads", "exact failed upload count", float64(opts.Spec.FailedUploadFiles), float64(scan.FilesByClass[ClassFailedUpload]),
		scan.FilesByClass[ClassFailedUpload] == int64(opts.Spec.FailedUploadFiles), "journal terminal records plus aged temp artifacts")
	addCountGate(&gates, "classify_history_retained", "exact retained count", float64(opts.Spec.HistoryRetainedFiles), float64(scan.FilesByClass[ClassHistoryRetained]),
		scan.FilesByClass[ClassHistoryRetained] == int64(opts.Spec.HistoryRetainedFiles), "retention window still active")
	addCountGate(&gates, "classify_history_expired", "exact expired history count", float64(opts.Spec.HistoryExpiredFiles), float64(scan.FilesByClass[ClassHistoryExpired]),
		scan.FilesByClass[ClassHistoryExpired] == int64(opts.Spec.HistoryExpiredFiles), "retention window elapsed")
	addCountGate(&gates, "classify_recent_uploads_protected", "exact in-progress count", float64(opts.Spec.RecentUploadFiles), float64(scan.FilesByClass[ClassUploadInProgress]),
		scan.FilesByClass[ClassUploadInProgress] == int64(opts.Spec.RecentUploadFiles), "recent temp files use grace period")
	expectedUnknown := int64(opts.Spec.UnknownHoldFiles + 3)
	addCountGate(&gates, "classify_unknown_conservatively_held", "unknown count", float64(expectedUnknown), float64(scan.FilesByClass[ClassUnknownHold]),
		scan.FilesByClass[ClassUnknownHold] == expectedUnknown, "unreferenced SST, symlink, retention index and upload journal")
	addGate(&gates, Gate{
		Name: "eligible_bytes_match_fixture", Target: "exact reclaimable bytes",
		Actual: float64(scan.EligibleBytes), Pass: scan.EligibleBytes == report.Fixture.ReclaimableBytes,
		Detail: "scan eligible bytes equal generated failed-upload plus expired-history bytes",
	})

	activeSafetyPass := len(safety.ActiveMissing) == 0 && len(safety.FutureRetentionMissing) == 0
	addGate(&gates, Gate{
		Name: "zero_active_deletion", Target: "0 active or future-retention missing",
		Actual: float64(len(safety.ActiveMissing) + len(safety.FutureRetentionMissing)),
		Pass:   activeSafetyPass && reclaim != nil && reclaim.RefusedProtected == 0,
		Detail: "post-reclaim Lstat audit of every manifest reference and active retention record",
	})

	reclaimOK := reclaim != nil && reclaim.FailedFiles == 0 && reclaim.InvalidPlanEntries == 0 &&
		reclaim.RefusedProtected == 0 && reclaim.DeletedFiles == scan.EligibleFiles
	addGate(&gates, Gate{
		Name: "reclaim_plan_complete", Target: "all eligible entries deleted without safety refusal",
		Actual: float64(func() int64 {
			if reclaim == nil {
				return -1
			}
			return reclaim.FailedFiles + reclaim.InvalidPlanEntries + reclaim.RefusedProtected
		}()),
		Pass:   reclaimOK,
		Detail: "JSONL plan revalidates class, protected set, size and inode before unlink",
	})

	ratio := 0.0
	timeTo90 := time.Duration(0)
	thresholdReached := false
	if reclaim != nil {
		ratio = reclaim.ReleaseRatio
		timeTo90 = reclaim.TimeToThreshold
		thresholdReached = reclaim.ThresholdReached
	}
	addGate(&gates, Gate{
		Name: "reclaim_90_percent", Target: "release ratio >= 0.90",
		Actual: ratio, Pass: ratio >= opts.Threshold,
		Detail: "deleted logical bytes / scan eligible bytes",
	})
	addGate(&gates, Gate{
		Name: "reclaim_90_within_5m", Target: "time to 90% <= 300s",
		Actual: timeTo90.Seconds(), Pass: thresholdReached && timeTo90 <= opts.ReclaimTimeout,
		Detail: "first deletion checkpoint crossing 90%",
	})
	addGate(&gates, Gate{
		Name: "startup_within_20s", Target: "scan duration <= 20s",
		Actual: scan.Duration.Seconds(), Pass: scan.Duration <= opts.StartupTimeout,
		Detail: "streaming parallel classification and plan creation",
	})
	if report.IO != nil {
		addGate(&gates, Gate{
			Name: "scan_io_overhead_within_10pct", Target: "orphan/baseline I/O equivalent <= 1.10",
			Actual: report.IO.Ratio, Pass: report.IO.Ratio <= 1+opts.IOTolerance,
			Detail: "same full metadata walk plus compact policy journals",
		})
	}
	addGate(&gates, Gate{
		Name: "rss_within_256mb", Target: "peak VmRSS <= 256 MiB",
		Actual: float64(report.RSSPeakBytes) / (1024 * 1024), Pass: report.RSSPeakBytes <= opts.RSSLimitBytes,
		Detail: "sampled /proc/self/status VmRSS every 25ms",
	})
	addGate(&gates, Gate{
		Name: "post_scan_no_eligible_residual", Target: "0 failed-upload/expired-history remaining",
		Actual: float64(safety.ResidualEligibleFiles), Pass: safety.ResidualEligibleFiles == 0,
		Detail: "second streaming classification after reclaim",
	})
	return gates
}

func addCountGate(gates *[]Gate, name, target string, expected, actual float64, pass bool, detail string) {
	*gates = append(*gates, Gate{
		Name: name, Target: target, Actual: actual, Pass: pass,
		Detail: detail + "; expected=" + formatFloat(expected) + " actual=" + formatFloat(actual),
	})
}

func addGate(gates *[]Gate, gate Gate) { *gates = append(*gates, gate) }

func formatFloat(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}
