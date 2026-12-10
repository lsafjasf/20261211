package logdir

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Dir:                t.TempDir(),
		SegmentSize:        64 << 10,
		RollAt:             0.90,
		PreallocAt:         0.80,
		RetainSegments:     64,
		MaxExtraRatio:      DefaultMaxExtraRatio,
		PreallocRetries:    3,
		PreallocRetryDelay: time.Millisecond,
	}
}

func collect(t *testing.T, l *Log) [][]byte {
	t.Helper()
	var got [][]byte
	_, err := l.ReadAll(func(payload []byte, pos Position) error {
		got = append(got, append([]byte(nil), payload...))
		return nil
	})
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return got
}

func TestAppendRecover(t *testing.T) {
	cfg := testConfig(t)
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]byte{
		[]byte("alpha"),
		[]byte(""),
		bytes.Repeat([]byte("x"), 4096),
		[]byte("omega"),
	}
	for _, payload := range want {
		if _, err := l.Append(payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := collect(t, l)
	if len(got) != len(want) {
		t.Fatalf("got %d records, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("record %d mismatch", i)
		}
	}
	if got := l.Stats().RecoveryNanos; got <= 0 || got > int64(10*time.Second) {
		t.Fatalf("recovery duration = %dns", got)
	}
}

func TestDirectoryExclusiveLock(t *testing.T) {
	cfg := testConfig(t)
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(cfg); !errors.Is(err, ErrLocked) {
		t.Fatalf("second Open error = %v, want ErrLocked", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l, err = Open(cfg)
	if err != nil {
		t.Fatalf("reopen after unlock: %v", err)
	}
	_ = l.Close()
}

func TestPartialTailRecovery(t *testing.T) {
	cfg := testConfig(t)
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]byte{[]byte("one"), []byte("two"), []byte("three")}
	var last Position
	for _, payload := range want {
		last, err = l.Append(payload)
		if err != nil {
			t.Fatal(err)
		}
	}
	end := last.Offset + frameHeader + int64(last.Length)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(cfg.Dir, segmentName(last.Segment))
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var torn [frameHeader + 7]byte
	binary.LittleEndian.PutUint32(torn[0:4], frameMagic)
	binary.LittleEndian.PutUint32(torn[4:8], 7)
	copy(torn[frameHeader:], "partial")
	if _, err := f.WriteAt(torn[:], end); err != nil {
		t.Fatal(err)
	}
	_ = f.Sync()
	_ = f.Close()

	l, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := collect(t, l)
	if len(got) != len(want) {
		t.Fatalf("recovered %d records, want %d", len(got), len(want))
	}
	if _, err := l.Append([]byte("after-recovery")); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got = collect(t, l)
	if len(got) != len(want)+1 || string(got[len(got)-1]) != "after-recovery" {
		t.Fatalf("post-recovery append failed: %q", got)
	}
}

func TestSmoothRollAndPreallocation(t *testing.T) {
	cfg := testConfig(t)
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	payload := bytes.Repeat([]byte("r"), 1000)
	const batch = 5
	sawEarlySpare := false
	for i := 0; i < 4000; i += batch {
		inputs := make([][]byte, batch)
		for j := range inputs {
			inputs[j] = payload
		}
		positions, err := l.AppendBatch(inputs)
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		for _, pos := range positions {
			if pos.Offset+frameHeader+int64(pos.Length) > cfg.rollLimit() &&
				pos.Offset != 0 {
				t.Fatalf("record %d exceeded roll threshold: offset=%d", i, pos.Offset)
			}
		}
		if s := l.Stats(); s.SpareCapacity > 0 && s.ActiveBytes < cfg.rollLimit() {
			sawEarlySpare = true
		}
	}
	s := l.Stats()
	if !sawEarlySpare {
		t.Fatal("successor segment was not preallocated before the roll watermark")
	}
	if s.Rolls == 0 {
		t.Fatal("expected at least one roll")
	}
	if s.PreallocSuccessRatio < 0.9999 {
		t.Fatalf("preallocation success ratio = %f", s.PreallocSuccessRatio)
	}
	if s.LastPreallocError != "" {
		t.Fatalf("preallocation error: %s", s.LastPreallocError)
	}
	if s.ExtraDiskRatio > cfg.MaxExtraRatio {
		t.Fatalf("extra disk ratio = %f, want <= %f", s.ExtraDiskRatio, cfg.MaxExtraRatio)
	}
	if s.PhysicalOverheadRatio > cfg.MaxExtraRatio {
		t.Fatalf("physical overhead = %f, want <= %f",
			s.PhysicalOverheadRatio, cfg.MaxExtraRatio)
	}
}

func TestConcurrentAppendRecovery(t *testing.T) {
	cfg := testConfig(t)
	cfg.RetainSegments = 64
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	const writers, perWriter = 8, 80
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				msg := []byte(fmt.Sprintf("%02d:%03d", id, i))
				if _, err := l.Append(msg); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := collect(t, l)
	if len(got) != writers*perWriter {
		t.Fatalf("got %d records, want %d", len(got), writers*perWriter)
	}
	seen := make(map[string]bool, len(got))
	for _, msg := range got {
		seen[string(msg)] = true
	}
	for w := 0; w < writers; w++ {
		for i := 0; i < perWriter; i++ {
			key := fmt.Sprintf("%02d:%03d", w, i)
			if !seen[key] {
				t.Fatalf("missing record %s", key)
			}
		}
	}
}

func TestRetentionBoundsLiveSegments(t *testing.T) {
	cfg := testConfig(t)
	cfg.RetainSegments = 3
	cfg.RetainBytes = 0
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("z"), 1500)
	for i := 0; i < 200; i++ {
		if _, err := l.Append(payload); err != nil {
			t.Fatal(err)
		}
	}
	if got := l.Stats().RetainedSegments; got > 3 {
		t.Fatalf("retained %d segments, want <= 3", got)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	ids, err := listSegmentIDs(cfg.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) > 3 {
		t.Fatalf("found %d segment files, want <= 3", len(ids))
	}
}

func TestSegmentIDsAreMonotonic(t *testing.T) {
	cfg := testConfig(t)
	cfg.RetainSegments = 3
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for i := 0; i < 100; i++ {
		if _, err := l.Append(bytes.Repeat([]byte("a"), 2000)); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := listSegmentIDs(cfg.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if !sort.SliceIsSorted(ids, func(i, j int) bool { return ids[i] < ids[j] }) {
		t.Fatalf("segment IDs not sorted: %v", ids)
	}
	if ids[len(ids)-1] != l.Stats().ActiveSegment {
		t.Fatalf("active=%d, highest file=%d", l.Stats().ActiveSegment, ids[len(ids)-1])
	}
}

func crashClose(l *Log) {
	if l.current != nil {
		_ = l.current.file.Close()
	}
	if l.spare != nil {
		_ = l.spare.file.Close()
	}
	if l.lock != nil {
		_ = l.lock.Close()
		l.lock = nil
	}
	l.closed = true
}

func TestNoAcknowledgedWriteLossAfterCrash(t *testing.T) {
	cfg := testConfig(t)
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	const records, batch = 3000, 50
	for i := 0; i < records; i += batch {
		inputs := make([][]byte, batch)
		for j := range inputs {
			inputs[j] = []byte(fmt.Sprintf("record-%04d", i+j))
		}
		if _, err := l.AppendBatch(inputs); err != nil {
			t.Fatal(err)
		}
	}
	if l.Stats().Rolls == 0 {
		t.Fatal("test did not exercise rollover")
	}
	crashClose(l)

	l, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := collect(t, l)
	if len(got) != records {
		t.Fatalf("recovered %d records, want %d", len(got), records)
	}
	for i, msg := range got {
		want := fmt.Sprintf("record-%04d", i)
		if string(msg) != want {
			t.Fatalf("record %d = %q, want %q", i, msg, want)
		}
	}
	if s := l.Stats(); s.RecoveryNanos <= 0 || s.RecoveryNanos > int64(10*time.Second) {
		t.Fatalf("recovery duration = %dns", s.RecoveryNanos)
	}
}

func TestRecoveryBudgetOnFullSegment(t *testing.T) {
	cfg := testConfig(t)
	cfg.SegmentSize = 4 << 20
	cfg.RollAt = 0.95
	cfg.PreallocAt = 0.90
	cfg.RetainSegments = 4
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	const batch, batches = 512, 120
	payload := bytes.Repeat([]byte("q"), 64)
	inputs := make([][]byte, batch)
	for i := range inputs {
		inputs[i] = payload
	}
	for i := 0; i < batches; i++ {
		if _, err := l.AppendBatch(inputs); err != nil {
			t.Fatal(err)
		}
	}
	crashClose(l)

	start := time.Now()
	l, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if count, err := l.ReadAll(func([]byte, Position) error { return nil }); err != nil {
		t.Fatal(err)
	} else if count != batch*batches {
		t.Fatalf("recovered %d records, want %d", count, batch*batches)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("recovery took %v", elapsed)
	}
	if s := l.Stats(); s.RecoveryNanos <= 0 || s.RecoveryNanos > int64(10*time.Second) {
		t.Fatalf("recovery stat = %dns", s.RecoveryNanos)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}
