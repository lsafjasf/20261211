package main

import (
	"math/rand"

	"leb128strict/leb128"
)

// Sample is one mutation: its raw varint bytes and the expected strict status.
type Sample struct {
	buf      []byte
	expected int
}

const samplesPerFamily = 25000

// generateSamples streams the four mutation families (25k each) into emit.
// A fixed seed makes the whole corpus deterministic across runs.
func generateSamples(emit func(Sample)) {
	rng := rand.New(rand.NewSource(20261211))

	// Family 1: canonical control group. Every encoding must decode valid and
	// round-trip to the exact source value.
	for i := 0; i < samplesPerFamily; i++ {
		value := rng.Uint64()
		if i&7 == 0 {
			value &= 1<<63 - 1 // bias toward short encodings
		}
		emit(Sample{leb128.EncodeUvarint(value), leb128.StatusValid})
	}

	// Family 2: non-canonical redundancy. A terminated extra zero group (or a
	// redundant terminator on zero) is present, so the last payload is zero.
	for i := 0; i < samplesPerFamily; i++ {
		value := rng.Uint64() & (1<<63 - 1)
		if i&3 == 0 {
			value = rng.Uint64() % (1 << 14) // include zero and tiny values
		}
		buf := redundantEncoding(value)
		emit(Sample{buf, leb128.StatusNonCanonical})
	}

	// Family 3: overflow bound. Ten bytes that cannot represent a uint64.
	for i := 0; i < samplesPerFamily; i++ {
		var buf []byte
		switch i % 3 {
		case 0: // ten continuation bytes: no terminator inside the bound
			buf = repeatByte(0x80, 10)
		case 1: // terminator present but payload exceeds the single 64th bit
			buf = append(repeatByte(0x80, 9), byte(2+rng.Intn(126)))
		default: // longer-than-bound redundant encoding
			buf = append(repeatByte(0x80, 10), 0x00)
		}
		emit(Sample{buf, leb128.StatusOverflow})
	}

	// Family 4: truncation. The buffer ends while the continuation bit is set.
	for i := 0; i < samplesPerFamily; i++ {
		length := 1 + rng.Intn(9) // 1..9 bytes, every one with continuation set
		buf := make([]byte, length)
		for j := range buf {
			buf[j] = 0x80 | byte(rng.Intn(128))
		}
		emit(Sample{buf, leb128.StatusTruncated})
	}
}

func repeatByte(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

// redundantEncoding returns value's encoding followed by one extra zero
// payload group (0x80, 0x00). The original terminator must flip its
// continuation bit so the added group belongs to the same sequence.
func redundantEncoding(value uint64) []byte {
	buf := make([]byte, 0, leb128.EncodedLen(value)+2)
	buf = leb128.AppendUvarint(buf, value)
	buf[len(buf)-1] |= 0x80
	buf = append(buf, 0x00)
	return buf
}
