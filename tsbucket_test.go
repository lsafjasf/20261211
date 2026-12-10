package tsbucket

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"math"
	"testing"
)

func recode(t *testing.T, body []byte) []byte {
	t.Helper()
	out := make([]byte, len(body)+CRCmdSize)
	copy(out, body)
	binary.BigEndian.PutUint32(out[len(body):], crc32.ChecksumIEEE(body))
	return out
}

func headerBody(count uint32, width int64, base int64) []byte {
	body := []byte("TSB1")
	body = append(body, 3)
	w := make([]byte, 8)
	binary.BigEndian.PutUint64(w, uint64(width))
	body = append(body, w...)
	c := make([]byte, 4)
	binary.BigEndian.PutUint32(c, count)
	body = append(body, c...)
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(base))
	body = append(body, b...)
	return body
}

func TestRoundTripBasic(t *testing.T) {
	cases := [][]int64{
		{100},
		{100, 100},
		{100, 50},
		{1000, 400, 1000},
		{0, 60_000_000_000, 120_000_000_000},
		{1796920200000000000, 1796920201000000000, 1796920200500000000,
			1796920260000000000, 1796920320000000000},
		{0, 5, 1, 8},
	}
	for _, vals := range cases {
		block, report, err := EncodeBlock(vals)
		if err != nil {
			t.Fatalf("encode %v: %v", vals, err)
		}
		got, drep, err := DecodeBlock(block)
		if err != nil {
			t.Fatalf("decode %v: %v", vals, err)
		}
		if len(got) != len(vals) {
			t.Fatalf("len mismatch %v vs %v", got, vals)
		}
		for i := range vals {
			if got[i] != vals[i] {
				t.Fatalf("value %d mismatch: got %d want %d", i, got[i], vals[i])
			}
		}
		if report.EncodedBytes != len(block) || drep.EncodedBytes != len(block) {
			t.Fatal("encoded byte report mismatch")
		}
		if drep.Checksum != report.Checksum {
			t.Fatal("checksum mismatch")
		}
	}
}

func TestSampleBlockLayout(t *testing.T) {
	vals := []int64{1796920200000000000, 1796920201000000000, 1796920200500000000,
		1796920260000000000, 1796920320000000000}
	block, _, err := EncodeBlock(vals)
	if err != nil {
		t.Fatal(err)
	}
	if string(block[:4]) != "TSB1" {
		t.Fatal("bad magic bytes")
	}
	if len(block) != 63 {
		t.Fatalf("block len = %d want 63", len(block))
	}
	if got := binary.BigEndian.Uint32(block[59:]); got != crc32.ChecksumIEEE(block[:59]) {
		t.Fatal("crc layout wrong")
	}
}

func expectCode(t *testing.T, data []byte, want ErrorCode) {
	t.Helper()
	_, _, err := DecodeBlock(data)
	if err == nil {
		t.Fatalf("expected %s, got success for %x", want, data)
	}
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v is not *Error", err)
	}
	if e.Code != want {
		t.Fatalf("code = %s want %s (detail %q off %d idx %d)",
			e.Code, want, e.Detail, e.Offset, e.Index)
	}
	if !errors.Is(err, ErrInvalidBlock) {
		t.Fatal("error must wrap ErrInvalidBlock")
	}
}

func TestIllegalCategories(t *testing.T) {
	good, _, _ := EncodeBlock([]int64{0, 5, 60_000_000_000, 30_000_000_000})

	b := append([]byte(nil), good...)
	b[0] = 'X'
	expectCode(t, b, CodeBadMagic)

	for _, f := range []byte{0x00, 0x04, 0x07, 0xFF} {
		bb := append([]byte(nil), good[:len(good)-CRCmdSize]...)
		bb[4] = f
		expectCode(t, recode(t, bb), CodeBadFlags)
	}

	for _, w := range []int64{0, -1, 1<<62 + 1} {
		bb := append([]byte(nil), good[:len(good)-CRCmdSize]...)
		binary.BigEndian.PutUint64(bb[5:], uint64(w))
		expectCode(t, recode(t, bb), CodeBadBucketWidth)
	}

	expectCode(t, good[:20], CodeTruncatedHeader)
	expectCode(t, good[:24], CodeTruncatedHeader)
	expectCode(t, good[:len(good)-1], CodeTruncatedTail)
	expectCode(t, good[:26], CodeTruncatedChecksum)
	expectCode(t, append(append([]byte(nil), good...), 0), CodeTrailingBytes)

	b = append([]byte(nil), good...)
	b[len(b)-1] ^= 0xFF
	expectCode(t, b, CodeChecksumMismatch)

	bb := append([]byte(nil), good[:len(good)-CRCmdSize]...)
	bb[25] = 2
	expectCode(t, recode(t, bb), CodeBadSign)

	bb = append([]byte(nil), good[:len(good)-CRCmdSize]...)
	bb[25], bb[26] = 1, 0
	expectCode(t, recode(t, bb), CodeBadSign)

	body := headerBody(2, 60_000_000_000, 0)
	body = append(body, 0, 0x80, 0x00) // non-canonical magnitude
	body = append(body, 0, 0)
	expectCode(t, recode(t, body), CodeNonCanonicalVarint)

	bb = append([]byte(nil), good[:len(good)-CRCmdSize]...)
	var neg int64 = -5
	binary.BigEndian.PutUint64(bb[17:], uint64(neg))
	expectCode(t, recode(t, bb), CodeTimestampOutOfRange)
}

func TestBucketJumpMismatch(t *testing.T) {
	W := int64(60_000_000_000)
	good, _, _ := EncodeBlock([]int64{0, W, 2 * W})
	bb := append([]byte(nil), good[:len(good)-CRCmdSize]...)
	bb[32] = 1 // flip first jump sign from +1 to -1
	expectCode(t, recode(t, bb), CodeBucketJumpMismatch)
}

func TestMonotonicRejectsNegative(t *testing.T) {
	block, _, err := EncodeBlock([]int64{100, 50})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = DecodeBlock(block, RejectNegativeDeltas())
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeNegativeDelta {
		t.Fatalf("expected negative_delta, got %v", err)
	}
	if _, _, err := DecodeBlock(block); err != nil {
		t.Fatalf("signed decode failed: %v", err)
	}
}

func TestDeltaOverflow(t *testing.T) {
	W := int64(60_000_000_000)
	body := headerBody(2, W, 0)
	body = append(body, 1, 1) // delta -1 -> negative timestamp
	body = append(body, 0, 0)
	expectCode(t, recode(t, body), CodeDeltaOverflow)

	body = headerBody(2, W, math.MaxInt64)
	body = append(body, 0, 1) // +1 overflow
	body = append(body, 0, 0)
	expectCode(t, recode(t, body), CodeDeltaOverflow)
}

func TestEmptyAndCountZero(t *testing.T) {
	if _, _, err := EncodeBlock(nil); err == nil {
		t.Fatal("empty encode must fail")
	}
	expectCode(t, recode(t, headerBody(0, 60_000_000_000, 0)), CodeEmptySequence)
}
