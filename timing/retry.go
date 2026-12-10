package timing

import (
	"context"
	"math/rand"
	"sync"
	"time"
)

// Backoff produces exponential retry delays. Sleeping always uses the
// corrected clock, so a wall-clock step cannot shorten a retry.
type Backoff struct {
	Initial time.Duration
	Max     time.Duration
	Factor  float64
	Jitter  float64

	mu       sync.Mutex
	attempts uint64
	rng      *rand.Rand
}

func NewBackoff(initial, max time.Duration, factor, jitter float64) *Backoff {
	if initial <= 0 {
		initial = 50 * time.Millisecond
	}
	if max < initial {
		max = initial
	}
	if factor < 1 {
		factor = 2
	}
	if jitter < 0 {
		jitter = 0
	}
	if jitter > 1 {
		jitter = 1
	}
	return &Backoff{
		Initial: initial,
		Max:     max,
		Factor:  factor,
		Jitter:  jitter,
		rng:     rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

func (b *Backoff) Reset() {
	b.mu.Lock()
	b.attempts = 0
	b.mu.Unlock()
}

// Next returns the next delay and advances the backoff state.
func (b *Backoff) Next() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	delay := float64(b.Initial)
	for i := uint64(0); i < b.attempts && delay < float64(b.Max); i++ {
		delay *= b.Factor
		if delay >= float64(b.Max) {
			break
		}
	}
	if delay > float64(b.Max) {
		delay = float64(b.Max)
	}
	if b.Jitter > 0 {
		spread := delay * b.Jitter
		delay += (b.rng.Float64()*2 - 1) * spread
		if delay < 0 {
			delay = 0
		}
	}
	b.attempts++
	return time.Duration(delay)
}

// Sleep waits for the next backoff interval on the corrected timeline.
func (b *Backoff) Sleep(ctx context.Context, clock *CorrectedClock) error {
	return clock.Sleep(ctx, b.Next())
}
