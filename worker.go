package seqalloc

import (
	"context"
	"time"
)

func (a *Allocator) run() {
	defer close(a.done)
	for {
		batch, ctrl, open := a.collect()
		if len(batch) > 0 {
			a.processAllocations(batch)
		}
		if ctrl != nil {
			a.processSwitch(ctrl)
		}
		if !open {
			return
		}
	}
}

func (a *Allocator) collect() ([]*allocRequest, *controlRequest, bool) {
	var first command
	select {
	case <-a.stop:
		return nil, nil, false
	case first = <-a.cmd:
	}
	if first.ctrl != nil {
		return nil, first.ctrl, true
	}
	batch := []*allocRequest{first.alloc}
	if len(batch) >= a.opts.MaxBatch {
		return batch, nil, true
	}
	if a.opts.BatchDelay <= 0 {
		for len(batch) < a.opts.MaxBatch {
			select {
			case c := <-a.cmd:
				if c.ctrl != nil {
					return batch, c.ctrl, true
				}
				batch = append(batch, c.alloc)
			default:
				return batch, nil, true
			}
		}
		return batch, nil, true
	}
	timer := time.NewTimer(a.opts.BatchDelay)
	defer timer.Stop()
	for len(batch) < a.opts.MaxBatch {
		select {
		case <-a.stop:
			return batch, nil, false
		case c := <-a.cmd:
			if c.ctrl != nil {
				return batch, c.ctrl, true
			}
			batch = append(batch, c.alloc)
		case <-timer.C:
			return batch, nil, true
		}
	}
	return batch, nil, true
}

func (a *Allocator) processAllocations(reqs []*allocRequest) {
	a.mu.Lock()
	fatal := a.fatal
	a.mu.Unlock()
	if fatal != nil {
		for _, req := range reqs {
			deliver(req, result{err: fatal})
		}
		return
	}

	type group struct {
		id   string
		reqs []*allocRequest
	}
	groups := make([]*group, 0, len(reqs))
	byID := make(map[string]*group, len(reqs))
	for _, req := range reqs {
		g := byID[req.id]
		if g == nil {
			g = &group{id: req.id}
			byID[req.id] = g
			groups = append(groups, g)
		}
		g.reqs = append(g.reqs, req)
	}

	candidates := make([]*group, 0, len(groups))
	for _, g := range groups {
		a.mu.Lock()
		seq, cached := a.dedup[g.id]
		a.mu.Unlock()
		if cached {
			for _, req := range g.reqs {
				deliver(req, result{seq: seq})
			}
			a.addDeduplicated(len(g.reqs))
			continue
		}
		live := false
		for _, req := range g.reqs {
			if req.ctx.Err() == nil {
				live = true
				break
			}
		}
		if !live {
			for _, req := range g.reqs {
				deliver(req, result{err: req.ctx.Err()})
			}
			continue
		}
		candidates = append(candidates, g)
	}
	if len(candidates) == 0 {
		return
	}

	a.mu.Lock()
	start := a.snapshot.Next
	proposal := a.snapshot
	a.mu.Unlock()
	proposal.Next = start + uint64(len(candidates))
	proposal.Revision++

	if err := a.replicate(proposal); err != nil {
		for _, g := range candidates {
			for _, req := range g.reqs {
				deliver(req, result{err: err})
			}
		}
		return
	}

	a.mu.Lock()
	a.snapshot = proposal
	for i, g := range candidates {
		a.dedup[g.id] = start + uint64(i)
	}
	a.status.Batches++
	a.status.Next = proposal.Next
	a.status.Issued = issued(proposal.Next)
	a.status.Epoch = proposal.Epoch
	a.status.Active = proposal.Leader
	a.mu.Unlock()
	for i, g := range candidates {
		seq := start + uint64(i)
		for _, req := range g.reqs {
			deliver(req, result{seq: seq})
		}
	}
}

func (a *Allocator) processSwitch(req *controlRequest) {
	a.mu.Lock()
	current := a.snapshot
	fatal := a.fatal
	a.mu.Unlock()
	if fatal != nil {
		req.result <- fatal
		return
	}
	if req.target == current.Leader {
		req.result <- nil
		return
	}
	proposal := current
	proposal.Epoch++
	proposal.Leader = req.target
	proposal.Revision++
	ctx, cancel := context.WithTimeout(context.Background(), a.opts.CommitTimeout)
	err := a.replicateContext(ctx, proposal)
	cancel()
	if err != nil {
		req.result <- err
		return
	}
	a.mu.Lock()
	a.snapshot = proposal
	a.status.Active = proposal.Leader
	a.status.Epoch = proposal.Epoch
	a.status.Switches++
	if req.rollback {
		a.status.Rollbacks++
	}
	a.status.SwitchDuration = time.Since(req.started)
	a.mu.Unlock()
	req.result <- nil
}

func (a *Allocator) replicate(proposal Snapshot) error {
	ctx, cancel := context.WithTimeout(context.Background(), a.opts.CommitTimeout)
	defer cancel()
	return a.replicateContext(ctx, proposal)
}

func (a *Allocator) replicateContext(ctx context.Context, proposal Snapshot) error {
	id := a.proposalID.Add(1)
	base := proposal.Revision - 1

	if err := a.a.Prepare(ctx, id, base, proposal); err != nil {
		return err
	}
	if err := a.b.Prepare(ctx, id, base, proposal); err != nil {
		abortErr := a.abortProposal(id)
		if abortErr != nil {
			a.setFatal(abortErr)
		}
		return err
	}
	return a.commitProposal(id, proposal)
}
