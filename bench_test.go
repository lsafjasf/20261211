package kvid

import (
	"encoding/binary"
	"testing"
)

const benchmarkRecords = 4096

func benchmarkBatch() []byte {
	records := make([]byte, benchmarkRecords*Size)
	id := sampleID()
	for i := 0; i < benchmarkRecords; i++ {
		id.Time = uint64(i)
		record := records[i*Size : (i+1)*Size]
		_ = id.writeTo(record, GroupLittle)
	}
	return records
}

// baselineConvert models the pre-migration path without canonical layout
// validation, while retaining the existing time/version field validation.
func baselineConvert(records []byte) error {
	for offset := 0; offset < len(records); offset += Size {
		record := records[offset : offset+Size]
		layout := record[offsetLayout]
		group := Group((layout >> layoutOrderShift) & 0x03)
		id := ID{
			Time:     binary.BigEndian.Uint64(record[offsetTime:]),
			Sequence: binary.BigEndian.Uint16(record[offsetSequence:]),
			Node:     binary.BigEndian.Uint16(record[offsetNode:]),
			Version:  TimeVersion((layout >> layoutVersionShift) & 0x07),
		}
		if group == GroupLittle {
			id.Time = binary.LittleEndian.Uint64(record[offsetTime:])
			id.Sequence = binary.LittleEndian.Uint16(record[offsetSequence:])
			id.Node = binary.LittleEndian.Uint16(record[offsetNode:])
		}
		if err := id.writeTo(record, GroupCanonical); err != nil {
			return err
		}
	}
	return nil
}

func BenchmarkConvertBaseline(b *testing.B) {
	b.SetBytes(benchmarkRecords * Size)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		records := benchmarkBatch()
		b.StartTimer()
		err := baselineConvert(records)
		b.StopTimer()
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCanonicalizeInPlace(b *testing.B) {
	b.SetBytes(benchmarkRecords * Size)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		records := benchmarkBatch()
		b.StartTimer()
		n, err := CanonicalizeInPlace(records)
		b.StopTimer()
		if err != nil || n != benchmarkRecords {
			b.Fatalf("CanonicalizeInPlace() = %d, %v", n, err)
		}
	}
}

func BenchmarkConvertBatch(b *testing.B) {
	src := benchmarkBatch()
	dst := make([]byte, len(src))
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n, err := ConvertBatch(dst, src)
		if err != nil || n != benchmarkRecords {
			b.Fatalf("ConvertBatch() = %d, %v", n, err)
		}
	}
}
