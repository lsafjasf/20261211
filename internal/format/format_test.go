package format

import (
	"errors"
	"testing"
)

func TestFileHeaderRoundTrip(t *testing.T) {
	encoded := EncodeFileHeader(FileHeaderSize)
	header, err := DecodeFileHeader(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if header.Version != Version || header.HeaderSize != FileHeaderSize {
		t.Fatalf("unexpected header: %+v", header)
	}
	if header.FirstRecordOffset != FileHeaderSize {
		t.Fatalf("first record offset = %d", header.FirstRecordOffset)
	}
}

func TestRecordHeaderAndTrailerRoundTrip(t *testing.T) {
	header := RecordHeader{
		Seq:          9,
		PayloadLen:   1024,
		RecordStart:  4096,
		PayloadCRC32: 0x12345678,
	}
	decodedHeader, err := DecodeRecordHeader(EncodeRecordHeader(header))
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	if decodedHeader != header {
		t.Fatalf("header mismatch: %+v != %+v", decodedHeader, header)
	}

	trailer := Trailer{
		Seq:          9,
		RecordLen:    1024 + MinFrameSize,
		RecordStart:  4096,
		FileEnd:      4096 + 1024 + MinFrameSize,
		PayloadCRC32: 0x12345678,
	}
	decodedTrailer, err := DecodeTrailer(EncodeTrailer(trailer))
	if err != nil {
		t.Fatalf("decode trailer: %v", err)
	}
	if decodedTrailer != trailer {
		t.Fatalf("trailer mismatch: %+v != %+v", decodedTrailer, trailer)
	}
	if payload, ok := decodedTrailer.PayloadLen(); !ok || payload != 1024 {
		t.Fatalf("payload length = %d, %v", payload, ok)
	}
}

func TestTamperingIsDetected(t *testing.T) {
	buf := EncodeTrailer(Trailer{
		Seq:         1,
		RecordLen:   MinFrameSize + 8,
		RecordStart: FileHeaderSize,
		FileEnd:     FileHeaderSize + MinFrameSize + 8,
	})
	buf[8] ^= 1
	if _, err := DecodeTrailer(buf); !errors.Is(err, ErrBadChecksum) {
		t.Fatalf("expected checksum error, got %v", err)
	}

	buf = EncodeRecordHeader(RecordHeader{Seq: 1, RecordStart: FileHeaderSize})
	buf[0] = 'X'
	if _, err := DecodeRecordHeader(buf); !errors.Is(err, ErrBadMagic) {
		t.Fatalf("expected magic error, got %v", err)
	}
}
