package leb128

import (
	"math"
	"testing"
)

func TestClassification(t *testing.T) {
	cases := []struct {
		name   string
		buf    []byte
		status int
		value  uint64
		n      int
	}{
		{"empty", nil, StatusTruncated, 0, 0},
		{"zero", []byte{0x00}, StatusValid, 0, 1},
		{"one", []byte{0x01}, StatusValid, 1, 1},
		{"max_one_byte", []byte{0x7f}, StatusValid, 127, 1},
		{"two_byte", []byte{0x80, 0x01}, StatusValid, 128, 2},
		{"noncanonical_zero", []byte{0x80, 0x00}, StatusNonCanonical, 0, 2},
		{"noncanonical_padding", []byte{0x80, 0x80, 0x00}, StatusNonCanonical, 0, 3},
		{"canonical_128", []byte{0x80, 0x01}, StatusValid, 128, 2},
		{"noncanonical_leading_zero_group", []byte{0x80, 0x80, 0x80, 0x00}, StatusNonCanonical, 0, 4},
		{"truncated_single", []byte{0x80}, StatusTruncated, 0, 0},
		{"truncated_mid", []byte{0x80, 0x80}, StatusTruncated, 0, 0},
		{"max_uint64", EncodeUvarint(math.MaxUint64), StatusValid, math.MaxUint64, 10},
		{"power_63", EncodeUvarint(1 << 63), StatusValid, 1 << 63, 10},
		{"overflow_ten_cont", bytesRepeat(0x80, 10), StatusOverflow, 0, 0},
		{"overflow_ten_payload", append(bytesRepeat(0x80, 9), 0x02), StatusOverflow, 0, 10},
		{"noncanonical_ten_zero", append(bytesRepeat(0x80, 9), 0x00), StatusNonCanonical, 0, 10},
		{"boundary_max_legal_ten", append(bytesRepeat(0x80, 9), 0x01), StatusValid, 1 << 63, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, n, status := DecodeUvarint(tc.buf)
			if status != tc.status || n != tc.n {
				t.Fatalf("got status=%d n=%d, want status=%d n=%d", status, n, tc.status, tc.n)
			}
			if status == StatusValid && v != tc.value {
				t.Fatalf("got value=%d, want %d", v, tc.value)
			}
		})
	}
}

func TestRoundTrip(t *testing.T) {
	values := []uint64{
		0, 1, 127, 128, 16383, 16384,
		1 << 32, (1 << 32) + 1,
		1<<63 - 1, 1 << 63,
		math.MaxUint64 - 1, math.MaxUint64,
	}
	for _, v := range values {
		enc := EncodeUvarint(v)
		if len(enc) != EncodedLen(v) {
			t.Fatalf("length mismatch for %d", v)
		}
		got, n, status := DecodeUvarint(enc)
		if status != StatusValid || n != len(enc) || got != v {
			t.Fatalf("roundtrip failed for %d: v=%d n=%d status=%d", v, got, n, status)
		}
	}
}

func TestAdjacentBoundaries(t *testing.T) {
	values := []uint64{0, 127, 128, 1 << 20, math.MaxUint64, 7}
	var wire []byte
	for _, v := range values {
		wire = AppendUvarint(wire, v)
	}
	reader := NewFieldReader(wire)
	for _, want := range values {
		got, ok := reader.Next()
		if !ok || got != want {
			t.Fatalf("field mismatch: got %d ok=%v, want %d", got, ok, want)
		}
	}
	if reader.Offset() != len(wire) {
		t.Fatalf("boundary drift: offset=%d wire=%d", reader.Offset(), len(wire))
	}
	if _, ok := reader.Next(); ok {
		t.Fatal("exhausted reader must stop")
	}
}

func TestNeverPanics(t *testing.T) {
	// Exhaustive small prefixes: every byte pattern up to length 3.
	for length := 0; length <= 3; length++ {
		buf := make([]byte, length)
		ok := walkPatterns(buf, 0)
		if !ok {
			t.Fatal("pattern space exhausted unexpectedly")
		}
	}
}

func walkPatterns(buf []byte, pos int) bool {
	if pos == len(buf) {
		DecodeUvarint(buf)
		return true
	}
	for b := 0; b < 256; b++ {
		buf[pos] = byte(b)
		if !walkPatterns(buf, pos+1) {
			return false
		}
	}
	return true
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
