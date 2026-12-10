package store

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestPutGetAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Put("a", []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := st.Put("b", []byte("2")); err != nil {
		t.Fatal(err)
	}
	rec, err := st.Get("a")
	if err != nil || string(rec.Value) != "1" || !rec.Committed {
		t.Fatalf("get a: %+v %v", rec, err)
	}
	if _, err := st.Get("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen: durable frames exist on disk but the in-memory index is empty
	// until recovery runs.
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.Snapshot().Len() != 0 {
		t.Fatalf("fresh index should be empty, got %d", reopened.Snapshot().Len())
	}
}

func TestProbeCounters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_ = st.Put("k", []byte("v"))
	if _, err := st.Probe("k"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Probe("absent"); err != nil && !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	ok, fail, totalNS := st.ProbeCounters()
	if ok != 2 || fail != 0 || totalNS == 0 {
		t.Fatalf("counters ok=%d fail=%d ns=%d", ok, fail, totalNS)
	}
}

func TestCodecRoundTrip(t *testing.T) {
	for _, c := range []struct {
		key string
		val []byte
	}{
		{"k", []byte("v")},
		{"", []byte("")},
		{"long-key", make([]byte, 4096)},
	} {
		enc := encodeRecord(c.key, c.val)
		k, v, err := decodeRecord(enc)
		if err != nil || k != c.key || string(v) != string(c.val) {
			t.Fatalf("codec mismatch for %q: %q %v", c.key, k, err)
		}
	}
}

func TestCodecDetectsTampering(t *testing.T) {
	enc := encodeRecord("k", []byte("v"))
	enc[len(enc)-1] ^= 0xFF
	if _, _, err := decodeRecord(enc); !errors.Is(err, ErrPayload) {
		t.Fatalf("want ErrPayload, got %v", err)
	}
}
