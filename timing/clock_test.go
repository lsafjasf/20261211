package timing

import (
	"testing"
	"time"
)

func TestClockIgnoresOneThousandWallJumps(t *testing.T) {
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	src := NewManualSource(base)
	clock := NewCorrectedClock(Options{Source: src})

	start := clock.Now()
	jumps := []time.Duration{
		time.Hour,
		-2 * time.Hour,
		17 * time.Minute,
		-45 * time.Second,
		26 * time.Hour,
	}
	for i := 0; i < 1000; i++ {
		src.Advance(7*time.Millisecond, jumps[i%len(jumps)])
		now := clock.Now()
		want := start.Add(time.Duration(i+1) * 7 * time.Millisecond)
		if delta := now.Sub(want); absDuration(delta) > time.Millisecond {
			t.Fatalf("jump %d moved logical time by %v", i, delta)
		}
		if delay := clock.TaskDelay(); delay < 0 || delay > maxTaskHold {
			t.Fatalf("jump %d produced task delay %v", i, delay)
		}
	}

	status := clock.Status()
	if status.Jumps != 1000 {
		t.Fatalf("detected %d jumps, want 1000", status.Jumps)
	}
	if !status.Recovering || status.NewTaskDelay > maxTaskHold {
		t.Fatalf("unexpected recovery state: %+v", status)
	}

	src.Advance(3*time.Second, 3*time.Second)
	status = clock.Status()
	if status.Recovering || status.NewTaskDelay != 0 {
		t.Fatalf("clock did not recover within 3s: %+v", status)
	}
}

func TestDriftIsEstimatedOnline(t *testing.T) {
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	src := NewManualSource(base)
	clock := NewCorrectedClock(Options{
		Source:        src,
		StepThreshold: 10 * time.Second,
	})

	// Startup calibration.
	clock.Observe(ReferenceSample{Remote: base, Sent: 0, Received: 0})
	const drift = 0.002 // reference runs 2000 ppm fast
	step := 10 * time.Millisecond
	for i := 1; i <= 240; i++ {
		src.Advance(step, step)
		mono := time.Duration(i) * step
		reference := base.Add(time.Duration(float64(mono) * (1 + drift)))
		if !clock.Observe(ReferenceSample{
			Remote:   reference,
			Sent:     mono,
			Received: mono,
		}) {
			t.Fatalf("sample %d rejected", i)
		}
	}

	status := clock.Status()
	if status.DriftPPM < 1500 || status.DriftPPM > 2500 {
		t.Fatalf("estimated drift %.1f ppm, want about 2000", status.DriftPPM)
	}
	referenceNow := base.Add(time.Duration(float64(src.Mono()) * (1 + drift)))
	if delta := clock.Now().Sub(referenceNow); absDuration(delta) > 5*time.Millisecond {
		t.Fatalf("corrected time differs from reference by %v", delta)
	}
}

func TestRejectedStepDoesNotMoveDeadline(t *testing.T) {
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	src := NewManualSource(base)
	clock := NewCorrectedClock(Options{Source: src})
	clock.Observe(ReferenceSample{Remote: base})

	before := clock.Now()
	ok := clock.Observe(ReferenceSample{
		Remote:   base.Add(time.Hour),
		Sent:     0,
		Received: 0,
	})
	if ok {
		t.Fatal("one-hour reference step was accepted")
	}
	if after := clock.Now(); !after.Equal(before) {
		t.Fatalf("rejected sample moved time from %v to %v", before, after)
	}
	if status := clock.Status(); status.RejectedSamples != 1 {
		t.Fatalf("rejected samples = %d", status.RejectedSamples)
	}
}
