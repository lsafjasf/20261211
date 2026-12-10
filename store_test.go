package walfence

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Dir:       t.TempDir(),
		BatchWait: 100 * time.Microsecond,
		MaxBatch:  64,
		QueueSize: 1024,
	}
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(testConfig(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func commitMust(t *testing.T, w *Writer, key, payload string) Ack {
	t.Helper()
	ack, err := w.Commit(context.Background(), key, []byte(payload))
	if err != nil {
		t.Fatalf("Commit(%s): %v", key, err)
	}
	return ack
}

func recoveredDataByKey(t *testing.T, s *Store) map[string]Record {
	t.Helper()
	out := make(map[string]Record)
	for _, record := range s.RecoveredRecords() {
		if record.Type == recordData {
			out[record.Key] = record
		}
	}
	return out
}

func TestCommitDurableAndReopen(t *testing.T) {
	cfg := testConfig(t)
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.AcquireWriter("writer-a")
	if err != nil {
		t.Fatal(err)
	}

	want := make(map[string]string)
	for i := 0; i < 40; i++ {
		key := fmt.Sprintf("key-%03d", i)
		payload := fmt.Sprintf("value-%03d", i)
		ack := commitMust(t, w, key, payload)
		if ack.LSN == 0 || ack.Generation != 1 {
			t.Fatalf("unexpected ack: %+v", ack)
		}
		want[key] = payload
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	records := recoveredDataByKey(t, s2)
	if len(records) != len(want) {
		t.Fatalf("recovered %d data records, want %d", len(records), len(want))
	}
	for key, payload := range want {
		record, ok := records[key]
		if !ok {
			t.Fatalf("missing recovered key %s", key)
		}
		if string(record.Payload) != payload {
			t.Fatalf("payload mismatch for %s: %q want %q", key, record.Payload, payload)
		}
	}
}

func TestIdempotentCommitHasOneWALRecord(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	w, err := s.AcquireWriter("idempotent-writer")
	if err != nil {
		t.Fatal(err)
	}

	first := commitMust(t, w, "same-key", "same-value")
	second, err := w.Commit(ctx, "same-key", []byte("same-value"))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Replayed || second.LSN != first.LSN {
		t.Fatalf("sequential replay = %+v, want same LSN %d", second, first.LSN)
	}

	const goroutines = 16
	var wg sync.WaitGroup
	acks := make([]Ack, goroutines)
	errs := make([]error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			acks[index], errs[index] = w.Commit(ctx, "concurrent-key", []byte("concurrent-value"))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent commit %d: %v", i, err)
		}
	}
	concurrentLSN := acks[0].LSN
	for _, ack := range acks[1:] {
		if ack.LSN != concurrentLSN {
			t.Fatalf("concurrent duplicates got LSN %d and %d", concurrentLSN, ack.LSN)
		}
	}

	scan, err := scanWAL(walPath(s.Dir()))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, frame := range scan.frames {
		if frame.Type == recordData && (frame.Key == "same-key" || frame.Key == "concurrent-key") {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("WAL contains %d records for idempotent keys, want 2", count)
	}
}

func TestFenceRejectsOldGenerationAfterBoundary(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	oldWriter, err := s.AcquireWriter("old-writer")
	if err != nil {
		t.Fatal(err)
	}
	preAck := commitMust(t, oldWriter, "before-fence", "durable-old")

	result, err := s.Fence(ctx, "migration-1")
	if err != nil {
		t.Fatalf("Fence: %v", err)
	}
	if result.OldGeneration != 1 || result.NewGeneration != 2 || result.BoundaryLSN == 0 {
		t.Fatalf("bad fence result: %+v", result)
	}
	if result.RejectWindowMS > 2000 {
		t.Fatalf("fence reject window %.2f ms exceeds 2000 ms", result.RejectWindowMS)
	}

	if _, err := oldWriter.Commit(ctx, "after-fence-old", []byte("must-not-append")); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("old writer error = %v, want ErrStaleGeneration", err)
	}
	if _, err := oldWriter.Commit(ctx, "before-fence", []byte("durable-old")); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("old replay after fence error = %v, want ErrStaleGeneration", err)
	}

	newWriter, err := s.AcquireWriter("new-writer")
	if err != nil {
		t.Fatal(err)
	}
	newAck := commitMust(t, newWriter, "after-fence-new", "durable-new")
	if newAck.Generation != 2 {
		t.Fatalf("new ack generation = %d, want 2", newAck.Generation)
	}

	scan, err := scanWAL(walPath(s.Dir()))
	if err != nil {
		t.Fatal(err)
	}
	var boundary int64 = -1
	for i, frame := range scan.frames {
		if frame.Type == recordFence && frame.LSN == result.BoundaryLSN {
			boundary = int64(i)
		}
	}
	if boundary < 0 {
		t.Fatal("fence frame not found")
	}
	for _, frame := range scan.frames[boundary+1:] {
		if frame.Type == recordData && frame.Generation < result.NewGeneration {
			t.Fatalf("old-generation frame %+v appears after fence boundary", frame)
		}
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Generation() != 2 {
		t.Fatalf("recovered generation = %d, want 2", s2.Generation())
	}
	records := recoveredDataByKey(t, s2)
	if string(records["before-fence"].Payload) != "durable-old" {
		t.Fatal("pre-fence acknowledged record lost")
	}
	if string(records["after-fence-new"].Payload) != "durable-new" {
		t.Fatal("post-fence acknowledged record lost")
	}
	if _, ok := records["after-fence-old"]; ok {
		t.Fatal("rejected old-generation write became visible after recovery")
	}
	if _, err := s2.Commit(ctx, Token{WriterID: "old-writer", Generation: 1}, "recovery-old", nil); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("recovered old token error = %v, want stale", err)
	}

	_ = preAck
	_ = newAck
}

func TestMultipleFencesAndRecovery(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	expected := make(map[string]string)
	current, err := s.AcquireWriter("cycling-writer")
	if err != nil {
		t.Fatal(err)
	}
	for generation := uint64(1); generation <= 8; generation++ {
		if current.token.Generation != generation {
			t.Fatalf("writer generation = %d, want %d", current.token.Generation, generation)
		}
		for i := 0; i < 10; i++ {
			key := fmt.Sprintf("g%d-key-%02d", generation, i)
			payload := fmt.Sprintf("g%d-value-%02d", generation, i)
			commitMust(t, current, key, payload)
			expected[key] = payload
		}
		result, err := s.Fence(ctx, fmt.Sprintf("cycle-%d", generation))
		if err != nil {
			t.Fatal(err)
		}
		if result.NewGeneration != generation+1 {
			t.Fatalf("fence new gen = %d, want %d", result.NewGeneration, generation+1)
		}
		current, err = current.Renew()
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Generation() != 9 {
		t.Fatalf("final recovered generation = %d, want 9", s2.Generation())
	}
	records := recoveredDataByKey(t, s2)
	if len(records) != len(expected) {
		t.Fatalf("recovered %d records, want %d", len(records), len(expected))
	}
	for key, payload := range expected {
		if string(records[key].Payload) != payload {
			t.Fatalf("lost or changed record %s", key)
		}
	}
}

func TestTornTailIsTruncatedAndPriorWritesSurvive(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t)
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := s.AcquireWriter("torn-writer")
	for i := 0; i < 25; i++ {
		commitMust(t, w, fmt.Sprintf("safe-%02d", i), "safe-payload")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	path := walPath(cfg.Dir)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("WALFENCE\x01\x09partial-frame")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	records := recoveredDataByKey(t, s2)
	if len(records) != 25 {
		t.Fatalf("recovered %d safe records after torn tail, want 25", len(records))
	}
	w2, err := s2.AcquireWriter("torn-writer")
	if err != nil {
		t.Fatal(err)
	}
	ack, err := w2.Commit(ctx, "after-truncation", []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	if ack.LSN == 0 {
		t.Fatal("commit after torn recovery failed to assign LSN")
	}
}

func TestFenceIsPersistedInMetadata(t *testing.T) {
	s := openTestStore(t)
	result, err := s.Fence(context.Background(), "metadata-check")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(s.Dir(), metadataFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), fmt.Sprintf(`"current_generation": %d`, result.NewGeneration)) {
		t.Fatalf("metadata does not contain generation %d: %s", result.NewGeneration, data)
	}
}
