package seqalloc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ClusterID identifies one coordination cluster.
type ClusterID string

const (
	ClusterA ClusterID = "a"
	ClusterB ClusterID = "b"
)

var (
	ErrClosed         = errors.New("allocator is closed")
	ErrConflict       = errors.New("replica revision conflict")
	ErrBusy           = errors.New("replica already has a pending proposal")
	ErrStaleEpoch     = errors.New("proposal uses a stale epoch")
	ErrRegression     = errors.New("proposal would move the high-water mark backwards")
	ErrInvalidRequest = errors.New("request id is empty")
)

// Snapshot is the durable state shared by both coordination clusters.
type Snapshot struct {
	Epoch    uint64
	Leader   ClusterID
	Next     uint64
	Revision uint64
}

// Replica is the durable compare-and-swap surface provided by a cluster.
// Prepare locks a base revision without changing the visible snapshot.
// Commit makes the prepared snapshot visible and is idempotent.
type Replica interface {
	Snapshot(context.Context) (Snapshot, error)
	Prepare(context.Context, uint64, uint64, Snapshot) error
	Commit(context.Context, uint64) error
	Abort(context.Context, uint64) error
}

// Op identifies a replica operation for latency and fault injection.
type Op string

const (
	OpSnapshot Op = "snapshot"
	OpPrepare  Op = "prepare"
	OpCommit   Op = "commit"
	OpAbort    Op = "abort"
)

// ReplicaOptions configures the in-memory cluster used by the simulator.
type ReplicaOptions struct {
	Initial Snapshot
	Delay   func(Op) time.Duration
	Fault   func(Op) error
}

type pendingProposal struct {
	base     uint64
	proposal Snapshot
}

// MemoryReplica behaves like a durable, single-writer cluster. It is safe for
// concurrent calls, including retries of Commit after an ambiguous outcome.
type MemoryReplica struct {
	mu      sync.Mutex
	state   Snapshot
	pending map[uint64]pendingProposal
	applied map[uint64]bool
	opts    ReplicaOptions
}

func NewMemoryReplica(opts ReplicaOptions) *MemoryReplica {
	return &MemoryReplica{
		state:   opts.Initial,
		pending: make(map[uint64]pendingProposal),
		applied: make(map[uint64]bool),
		opts:    opts,
	}
}

func (r *MemoryReplica) apply(ctx context.Context, op Op) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.opts.Delay != nil {
		if d := r.opts.Delay(op); d > 0 {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	if r.opts.Fault != nil {
		return r.opts.Fault(op)
	}
	return nil
}

func (r *MemoryReplica) Snapshot(ctx context.Context) (Snapshot, error) {
	if err := r.apply(ctx, OpSnapshot); err != nil {
		return Snapshot{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state, nil
}

func (r *MemoryReplica) Prepare(ctx context.Context, id, base uint64, proposal Snapshot) error {
	if err := r.apply(ctx, OpPrepare); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if old, ok := r.pending[id]; ok {
		if old.base == base && old.proposal == proposal {
			return nil
		}
		return ErrConflict
	}
	if len(r.pending) != 0 {
		return ErrBusy
	}
	if base != r.state.Revision {
		return fmt.Errorf("%w: base=%d current=%d", ErrConflict, base, r.state.Revision)
	}
	if proposal.Revision != base+1 {
		return fmt.Errorf("%w: next revision=%d", ErrConflict, proposal.Revision)
	}
	if proposal.Next < r.state.Next {
		return fmt.Errorf("%w: next=%d current=%d", ErrRegression, proposal.Next, r.state.Next)
	}
	if proposal.Epoch < r.state.Epoch {
		return fmt.Errorf("%w: proposal=%d current=%d", ErrStaleEpoch, proposal.Epoch, r.state.Epoch)
	}
	if proposal.Epoch == r.state.Epoch && proposal.Leader != r.state.Leader {
		return fmt.Errorf("%w: leader change requires a new epoch", ErrStaleEpoch)
	}
	r.pending[id] = pendingProposal{base: base, proposal: proposal}
	return nil
}

func (r *MemoryReplica) Commit(ctx context.Context, id uint64) error {
	if err := r.apply(ctx, OpCommit); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.applied[id] {
		return nil
	}
	proposal, ok := r.pending[id]
	if !ok {
		return fmt.Errorf("%w: proposal %d", ErrConflict, id)
	}
	if proposal.base != r.state.Revision {
		return fmt.Errorf("%w: commit base=%d current=%d", ErrConflict, proposal.base, r.state.Revision)
	}
	r.state = proposal.proposal
	delete(r.pending, id)
	r.applied[id] = true
	return nil
}

func (r *MemoryReplica) Abort(ctx context.Context, id uint64) error {
	if err := r.apply(ctx, OpAbort); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pending, id)
	return nil
}
