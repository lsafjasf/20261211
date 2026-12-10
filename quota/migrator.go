package quota

import (
	"errors"
	"runtime"
	"time"
)

var (
	ErrUnknownAccount    = errors.New("quota: unknown account")
	ErrMigrationTimedOut = errors.New("quota: migration lock timed out")
)

type Migrator struct {
	arbiter   *Arbiter
	batchSize int
}

type MigrationReport struct {
	Accounts    int
	Prepared    int
	CutOver     int
	Batches     int
	Duration    time.Duration
	UnderTenMin bool
}

func NewMigrator(arbiter *Arbiter, batchSize int) *Migrator {
	if batchSize <= 0 {
		batchSize = 1024
	}
	return &Migrator{arbiter: arbiter, batchSize: batchSize}
}

// Run prepares every account in the target ledger, then atomically moves each
// account from dual-write to target-only. Per-account ordering is what makes
// cutover safe while requests keep entering through both clusters.
func (m *Migrator) Run() (MigrationReport, error) {
	start := time.Now()
	ids := m.arbiter.AccountIDs()
	report := MigrationReport{Accounts: len(ids)}

	for index, id := range ids {
		if err := m.arbiter.PrepareAccount(id); err != nil {
			return report, err
		}
		report.Prepared++
		if (index+1)%m.batchSize == 0 {
			report.Batches++
			runtime.Gosched()
		}
	}

	for index, id := range ids {
		if err := m.arbiter.CutOverAccount(id); err != nil {
			return report, err
		}
		report.CutOver++
		if (index+1)%m.batchSize == 0 {
			report.Batches++
			runtime.Gosched()
		}
	}

	report.Duration = time.Since(start)
	report.UnderTenMin = report.Duration <= 10*time.Minute
	return report, nil
}

func (a *Arbiter) PrepareAccount(id string) error {
	a.mu.RLock()
	state := a.accounts[id]
	a.mu.RUnlock()
	if state == nil {
		return ErrUnknownAccount
	}

	_, ok := state.acquire(a.maxWait)
	if !ok {
		return ErrMigrationTimedOut
	}
	defer state.release()

	if state.phase == PhaseTargetOnly {
		return nil
	}
	a.ensureCopiedLocked(state)
	a.target.Set(state.id, state.limit, state.used)
	state.phase = PhaseDualWrite
	return nil
}

func (a *Arbiter) CutOverAccount(id string) error {
	a.mu.RLock()
	state := a.accounts[id]
	a.mu.RUnlock()
	if state == nil {
		return ErrUnknownAccount
	}

	_, ok := state.acquire(a.maxWait)
	if !ok {
		return ErrMigrationTimedOut
	}
	defer state.release()

	a.ensureCopiedLocked(state)
	a.target.Set(state.id, state.limit, state.used)
	state.phase = PhaseTargetOnly
	return nil
}

type Balance struct {
	ID     string
	Limit  int64
	Used   int64
	Phase  Phase
	Copied bool
}

func (a *Arbiter) Balance(id string) (Balance, bool) {
	a.mu.RLock()
	state := a.accounts[id]
	a.mu.RUnlock()
	if state == nil {
		return Balance{}, false
	}
	_, ok := state.acquire(a.maxWait)
	if !ok {
		return Balance{}, false
	}
	defer state.release()
	return Balance{
		ID:     state.id,
		Limit:  state.limit,
		Used:   state.used,
		Phase:  state.phase,
		Copied: state.copied,
	}, true
}

type Reconciliation struct {
	Accounts          int
	OversoldAccounts  int
	DriftedAccounts   int
	MaxAbsDrift       int64
	TotalExpected     int64
	TotalAbsDrift     int64
	RelativeError     float64
	SourceTargetDrift int64
}

// Reconciliation compares the new ledger with the arbiter's authoritative
// balance. This is the number that must stay below the migration error budget.
func (a *Arbiter) Reconcile() Reconciliation {
	ids := a.AccountIDs()
	result := Reconciliation{Accounts: len(ids)}

	for _, id := range ids {
		a.mu.RLock()
		state := a.accounts[id]
		a.mu.RUnlock()
		if state == nil {
			continue
		}
		_, ok := state.acquire(a.maxWait)
		if !ok {
			continue
		}
		target, targetOK := a.target.Snapshot(id)
		source, sourceOK := a.source.Snapshot(id)
		stateLimit, stateUsed := state.limit, state.used
		state.release()
		if !targetOK {
			target = Account{}
		}
		if !sourceOK {
			source = Account{}
		}

		drift := absInt64(target.Used - stateUsed)
		result.TotalAbsDrift += drift
		result.TotalExpected += stateUsed
		if drift > result.MaxAbsDrift {
			result.MaxAbsDrift = drift
		}
		if drift != 0 {
			result.DriftedAccounts++
		}
		if target.Used > stateLimit || stateUsed > stateLimit {
			result.OversoldAccounts++
		}

		delta := absInt64(source.Used - target.Used)
		if delta > result.SourceTargetDrift {
			result.SourceTargetDrift = delta
		}
	}

	if result.TotalExpected > 0 {
		result.RelativeError = float64(result.TotalAbsDrift) / float64(result.TotalExpected)
	}
	return result
}

func absInt64(value int64) int64 {
	if value < 0 {
		return -value
	}
	return value
}
