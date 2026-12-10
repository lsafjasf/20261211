// Package baseline implements the pre-validation loader used only as a
// throughput reference. It assumes a well-formed header, does not check index
// order, stride consistency, or padding bits, and materializes each bitmap.
package baseline

import (
	"encoding/binary"
	"fmt"
)

const (
	headerLen = 12
	recordLen = 12
	maxGlyphs = 1_000_000
)

type Glyph struct {
	Index  uint32
	Width  uint16
	Height uint16
	Stride uint16
	Bits   []byte
}

type Font struct {
	Glyphs []Glyph
}

// Parse is the legacy boundary-only path. It deliberately omits the new
// consistency checks so callers can compare compatible work.
func Parse(data []byte) (*Font, error) {
	if len(data) < headerLen {
		return nil, fmt.Errorf("baseline: truncated header")
	}
	if data[0] != 'B' || data[1] != 'G' || data[2] != 'F' || data[3] != 1 {
		return nil, fmt.Errorf("baseline: bad magic")
	}
	if data[4] != 0 {
		return nil, fmt.Errorf("baseline: bad flags")
	}
	count := uint64(binary.BigEndian.Uint32(data[8:12]))
	if count > maxGlyphs {
		return nil, fmt.Errorf("baseline: glyph count too large")
	}
	font := &Font{Glyphs: make([]Glyph, int(count))}
	off := headerLen
	for i := uint64(0); i < count; i++ {
		if len(data)-off < recordLen {
			return nil, fmt.Errorf("baseline: truncated record %d", i)
		}
		index := binary.BigEndian.Uint32(data[off : off+4])
		width := binary.BigEndian.Uint16(data[off+4 : off+6])
		height := binary.BigEndian.Uint16(data[off+6 : off+8])
		stride := binary.BigEndian.Uint16(data[off+8 : off+10])
		off += recordLen

		size := uint64(stride) * uint64(height)
		if size > uint64(len(data)-off) {
			return nil, fmt.Errorf("baseline: truncated bitmap %d", i)
		}
		bits := make([]byte, int(size))
		copy(bits, data[off:off+int(size)])
		font.Glyphs[i] = Glyph{
			Index: index, Width: width, Height: height, Stride: stride, Bits: bits,
		}
		off += int(size)
	}
	if off != len(data) {
		return nil, fmt.Errorf("baseline: trailing bytes")
	}
	return font, nil
}
