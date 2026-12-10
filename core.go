package timerreconfig

import (
	"sync"
	"time"
)

const entryWasFiringMask uint64 = 1 << 40

// Entry is the compact in-memory representation of one timer.
type Entry struct {
	callback Callback
	deadline int64
	interval int64
	meta     uint64
}

func (e *Entry) state() State { return State(e.meta & entryStateMask) }

func (e *Entry) setState(state State) {
	e.meta = (e.meta &^ entryStateMask) | uint64(state)
}

func (e *Entry) occurrence() uint64 {
	return (e.meta & entryOccurrenceMask) >> entryOccurrenceShift
}

func (e *Entry) incrementOccurrence() {
	next := uint32(e.occurrence()) + 1
	e.meta = (e.meta &^ entryOccurrenceMask) | (uint64(next) << entryOccurrenceShift)
}

type dueEvent struct {
	event    Event
	callback Callback
}

// Core owns timer state. It contains no goroutines and can be driven directly
// by tests or embedded in another scheduler loop.
type Core struct {
	mu sync.Mutex

	clock  Clock
	params Parameters
	gen    uint64

	entries []Entry
	heap    timerHeap

	activeWaiting int
	firing        int
	added         uint64
	due           uint64
	canceled      uint64
	completed     uint64
	reconfigs     uint64
}

func makeHandle(index uint32) Handle { return Handle(index) }

// NewCore creates a timer store with preallocated capacity.
func NewCore(params Parameters, clock Clock, capacity int) *Core {
	if clock == nil {
		clock = systemClock{}
	}
	if capacity < 0 {
		capacity = 0
	}
	core := &Core{
		clock:  clock,
		params: params,
		gen:    1,
	}
	core.entries = make([]Entry, 0, capacity)
	core.heap.init(&core.entries, capacity)
	return core
}

// Add schedules a timer and returns a stable handle.
func (c *Core) Add(spec ScheduleSpec, callback Callback) (Handle, error) {
	if callback == nil {
		return 0, ErrNilCallback
	}
	if spec.Delay < 0 || spec.Interval < 0 {
		return 0, ErrInvalidSchedule
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.clock.NowNano()
	requested := resolveFirst(spec, now)
	if spec.Delay < 0 {
		return 0, ErrInvalidDelay
	}

	index := len(c.entries)
	if uint64(uint32(index)) != uint64(index) || uint64(index) > maxTimerCount {
		return 0, ErrTooManyTimers
	}

	entry := Entry{
		callback: callback,
		deadline: alignUp(requested, c.params.Resolution),
		interval: int64(spec.Interval),
		meta:     uint64(StateActive),
	}
	c.entries = append(c.entries, entry)
	c.heap.push(uint32(index))
	c.activeWaiting++
	c.added++
	return makeHandle(uint32(index)), nil
}

// PopDue removes and returns at most one due timer.
func (c *Core) PopDue() (dueEvent, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.clock.NowNano()
	for c.heap.Len() > 0 {
		index := c.heap.indices[0]
		entry := c.heap.entryAt(int(index))

		switch entry.state() {
		case StateCanceled, StateDone, StateFiring:
			c.heap.pop()
			continue
		}

		effective := alignUp(entry.deadline, c.params.Resolution)
		if now < effective {
			return dueEvent{}, false
		}

		c.heap.pop()
		entry.incrementOccurrence()
		entry.setState(StateFiring)
		c.activeWaiting--
		c.firing++
		c.due++

		return dueEvent{
			event: Event{
				Handle:      makeHandle(index),
				Occurrence:  entry.occurrence(),
				Generation:  c.gen,
				ScheduledAt: entry.deadline,
				PoppedAt:    now,
				WakeLatency: durationOrZero(now - effective),
			},
			callback: entry.callback,
		}, true
	}
	return dueEvent{}, false
}

// NextDeadline returns the next effective wake time after applying the
// current resolution lazily.
func (c *Core) NextDeadline() (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for c.heap.Len() > 0 {
		entry := c.heap.entryAt(int(c.heap.indices[0]))
		switch entry.state() {
		case StateCanceled, StateDone, StateFiring:
			c.heap.pop()
			continue
		}
		return alignUp(entry.deadline, c.params.Resolution), true
	}
	return 0, false
}

// Cancel deactivates a timer. A timer already inside its callback is marked
// canceled and is never rearmed.
func (c *Core) Cancel(handle Handle) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	index := uint32(handle)
	if uint64(index) >= uint64(len(c.entries)) {
		return false
	}
	entry := &c.entries[index]
	switch entry.state() {
	case StateActive:
		entry.setState(StateCanceled)
		c.activeWaiting--
		c.canceled++
		return true
	case StateFiring:
		entry.meta |= entryWasFiringMask
		entry.setState(StateCanceled)
		c.canceled++
		return true
	default:
		return false
	}
}

// Complete finishes one callback and optionally rearms a periodic timer.
func (c *Core) Complete(handle Handle, finishedAt int64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	index := uint32(handle)
	if uint64(index) >= uint64(len(c.entries)) {
		return
	}
	entry := &c.entries[index]
	if entry.state() == StateCanceled && entry.meta&entryWasFiringMask != 0 {
		entry.meta &^= entryWasFiringMask
		entry.setState(StateDone)
		if c.firing > 0 {
			c.firing--
		}
		c.completed++
		return
	}
	if entry.state() != StateFiring {
		return
	}

	if c.firing > 0 {
		c.firing--
	}
	c.completed++
	if entry.interval <= 0 {
		entry.setState(StateDone)
		return
	}

	next := entry.deadline + entry.interval
	if finishedAt >= next {
		if c.params.CatchUp == CatchUpImmediate {
			next = finishedAt + entry.interval
		} else {
			elapsed := finishedAt - entry.deadline
			if elapsed < 0 {
				elapsed = 0
			}
			periods := elapsed/entry.interval + 1
			next = entry.deadline + periods*entry.interval
		}
	}
	entry.deadline = alignUp(next, c.params.Resolution)
	entry.setState(StateActive)
	c.activeWaiting++
	c.heap.push(index)
}

// Reconfigure applies a new generation without walking the timer store.
// Deadlines are quantized lazily when they are inspected.
func (c *Core) Reconfigure(params Parameters, generation uint64) (active, migrated int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.params = params
	c.gen = generation
	c.reconfigs++
	return c.activeWaiting + c.firing, c.activeWaiting
}

// Snapshot returns counters and parameters under one lock.
func (c *Core) Snapshot() CoreSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	return CoreSnapshot{
		Generation:    c.gen,
		Params:        c.params,
		ActiveWaiting: c.activeWaiting,
		Firing:        c.firing,
		Added:         c.added,
		Due:           c.due,
		Canceled:      c.canceled,
		Completed:     c.completed,
		Reconfigs:     c.reconfigs,
	}
}

func durationOrZero(v int64) time.Duration {
	if v <= 0 {
		return 0
	}
	return time.Duration(v)
}
