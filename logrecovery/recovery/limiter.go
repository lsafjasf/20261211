package recovery

import (
	"context"
	"sync"
	"time"
)

// tokenBucket is a context-aware byte-rate limiter. Tokens refill at
// bytesPerSec with a bounded burst, keeping recovery I/O at or below the
// configured fraction of the measured unthrottled baseline.
type tokenBucket struct {
	mu         sync.Mutex
	rate       float64 // bytes per second
	burst      float64
	tokens     float64
	lastRefill time.Time
}

func newTokenBucket(bytesPerSec float64) *tokenBucket {
	now := time.Now()
	burst := bytesPerSec / 20 // up to 50 ms of burst
	if burst < 4096 {
		burst = 4096
	}
	return &tokenBucket{rate: bytesPerSec, burst: burst, tokens: burst, lastRefill: now}
}

func (t *tokenBucket) refill(now time.Time) {
	elapsed := now.Sub(t.lastRefill).Seconds()
	if elapsed <= 0 {
		return
	}
	t.tokens += elapsed * t.rate
	if t.tokens > t.burst {
		t.tokens = t.burst
	}
	t.lastRefill = now
}

// acquire blocks until up to n tokens are available, returning the granted
// amount (capped at the burst capacity). Callers charge actual bytes via
// release, so short reads and EOF never over-bill a small WAL.
func (t *tokenBucket) acquire(ctx context.Context, n int) (int, error) {
	want := float64(n)
	if want > t.burst {
		want = t.burst
	}
	for {
		t.mu.Lock()
		t.refill(time.Now())
		if t.tokens >= want {
			t.tokens -= want
			t.mu.Unlock()
			return int(want), nil
		}
		need := want - t.tokens
		delay := time.Duration(need / t.rate * float64(time.Second))
		t.mu.Unlock()
		if delay < time.Millisecond {
			delay = time.Millisecond
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(delay):
		}
	}
}

// release returns unused tokens after a short read.
func (t *tokenBucket) release(granted, used int) {
	if used >= granted {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tokens += float64(granted - used)
	if t.tokens > t.burst {
		t.tokens = t.burst
	}
}
