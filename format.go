package walcap

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
)

const (
	manifestMagic      uint64 = 0x314d4e4146414c57 // "WLAFANM1"
	segmentMagic       uint64 = 0x3147455346414c57 // "WLAFSEG1"
	segmentFooterMagic uint64 = 0x31444e4546414c57 // "WLAFEND1"
	formatVersion      uint32 = 1
	manifestSlotSize          = 64
	manifestSlotCount         = 2
	manifestFileSize          = manifestSlotSize * manifestSlotCount
	segmentHeaderSize         = 32
	segmentFooterSize         = 32
	recordHeaderSize          = 24
	recordMaxTotal            = 1 << 30
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

func crc32c(data []byte) uint32 {
	return crc32.Checksum(data, crcTable)
}

func encodeRecord(seq uint64, payload []byte) ([]byte, error) {
	payloadLen := len(payload)
	if payloadLen > recordMaxTotal-recordHeaderSize {
		return nil, ErrRecordTooLarge
	}
	buf := make([]byte, recordHeaderSize+payloadLen)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(recordHeaderSize+payloadLen))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(payloadLen))
	binary.LittleEndian.PutUint64(buf[8:16], seq)
	binary.LittleEndian.PutUint32(buf[16:20], crc32c(payload))
	binary.LittleEndian.PutUint32(buf[20:24], crc32c(buf[0:20]))
	copy(buf[recordHeaderSize:], payload)
	return buf, nil
}

type recordMeta struct {
	totalLen   int
	payloadLen int
	seq        uint64
	payloadCRC uint32
}

func decodeRecordHeader(header []byte) (recordMeta, error) {
	if len(header) < recordHeaderSize {
		return recordMeta{}, fmt.Errorf("%w: short record header", ErrCorrupt)
	}
	if binary.LittleEndian.Uint32(header[20:24]) != crc32c(header[0:20]) {
		return recordMeta{}, fmt.Errorf("%w: record header crc", ErrCorrupt)
	}
	totalLen := int(binary.LittleEndian.Uint32(header[0:4]))
	payloadLen := int(binary.LittleEndian.Uint32(header[4:8]))
	if totalLen < recordHeaderSize || totalLen > recordMaxTotal ||
		payloadLen < 0 || totalLen != recordHeaderSize+payloadLen {
		return recordMeta{}, fmt.Errorf("%w: invalid record length", ErrCorrupt)
	}
	return recordMeta{
		totalLen:   totalLen,
		payloadLen: payloadLen,
		seq:        binary.LittleEndian.Uint64(header[8:16]),
		payloadCRC: binary.LittleEndian.Uint32(header[16:20]),
	}, nil
}

func encodeSegmentHeader(id uint64) []byte {
	buf := make([]byte, segmentHeaderSize)
	binary.LittleEndian.PutUint64(buf[0:8], segmentMagic)
	binary.LittleEndian.PutUint32(buf[8:12], formatVersion)
	binary.LittleEndian.PutUint32(buf[12:16], segmentHeaderSize)
	binary.LittleEndian.PutUint64(buf[16:24], id)
	binary.LittleEndian.PutUint32(buf[24:28], crc32c(buf[0:24]))
	return buf
}

func decodeSegmentHeader(buf []byte, expectedID uint64) error {
	if len(buf) < segmentHeaderSize {
		return fmt.Errorf("%w: short segment header", ErrCorrupt)
	}
	if binary.LittleEndian.Uint64(buf[0:8]) != segmentMagic ||
		binary.LittleEndian.Uint32(buf[8:12]) != formatVersion ||
		binary.LittleEndian.Uint32(buf[12:16]) != segmentHeaderSize ||
		binary.LittleEndian.Uint64(buf[16:24]) != expectedID ||
		binary.LittleEndian.Uint32(buf[24:28]) != crc32c(buf[0:24]) {
		return fmt.Errorf("%w: bad segment header %d", ErrCorrupt, expectedID)
	}
	return nil
}

func encodeSegmentFooter(dataLen int64, records int) []byte {
	buf := make([]byte, segmentFooterSize)
	binary.LittleEndian.PutUint64(buf[0:8], segmentFooterMagic)
	binary.LittleEndian.PutUint64(buf[8:16], uint64(dataLen))
	binary.LittleEndian.PutUint64(buf[16:24], uint64(records))
	binary.LittleEndian.PutUint32(buf[24:28], crc32c(buf[0:24]))
	return buf
}

func decodeSegmentFooter(buf []byte) (dataLen int64, records int, ok bool) {
	if len(buf) < segmentFooterSize {
		return 0, 0, false
	}
	if binary.LittleEndian.Uint64(buf[0:8]) != segmentFooterMagic ||
		binary.LittleEndian.Uint32(buf[24:28]) != crc32c(buf[0:24]) {
		return 0, 0, false
	}
	return int64(binary.LittleEndian.Uint64(buf[8:16])),
		int(binary.LittleEndian.Uint64(buf[16:24])), true
}

type manifestSlot struct {
	generation uint64
	capacity   int64
}

func encodeManifestSlot(slot manifestSlot) []byte {
	buf := make([]byte, manifestSlotSize)
	binary.LittleEndian.PutUint64(buf[0:8], manifestMagic)
	binary.LittleEndian.PutUint32(buf[8:12], formatVersion)
	binary.LittleEndian.PutUint64(buf[16:24], slot.generation)
	binary.LittleEndian.PutUint64(buf[24:32], uint64(slot.capacity))
	binary.LittleEndian.PutUint32(buf[40:44], crc32c(buf[0:40]))
	return buf
}

func decodeManifestSlot(buf []byte) (manifestSlot, bool) {
	if len(buf) < manifestSlotSize {
		return manifestSlot{}, false
	}
	if binary.LittleEndian.Uint64(buf[0:8]) != manifestMagic ||
		binary.LittleEndian.Uint32(buf[8:12]) != formatVersion ||
		binary.LittleEndian.Uint32(buf[40:44]) != crc32c(buf[0:40]) {
		return manifestSlot{}, false
	}
	capacity := int64(binary.LittleEndian.Uint64(buf[24:32]))
	generation := binary.LittleEndian.Uint64(buf[16:24])
	if generation == 0 || capacity <= 0 {
		return manifestSlot{}, false
	}
	return manifestSlot{generation: generation, capacity: capacity}, true
}
