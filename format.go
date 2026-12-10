package walfence

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
)

const (
	frameMagic      = "WALFENCE"
	frameHeaderSize = 64
	frameCRCLen     = 4

	recordData  byte = 1
	recordFence byte = 2

	// Exported record types for external acceptance tools.
	RecordData  = recordData
	RecordFence = recordFence

	maxWriterIDLen = 128
	maxKeyLen      = 512
	maxPayloadLen  = 64 << 20
)

var frameCRC = crc32.MakeTable(crc32.Castagnoli)

// Frame is one durable WAL record. Generation is the writer epoch that owns
// the commit. A Fence frame marks the first boundary of a new generation.
type Frame struct {
	Type       byte
	Generation uint64
	LSN        uint64
	WriterID   string
	Key        string
	Payload    []byte
}

func encodeFrame(frame Frame) ([]byte, error) {
	writerID := []byte(frame.WriterID)
	key := []byte(frame.Key)
	if len(writerID) > maxWriterIDLen {
		return nil, fmt.Errorf("writer id too long: %d", len(writerID))
	}
	if len(key) > maxKeyLen {
		return nil, fmt.Errorf("idempotency key too long: %d", len(key))
	}
	if len(frame.Payload) > maxPayloadLen {
		return nil, fmt.Errorf("payload too long: %d", len(frame.Payload))
	}

	bodyLen := len(writerID) + len(key) + len(frame.Payload)
	total := frameHeaderSize + bodyLen + frameCRCLen
	buf := make([]byte, total)
	copy(buf[0:8], frameMagic)
	buf[8] = 1
	buf[9] = frame.Type
	buf[10] = 0
	buf[11] = 0
	binary.LittleEndian.PutUint64(buf[16:24], frame.Generation)
	binary.LittleEndian.PutUint64(buf[24:32], frame.LSN)
	binary.LittleEndian.PutUint16(buf[32:34], uint16(len(writerID)))
	binary.LittleEndian.PutUint32(buf[34:38], uint32(len(key)))
	binary.LittleEndian.PutUint32(buf[38:42], uint32(len(frame.Payload)))
	binary.LittleEndian.PutUint64(buf[42:50], uint64(len(frame.Payload)))
	headerCRC := crc32.Checksum(buf[0:56], frameCRC)
	binary.LittleEndian.PutUint32(buf[56:60], headerCRC)

	offset := frameHeaderSize
	copy(buf[offset:], writerID)
	offset += len(writerID)
	copy(buf[offset:], key)
	offset += len(key)
	copy(buf[offset:], frame.Payload)

	recordCRC := crc32.Checksum(buf[:total-frameCRCLen], frameCRC)
	binary.LittleEndian.PutUint32(buf[total-frameCRCLen:], recordCRC)
	return buf, nil
}

func decodeFrameHeader(header []byte) (writerLen, keyLen, payloadLen int, headerCRC uint32, err error) {
	if len(header) != frameHeaderSize {
		return 0, 0, 0, 0, errors.New("short frame header")
	}
	if string(header[0:8]) != frameMagic {
		return 0, 0, 0, 0, ErrBadMagic
	}
	if header[8] != 1 {
		return 0, 0, 0, 0, fmt.Errorf("unsupported frame version %d", header[8])
	}
	wantHeaderCRC := binary.LittleEndian.Uint32(header[56:60])
	if got := crc32.Checksum(header[0:56], frameCRC); got != wantHeaderCRC {
		return 0, 0, 0, 0, ErrHeaderCRC
	}
	writerLen = int(binary.LittleEndian.Uint16(header[32:34]))
	keyLen = int(binary.LittleEndian.Uint32(header[34:38]))
	payloadLen = int(binary.LittleEndian.Uint32(header[38:42]))
	if writerLen > maxWriterIDLen || keyLen > maxKeyLen || payloadLen > maxPayloadLen {
		return 0, 0, 0, 0, ErrFrameTooLarge
	}
	return writerLen, keyLen, payloadLen, wantHeaderCRC, nil
}

func decodeFrame(header, bodyAndCRC []byte) (Frame, error) {
	writerLen, keyLen, payloadLen, _, err := decodeFrameHeader(header)
	if err != nil {
		return Frame{}, err
	}
	bodyLen := writerLen + keyLen + payloadLen
	if len(bodyAndCRC) != bodyLen+frameCRCLen {
		return Frame{}, ErrShortFrameBody
	}
	wantCRC := binary.LittleEndian.Uint32(bodyAndCRC[bodyLen:])

	frame := Frame{
		Type:       header[9],
		Generation: binary.LittleEndian.Uint64(header[16:24]),
		LSN:        binary.LittleEndian.Uint64(header[24:32]),
	}
	offset := 0
	frame.WriterID = string(bodyAndCRC[offset : offset+writerLen])
	offset += writerLen
	frame.Key = string(bodyAndCRC[offset : offset+keyLen])
	offset += keyLen
	frame.Payload = append([]byte(nil), bodyAndCRC[offset:offset+payloadLen]...)

	combined := make([]byte, 0, frameHeaderSize+bodyLen)
	combined = append(combined, header...)
	combined = append(combined, bodyAndCRC[:bodyLen]...)
	if got := crc32.Checksum(combined, frameCRC); got != wantCRC {
		return Frame{}, ErrRecordCRC
	}
	return frame, nil
}
