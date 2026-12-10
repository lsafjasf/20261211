package store

import (
	"encoding/binary"
	"errors"
	"hash/fnv"
	"time"
)

// Record payload layout:
//
//	keylen(4) | key | vallen(4) | value | hash(8, FNV-1a over preceding bytes)
//
// The per-record hash gives end-to-end payload integrity in addition to the
// per-frame CRC, so a logically corrupted payload cannot be installed even if
// a frame boundary were misidentified.

// ErrPayload is returned when a decoded record fails its payload hash.
var ErrPayload = errors.New("store: payload integrity check failed")

func encodeRecord(key string, value []byte) []byte {
	buf := make([]byte, 0, 4+len(key)+4+len(value)+8)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(key)))
	buf = append(buf, key...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(value)))
	buf = append(buf, value...)
	h := fnv.New64a()
	h.Write(buf)
	return binary.LittleEndian.AppendUint64(buf, h.Sum64())
}

func decodeRecord(data []byte) (key string, value []byte, err error) {
	if len(data) < 8 {
		return "", nil, ErrPayload
	}
	head, stored := data[:len(data)-8], binary.LittleEndian.Uint64(data[len(data)-8:])
	h := fnv.New64a()
	h.Write(head)
	if h.Sum64() != stored {
		return "", nil, ErrPayload
	}
	if len(head) < 4 {
		return "", nil, ErrPayload
	}
	keyLen := int(binary.LittleEndian.Uint32(head[0:4]))
	if 4+keyLen+4 > len(head) {
		return "", nil, ErrPayload
	}
	key = string(head[4 : 4+keyLen])
	valLen := int(binary.LittleEndian.Uint32(head[4+keyLen : 8+keyLen]))
	valStart := 8 + keyLen
	if valStart+valLen != len(head) {
		return "", nil, ErrPayload
	}
	value = append([]byte(nil), head[valStart:valStart+valLen]...)
	return key, value, nil
}

// DecodeRecord validates and decodes a record payload; exported for recovery.
func DecodeRecord(data []byte) (key string, value []byte, err error) {
	return decodeRecord(data)
}

// EncodeRecordForTest exposes payload encoding for cross-package tests.
func EncodeRecordForTest(key string, value []byte) []byte {
	return encodeRecord(key, value)
}

func nanotime() int64 { return time.Now().UnixNano() }
