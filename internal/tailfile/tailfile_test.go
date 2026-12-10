package tailfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tailfile/internal/format"
)

func writeRecords(t *testing.T, path string, payloads ...[]byte) *Writer {
	t.Helper()
	writer, err := Create(path, Options{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	for i, payload := range payloads {
		if _, err := writer.Append(payload); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return writer
}

func payloads(count, size int, salt byte) [][]byte {
	out := make([][]byte, count)
	for i := range out {
		out[i] = bytes.Repeat([]byte{salt + byte(i)}, size)
	}
	return out
}

func appendBytes(t *testing.T, path string, data []byte) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		t.Fatalf("write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return info.Size()
}

func truncateFile(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.Truncate(path, size); err != nil {
		t.Fatalf("truncate: %v", err)
	}
}

func TestHealthyOpenAppendAndVerify(t *testing.T) {
	path := filepath.Join(t.TempDir(), "healthy.log")
	writeRecords(t, path, payloads(8, 4096, 3)...)

	started := time.Now()
	file, err := Open(path, Options{})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer file.Close()
	if elapsed > 2*time.Second {
		t.Fatalf("healthy open took %v", elapsed)
	}
	if file.NextSeq() != 8 || file.LastRecord().Seq != 7 {
		t.Fatalf("next seq=%d last=%+v", file.NextSeq(), file.LastRecord())
	}
	report, err := file.Verify()
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !report.Healthy || report.Records != 8 || report.ValidBytes != file.Size() {
		t.Fatalf("unexpected report: %+v", report)
	}

	writer, err := OpenForAppend(path, Options{})
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	if _, err := writer.Append([]byte("after reopen")); err != nil {
		t.Fatalf("append after reopen: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	report, err = Verify(path, Options{})
	if err != nil {
		t.Fatalf("verify after append: %v", err)
	}
	if !report.Healthy || report.Records != 9 {
		t.Fatalf("unexpected report after append: %+v", report)
	}
}

func TestZeroLengthPayload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty-records.log")
	writeRecords(t, path, []byte{}, []byte{}, []byte{1})
	report, err := Verify(path, Options{})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !report.Healthy || report.Records != 3 {
		t.Fatalf("unexpected report: %+v", report)
	}
	file, err := Open(path, Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer file.Close()
	if file.NextSeq() != 3 {
		t.Fatalf("next seq=%d", file.NextSeq())
	}
}

func TestHalfWrittenTailClassification(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.log")
	writeRecords(t, base, payloads(3, 8192, 11)...)
	data, err := os.ReadFile(base)
	if err != nil {
		t.Fatalf("read base: %v", err)
	}
	frameStart := int64(format.FileHeaderSize + 2*format.MinFrameSize + 2*8192)
	cuts := []int64{
		frameStart + 1,
		frameStart + 8,
		frameStart + 23,
		frameStart + format.RecordHeaderSize + 100,
		frameStart + int64(format.RecordHeaderSize+8192+12),
	}
	for _, cut := range cuts {
		t.Run(fmt.Sprintf("cut-%d", cut-frameStart), func(t *testing.T) {
			path := filepath.Join(dir, fmt.Sprintf("half-%d.log", cut-frameStart))
			if err := os.WriteFile(path, data[:cut], 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			report, err := Verify(path, Options{})
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			assertTailError(t, report, TailHalfWritten, frameStart, cut-frameStart)
		})
	}
}

func TestStaleAndForgedTailClassification(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.log")
	writeRecords(t, base, payloads(5, 2048, 21)...)
	data, err := os.ReadFile(base)
	if err != nil {
		t.Fatalf("read base: %v", err)
	}
	oldSize := int64(len(data))
	oldFrameStart := int64(format.FileHeaderSize)
	oldFrameLen := int64(format.MinFrameSize + 2048)
	oldFrame := append([]byte(nil), data[oldFrameStart:oldFrameStart+oldFrameLen]...)
	oldTrailer := append([]byte(nil), oldFrame[oldFrameLen-int64(format.TrailerSize):]...)

	t.Run("stale-zero-padding", func(t *testing.T) {
		path := filepath.Join(dir, "stale-pad.log")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		appendBytes(t, path, make([]byte, 4096))
		report, _ := Verify(path, Options{})
		assertTailError(t, report, TailStale, oldSize, 4096)
	})

	t.Run("stale-old-trailer", func(t *testing.T) {
		path := filepath.Join(dir, "stale-trailer.log")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		appendBytes(t, path, oldTrailer)
		report, _ := Verify(path, Options{})
		assertTailError(t, report, TailStale, oldSize, int64(len(oldTrailer)))
	})

	t.Run("stale-old-frame", func(t *testing.T) {
		path := filepath.Join(dir, "stale-frame.log")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		appendBytes(t, path, oldFrame)
		report, _ := Verify(path, Options{})
		assertTailError(t, report, TailStale, oldSize, oldFrameLen)
	})

	t.Run("forged-bad-crc", func(t *testing.T) {
		path := filepath.Join(dir, "forged-crc.log")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		forged := append([]byte(nil), oldTrailer...)
		forged[36] ^= 0xff
		appendBytes(t, path, forged)
		report, _ := Verify(path, Options{})
		assertTailError(t, report, TailForged, oldSize, int64(format.TrailerSize))
	})

	t.Run("forged-future-sequence", func(t *testing.T) {
		path := filepath.Join(dir, "forged-seq.log")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		forged := format.EncodeTrailer(format.Trailer{
			Seq:          99,
			RecordLen:    uint64(oldFrameLen),
			RecordStart:  uint64(oldSize),
			FileEnd:      uint64(oldSize) + uint64(oldFrameLen),
			PayloadCRC32: format.CRC(make([]byte, 2048)),
		})
		appendBytes(t, path, forged)
		report, _ := Verify(path, Options{})
		assertTailError(t, report, TailForged, oldSize, int64(format.TrailerSize))
	})

	t.Run("forged-random", func(t *testing.T) {
		path := filepath.Join(dir, "forged-random.log")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		noise := bytes.Repeat([]byte{0xde, 0xad, 0xbe, 0xef}, 32)
		appendBytes(t, path, noise)
		report, _ := Verify(path, Options{})
		assertTailError(t, report, TailForged, oldSize, int64(len(noise)))
	})
}

func assertTailError(t *testing.T, report *Report, class TailClass, offset, length int64) {
	t.Helper()
	if report == nil {
		t.Fatal("nil report")
	}
	if report.Healthy || report.Error == nil {
		t.Fatalf("expected %s, got healthy report %+v", class, report)
	}
	if report.Error.Class != class {
		t.Fatalf("class=%s, want %s (%s)", report.Error.Class, class, report.Error.Reason)
	}
	if report.Error.Offset != offset || report.Error.Length != length {
		t.Fatalf("span=[%d,%d), want [%d,%d); reason=%s",
			report.Error.Offset, report.Error.Offset+report.Error.Length,
			offset, offset+length, report.Error.Reason)
	}
	if len(report.Spans) != 1 || report.Spans[0] != report.Error.Span() {
		t.Fatalf("spans=%+v error=%+v", report.Spans, report.Error)
	}
}

func TestOpenReturnsTypedTailError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.log")
	writeRecords(t, path, payloads(2, 128, 5)...)
	appendBytes(t, path, bytes.Repeat([]byte{0xab}, 64))
	_, err := Open(path, Options{})
	var tailErr *TailError
	if !errors.As(err, &tailErr) {
		t.Fatalf("expected TailError, got %v", err)
	}
	if tailErr.Class != TailForged {
		t.Fatalf("class=%s", tailErr.Class)
	}
}

func TestHeaderFirstRecordPastEOFIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad-header.log")
	header := format.EncodeFileHeader(1024)
	if err := os.WriteFile(path, header, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	report, err := Verify(path, Options{})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if report.Healthy || report.Error == nil || report.Error.Class != TailHeaderBad {
		t.Fatalf("unexpected report: %+v", report)
	}
	_, err = Open(path, Options{})
	var tailErr *TailError
	if !errors.As(err, &tailErr) || tailErr.Class != TailHeaderBad {
		t.Fatalf("expected header error, got %v", err)
	}
}

func TestPageCacheIsBounded(t *testing.T) {
	data := make([]byte, 8<<20)
	readAt := func(p []byte, off int64) (int, error) {
		if off >= int64(len(data)) {
			return 0, nil
		}
		n := copy(p, data[off:])
		return n, nil
	}
	cache := NewPageCache(MaxCacheBytes, readAt)
	buf := make([]byte, 32<<10)
	for pass := 0; pass < 2; pass++ {
		for page := int64(0); page < 96; page++ {
			if _, err := cache.ReadAt(buf, page*cachePageSize); err != nil {
				t.Fatalf("read page %d: %v", page, err)
			}
		}
	}
	bytesUsed, peak, hits, misses := cache.Stats()
	if peak > MaxCacheBytes || bytesUsed > MaxCacheBytes {
		t.Fatalf("cache bytes=%d peak=%d", bytesUsed, peak)
	}
	if hits == 0 || misses == 0 {
		t.Fatalf("hits=%d misses=%d", hits, misses)
	}
}

func TestPageCacheClampsOversizedLimit(t *testing.T) {
	readAt := func(p []byte, off int64) (int, error) {
		for i := range p {
			p[i] = byte(off >> 16)
		}
		return len(p), nil
	}
	cache := NewPageCache(MaxCacheBytes*4, readAt)
	buf := make([]byte, 32<<10)
	for page := int64(0); page < 4096; page++ {
		if _, err := cache.ReadAt(buf, page*cachePageSize); err != nil {
			t.Fatalf("read page %d: %v", page, err)
		}
	}
	bytesUsed, peak, _, _ := cache.Stats()
	if bytesUsed > MaxCacheBytes || peak > MaxCacheBytes {
		t.Fatalf("bytes=%d peak=%d limit=%d", bytesUsed, peak, MaxCacheBytes)
	}
	if peak == 0 {
		t.Fatal("cache did not retain pages")
	}
}

func TestPageCachePartialTailRead(t *testing.T) {
	data := []byte("short-page")
	readAt := func(p []byte, off int64) (int, error) {
		if off >= int64(len(data)) {
			return 0, io.EOF
		}
		n := copy(p, data[off:])
		if n < len(p) {
			return n, io.EOF
		}
		return n, nil
	}
	cache := NewPageCache(64<<10, readAt)
	buf := make([]byte, 5)
	if n, err := cache.ReadAt(buf, 0); err != nil || n != 5 || string(buf) != "short" {
		t.Fatalf("read=%d err=%v buf=%q", n, err, buf)
	}
}

func TestHealthyOpenLargeWithinBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.log")
	writer, err := Create(path, Options{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	payload := make([]byte, 64<<10)
	for i := 0; i < 1024; i++ {
		payload[0] = byte(i)
		payload[1] = byte(i >> 8)
		if _, err := writer.Append(payload); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	started := time.Now()
	file, err := Open(path, Options{})
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_ = file.Close()
	if elapsed > 2*time.Second {
		t.Fatalf("64 MiB open took %v", elapsed)
	}
}
