package timing

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Timer uses the corrected clock for its deadline but a real timer only as a
// wake-up hint. If the logical rate changes, it re-evaluates the remaining
// duration instead of expiring early or late.
type Timer struct {
	C <-chan time.Time

	clock    *CorrectedClock
	deadline time.Time
	ch       chan time.Time
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
	fired    atomic.Bool
}

// After returns a channel that receives the corrected time once d has elapsed
// on the logical timeline.
func (c *CorrectedClock) After(d time.Duration) <-chan time.Time {
	return c.NewTimer(d).C
}

func (c *CorrectedClock) NewTimer(d time.Duration) *Timer {
	t := &Timer{
		clock:    c,
		deadline: c.Now().Add(d),
		ch:       make(chan time.Time, 1),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	t.C = t.ch
	if d <= 0 {
		t.fire(c.Now())
		return t
	}
	go t.run()
	return t
}

func (t *Timer) run() {
	defer close(t.done)
	waiter := time.NewTimer(time.Hour)
	if !waiter.Stop() {
		<-waiter.C
	}
	for {
		remaining := t.deadline.Sub(t.clock.Now())
		if remaining <= 0 {
			t.fire(t.clock.Now())
			return
		}

		// The corrected rate is bounded, so the logical remaining duration is
		// also a useful physical wake-up hint. A re-evaluation follows every
		// wake-up, which keeps the timer exact if the rate is adjusted.
		waiter.Reset(remaining)
		select {
		case <-t.stop:
			if !waiter.Stop() {
				select {
				case <-waiter.C:
				default:
				}
			}
			return
		case <-waiter.C:
		}
	}
}

func (t *Timer) fire(now time.Time) {
	if !t.fired.CompareAndSwap(false, true) {
		return
	}
	select {
	case t.ch <- now:
	default:
	}
}

// Stop prevents the timer from firing. It reports false if the timer already
// fired.
func (t *Timer) Stop() bool {
	stopped := false
	t.once.Do(func() {
		stopped = !t.fired.Load()
		close(t.stop)
	})
	return stopped
}

// Sleep blocks for d on the corrected logical timeline.
func (c *CorrectedClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := c.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// WaitForStable applies the post-step hold before a new task may start.
func (c *CorrectedClock) WaitForStable(ctx context.Context) error {
	for {
		d := c.TaskDelay()
		if d <= 0 {
			return nil
		}
		if err := c.Sleep(ctx, d); err != nil {
			return err
		}
	}
}

// WithTimeout is equivalent to context.WithTimeout but derives the deadline
// from the corrected clock. It is unaffected by wall-clock steps.
func (c *CorrectedClock) WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	t := c.NewTimer(d)
	go func() {
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
			cancel()
		}
	}()
	return ctx, cancel
}
