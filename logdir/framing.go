package logdir

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
)

const (
	frameMagic   uint32 = 0x4c4f4731
	frameHeader         = 12
	maxFrameSize        = 64 << 20
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// Position identifies a durable record in the log.
type Position struct {
	Segment uint64
	Offset  int64
	Length  int32
}

func encodedSize(payload []byte) int64 {
	return int64(frameHeader + len(payload))
}

func encodeFrame(dst []byte, payload []byte) {
	binary.LittleEndian.PutUint32(dst[0:4], frameMagic)
	binary.LittleEndian.PutUint32(dst[4:8], uint32(len(payload)))
	binary.LittleEndian.PutUint32(dst[8:12], crc32.Checksum(payload, crcTable))
	copy(dst[frameHeader:], payload)
}

func decodeFrameHeader(hdr []byte) (int, uint32, bool) {
	if len(hdr) != frameHeader {
		return 0, 0, false
	}
	if binary.LittleEndian.Uint32(hdr[0:4]) != frameMagic {
		return 0, 0, false
	}
	n := int(binary.LittleEndian.Uint32(hdr[4:8]))
	sum := binary.LittleEndian.Uint32(hdr[8:12])
	if n < 0 || n > maxFrameSize {
		return 0, 0, false
	}
	return n, sum, true
}

var errBadCRC = errors.New("logdir: record checksum mismatch")
