// Package leb128 implements a bounded strict decoder for unsigned LEB128
// (Base128) encoded 64-bit integers, matching the canonical Protocol Buffers
// uint64 varint wire format.
package leb128

// Classification of an encoded sequence.
const (
	StatusValid        = 0
	StatusOverflow     = 1
	StatusNonCanonical = 2
	StatusTruncated    = 3
)

// MaxBytes is the maximum length of a canonical uint64 varint: ceil(64/7).
const MaxBytes = 10

// payloadMask keeps the seven payload bits of a varint byte.
const payloadMask = 0x7f

// DecodeUvarint decodes one unsigned LEB128 varint from the front of buf.
//
// It never reads past the 10th byte and never panics on malformed input.
// value is the decoded integer (the best-effort reconstructed value for
// non-canonical sequences, 0 otherwise), n is the number of bytes consumed
// from buf (0 when the sequence does not terminate inside MaxBytes), and
// status is one of the Status constants.
func DecodeUvarint(buf []byte) (value uint64, n int, status int) {
	var result uint64
	for i := 0; i < MaxBytes; i++ {
		if i >= len(buf) {
			return 0, 0, StatusTruncated
		}
		b := buf[i]
		payload := uint64(b & payloadMask)
		shift := uint(i * 7)
		result |= payload << shift
		if b&0x80 == 0 {
			// The 10th byte may only carry a single payload bit.
			if i == MaxBytes-1 && payload > 1 {
				return 0, i + 1, StatusOverflow
			}
			// Canonical encoding never keeps leading zero groups: the
			// final byte must either be the first byte or carry a set bit.
			if i > 0 && payload == 0 {
				return result, i + 1, StatusNonCanonical
			}
			return result, i + 1, StatusValid
		}
	}
	// Ten continuation bytes leave no room for a terminator inside the bound.
	return 0, 0, StatusOverflow
}

// baselineDecode mirrors the lenient stdlib-style uvarint loop used as the
// performance and field-boundary baseline. It returns the value, the number
// of bytes consumed (0 on truncation), and a hard overflow flag.
func baselineDecode(buf []byte) (uint64, int, bool) {
	var result uint64
	for i := 0; i < len(buf); i++ {
		b := buf[i]
		result |= uint64(b&payloadMask) << uint(i*7)
		if b&0x80 == 0 {
			overflow := i >= MaxBytes && b > 1
			return result, i + 1, overflow
		}
	}
	return result, 0, false
}

// BaselineDecodeUvarint exposes the lenient reference decoder for performance
// and field-boundary comparisons. The third result reports a hard 64-bit
// overflow; truncated sequences report n == 0.
func BaselineDecodeUvarint(buf []byte) (value uint64, n int, overflow bool) {
	return baselineDecode(buf)
}

// AppendUvarint appends the canonical unsigned LEB128 encoding of value to
// dst and returns the extended slice.
func AppendUvarint(dst []byte, value uint64) []byte {
	for value >= 0x80 {
		dst = append(dst, byte(value)|0x80)
		value >>= 7
	}
	return append(dst, byte(value))
}

// EncodeUvarint returns the canonical encoding of value in a fresh slice.
func EncodeUvarint(value uint64) []byte {
	return AppendUvarint(make([]byte, 0, MaxBytes), value)
}

// EncodedLen returns the canonical encoded length of value.
func EncodedLen(value uint64) int {
	n := 1
	for value >= 0x80 {
		value >>= 7
		n++
	}
	return n
}
