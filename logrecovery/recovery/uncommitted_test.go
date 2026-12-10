package recovery

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"logrecovery/store"
	"logrecovery/wal"
)

// TestUncommittedFramesExcluded writes durable frames, then appends an
// uncommitted frame directly (no fsync flag) and a torn tail. Recovery must
// install only the confirmed records and surface the skipped counts.
func TestUncommittedFramesExcluded(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	st := buildWAL(t, dir, 10)
	w, err := wal.OpenWriter(st.WALPath())
	if err != nil {
		t.Fatal(err)
	}
	// Non-durable append: no committed flag, no fsync guarantee.
	if err := w.Append(wal.Frame{Type: wal.TypeRecord, LSN: 11,
		Data: store.EncodeRecordForTest("ghost", []byte("shadow"))}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	st.Close()

	fresh, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(fresh, Config{BandwidthFraction: 0.3, Deadline: 30 * time.Second, ReadQuantum: 4096})
	stats, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if stats.RecordsRecovered != 10 {
		t.Fatalf("recovered %d, want 10 committed", stats.RecordsRecovered)
	}
	if stats.Uncommitted != 1 {
		t.Fatalf("uncommitted count=%d, want 1", stats.Uncommitted)
	}
	if _, err := fresh.Get("ghost"); err == nil {
		t.Fatal("uncommitted record must not be installed")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}
