// Package timing provides drift-corrected, monotonic timing primitives for
// leases, retries, and timeouts that are shared across processes.
package timing

import (
	"math"
	"sync"
	"time"
)

const (
	defaultJumpThreshold = 250 * time.Millisecond
	defaultJumpHold      = 500 * time.Millisecond
	defaultMaxDriftPPM   = 50_000.0
	defaultSampleWindow  = 64
	maxTaskHold          = time.Second
)

// Options configures the online drift correction loop.
type Options struct {
	Source Source

	// WallJumpThreshold is the wall-vs-monotonic discrepancy that is treated
	// as a clock step. Steps are observed but never applied to logical time.
	WallJumpThreshold time.Duration

	// JumpHold pauses new task starts briefly after a step so peers can notice
	// it before making ownership decisions. It is capped at one second.
	JumpHold time.Duration

	// MaxDriftPPM bounds how much the effective logical rate may differ from
	// real time. The default is 5% (50,000 ppm).
	MaxDriftPPM float64

	// SampleWindow is the number of reference samples used by the regression.
	SampleWindow int

	// StepThreshold rejects reference samples whose offset differs by more
	// than this amount after the initial calibration. A rejected sample cannot
	// move logical time and therefore cannot expire a lease early.
	StepThreshold time.Duration
}

// ReferenceSample is an NTP-style observation of a shared reference clock.
// Remote is the reference timestamp associated with the request/reply pair.
type ReferenceSample struct {
	Remote   time.Time
	Sent     time.Duration
	Received time.Duration
}

// ClockStatus is an inexpensive snapshot for health checks and metrics.
type ClockStatus struct {
	Now               time.Time
	DriftPPM          float64
	EffectivePPM      float64
	WallOffset        time.Duration
	Jumps             uint64
	Recovering        bool
	RecoveryRemaining time.Duration
	NewTaskDelay      time.Duration
	AcceptedSamples   uint64
	RejectedSamples   uint64
}

type driftSample struct {
	at     time.Duration
	target time.Time
	rtt    time.Duration
}

// CorrectedClock converts a local monotonic reading into a continuous logical
// timeline. Wall time is used only to detect steps; it is never the source of
// a deadline. Reference samples estimate drift and correct it with a bounded
// rate adjustment instead of a time step.
type CorrectedClock struct {
	src  Source
	opts Options

	mu            sync.Mutex
	anchorLogical time.Time
	anchorMono    time.Duration
	rate          float64
	baseRate      float64
	lastNow       time.Time
	lastWall      time.Time
	lastMono      time.Duration
	jumpMono      time.Duration
	recoveryEnd   time.Duration
	jumps         uint64
	accepted      uint64
	rejected      uint64
	samples       []driftSample
}

// NewCorrectedClock creates a clock. The initial logical value is the local
// wall time but all subsequent movement is derived from the monotonic source.
func NewCorrectedClock(opts Options) *CorrectedClock {
	if opts.Source == nil {
		opts.Source = RealSource()
	}
	if opts.WallJumpThreshold <= 0 {
		opts.WallJumpThreshold = defaultJumpThreshold
	}
	if opts.JumpHold <= 0 {
		opts.JumpHold = defaultJumpHold
	}
	if opts.JumpHold > maxTaskHold {
		opts.JumpHold = maxTaskHold
	}
	if opts.MaxDriftPPM <= 0 || opts.MaxDriftPPM > 200_000 {
		opts.MaxDriftPPM = defaultMaxDriftPPM
	}
	if opts.SampleWindow < 8 {
		opts.SampleWindow = defaultSampleWindow
	}
	if opts.StepThreshold <= 0 {
		opts.StepThreshold = 2 * time.Second
	}

	mono := opts.Source.Mono()
	wall := opts.Source.Wall()
	return &CorrectedClock{
		src:           opts.Source,
		opts:          opts,
		anchorLogical: wall,
		anchorMono:    mono,
		rate:          1,
		baseRate:      1,
		lastNow:       wall,
		lastWall:      wall,
		lastMono:      mono,
	}
}

// Now returns the continuous, drift-corrected logical time.
func (c *CorrectedClock) Now() time.Time {
	mono := c.src.Mono()
	wall := c.src.Wall()

	c.mu.Lock()
	defer c.mu.Unlock()
	c.detectJumpLocked(mono, wall)
	return c.nowLocked(mono)
}

// TaskDelay reports how long a new task should wait after a detected wall
// step. It is always at most one second.
func (c *CorrectedClock) TaskDelay() time.Duration {
	mono := c.src.Mono()
	wall := c.src.Wall()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.detectJumpLocked(mono, wall)
	if mono >= c.recoveryEnd {
		return 0
	}
	remaining := c.recoveryEnd - mono
	if remaining > maxTaskHold {
		return maxTaskHold
	}
	return remaining
}

// Status returns the current correction state.
func (c *CorrectedClock) Status() ClockStatus {
	mono := c.src.Mono()
	wall := c.src.Wall()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.detectJumpLocked(mono, wall)
	now := c.nowLocked(mono)
	var remaining time.Duration
	if mono < c.recoveryEnd {
		remaining = c.recoveryEnd - mono
	}
	return ClockStatus{
		Now:               now,
		DriftPPM:          (c.baseRate - 1) * 1_000_000,
		EffectivePPM:      (c.rate - 1) * 1_000_000,
		WallOffset:        now.Sub(wall),
		Jumps:             c.jumps,
		Recovering:        remaining > 0,
		RecoveryRemaining: remaining,
		NewTaskDelay:      minDuration(remaining, maxTaskHold),
		AcceptedSamples:   c.accepted,
		RejectedSamples:   c.rejected,
	}
}

// Observe feeds a reference-clock sample into the online estimator. The
// first sample anchors the logical epoch; later large offsets are treated as
// untrusted and are rejected rather than stepped into active deadlines.
func (c *CorrectedClock) Observe(sample ReferenceSample) bool {
	if sample.Remote.IsZero() {
		return false
	}
	if sample.Received < sample.Sent {
		return false
	}
	rtt := sample.Received - sample.Sent
	target := sample.Remote.Add(rtt / 2)

	c.mu.Lock()
	defer c.mu.Unlock()
	local := c.nowLocked(sample.Received)
	err := target.Sub(local)

	if c.accepted == 0 {
		// This is startup calibration, before callers should create leases.
		c.anchorLogical = target
		c.anchorMono = sample.Received
		c.rate, c.baseRate = 1, 1
		c.lastNow = target
		c.accepted = 1
		c.samples = append(c.samples, driftSample{at: sample.Received, target: target, rtt: rtt})
		return true
	}
	if absDuration(err) > c.opts.StepThreshold {
		c.rejected++
		return false
	}

	c.accepted++
	c.samples = append(c.samples, driftSample{
		at:     sample.Received,
		target: target,
		rtt:    rtt,
	})
	if len(c.samples) > c.opts.SampleWindow {
		c.samples = c.samples[len(c.samples)-c.opts.SampleWindow:]
	}

	rateEstimate := c.estimateDriftLocked()
	maxPPM := c.opts.MaxDriftPPM
	base := clampFloat(rateEstimate, 1-maxPPM/1e6, 1+maxPPM/1e6)

	// Correct residual offset over a two-second horizon, still within the
	// configured rate bound. Re-anchoring keeps Now continuous.
	correction := clampFloat(float64(err)/float64(2*time.Second), -maxPPM/1e6, maxPPM/1e6)
	effective := clampFloat(base+correction, 1-maxPPM/1e6, 1+maxPPM/1e6)

	current := c.nowLocked(sample.Received)
	c.anchorLogical = current
	c.anchorMono = sample.Received
	c.baseRate = base
	c.rate = effective
	c.lastNow = current
	return true
}

func (c *CorrectedClock) detectJumpLocked(mono time.Duration, wall time.Time) {
	wallDelta := wall.Sub(c.lastWall)
	monoDelta := mono - c.lastMono
	if c.lastWall.IsZero() || monoDelta < 0 {
		c.lastWall, c.lastMono = wall, mono
		return
	}
	step := wallDelta - monoDelta
	if absDuration(step) > c.opts.WallJumpThreshold {
		c.jumps++
		c.jumpMono = mono
		c.recoveryEnd = mono + c.opts.JumpHold
	}
	c.lastWall, c.lastMono = wall, mono
}

func (c *CorrectedClock) nowLocked(mono time.Duration) time.Time {
	if mono < c.anchorMono {
		// Sources are required to be monotonic. A regression here would
		// otherwise be able to move logical time backwards.
		mono = c.anchorMono
	}
	elapsed := time.Duration(float64(mono-c.anchorMono) * c.rate)
	now := c.anchorLogical.Add(elapsed)
	if now.Before(c.lastNow) {
		now = c.lastNow
	} else {
		c.lastNow = now
	}
	return now
}

func (c *CorrectedClock) estimateDriftLocked() float64 {
	if len(c.samples) < 8 {
		return 0
	}
	span := c.samples[len(c.samples)-1].at - c.samples[0].at
	if span < 100*time.Millisecond {
		return 0
	}

	originAt := c.samples[0].at
	originTarget := c.samples[0].target
	var sx, sy, sxx, sxy float64
	n := float64(len(c.samples))
	for _, s := range c.samples {
		x := float64(s.at - originAt)
		y := float64(s.target.Sub(originTarget))
		sx += x
		sy += y
		sxx += x * x
		sxy += x * y
	}
	den := n*sxx - sx*sx
	if den == 0 || math.IsNaN(den) {
		return 0
	}
	slope := (n*sxy - sx*sy) / den
	if math.IsNaN(slope) || math.IsInf(slope, 0) {
		return 0
	}
	return slope
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func absDuration(v time.Duration) time.Duration {
	if v < 0 {
		return -v
	}
	return v
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
