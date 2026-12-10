package wal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func waitAppend(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Append did not complete within 5s")
		return nil
	}
}

func appendAsync(w *WAL, writer string, payload []byte) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- w.Append(writer, payload) }()
	return ch
}

func TestAppendDurabilityAndRecover(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wal.log")
	cfg := DefaultConfig(path)
	cfg.ChunkBytes = 4096
	w, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	const count = 12
	for i := 0; i < count; i++ {
		payload := []byte(fmt.Sprintf("durable-record-%02d", i))
		if err := w.Append(fmt.Sprintf("writer-%d", i%3), payload); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	records, err := Recover(path)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(records) != count {
		t.Fatalf("recovered %d records, want %d", len(records), count)
	}
	for i, record := range records {
		if got := string(record.Payload); got != fmt.Sprintf("durable-record-%02d", i) {
			t.Fatalf("record %d payload = %q", i, got)
		}
		if record.Writer != fmt.Sprintf("writer-%d", i%3) {
			t.Fatalf("record %d writer = %q", i, record.Writer)
		}
	}
}

func TestConcurrentWritersNoLossAcrossInterleavedChunks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concurrent.log")
	cfg := DefaultConfig(path)
	cfg.Sync = false
	cfg.ChunkBytes = 1024
	cfg.SyncInterval = time.Millisecond
	w, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	const writers = 16
	const perWriter = 80
	var wg sync.WaitGroup
	var expectedMu sync.Mutex
	expected := make(map[string]int)

	for writerID := 0; writerID < writers; writerID++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			writer := fmt.Sprintf("writer-%02d", id)
			for i := 0; i < perWriter; i++ {
				payload := make([]byte, 4096)
				key := fmt.Sprintf("%s-%04d", writer, i)
				copy(payload, key)

				expectedMu.Lock()
				expected[key]++
				expectedMu.Unlock()

				if err := w.Append(writer, payload); err != nil {
					t.Errorf("Append %s/%d: %v", writer, i, err)
					return
				}
			}
		}(writerID)
	}
	wg.Wait()
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	records, err := Recover(path)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(records) != writers*perWriter {
		t.Fatalf("recovered %d logical records, want %d", len(records), writers*perWriter)
	}

	actual := make(map[string]int)
	for _, record := range records {
		key := strings.TrimRight(string(record.Payload[:64]), "\x00")
		actual[key]++
		if len(record.Payload) != 4096 {
			t.Fatalf("record %s payload length = %d", record.Writer, len(record.Payload))
		}
	}
	for key, count := range expected {
		if actual[key] != count {
			t.Fatalf("key %q count = %d, want %d", key, actual[key], count)
		}
	}
}

func TestLargeRequestSharesWorkerWithSmallRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mixed.log")
	const bigPayloadSize = 512 << 10
	cfg := DefaultConfig(path)
	cfg.Sync = false
	cfg.ChunkBytes = 8192
	w, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	big := appendAsync(w, "big-writer", make([]byte, bigPayloadSize))
	time.Sleep(20 * time.Millisecond)
	small := appendAsync(w, "small-writer", []byte("small-payload"))

	if err := waitAppend(t, big); err != nil {
		t.Fatalf("large Append: %v", err)
	}
	if err := waitAppend(t, small); err != nil {
		t.Fatalf("small Append: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	records, err := Recover(path)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("recovered %d records, want 2", len(records))
	}
	lengths := map[string]int{"big-writer": bigPayloadSize, "small-writer": len("small-payload")}
	for _, record := range records {
		if len(record.Payload) != lengths[record.Writer] {
			t.Fatalf("record %s length=%d, want %d", record.Writer, len(record.Payload), lengths[record.Writer])
		}
	}
}

func TestValidationAndClosedBehavior(t *testing.T) {
	path := filepath.Join(t.TempDir(), "closed.log")
	cfg := DefaultConfig(path)
	cfg.MaxPayloadBytes = 16
	w, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if err := w.Append("", []byte("x")); !errors.Is(err, ErrInvalidWriter) {
		t.Fatalf("empty writer error = %v, want ErrInvalidWriter", err)
	}
	if err := w.Append("w", make([]byte, 17)); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("oversized error = %v, want ErrPayloadTooLarge", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := w.Append("w", []byte("x")); !errors.Is(err, ErrClosed) {
		t.Fatalf("append after close error = %v, want ErrClosed", err)
	}
}

func TestRecoverRejectsTornTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "torn.log")
	cfg := DefaultConfig(path)
	cfg.Sync = false
	w, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := w.Append("w", []byte("complete")); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(chunkMagic + "\x01\x00\x00\x01")); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	records, err := Recover(path)
	if !errors.Is(err, ErrTornTail) {
		t.Fatalf("Recover error = %v, want ErrTornTail; records=%d", err, len(records))
	}
	if len(records) != 1 {
		t.Fatalf("complete records before torn tail = %d, want 1", len(records))
	}
}
