package quota

import (
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestZeroOversellAndDuplicateDeduction(t *testing.T) {
	source := NewCluster()
	source.Seed("account-a", 1000, 0)
	target := NewCluster()
	arbiter := NewArbiter(source, target, Config{})

	const attempts = 4000
	const workers = 16
	results := make(chan Result, attempts)

	var next atomic.Int64
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for {
				index := int(next.Add(1))
				if index > attempts {
					return
				}
				cluster := SourceCluster
				if index%2 == 0 {
					cluster = TargetCluster
				}
				results <- arbiter.DeductFrom(cluster, Request{
					RequestID: uint64(index),
					AccountID: "account-a",
					Amount:    1,
				})
			}
		}(worker)
	}
	wg.Wait()
	close(results)

	approved := 0
	insufficient := 0
	retries := make([]Request, 0, 1000)
	for result := range results {
		switch result.Status {
		case StatusApproved:
			approved++
			retries = append(retries, Request{
				RequestID: result.RequestID,
				AccountID: "account-a",
				Amount:    1,
			})
		case StatusInsufficient:
			insufficient++
		default:
			t.Fatalf("request %d got unexpected status %s", result.RequestID, result.Status)
		}
	}
	if approved != 1000 || insufficient != attempts-1000 {
		t.Fatalf("approved=%d insufficient=%d, want 1000/%d", approved, insufficient, attempts-1000)
	}
	if got := source.Used("account-a"); got != 1000 {
		t.Fatalf("source used=%d, want 1000", got)
	}
	if got := target.Used("account-a"); got != 1000 {
		t.Fatalf("target used=%d, want 1000", got)
	}

	duplicates := 0
	for _, request := range retries {
		result := arbiter.Deduct(request)
		if !result.Duplicate || result.Status != StatusApproved {
			t.Fatalf("retry %d = duplicate:%v status:%s", request.RequestID, result.Duplicate, result.Status)
		}
		duplicates++
	}
	if duplicates != approved {
		t.Fatalf("duplicates=%d, want %d", duplicates, approved)
	}
	if got := source.Used("account-a"); got != 1000 {
		t.Fatalf("source used after retries=%d, want 1000", got)
	}
	if got := target.Used("account-a"); got != 1000 {
		t.Fatalf("target used after retries=%d, want 1000", got)
	}

	metrics := arbiter.MetricsSnapshot()
	if metrics.Duplicates != int64(approved) {
		t.Fatalf("metric duplicates=%d, want %d", metrics.Duplicates, approved)
	}
	if metrics.SourceRequests+metrics.TargetRequests != attempts {
		t.Fatalf("ingress metrics=%d+%d, want %d",
			metrics.SourceRequests, metrics.TargetRequests, attempts)
	}
}

func TestIdempotencyKeyCannotChangeAmount(t *testing.T) {
	source := NewCluster()
	source.Seed("account-a", 100, 0)
	arbiter := NewArbiter(source, NewCluster(), Config{})

	first := arbiter.Deduct(Request{RequestID: 7, AccountID: "account-a", Amount: 10})
	second := arbiter.Deduct(Request{RequestID: 7, AccountID: "account-a", Amount: 11})
	if first.Status != StatusApproved {
		t.Fatalf("first status=%s", first.Status)
	}
	if second.Status != StatusIdempotencyConflict {
		t.Fatalf("second status=%s, want idempotency_conflict", second.Status)
	}
	if used := source.Used("account-a"); used != 10 {
		t.Fatalf("used=%d, want 10", used)
	}
}

func TestConcurrentRetriesDeductOnce(t *testing.T) {
	source := NewCluster()
	source.Seed("account-a", 10, 0)
	target := NewCluster()
	arbiter := NewArbiter(source, target, Config{})

	const retries = 128
	results := make(chan Result, retries)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for index := 0; index < retries; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- arbiter.Deduct(Request{RequestID: 99, AccountID: "account-a", Amount: 1})
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	first := 0
	for result := range results {
		if result.Status != StatusApproved {
			t.Fatalf("status=%s, want approved", result.Status)
		}
		if !result.Duplicate {
			first++
		}
	}
	if first != 1 {
		t.Fatalf("non-duplicate approvals=%d, want exactly 1", first)
	}
	if got := source.Used("account-a"); got != 1 {
		t.Fatalf("source used=%d, want 1", got)
	}
	if got := target.Used("account-a"); got != 1 {
		t.Fatalf("target used=%d, want 1", got)
	}
}

func TestMigrationConcurrentTrafficReconcilesExactly(t *testing.T) {
	const (
		accountCount = 200
		requests     = 50000
		workers      = 24
		initialUsed  = 200
		limit        = 1000
	)

	source := NewCluster()
	for index := 0; index < accountCount; index++ {
		source.Seed(accountID(index), limit, initialUsed)
	}
	target := NewCluster()
	arbiter := NewArbiter(source, target, Config{})
	migrator := NewMigrator(arbiter, 32)

	approvedByAccount := make([]atomic.Int64, accountCount)
	results := make(chan Result, requests)
	start := make(chan struct{})

	migrationDone := make(chan MigrationReport, 1)
	migrationErr := make(chan error, 1)
	go func() {
		<-start
		report, err := migrator.Run()
		migrationDone <- report
		migrationErr <- err
	}()

	var next atomic.Int64
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for {
				index := int(next.Add(1) - 1)
				if index >= requests {
					return
				}
				accountIndex := rng.Intn(accountCount)
				amount := int64(1 + rng.Intn(3))
				cluster := SourceCluster
				if index%2 == 0 {
					cluster = TargetCluster
				}
				result := arbiter.DeductFrom(cluster, Request{
					RequestID: uint64(index + 1),
					AccountID: accountID(accountIndex),
					Amount:    amount,
				})
				if result.Status == StatusApproved && !result.Duplicate {
					approvedByAccount[accountIndex].Add(amount)
				}
				results <- result
			}
		}(int64(worker + 1))
	}

	close(start)
	wg.Wait()
	close(results)
	report := <-migrationDone
	if err := <-migrationErr; err != nil {
		t.Fatalf("migration failed: %v", err)
	}

	seen := make(map[uint64]Status, requests)
	for result := range results {
		if _, ok := seen[result.RequestID]; ok {
			t.Fatalf("request %d returned more than once", result.RequestID)
		}
		seen[result.RequestID] = result.Status
		switch result.Status {
		case StatusApproved, StatusInsufficient:
		default:
			t.Fatalf("request %d got non-final status %s", result.RequestID, result.Status)
		}
	}
	if len(seen) != requests {
		t.Fatalf("got %d distinct results, want %d", len(seen), requests)
	}
	if report.Prepared != accountCount || report.CutOver != accountCount {
		t.Fatalf("migration prepared=%d cutover=%d, want %d",
			report.Prepared, report.CutOver, accountCount)
	}

	var totalDistinctDeducted int64
	for index := 0; index < accountCount; index++ {
		balance, ok := arbiter.Balance(accountID(index))
		if !ok {
			t.Fatalf("missing balance for %s", accountID(index))
		}
		want := int64(initialUsed) + approvedByAccount[index].Load()
		if balance.Used != want {
			t.Fatalf("%s used=%d, want %d (duplicate or lost deduction)",
				balance.ID, balance.Used, want)
		}
		if balance.Used > balance.Limit {
			t.Fatalf("%s used=%d exceeds limit=%d", balance.ID, balance.Used, balance.Limit)
		}
		if balance.Phase != PhaseTargetOnly {
			t.Fatalf("%s phase=%s, want target_only", balance.ID, balance.Phase)
		}
		totalDistinctDeducted += approvedByAccount[index].Load()
	}
	if totalDistinctDeducted == 0 {
		t.Fatal("test generated no approved deductions")
	}

	reconciliation := arbiter.Reconcile()
	if reconciliation.OversoldAccounts != 0 {
		t.Fatalf("oversold accounts=%d", reconciliation.OversoldAccounts)
	}
	if reconciliation.DriftedAccounts != 0 {
		t.Fatalf("drifted accounts=%d max drift=%d", reconciliation.DriftedAccounts, reconciliation.MaxAbsDrift)
	}
	if reconciliation.RelativeError > 0.0001 {
		t.Fatalf("relative error=%f exceeds 0.01%%", reconciliation.RelativeError)
	}

	metrics := arbiter.MetricsSnapshot()
	if metrics.ConflictTimeouts != 0 {
		t.Fatalf("conflict timeouts=%d, want 0", metrics.ConflictTimeouts)
	}
	if metrics.MaxConflictWait > DefaultMaxConflictWait {
		t.Fatalf("max conflict wait=%s exceeds %s", metrics.MaxConflictWait, DefaultMaxConflictWait)
	}
	t.Logf("migration=%s requests=%d approved=%d duplicates=%d max_wait=%s",
		report.Duration, metrics.Requests, metrics.Approved,
		metrics.Duplicates, metrics.MaxConflictWait)
}

func TestQuiescentMigrationHasZeroLedgerDrift(t *testing.T) {
	source := NewCluster()
	source.Seed("a", 1000, 111)
	source.Seed("b", 2000, 222)
	source.Seed("c", 3000, 333)
	target := NewCluster()
	arbiter := NewArbiter(source, target, Config{})

	report, err := NewMigrator(arbiter, 2).Run()
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	if report.Prepared != 3 || report.CutOver != 3 {
		t.Fatalf("prepared=%d cutover=%d", report.Prepared, report.CutOver)
	}

	for id, want := range map[string]int64{"a": 111, "b": 222, "c": 333} {
		if got := source.Used(id); got != want {
			t.Fatalf("source %s used=%d, want %d", id, got, want)
		}
		if got := target.Used(id); got != want {
			t.Fatalf("target %s used=%d, want %d", id, got, want)
		}
	}

	reconciliation := arbiter.Reconcile()
	if reconciliation.DriftedAccounts != 0 || reconciliation.MaxAbsDrift != 0 {
		t.Fatalf("drifted=%d max=%d", reconciliation.DriftedAccounts, reconciliation.MaxAbsDrift)
	}
	if reconciliation.SourceTargetDrift != 0 {
		t.Fatalf("source-target drift=%d, want 0 at cutover", reconciliation.SourceTargetDrift)
	}
	if reconciliation.RelativeError != 0 {
		t.Fatalf("relative error=%f, want 0", reconciliation.RelativeError)
	}
}

func TestConflictWaitStaysInsideBudget(t *testing.T) {
	source := NewCluster()
	source.Seed("hot", 100, 0)
	arbiter := NewArbiter(source, NewCluster(), Config{
		MaxConflictWait: 50 * time.Millisecond,
		CopyDelay:       35 * time.Millisecond,
	})

	prepared := make(chan error, 1)
	go func() {
		prepared <- arbiter.PrepareAccount("hot")
	}()

	time.Sleep(5 * time.Millisecond)
	result := arbiter.Deduct(Request{RequestID: 1, AccountID: "hot", Amount: 1})
	if err := <-prepared; err != nil {
		t.Fatalf("prepare failed: %v", err)
	}
	if result.Status != StatusApproved {
		t.Fatalf("status=%s, want approved", result.Status)
	}
	if result.Wait < 20*time.Millisecond {
		t.Fatalf("wait=%s, expected contention with copy", result.Wait)
	}
	if result.Wait > DefaultMaxConflictWait {
		t.Fatalf("wait=%s exceeds %s", result.Wait, DefaultMaxConflictWait)
	}
}

func TestConflictBudgetReturnsDefiniteTimeout(t *testing.T) {
	source := NewCluster()
	source.Seed("hot", 100, 0)
	arbiter := NewArbiter(source, NewCluster(), Config{
		MaxConflictWait: 20 * time.Millisecond,
		CopyDelay:       60 * time.Millisecond,
	})

	started := make(chan struct{})
	prepared := make(chan struct{})
	go func() {
		defer close(prepared)
		close(started)
		_ = arbiter.PrepareAccount("hot")
	}()
	<-started
	time.Sleep(2 * time.Millisecond)

	start := time.Now()
	result := arbiter.Deduct(Request{RequestID: 1, AccountID: "hot", Amount: 1})
	elapsed := time.Since(start)
	if result.Status != StatusConflictTimeout {
		t.Fatalf("status=%s, want conflict_timeout", result.Status)
	}
	if elapsed > 30*time.Millisecond {
		t.Fatalf("timeout took %s, budget was %s", elapsed, 20*time.Millisecond)
	}
	if used := source.Used("hot"); used != 0 {
		t.Fatalf("timed-out request deducted %d", used)
	}
	<-prepared
}

func TestMillionRequestsMigrateWithinTenMinutes(t *testing.T) {
	const (
		accountCount = 4096
		requests     = 1_000_000
		workers      = 64
		initialUsed  = 1000
		limit        = 1_000_000
	)

	source := NewCluster()
	for index := 0; index < accountCount; index++ {
		source.Seed(accountID(index), limit, initialUsed)
	}
	target := NewCluster()
	arbiter := NewArbiter(source, target, Config{})
	migrator := NewMigrator(arbiter, 1024)

	approvedByAccount := make([]atomic.Int64, accountCount)
	start := make(chan struct{})
	type migrationResult struct {
		report MigrationReport
		err    error
	}
	migration := make(chan migrationResult, 1)
	go func() {
		<-start
		report, err := migrator.Run()
		migration <- migrationResult{report: report, err: err}
	}()

	runStart := time.Now()
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for index := worker; index < requests; index += workers {
				accountIndex := index % accountCount
				cluster := SourceCluster
				if index%2 == 0 {
					cluster = TargetCluster
				}
				result := arbiter.DeductFrom(cluster, Request{
					RequestID: uint64(index + 1),
					AccountID: accountID(accountIndex),
					Amount:    1,
				})
				if result.Status != StatusApproved {
					t.Errorf("request %d status=%s, want approved", index+1, result.Status)
					return
				}
				approvedByAccount[accountIndex].Add(1)
			}
		}(worker)
	}

	close(start)
	wg.Wait()
	runDuration := time.Since(runStart)
	result := <-migration
	if result.err != nil {
		t.Fatalf("migration failed: %v", result.err)
	}
	if !result.report.UnderTenMin || result.report.Duration > 10*time.Minute {
		t.Fatalf("migration took %s, exceeds 10 minutes", result.report.Duration)
	}
	if runDuration > 10*time.Minute {
		t.Fatalf("1M requests took %s, exceeds 10 minutes", runDuration)
	}

	var total int64
	for index := 0; index < accountCount; index++ {
		balance, _ := arbiter.Balance(accountID(index))
		want := int64(initialUsed) + approvedByAccount[index].Load()
		if balance.Used != want {
			t.Fatalf("%s used=%d, want %d", balance.ID, balance.Used, want)
		}
		total += approvedByAccount[index].Load()
	}
	if total != requests {
		t.Fatalf("approved=%d, want %d", total, requests)
	}

	const replay = 10_000
	for index := 0; index < replay; index++ {
		retry := arbiter.Deduct(Request{
			RequestID: uint64(index + 1),
			AccountID: accountID(index % accountCount),
			Amount:    1,
		})
		if !retry.Duplicate || retry.Status != StatusApproved {
			t.Fatalf("replay %d duplicate=%v status=%s", index+1, retry.Duplicate, retry.Status)
		}
	}
	for index := 0; index < accountCount; index++ {
		balance, _ := arbiter.Balance(accountID(index))
		want := int64(initialUsed) + approvedByAccount[index].Load()
		if balance.Used != want {
			t.Fatalf("replay changed %s used=%d, want %d", balance.ID, balance.Used, want)
		}
	}

	reconciliation := arbiter.Reconcile()
	if reconciliation.OversoldAccounts != 0 || reconciliation.DriftedAccounts != 0 {
		t.Fatalf("oversold=%d drifted=%d", reconciliation.OversoldAccounts, reconciliation.DriftedAccounts)
	}
	if reconciliation.RelativeError > 0.0001 {
		t.Fatalf("relative error=%f exceeds 0.01%%", reconciliation.RelativeError)
	}

	metrics := arbiter.MetricsSnapshot()
	if metrics.ConflictTimeouts != 0 {
		t.Fatalf("conflict timeouts=%d", metrics.ConflictTimeouts)
	}
	if metrics.MaxConflictWait > DefaultMaxConflictWait {
		t.Fatalf("max conflict wait=%s exceeds %s", metrics.MaxConflictWait, DefaultMaxConflictWait)
	}
	if metrics.Duplicates != replay {
		t.Fatalf("duplicates=%d, want %d", metrics.Duplicates, replay)
	}

	t.Logf("requests=%d elapsed=%s throughput=%.0f/s migration=%s max_wait=%s",
		requests, runDuration, float64(requests)/runDuration.Seconds(),
		result.report.Duration, metrics.MaxConflictWait)
}

func accountID(index int) string {
	return fmt.Sprintf("account-%05d", index)
}
