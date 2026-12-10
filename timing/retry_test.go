package timing

import (
	"context"
	"testing"
	"time"
)

func TestBackoffCaps(t *testing.T) {
	backoff := NewBackoff(10*time.Millisecond, 35*time.Millisecond, 2, 0)
	want := []time.Duration{
		10 * time.Millisecond,
		20 * time.Millisecond,
		35 * time.Millisecond,
		35 * time.Millisecond,
	}
	for i, expected := range want {
		if got := backoff.Next(); got != expected {
			t.Fatalf("attempt %d: got %v, want %v", i, got, expected)
		}
	}
}

func TestBackoffWallJumpDoesNotShorten(t *testing.T) {
	src := newSteppingSource()
	clock := NewCorrectedClock(Options{Source: src})
	backoff := NewBackoff(100*time.Millisecond, time.Second, 2, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	start := time.Now()
	go func() {
		time.Sleep(20 * time.Millisecond)
		src.Jump(-12 * time.Hour)
	}()
	if err := backoff.Sleep(ctx, clock); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 70*time.Millisecond {
		t.Fatalf("backoff completed early after wall jump: %v", elapsed)
	}
}
