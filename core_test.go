package timerreconfig

import (
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now int64
}

func (c *fakeClock) NowNano() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now += int64(d)
	c.mu.Unlock()
}

func testParams() Parameters {
	return Parameters{
		Resolution:  time.Millisecond,
		WorkerCount: 4,
		CatchUp:     CatchUpAlign,
	}
}

func TestCoreFireOnceWithoutDuplicates(t *testing.T) {
	clock := &fakeClock{now: time.Unix(100, 0).UnixNano()}
	core := NewCore(testParams(), clock, 4)
	var mu sync.Mutex
	var events []Event

	handle, err := core.Add(ScheduleSpec{At: time.Unix(100, 5_500_000)}, func(event Event) {
		mu.Lock()
		events = append(events, event)
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	if handle != 0 {
		t.Fatalf("first handle = %d, want 0", handle)
	}

	if _, ok := core.PopDue(); ok {
		t.Fatal("timer fired before its deadline")
	}
	next, ok := core.NextDeadline()
	if !ok || next != time.Unix(100, 6_000_000).UnixNano() {
		t.Fatalf("next deadline = %d, %v", next, ok)
	}

	clock.advance(6 * time.Millisecond)
	due, ok := core.PopDue()
	if !ok {
		t.Fatal("timer did not fire")
	}
	if due.event.Handle != handle || due.event.Occurrence != 1 {
		t.Fatalf("unexpected event: %+v", due.event)
	}
	if due.event.ScheduledAt != time.Unix(100, 6_000_000).UnixNano() {
		t.Fatalf("scheduled at = %d", due.event.ScheduledAt)
	}
	due.callback(due.event)
	core.Complete(handle, clock.NowNano())

	if _, ok := core.PopDue(); ok {
		t.Fatal("one-shot timer fired twice")
	}
	core.Complete(handle, clock.NowNano())
	if got := len(events); got != 1 {
		t.Fatalf("callbacks = %d, want 1", got)
	}
}

func TestCoreCancelSurvivesReconfiguration(t *testing.T) {
	clock := &fakeClock{now: 1_000_000}
	core := NewCore(testParams(), clock, 8)

	handle, err := core.Add(ScheduleSpec{Delay: 5 * time.Millisecond}, func(Event) {
		t.Fatal("canceled timer ran")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !core.Cancel(handle) {
		t.Fatal("cancel failed")
	}
	next := testParams()
	next.Resolution = 2 * time.Millisecond
	active, migrated := core.Reconfigure(next, 2)
	if active != 0 || migrated != 0 {
		t.Fatalf("active=%d migrated=%d, want 0", active, migrated)
	}
	clock.advance(20 * time.Millisecond)
	if _, ok := core.PopDue(); ok {
		t.Fatal("canceled timer was reactivated")
	}
	if core.Cancel(handle) {
		t.Fatal("second cancel succeeded")
	}
}

func TestCoreReconfigureAlignsPendingTimer(t *testing.T) {
	clock := &fakeClock{now: 1_000_000}
	core := NewCore(testParams(), clock, 2)
	if _, err := core.Add(ScheduleSpec{Delay: 5_500_000}, func(Event) {}); err != nil {
		t.Fatal(err)
	}

	next := testParams()
	next.Resolution = 2 * time.Millisecond
	core.Reconfigure(next, 2)
	deadline, ok := core.NextDeadline()
	if !ok {
		t.Fatal("missing deadline")
	}
	want := alignUp(clock.NowNano()+5_500_000, 2*time.Millisecond)
	if deadline != want {
		t.Fatalf("deadline = %d, want %d", deadline, want)
	}

	clock.now = want - 1
	if _, ok := core.PopDue(); ok {
		t.Fatal("fired before realigned deadline")
	}
	clock.now = want
	if _, ok := core.PopDue(); !ok {
		t.Fatal("did not fire at realigned deadline")
	}
}

func TestCoreCancelDuringFiringDoesNotRearm(t *testing.T) {
	clock := &fakeClock{now: 1_000_000}
	params := testParams()
	params.Resolution = 0
	core := NewCore(params, clock, 2)
	handle, err := core.Add(ScheduleSpec{Delay: time.Millisecond, Interval: time.Millisecond}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}

	clock.advance(time.Millisecond)
	if _, ok := core.PopDue(); !ok {
		t.Fatal("first occurrence did not fire")
	}
	if !core.Cancel(handle) {
		t.Fatal("cancel of firing timer failed")
	}
	core.Complete(handle, clock.NowNano())
	clock.advance(10 * time.Millisecond)
	if _, ok := core.PopDue(); ok {
		t.Fatal("firing timer was rearmed after cancel")
	}
	snapshot := core.Snapshot()
	if snapshot.Firing != 0 || snapshot.ActiveWaiting != 0 {
		t.Fatalf("state leaked: %+v", snapshot)
	}
}

func TestCorePeriodicCatchUp(t *testing.T) {
	for _, policy := range []CatchUpPolicy{CatchUpAlign, CatchUpImmediate} {
		clock := &fakeClock{now: 1_000_000}
		params := testParams()
		params.Resolution = 0
		params.CatchUp = policy
		core := NewCore(params, clock, 2)
		handle, err := core.Add(ScheduleSpec{Delay: time.Millisecond, Interval: time.Millisecond}, func(Event) {})
		if err != nil {
			t.Fatal(err)
		}

		clock.advance(time.Millisecond)
		if _, ok := core.PopDue(); !ok {
			t.Fatal("first occurrence missing")
		}
		clock.advance(10 * time.Millisecond)
		core.Complete(handle, clock.NowNano())
		next, ok := core.NextDeadline()
		if !ok {
			t.Fatal("periodic timer was not rearmed")
		}
		if policy == CatchUpAlign && next != 13_000_000 {
			t.Fatalf("align deadline = %d, want 13000000", next)
		}
		if policy == CatchUpImmediate && next != 13_000_000 {
			t.Fatalf("immediate deadline = %d, want 13000000", next)
		}
	}
}
