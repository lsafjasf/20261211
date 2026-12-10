// Package logdir provides an append-only segmented log with preallocated
// rollover. Successful appends are durable and survive process crashes.
package logdir

import (
	"errors"
	"fmt"
	"time"
)

const (
	DefaultSegmentSize     int64 = 4 << 20
	DefaultRollAt                = 0.90
	DefaultPreallocAt            = 0.80
	DefaultRetainSegments        = 64
	DefaultMaxExtraRatio         = 0.05
	DefaultPreallocRetries       = 12
)

var (
	ErrClosed           = errors.New("logdir: log is closed")
	ErrLocked           = errors.New("logdir: log directory is already open")
	ErrRecordTooLarge   = errors.New("logdir: record exceeds segment capacity")
	ErrPreallocation    = errors.New("logdir: next segment preallocation failed")
	ErrCorruptManifest  = errors.New("logdir: corrupt manifest")
	ErrInvalidConfig    = errors.New("logdir: invalid config")
	ErrSegmentTruncated = errors.New("logdir: segment is shorter than its committed size")
)

// Config controls segment size, proactive rollover, retention and durability.
// Zero values are replaced by the package defaults.
type Config struct {
	Dir string

	// SegmentSize is the physical capacity reserved for every segment.
	SegmentSize int64
	// RollAt is the fraction of SegmentSize at which a new segment is used.
	RollAt float64
	// PreallocAt is the fraction at which the successor is prepared.
	PreallocAt float64
	// RetainSegments caps the number of live segments. Negative means no cap.
	RetainSegments int
	// RetainBytes caps the approximate live payload. Zero means no byte cap.
	RetainBytes int64
	// MaxExtraRatio bounds metadata plus reclaimable segment tails relative to
	// live payload once the log has enough segments for a stable ratio.
	MaxExtraRatio float64
	// PreallocRetries is the number of allocation attempts before append stalls.
	PreallocRetries int
	// PreallocRetryDelay is the pause between allocation attempts.
	PreallocRetryDelay time.Duration
}

func (c *Config) normalize() error {
	if c.Dir == "" {
		return fmt.Errorf("%w: Dir is required", ErrInvalidConfig)
	}
	if c.SegmentSize == 0 {
		c.SegmentSize = DefaultSegmentSize
	}
	if c.SegmentSize < 64<<10 {
		return fmt.Errorf("%w: SegmentSize must be at least 64 KiB", ErrInvalidConfig)
	}
	if c.RollAt == 0 {
		c.RollAt = DefaultRollAt
	}
	if c.RollAt < 0.5 || c.RollAt >= 1 {
		return fmt.Errorf("%w: RollAt must be in [0.5, 1)", ErrInvalidConfig)
	}
	if c.PreallocAt == 0 {
		c.PreallocAt = DefaultPreallocAt
	}
	if c.PreallocAt <= 0 || c.PreallocAt > c.RollAt {
		return fmt.Errorf("%w: PreallocAt must be in (0, RollAt]", ErrInvalidConfig)
	}
	if c.RetainSegments == 0 {
		c.RetainSegments = DefaultRetainSegments
	}
	if c.RetainBytes < 0 {
		return fmt.Errorf("%w: RetainBytes cannot be negative", ErrInvalidConfig)
	}
	if c.MaxExtraRatio == 0 {
		c.MaxExtraRatio = DefaultMaxExtraRatio
	}
	if c.MaxExtraRatio < 0 || c.MaxExtraRatio >= 1 {
		return fmt.Errorf("%w: MaxExtraRatio must be in [0, 1)", ErrInvalidConfig)
	}
	if c.PreallocRetries == 0 {
		c.PreallocRetries = DefaultPreallocRetries
	}
	if c.PreallocRetries < 1 {
		return fmt.Errorf("%w: PreallocRetries must be positive", ErrInvalidConfig)
	}
	if c.PreallocRetryDelay == 0 {
		c.PreallocRetryDelay = 10 * time.Millisecond
	}
	if c.PreallocRetryDelay < 0 {
		return fmt.Errorf("%w: PreallocRetryDelay cannot be negative", ErrInvalidConfig)
	}
	return nil
}

func (c Config) rollLimit() int64 {
	return int64(float64(c.SegmentSize) * c.RollAt)
}

func (c Config) preallocLimit() int64 {
	return int64(float64(c.SegmentSize) * c.PreallocAt)
}
