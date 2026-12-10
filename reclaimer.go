package orphan

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Reclaimer executes a streamed orphan plan with a second safety gate.
type Reclaimer struct {
	cfg          Config
	planPath     string
	protected    map[string]struct{}
	plannedBytes int64
}

// NewReclaimer creates an executor. plannedBytes is the scan's eligible byte
// total and is used to measure the 90% space-release checkpoint.
func NewReclaimer(cfg Config, planPath string, refs *References, plannedBytes int64) *Reclaimer {
	_ = cfg.normalize()
	protected := make(map[string]struct{})
	if refs != nil {
		protected = refs.ProtectedPaths(cfg.Now)
	}
	return &Reclaimer{
		cfg:          cfg,
		planPath:     planPath,
		protected:    protected,
		plannedBytes: plannedBytes,
	}
}

type reclaimCounters struct {
	plannedFiles       atomic.Int64
	deletedFiles       atomic.Int64
	alreadyAbsentFiles atomic.Int64
	failedFiles        atomic.Int64
	refusedProtected   atomic.Int64
	invalidPlan        atomic.Int64
	releasedBytes      atomic.Int64
	alreadyAbsentBytes atomic.Int64
	failedBytes        atomic.Int64
	thresholdReached   atomic.Bool
	thresholdAt        time.Time
}

func (c *reclaimCounters) recordRelease(releasedBytes int64, plannedBytes int64, threshold float64) {
	current := c.releasedBytes.Add(releasedBytes)
	if plannedBytes <= 0 || float64(current)/float64(plannedBytes) < threshold {
		return
	}
	if c.thresholdReached.CompareAndSwap(false, true) {
		c.thresholdAt = time.Now()
	}
}

// Run processes the JSONL plan until EOF or ctx cancellation.
func (r *Reclaimer) Run(ctx context.Context) (*ReclaimReport, error) {
	if err := r.cfg.normalize(); err != nil {
		return nil, err
	}
	startedAt := time.Now()
	report := &ReclaimReport{
		PlanPath:     r.planPath,
		StartedAt:    startedAt,
		Threshold:    r.cfg.Threshold,
		PlannedBytes: r.plannedBytes,
	}

	planFile, err := os.Open(r.planPath)
	if err != nil {
		return nil, err
	}
	defer planFile.Close()

	counters := &reclaimCounters{}
	jobs := make(chan PlanEntry, r.cfg.JobQueueDepth)
	var workers sync.WaitGroup
	for i := 0; i < r.cfg.ReclaimWorkers; i++ {
		workers.Add(1)
		go r.runWorker(ctx, jobs, counters, &workers)
	}

	reader := bufio.NewReaderSize(planFile, 64*1024)
	var producerErr error
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := trimLine(line)
			if len(trimmed) > 0 {
				var entry PlanEntry
				if err := json.Unmarshal(trimmed, &entry); err != nil {
					counters.invalidPlan.Add(1)
					counters.failedFiles.Add(1)
					producerErr = err
				} else {
					counters.plannedFiles.Add(1)
					select {
					case jobs <- entry:
					case <-ctx.Done():
						producerErr = ctx.Err()
						break
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			producerErr = readErr
			break
		}
		if ctx.Err() != nil {
			producerErr = ctx.Err()
			break
		}
	}
	close(jobs)
	workers.Wait()

	finishedAt := time.Now()
	if counters.thresholdReached.Load() {
		report.ThresholdReached = true
		if !counters.thresholdAt.IsZero() {
			report.TimeToThreshold = counters.thresholdAt.Sub(startedAt)
			report.TimeToThresholdMS = report.TimeToThreshold.Milliseconds()
		} else {
			report.TimeToThreshold = finishedAt.Sub(startedAt)
			report.TimeToThresholdMS = report.TimeToThreshold.Milliseconds()
		}
	}

	report.FinishedAt = finishedAt
	report.Duration = finishedAt.Sub(startedAt)
	report.DurationMS = report.Duration.Milliseconds()
	report.PlannedFiles = counters.plannedFiles.Load()
	report.DeletedFiles = counters.deletedFiles.Load()
	report.AlreadyAbsentFiles = counters.alreadyAbsentFiles.Load()
	report.FailedFiles = counters.failedFiles.Load()
	report.RefusedProtected = counters.refusedProtected.Load()
	report.InvalidPlanEntries = counters.invalidPlan.Load()
	report.ReleasedBytes = counters.releasedBytes.Load()
	report.AlreadyAbsentBytes = counters.alreadyAbsentBytes.Load()
	report.FailedBytes = counters.failedBytes.Load()
	if r.plannedBytes > 0 {
		report.ReleaseRatio = float64(report.ReleasedBytes) / float64(r.plannedBytes)
	}

	if producerErr != nil && ctx.Err() == nil {
		return report, producerErr
	}
	return report, ctx.Err()
}

func (r *Reclaimer) runWorker(ctx context.Context, jobs <-chan PlanEntry, counters *reclaimCounters, wg *sync.WaitGroup) {
	defer wg.Done()
	for entry := range jobs {
		if ctx.Err() != nil {
			return
		}
		r.removeOne(ctx, entry, counters)
	}
}

func (r *Reclaimer) removeOne(ctx context.Context, entry PlanEntry, counters *reclaimCounters) {
	if entry.Class != ClassFailedUpload && entry.Class != ClassHistoryExpired {
		counters.refusedProtected.Add(1)
		counters.failedFiles.Add(1)
		counters.failedBytes.Add(entry.SizeBytes)
		return
	}
	if _, protected := r.protected[entry.Path]; protected {
		counters.refusedProtected.Add(1)
		counters.failedFiles.Add(1)
		counters.failedBytes.Add(entry.SizeBytes)
		return
	}

	full, err := JoinRoot(r.cfg.Root, entry.Path)
	if err != nil {
		counters.failedFiles.Add(1)
		counters.failedBytes.Add(entry.SizeBytes)
		return
	}
	info, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			counters.alreadyAbsentFiles.Add(1)
			counters.alreadyAbsentBytes.Add(entry.SizeBytes)
			return
		}
		counters.failedFiles.Add(1)
		counters.failedBytes.Add(entry.SizeBytes)
		return
	}
	if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		counters.failedFiles.Add(1)
		counters.failedBytes.Add(entry.SizeBytes)
		return
	}
	if entry.SizeBytes != 0 && info.Size() != entry.SizeBytes {
		counters.failedFiles.Add(1)
		counters.failedBytes.Add(entry.SizeBytes)
		return
	}
	if entry.Inode != 0 {
		if inode, ok := identityFromInfo(info); ok && inode != entry.Inode {
			counters.failedFiles.Add(1)
			counters.failedBytes.Add(entry.SizeBytes)
			return
		}
	}
	if err := ctx.Err(); err != nil {
		return
	}
	if err := os.Remove(full); err != nil {
		counters.failedFiles.Add(1)
		counters.failedBytes.Add(entry.SizeBytes)
		return
	}

	released := info.Size()
	counters.deletedFiles.Add(1)
	counters.recordRelease(released, r.plannedBytes, r.cfg.Threshold)
}

func trimLine(line []byte) []byte {
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	return line
}
