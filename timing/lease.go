package timing

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

var (
	ErrInvalidTTL = errors.New("timing: lease ttl must be positive")
)

// Lease is a fenced ownership grant. Token changes on every new owner, so an
// expired or preempted owner cannot complete or renew with a stale grant.
type Lease struct {
	Task      string
	Owner     string
	Token     uint64
	ExpiresAt time.Time
}

func (l Lease) ValidAt(now time.Time) bool {
	return now.Before(l.ExpiresAt)
}

// Store is the shared lease authority. Both implementations evaluate expiry
// against corrected logical time rather than the host wall clock.
type Store interface {
	Now() time.Time
	TryAcquire(task, owner string, ttl time.Duration) (Lease, bool, error)
	Renew(lease Lease, ttl time.Duration) (Lease, bool, error)
	Release(lease Lease) (bool, error)
	Valid(lease Lease) (bool, error)
	Complete(task string, lease Lease) (bool, error)
	IsCompleted(task string) (bool, error)
}

var (
	_ Store = (*MemoryStore)(nil)
	_ Store = (*FileStore)(nil)
)

// Runner acquires a fenced lease and renews it while a task is executing.
// A task function must use the supplied lease for side-effect fencing; Store
// Complete is idempotent and accepts only the current token.
type Runner struct {
	Store Store
	Clock *CorrectedClock
	Owner string
	TTL   time.Duration

	// RenewEvery defaults to TTL/3.
	RenewEvery time.Duration
}

// RunTask returns true when fn was started. A completed task is never started
// again. Renewal failure cancels the execution context.
func (r *Runner) RunTask(ctx context.Context, task string, fn func(context.Context, Lease) error) (bool, error) {
	if r.TTL <= 0 {
		return false, ErrInvalidTTL
	}
	if r.Clock != nil {
		if err := r.Clock.WaitForStable(ctx); err != nil {
			return false, err
		}
	}

	lease, ok, err := r.Store.TryAcquire(task, r.Owner, r.TTL)
	if err != nil || !ok {
		return false, err
	}

	execCtx, cancel := context.WithCancel(ctx)
	renewDone := make(chan struct{})
	var renewLost atomic.Bool
	interval := r.RenewEvery
	if interval <= 0 {
		interval = r.TTL / 3
	}
	if interval <= 0 {
		interval = time.Millisecond
	}
	go func() {
		defer close(renewDone)
		for {
			if r.Clock != nil {
				select {
				case <-execCtx.Done():
					return
				case <-r.Clock.After(interval):
				}
			} else {
				select {
				case <-execCtx.Done():
					return
				case <-time.After(interval):
				}
			}
			next, renewed, renewErr := r.Store.Renew(lease, r.TTL)
			if renewErr != nil || !renewed {
				renewLost.Store(true)
				cancel()
				return
			}
			lease = next
		}
	}()

	runErr := fn(execCtx, lease)
	cancel()
	<-renewDone

	if runErr != nil || renewLost.Load() {
		_, _ = r.Store.Release(lease)
		return true, runErr
	}
	completed, err := r.Store.Complete(task, lease)
	if err != nil {
		return true, err
	}
	if !completed {
		return true, context.Canceled
	}
	return true, nil
}
