package walfence

import (
	"context"
	"fmt"
	"time"
)

// Fence starts a generation cutover. New commits whose token generation is
// not current are rejected immediately while phase is fencing. The committer
// drains the current group, appends and fsyncs a Fence frame, persists the
// generation manifest, and publishes the new generation.
//
// The measured RejectWindowMS is the time from entering the fencing phase
// until the new generation is published. The acceptance gate requires this to
// stay below the short-switch budget and the whole fence to take effect well
// within two seconds.
func (s *Store) Fence(ctx context.Context, reason string) (FenceResult, error) {
	if reason == "" {
		reason = "generation-migration"
	}
	s.fenceMu.Lock()
	defer s.fenceMu.Unlock()

	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		return FenceResult{}, ErrClosed
	}
	if s.phase == phaseFencing {
		s.stateMu.Unlock()
		return FenceResult{}, ErrFenceInProgress
	}
	oldGeneration := s.generation
	newGeneration := oldGeneration + 1
	s.phase = phaseFencing
	startedAt := time.Now()
	s.stateMu.Unlock()

	request := &fenceCall{
		oldGen:    oldGeneration,
		newGen:    newGeneration,
		startedAt: startedAt,
		reason:    reason,
		res:       make(chan FenceResult, 1),
	}

	select {
	case s.fenceCh <- request:
	case <-s.closedCh:
		s.rollbackFence(oldGeneration)
		return FenceResult{}, ErrClosed
	case <-ctx.Done():
		return FenceResult{}, ctx.Err()
	}

	select {
	case result := <-request.res:
		if result.Err != nil {
			s.rollbackFence(oldGeneration)
			return FenceResult{}, fmt.Errorf("generation fence failed: %w", result.Err)
		}
		return result, nil
	case <-ctx.Done():
		return FenceResult{}, ctx.Err()
	}
}

func (s *Store) rollbackFence(oldGeneration uint64) {
	s.stateMu.Lock()
	if s.phase == phaseFencing && s.generation == oldGeneration {
		s.phase = phaseActive
	}
	s.stateMu.Unlock()
}

// WaitForFence is a small helper for tests that need to observe the current
// generation without taking the fence lock.
func (s *Store) WaitForGeneration(ctx context.Context, want uint64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s.Generation() == want && s.Phase() == "active" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return fmt.Errorf("timed out waiting for generation %d", want)
}
