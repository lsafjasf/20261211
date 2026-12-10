package memtable

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func testOptions(t *testing.T) Options {
	t.Helper()
	return Options{
		Dir:              t.TempDir(),
		MemtableBytes:    64 << 10,
		MaxInMemoryBytes: 1 << 20,
		WALSegmentBytes:  256 << 10,
		SSTBlockBytes:    4 << 10,
	}
}

func TestPutRotateFlushAndReopen(t *testing.T) {
	opts := testOptions(t)
	e, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	value := bytes.Repeat([]byte("v"), 128)
	for i := 0; i < 600; i++ {
		if _, err := e.Put([]byte(fmt.Sprintf("k-%04d", i)), value); err != nil {
			t.Fatal(err)
		}
		if i%50 == 0 {
			if _, err := e.Rotate(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := e.Delete([]byte("k-0000")); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	e, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for i := 0; i < 600; i++ {
		got, ok, err := e.Get([]byte(fmt.Sprintf("k-%04d", i)))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if ok {
				t.Fatal("deleted key survived reopen")
			}
			continue
		}
		if !ok || !bytes.Equal(got, value) {
			t.Fatalf("key %d: ok=%v value=%d bytes", i, ok, len(got))
		}
	}
}

func TestCrashKeepsEveryAcknowledgedWrite(t *testing.T) {
	opts := testOptions(t)
	opts.MemtableBytes = 4 << 20
	opts.MaxInMemoryBytes = 16 << 20
	opts.WALSegmentBytes = 8 << 20
	e, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	const writes = 2000
	for i := 0; i < writes; i++ {
		key := fmt.Sprintf("crash-%05d", i)
		if _, err := e.Put([]byte(key), []byte(key+"-value")); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Crash(); err != nil {
		t.Fatal(err)
	}

	e, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for i := 0; i < writes; i++ {
		key := fmt.Sprintf("crash-%05d", i)
		got, ok, err := e.Get([]byte(key))
		if err != nil {
			t.Fatal(err)
		}
		if !ok || string(got) != key+"-value" {
			t.Fatalf("acknowledged write %s missing after crash", key)
		}
	}
}

func TestConcurrentWritersRotationAndFlush(t *testing.T) {
	opts := testOptions(t)
	opts.MemtableBytes = 32 << 10
	opts.MaxInMemoryBytes = 512 << 10
	opts.WALSegmentBytes = 128 << 10
	e, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	const writers = 8
	const perWriter = 1200
	value := bytes.Repeat([]byte("x"), 96)
	var wg sync.WaitGroup
	stopRotate := make(chan struct{})
	var rotateWG sync.WaitGroup
	rotateWG.Add(1)
	go func() {
		defer rotateWG.Done()
		ticker := time.NewTicker(500 * time.Microsecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopRotate:
				return
			case <-ticker.C:
				if _, err := e.Rotate(); err != nil {
					t.Errorf("rotate: %v", err)
					return
				}
			}
		}
	}()
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				key := fmt.Sprintf("w-%02d-%05d", id, i)
				if _, err := e.Put([]byte(key), value); err != nil {
					t.Errorf("put %s: %v", key, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(stopRotate)
	rotateWG.Wait()

	verifyConcurrentKeys(t, e, writers, perWriter, value)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	verifyConcurrentKeys(t, e, writers, perWriter, value)
}

func verifyConcurrentKeys(t *testing.T, e *Engine, writers, perWriter int, value []byte) {
	t.Helper()
	seen := make([]bool, writers*perWriter)
	if err := e.Walk(func(key string, got []byte) error {
		var id, idx int
		if _, err := fmt.Sscanf(key, "w-%02d-%05d", &id, &idx); err != nil {
			return nil
		}
		pos := id*perWriter + idx
		if pos < 0 || pos >= len(seen) {
			return nil
		}
		seen[pos] = true
		if !bytes.Equal(got, value) {
			t.Fatalf("value mismatch for %s", key)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for pos, ok := range seen {
		if !ok {
			t.Fatalf("key w-%02d-%05d unavailable", pos/perWriter, pos%perWriter)
		}
	}
}

func TestCrashAfterWALRotationAndTrim(t *testing.T) {
	opts := testOptions(t)
	opts.MemtableBytes = 8 << 10
	opts.MaxInMemoryBytes = 256 << 10
	opts.WALSegmentBytes = 16 << 10
	e, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	const writes = 6000
	value := bytes.Repeat([]byte("wal"), 32)
	for i := 0; i < writes; i++ {
		key := fmt.Sprintf("seg-%05d", i)
		if _, err := e.Put([]byte(key), value); err != nil {
			t.Fatal(err)
		}
		if i%137 == 0 {
			if _, err := e.Rotate(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := e.Crash(); err != nil {
		t.Fatal(err)
	}

	e, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	seen := make([]bool, writes)
	if err := e.Walk(func(key string, got []byte) error {
		var idx int
		if _, err := fmt.Sscanf(key, "seg-%05d", &idx); err != nil {
			return nil
		}
		if idx >= 0 && idx < len(seen) {
			seen[idx] = true
			if !bytes.Equal(got, value) {
				t.Fatalf("value mismatch for %s", key)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i, ok := range seen {
		if !ok {
			t.Fatalf("acknowledged write seg-%05d lost", i)
		}
	}
}

func TestTornWALTailIsIgnored(t *testing.T) {
	t.Run("partial header", func(t *testing.T) {
		opts := testOptions(t)
		opts.MemtableBytes = 4 << 20
		opts.MaxInMemoryBytes = 8 << 20
		opts.WALSegmentBytes = 8 << 20
		e, err := Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 50; i++ {
			if _, err := e.Put([]byte(fmt.Sprintf("tail-%02d", i)), []byte("ok")); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.Crash(); err != nil {
			t.Fatal(err)
		}
		appendToLastWAL(t, opts.Dir, []byte{1, 2, 3})
		verifyTailWrites(t, opts, 50)
	})

	t.Run("torn record body", func(t *testing.T) {
		opts := testOptions(t)
		opts.MemtableBytes = 4 << 20
		opts.MaxInMemoryBytes = 8 << 20
		opts.WALSegmentBytes = 8 << 20
		e, err := Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 50; i++ {
			if _, err := e.Put([]byte(fmt.Sprintf("tail-%02d", i)), []byte("ok")); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.Crash(); err != nil {
			t.Fatal(err)
		}
		garbage := make([]byte, 8+recordFixedBytes)
		garbage[0] = recordFixedBytes
		appendToLastWAL(t, opts.Dir, garbage)
		verifyTailWrites(t, opts, 50)
	})
}

func appendToLastWAL(t *testing.T, dir string, data []byte) {
	t.Helper()
	ids, err := listWALSegments(dir)
	if err != nil || len(ids) == 0 {
		t.Fatalf("list WAL: ids=%v err=%v", ids, err)
	}
	path := filepath.Join(dir, fmt.Sprintf("wal-%020d%s", ids[len(ids)-1], walSuffix))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func verifyTailWrites(t *testing.T, opts Options, count int) {
	t.Helper()
	e, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for i := 0; i < count; i++ {
		got, ok, err := e.Get([]byte(fmt.Sprintf("tail-%02d", i)))
		if err != nil {
			t.Fatal(err)
		}
		if !ok || string(got) != "ok" {
			t.Fatalf("acknowledged write tail-%02d lost", i)
		}
	}
}
