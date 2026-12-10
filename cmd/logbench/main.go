package main

import (
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"logdir/logdir"
)

type report struct {
	Dir                   string  `json:"dir"`
	Records               int     `json:"records"`
	PayloadBytes          int64   `json:"payload_bytes"`
	WriteSeconds          float64 `json:"write_seconds"`
	WriteMiBPerSecond     float64 `json:"write_mib_per_second"`
	RecoveryMilliseconds  float64 `json:"recovery_milliseconds"`
	VerifiedRecords       int     `json:"verified_records"`
	ZeroWriteLoss         bool    `json:"zero_write_loss"`
	Rolls                 uint64  `json:"rolls"`
	PreallocSuccessRatio  float64 `json:"prealloc_success_ratio"`
	ExtraDiskBytes        int64   `json:"extra_disk_bytes"`
	ExtraDiskRatio        float64 `json:"extra_disk_ratio"`
	PhysicalOverheadRatio float64 `json:"physical_overhead_ratio"`
	RetainedSegments      int     `json:"retained_segments"`
	PhysicalBytes         int64   `json:"physical_bytes"`
}

func main() {
	dir := flag.String("dir", "", "log directory (default: temporary under current directory)")
	segment := flag.Int64("segment", 1<<20, "segment size in bytes")
	retain := flag.Int("retain", -1, "retained segment count (negative keeps all)")
	records := flag.Int("records", 240000, "number of records")
	recordSize := flag.Int("record-size", 256, "payload bytes per record")
	batchSize := flag.Int("batch", 256, "records per durable batch")
	keep := flag.Bool("keep", false, "keep the test directory")
	flag.Parse()

	cleanup := func() {}
	if *dir == "" {
		tmp, err := os.MkdirTemp(".", "logbench-")
		must(err)
		abs, err := filepath.Abs(tmp)
		must(err)
		*dir = abs
		if !*keep {
			cleanup = func() { _ = os.RemoveAll(abs) }
		}
	}
	defer cleanup()

	if *recordSize < 8 || *batchSize < 1 || *records < 1 {
		must(fmt.Errorf("record-size must be >= 8, batch and records must be positive"))
	}
	cfg := logdir.Config{
		Dir:            *dir,
		SegmentSize:    *segment,
		RollAt:         0.90,
		PreallocAt:     0.80,
		RetainSegments: *retain,
	}
	l, err := logdir.Open(cfg)
	must(err)

	writeStart := time.Now()
	for start := 0; start < *records; start += *batchSize {
		n := *batchSize
		if remaining := *records - start; remaining < n {
			n = remaining
		}
		batch := makeRecords(start, n, *recordSize)
		_, err := l.AppendBatch(batch)
		must(err)
	}
	writeElapsed := time.Since(writeStart)
	writeStats := l.Stats()
	must(l.Close())

	recoverStart := time.Now()
	l, err = logdir.Open(cfg)
	must(err)
	recoverElapsed := time.Since(recoverStart)

	next := uint64(0)
	verified := 0
	_, err = l.ReadAll(func(payload []byte, pos logdir.Position) error {
		if len(payload) != *recordSize {
			return fmt.Errorf("record %d has %d bytes, want %d", next, len(payload), *recordSize)
		}
		if got := binary.LittleEndian.Uint64(payload[:8]); got != next {
			return fmt.Errorf("record order: got %d, want %d", got, next)
		}
		next++
		verified++
		return nil
	})
	must(err)
	must(l.Close())

	r := report{
		Dir:                   *dir,
		Records:               *records,
		PayloadBytes:          int64(*records) * int64(*recordSize),
		WriteSeconds:          writeElapsed.Seconds(),
		WriteMiBPerSecond:     float64(*records**recordSize) / (1 << 20) / writeElapsed.Seconds(),
		RecoveryMilliseconds:  float64(recoverElapsed.Microseconds()) / 1000,
		VerifiedRecords:       verified,
		ZeroWriteLoss:         verified == *records,
		Rolls:                 writeStats.Rolls,
		PreallocSuccessRatio:  writeStats.PreallocSuccessRatio,
		ExtraDiskBytes:        writeStats.ExtraDiskBytes,
		ExtraDiskRatio:        writeStats.ExtraDiskRatio,
		PhysicalOverheadRatio: writeStats.PhysicalOverheadRatio,
		RetainedSegments:      writeStats.RetainedSegments,
		PhysicalBytes:         writeStats.PhysicalBytes,
	}
	out, _ := json.MarshalIndent(r, "", "  ")
	fmt.Println(string(out))

	if !r.ZeroWriteLoss {
		must(fmt.Errorf("verification failed: %d/%d records", verified, *records))
	}
	if r.PreallocSuccessRatio < 0.9999 {
		must(fmt.Errorf("prealloc success ratio %.6f < 0.9999", r.PreallocSuccessRatio))
	}
	if r.ExtraDiskRatio > logdir.DefaultMaxExtraRatio {
		must(fmt.Errorf("extra disk ratio %.4f > %.2f", r.ExtraDiskRatio, logdir.DefaultMaxExtraRatio))
	}
	if r.PhysicalOverheadRatio > logdir.DefaultMaxExtraRatio {
		must(fmt.Errorf("physical overhead ratio %.4f > %.2f",
			r.PhysicalOverheadRatio, logdir.DefaultMaxExtraRatio))
	}
	if recoverElapsed > 10*time.Second {
		must(fmt.Errorf("recovery took %v", recoverElapsed))
	}
}

func makeRecords(start, n, size int) [][]byte {
	records := make([][]byte, n)
	for i := range records {
		payload := make([]byte, size)
		binary.LittleEndian.PutUint64(payload[:8], uint64(start+i))
		for j := 8; j < size; j++ {
			payload[j] = byte('a' + (start+i+j)%26)
		}
		records[i] = payload
	}
	return records
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "logbench:", err)
		os.Exit(1)
	}
}
