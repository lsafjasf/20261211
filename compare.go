package mixedkeys

import (
	"bytes"
	"encoding/binary"
)

// Compare returns the semantic order of two encoded keys. It accepts legacy
// and consistent keys in any combination. Malformed inputs are ordered by raw
// bytes as a deterministic fallback; use CompareChecked when malformed data is
// possible and must be rejected.
func Compare(a, b []byte) int {
	if len(a) == 0 || len(b) == 0 {
		return compareEmpty(a, b)
	}
	versionA, kindA, errA := splitHeader(a)
	versionB, kindB, errB := splitHeader(b)
	if errA != nil || errB != nil {
		return bytes.Compare(a, b)
	}
	if kindA != kindB {
		if kindA < kindB {
			return -1
		}
		return 1
	}
	payloadA, payloadB := a[1:], b[1:]
	if err := validatePayload(kindA, payloadA); err != nil {
		return bytes.Compare(a, b)
	}
	if err := validatePayload(kindB, payloadB); err != nil {
		return bytes.Compare(a, b)
	}
	return comparePayload(kindA, versionA, payloadA, versionB, payloadB)
}

// CompareChecked validates both keys and then compares their semantics.
func CompareChecked(a, b []byte) (int, error) {
	if _, _, err := splitHeader(a); err != nil {
		return 0, err
	}
	if _, _, err := splitHeader(b); err != nil {
		return 0, err
	}
	if err := Validate(a); err != nil {
		return 0, err
	}
	if err := Validate(b); err != nil {
		return 0, err
	}
	return Compare(a, b), nil
}

func compareEmpty(a, b []byte) int {
	switch {
	case len(a) == 0 && len(b) == 0:
		return 0
	case len(a) == 0:
		return -1
	default:
		return 1
	}
}

func comparePayload(
	kind Kind,
	versionA byte,
	payloadA []byte,
	versionB byte,
	payloadB []byte,
) int {
	switch kind {
	case KindNull:
		return 0
	case KindInt:
		// Legacy stores signed two's complement; consistent stores sign-flipped
		// bits. Normalize both to an unsigned order before comparing.
		valueA := binary.BigEndian.Uint64(payloadA)
		valueB := binary.BigEndian.Uint64(payloadB)
		if versionA == byte(ModeLegacy) {
			valueA ^= 1 << 63
		}
		if versionB == byte(ModeLegacy) {
			valueB ^= 1 << 63
		}
		return compareUint64(valueA, valueB)
	case KindFloat:
		valueA := orderedPayloadFloat(versionA, payloadA)
		valueB := orderedPayloadFloat(versionB, payloadB)
		return compareUint64(valueA, valueB)
	default:
		// Bool, uint, string, and bytes already have an order-preserving
		// payload in both versions.
		return bytes.Compare(payloadA, payloadB)
	}
}

func orderedPayloadFloat(version byte, payload []byte) uint64 {
	raw := binary.BigEndian.Uint64(payload)
	if version == byte(ModeLegacy) {
		return orderedFloatBits(raw)
	}
	return orderedFloatBits(floatBitsFromOrdered(raw))
}

func compareUint64(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// Validate checks the complete encoded key, including UTF-8 string validity.
func Validate(encoded []byte) error {
	_, kind, err := splitHeader(encoded)
	if err != nil {
		return err
	}
	payload := encoded[1:]
	if err := validatePayload(kind, payload); err != nil {
		return err
	}
	if kind == KindString && !validStringPayload(payload) {
		return newError(ErrInvalidUTF8, 1, "string is not valid UTF-8")
	}
	return nil
}
