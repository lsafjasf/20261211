package timerreconfig

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Scheduler drives a Core on a dedicated wake loop and dispatches callbacks
// through a replaceable worker limiter.
type Scheduler struct {
	options Options
	core    *Core

	params  atomic.Pointer[Parameters]
	limiter atomic.Pointer[callbackLimiter]
	metrics schedulerMetrics

	wake   chan struct{}
	stop   chan struct{}
	closed atomic.Bool

	loopWG     sync.WaitGroup
	callbackWG sync.WaitGroup
	closeOnce  sync.Once
	reconfigMu sync.Mutex
}

// New creates and starts a scheduler.
func New(options Options) (*Scheduler, error) {
	normalized, err := normalizeOptions(options)
	if err != nil {
		return nil, err
	}

	scheduler := &Scheduler{
		options: normalized,
		core:    NewCore(normalized.Initial, normalized.Clock, normalized.Capacity),
		wake:    make(chan struct{}, 1),
		stop:    make(chan struct{}),
	}
	initial := normalized.Initial
	scheduler.params.Store(&initial)
	scheduler.limiter.Store(newCallbackLimiter(initial.WorkerCount))

	scheduler.loopWG.Add(1)
	go scheduler.run()
	scheduler.notify()
	return scheduler, nil
}

// Schedule adds a timer to the current generation.
func (s *Scheduler) Schedule(spec ScheduleSpec, callback Callback) (Handle, error) {
	if s.closed.Load() {
		return 0, ErrSchedulerClosed
	}
	handle, err := s.core.Add(spec, callback)
	if err != nil {
		return 0, err
	}
	s.metrics.scheduled.Add(1)
	s.notify()
	return handle, nil
}

// Cancel deactivates a timer. Canceled timers are never rearmed.
func (s *Scheduler) Cancel(handle Handle) bool {
	if s.closed.Load() {
		return false
	}
	canceled := s.core.Cancel(handle)
	if canceled {
		s.metrics.canceled.Add(1)
		s.notify()
	}
	return canceled
}

// Reconfigure atomically switches timer parameters and callback concurrency.
// Existing active timers keep their identity and are lazily quantized under
// the new resolution.
func (s *Scheduler) Reconfigure(ctx context.Context, next Parameters) (ReconfigReport, error) {
	if err := ctx.Err(); err != nil {
		return ReconfigReport{}, err
	}

	s.reconfigMu.Lock()
	defer s.reconfigMu.Unlock()

	if s.closed.Load() {
		return ReconfigReport{}, ErrSchedulerClosed
	}
	oldPointer := s.params.Load()
	normalized, err := normalizeParameters(next, oldPointer.WorkerCount)
	if err != nil {
		return ReconfigReport{}, err
	}

	startNano := s.options.Clock.NowNano()
	snapshot := s.core.Snapshot()
	generation := snapshot.Generation + 1
	active, migrated := s.core.Reconfigure(normalized, generation)

	s.params.Store(&normalized)
	s.limiter.Store(newCallbackLimiter(normalized.WorkerCount))
	s.metrics.reconfigs.Add(1)
	s.notify()

	duration := time.Duration(s.options.Clock.NowNano() - startNano)
	if duration < 0 {
		duration = 0
	}
	report := ReconfigReport{
		Generation:     generation,
		StartedAt:      time.Unix(0, startNano),
		Duration:       duration,
		ActiveTimers:   active,
		MigratedTimers: migrated,
		OldResolution:  oldPointer.Resolution,
		NewResolution:  normalized.Resolution,
		OldWorkerCount: oldPointer.WorkerCount,
		NewWorkerCount: normalized.WorkerCount,
	}
	if duration > s.options.ReconfigTimeout {
		return report, ErrReconfigTimeout
	}
	return report, nil
}

// Stats returns a consistent snapshot plus callback latency metrics.
func (s *Scheduler) Stats() Stats {
	snapshot := s.core.Snapshot()
	wakeCount := s.metrics.wakeCount.Load()
	startCount := s.metrics.startCount.Load()

	return Stats{
		Generation:   snapshot.Generation,
		ActiveTimers: snapshot.ActiveWaiting + snapshot.Firing,
		FiringTimers: snapshot.Firing,
		Scheduled:    snapshot.Added,
		Fired:        snapshot.Due,
		Canceled:     snapshot.Canceled,
		Completed:    snapshot.Completed,
		Panics:       s.metrics.panics.Load(),
		Reconfigs:    snapshot.Reconfigs,
		WakeMax:      time.Duration(s.metrics.wakeMax.Load()),
		StartMax:     time.Duration(s.metrics.startMax.Load()),
		WakeAvg:      average(s.metrics.wakeSum.Load(), wakeCount),
		StartAvg:     average(s.metrics.startSum.Load(), startCount),
	}
}

// Close stops the scheduler and waits for the wake loop and callbacks.
func (s *Scheduler) Close() error {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		close(s.stop)
	})
	s.loopWG.Wait()
	s.callbackWG.Wait()
	return nil
}

func (s *Scheduler) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) run() {
	defer s.loopWG.Done()

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	for {
		select {
		case <-s.stop:
			return
		case <-s.wake:
		case <-timer.C:
		}

		if s.closed.Load() {
			return
		}
		s.drainDue()
		if s.closed.Load() {
			return
		}

		next, ok := s.core.NextDeadline()
		wait := time.Hour
		if ok {
			wait = time.Duration(next - s.options.Clock.NowNano())
			if wait < 0 {
				wait = 0
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
	}
}

func (s *Scheduler) drainDue() {
	for !s.closed.Load() {
		due, ok := s.core.PopDue()
		if !ok {
			return
		}
		s.dispatch(due)
	}
}

func (s *Scheduler) dispatch(due dueEvent) {
	limiter := s.limiter.Load()
	limiter.acquire()
	s.callbackWG.Add(1)
	go s.invoke(due, limiter)
}

func (s *Scheduler) invoke(due dueEvent, limiter *callbackLimiter) {
	event := due.event
	startedAt := s.options.Clock.NowNano()
	event.StartedAt = startedAt
	event.StartLatency = durationOrZero(startedAt - event.ScheduledAt)

	s.metrics.observeWake(event.WakeLatency)
	s.metrics.observeStart(event.StartLatency)
	s.metrics.fired.Add(1)

	defer func() {
		if recover() != nil {
			s.metrics.panics.Add(1)
		}
		s.core.Complete(event.Handle, s.options.Clock.NowNano())
		limiter.release()
		s.callbackWG.Done()
	}()
	due.callback(event)
}
