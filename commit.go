package seqalloc

import (
	"context"
	"errors"
	"fmt"
	"time"
)

func (a *Allocator) commitProposal(id uint64, proposal Snapshot) error {
	deadline := time.Now().Add(a.opts.CommitTimeout)
	for {
		errA := a.commitOne(a.a, id, deadline)
		errB := a.commitOne(a.b, id, deadline)
		if errA == nil && errB == nil {
			return nil
		}
		if time.Now().After(deadline) {
			err := fmt.Errorf("%w: revision=%d next=%d: a=%v b=%v",
				ErrCommitUncertain, proposal.Revision, proposal.Next, errA, errB)
			a.setFatal(err)
			return err
		}
		time.Sleep(time.Millisecond)
	}
}

func (a *Allocator) commitOne(r Replica, id uint64, deadline time.Time) error {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return context.DeadlineExceeded
	}
	if remaining > 200*time.Millisecond {
		remaining = 200 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), remaining)
	defer cancel()
	err := r.Commit(ctx, id)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return context.DeadlineExceeded
	}
	return err
}

func (a *Allocator) abortProposal(id uint64) error {
	ctx, cancel := context.WithTimeout(context.Background(), a.opts.CommitTimeout)
	defer cancel()
	errA := a.a.Abort(ctx, id)
	errB := a.b.Abort(ctx, id)
	if errA != nil || errB != nil {
		return fmt.Errorf("abort proposal %d: a=%v b=%v", id, errA, errB)
	}
	return nil
}

func (a *Allocator) setFatal(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal == nil {
		a.fatal = err
	}
}

func (a *Allocator) addDeduplicated(n int) {
	a.mu.Lock()
	a.status.Deduplicated += uint64(n)
	a.mu.Unlock()
}

func deliver(req *allocRequest, r result) {
	select {
	case req.result <- r:
	default:
	}
}
