package kvid

import (
	"encoding/binary"
	"io"
)

const (
	// MaxMemory is the maximum working buffer accepted by ConvertReader.
	MaxMemory = 64 << 20
	// DefaultChunk is the streaming buffer used by ConvertReader.
	DefaultChunk = 64 << 10
)

// Canonicalize converts one record to its unique canonical representation.
//
// src and dst may alias. Canonical input is validated and copied byte for
// byte, so a successful migration never changes its encoded bytes.
func Canonicalize(dst, src []byte) error {
	if len(dst) != Size || len(src) != Size {
		return ErrSize
	}
	return canonicalizeRecord(dst, src)
}

// CanonicalizeInPlace normalizes every record in a batch without allocating.
//
// The buffer is modified as records are processed. A malformed record stops
// processing and leaves earlier records normalized.
func CanonicalizeInPlace(records []byte) (int, error) {
	if len(records)%Size != 0 {
		return 0, ErrSize
	}
	converted := 0
	for offset := 0; offset < len(records); offset += Size {
		record := records[offset : offset+Size]
		if err := canonicalizeRecord(record, record); err != nil {
			return converted, err
		}
		converted++
	}
	return converted, nil
}

// ConvertBatch canonicalizes src into dst and returns the record count.
//
// Both buffers must have the same length and hold a whole number of records.
// When dst and src share their first byte, conversion is performed in place.
func ConvertBatch(dst, src []byte) (int, error) {
	if len(dst) != len(src) || len(src)%Size != 0 {
		return 0, ErrSize
	}
	if len(src) == 0 {
		return 0, nil
	}
	if &dst[0] == &src[0] {
		return CanonicalizeInPlace(src)
	}
	converted := 0
	for offset := 0; offset < len(src); offset += Size {
		if err := canonicalizeRecord(
			dst[offset:offset+Size],
			src[offset:offset+Size],
		); err != nil {
			return converted, err
		}
		converted++
	}
	return converted, nil
}

func canonicalizeRecord(dst, src []byte) error {
	if src[offsetMagic] != magic0 || src[offsetMagic+1] != magic1 {
		return ErrMagic
	}
	layout := src[offsetLayout]
	if src[offsetCheck] != checkLayout(layout) {
		return ErrLayout
	}
	meta := layoutMeta[layout]
	if meta == 0 {
		_, _, err := splitLayout(layout)
		if err == nil {
			err = ErrLayout
		}
		return err
	}
	group := Group(meta >> 4)
	high := offsetTime
	if group == GroupLittle {
		high = offsetTime + Size/2 - 2
	}
	if src[high] != 0 || src[high+1] != 0 {
		return ErrTime
	}

	switch group {
	case GroupCanonical:
		copy(dst, src)
	case GroupBig:
		copy(dst, src)
		writeCanonicalHeader(dst, layout)
	case GroupLittle:
		time := binary.LittleEndian.Uint64(src[offsetTime:])
		sequence := binary.LittleEndian.Uint16(src[offsetSequence:])
		node := binary.LittleEndian.Uint16(src[offsetNode:])
		writeCanonicalHeader(dst, layout)
		binary.BigEndian.PutUint64(dst[offsetTime:], time)
		binary.BigEndian.PutUint16(dst[offsetSequence:], sequence)
		binary.BigEndian.PutUint16(dst[offsetNode:], node)
	}
	return nil
}

func writeCanonicalHeader(dst []byte, layout byte) {
	layout &= 0x3f
	dst[offsetMagic] = magic0
	dst[offsetMagic+1] = magic1
	dst[offsetLayout] = layout
	dst[offsetCheck] = checkLayout(layout)
}

// ConvertReader canonicalizes a stream using one fixed-size buffer.
//
// The working set is at most DefaultChunk bytes, well below MaxMemory.
// chunkSize selects a replacement buffer size and is capped at MaxMemory.
func ConvertReader(dst io.Writer, src io.Reader, chunkSize int) (int64, error) {
	if chunkSize == 0 {
		chunkSize = DefaultChunk
	}
	if chunkSize <= 0 || chunkSize%Size != 0 || chunkSize > MaxMemory {
		return 0, ErrSize
	}
	buf := make([]byte, chunkSize)
	var total int64
	for {
		n, readErr := io.ReadFull(src, buf)
		if n > 0 {
			if n%Size != 0 {
				return total, ErrSize
			}
			converted, err := CanonicalizeInPlace(buf[:n])
			if err != nil {
				return total, err
			}
			total += int64(converted)
			if err := writeAll(dst, buf[:n]); err != nil {
				return total, err
			}
		}
		switch readErr {
		case nil:
			continue
		case io.EOF, io.ErrUnexpectedEOF:
			return total, nil
		default:
			return total, readErr
		}
	}
}

func writeAll(dst io.Writer, src []byte) error {
	for len(src) > 0 {
		n, err := dst.Write(src)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		src = src[n:]
	}
	return nil
}
