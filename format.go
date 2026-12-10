package mixedkeys

import (
	"fmt"
	"math"
	"unicode/utf8"
)

// Kind is the semantic type of a mixed sort key. The numeric values are
// contractually stable because they are part of the on-disk order.
type Kind uint8

const (
	KindNull Kind = iota
	KindBool
	KindInt
	KindUint
	KindFloat
	KindString
	KindBytes
)

// EncodingMode selects the wire representation. The mode is stored in the
// version nibble of every key, so no per-key length overhead is required.
type EncodingMode uint8

const (
	// ModeLegacy retains the original numeric byte order: signed integers use
	// two's complement and floats use their IEEE-754 bit pattern. Existing
	// legacy keys remain decodable, but their raw bytes are not the order.
	ModeLegacy EncodingMode = 1
	// ModeConsistent canonicalizes every type into a byte string whose
	// lexicographic order is the semantic order. NaNs are collapsed to one
	// canonical quiet NaN.
	ModeConsistent EncodingMode = 2
)

const (
	headerVersionShift = 4
	headerKindMask     = 0x0f
)

// ErrorCode is stable for callers that need machine-readable failures.
type ErrorCode string

const (
	ErrEmptyKey           ErrorCode = "empty_key"
	ErrUnknownVersion     ErrorCode = "unknown_version"
	ErrUnknownKind        ErrorCode = "unknown_kind"
	ErrTruncated          ErrorCode = "truncated"
	ErrInvalidBool        ErrorCode = "invalid_bool"
	ErrInvalidUTF8        ErrorCode = "invalid_utf8"
	ErrInvalidMode        ErrorCode = "invalid_mode"
	ErrUnsupportedVersion ErrorCode = "unsupported_version"
)

// DecodeError identifies the first malformed byte without partially returning
// a key.
type DecodeError struct {
	Code   ErrorCode
	Offset int
	Detail string
}

func (e *DecodeError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("mixedkeys: %s at offset %d", e.Code, e.Offset)
	}
	return fmt.Sprintf("mixedkeys: %s at offset %d: %s", e.Code, e.Offset, e.Detail)
}

func newError(code ErrorCode, offset int, detail string) error {
	return &DecodeError{Code: code, Offset: offset, Detail: detail}
}

// Key is one mixed-type value. Only the field selected by Kind is used.
// String must contain valid UTF-8; arbitrary binary data belongs in Bytes.
type Key struct {
	Kind   Kind
	Bool   bool
	Int    int64
	Uint   uint64
	Float  float64
	String string
	Bytes  []byte
}

func NullKey() Key               { return Key{Kind: KindNull} }
func BoolKey(value bool) Key     { return Key{Kind: KindBool, Bool: value} }
func IntKey(value int64) Key     { return Key{Kind: KindInt, Int: value} }
func UintKey(value uint64) Key   { return Key{Kind: KindUint, Uint: value} }
func FloatKey(value float64) Key { return Key{Kind: KindFloat, Float: value} }
func StringKey(value string) Key { return Key{Kind: KindString, String: value} }
func BytesKey(value []byte) Key  { return Key{Kind: KindBytes, Bytes: value} }

func modeVersion(mode EncodingMode) (byte, bool) {
	switch mode {
	case ModeLegacy, ModeConsistent:
		return byte(mode), true
	default:
		return 0, false
	}
}

func headerFor(version byte, kind Kind) byte {
	return version<<headerVersionShift | byte(kind)
}

func splitHeader(encoded []byte) (version byte, kind Kind, err error) {
	if len(encoded) == 0 {
		return 0, 0, newError(ErrEmptyKey, 0, "missing version/kind header")
	}
	header := encoded[0]
	version = header >> headerVersionShift
	kind = Kind(header & headerKindMask)
	if version != byte(ModeLegacy) && version != byte(ModeConsistent) {
		return 0, 0, newError(ErrUnknownVersion, 0,
			fmt.Sprintf("version %d", version))
	}
	if kind > KindBytes {
		return 0, 0, newError(ErrUnknownKind, 0,
			fmt.Sprintf("kind %d", kind))
	}
	return version, kind, nil
}

func expectedPayload(kind Kind) int {
	switch kind {
	case KindBool:
		return 1
	case KindInt, KindUint, KindFloat:
		return 8
	case KindNull:
		return 0
	default:
		return -1
	}
}

func validatePayload(kind Kind, payload []byte) error {
	want := expectedPayload(kind)
	if want < 0 {
		return nil
	}
	if len(payload) != want {
		return newError(ErrTruncated, 1,
			fmt.Sprintf("kind %d needs %d bytes, got %d", kind, want, len(payload)))
	}
	if kind == KindBool && payload[0] > 1 {
		return newError(ErrInvalidBool, 1, fmt.Sprintf("value %d", payload[0]))
	}
	return nil
}

func canonicalNaN(_ uint64) uint64 {
	return math.Float64bits(math.NaN())
}

func isNaNBits(bits uint64) bool {
	return bits&0x7ff0000000000000 == 0x7ff0000000000000 &&
		bits&0x000fffffffffffff != 0
}

func orderedFloatBits(bits uint64) uint64 {
	if isNaNBits(bits) {
		bits = canonicalNaN(bits)
	}
	if bits>>63 != 0 {
		return ^bits
	}
	return bits ^ (1 << 63)
}

func floatBitsFromOrdered(ordered uint64) uint64 {
	if ordered>>63 == 0 {
		return ^ordered
	}
	return ordered ^ (1 << 63)
}

func validStringPayload(payload []byte) bool {
	return utf8.Valid(payload)
}
