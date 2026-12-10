package rollout

import (
	"context"
	"testing"
	"time"
)

func TestRampConvergesThenRetiresOldView(t *testing.T) {
	oldView, newView := fakePair()
	router, err := NewRouter(Config{
		RampDuration:      40 * time.Millisecond,
		BatchPercent:      10,
		MinLatencySamples: 100000,
		Retention:         30 * time.Millisecond,
	}, oldView, newView)
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	if err := router.Ramp(context.Background()); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if elapsed > 100*time.Millisecond {
		t.Fatalf("ramp took %s, expected it to converge promptly", elapsed)
	}

	status := router.Status()
	if status.Phase != PhaseNewOnly || status.NewWeightPercent != 100 {
		t.Fatalf("status after ramp = %#v", status)
	}
	if !status.OldReadOnly || !status.OldRetained || status.RetentionDeadline == nil {
		t.Fatalf("old view retention status = %#v", status)
	}
	if DefaultRampDuration > MaxRampDuration {
		t.Fatal("default ramp exceeds the 10 second budget")
	}

	waitFor(t, 200*time.Millisecond, func() bool {
		return router.Status().Phase == PhaseRetired
	})
	if status := router.Status(); status.OldRetained {
		t.Fatalf("old view still retained after expiry: %#v", status)
	}
}

func TestRollbackKeepsOldViewServingUntilExpiry(t *testing.T) {
	oldView, newView := fakePair()
	router, err := NewRouter(Config{
		RampDuration:      20 * time.Millisecond,
		BatchPercent:      10,
		MinLatencySamples: 100000,
		Retention:         40 * time.Millisecond,
	}, oldView, newView)
	if err != nil {
		t.Fatal(err)
	}
	if err := router.Ramp(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := router.Rollback(); err != nil {
		t.Fatal(err)
	}

	status := router.Status()
	if status.Phase != PhaseRolledBack || status.NewWeightPercent != 0 || !status.OldRetained {
		t.Fatalf("status after rollback = %#v", status)
	}
	if _, err := router.Query(context.Background(), QueryRequest{RequestID: "after-rollback", Query: "q"}); err != nil {
		t.Fatal(err)
	}
	if oldView.queries.Load() == 0 {
		t.Fatal("old view did not serve after rollback")
	}

	time.Sleep(80 * time.Millisecond)
	status = router.Status()
	if !status.OldRetained || status.Phase != PhaseRolledBack {
		t.Fatalf("rollback window expired unexpectedly: %#v", status)
	}
}

func TestRetentionExpiryRejectsRollback(t *testing.T) {
	oldView, newView := fakePair()
	router, err := NewRouter(Config{
		RampDuration:      10 * time.Millisecond,
		BatchPercent:      50,
		MinLatencySamples: 100000,
		Retention:         10 * time.Millisecond,
	}, oldView, newView)
	if err != nil {
		t.Fatal(err)
	}
	if err := router.Ramp(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 200*time.Millisecond, func() bool {
		return router.Status().Phase == PhaseRetired
	})
	if err := router.Rollback(); err != ErrRetentionExpired {
		t.Fatalf("rollback error = %v, want ErrRetentionExpired", err)
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}
