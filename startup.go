package orphan

import (
	"context"
	"path/filepath"
)

// OpenStartup runs the orphan-mode scan under the startup budget and returns
// a handle whose Reclaim method executes the bounded deletion plan.
func OpenStartup(parent context.Context, cfg Config) (*Startup, error) {
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	lock, err := AcquireLock(filepath.Join(cfg.Root, "LOCK"))
	if err != nil {
		return nil, err
	}
	scanner, err := NewScanner(cfg)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}

	scanCtx, cancel := context.WithTimeout(parent, cfg.StartupTimeout)
	defer cancel()
	report, err := scanner.Scan(scanCtx)
	if err != nil {
		return nil, err
	}

	reclaimer := NewReclaimer(cfg, report.PlanPath, scanner.References(), report.EligibleBytes)
	return &Startup{
		Config:    cfg,
		Scanner:   scanner,
		Report:    report,
		Reclaimer: reclaimer,
		lock:      lock,
	}, nil
}

// Close releases the database LOCK. The lock is also released when the process
// exits, but long-running services should call Close after reclaim completes.
func (s *Startup) Close() error {
	if s == nil {
		return nil
	}
	return s.lock.Close()
}
