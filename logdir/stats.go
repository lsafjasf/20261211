package logdir

import (
	"os"
	"path/filepath"
)

// Stats is a point-in-time view of rollover, allocation and disk accounting.
// DurableBytes counts committed record payload only. ExtraDiskBytes counts
// reclaimable tails and manifest metadata, but not the preallocated successor
// segment: that successor is part of the live log capacity and becomes active
// at the next roll.
type Stats struct {
	ActiveSegment         uint64
	ActiveBytes           int64
	ActiveCapacity        int64
	DurableBytes          int64
	ExtraDiskBytes        int64
	ExtraDiskRatio        float64
	SpareCapacity         int64
	PhysicalBytes         int64
	PhysicalOverheadRatio float64
	RetainedSegments      int
	Rolls                 uint64
	ReclaimedSegments     uint64

	PreallocAttempts     uint64
	PreallocSuccesses    uint64
	PreallocFailures     uint64
	PreallocSuccessRatio float64
	LastPreallocError    string

	RecoveryNanos int64
}

// Stats returns a consistent snapshot of counters and disk usage.
func (l *Log) Stats() Stats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.statsLocked()
}

func (l *Log) statsLocked() Stats {
	s := Stats{
		ActiveSegment:     l.currentID,
		ActiveBytes:       l.currentBytes,
		ActiveCapacity:    l.cfg.SegmentSize,
		RetainedSegments:  len(l.segments),
		Rolls:             l.stats.Rolls,
		ReclaimedSegments: l.stats.ReclaimedSegments,
		PreallocAttempts:  l.stats.PreallocAttempts,
		PreallocSuccesses: l.stats.PreallocSuccesses,
		PreallocFailures:  l.stats.PreallocFailures,
		LastPreallocError: l.stats.LastPreallocError,
		RecoveryNanos:     l.stats.RecoveryNanos,
		SpareCapacity:     l.cfg.SegmentSize,
	}
	if l.spare == nil {
		s.SpareCapacity = 0
	}
	for i := range l.segments {
		ref := &l.segments[i]
		s.DurableBytes += ref.bytes
		size := ref.bytes
		if info, err := os.Stat(filepath.Join(l.cfg.Dir, segmentName(ref.id))); err == nil {
			size = info.Size()
		}
		if size > ref.bytes {
			s.ExtraDiskBytes += size - ref.bytes
		}
	}
	if info, err := os.Stat(filepath.Join(l.cfg.Dir, manifestName)); err == nil {
		s.ExtraDiskBytes += info.Size()
	}
	s.PhysicalBytes = s.DurableBytes + s.ExtraDiskBytes + s.SpareCapacity
	if s.DurableBytes > 0 {
		s.ExtraDiskRatio = float64(s.ExtraDiskBytes) / float64(s.DurableBytes)
		overhead := s.PhysicalBytes - s.DurableBytes
		s.PhysicalOverheadRatio = float64(overhead) / float64(s.DurableBytes)
	}
	if s.PreallocAttempts > 0 {
		s.PreallocSuccessRatio = float64(s.PreallocSuccesses) / float64(s.PreallocAttempts)
	}
	return s
}
