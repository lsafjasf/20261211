package rollout

import (
	"context"
	"errors"
	"time"
)

// Ramp advances traffic in deterministic batches. The default schedule reaches
// 100% in 8 seconds; configurations are rejected above the 10 second budget.
func (r *Router) Ramp(ctx context.Context) error {
	if ctx == nil {
		return errors.New("rollout: context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	r.mu.Lock()
	state := r.state.Load()
	if state.phase == PhaseRamping {
		r.mu.Unlock()
		return ErrRampInProgress
	}
	if state.old == nil {
		r.mu.Unlock()
		return ErrRetentionExpired
	}
	if state.phase == PhaseNewOnly || state.phase == PhaseRetired {
		r.mu.Unlock()
		return errors.New("rollout: ramp already completed")
	}
	abort := make(chan struct{})
	r.abort = abort
	r.stopRetentionTimerLocked()
	r.retentionDeadline = time.Time{}

	expectedEpoch := state.epoch + 1
	r.state.Store(&routeState{
		epoch: expectedEpoch,
		old:   state.old,
		new:   state.new,
		phase: PhaseRamping,
	})
	r.mu.Unlock()

	r.latencies.reset()
	steps := (100 + r.cfg.BatchPercent - 1) / r.cfg.BatchPercent
	interval := r.cfg.RampDuration / time.Duration(steps)
	if interval <= 0 {
		interval = time.Nanosecond
	}

	weight := uint32(0)
	for weight < 10000 {
		if err := ctx.Err(); err != nil {
			_ = r.Rollback()
			return err
		}
		if err := r.checkP99(); err != nil {
			_ = r.Rollback()
			return err
		}

		weight += uint32(r.cfg.BatchPercent * 100)
		if weight > 10000 {
			weight = 10000
		}
		nextEpoch, ok := r.setWeight(expectedEpoch, weight)
		if !ok {
			return ErrRampAborted
		}
		expectedEpoch = nextEpoch
		if weight == 10000 {
			break
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = r.Rollback()
			return ctx.Err()
		case <-abort:
			timer.Stop()
			return ErrRampAborted
		case <-timer.C:
		}
	}

	return r.finishCutover(expectedEpoch, abort)
}

func (r *Router) StartRamp(ctx context.Context) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- r.Ramp(ctx)
		close(done)
	}()
	return done
}

func (r *Router) setWeight(expectedEpoch uint64, weight uint32) (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.state.Load()
	if state.phase != PhaseRamping || state.epoch != expectedEpoch {
		return 0, false
	}
	next := *state
	next.epoch++
	next.newWeight = weight
	r.state.Store(&next)
	return next.epoch, true
}

func (r *Router) checkP99() error {
	stats := r.latencies.snapshot()
	if stats.Count >= r.cfg.MinLatencySamples && stats.P99 > r.cfg.MaxP99 {
		return ErrP99Exceeded
	}
	return nil
}

func (r *Router) finishCutover(expectedEpoch uint64, abort chan struct{}) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-abort:
		return ErrRampAborted
	default:
	}
	state := r.state.Load()
	if state.phase != PhaseRamping || state.epoch != expectedEpoch {
		return ErrRampAborted
	}

	next := *state
	next.epoch++
	next.newWeight = 10000
	next.phase = PhaseNewOnly
	r.state.Store(&next)
	next.old.SetReadOnly()
	r.abort = nil
	r.retentionDeadline = time.Now().Add(r.cfg.Retention)
	r.retentionTimer = time.AfterFunc(r.cfg.Retention, r.retire)
	return nil
}

func (r *Router) retire() {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.state.Load()
	if state.phase != PhaseNewOnly || state.old == nil {
		return
	}
	next := *state
	next.epoch++
	next.old = nil
	next.phase = PhaseRetired
	r.state.Store(&next)
	r.retentionDeadline = time.Time{}
	r.retentionTimer = nil
}

// Rollback returns all traffic to the old view until retention expires.
func (r *Router) Rollback() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.state.Load()
	if state.old == nil {
		return ErrRetentionExpired
	}
	r.signalAbortLocked()
	r.stopRetentionTimerLocked()
	r.retentionDeadline = time.Time{}
	next := *state
	next.epoch++
	next.newWeight = 0
	next.phase = PhaseRolledBack
	r.state.Store(&next)
	return nil
}

func (r *Router) signalAbortLocked() {
	if r.abort != nil {
		close(r.abort)
		r.abort = nil
	}
}

func (r *Router) stopRetentionTimerLocked() {
	if r.retentionTimer != nil {
		r.retentionTimer.Stop()
		r.retentionTimer = nil
	}
}
