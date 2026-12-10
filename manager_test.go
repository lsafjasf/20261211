package certsrv

import (
	"testing"
	"time"
)

func testGeneration(t testing.TB, id string) Generation {
	t.Helper()
	cert, err := GenerateSelfSigned(id)
	if err != nil {
		t.Fatalf("generate %s: %v", id, err)
	}
	return Generation{ID: id, Certificate: cert}
}

func TestRotateAtomicSwap(t *testing.T) {
	metrics := NewMetrics()
	manager, err := NewManager(testGeneration(t, "gen-1"), WithMetrics(metrics), WithRetireTTL(time.Minute))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer manager.Stop()

	if got := manager.ActiveGeneration(); got != "gen-1" {
		t.Fatalf("initial active = %q, want gen-1", got)
	}

	before := time.Now()
	if err := manager.Rotate(testGeneration(t, "gen-2")); err != nil {
		t.Fatalf("Rotate: %v", err)
	}

	if got := manager.ActiveGeneration(); got != "gen-2" {
		t.Fatalf("active after rotate = %q, want gen-2", got)
	}

	status := manager.Status()
	if len(status) != 2 {
		t.Fatalf("loaded generations = %d, want 2 (coexistence)", len(status))
	}
	for _, gen := range status {
		switch gen.ID {
		case "gen-2":
			if gen.State != "active" {
				t.Fatalf("gen-2 state = %q, want active", gen.State)
			}
			if !gen.RetireAt.IsZero() {
				t.Fatalf("active generation must not carry a retirement deadline")
			}
		case "gen-1":
			if gen.State != "retiring" {
				t.Fatalf("gen-1 state = %q, want retiring", gen.State)
			}
			if gen.RetireAt.Before(before.Add(time.Minute - time.Second)) {
				t.Fatalf("retire deadline %v not ~30m-style TTL after switch", gen.RetireAt)
			}
		}
	}

	cert, err := manager.GetCertificate(nil)
	if err != nil {
		t.Fatalf("GetCertificate: %v", err)
	}
	if got := GenerationIDFromLeaf(cert.Leaf); got != "gen-2" {
		t.Fatalf("GetCertificate served %q, want gen-2", got)
	}

	snap := metrics.Get()
	if snap.Rotations != 1 || snap.ActiveGeneration != "gen-2" {
		t.Fatalf("rotation metrics wrong: %+v", snap)
	}
}

func TestRetirementAfterTTL(t *testing.T) {
	ttl := 150 * time.Millisecond
	metrics := NewMetrics()
	manager, err := NewManager(testGeneration(t, "gen-1"), WithRetireTTL(ttl), WithMetrics(metrics))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer manager.Stop()

	if err := manager.Rotate(testGeneration(t, "gen-2")); err != nil {
		t.Fatalf("Rotate gen-2: %v", err)
	}
	if err := manager.Rotate(testGeneration(t, "gen-3")); err != nil {
		t.Fatalf("Rotate gen-3: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(manager.Status()) == 1 && manager.ActiveGeneration() == "gen-3" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	status := manager.Status()
	if len(status) != 1 || status[0].ID != "gen-3" || status[0].State != "active" {
		t.Fatalf("after TTL status = %+v, want only active gen-3", status)
	}
	if got := metrics.Get().Retirements; got != 2 {
		t.Fatalf("retirements = %d, want 2", got)
	}
}

func TestRotateValidation(t *testing.T) {
	manager, err := NewManager(testGeneration(t, "gen-1"), WithRetireTTL(time.Minute))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer manager.Stop()

	empty := Generation{ID: "x"}
	if err := manager.Rotate(empty); err != ErrEmptyCertificate {
		t.Fatalf("empty cert error = %v, want ErrEmptyCertificate", err)
	}

	if err := manager.Rotate(testGeneration(t, "gen-1")); err != ErrDuplicateGeneration {
		t.Fatalf("duplicate error = %v, want ErrDuplicateGeneration", err)
	}

	if _, err := NewManager(empty); err != ErrEmptyCertificate {
		t.Fatalf("NewManager empty error = %v", err)
	}
}

func TestDefaultRetireTTLIsThirtyMinutes(t *testing.T) {
	manager, err := NewManager(testGeneration(t, "gen-1"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer manager.Stop()
	if manager.retireTTL != 30*time.Minute {
		t.Fatalf("default retireTTL = %v, want 30m", manager.retireTTL)
	}
}

func TestStopCancelsRetirement(t *testing.T) {
	metrics := NewMetrics()
	manager, err := NewManager(testGeneration(t, "gen-1"), WithRetireTTL(50*time.Millisecond), WithMetrics(metrics))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := manager.Rotate(testGeneration(t, "gen-2")); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	manager.Stop()

	if err := manager.Rotate(testGeneration(t, "gen-3")); err != ErrManagerStopped {
		t.Fatalf("rotate after stop error = %v, want ErrManagerStopped", err)
	}
	time.Sleep(120 * time.Millisecond)
	if got := metrics.Get().Retirements; got != 0 {
		t.Fatalf("retirements after stop = %d, want 0", got)
	}
}
