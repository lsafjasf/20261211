package timerreconfig

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchedulerReconfigureNoLossOrDuplicates(t *testing.T) {
	options := DefaultOptions()
	options.WorkerCount = 8
	options.Capacity = 512
	options.Initial.WorkerCount = 8
	options.ReconfigTimeout = time.Second

	scheduler, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()

	const timers = 500
	const cancelEvery = 10
	base := time.Now().Add(120 * time.Millisecond)
	handles := make([]Handle, timers)
	canceled := make([]atomic.Bool, timers)
	counts := make([]atomic.Int32, timers)

	for i := range timers {
		handle, scheduleErr := scheduler.Schedule(
			ScheduleSpec{At: base.Add(time.Duration(i) * 100 * time.Microsecond)},
			func(event Event) {
				counts[event.Handle].Add(1)
			},
		)
		if scheduleErr != nil {
			t.Fatal(scheduleErr)
		}
		handles[i] = handle
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	next := Parameters{
		Resolution:  2 * time.Millisecond,
		WorkerCount: 4,
		CatchUp:     CatchUpAlign,
	}
	report, err := scheduler.Reconfigure(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	if report.Generation != 2 || report.NewWorkerCount != 4 {
		t.Fatalf("unexpected report: %+v", report)
	}

	canceledCount := 0
	for i := 0; i < timers; i += cancelEvery {
		canceled[i].Store(true)
		if scheduler.Cancel(handles[i]) {
			canceledCount++
		}
	}

	expected := timers - canceledCount
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stats := scheduler.Stats()
		if int(stats.Completed) == expected {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	total := 0
	missing := 0
	duplicates := 0
	for i := range timers {
		got := int(counts[i].Load())
		total += got
		if canceled[i].Load() {
			if got != 0 {
				t.Fatalf("canceled timer %d ran %d times", i, got)
			}
			continue
		}
		if got == 0 {
			missing++
		}
		if got > 1 {
			duplicates++
		}
	}
	if missing != 0 || duplicates != 0 {
		t.Fatalf("missing=%d duplicates=%d callbacks=%d", missing, duplicates, total)
	}

	stats := scheduler.Stats()
	if stats.Generation != 2 || stats.Reconfigs != 1 {
		t.Fatalf("generation stats: %+v", stats)
	}
	if stats.Scheduled != timers || stats.Canceled != uint64(canceledCount) {
		t.Fatalf("counter stats: %+v", stats)
	}
	if stats.WakeMax > 20*time.Millisecond || stats.StartMax > 20*time.Millisecond {
		t.Fatalf("latency exceeded budget: %+v", stats)
	}
}

func TestSchedulerValidationAndClose(t *testing.T) {
	options := DefaultOptions()
	options.Initial.Resolution = -time.Millisecond
	if _, err := New(options); err != ErrInvalidResolution {
		t.Fatalf("invalid resolution error = %v", err)
	}

	scheduler, err := New(DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := scheduler.Reconfigure(ctx, Parameters{}); err == nil {
		t.Fatal("canceled context was accepted")
	}
	if err := scheduler.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := scheduler.Schedule(ScheduleSpec{Delay: time.Millisecond}, func(Event) {}); err != ErrSchedulerClosed {
		t.Fatalf("schedule after close error = %v", err)
	}
	if scheduler.Cancel(0) {
		t.Fatal("cancel after close succeeded")
	}
}
