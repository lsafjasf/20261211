package mixedkeys

import "testing"

func FuzzDecodeNeverPanics(f *testing.F) {
	for _, seed := range sampleKeys() {
		encoded, err := MustCodec(ModeConsistent).Encode(seed)
		if err != nil {
			f.Fatal(err)
		}
		encodedLegacy, err := MustCodec(ModeLegacy).Encode(seed)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(encoded)
		f.Add(encodedLegacy)
	}
	f.Add([]byte{})
	f.Add([]byte{0xff, 0xff})

	f.Fuzz(func(t *testing.T, encoded []byte) {
		key, err := Decode(encoded)
		if err != nil {
			return
		}
		reencoded, err := DefaultCodec().Encode(key)
		if err != nil {
			t.Fatalf("decoded key cannot be re-encoded: %v", err)
		}
		if err := Validate(reencoded); err != nil {
			t.Fatalf("re-encoded key is invalid: %v", err)
		}
	})
}

func FuzzCompareNeverPanics(f *testing.F) {
	f.Add([]byte{}, []byte{})
	f.Add([]byte{0x22}, []byte{0x32})
	f.Add([]byte{0xff}, []byte{0x21, 0, 0})

	f.Fuzz(func(t *testing.T, a, b []byte) {
		first := Compare(a, b)
		second := Compare(b, a)
		if sign(first) != -sign(second) {
			t.Fatalf("comparison is not antisymmetric: %d vs %d", first, second)
		}
		CompareChecked(a, b)
	})
}
