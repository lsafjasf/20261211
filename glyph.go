package bitmapfont

import "sort"

// Glyph is one validated indexed bitmap. Its bitmap is a read-only view into
// the byte slice passed to Parse; callers must not modify that input while the
// Font is in use.
type Glyph struct {
	index  uint32
	width  uint16
	height uint16
	stride uint16
	_      uint16
	bitmap []byte
}

// Index reports the glyph's stable index (for example a character code).
func (g *Glyph) Index() uint32 {
	if g == nil {
		return 0
	}
	return g.index
}

// Width reports the meaningful width in pixels.
func (g *Glyph) Width() int {
	if g == nil {
		return 0
	}
	return int(g.width)
}

// Height reports the number of rows.
func (g *Glyph) Height() int {
	if g == nil {
		return 0
	}
	return int(g.height)
}

// RowBytes reports the canonical number of bytes in a packed row, ceil(width/8).
func (g *Glyph) RowBytes() int {
	if g == nil {
		return 0
	}
	return int(g.stride)
}

// Bit reports pixel (x,y), with x growing left to right and y top to bottom.
// Out-of-range coordinates return false and never panic.
func (g *Glyph) Bit(x, y int) bool {
	if g == nil || x < 0 || y < 0 || x >= int(g.width) || y >= int(g.height) {
		return false
	}
	b := g.bitmap[y*int(g.stride)+x/8]
	return b&(0x80>>uint(x&7)) != 0
}

// Row returns a read-only view of one packed row. The final byte's padding bits
// are guaranteed to be zero. The boolean is false for out-of-range rows.
func (g *Glyph) Row(y int) ([]byte, bool) {
	if g == nil || y < 0 || y >= int(g.height) {
		return nil, false
	}
	off := y * int(g.stride)
	return g.bitmap[off : off+int(g.stride)], true
}

// Bitmap returns an independent copy of the packed bitmap. Padding bits are
// zero; rows are ceil(width/8) bytes.
func (g *Glyph) Bitmap() []byte {
	if g == nil {
		return nil
	}
	out := make([]byte, len(g.bitmap))
	copy(out, g.bitmap)
	return out
}

// Font is a validated, sorted set of indexed glyphs.
type Font struct {
	glyphs []Glyph
}

// GlyphCount reports the number of glyphs in the font.
func (f *Font) GlyphCount() int {
	if f == nil {
		return 0
	}
	return len(f.glyphs)
}

// Glyph looks up index in O(log n). Every absent or out-of-range index returns
// an error matching ErrInvalidIndex.
func (f *Font) Glyph(index uint32) (*Glyph, error) {
	if f == nil {
		return nil, &IndexError{Index: index}
	}
	i := sort.Search(len(f.glyphs), func(i int) bool {
		return f.glyphs[i].index >= index
	})
	if i < len(f.glyphs) && f.glyphs[i].index == index {
		return &f.glyphs[i], nil
	}
	return nil, &IndexError{Index: index}
}

// Ordinal returns the glyph at its sorted position. It is useful for dense
// scans; application lookups should use Glyph with the real glyph index.
func (f *Font) Ordinal(i int) (*Glyph, error) {
	if f == nil || i < 0 || i >= len(f.glyphs) {
		index := uint32(0)
		if i >= 0 && i < 1<<32 {
			index = uint32(i)
		}
		return nil, &IndexError{Index: index}
	}
	return &f.glyphs[i], nil
}

// HasIndex reports whether index is present without constructing an error.
func (f *Font) HasIndex(index uint32) bool {
	if f == nil {
		return false
	}
	i := sort.Search(len(f.glyphs), func(i int) bool {
		return f.glyphs[i].index >= index
	})
	return i < len(f.glyphs) && f.glyphs[i].index == index
}

// Indexes returns a copy of the sorted glyph indices.
func (f *Font) Indexes() []uint32 {
	if f == nil {
		return nil
	}
	out := make([]uint32, len(f.glyphs))
	for i := range f.glyphs {
		out[i] = f.glyphs[i].index
	}
	return out
}
