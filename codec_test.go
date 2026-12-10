package mixedkeys

import (
	"bytes"
	"errors"
	"math"
	"testing"
)

func mustEncode(t *testing.T, codec Codec, key Key) []byte {
	t.Helper()
	encoded, err := codec.Encode(key)
	if err != nil {
		t.Fatalf("Encode(%+v): %v", key, err)
	}
	return encoded
}

func equalFloatBits(a, b uint64) bool {
	if isNaNBits(a) && isNaNBits(b) {
		return true
	}
	return a == b
}

func keyEqual(a, b Key) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case KindNull:
		return true
	case KindBool:
		return a.Bool == b.Bool
	case KindInt:
		return a.Int == b.Int
	case KindUint:
		return a.Uint == b.Uint
	case KindFloat:
		return equalFloatBits(math.Float64bits(a.Float), math.Float64bits(b.Float))
	case KindString:
		return a.String == b.String
	case KindBytes:
		return bytes.Equal(a.Bytes, b.Bytes)
	default:
		return false
	}
}

func sampleKeys() []Key {
	return []Key{
		NullKey(),
		BoolKey(false),
		BoolKey(true),
		IntKey(math.MinInt64),
		IntKey(-1),
		IntKey(0),
		IntKey(1),
		IntKey(math.MaxInt64),
		UintKey(0),
		UintKey(1),
		UintKey(math.MaxUint64),
		FloatKey(math.Inf(-1)),
		FloatKey(-math.MaxFloat64),
		FloatKey(-1),
		FloatKey(math.Copysign(0, -1)),
		FloatKey(0),
		FloatKey(1),
		FloatKey(math.MaxFloat64),
		FloatKey(math.Inf(1)),
		FloatKey(math.NaN()),
		StringKey(""),
		StringKey("a"),
		StringKey("aa"),
		StringKey("a\x00"),
		StringKey("b"),
		StringKey("é"),
		BytesKey(nil),
		BytesKey([]byte{0}),
		BytesKey([]byte{0, 1}),
		BytesKey([]byte{0xff}),
	}
}

func TestRoundTripAndSizeParity(t *testing.T) {
	for _, key := range sampleKeys() {
		legacy := mustEncode(t, MustCodec(ModeLegacy), key)
		consistent := mustEncode(t, MustCodec(ModeConsistent), key)
		if len(legacy) != len(consistent) {
			t.Fatalf("kind %d size changed: legacy=%d consistent=%d",
				key.Kind, len(legacy), len(consistent))
		}
		for name, encoded := range map[string][]byte{
			"legacy": legacy, "consistent": consistent,
		} {
			decoded, err := Decode(encoded)
			if err != nil {
				t.Fatalf("%s Decode(%x): %v", name, encoded, err)
			}
			if !keyEqual(key, decoded) {
				t.Fatalf("%s round trip: got %+v want %+v", name, decoded, key)
			}
		}
	}
}

func TestConsistentBytesAreOrder(t *testing.T) {
	codec := MustCodec(ModeConsistent)
	keys := sampleKeys()
	encoded := make([][]byte, len(keys))
	for i, key := range keys {
		encoded[i] = mustEncode(t, codec, key)
	}
	for i := range keys {
		for j := range keys {
			raw := bytes.Compare(encoded[i], encoded[j])
			semantic := referenceCompare(keys[i], keys[j])
			if sign(raw) != sign(semantic) {
				t.Fatalf("pair %d/%d raw=%d semantic=%d\nkeyA=%+v\nkeyB=%+v\na=%x\nb=%x",
					i, j, raw, semantic, keys[i], keys[j], encoded[i], encoded[j])
			}
		}
	}
}

func TestCrossVersionCompareMatchesConsistentOrder(t *testing.T) {
	legacy := MustCodec(ModeLegacy)
	consistent := MustCodec(ModeConsistent)
	keys := sampleKeys()
	for i, keyA := range keys {
		for j, keyB := range keys {
			a := mustEncode(t, consistent, keyA)
			if (i+j)&1 == 0 {
				a = mustEncode(t, legacy, keyA)
			}
			b := mustEncode(t, consistent, keyB)
			if (i*j)&1 == 0 {
				b = mustEncode(t, legacy, keyB)
			}
			got := Compare(a, b)
			want := referenceCompare(keyA, keyB)
			if sign(got) != sign(want) {
				t.Fatalf("cross-version %d/%d got=%d want=%d\n%+v\n%+v",
					i, j, got, want, keyA, keyB)
			}
		}
	}
}

func TestLegacyNumericBytesNeedComparator(t *testing.T) {
	legacy := MustCodec(ModeLegacy)
	negative := mustEncode(t, legacy, IntKey(-1))
	positive := mustEncode(t, legacy, IntKey(1))
	if bytes.Compare(negative, positive) <= 0 {
		t.Fatal("test premise failed: legacy bytes unexpectedly order signed ints")
	}
	if Compare(negative, positive) >= 0 {
		t.Fatal("cross-version comparator did not repair legacy signed order")
	}
}

func TestValidationErrors(t *testing.T) {
	valid := mustEncode(t, MustCodec(ModeConsistent), BoolKey(true))
	cases := []struct {
		name  string
		input []byte
		code  ErrorCode
	}{
		{"empty", nil, ErrEmptyKey},
		{"unknown-version", []byte{0x01, 1}, ErrUnknownVersion},
		{"unknown-kind", []byte{0x2f}, ErrUnknownKind},
		{"truncated-int", []byte{0x22, 1}, ErrTruncated},
		{"invalid-bool", []byte{0x21, 2}, ErrInvalidBool},
		{"invalid-utf8", []byte{0x25, 0xff}, ErrInvalidUTF8},
		{"trailing-int", append(valid, 0), ErrTruncated},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			err := Validate(test.input)
			if err == nil {
				t.Fatal("Validate accepted malformed key")
			}
			var decodeErr *DecodeError
			if !errors.As(err, &decodeErr) {
				t.Fatalf("error type %T", err)
			}
			if decodeErr.Code != test.code {
				t.Fatalf("code=%s want=%s", decodeErr.Code, test.code)
			}
		})
	}
}

func TestInvalidModeAndUTF8Rejected(t *testing.T) {
	if _, err := NewCodec(0); err == nil {
		t.Fatal("NewCodec accepted mode 0")
	}
	key := StringKey(string([]byte{0xff}))
	if _, err := DefaultCodec().Encode(key); err == nil {
		t.Fatal("Encode accepted invalid UTF-8")
	}
}

func TestCompatibilityWithAlternateTernaryPayload(t *testing.T) {
	// A consistent float with a non-canonical NaN bit pattern still compares as
	// the single canonical NaN. The comparator, not the raw bytes, is the
	// authority for cross-version data.
	encoded := []byte{headerFor(byte(ModeConsistent), KindFloat),
		0xff, 0xf0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01}
	nan := mustEncode(t, DefaultCodec(), FloatKey(math.NaN()))
	if err := Validate(encoded); err != nil {
		t.Fatalf("non-canonical NaN payload should remain decodable: %v", err)
	}
	if got := Compare(encoded, nan); got != 0 {
		t.Fatalf("NaN comparison=%d want=0", got)
	}
}

func sign(value int) int {
	switch {
	case value < 0:
		return -1
	case value > 0:
		return 1
	default:
		return 0
	}
}
