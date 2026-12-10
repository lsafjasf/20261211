package orphan

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writePlan(t *testing.T, path string, entries ...PlanEntry) {
	t.Helper()
	var data []byte
	for _, entry := range entries {
		payload, err := encodePlanEntry(entry)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, payload...)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func encodePlanEntry(entry PlanEntry) ([]byte, error) {
	data, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func TestReclaimerSafetyGates(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	cfg := testConfig(root, now)
	activePath := filepath.Join(root, "active.sst")
	writeTestFile(t, activePath, []byte("active-data"), now)

	refs := &References{Root: root, Active: map[string]struct{}{"active.sst": {}}}
	planPath := filepath.Join(root, "reclaim-plan.jsonl")
	writePlan(t, planPath,
		PlanEntry{Path: "active.sst", Class: ClassFailedUpload, SizeBytes: int64(len("active-data"))},
		PlanEntry{Path: "must-not-pass-class-gate.sst", Class: ClassActive, SizeBytes: 1},
		PlanEntry{Path: "size-mismatch.part", Class: ClassFailedUpload, SizeBytes: 999},
	)
	writeTestFile(t, filepath.Join(root, "size-mismatch.part"), []byte("x"), now)

	reclaimer := NewReclaimer(cfg, planPath, refs, 1000)
	report, err := reclaimer.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.RefusedProtected != 2 {
		t.Fatalf("RefusedProtected = %d, want 2", report.RefusedProtected)
	}
	if report.FailedFiles != 3 {
		t.Fatalf("FailedFiles = %d, want 3", report.FailedFiles)
	}
	if _, err := os.Lstat(activePath); err != nil {
		t.Fatalf("active file was deleted: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "size-mismatch.part")); err != nil {
		t.Fatalf("size-mismatch file must remain: %v", err)
	}
}

func TestReclaimerDeletesPlanAndMeasuresThreshold(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	cfg := testConfig(root, now)
	first := filepath.Join(root, "first.part")
	second := filepath.Join(root, "second.part")
	writeTestFile(t, first, make([]byte, 100), now)
	writeTestFile(t, second, make([]byte, 100), now)

	planPath := filepath.Join(root, "reclaim-plan.jsonl")
	writePlan(t, planPath,
		PlanEntry{Path: "first.part", Class: ClassFailedUpload, SizeBytes: 100},
		PlanEntry{Path: "second.part", Class: ClassHistoryExpired, SizeBytes: 100},
	)
	reclaimer := NewReclaimer(cfg, planPath, nil, 200)
	report, err := reclaimer.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.DeletedFiles != 2 || report.ReleasedBytes != 200 {
		t.Fatalf("unexpected reclaim report: %+v", report)
	}
	if !report.ThresholdReached || report.TimeToThreshold < 0 {
		t.Fatalf("threshold not recorded: %+v", report)
	}
	for _, path := range []string{first, second} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", path, err)
		}
	}

	again, err := reclaimer.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if again.AlreadyAbsentFiles != 2 || again.DeletedFiles != 0 {
		t.Fatalf("idempotent rerun should count absent files, got %+v", again)
	}
}
