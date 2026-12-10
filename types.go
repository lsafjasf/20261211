package timerreconfig

import (
	"errors"
	"runtime"
	"time"
)

// Clock supplies monotonic wall-clock nanoseconds to the scheduler.
type Clock interface {
	NowNano() int64
}

type systemClock struct{}

func (systemClock) NowNano() int64 { return time.Now().UnixNano() }

// Handle identifies a scheduled timer.
type Handle uint64

// Callback runs when a timer becomes due.
type Callback func(Event)

type State uint8

const (
	StateActive State = iota + 1
	StateFiring
	StateCanceled
	StateDone
)

type CatchUpPolicy uint8

const (
	CatchUpAlign CatchUpPolicy = iota + 1
	CatchUpImmediate
)

const (
	entryStateMask       uint64 = 0xff
	entryOccurrenceShift        = 8
	entryOccurrenceMask  uint64 = 0xffffffff00
	maxTimerCount               = uint64(^uint32(0))
	maxResolution               = 20 * time.Millisecond
	maxWorkers                  = 256
)

// Event is delivered with every due timer.
type Event struct {
	Handle       Handle
	Occurrence   uint64
	Generation   uint64
	RequestedAt  int64
	ScheduledAt  int64
	PoppedAt     int64
	StartedAt    int64
	WakeLatency  time.Duration
	StartLatency time.Duration
}

// Parameters control timing precision, callback concurrency, and catch-up.
type Parameters struct {
	Resolution  time.Duration
	WorkerCount int
	CatchUp     CatchUpPolicy
}

// ScheduleSpec describes a one-shot timer or the first occurrence of a
// periodic timer. At takes precedence over Delay when both are set.
type ScheduleSpec struct {
	Delay    time.Duration
	At       time.Time
	Interval time.Duration
}

// Options configure a Scheduler.
type Options struct {
	Clock           Clock
	WorkerCount     int
	Capacity        int
	Initial         Parameters
	ReconfigTimeout time.Duration
}

// CoreSnapshot is a consistent view of the timer store.
type CoreSnapshot struct {
	Generation    uint64
	Params        Parameters
	ActiveWaiting int
	Firing        int
	Added         uint64
	Due           uint64
	Canceled      uint64
	Completed     uint64
	Reconfigs     uint64
}

// ReconfigReport describes one completed parameter switch.
type ReconfigReport struct {
	Generation     uint64
	StartedAt      time.Time
	Duration       time.Duration
	ActiveTimers   int
	MigratedTimers int
	OldResolution  time.Duration
	NewResolution  time.Duration
	OldWorkerCount int
	NewWorkerCount int
}

// Stats is a point-in-time scheduler snapshot.
type Stats struct {
	Generation   uint64
	ActiveTimers int
	FiringTimers int
	Scheduled    uint64
	Fired        uint64
	Canceled     uint64
	Completed    uint64
	Panics       uint64
	Reconfigs    uint64
	WakeMax      time.Duration
	StartMax     time.Duration
	WakeAvg      time.Duration
	StartAvg     time.Duration
}

var (
	ErrInvalidResolution  = errors.New("timerreconfig: resolution must be non-negative")
	ErrResolutionTooLarge = errors.New("timerreconfig: resolution must not exceed 20ms")
	ErrInvalidWorkerCount = errors.New("timerreconfig: worker count must be non-negative")
	ErrInvalidDelay       = errors.New("timerreconfig: delay must not be negative")
	ErrInvalidSchedule    = errors.New("timerreconfig: invalid timer schedule")
	ErrNilCallback        = errors.New("timerreconfig: callback must not be nil")
	ErrTooManyTimers      = errors.New("timerreconfig: more than 2^32-1 timers")
	ErrSchedulerClosed    = errors.New("timerreconfig: scheduler is closed")
	ErrReconfigTimeout    = errors.New("timerreconfig: reconfiguration exceeded 8s budget")
)

func defaultWorkerCount() int {
	n := runtime.GOMAXPROCS(0) * 2
	if n < 8 {
		return 8
	}
	if n > 64 {
		return 64
	}
	return n
}

func normalizeParameters(p Parameters, fallbackWorkers int) (Parameters, error) {
	if p.Resolution < 0 {
		return Parameters{}, ErrInvalidResolution
	}
	if p.Resolution > maxResolution {
		return Parameters{}, ErrResolutionTooLarge
	}
	if p.WorkerCount < 0 {
		return Parameters{}, ErrInvalidWorkerCount
	}
	if p.WorkerCount == 0 {
		p.WorkerCount = fallbackWorkers
	}
	if p.WorkerCount > maxWorkers {
		p.WorkerCount = maxWorkers
	}
	if p.CatchUp == 0 {
		p.CatchUp = CatchUpAlign
	}
	return p, nil
}

func normalizeOptions(o Options) (Options, error) {
	if o.Clock == nil {
		o.Clock = systemClock{}
	}
	if o.WorkerCount <= 0 {
		o.WorkerCount = defaultWorkerCount()
	}
	if o.WorkerCount > maxWorkers {
		o.WorkerCount = maxWorkers
	}
	if o.Capacity < 0 {
		o.Capacity = 0
	}
	if o.ReconfigTimeout <= 0 {
		o.ReconfigTimeout = 8 * time.Second
	}
	initial, err := normalizeParameters(o.Initial, o.WorkerCount)
	if err != nil {
		return Options{}, err
	}
	o.Initial = initial
	o.WorkerCount = initial.WorkerCount
	return o, nil
}

// DefaultOptions returns balanced defaults for general-purpose scheduling.
func DefaultOptions() Options {
	workers := defaultWorkerCount()
	return Options{
		Clock:       systemClock{},
		WorkerCount: workers,
		Initial: Parameters{
			Resolution:  time.Millisecond,
			WorkerCount: workers,
			CatchUp:     CatchUpAlign,
		},
		ReconfigTimeout: 8 * time.Second,
	}
}

func alignUp(t int64, resolution time.Duration) int64 {
	r := int64(resolution)
	if r <= 0 {
		return t
	}
	return (t + r - 1) / r * r
}

func resolveFirst(spec ScheduleSpec, now int64) int64 {
	if !spec.At.IsZero() {
		return spec.At.UnixNano()
	}
	return now + int64(spec.Delay)
}
