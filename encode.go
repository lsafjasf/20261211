package bitmapfont

import "fmt"

// GlyphDef is one canonical glyph input. Bits is a packed MSB-first bitmap with
// exactly ceil(Width/8)*Height bytes. Encode retains meaningful pixels and
// clears any non-zero padding bits supplied by the caller.
type GlyphDef struct {
	Index  uint32
	Width  uint16
	Height uint16
	Bits   []byte
}

// Encode writes a canonical font. Definitions must already be ordered by
// strictly increasing index; Encode never reorders glyph data implicitly.
func Encode(defs []GlyphDef) ([]byte, error) {
	return EncodeWithLimits(defs, DefaultLimits())
}

// EncodeWithLimits validates all dimensions before sizing the output buffer.
func EncodeWithLimits(defs []GlyphDef, limits Limits) ([]byte, error) {
	if err := limits.validate(); err != nil {
		return nil, err
	}
	if uint64(len(defs)) > limits.MaxGlyphs {
		return nil, &Error{
			Code: CodeGlyphLimit, Offset: -1,
			Detail: "glyph count exceeds budget",
		}
	}

	total := uint64(headerLen)
	previous := uint32(0)
	for i := range defs {
		def := &defs[i]
		if i > 0 && def.Index <= previous {
			return nil, &Error{
				Code: CodeIndexOrder, Offset: -1, Glyph: def.Index,
				Detail: "indices must be strictly increasing and unique",
			}
		}
		if def.Width == 0 || def.Width > limits.MaxWidth {
			return nil, &Error{
				Code: CodeBadWidth, Offset: -1, Glyph: def.Index, Width: def.Width,
			}
		}
		if def.Height == 0 || def.Height > limits.MaxHeight {
			return nil, &Error{
				Code: CodeBadHeight, Offset: -1, Glyph: def.Index, Height: def.Height,
			}
		}
		stride := strideFor(def.Width)
		want := int(stride) * int(def.Height)
		if len(def.Bits) != want {
			return nil, &Error{
				Code: CodeTruncated, Offset: -1, Glyph: def.Index,
				Width: def.Width, Height: def.Height, Stride: stride,
				Detail: fmt.Sprintf("bitmap has %d bytes, want %d", len(def.Bits), want),
			}
		}
		record := uint64(recordLen) + uint64(stride)*uint64(def.Height)
		if record > limits.MaxInputBytes-total {
			return nil, &Error{
				Code: CodeInputLimit, Offset: -1, Glyph: def.Index,
				Detail: "encoded font exceeds input budget",
			}
		}
		total += record
		previous = def.Index
	}
	if total > limits.MaxInputBytes ||
		(uint64(len(defs))*glyphCost > limits.MaxMemoryBytes-total) {
		return nil, &Error{
			Code: CodeMemoryLimit, Offset: -1,
			Detail: "encoded font plus metadata exceeds memory budget",
		}
	}

	out := make([]byte, int(total))
	copy(out[:4], Magic)
	put32(out[glyphCountOff:headerLen], uint32(len(defs)))
	off := headerLen
	for i := range defs {
		def := &defs[i]
		stride := strideFor(def.Width)
		size := int(stride) * int(def.Height)
		put32(out[off:off+4], def.Index)
		put16(out[off+4:off+6], def.Width)
		put16(out[off+6:off+8], def.Height)
		put16(out[off+8:off+10], stride)
		// out[off+10:off+12] is zero: reserved.
		off += recordLen
		copy(out[off:off+size], def.Bits)
		mask := paddingMask(def.Width)
		if mask != 0 {
			for y := 0; y < int(def.Height); y++ {
				out[off+(y+1)*int(stride)-1] &= ^mask
			}
		}
		off += size
	}
	return out, nil
}
