package wal

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	frames := []Frame{
		{Type: TypeRecord, LSN: 1, Data: []byte("alpha")},
		{Type: TypeRecord, Flags: FlagCommitted, LSN: 2, Data: []byte("beta-beta")},
		{Type: TypeCheckpoint, LSN: 3, Data: []byte{0, 1, 2, 3}},
	}
	var buf bytes.Buffer
	for _, fr := range frames {
		buf.Write(appendFrame(nil, fr))
	}
	rd := NewReader(&buf)
	for i, want := range frames {
		got, err := rd.Next()
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if got.Type != want.Type || got.LSN != want.LSN || !bytes.Equal(got.Data, want.Data) {
			t.Fatalf("frame %d mismatch: %+v != %+v", i, got, want)
		}
		if got.Flags != want.Flags {
			t.Fatalf("frame %d flags: %x want %x", i, got.Flags, want.Flags)
		}
	}
	if _, err := rd.Next(); !errors.Is(err, ErrTruncated) && !errors.Is(err, io.EOF) {
		t.Fatalf("expected end-of-stream, got %v", err)
	}
	if rd.ValidFrames() != 3 {
		t.Fatalf("valid frames = %d", rd.ValidFrames())
	}
}

func TestTornTailResync(t *testing.T) {
	good := appendFrame(nil, Frame{Type: TypeRecord, Flags: FlagCommitted, LSN: 1, Data: []byte("ok")})
	torn := appendFrame(nil, Frame{Type: TypeRecord, LSN: 2, Data: []byte("partial")})

	var buf bytes.Buffer
	buf.Write(good)
	buf.Write(torn[:len(torn)-7]) // torn: last 7 bytes never made it to disk

	rd := NewReader(&buf)
	f1, err := rd.Next()
	if err != nil || f1.LSN != 1 {
		t.Fatalf("first frame: %v %v", f1, err)
	}
	if _, err := rd.Next(); !errors.Is(err, ErrTruncated) {
		t.Fatalf("torn tail should return ErrTruncated, got %v", err)
	}
	if rd.ValidFrames() != 1 || rd.TornBytes() == 0 {
		t.Fatalf("valid=%d torn=%d", rd.ValidFrames(), rd.TornBytes())
	}
}

func TestGarbageThenFrameResync(t *testing.T) {
	garbage := make([]byte, headerSize) // aligned garbage with a bad magic
	good := appendFrame(nil, Frame{Type: TypeRecord, Flags: FlagCommitted, LSN: 7, Data: []byte("recovered")})
	var buf bytes.Buffer
	buf.Write(garbage)
	buf.Write(good)
	rd := NewReader(&buf)
	fr, err := rd.Next()
	if err != nil || fr.LSN != 7 {
		t.Fatalf("resynced frame: %v %v", fr, err)
	}
	if rd.RejectedFrames() != 1 || rd.TornBytes() == 0 {
		t.Fatalf("rejected=%d torn=%d", rd.RejectedFrames(), rd.TornBytes())
	}
}

func TestCorruptFrameSkipped(t *testing.T) {
	f1 := appendFrame(nil, Frame{Type: TypeRecord, Flags: FlagCommitted, LSN: 1, Data: []byte("one")})
	f2 := appendFrame(nil, Frame{Type: TypeRecord, Flags: FlagCommitted, LSN: 2, Data: []byte("two")})
	f2[headerSize] ^= 0xFF // flip a payload byte -> CRC mismatch

	var buf bytes.Buffer
	buf.Write(f1)
	buf.Write(f2)

	rd := NewReader(&buf)
	var lsns []uint64
	for {
		fr, err := rd.Next()
		if err != nil {
			break
		}
		lsns = append(lsns, fr.LSN)
	}
	if len(lsns) != 1 || lsns[0] != 1 {
		t.Fatalf("lsns = %v, want [1]", lsns)
	}
	if rd.RejectedFrames() != 1 {
		t.Fatalf("rejected = %d, want 1", rd.RejectedFrames())
	}
}
