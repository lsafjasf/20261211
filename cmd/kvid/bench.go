package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"testing"

	"github.com/lsafjasf/20261211"
)

const (
	minThroughput = 0.92
	maxOverhead   = 0.08
)

func bench(args []string) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	records := fs.Int64("records", 1<<20, "number of 16-byte records")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *records <= 0 {
		return errors.New("usage: kvid bench [-records N]")
	}
	if *records > kvid.MaxMemory/(2*kvid.Size) {
		return fmt.Errorf(
			"records %d exceed the %d-byte working-set cap",
			*records,
			kvid.MaxMemory,
		)
	}
	total := *records * kvid.Size

	src := make([]byte, total)
	dst := make([]byte, total)
	id := kvid.ID{Time: 1, Sequence: 2, Node: 3, Version: kvid.Version2}
	for offset := int64(0); offset < total; offset += kvid.Size {
		id.Time = uint64(offset / kvid.Size)
		record, err := id.EncodeLegacy(kvid.GroupLittle)
		if err != nil {
			return err
		}
		copy(src[offset:offset+kvid.Size], record[:])
	}

	baseline := bestResult(2, func(b *testing.B) {
		b.SetBytes(total)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := previousConvert(dst, src); err != nil {
				b.Fatal(err)
			}
		}
	})
	canonical := bestResult(2, func(b *testing.B) {
		b.SetBytes(total)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := kvid.ConvertBatch(dst, src); err != nil {
				b.Fatal(err)
			}
		}
	})
	stream := bestResult(1, func(b *testing.B) {
		b.SetBytes(total)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := kvid.ConvertReader(io.Discard, bytes.NewReader(src), 0); err != nil {
				b.Fatal(err)
			}
		}
	})

	throughput := float64(baseline.NsPerOp()) / float64(canonical.NsPerOp())
	overhead := 1/throughput - 1
	fmt.Printf("previous      %8d ns/op  %s\n",
		baseline.NsPerOp(), rate(total, baseline.NsPerOp()))
	fmt.Printf("canonical     %8d ns/op  %s\n",
		canonical.NsPerOp(), rate(total, canonical.NsPerOp()))
	fmt.Printf("stream        %8d ns/op  %s\n",
		stream.NsPerOp(), rate(total, stream.NsPerOp()))
	fmt.Printf("batch alloc   %8d B/op\n", canonical.AllocedBytesPerOp())
	fmt.Printf("stream alloc  %8d B/op  (cap %d)\n",
		stream.AllocedBytesPerOp(), kvid.MaxMemory)
	fmt.Printf("throughput    %7.2f%% of baseline\n", throughput*100)
	fmt.Printf("overhead      %7.2f%%\n", overhead*100)
	workingSet := 2*total + stream.AllocedBytesPerOp()
	fmt.Printf("working set   %8d bytes  (cap %d)\n", workingSet, kvid.MaxMemory)

	if throughput < minThroughput || overhead > maxOverhead {
		return fmt.Errorf(
			"throughput %.2f%% is below %.2f%%",
			throughput*100,
			minThroughput*100,
		)
	}
	if workingSet > kvid.MaxMemory ||
		canonical.AllocedBytesPerOp() > kvid.MaxMemory {
		return errors.New("allocation exceeds the 64 MiB working-set cap")
	}
	fmt.Println("PASS")
	return nil
}

func bestResult(runs int, fn func(*testing.B)) testing.BenchmarkResult {
	best := testing.Benchmark(fn)
	for i := 1; i < runs; i++ {
		next := testing.Benchmark(fn)
		if next.NsPerOp() < best.NsPerOp() {
			best = next
		}
	}
	return best
}

func rate(bytes, ns int64) string {
	if ns == 0 {
		return "inf"
	}
	mbps := float64(bytes) / (float64(ns) / 1e9) / (1 << 20)
	return fmt.Sprintf("%.1f MiB/s", mbps)
}

// previousConvert models the pre-migration path: it parses and validates the
// logical ID fields, but performs no canonical layout check.
func previousConvert(dst, src []byte) error {
	for offset := 0; offset < len(src); offset += kvid.Size {
		in := src[offset : offset+kvid.Size]
		out := dst[offset : offset+kvid.Size]
		id := kvid.ID{
			Time:     binary.LittleEndian.Uint64(in[4:]),
			Sequence: binary.LittleEndian.Uint16(in[12:]),
			Node:     binary.LittleEndian.Uint16(in[14:]),
			Version:  kvid.TimeVersion((in[2] >> 3) & 0x07),
		}
		record, err := id.Encode()
		if err != nil {
			return err
		}
		copy(out, record[:])
	}
	return nil
}
