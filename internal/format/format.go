// Package format defines the on-disk layout shared by the writer, opener and
// verifier.
package format

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
)

const (
	Version = uint32(1)

	FileMagic   = "APNDF001"
	RecordMagic = "APNDREC1"
	// TailMagic is RecordMagic in reverse byte order. It is the last field of
	// a record trailer, so a reader can recognize a committed tail by reading
	// backwards from EOF.
	TailMagic = "1CERDNPA"

	FileHeaderSize   = 32
	RecordHeaderSize = 40
	TrailerSize      = 48
	MinFrameSize     = RecordHeaderSize + TrailerSize
)

var (
	ErrBadMagic    = errors.New("bad magic")
	ErrBadVersion  = errors.New("unsupported version")
	ErrBadChecksum = errors.New("checksum mismatch")
	ErrBadLayout   = errors.New("invalid layout")
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func CRC(data []byte) uint32 {
	return crc32.Checksum(data, castagnoli)
}

type FileHeader struct {
	Version           uint32
	HeaderSize        uint32
	FirstRecordOffset uint64
	Flags             uint32
}

func EncodeFileHeader(firstRecordOffset uint64) []byte {
	buf := make([]byte, FileHeaderSize)
	copy(buf[0:8], FileMagic)
	binary.LittleEndian.PutUint32(buf[8:12], Version)
	binary.LittleEndian.PutUint32(buf[12:16], FileHeaderSize)
	binary.LittleEndian.PutUint64(buf[16:24], firstRecordOffset)
	binary.LittleEndian.PutUint32(buf[24:28], 0)
	binary.LittleEndian.PutUint32(buf[28:32], CRC(buf[:28]))
	return buf
}

func DecodeFileHeader(buf []byte) (FileHeader, error) {
	if len(buf) < FileHeaderSize {
		return FileHeader{}, fmt.Errorf("%w: short file header", ErrBadLayout)
	}
	if string(buf[0:8]) != FileMagic {
		return FileHeader{}, ErrBadMagic
	}
	if binary.LittleEndian.Uint32(buf[28:32]) != CRC(buf[:28]) {
		return FileHeader{}, ErrBadChecksum
	}
	h := FileHeader{
		Version:           binary.LittleEndian.Uint32(buf[8:12]),
		HeaderSize:        binary.LittleEndian.Uint32(buf[12:16]),
		FirstRecordOffset: binary.LittleEndian.Uint64(buf[16:24]),
		Flags:             binary.LittleEndian.Uint32(buf[24:28]),
	}
	if h.Version != Version {
		return FileHeader{}, ErrBadVersion
	}
	if h.HeaderSize != FileHeaderSize || h.FirstRecordOffset != FileHeaderSize {
		return FileHeader{}, fmt.Errorf("%w: header size %d first record %d",
			ErrBadLayout, h.HeaderSize, h.FirstRecordOffset)
	}
	return h, nil
}

type RecordHeader struct {
	Seq          uint64
	PayloadLen   uint64
	RecordStart  uint64
	PayloadCRC32 uint32
}

func EncodeRecordHeader(h RecordHeader) []byte {
	buf := make([]byte, RecordHeaderSize)
	copy(buf[0:8], RecordMagic)
	binary.LittleEndian.PutUint64(buf[8:16], h.Seq)
	binary.LittleEndian.PutUint64(buf[16:24], h.PayloadLen)
	binary.LittleEndian.PutUint64(buf[24:32], h.RecordStart)
	binary.LittleEndian.PutUint32(buf[32:36], h.PayloadCRC32)
	binary.LittleEndian.PutUint32(buf[36:40], CRC(buf[:36]))
	return buf
}

func DecodeRecordHeader(buf []byte) (RecordHeader, error) {
	if len(buf) < RecordHeaderSize {
		return RecordHeader{}, fmt.Errorf("%w: short record header", ErrBadLayout)
	}
	if string(buf[0:8]) != RecordMagic {
		return RecordHeader{}, ErrBadMagic
	}
	if binary.LittleEndian.Uint32(buf[36:40]) != CRC(buf[:36]) {
		return RecordHeader{}, ErrBadChecksum
	}
	return RecordHeader{
		Seq:          binary.LittleEndian.Uint64(buf[8:16]),
		PayloadLen:   binary.LittleEndian.Uint64(buf[16:24]),
		RecordStart:  binary.LittleEndian.Uint64(buf[24:32]),
		PayloadCRC32: binary.LittleEndian.Uint32(buf[32:36]),
	}, nil
}

type Trailer struct {
	Seq          uint64
	RecordLen    uint64
	RecordStart  uint64
	FileEnd      uint64
	PayloadCRC32 uint32
}

func EncodeTrailer(t Trailer) []byte {
	buf := make([]byte, TrailerSize)
	binary.LittleEndian.PutUint64(buf[0:8], t.Seq)
	binary.LittleEndian.PutUint64(buf[8:16], t.RecordLen)
	binary.LittleEndian.PutUint64(buf[16:24], t.RecordStart)
	binary.LittleEndian.PutUint64(buf[24:32], t.FileEnd)
	binary.LittleEndian.PutUint32(buf[32:36], t.PayloadCRC32)
	copy(buf[40:48], TailMagic)
	binary.LittleEndian.PutUint32(buf[36:40], trailerCRC(buf))
	return buf
}

func DecodeTrailer(buf []byte) (Trailer, error) {
	if len(buf) < TrailerSize {
		return Trailer{}, fmt.Errorf("%w: short trailer", ErrBadLayout)
	}
	if string(buf[40:48]) != TailMagic {
		return Trailer{}, ErrBadMagic
	}
	if binary.LittleEndian.Uint32(buf[36:40]) != trailerCRC(buf) {
		return Trailer{}, ErrBadChecksum
	}
	return Trailer{
		Seq:          binary.LittleEndian.Uint64(buf[0:8]),
		RecordLen:    binary.LittleEndian.Uint64(buf[8:16]),
		RecordStart:  binary.LittleEndian.Uint64(buf[16:24]),
		FileEnd:      binary.LittleEndian.Uint64(buf[24:32]),
		PayloadCRC32: binary.LittleEndian.Uint32(buf[32:36]),
	}, nil
}

func trailerCRC(buf []byte) uint32 {
	h := crc32.New(castagnoli)
	_, _ = h.Write(buf[:36])
	_, _ = h.Write(buf[40:48])
	return h.Sum32()
}

func (t Trailer) PayloadLen() (uint64, bool) {
	if t.RecordLen < MinFrameSize {
		return 0, false
	}
	return t.RecordLen - MinFrameSize, true
}

func (t Trailer) FrameEnd() (uint64, bool) {
	if t.RecordStart > ^uint64(0)-t.RecordLen {
		return 0, false
	}
	return t.RecordStart + t.RecordLen, true
}
