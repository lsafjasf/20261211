package bitmapfont

import (
	"math/rand"
	"testing"

	"bitmapfont/internal/baseline"
)

func benchmarkFont(target int) []byte {
	opts := struct {
		seed       int64
		target     int
		maxGlyphs  int
		minWidth   int
		maxWidth   int
		firstIndex uint32
		indexStep  int
	}{0x51, target, 100_000, 8, 96, 0x20, 3}
	rng := rand.New(rand.NewSource(opts.seed))
	defs := make([]GlyphDef, 0, 4096)
	used, index := headerLen, opts.firstIndex
	for len(defs) < opts.maxGlyphs {
		width := uint16(opts.minWidth + rng.Intn(opts.maxWidth-opts.minWidth+1))
		height := uint16(8 + rng.Intn(25))
		stride := strideFor(width)
		size := int(stride) * int(height)
		if used+recordLen+size > target {
			break
		}
		bits := make([]byte, size)
		for i := range bits {
			bits[i] = byte(rng.Intn(256))
		}
		defs = append(defs, GlyphDef{Index: index, Width: width, Height: height, Bits: bits})
		used += recordLen + size
		index += uint32(opts.indexStep + rng.Intn(opts.indexStep))
	}
	data, err := Encode(defs)
	if err != nil {
		panic(err)
	}
	return data
}

func BenchmarkParse(b *testing.B) {
	data := benchmarkFont(2 << 20)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Parse(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBaselineParse(b *testing.B) {
	data := benchmarkFont(2 << 20)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := baseline.Parse(data); err != nil {
			b.Fatal(err)
		}
	}
}
