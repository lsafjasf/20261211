package recovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"logrecovery/store"
)

func buildWAL(t *testing.T, dir string, n int) *store.Store {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := st.Put(keyFor(i), []byte(valFor(i))); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func keyFor(i int) string { return "key-" + itoa(i) }
func valFor(i int) string { return "value-" + itoa(i) }

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(b[pos:])
}

func TestRecoveryRebuildsIndex(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	st := buildWAL(t, dir, 50)

	// Simulate process restart: a fresh store with an empty index over the
	// same on-disk WAL.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Snapshot().Len() != 0 {
		t.Fatal("new store must start empty")
	}

	runner := NewRunner(st2, Config{BandwidthFraction: 0.3, Deadline: 30 * time.Second, ReadQuantum: 4096})
	stats, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("recovery failed: %v", err)
	}
	if !stats.Completed || stats.RecordsRecovered != 50 {
		t.Fatalf("bad stats: %+v", stats)
	}
	if st2.Snapshot().Len() != 50 {
		t.Fatalf("index size = %d", st2.Snapshot().Len())
	}
	for i := 0; i < 50; i++ {
		rec, err := st2.Get(keyFor(i))
		if err != nil || string(rec.Value) != valFor(i) {
			t.Fatalf("record %d mismatch: %v %v", i, rec, err)
		}
	}
	_ = st.Close()
}

func TestRecoveryTornTail(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	st := buildWAL(t, dir, 30)
	walPath := st.WALPath()
	st.Close()

	info, _ := os.Stat(walPath)
	orig, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatal(err)
	}
	// Hard crash: truncate the last 11 bytes mid-frame.
	if err := os.WriteFile(walPath, orig[:info.Size()-11], 0o644); err != nil {
		t.Fatal(err)
	}

	fresh, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(fresh, DefaultConfig())
	stats, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("torn recovery should succeed: %v", err)
	}
	if !stats.Completed || stats.TornBytes == 0 {
		t.Fatalf("torn bytes not surfaced: %+v", stats)
	}
	// All fully-committed frames before the tear must be present.
	if fresh.Snapshot().Len() != 29 {
		t.Fatalf("recovered %d records, want 29", fresh.Snapshot().Len())
	}
}

func TestRecoveryAbortsOnCorruption(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	st := buildWAL(t, dir, 20)
	walPath := st.WALPath()
	st.Close()

	orig, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatal(err)
	}
	// Flip a byte well inside the committed region (inside frame 5's payload).
	frame5Start := frameOffset(orig, 5)
	corrupt := append([]byte(nil), orig...)
	corrupt[frame5Start+18] ^= 0x5A
	if err := os.WriteFile(walPath, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}

	fresh, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	runner := NewRunner(fresh, DefaultConfig())
	_, err = runner.Run(context.Background())
	if err == nil {
		t.Fatal("corruption must abort recovery")
	}
	var ie *IntegrityError
	if !errors.As(err, &ie) {
		t.Fatalf("want IntegrityError, got %T %v", err, err)
	}
	// The empty index must remain published; no partial state installed.
	if fresh.Snapshot().Len() != 0 {
		t.Fatalf("partial index published: %d", fresh.Snapshot().Len())
	}
}

// frameOffset locates the byte offset of frame index idx by scanning magics.
func frameOffset(data []byte, idx int) int {
	found := 0
	for i := 0; i+4 <= len(data); i++ {
		if data[i] == 0x46 && data[i+1] == 0x4c && data[i+2] == 0x41 && data[i+3] == 0x57 {
			if found == idx {
				return i
			}
			found++
		}
	}
	return -1
}
