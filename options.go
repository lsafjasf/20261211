package walcap

import (
	"errors"
	"fmt"
	"time"
)

// Options controls the on-disk WAL. Zero values are replaced with safe
// defaults. Capacity is measured in record-frame bytes, excluding segment and
// manifest metadata.
type Options struct {
	Dir string

	// InitialCapacityBytes is the amount of record data admitted before a
	// capacity expansion is required.
	InitialCapacityBytes int64
	// MaxCapacityBytes is an optional upper bound. Zero means unbounded.
	MaxCapacityBytes int64
	// ExpandStepBytes is the minimum size requested by automatic expansion.
	ExpandStepBytes int64
	// AutoExpand lets Append expand capacity itself instead of waiting for an
	// external Expand call.
	AutoExpand bool

	// SegmentBytes bounds a normal segment file. A single record is never
	// split, so a maximum-sized record may make one segment slightly larger.
	SegmentBytes int64
	// MaxRecordBytes bounds one user payload.
	MaxRecordBytes int64

	// MaxQueueWait is the longest Append waits for capacity before returning
	// ErrCapacityTimeout. It does not cancel a request that is already queued
	// for commit.
	MaxQueueWait time.Duration
	// CommitBatchBytes bounds how much data one group-commit fsync covers.
	CommitBatchBytes int64
}

const (
	defaultInitialCapacity = 64 << 20
	defaultExpandStep      = 16 << 20
	defaultSegmentBytes    = 8 << 20
	defaultMaxRecordBytes  = 4 << 20
	defaultCommitBatch     = 8 << 20
	defaultMaxQueueWait    = 500 * time.Millisecond
	minSegmentBytes        = 4 << 10
)

var (
	ErrClosed           = errors.New("walcap: wal is closed")
	ErrCapacityTimeout  = errors.New("walcap: capacity wait timed out")
	ErrRecordTooLarge   = errors.New("walcap: record exceeds MaxRecordBytes")
	ErrCorrupt          = errors.New("walcap: corrupt wal")
	ErrCapacityExceeded = errors.New("walcap: capacity limit reached")
)

func (o Options) normalized() (Options, error) {
	if o.Dir == "" {
		return Options{}, fmt.Errorf("walcap: Dir is required")
	}
	if o.InitialCapacityBytes == 0 {
		o.InitialCapacityBytes = defaultInitialCapacity
	}
	if o.ExpandStepBytes == 0 {
		o.ExpandStepBytes = defaultExpandStep
	}
	if o.SegmentBytes == 0 {
		o.SegmentBytes = defaultSegmentBytes
	}
	if o.MaxRecordBytes == 0 {
		o.MaxRecordBytes = defaultMaxRecordBytes
	}
	if o.CommitBatchBytes == 0 {
		o.CommitBatchBytes = defaultCommitBatch
	}
	if o.MaxQueueWait == 0 {
		o.MaxQueueWait = defaultMaxQueueWait
	}
	if o.InitialCapacityBytes < 1 {
		return Options{}, fmt.Errorf("walcap: InitialCapacityBytes must be positive")
	}
	if o.MaxCapacityBytes < 0 {
		return Options{}, fmt.Errorf("walcap: MaxCapacityBytes must be non-negative")
	}
	if o.MaxCapacityBytes > 0 && o.MaxCapacityBytes < o.InitialCapacityBytes {
		return Options{}, fmt.Errorf("walcap: MaxCapacityBytes below InitialCapacityBytes")
	}
	if o.ExpandStepBytes < 1 {
		return Options{}, fmt.Errorf("walcap: ExpandStepBytes must be positive")
	}
	if o.SegmentBytes < minSegmentBytes {
		return Options{}, fmt.Errorf("walcap: SegmentBytes must be at least %d", minSegmentBytes)
	}
	if o.MaxRecordBytes < 1 || o.MaxRecordBytes > o.SegmentBytes {
		return Options{}, fmt.Errorf("walcap: MaxRecordBytes must be in [1, SegmentBytes]")
	}
	if o.CommitBatchBytes < 1 {
		return Options{}, fmt.Errorf("walcap: CommitBatchBytes must be positive")
	}
	if o.MaxQueueWait < 0 {
		return Options{}, fmt.Errorf("walcap: MaxQueueWait must be non-negative")
	}
	return o, nil
}
