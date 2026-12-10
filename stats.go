package walcap

import "time"

type Stats struct {
	CapacityBytes        int64
	MaxCapacityBytes     int64
	AdmittedBytes        int64
	CommittedBytes       int64
	PendingBytes         int64
	ValidDataBytes       int64
	PhysicalBytes        int64
	MetadataBytes        int64
	TemporaryBytes       int64
	SegmentCount         int
	NextSeq              uint64
	DurableSeq           uint64
	Expansions           uint64
	LastExpansion        time.Duration
	MaxExpansion         time.Duration
	MaxQueueWait         time.Duration
	MaxAppendLatency     time.Duration
	TemporaryRatio       float64
	ExpansionDeadlineMet bool
	TemporaryLimitMet    bool
}

func (w *WAL) Stats() Stats {
	w.mu.Lock()
	defer w.mu.Unlock()
	stats := Stats{
		CapacityBytes:        w.capacity,
		MaxCapacityBytes:     w.opts.MaxCapacityBytes,
		AdmittedBytes:        w.admitted,
		CommittedBytes:       w.committed,
		PendingBytes:         w.pending,
		ValidDataBytes:       w.committed,
		PhysicalBytes:        w.physical,
		SegmentCount:         len(w.segments),
		NextSeq:              w.nextSeq,
		DurableSeq:           w.durableSeq,
		Expansions:           w.expansions,
		LastExpansion:        w.lastExpansionDuration,
		MaxExpansion:         w.maxExpansionDuration,
		MaxQueueWait:         w.maxQueueWait,
		MaxAppendLatency:     w.maxAppendLatency,
		TemporaryBytes:       w.expansionTempBytes,
		ExpansionDeadlineMet: w.maxExpansionDuration <= 10*time.Second,
	}
	if w.physical > w.committed {
		stats.MetadataBytes = w.physical - w.committed
	}
	if w.committed > 0 {
		stats.TemporaryRatio = float64(stats.TemporaryBytes) / float64(w.committed)
	}
	stats.TemporaryLimitMet = stats.TemporaryRatio <= 0.05
	return stats
}
