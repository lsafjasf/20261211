package mixedkeys

import (
	"bytes"
	"encoding/binary"
	"math"
	"unicode/utf8"
)

// Codec is immutable and safe for concurrent use.
type Codec struct {
	mode EncodingMode
}

func NewCodec(mode EncodingMode) (Codec, error) {
	if _, ok := modeVersion(mode); !ok {
		return Codec{}, newError(ErrInvalidMode, 0, "mode must be legacy or consistent")
	}
	return Codec{mode: mode}, nil
}

func MustCodec(mode EncodingMode) Codec {
	codec, err := NewCodec(mode)
	if err != nil {
		panic(err)
	}
	return codec
}

func DefaultCodec() Codec { return Codec{mode: ModeConsistent} }

func (c Codec) Mode() EncodingMode { return c.mode }

// Encode returns a standalone key. The caller owns the returned slice.
func (c Codec) Encode(key Key) ([]byte, error) {
	version, ok := modeVersion(c.mode)
	if !ok {
		return nil, newError(ErrInvalidMode, 0, "mode must be legacy or consistent")
	}
	if key.Kind > KindBytes {
		return nil, newError(ErrUnknownKind, 0, "kind is not supported")
	}

	payloadLen := 0
	switch key.Kind {
	case KindBool:
		payloadLen = 1
	case KindInt, KindUint, KindFloat:
		payloadLen = 8
	case KindString:
		if !utf8.ValidString(key.String) {
			return nil, newError(ErrInvalidUTF8, 1, "string is not valid UTF-8")
		}
		payloadLen = len(key.String)
	case KindBytes:
		payloadLen = len(key.Bytes)
	case KindNull:
	default:
		return nil, newError(ErrUnknownKind, 0, "kind is not supported")
	}

	out := make([]byte, 1+payloadLen)
	out[0] = headerFor(version, key.Kind)
	payload := out[1:]
	switch key.Kind {
	case KindBool:
		if key.Bool {
			payload[0] = 1
		}
	case KindInt:
		raw := uint64(key.Int)
		if c.mode == ModeConsistent {
			raw ^= 1 << 63
		}
		binary.BigEndian.PutUint64(payload, raw)
	case KindUint:
		binary.BigEndian.PutUint64(payload, key.Uint)
	case KindFloat:
		raw := math.Float64bits(key.Float)
		if c.mode == ModeConsistent {
			raw = orderedFloatBits(raw)
		}
		binary.BigEndian.PutUint64(payload, raw)
	case KindString:
		copy(payload, key.String)
	case KindBytes:
		copy(payload, key.Bytes)
	}
	return out, nil
}

// Decode validates the complete key before returning it.
func Decode(encoded []byte) (Key, error) {
	version, kind, err := splitHeader(encoded)
	if err != nil {
		return Key{}, err
	}
	payload := encoded[1:]
	if err := validatePayload(kind, payload); err != nil {
		return Key{}, err
	}
	if kind == KindString && !validStringPayload(payload) {
		return Key{}, newError(ErrInvalidUTF8, 1, "string is not valid UTF-8")
	}

	key := Key{Kind: kind}
	switch kind {
	case KindNull:
	case KindBool:
		key.Bool = payload[0] == 1
	case KindInt:
		raw := binary.BigEndian.Uint64(payload)
		if version == byte(ModeConsistent) {
			raw ^= 1 << 63
		}
		key.Int = int64(raw)
	case KindUint:
		key.Uint = binary.BigEndian.Uint64(payload)
	case KindFloat:
		raw := binary.BigEndian.Uint64(payload)
		if version == byte(ModeConsistent) {
			raw = floatBitsFromOrdered(raw)
		}
		key.Float = math.Float64frombits(raw)
	case KindString:
		key.String = string(payload)
	case KindBytes:
		key.Bytes = bytes.Clone(payload)
	}
	return key, nil
}

// SemanticBytes returns the version-independent representation used by
// grouping indexes. Two keys have identical SemanticBytes iff Compare reports
// equality under the documented runtime representation.
func SemanticBytes(encoded []byte) ([]byte, error) {
	version, kind, err := splitHeader(encoded)
	if err != nil {
		return nil, err
	}
	payload := encoded[1:]
	if err := validatePayload(kind, payload); err != nil {
		return nil, err
	}
	if kind == KindString && !validStringPayload(payload) {
		return nil, newError(ErrInvalidUTF8, 1, "string is not valid UTF-8")
	}

	out := make([]byte, 1+len(payload))
	out[0] = byte(kind)
	switch kind {
	case KindInt:
		raw := binary.BigEndian.Uint64(payload)
		if version == byte(ModeLegacy) {
			raw ^= 1 << 63
		}
		binary.BigEndian.PutUint64(out[1:], raw)
	case KindFloat:
		raw := binary.BigEndian.Uint64(payload)
		if version == byte(ModeLegacy) {
			raw = orderedFloatBits(raw)
		} else {
			raw = orderedFloatBits(floatBitsFromOrdered(raw))
		}
		binary.BigEndian.PutUint64(out[1:], raw)
	default:
		copy(out[1:], payload)
	}
	return out, nil
}
