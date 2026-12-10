package recovery

import (
	"context"
	"testing"
	"time"
)

func TestTokenBucketThrottles(t *testing.T) {
	// 1000 bytes/sec => 100 bytes should take roughly 100 ms after the
	// initial burst is consumed.
	tb := newTokenBucket(1000)
	ctx := context.Background()

	start := time.Now()
	// First burst (>=4096 floor) is immediate; the next grant beyond burst
	// must wait for refill.
	grant, err := tb.acquire(ctx, 4096)
	if err != nil || grant != 4096 {
		t.Fatalf("initial grant=%d err=%v", grant, err)
	}
	grant, err = tb.acquire(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if grant != 100 {
		t.Fatalf("second grant=%d want 100", grant)
	}
	elapsed := time.Since(start)
	if elapsed < 80*time.Millisecond {
		t.Fatalf("throttle too weak: %s", elapsed)
	}
}

func TestTokenBucketRelease(t *testing.T) {
	tb := newTokenBucket(1000)
	grant, _ := tb.acquire(context.Background(), 100)
	tb.release(grant, 10) // only 10 of 100 granted bytes were used
	if tb.tokens < 89 {
		t.Fatalf("tokens not refunded: %v", tb.tokens)
	}
}

func TestTokenBucketContextCancel(t *testing.T) {
	tb := newTokenBucket(1) // 1 byte/sec, burst floored to 4096
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := tb.acquire(ctx, 4096); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := tb.acquire(ctx, 4096); err == nil {
		t.Fatal("expected context cancellation error")
	}
}
