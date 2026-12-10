// Package corpus builds deterministic legal fonts and checksum helpers shared
// by tests and the acceptance command.
package corpus

import (
	"math/rand"

	"bitmapfont"
)

// Options controls a deterministic font generator.
type Options struct {
	Seed        int64
	TargetBytes int
	MaxGlyphs   int
	MinWidth    int
	MaxWidth    int
	MinHeight   int
	MaxHeight   int
	FirstIndex  uint32
	IndexStep   int
}

// DefaultOptions produce a mixed-width font large enough for load and
// throughput measurements without duplicating the complete input.
func DefaultOptions() Options {
	return Options{
		Seed:        0x5eed,
		TargetBytes: 12 << 20,
		MaxGlyphs:   250_000,
		MinWidth:    8,
		MaxWidth:    96,
		MinHeight:   8,
		MaxHeight:   32,
		FirstIndex:  0x20,
		IndexStep:   3,
	}
}

func (o *Options) normalize() {
	if o.Seed == 0 {
		o.Seed = 1
	}
	if o.TargetBytes <= 0 {
		o.TargetBytes = 1 << 20
	}
	if o.MaxGlyphs <= 0 {
		o.MaxGlyphs = 10_000
	}
	if o.MinWidth <= 0 {
		o.MinWidth = 1
	}
	if o.MaxWidth < o.MinWidth {
		o.MaxWidth = o.MinWidth
	}
	if o.MaxWidth > 16_384 {
		o.MaxWidth = 16_384
	}
	if o.MinHeight <= 0 {
		o.MinHeight = 1
	}
	if o.MaxHeight < o.MinHeight {
		o.MaxHeight = o.MinHeight
	}
	if o.MaxHeight > 16_384 {
		o.MaxHeight = 16_384
	}
	if o.IndexStep <= 0 {
		o.IndexStep = 1
	}
}

// Generate returns glyphs in strictly increasing index order. Random padding
// bits may be non-zero; Encode canonicalizes them to zero.
func Generate(opts Options) []bitmapfont.GlyphDef {
	opts.normalize()
	rng := rand.New(rand.NewSource(opts.Seed))
	defs := make([]bitmapfont.GlyphDef, 0, opts.MaxGlyphs)
	index := opts.FirstIndex
	used := 12
	widthSpan := opts.MaxWidth - opts.MinWidth + 1
	heightSpan := opts.MaxHeight - opts.MinHeight + 1
	for len(defs) < opts.MaxGlyphs {
		width := uint16(opts.MinWidth + rng.Intn(widthSpan))
		height := uint16(opts.MinHeight + rng.Intn(heightSpan))
		stride := (int(width) + 7) / 8
		size := stride * int(height)
		if used+12+size > opts.TargetBytes {
			break
		}
		bits := make([]byte, size)
		for i := range bits {
			bits[i] = byte(rng.Intn(256))
		}
		defs = append(defs, bitmapfont.GlyphDef{
			Index: index, Width: width, Height: height, Bits: bits,
		})
		used += 12 + size
		index += uint32(opts.IndexStep + rng.Intn(opts.IndexStep))
	}
	return defs
}

// CanonicalBits returns a copy with padding bits cleared exactly as Encode
// writes them.
func CanonicalBits(def bitmapfont.GlyphDef) []byte {
	out := make([]byte, len(def.Bits))
	copy(out, def.Bits)
	used := def.Width & 7
	if used == 0 {
		return out
	}
	mask := byte((1 << (8 - used)) - 1)
	stride := (int(def.Width) + 7) / 8
	for y := 0; y < int(def.Height); y++ {
		out[(y+1)*stride-1] &= ^mask
	}
	return out
}

// EncodedBytes reports the exact canonical size of the generated definitions.
func EncodedBytes(defs []bitmapfont.GlyphDef) int {
	total := 12
	for i := range defs {
		total += 12 + ((int(defs[i].Width)+7)/8)*int(defs[i].Height)
	}
	return total
}
