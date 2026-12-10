package main

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"bitmapfont"
	"bitmapfont/internal/corpus"
)

func checkCrossGlyph(font *bitmapfont.Font, defs []bitmapfont.GlyphDef) CrossStats {
	stats := CrossStats{Pass: true}
	for i := range defs {
		glyph, err := font.Glyph(defs[i].Index)
		if err != nil {
			stats.Violations++
			continue
		}
		bits := glyph.Bitmap()
		if len(bits) != glyph.RowBytes()*glyph.Height() {
			stats.Violations++
		}
		mask := padMask(uint16(glyph.Width()))
		for y := 0; y < glyph.Height(); y++ {
			row, ok := glyph.Row(y)
			stats.RowsChecked++
			if !ok || (mask != 0 && row[len(row)-1]&mask != 0) {
				stats.Violations++
			}
		}
		stats.GlyphsChecked++
	}

	fixtureDefs := crossFixtureDefs()
	fixture, err := bitmapfont.Encode(fixtureDefs)
	if err != nil {
		stats.Violations++
		stats.Pass = false
		return stats
	}
	offsets, err := fixtureRecordOffsets(fixture)
	if err != nil || len(offsets) != len(fixtureDefs) {
		stats.Violations++
		stats.Pass = false
		return stats
	}

	clone := func() []byte { return append([]byte(nil), fixture...) }
	payload0 := offsets[0] + 12
	stride0 := int(binary.BigEndian.Uint16(fixture[offsets[0]+8 : offsets[0]+10]))

	stats.MalformedProbes++
	if mask := padMask(fixtureDefs[0].Width); mask != 0 {
		mutated := clone()
		mutated[payload0+stride0-1] |= mask
		if _, err := bitmapfont.Parse(mutated); err == nil {
			stats.Violations++
		}
	} else {
		stats.Violations++
	}

	stats.MalformedProbes++
	{
		mutated := clone()
		binary.BigEndian.PutUint16(mutated[offsets[1]+8:offsets[1]+10], 2)
		if _, err := bitmapfont.Parse(mutated); err == nil {
			stats.Violations++
		}
	}
	stats.MalformedProbes++
	{
		mutated := clone()
		binary.BigEndian.PutUint32(mutated[offsets[2]:offsets[2]+4], fixtureDefs[1].Index)
		if _, err := bitmapfont.Parse(mutated); err == nil {
			stats.Violations++
		}
	}
	stats.MalformedProbes++
	{
		mutated := append(append([]byte(nil), fixture[:offsets[1]-1]...), fixture[offsets[1]:]...)
		if _, err := bitmapfont.Parse(mutated); err == nil {
			stats.Violations++
		}
	}
	stats.MalformedProbes++
	{
		mutated := clone()
		ins := append([]byte{0}, mutated[offsets[1]:]...)
		mutated = append(mutated[:offsets[1]], ins...)
		if _, err := bitmapfont.Parse(mutated); err == nil {
			stats.Violations++
		}
	}
	stats.MalformedProbes++
	{
		mutated := clone()
		binary.BigEndian.PutUint16(mutated[offsets[1]+4:offsets[1]+6], 9)
		if _, err := bitmapfont.Parse(mutated); err == nil {
			stats.Violations++
		}
	}
	stats.MalformedProbes++
	{
		mutated := clone()
		if _, err := bitmapfont.Parse(mutated[:len(mutated)-1]); err == nil {
			stats.Violations++
		}
	}

	stats.MalformedProbes++
	{
		mutated := clone()
		mutated[payload0] ^= 0x80
		parsed, err := bitmapfont.Parse(mutated)
		if err != nil {
			stats.Violations++
		} else if !crossIsolationHolds(parsed, fixtureDefs, payload0-(offsets[0]+12), 0x80) {
			stats.Violations++
		}
	}

	if stats.Violations != 0 {
		stats.Pass = false
	}
	return stats
}

func crossIsolationHolds(font *bitmapfont.Font, defs []bitmapfont.GlyphDef, changedByte int, mask byte) bool {
	for i := range defs {
		glyph, err := font.Glyph(defs[i].Index)
		if err != nil {
			return false
		}
		want := corpus.CanonicalBits(defs[i])
		if i == 0 {
			want[changedByte] ^= mask
		}
		if !bytes.Equal(glyph.Bitmap(), want) {
			return false
		}
	}
	return true
}

func crossFixtureDefs() []bitmapfont.GlyphDef {
	return []bitmapfont.GlyphDef{
		{Index: 10, Width: 3, Height: 3, Bits: []byte{0xa0, 0xc0, 0xe0}},
		{Index: 20, Width: 7, Height: 2, Bits: []byte{0xaa, 0x54}},
		{Index: 30, Width: 9, Height: 4, Bits: []byte{0x80, 0x00, 0x40, 0x80, 0x20, 0x00, 0x10, 0x80}},
	}
}

func fixtureRecordOffsets(data []byte) ([]int, error) {
	if len(data) < 12 {
		return nil, fmt.Errorf("short fixture")
	}
	count := int(binary.BigEndian.Uint32(data[8:12]))
	offsets := make([]int, 0, count)
	off := 12
	for i := 0; i < count; i++ {
		if len(data)-off < 12 {
			return nil, fmt.Errorf("short record %d", i)
		}
		offsets = append(offsets, off)
		stride := int(binary.BigEndian.Uint16(data[off+8 : off+10]))
		height := int(binary.BigEndian.Uint16(data[off+6 : off+8]))
		off += 12 + stride*height
	}
	if off != len(data) {
		return nil, fmt.Errorf("fixture length mismatch")
	}
	return offsets, nil
}

func padMask(width uint16) byte {
	used := width & 7
	if used == 0 {
		return 0
	}
	return byte((1 << (8 - used)) - 1)
}
