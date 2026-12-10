package leb128

import (
	"math"
	"math/rand"
	"testing"
)

// TestFuzzNoPanicAndStable feeds random byte strings through the strict
// decoder repeatedly: it must never panic and must classify identically.
func TestFuzzNoPanicAndStable(t *testing.T) {
	rng := rand.New(rand.NewSource(424242))
	for iter := 0; iter < 50000; iter++ {
		length := rng.Intn(MaxBytes + 3) // include over-long inputs
		buf := make([]byte, length)
		for i := range buf {
			buf[i] = byte(rng.Intn(256))
		}

		v1, n1, s1 := DecodeUvarint(buf)
		v2, n2, s2 := DecodeUvarint(buf)
		if v1 != v2 || n1 != n2 || s1 != s2 {
			t.Fatalf("unstable result on % x: (%d,%d,%d) vs (%d,%d,%d)",
				buf, v1, n1, s1, v2, n2, s2)
		}
		if s1 < StatusValid || s1 > StatusTruncated {
			t.Fatalf("status out of range on % x: %d", buf, s1)
		}
		if s1 == StatusValid {
			if n1 != len(EncodeUvarint(v1)) || v1 > math.MaxUint64 {
				t.Fatalf("valid decode not canonical on % x", buf)
			}
		}
	}
}
