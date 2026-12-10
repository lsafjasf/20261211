package timing

import (
	"sync"
	"time"
)

// Source exposes the two local time bases used by CorrectedClock.
// Mono must be non-decreasing, while Wall may jump in either direction.
type Source interface {
	Wall() time.Time
	Mono() time.Duration
}

type realSource struct {
	start time.Time
}

// RealSource is suitable for production use. Mono is the operating-system
// monotonic clock on supported platforms, so it is shared by processes on the
// same host and is unaffected by wall-clock steps.
func RealSource() Source {
	return &realSource{start: time.Now()}
}

func (s *realSource) Wall() time.Time { return time.Now() }

func (s *realSource) Mono() time.Duration {
	return systemMono(s.start)
}

// ManualSource is a deterministic source for tests and simulations.
type ManualSource struct {
	mu   sync.RWMutex
	wall time.Time
	mono time.Duration
}

func NewManualSource(wall time.Time) *ManualSource {
	return &ManualSource{wall: wall}
}

func (s *ManualSource) Wall() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.wall
}

func (s *ManualSource) Mono() time.Duration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.mono
}

// Advance moves monotonic time and, independently, wall time.
func (s *ManualSource) Advance(mono, wall time.Duration) {
	s.mu.Lock()
	s.mono += mono
	s.wall = s.wall.Add(wall)
	s.mu.Unlock()
}

// JumpWall applies a wall-clock step without moving monotonic time.
func (s *ManualSource) JumpWall(delta time.Duration) {
	s.Advance(0, delta)
}
