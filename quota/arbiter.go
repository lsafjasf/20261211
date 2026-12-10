package quota

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const DefaultMaxConflictWait = 50 * time.Millisecond

type Phase uint8

const (
	PhaseSourceOnly Phase = iota
	PhaseDualWrite
	PhaseTargetOnly
)

func (p Phase) String() string {
	switch p {
	case PhaseSourceOnly:
		return "source_only"
	case PhaseDualWrite:
		return "dual_write"
	case PhaseTargetOnly:
		return "target_only"
	default:
		return "unknown"
	}
}

type Status uint8

const (
	StatusApproved Status = iota
	StatusInsufficient
	StatusConflictTimeout
	StatusIdempotencyConflict
	StatusInvalidRequest
	StatusUnknownAccount
	StatusClosed
)

func (s Status) String() string {
	switch s {
	case StatusApproved:
		return "approved"
	case StatusInsufficient:
		return "insufficient"
	case StatusConflictTimeout:
		return "conflict_timeout"
	case StatusIdempotencyConflict:
		return "idempotency_conflict"
	case StatusInvalidRequest:
		return "invalid_request"
	case StatusUnknownAccount:
		return "unknown_account"
	case StatusClosed:
		return "closed"
	default:
		return "unknown"
	}
}

// Request is one deduction attempt. RequestID is the idempotency key and is
// scoped to AccountID.
type Request struct {
	RequestID uint64
	AccountID string
	Amount    int64
}

// Result is always a final answer for the attempt that supplied the request.
// Duplicate means the result was replayed from the idempotency record.
type Result struct {
	RequestID uint64
	Status    Status
	Used      int64
	Available int64
	Duplicate bool
	Wait      time.Duration
}

type Config struct {
	MaxConflictWait time.Duration
	CopyDelay       time.Duration
}

type idempotencyRecord struct {
	amount int64
	result Result
}

type accountState struct {
	id     string
	token  chan struct{}
	limit  int64
	used   int64
	phase  Phase
	copied bool
	seen   map[uint64]idempotencyRecord
}

type Metrics struct {
	SourceRequests       atomic.Int64
	TargetRequests       atomic.Int64
	Requests             atomic.Int64
	Approved             atomic.Int64
	Insufficient         atomic.Int64
	ConflictTimeouts     atomic.Int64
	IdempotencyConflicts atomic.Int64
	InvalidRequests      atomic.Int64
	UnknownAccounts      atomic.Int64
	Duplicates           atomic.Int64
	MaxWaitNanos         atomic.Int64
}

type MetricsSnapshot struct {
	SourceRequests       int64
	TargetRequests       int64
	Requests             int64
	Approved             int64
	Insufficient         int64
	ConflictTimeouts     int64
	IdempotencyConflicts int64
	InvalidRequests      int64
	UnknownAccounts      int64
	Duplicates           int64
	MaxConflictWait      time.Duration
}

// Arbiter is the single decision point for both cluster frontends. It owns the
// authoritative balance and migration phase for each account, so a request can
// never observe two independent decision paths.
type Arbiter struct {
	source    *Cluster
	target    *Cluster
	maxWait   time.Duration
	copyDelay time.Duration

	mu       sync.RWMutex
	accounts map[string]*accountState
	ids      []string
	closed   atomic.Bool
	metrics  Metrics
}

func NewArbiter(source, target *Cluster, cfg Config) *Arbiter {
	if cfg.MaxConflictWait <= 0 {
		cfg.MaxConflictWait = DefaultMaxConflictWait
	}
	if cfg.CopyDelay < 0 {
		cfg.CopyDelay = 0
	}

	a := &Arbiter{
		source:    source,
		target:    target,
		maxWait:   cfg.MaxConflictWait,
		copyDelay: cfg.CopyDelay,
		accounts:  make(map[string]*accountState),
	}
	for id, account := range source.SnapshotAll() {
		a.accounts[id] = &accountState{
			id:    id,
			token: newLockToken(),
			limit: account.Limit,
			used:  account.Used,
			phase: PhaseSourceOnly,
			seen:  make(map[uint64]idempotencyRecord),
		}
		a.ids = append(a.ids, id)
	}
	sort.Strings(a.ids)
	return a
}

func newLockToken() chan struct{} {
	token := make(chan struct{}, 1)
	token <- struct{}{}
	return token
}

func (s *accountState) acquire(maxWait time.Duration) (time.Duration, bool) {
	select {
	case <-s.token:
		return 0, true
	default:
	}

	start := time.Now()
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	select {
	case <-s.token:
		return time.Since(start), true
	case <-timer.C:
		return maxWait, false
	}
}

func (s *accountState) release() {
	s.token <- struct{}{}
}

// DeductFrom records the ingress cluster and sends the request through the
// same arbiter. Both clusters therefore share one arbitration result.
func (a *Arbiter) DeductFrom(cluster ClusterID, req Request) Result {
	if cluster == SourceCluster {
		a.metrics.SourceRequests.Add(1)
	} else if cluster == TargetCluster {
		a.metrics.TargetRequests.Add(1)
	}
	return a.Deduct(req)
}

func (a *Arbiter) Deduct(req Request) Result {
	a.metrics.Requests.Add(1)

	a.mu.RLock()
	state := a.accounts[req.AccountID]
	a.mu.RUnlock()
	if state == nil {
		a.metrics.UnknownAccounts.Add(1)
		return Result{RequestID: req.RequestID, Status: StatusUnknownAccount}
	}

	wait, ok := state.acquire(a.maxWait)
	a.observeWait(wait)
	if !ok {
		a.metrics.ConflictTimeouts.Add(1)
		return Result{
			RequestID: req.RequestID,
			Status:    StatusConflictTimeout,
			Wait:      wait,
		}
	}
	defer state.release()

	result := a.decideLocked(state, req)
	result.Wait = wait
	return result
}

func (a *Arbiter) decideLocked(state *accountState, req Request) Result {
	if prior, ok := state.seen[req.RequestID]; ok {
		a.metrics.Duplicates.Add(1)
		if prior.amount != req.Amount {
			a.metrics.IdempotencyConflicts.Add(1)
			return Result{
				RequestID: req.RequestID,
				Status:    StatusIdempotencyConflict,
				Used:      state.used,
				Available: state.limit - state.used,
				Duplicate: true,
			}
		}
		result := prior.result
		result.Duplicate = true
		return result
	}

	finish := func(status Status) Result {
		result := Result{
			RequestID: req.RequestID,
			Status:    status,
			Used:      state.used,
			Available: state.limit - state.used,
		}
		state.seen[req.RequestID] = idempotencyRecord{amount: req.Amount, result: result}
		return result
	}

	if req.Amount <= 0 {
		a.metrics.InvalidRequests.Add(1)
		return finish(StatusInvalidRequest)
	}
	if a.closed.Load() {
		return finish(StatusClosed)
	}
	if req.Amount > state.limit-state.used {
		a.metrics.Insufficient.Add(1)
		return finish(StatusInsufficient)
	}

	a.ensureCopiedLocked(state)
	state.used += req.Amount
	switch state.phase {
	case PhaseSourceOnly:
		a.source.Set(state.id, state.limit, state.used)
	case PhaseDualWrite:
		a.source.Set(state.id, state.limit, state.used)
		a.target.Set(state.id, state.limit, state.used)
	case PhaseTargetOnly:
		a.target.Set(state.id, state.limit, state.used)
	}

	a.metrics.Approved.Add(1)
	return finish(StatusApproved)
}

func (a *Arbiter) ensureCopiedLocked(state *accountState) {
	if state.copied {
		return
	}
	if a.copyDelay > 0 {
		time.Sleep(a.copyDelay)
	}
	a.target.Set(state.id, state.limit, state.used)
	state.copied = true
	if state.phase == PhaseSourceOnly {
		state.phase = PhaseDualWrite
	}
}

func (a *Arbiter) observeWait(wait time.Duration) {
	value := int64(wait)
	for {
		old := a.metrics.MaxWaitNanos.Load()
		if value <= old || a.metrics.MaxWaitNanos.CompareAndSwap(old, value) {
			return
		}
	}
}

// Close makes every new request return StatusClosed while preserving all
// idempotency records and balances.
func (a *Arbiter) Close() {
	a.closed.Store(true)
}

func (a *Arbiter) AccountIDs() []string {
	out := make([]string, len(a.ids))
	copy(out, a.ids)
	return out
}

func (a *Arbiter) MetricsSnapshot() MetricsSnapshot {
	return MetricsSnapshot{
		SourceRequests:       a.metrics.SourceRequests.Load(),
		TargetRequests:       a.metrics.TargetRequests.Load(),
		Requests:             a.metrics.Requests.Load(),
		Approved:             a.metrics.Approved.Load(),
		Insufficient:         a.metrics.Insufficient.Load(),
		ConflictTimeouts:     a.metrics.ConflictTimeouts.Load(),
		IdempotencyConflicts: a.metrics.IdempotencyConflicts.Load(),
		InvalidRequests:      a.metrics.InvalidRequests.Load(),
		UnknownAccounts:      a.metrics.UnknownAccounts.Load(),
		Duplicates:           a.metrics.Duplicates.Load(),
		MaxConflictWait:      time.Duration(a.metrics.MaxWaitNanos.Load()),
	}
}
