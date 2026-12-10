package memtable

import (
	"fmt"
)

// Options controls durability, memory accounting, and background flushing.
// Zero values are replaced by conservative defaults.
type Options struct {
	Dir string

	// MemtableBytes is the approximate payload threshold for one generation.
	MemtableBytes int64
	// MaxInMemoryBytes bounds live memtable payload plus pending immutable
	// tables. Writers wait for the flusher when this budget is exhausted.
	MaxInMemoryBytes int64
	// WALSegmentBytes controls WAL segment rotation. It is deliberately much
	// larger than a memtable so table rotation never performs file I/O.
	WALSegmentBytes int64
	// SSTBlockBytes controls sparse-index density for point reads.
	SSTBlockBytes int
	// FlushBatchBytes coalesces adjacent immutable generations into one
	// sequential SST write once their combined payload reaches this size.
	FlushBatchBytes int64
}

const (
	defaultMemtableBytes   = 8 << 20
	defaultMaxInMemory     = 256 << 20
	defaultWALSegmentBytes = 64 << 20
	defaultSSTBlockBytes   = 16 << 10
	defaultFlushBatchBytes = 16 << 20
)

func (o Options) normalized() (Options, error) {
	if o.Dir == "" {
		return Options{}, fmt.Errorf("memtable: data directory is required")
	}
	if o.MemtableBytes == 0 {
		o.MemtableBytes = defaultMemtableBytes
	}
	if o.MaxInMemoryBytes == 0 {
		o.MaxInMemoryBytes = defaultMaxInMemory
	}
	if o.WALSegmentBytes == 0 {
		o.WALSegmentBytes = defaultWALSegmentBytes
	}
	if o.SSTBlockBytes == 0 {
		o.SSTBlockBytes = defaultSSTBlockBytes
	}
	if o.FlushBatchBytes == 0 {
		o.FlushBatchBytes = defaultFlushBatchBytes
	}
	if o.MemtableBytes < 4<<10 {
		return Options{}, fmt.Errorf("memtable: MemtableBytes must be at least 4096")
	}
	if o.MaxInMemoryBytes < o.MemtableBytes {
		return Options{}, fmt.Errorf("memtable: MaxInMemoryBytes must be >= MemtableBytes")
	}
	if o.WALSegmentBytes < o.MemtableBytes {
		return Options{}, fmt.Errorf("memtable: WALSegmentBytes must be >= MemtableBytes")
	}
	if o.SSTBlockBytes < 512 {
		return Options{}, fmt.Errorf("memtable: SSTBlockBytes must be at least 512")
	}
	if o.FlushBatchBytes < o.MemtableBytes {
		o.FlushBatchBytes = o.MemtableBytes
	}
	return o, nil
}
