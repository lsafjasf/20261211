package memtable

import (
	"encoding/binary"
	"hash/crc32"
)

const (
	recordPut    byte = 1
	recordDelete byte = 2

	recordHeaderBytes = 8
	recordFixedBytes  = 17
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// encodeRecord returns a self-checking record:
// payload length (u32), CRC32C (u32), type (u8), sequence (u64),
// key length (u32), value length (u32), key bytes, value bytes.
func encodeRecord(typ byte, seq uint64, key, value []byte) []byte {
	payloadLen := recordFixedBytes + len(key) + len(value)
	buf := make([]byte, recordHeaderBytes+payloadLen)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(payloadLen))
	payload := buf[recordHeaderBytes:]
	payload[0] = typ
	binary.LittleEndian.PutUint64(payload[1:9], seq)
	binary.LittleEndian.PutUint32(payload[9:13], uint32(len(key)))
	binary.LittleEndian.PutUint32(payload[13:17], uint32(len(value)))
	copy(payload[recordFixedBytes:], key)
	copy(payload[recordFixedBytes+len(key):], value)
	binary.LittleEndian.PutUint32(buf[4:8], crc32.Checksum(payload, crcTable))
	return buf
}

type decodedRecord struct {
	typ   byte
	seq   uint64
	key   []byte
	value []byte
}

// decodeRecordPayload validates sizes and CRC. The returned slices alias
// payload; callers that retain data must copy it.
func decodeRecordPayload(payload []byte) (decodedRecord, bool) {
	if len(payload) < recordFixedBytes {
		return decodedRecord{}, false
	}
	keyLen := int(binary.LittleEndian.Uint32(payload[9:13]))
	valueLen := int(binary.LittleEndian.Uint32(payload[13:17]))
	if keyLen < 0 || valueLen < 0 || recordFixedBytes+keyLen+valueLen != len(payload) {
		return decodedRecord{}, false
	}
	typ := payload[0]
	if typ != recordPut && typ != recordDelete {
		return decodedRecord{}, false
	}
	return decodedRecord{
		typ:   typ,
		seq:   binary.LittleEndian.Uint64(payload[1:9]),
		key:   payload[recordFixedBytes : recordFixedBytes+keyLen],
		value: payload[recordFixedBytes+keyLen:],
	}, true
}

func recordChecksum(payload []byte) uint32 {
	return crc32.Checksum(payload, crcTable)
}
