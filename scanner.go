package orphan

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

type fileJob struct {
	rel string
}

// Scanner performs one bounded-memory orphan classification scan.
type Scanner struct {
	cfg        Config
	refs       *References
	classifier *Classifier
	io         *IOCollector
}

// NewScanner loads the authoritative references and creates a classifier.
func NewScanner(cfg Config) (*Scanner, error) {
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	io := &IOCollector{}
	refs, err := LoadReferences(cfg, io)
	if err != nil {
		return nil, err
	}
	return &Scanner{
		cfg:        cfg,
		refs:       refs,
		classifier: NewClassifier(cfg, refs),
		io:         io,
	}, nil
}

// NewScannerWithReferences is useful for unit tests that construct references.
func NewScannerWithReferences(cfg Config, refs *References) *Scanner {
	_ = cfg.normalize()
	return &Scanner{
		cfg:        cfg,
		refs:       refs,
		classifier: NewClassifier(cfg, refs),
		io:         &IOCollector{},
	}
}

func (s *Scanner) References() *References { return s.refs }

// Scan walks Root once, classifies every entry, streams eligible entries to a
// JSONL plan and returns only aggregate counters plus bounded samples.
func (s *Scanner) Scan(ctx context.Context) (*ScanReport, error) {
	if err := s.cfg.normalize(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	stateDir := filepath.Join(s.cfg.Root, s.cfg.StateDirName)
	plan, err := NewPlanWriter(stateDir, s.io)
	if err != nil {
		return nil, err
	}

	startedAt := time.Now()
	report := &ScanReport{
		Root:            s.cfg.Root,
		ScanID:          "scan-" + strconv.FormatInt(startedAt.UnixNano(), 10),
		StartedAt:       startedAt,
		CurrentManifest: s.refs.ManifestPath,
		FilesByClass:    make(map[Class]int64),
		BytesByClass:    make(map[Class]int64),
		Samples:         make(map[Class][]string),
	}
	aggregate := newScanAggregate(s.cfg.SamplePerClass)
	jobs := make(chan fileJob, s.cfg.JobQueueDepth)

	var workers sync.WaitGroup
	for i := 0; i < s.cfg.ScanWorkers; i++ {
		workers.Add(1)
		go s.runWorker(ctx, jobs, plan, aggregate, &workers)
	}

	walkErr := filepath.WalkDir(s.cfg.Root, func(full string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			aggregate.setError(walkErr)
			return walkErr
		}
		rel, err := filepath.Rel(s.cfg.Root, full)
		if err != nil {
			aggregate.setError(err)
			return err
		}
		relSlash := filepathToSlash(rel)
		if relSlash == "." {
			return nil
		}

		s.io.addDirectoryEntry(entry.Name())
		if entry.IsDir() {
			aggregate.observeDirectory()
			if relSlash == s.cfg.StateDirName {
				return filepath.SkipDir
			}
			return nil
		}

		select {
		case jobs <- fileJob{rel: relSlash}:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	})

	close(jobs)
	workers.Wait()

	if walkErr != nil {
		_ = plan.Close()
		return nil, walkErr
	}
	if err := ctx.Err(); err != nil {
		_ = plan.Close()
		return nil, err
	}
	if err := aggregate.error(); err != nil {
		_ = plan.Close()
		return nil, err
	}
	if err := plan.Close(); err != nil {
		return nil, err
	}

	report.Duration = time.Since(startedAt)
	report.DurationMS = report.Duration.Milliseconds()
	report.PlanPath = plan.Path()
	aggregate.buildReport(s.cfg, report, s.io)
	return report, nil
}

func (s *Scanner) runWorker(ctx context.Context, jobs <-chan fileJob, plan *PlanWriter, aggregate *scanAggregate, wg *sync.WaitGroup) {
	defer wg.Done()
	for job := range jobs {
		if err := ctx.Err(); err != nil {
			aggregate.setError(err)
			return
		}
		full, err := JoinRoot(s.cfg.Root, job.rel)
		if err != nil {
			aggregate.setError(err)
			continue
		}
		info, err := os.Lstat(full)
		s.io.addStat()
		if err != nil {
			if os.IsNotExist(err) {
				aggregate.observeGone()
				continue
			}
			aggregate.setError(err)
			continue
		}

		classification := s.classifier.Classify(job.rel, info)
		aggregate.observeFile(classification)
		if !classification.Eligible {
			continue
		}
		entry := PlanEntry{
			Path:        classification.Path,
			Class:       classification.Class,
			Reason:      classification.Reason,
			SizeBytes:   classification.SizeBytes,
			ModTimeNano: info.ModTime().UnixNano(),
		}
		if inode, ok := identityFromInfo(info); ok {
			entry.Inode = inode
		}
		if err := plan.Append(entry); err != nil {
			aggregate.setError(err)
		}
	}
}
