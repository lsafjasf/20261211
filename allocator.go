package seqalloc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultMaxBatch      = 512
	defaultBatchDelay    = 1 * time.Millisecond
	defaultCommitTimeout = SwitchBudget

	// MaxExtraWait is the allowed normal-path latency added by coordination.
	MaxExtraWait = 20 * time.Millisecond
	// SwitchBudget bounds a planned switch or rollback.
	SwitchBudget = 5 * time.Second
)

var ErrCommitUncertain = errors.New("proposal committed on only one cluster")

// Options controls allocation throughput and failure handling.
type Options struct {
	MaxBatch      int
	BatchDelay    time.Duration
	CommitTimeout time.Duration
}

// Status is a point-in-time view of the allocator.
type Status struct {
	Active         ClusterID
	Epoch          uint64
	Next           uint64
	Issued         uint64
	Batches        uint64
	Deduplicated   uint64
	Switches       uint64
	Rollbacks      uint64
	SwitchDuration time.Duration
}

type result struct {
	seq uint64
	err error
}

type allocRequest struct {
	id     string
	ctx    context.Context
	result chan result
}

type controlRequest struct {
	target   ClusterID
	rollback bool
	started  time.Time
	result   chan error
}

type command struct {
	alloc *allocRequest
	ctrl  *controlRequest
}

// Allocator serializes proposals, group-commits requests to both clusters, and
// keeps a request-id cache so ambiguous responses can be retried.
type Allocator struct {
	opts Options
	a    Replica
	b    Replica
	cmd  chan command
	stop chan struct{}
	done chan struct{}

	proposalID atomic.Uint64
	closeOnce  sync.Once

	mu       sync.Mutex
	snapshot Snapshot
	status   Status
	dedup    map[string]uint64
	fatal    error
}

// New validates both cluster snapshots and starts the single proposal worker.
// Refusing divergent initial snapshots prevents an accidental skip.
func New(a, b Replica, opts Options) (*Allocator, error) {
	if a == nil || b == nil {
		return nil, errors.New("both replicas are required")
	}
	if opts.MaxBatch <= 0 {
		opts.MaxBatch = defaultMaxBatch
	}
	if opts.BatchDelay < 0 {
		opts.BatchDelay = 0
	}
	if opts.BatchDelay == 0 {
		opts.BatchDelay = defaultBatchDelay
	}
	if opts.BatchDelay > MaxExtraWait {
		return nil, fmt.Errorf("batch delay %v exceeds %v", opts.BatchDelay, MaxExtraWait)
	}
	if opts.CommitTimeout <= 0 {
		opts.CommitTimeout = defaultCommitTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), opts.CommitTimeout)
	defer cancel()
	sa, err := a.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("snapshot a: %w", err)
	}
	sb, err := b.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("snapshot b: %w", err)
	}
	if sa != sb {
		return nil, fmt.Errorf("clusters are not converged: a=%+v b=%+v", sa, sb)
	}
	if sa.Leader != ClusterA && sa.Leader != ClusterB {
		return nil, fmt.Errorf("invalid leader %q", sa.Leader)
	}
	alloc := &Allocator{
		opts:     opts,
		a:        a,
		b:        b,
		cmd:      make(chan command, opts.MaxBatch*2),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
		snapshot: sa,
		dedup:    make(map[string]uint64),
		status: Status{
			Active: sa.Leader,
			Epoch:  sa.Epoch,
			Next:   sa.Next,
			Issued: issued(sa.Next),
		},
	}
	go alloc.run()
	return alloc, nil
}

// Allocate returns one idempotent sequence value for requestID.
func (a *Allocator) Allocate(ctx context.Context, requestID string) (uint64, error) {
	if requestID == "" {
		return 0, ErrInvalidRequest
	}
	req := &allocRequest{
		id:     requestID,
		ctx:    ctx,
		result: make(chan result, 1),
	}
	select {
	case a.cmd <- command{alloc: req}:
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-a.done:
		return 0, ErrClosed
	}
	select {
	case r := <-req.result:
		return r.seq, r.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// Switch fences the old writer and activates target in a new epoch.
func (a *Allocator) Switch(ctx context.Context, target ClusterID) error {
	return a.control(ctx, target, false)
}

// Rollback returns ownership to the previous cluster without resetting Next.
func (a *Allocator) Rollback(ctx context.Context, target ClusterID) error {
	return a.control(ctx, target, true)
}

func (a *Allocator) control(ctx context.Context, target ClusterID, rollback bool) error {
	if target != ClusterA && target != ClusterB {
		return fmt.Errorf("invalid target cluster %q", target)
	}
	req := &controlRequest{
		target:   target,
		rollback: rollback,
		started:  time.Now(),
		result:   make(chan error, 1),
	}
	select {
	case a.cmd <- command{ctrl: req}:
	case <-ctx.Done():
		return ctx.Err()
	case <-a.done:
		return ErrClosed
	}
	select {
	case err := <-req.result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *Allocator) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.status
	s.Next = a.snapshot.Next
	s.Issued = issued(a.snapshot.Next)
	return s
}

func issued(next uint64) uint64 {
	if next == 0 {
		return 0
	}
	return next - 1
}

// Close stops accepting work. In-flight two-phase commits are allowed to
// roll forward so a cluster is never left in a half-committed state.
func (a *Allocator) Close() error {
	a.closeOnce.Do(func() {
		close(a.stop)
		<-a.done
	})
	return nil
}
