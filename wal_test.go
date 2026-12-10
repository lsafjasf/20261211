package walcap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

func testOptions(t *testing.T, dir string) Options {
	t.Helper()
	return Options{
		Dir:                  dir,
		InitialCapacityBytes: 4 << 20,
		ExpandStepBytes:      16 << 10,
		SegmentBytes:         64 << 10,
		MaxRecordBytes:       16 << 10,
		MaxQueueWait:         2 * time.Second,
		CommitBatchBytes:     1 << 20,
	}
}

func payloadFor(id int) []byte {
	pad := bytes.Repeat([]byte{byte(id % 251)}, 64+id%64)
	return append([]byte(fmt.Sprintf("%06d|", id)), pad...)
}

func readAll(t *testing.T, w *WAL) map[uint64][]byte {
	t.Helper()
	got := make(map[uint64][]byte)
	var last uint64
	_, err := w.ReadCommitted(context.Background(), func(seq uint64, payload []byte) error {
		if seq != last+1 {
			t.Fatalf("non-contiguous replay: seq=%d last=%d", seq, last)
		}
		last = seq
		got[seq] = append([]byte(nil), payload...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAppendReopenRoundTrip(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	want := make([][]byte, 0, 120)
	for i := 0; i < 120; i++ {
		payload := payloadFor(i)
		want = append(want, payload)
		seq, err := w.Append(context.Background(), payload)
		if err != nil {
			t.Fatal(err)
		}
		if seq != uint64(i+1) {
			t.Fatalf("seq=%d want %d", seq, i+1)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	w, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	got := readAll(t, w)
	if len(got) != len(want) {
		t.Fatalf("recovered %d records, want %d", len(got), len(want))
	}
	for i, payload := range want {
		if !bytes.Equal(got[uint64(i+1)], payload) {
			t.Fatalf("record %d changed", i+1)
		}
	}
	stats := w.Stats()
	if stats.ValidDataBytes == 0 || stats.DurableSeq != uint64(len(want)) {
		t.Fatalf("bad stats: %+v", stats)
	}
}

func TestOnlineExpansionUnderContinuousWrites(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	opts.InitialCapacityBytes = 32 << 10
	opts.SegmentBytes = 128 << 10
	opts.MaxQueueWait = 2 * time.Second
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}

	const writers, each = 8, 150
	done := make(chan struct{})
	var expandWG sync.WaitGroup
	expandWG.Add(1)
	go func() {
		defer expandWG.Done()
		for {
			select {
			case <-done:
				return
			default:
				if _, err := w.Expand(16 << 10); err != nil &&
					!errors.Is(err, ErrClosed) {
					t.Errorf("expand: %v", err)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}
	}()

	want := make(map[string]struct{}, writers*each)
	var mu sync.Mutex
	var appWG sync.WaitGroup
	appWG.Add(writers)
	errs := make(chan error, writers)
	for writer := 0; writer < writers; writer++ {
		go func(id int) {
			defer appWG.Done()
			for i := 0; i < each; i++ {
				payload := payloadFor(id*each + i)
				_, err := w.Append(context.Background(), payload)
				if err != nil {
					errs <- err
					return
				}
				mu.Lock()
				want[string(payload)] = struct{}{}
				mu.Unlock()
			}
		}(writer)
	}
	appWG.Wait()
	close(done)
	expandWG.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	stats := w.Stats()
	if stats.Expansions == 0 {
		t.Fatal("expected at least one online expansion")
	}
	if stats.MaxExpansion > 10*time.Second {
		t.Fatalf("expansion took %s", stats.MaxExpansion)
	}
	if stats.MaxQueueWait > 500*time.Millisecond {
		t.Fatalf("queue wait %s exceeds 500ms", stats.MaxQueueWait)
	}
	if stats.TemporaryRatio > 0.05 {
		t.Fatalf("temporary ratio %.6f", stats.TemporaryRatio)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	w, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	got := readAll(t, w)
	if len(got) != len(want) {
		t.Fatalf("recovered %d, acked %d", len(got), len(want))
	}
	for _, payload := range got {
		if _, ok := want[string(payload)]; !ok {
			t.Fatalf("unexpected or partial payload %q", payload)
		}
	}
}

func TestCrashWithTornTailKeepsAcknowledgedPrefix(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	want := make(map[string]struct{})
	for i := 0; i < 80; i++ {
		payload := payloadFor(i)
		if _, err := w.Append(context.Background(), payload); err != nil {
			t.Fatal(err)
		}
		want[string(payload)] = struct{}{}
	}
	if err := w.Crash(); err != nil {
		t.Fatal(err)
	}

	ids, err := listSegmentIDs(dir)
	if err != nil {
		t.Fatal(err)
	}
	last := ids[len(ids)-1]
	f, err := os.OpenFile(segmentPath(dir, last), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte{0xde, 0xad, 0xbe, 0xef, 1, 2, 3, 4, 5}); err != nil {
		t.Fatal(err)
	}
	f.Close()

	w, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	got := readAll(t, w)
	if len(got) != len(want) {
		t.Fatalf("recovered %d records, want %d", len(got), len(want))
	}
	for _, payload := range got {
		if _, ok := want[string(payload)]; !ok {
			t.Fatalf("partial or unknown record survived")
		}
	}
}

func TestSealedCorruptionIsRejected(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := w.Append(context.Background(), payloadFor(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	ids, err := listSegmentIDs(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := segmentPath(dir, ids[0])
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[segmentHeaderSize+recordHeaderSize] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(opts); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open error = %v, want ErrCorrupt", err)
	}
}

func TestCapacityWaitIsBounded(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	opts.InitialCapacityBytes = 1 << 10
	opts.MaxQueueWait = 100 * time.Millisecond
	opts.AutoExpand = false
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	payload := bytes.Repeat([]byte("x"), 2<<10)
	start := time.Now()
	_, err = w.Append(context.Background(), payload)
	if !errors.Is(err, ErrCapacityTimeout) {
		t.Fatalf("Append error = %v, want capacity timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("capacity wait took %s", elapsed)
	}
	if w.Stats().ValidDataBytes != 0 {
		t.Fatal("timeout admitted data")
	}
}

func hashFile(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

func TestExpandDoesNotRewriteCommittedSegments(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	opts.InitialCapacityBytes = 1 << 20
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		if _, err := w.Append(context.Background(), payloadFor(i)); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := listSegmentIDs(dir)
	if err != nil {
		t.Fatal(err)
	}
	before := make(map[uint64][32]byte)
	for _, id := range ids {
		before[id] = hashFile(t, segmentPath(dir, id))
	}
	valid := w.Stats().ValidDataBytes
	result, err := w.Expand(valid / 10)
	if err != nil {
		t.Fatal(err)
	}
	if result.Duration > 10*time.Second {
		t.Fatalf("expansion duration %s", result.Duration)
	}
	if result.TemporaryBytes != 0 || result.TemporaryRatio > 0.05 {
		t.Fatalf("expansion temp %d ratio %.6f", result.TemporaryBytes, result.TemporaryRatio)
	}
	if result.ValidDataBytes != valid {
		t.Fatalf("valid bytes changed: %d -> %d", valid, result.ValidDataBytes)
	}
	for id, hash := range before {
		if got := hashFile(t, segmentPath(dir, id)); got != hash {
			t.Fatalf("committed segment %d was rewritten", id)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestAutoExpansionPersistsCapacity(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	opts.InitialCapacityBytes = 2 << 10
	opts.ExpandStepBytes = 8 << 10
	opts.AutoExpand = true
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("a"), 12<<10)
	if _, err := w.Append(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
	stats := w.Stats()
	if stats.Expansions == 0 || stats.CapacityBytes < int64(recordHeaderSize+len(payload)) {
		t.Fatalf("auto expansion did not apply: %+v", stats)
	}
	capacity := stats.CapacityBytes
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	w, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if got := w.Stats().CapacityBytes; got < capacity {
		t.Fatalf("capacity regressed after reopen: %d < %d", got, capacity)
	}
}

func TestConcurrentCommittedReadSeesOnlyCompleteRecords(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	opts.SegmentBytes = 32 << 10
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	const writers, each = 6, 120
	done := make(chan struct{})
	var writersWG sync.WaitGroup
	writersWG.Add(writers)
	for writer := 0; writer < writers; writer++ {
		go func(id int) {
			defer writersWG.Done()
			for i := 0; i < each; i++ {
				if _, err := w.Append(context.Background(), payloadFor(id*each+i)); err != nil {
					t.Errorf("append: %v", err)
					return
				}
			}
		}(writer)
	}
	go func() {
		writersWG.Wait()
		close(done)
	}()

	var reads int
	for {
		select {
		case <-done:
			goto finished
		default:
		}
		reads++
		_, err := w.ReadCommitted(context.Background(),
			func(seq uint64, payload []byte) error {
				if len(payload) < 7 || payload[6] != '|' {
					return fmt.Errorf("partial payload at seq %d", seq)
				}
				return nil
			})
		if err != nil {
			t.Fatalf("concurrent read: %v", err)
		}
	}

finished:
	writersWG.Wait()
	if reads == 0 {
		t.Fatal("reader made no progress")
	}
	got := readAll(t, w)
	if len(got) != writers*each {
		t.Fatalf("recovered %d records, want %d", len(got), writers*each)
	}
}

func TestManifestFallsBackToPreviousSlot(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	opts.InitialCapacityBytes = 64 << 10
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	want := make(map[string]struct{})
	for i := 0; i < 100; i++ {
		payload := payloadFor(i)
		if _, err := w.Append(context.Background(), payload); err != nil {
			t.Fatal(err)
		}
		want[string(payload)] = struct{}{}
	}
	if _, err := w.Expand(32 << 10); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(manifestPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	newest, newestIndex := manifestSlot{}, 0
	for index := 0; index < manifestSlotCount; index++ {
		start := index * manifestSlotSize
		slot, ok := decodeManifestSlot(raw[start : start+manifestSlotSize])
		if ok && slot.generation > newest.generation {
			newest, newestIndex = slot, index
		}
	}
	if newest.generation == 0 {
		t.Fatal("no manifest slot found")
	}
	raw[newestIndex*manifestSlotSize+40] ^= 0xff
	if err := os.WriteFile(manifestPath(dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	w, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	got := readAll(t, w)
	if len(got) != len(want) {
		t.Fatalf("recovered %d, want %d", len(got), len(want))
	}
}

func TestShortFinalSegmentHeaderIsIgnored(t *testing.T) {
	dir := t.TempDir()
	opts := testOptions(t, dir)
	w, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if _, err := w.Append(context.Background(), payloadFor(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Crash(); err != nil {
		t.Fatal(err)
	}
	ids, err := listSegmentIDs(dir)
	if err != nil {
		t.Fatal(err)
	}
	newID := ids[len(ids)-1] + 1
	if err := os.WriteFile(segmentPath(dir, newID), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w, err = Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	got := readAll(t, w)
	if len(got) != 30 {
		t.Fatalf("recovered %d, want 30", len(got))
	}
}
