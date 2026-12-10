package tailfile

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"tailfile/internal/format"
)

func benchmarkFile(b *testing.B, sizeMB, payloadSize int) string {
	b.Helper()
	path := filepath.Join(b.TempDir(), "bench.log")
	count := sizeMB << 20 / payloadSize
	writer, err := Create(path, Options{})
	if err != nil {
		b.Fatal(err)
	}
	payload := make([]byte, payloadSize)
	for i := range payload {
		payload[i] = byte(i)
	}
	for i := 0; i < count; i++ {
		if _, err := writer.Append(payload); err != nil {
			b.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		b.Fatal(err)
	}
	return path
}

func BenchmarkSequentialRead(b *testing.B) {
	path := benchmarkFile(b, 128, 64<<10)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f, err := os.Open(path)
		if err != nil {
			b.Fatal(err)
		}
		buf := make([]byte, 1<<20)
		for {
			_, err := io.ReadFull(f, buf)
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
		}
		_ = f.Close()
	}
}

func BenchmarkVerify(b *testing.B) {
	path := benchmarkFile(b, 128, 64<<10)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		report, err := Verify(path, Options{})
		if err != nil || !report.Healthy {
			b.Fatalf("verify: %v %+v", err, report)
		}
	}
}

func BenchmarkSequentialReadCRC(b *testing.B) {
	path := benchmarkFile(b, 128, 64<<10)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f, err := os.Open(path)
		if err != nil {
			b.Fatal(err)
		}
		buf := make([]byte, 1<<20)
		var sum uint32
		for {
			n, err := io.ReadFull(f, buf)
			if n > 0 {
				sum = format.CRC(buf[:n])
			}
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
		}
		_ = sum
		_ = f.Close()
	}
}
