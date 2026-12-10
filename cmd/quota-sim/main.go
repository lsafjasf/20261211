package main

import (
	"flag"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"quota-migration/quota"
)

type config struct {
	accounts    int
	requests    int
	workers     int
	batch       int
	replay      int
	limit       int64
	initialUsed int64
	copyDelay   time.Duration
	maxWait     time.Duration
}

func main() {
	cfg := config{}
	flag.IntVar(&cfg.accounts, "accounts", 8192, "number of quota accounts to migrate")
	flag.IntVar(&cfg.requests, "requests", 1_000_000, "number of deduction requests")
	flag.IntVar(&cfg.workers, "workers", 64, "concurrent request workers")
	flag.IntVar(&cfg.batch, "batch", 1024, "migration batch size")
	flag.IntVar(&cfg.replay, "replay", 10_000, "idempotent replays after the main workload")
	flag.Int64Var(&cfg.limit, "limit", 1_000_000_000, "quota limit per account")
	flag.Int64Var(&cfg.initialUsed, "initial-used", 1000, "source usage per account before migration")
	flag.DurationVar(&cfg.copyDelay, "copy-delay", 0, "per-account copy delay used to exercise conflict waits")
	flag.DurationVar(&cfg.maxWait, "max-wait", 50*time.Millisecond, "maximum conflict wait budget")
	flag.Parse()

	if err := run(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "\nRESULT: FAIL: %v\n", err)
		os.Exit(1)
	}
}

func run(cfg config) error {
	if cfg.accounts <= 0 || cfg.requests <= 0 || cfg.workers <= 0 {
		return fmt.Errorf("accounts, requests and workers must be positive")
	}
	if cfg.replay < 0 || cfg.replay > cfg.requests {
		return fmt.Errorf("replay must be between 0 and requests")
	}
	if cfg.limit <= cfg.initialUsed {
		return fmt.Errorf("limit must exceed initial-used")
	}

	source := quota.NewCluster()
	for index := 0; index < cfg.accounts; index++ {
		source.Seed(accountID(index), cfg.limit, cfg.initialUsed)
	}
	arbiter := quota.NewArbiter(source, quota.NewCluster(), quota.Config{
		MaxConflictWait: cfg.maxWait,
		CopyDelay:       cfg.copyDelay,
	})
	migrator := quota.NewMigrator(arbiter, cfg.batch)

	approvedByAccount := make([]atomic.Int64, cfg.accounts)
	var approvedRequests atomic.Int64
	var badStatus atomic.Int64
	var badOnce sync.Once
	var firstBadStatus string
	start := make(chan struct{})
	type outcome struct {
		report quota.MigrationReport
		err    error
	}
	migration := make(chan outcome, 1)
	go func() {
		<-start
		report, err := migrator.Run()
		migration <- outcome{report: report, err: err}
	}()

	runStart := time.Now()
	var wg sync.WaitGroup
	for worker := 0; worker < cfg.workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for index := worker; index < cfg.requests; index += cfg.workers {
				amount := int64(1 + index%5)
				accountIndex := index % cfg.accounts
				cluster := quota.SourceCluster
				if index%2 == 0 {
					cluster = quota.TargetCluster
				}
				result := arbiter.DeductFrom(cluster, quota.Request{
					RequestID: uint64(index + 1),
					AccountID: accountID(accountIndex),
					Amount:    amount,
				})
				if result.Status != quota.StatusApproved {
					badStatus.Add(1)
					badOnce.Do(func() { firstBadStatus = result.Status.String() })
					continue
				}
				approvedByAccount[accountIndex].Add(amount)
				approvedRequests.Add(1)
			}
		}(worker)
	}

	close(start)
	wg.Wait()
	requestDuration := time.Since(runStart)
	migrationResult := <-migration
	if migrationResult.err != nil {
		return fmt.Errorf("migration failed: %w", migrationResult.err)
	}

	for index := 0; index < cfg.replay; index++ {
		amount := int64(1 + index%5)
		result := arbiter.Deduct(quota.Request{
			RequestID: uint64(index + 1),
			AccountID: accountID(index % cfg.accounts),
			Amount:    amount,
		})
		if !result.Duplicate || result.Status != quota.StatusApproved {
			return fmt.Errorf("replay %d was not idempotent: duplicate=%v status=%s",
				index+1, result.Duplicate, result.Status)
		}
	}

	recon := arbiter.Reconcile()
	metrics := arbiter.MetricsSnapshot()
	var totalDeducted int64
	for index := 0; index < cfg.accounts; index++ {
		balance, ok := arbiter.Balance(accountID(index))
		if !ok {
			return fmt.Errorf("missing balance for %s", accountID(index))
		}
		want := cfg.initialUsed + approvedByAccount[index].Load()
		if balance.Used != want {
			return fmt.Errorf("%s used=%d, want %d", balance.ID, balance.Used, want)
		}
		totalDeducted += approvedByAccount[index].Load()
	}

	printReport(cfg, requestDuration, migrationResult.report, metrics, recon,
		totalDeducted, approvedRequests.Load(), badStatus.Load(), firstBadStatus)
	if err := verify(cfg, requestDuration, migrationResult.report, metrics, recon,
		totalDeducted, approvedRequests.Load(), badStatus.Load()); err != nil {
		return err
	}
	fmt.Println("RESULT: PASS")
	return nil
}

func printReport(
	cfg config,
	requestDuration time.Duration,
	migration quota.MigrationReport,
	metrics quota.MetricsSnapshot,
	recon quota.Reconciliation,
	totalDeducted int64,
	approvedRequests int64,
	badStatus int64,
	firstBadStatus string,
) {
	fmt.Println("quota migration verification")
	fmt.Printf("accounts=%d requests=%d workers=%d batch=%d copy_delay=%s\n",
		cfg.accounts, cfg.requests, cfg.workers, cfg.batch, cfg.copyDelay)
	fmt.Printf("migration=%s (10m SLA %s)\n", migration.Duration, passFail(migration.Duration <= 10*time.Minute))
	fmt.Printf("request_workload=%s throughput=%.0f/s (10m SLA %s)\n",
		requestDuration, float64(cfg.requests)/requestDuration.Seconds(),
		passFail(requestDuration <= 10*time.Minute))
	fmt.Printf("approved_requests=%d approved_amount=%d insufficient=%d bad_status=%d",
		approvedRequests, totalDeducted, metrics.Insufficient, badStatus)
	if firstBadStatus != "" {
		fmt.Printf(" first_bad=%s", firstBadStatus)
	}
	fmt.Println()
	fmt.Printf("conflict_timeouts=%d max_conflict_wait=%s budget=%s %s\n",
		metrics.ConflictTimeouts, metrics.MaxConflictWait, cfg.maxWait,
		passFail(metrics.MaxConflictWait <= cfg.maxWait))
	fmt.Printf("replayed_duplicates=%d replayed_requests=%d\n", metrics.Duplicates, cfg.replay)
	fmt.Printf("oversold_accounts=%d drifted_accounts=%d max_abs_drift=%d\n",
		recon.OversoldAccounts, recon.DriftedAccounts, recon.MaxAbsDrift)
	fmt.Printf("final_relative_error=%.6f%% limit=0.010000%% %s\n",
		recon.RelativeError*100, passFail(recon.RelativeError <= 0.0001))
}

func verify(
	cfg config,
	requestDuration time.Duration,
	migration quota.MigrationReport,
	metrics quota.MetricsSnapshot,
	recon quota.Reconciliation,
	totalDeducted int64,
	approvedRequests int64,
	badStatus int64,
) error {
	problems := make([]string, 0, 8)
	if migration.Duration > 10*time.Minute || !migration.UnderTenMin {
		problems = append(problems, "migration exceeded 10 minutes")
	}
	if requestDuration > 10*time.Minute {
		problems = append(problems, "request workload exceeded 10 minutes")
	}
	if badStatus != 0 {
		problems = append(problems, fmt.Sprintf("%d requests failed", badStatus))
	}
	if approvedRequests != int64(cfg.requests) {
		problems = append(problems, fmt.Sprintf("approved requests=%d, want %d", approvedRequests, cfg.requests))
	}
	if metrics.ConflictTimeouts != 0 {
		problems = append(problems, fmt.Sprintf("conflict timeouts=%d", metrics.ConflictTimeouts))
	}
	if metrics.MaxConflictWait > cfg.maxWait {
		problems = append(problems, fmt.Sprintf("max conflict wait=%s exceeds %s", metrics.MaxConflictWait, cfg.maxWait))
	}
	if metrics.Duplicates != int64(cfg.replay) {
		problems = append(problems, fmt.Sprintf("duplicate replies=%d, want %d", metrics.Duplicates, cfg.replay))
	}
	if recon.OversoldAccounts != 0 {
		problems = append(problems, fmt.Sprintf("oversold accounts=%d", recon.OversoldAccounts))
	}
	if recon.DriftedAccounts != 0 {
		problems = append(problems, fmt.Sprintf("drifted accounts=%d", recon.DriftedAccounts))
	}
	if recon.RelativeError > 0.0001 {
		problems = append(problems, fmt.Sprintf("relative error %.6f%% exceeds 0.01%%", recon.RelativeError*100))
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", joinProblems(problems))
	}
	return nil
}

func joinProblems(problems []string) string {
	out := problems[0]
	for _, problem := range problems[1:] {
		out += "; " + problem
	}
	return out
}

func passFail(ok bool) string {
	if ok {
		return "PASS"
	}
	return "FAIL"
}

func accountID(index int) string {
	return fmt.Sprintf("account-%06d", index)
}
