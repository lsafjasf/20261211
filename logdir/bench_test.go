package logdir

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func benchmarkConfig(b *testing.B) Config {
	b.Helper()
	return Config{
		Dir:            b.TempDir(),
		SegmentSize:    DefaultSegmentSize,
		RollAt:         0.90,
		PreallocAt:     0.80,
		RetainSegments: 4,
	}
}

func BenchmarkAppendSingle(b *testing.B) {
	cfg := benchmarkConfig(b)
	l, err := Open(cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer l.Close()
	payload := bytes.Repeat([]byte("s"), 128)
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := l.Append(payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAppendBatch256(b *testing.B) {
	cfg := benchmarkConfig(b)
	l, err := Open(cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer l.Close()
	payload := bytes.Repeat([]byte("b"), 128)
	batch := make([][]byte, 256)
	for i := range batch {
		batch[i] = payload
	}
	b.SetBytes(int64(len(payload) * len(batch)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := l.AppendBatch(batch); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkRawFileSync256 is the durability-only baseline: equal bytes and one
// fdatasync per 256 records, without framing, checksums or rollover.
func BenchmarkRawFileSync256(b *testing.B) {
	f, err := os.OpenFile(filepath.Join(b.TempDir(), "raw"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	buf := bytes.Repeat([]byte("b"), 256*128)
	b.SetBytes(int64(len(buf)))
	b.ResetTimer()
	off := int64(0)
	for i := 0; i < b.N; i++ {
		if _, err := f.WriteAt(buf, off); err != nil {
			b.Fatal(err)
		}
		if err := syncData(f); err != nil {
			b.Fatal(err)
		}
		off += int64(len(buf))
	}
}

// BenchmarkFramedFileSync256 keeps framing and checksums identical to the log
// path, but omits rollover, manifest updates and retention. The difference is
// the overhead attributable to smooth preallocated rolling.
func BenchmarkFramedFileSync256(b *testing.B) {
	f, err := os.OpenFile(filepath.Join(b.TempDir(), "framed"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	payload := bytes.Repeat([]byte("b"), 128)
	buf := make([]byte, 256*(frameHeader+len(payload)))
	for i := 0; i < 256; i++ {
		start := i * (frameHeader + len(payload))
		encodeFrame(buf[start:start+frameHeader+len(payload)], payload)
	}
	b.SetBytes(int64(len(buf)))
	b.ResetTimer()
	off := int64(0)
	for i := 0; i < b.N; i++ {
		if _, err := f.WriteAt(buf, off); err != nil {
			b.Fatal(err)
		}
		if err := syncData(f); err != nil {
			b.Fatal(err)
		}
		off += int64(len(buf))
	}
}
