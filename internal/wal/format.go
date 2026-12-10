package wal

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
)

const (
	Version           = 1
	SegmentHeaderLen  = 40
	GroupHeaderLen    = 52
	DirectoryEntryLen = 40
	SegmentFooterLen  = 40
	DefaultSegBytes   = 64 << 20

	FlagBegin  uint32 = 1 << 0
	FlagCommit uint32 = 1 << 1
)

var (
	SegmentMagic = [8]byte{'W', 'A', 'L', 'M', 'A', 'P', '0', '1'}
	GroupMagic   = [8]byte{'G', 'R', 'P', 'S', 'T', 'A', 'R', 'T'}
	FooterMagic  = [8]byte{'W', 'A', 'L', 'I', 'D', 'X', '0', '1'}
	Castagnoli   = crc32.MakeTable(crc32.Castagnoli)
)

type Header struct {
	Version    uint16
	HeaderLen  uint16
	SegmentID  uint64
	BaseLSN    uint64
	GroupCount uint32
}

type GroupHeaderRec struct {
	GroupID     uint64
	TxnID       uint64
	FirstLSN    uint64
	RecordCount uint32
	PayloadLen  uint32
	Flags       uint32
	PayloadCRC  uint32
}

type DirectoryEntryRec struct {
	GroupID    uint64
	TxnID      uint64
	Offset     uint64
	Length     uint32
	PayloadCRC uint32
	Flags      uint32
}

type Footer struct {
	Version      uint16
	EntrySize    uint16
	Count        uint32
	DirOffset    uint64
	DirLength    uint64
	DirectoryCRC uint32
}

func CRC(data []byte) uint32 {
	return crc32.Checksum(data, Castagnoli)
}

func EncodeHeader(dst []byte, h Header) {
	for i := range dst[:SegmentHeaderLen] {
		dst[i] = 0
	}
	copy(dst[0:8], SegmentMagic[:])
	binary.LittleEndian.PutUint16(dst[8:10], h.Version)
	binary.LittleEndian.PutUint16(dst[10:12], h.HeaderLen)
	binary.LittleEndian.PutUint64(dst[12:20], h.SegmentID)
	binary.LittleEndian.PutUint64(dst[20:28], h.BaseLSN)
	binary.LittleEndian.PutUint32(dst[28:32], h.GroupCount)
	binary.LittleEndian.PutUint32(dst[36:40], crc32.Checksum(dst[0:36], Castagnoli))
}

func DecodeHeader(src []byte) (Header, error) {
	if len(src) < SegmentHeaderLen {
		return Header{}, errors.New("short segment header")
	}
	if string(src[0:8]) != string(SegmentMagic[:]) {
		return Header{}, errors.New("bad segment magic")
	}
	want := binary.LittleEndian.Uint32(src[36:40])
	if got := crc32.Checksum(src[0:36], Castagnoli); got != want {
		return Header{}, fmt.Errorf("segment header crc mismatch: got %08x want %08x", got, want)
	}
	h := Header{
		Version:    binary.LittleEndian.Uint16(src[8:10]),
		HeaderLen:  binary.LittleEndian.Uint16(src[10:12]),
		SegmentID:  binary.LittleEndian.Uint64(src[12:20]),
		BaseLSN:    binary.LittleEndian.Uint64(src[20:28]),
		GroupCount: binary.LittleEndian.Uint32(src[28:32]),
	}
	if h.Version != Version {
		return Header{}, fmt.Errorf("unsupported segment version %d", h.Version)
	}
	if h.HeaderLen != SegmentHeaderLen {
		return Header{}, fmt.Errorf("unexpected segment header length %d", h.HeaderLen)
	}
	return h, nil
}

func EncodeGroupHeader(dst []byte, g GroupHeaderRec) {
	for i := range dst[:GroupHeaderLen] {
		dst[i] = 0
	}
	copy(dst[0:8], GroupMagic[:])
	binary.LittleEndian.PutUint64(dst[8:16], g.GroupID)
	binary.LittleEndian.PutUint64(dst[16:24], g.TxnID)
	binary.LittleEndian.PutUint64(dst[24:32], g.FirstLSN)
	binary.LittleEndian.PutUint32(dst[32:36], g.RecordCount)
	binary.LittleEndian.PutUint32(dst[36:40], g.PayloadLen)
	binary.LittleEndian.PutUint32(dst[40:44], g.Flags)
	binary.LittleEndian.PutUint32(dst[44:48], g.PayloadCRC)
	binary.LittleEndian.PutUint32(dst[48:52], crc32.Checksum(dst[0:48], Castagnoli))
}

func DecodeGroupHeader(src []byte) (GroupHeaderRec, error) {
	if len(src) < GroupHeaderLen {
		return GroupHeaderRec{}, errors.New("short group header")
	}
	if string(src[0:8]) != string(GroupMagic[:]) {
		return GroupHeaderRec{}, errors.New("bad group magic")
	}
	want := binary.LittleEndian.Uint32(src[48:52])
	if got := crc32.Checksum(src[0:48], Castagnoli); got != want {
		return GroupHeaderRec{}, fmt.Errorf("group header crc mismatch: got %08x want %08x", got, want)
	}
	return GroupHeaderRec{
		GroupID:     binary.LittleEndian.Uint64(src[8:16]),
		TxnID:       binary.LittleEndian.Uint64(src[16:24]),
		FirstLSN:    binary.LittleEndian.Uint64(src[24:32]),
		RecordCount: binary.LittleEndian.Uint32(src[32:36]),
		PayloadLen:  binary.LittleEndian.Uint32(src[36:40]),
		Flags:       binary.LittleEndian.Uint32(src[40:44]),
		PayloadCRC:  binary.LittleEndian.Uint32(src[44:48]),
	}, nil
}

func EncodeDirectoryEntry(dst []byte, e DirectoryEntryRec) {
	for i := range dst[:DirectoryEntryLen] {
		dst[i] = 0
	}
	binary.LittleEndian.PutUint64(dst[0:8], e.GroupID)
	binary.LittleEndian.PutUint64(dst[8:16], e.TxnID)
	binary.LittleEndian.PutUint64(dst[16:24], e.Offset)
	binary.LittleEndian.PutUint32(dst[24:28], e.Length)
	binary.LittleEndian.PutUint32(dst[28:32], e.PayloadCRC)
	binary.LittleEndian.PutUint32(dst[32:36], e.Flags)
}

func DecodeDirectoryEntry(src []byte) (DirectoryEntryRec, error) {
	if len(src) < DirectoryEntryLen {
		return DirectoryEntryRec{}, errors.New("short directory entry")
	}
	return DirectoryEntryRec{
		GroupID:    binary.LittleEndian.Uint64(src[0:8]),
		TxnID:      binary.LittleEndian.Uint64(src[8:16]),
		Offset:     binary.LittleEndian.Uint64(src[16:24]),
		Length:     binary.LittleEndian.Uint32(src[24:28]),
		PayloadCRC: binary.LittleEndian.Uint32(src[28:32]),
		Flags:      binary.LittleEndian.Uint32(src[32:36]),
	}, nil
}

func EncodeFooter(dst []byte, f Footer) {
	for i := range dst[:SegmentFooterLen] {
		dst[i] = 0
	}
	copy(dst[0:8], FooterMagic[:])
	binary.LittleEndian.PutUint16(dst[8:10], f.Version)
	binary.LittleEndian.PutUint16(dst[10:12], f.EntrySize)
	binary.LittleEndian.PutUint32(dst[12:16], f.Count)
	binary.LittleEndian.PutUint64(dst[16:24], f.DirOffset)
	binary.LittleEndian.PutUint64(dst[24:32], f.DirLength)
	binary.LittleEndian.PutUint32(dst[32:36], f.DirectoryCRC)
	binary.LittleEndian.PutUint32(dst[36:40], crc32.Checksum(dst[0:36], Castagnoli))
}

func DecodeFooter(src []byte) (Footer, error) {
	if len(src) < SegmentFooterLen {
		return Footer{}, errors.New("short segment footer")
	}
	if string(src[0:8]) != string(FooterMagic[:]) {
		return Footer{}, errors.New("bad footer magic")
	}
	want := binary.LittleEndian.Uint32(src[36:40])
	if got := crc32.Checksum(src[0:36], Castagnoli); got != want {
		return Footer{}, fmt.Errorf("footer crc mismatch: got %08x want %08x", got, want)
	}
	f := DecodeFooterFields(src)
	if f.Version != Version {
		return Footer{}, fmt.Errorf("unsupported footer version %d", f.Version)
	}
	if f.EntrySize != DirectoryEntryLen {
		return Footer{}, fmt.Errorf("unexpected directory entry size %d", f.EntrySize)
	}
	return f, nil
}

func DecodeFooterFields(src []byte) Footer {
	if len(src) < SegmentFooterLen {
		return Footer{}
	}
	return Footer{
		Version:      binary.LittleEndian.Uint16(src[8:10]),
		EntrySize:    binary.LittleEndian.Uint16(src[10:12]),
		Count:        binary.LittleEndian.Uint32(src[12:16]),
		DirOffset:    binary.LittleEndian.Uint64(src[16:24]),
		DirLength:    binary.LittleEndian.Uint64(src[24:32]),
		DirectoryCRC: binary.LittleEndian.Uint32(src[32:36]),
	}
}
