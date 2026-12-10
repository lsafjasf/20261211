package timing

import (
	"fmt"
	"testing"
	"time"
)

func TestLeaseStressAcrossOneThousandJumps(t *testing.T) {
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	src := NewManualSource(base)
	clock := NewCorrectedClock(Options{Source: src})
	store := NewMemoryStore(clock)

	const (
		taskCount = 96
		ttl       = 30 * time.Second
	)
	leases := make([]Lease, taskCount)
	for i := range leases {
		task := fmt.Sprintf("task-%03d", i)
		lease, ok, err := store.TryAcquire(task, "owner", ttl)
		if err != nil || !ok {
			t.Fatalf("initial acquire %s: ok=%v err=%v", task, ok, err)
		}
		leases[i] = lease
	}

	var falseExpiries, duplicateExecutions int
	var maxTaskDelay time.Duration
	steps := []time.Duration{
		time.Hour,
		-3 * time.Hour,
		17 * time.Minute,
		-250 * time.Millisecond,
		36 * time.Hour,
	}

	for jump := 0; jump < 1000; jump++ {
		src.Advance(10*time.Millisecond, steps[jump%len(steps)])
		delay := clock.TaskDelay()
		if delay > maxTaskDelay {
			maxTaskDelay = delay
		}
		if delay > maxTaskHold {
			t.Fatalf("jump %d delayed new tasks by %v", jump, delay)
		}

		for i := range leases {
			lease := leases[i]
			valid, err := store.Valid(lease)
			if err != nil {
				t.Fatal(err)
			}
			if !valid {
				falseExpiries++
				continue
			}
			if jump%25 == 0 {
				_, acquired, err := store.TryAcquire(lease.Task, "intruder", ttl)
				if err != nil {
					t.Fatal(err)
				}
				if acquired {
					duplicateExecutions++
				}
			}
			if jump%100 == 0 {
				next, renewed, err := store.Renew(lease, ttl)
				if err != nil {
					t.Fatal(err)
				}
				if !renewed {
					falseExpiries++
					continue
				}
				leases[i] = next
			}
		}
	}

	if falseExpiries != 0 {
		t.Fatalf("false expiries: %d", falseExpiries)
	}
	if duplicateExecutions != 0 {
		t.Fatalf("duplicate acquisitions: %d", duplicateExecutions)
	}
	if maxTaskDelay > maxTaskHold {
		t.Fatalf("new-task delay %v exceeds 1s budget", maxTaskDelay)
	}

	src.Advance(3*time.Second, 3*time.Second)
	status := clock.Status()
	if status.Recovering || status.NewTaskDelay != 0 {
		t.Fatalf("not recovered after 3s: %+v", status)
	}

	executions := make(map[string]int, taskCount)
	for i, lease := range leases {
		valid, err := store.Valid(lease)
		if err != nil || !valid {
			t.Fatalf("task %d invalid before execution: %v", i, err)
		}
		executions[lease.Task]++
		completed, err := store.Complete(lease.Task, lease)
		if err != nil || !completed {
			t.Fatalf("complete %s: ok=%v err=%v", lease.Task, completed, err)
		}
	}
	for task, count := range executions {
		if count != 1 {
			t.Fatalf("%s executed %d times", task, count)
		}
		lease, acquired, err := store.TryAcquire(task, "late", ttl)
		if err != nil {
			t.Fatal(err)
		}
		if acquired {
			t.Fatalf("%s reacquired after completion: %+v", task, lease)
		}
	}
}

func TestExpiredOwnerIsFenced(t *testing.T) {
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	src := NewManualSource(base)
	clock := NewCorrectedClock(Options{Source: src})
	store := NewMemoryStore(clock)

	lease, ok, err := store.TryAcquire("task", "old", time.Second)
	if err != nil || !ok {
		t.Fatalf("acquire: %v %v", ok, err)
	}

	// A wall step cannot expire the lease, but real monotonic elapsed time can.
	src.Advance(100*time.Millisecond, 24*time.Hour)
	if valid, _ := store.Valid(lease); !valid {
		t.Fatal("wall jump caused a false expiry")
	}
	src.Advance(2*time.Second, 2*time.Second)

	replacement, ok, err := store.TryAcquire("task", "new", time.Second)
	if err != nil || !ok {
		t.Fatalf("replacement acquire: %v %v", ok, err)
	}
	if _, renewed, _ := store.Renew(lease, time.Second); renewed {
		t.Fatal("stale owner renewed")
	}
	if completed, _ := store.Complete("task", lease); completed {
		t.Fatal("stale owner completed")
	}
	if completed, err := store.Complete("task", replacement); err != nil || !completed {
		t.Fatalf("replacement complete: %v %v", completed, err)
	}
}
