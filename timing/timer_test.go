package timing

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type steppingSource struct {
	start  time.Time
	offset atomic.Int64
}

func newSteppingSource() *steppingSource {
	return &steppingSource{start: time.Now()}
}

func (s *steppingSource) Wall() time.Time {
	return time.Now().Add(time.Duration(s.offset.Load()))
}

func (s *steppingSource) Mono() time.Duration {
	return systemMono(s.start)
}

func (s *steppingSource) Jump(d time.Duration) {
	s.offset.Add(int64(d))
}

func TestTimerWallJumpDoesNotExpireEarly(t *testing.T) {
	src := newSteppingSource()
	clock := NewCorrectedClock(Options{Source: src})
	timer := clock.NewTimer(120 * time.Millisecond)
	start := time.Now()

	go func() {
		time.Sleep(20 * time.Millisecond)
		src.Jump(time.Hour)
		time.Sleep(20 * time.Millisecond)
		src.Jump(-2 * time.Hour)
	}()

	select {
	case <-timer.C:
		if elapsed := time.Since(start); elapsed < 90*time.Millisecond {
			t.Fatalf("timer fired early after wall jump: %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timer did not fire")
	}
}

func TestTimeoutWallJumpDoesNotCancelEarly(t *testing.T) {
	src := newSteppingSource()
	clock := NewCorrectedClock(Options{Source: src})
	ctx, cancel := clock.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()

	go func() {
		time.Sleep(20 * time.Millisecond)
		src.Jump(6 * time.Hour)
	}()

	select {
	case <-ctx.Done():
		if elapsed := time.Since(start); elapsed < 70*time.Millisecond {
			t.Fatalf("timeout canceled early after wall jump: %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout never fired")
	}
}
