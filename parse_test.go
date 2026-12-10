package bitmapfont

import (
	"bytes"
	"errors"
	"math"
	"math/rand"
	"testing"
)

func sampleDefs() []GlyphDef {
	widths := []uint16{1, 3, 7, 8, 9, 15, 16, 17, 31, 33, 64, 65}
	defs := make([]GlyphDef, 0, len(widths))
	rng := rand.New(rand.NewSource(7))
	for i, width := range widths {
		height := uint16(1 + i%9)
		stride := strideFor(width)
		bits := make([]byte, int(stride)*int(height))
		for j := range bits {
			bits[j] = byte(rng.Intn(256))
		}
		defs = append(defs, GlyphDef{
			Index: uint32(0x100 + i*5), Width: width, Height: height, Bits: bits,
		})
	}
	return defs
}

func mustEncode(t *testing.T, defs []GlyphDef) []byte {
	t.Helper()
	data, err := Encode(defs)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return data
}

func recordOffsets(t *testing.T, data []byte) []int {
	t.Helper()
	count := int(be32(data[glyphCountOff:headerLen]))
	offs := make([]int, 0, count)
	off := headerLen
	for i := 0; i < count; i++ {
		if len(data)-off < recordLen {
			t.Fatalf("record %d is truncated", i)
		}
		offs = append(offs, off)
		stride := be16(data[off+8 : off+10])
		height := be16(data[off+6 : off+8])
		off += recordLen + int(stride)*int(height)
	}
	return offs
}

func requireCode(t *testing.T, err error, want Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q, got nil", want)
	}
	var classified *Error
	if !errors.As(err, &classified) {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	if classified.Code != want {
		t.Fatalf("got code %q, want %q (%v)", classified.Code, want, err)
	}
}

func TestRoundTripRestoresAllBits(t *testing.T) {
	defs := sampleDefs()
	data := mustEncode(t, defs)
	font, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if font.GlyphCount() != len(defs) {
		t.Fatalf("glyph count = %d, want %d", font.GlyphCount(), len(defs))
	}
	for i := range defs {
		def := defs[i]
		glyph, err := font.Glyph(def.Index)
		if err != nil {
			t.Fatalf("Glyph(%d): %v", def.Index, err)
		}
		if glyph.Width() != int(def.Width) || glyph.Height() != int(def.Height) {
			t.Fatalf("glyph %d metrics = %dx%d", def.Index, glyph.Width(), glyph.Height())
		}
		want := CorpusCanonicalBits(def)
		got := glyph.Bitmap()
		if !bytes.Equal(got, want) {
			t.Fatalf("glyph %d bitmap differs", def.Index)
		}
		for y := 0; y < int(def.Height); y++ {
			row, ok := glyph.Row(y)
			if !ok {
				t.Fatalf("glyph %d row %d missing", def.Index, y)
			}
			if mask := paddingMask(def.Width); mask != 0 && row[len(row)-1]&mask != 0 {
				t.Fatalf("glyph %d row %d has non-zero padding", def.Index, y)
			}
			for x := 0; x < int(def.Width); x++ {
				packed := want[y*int(strideFor(def.Width))+x/8]
				wantBit := packed&(0x80>>uint(x&7)) != 0
				if gotBit := glyph.Bit(x, y); gotBit != wantBit {
					t.Fatalf("glyph %d pixel (%d,%d) = %v, want %v", def.Index, x, y, gotBit, wantBit)
				}
			}
		}
	}
}

func CorpusCanonicalBits(def GlyphDef) []byte {
	out := make([]byte, len(def.Bits))
	copy(out, def.Bits)
	mask := paddingMask(def.Width)
	if mask == 0 {
		return out
	}
	stride := int(strideFor(def.Width))
	for y := 0; y < int(def.Height); y++ {
		out[(y+1)*stride-1] &= ^mask
	}
	return out
}

func TestInvalidIndexesAreRejected(t *testing.T) {
	defs := sampleDefs()
	font, err := Parse(mustEncode(t, defs))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	probes := []uint32{0, defs[0].Index - 1, defs[0].Index + 1, defs[len(defs)-1].Index + 1, math.MaxUint32}
	for i := 0; i+1 < len(defs); i++ {
		for v := defs[i].Index + 1; v < defs[i+1].Index; v++ {
			probes = append(probes, v)
		}
	}
	for _, index := range probes {
		if font.HasIndex(index) {
			t.Fatalf("HasIndex(%d) = true", index)
		}
		if _, err := font.Glyph(index); !errors.Is(err, ErrInvalidIndex) {
			t.Fatalf("Glyph(%d) error = %v, want ErrInvalidIndex", index, err)
		}
	}
	if _, err := font.Ordinal(-1); !errors.Is(err, ErrInvalidIndex) {
		t.Fatalf("Ordinal(-1) error = %v", err)
	}
	if _, err := font.Ordinal(len(defs)); !errors.Is(err, ErrInvalidIndex) {
		t.Fatalf("Ordinal(end) error = %v", err)
	}
	for i := range defs {
		glyph, err := font.Ordinal(i)
		if err != nil || glyph.Index() != defs[i].Index {
			t.Fatalf("Ordinal(%d) = %v, %v", i, glyph, err)
		}
	}
}

func TestPaddingBitIsRejected(t *testing.T) {
	defs := []GlyphDef{{
		Index: 42, Width: 3, Height: 2,
		Bits: []byte{0xa0, 0xc0},
	}}
	data := mustEncode(t, defs)
	offs := recordOffsets(t, data)
	payload := offs[0] + recordLen
	data[payload] |= 0x01
	requireCode(t, parseErr(t, data), CodePadNonZero)

	data = mustEncode(t, defs)
	data[payload+int(strideFor(3))] |= 0x10
	requireCode(t, parseErr(t, data), CodePadNonZero)
}

func TestRowWidthMismatchIsRejected(t *testing.T) {
	defs := []GlyphDef{{
		Index: 1, Width: 9, Height: 2,
		Bits: []byte{0, 0, 0, 0},
	}}
	data := mustEncode(t, defs)
	offs := recordOffsets(t, data)
	put16(data[offs[0]+8:offs[0]+10], 1)
	requireCode(t, parseErr(t, data), CodeRowMismatch)
}

func parseErr(t *testing.T, data []byte) error {
	t.Helper()
	_, err := Parse(data)
	return err
}

func TestStructuralFailures(t *testing.T) {
	defs := []GlyphDef{
		{Index: 1, Width: 8, Height: 2, Bits: []byte{0xaa, 0x55}},
		{Index: 3, Width: 9, Height: 1, Bits: []byte{0x80, 0x00}},
	}
	valid := mustEncode(t, defs)
	offs := recordOffsets(t, valid)

	cases := []struct {
		name string
		code Code
		make func() []byte
	}{
		{"bad magic", CodeBadMagic, func() []byte {
			b := append([]byte(nil), valid...)
			b[0] = 'X'
			return b
		}},
		{"bad flags", CodeBadFlags, func() []byte {
			b := append([]byte(nil), valid...)
			b[4] = 1
			return b
		}},
		{"bad header reserved", CodeBadReserved, func() []byte {
			b := append([]byte(nil), valid...)
			b[7] = 1
			return b
		}},
		{"truncated header", CodeTruncated, func() []byte { return valid[:8] }},
		{"truncated record", CodeTruncated, func() []byte { return valid[:headerLen+4] }},
		{"truncated bitmap", CodeTruncated, func() []byte { return valid[:len(valid)-1] }},
		{"trailing byte", CodeTrailingBytes, func() []byte {
			return append(append([]byte(nil), valid...), 0)
		}},
		{"zero width", CodeBadWidth, func() []byte {
			b := append([]byte(nil), valid...)
			put16(b[offs[0]+4:offs[0]+6], 0)
			return b
		}},
		{"width over limit", CodeBadWidth, func() []byte {
			b := append([]byte(nil), valid...)
			put16(b[offs[0]+4:offs[0]+6], 20_000)
			return b
		}},
		{"zero height", CodeBadHeight, func() []byte {
			b := append([]byte(nil), valid...)
			put16(b[offs[0]+6:offs[0]+8], 0)
			return b
		}},
		{"height over limit", CodeBadHeight, func() []byte {
			b := append([]byte(nil), valid...)
			put16(b[offs[0]+6:offs[0]+8], 20_000)
			return b
		}},
		{"record reserved", CodeBadReserved, func() []byte {
			b := append([]byte(nil), valid...)
			put16(b[offs[0]+10:offs[0]+12], 1)
			return b
		}},
		{"duplicate index", CodeIndexOrder, func() []byte {
			b := append([]byte(nil), valid...)
			put32(b[offs[1]:offs[1]+4], defs[0].Index)
			return b
		}},
		{"descending index", CodeIndexOrder, func() []byte {
			b := append([]byte(nil), valid...)
			put32(b[offs[0]:offs[0]+4], 4)
			return b
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireCode(t, parseErr(t, tc.make()), tc.code)
		})
	}
}

func TestCountBudgets(t *testing.T) {
	header := make([]byte, headerLen)
	copy(header[:4], Magic)
	put32(header[glyphCountOff:headerLen], 1_000_001)
	requireCode(t, parseErr(t, header), CodeGlyphLimit)

	header = make([]byte, headerLen)
	copy(header[:4], Magic)
	put32(header[glyphCountOff:headerLen], 1_100_000)
	limits := DefaultLimits()
	limits.MaxGlyphs = 2_000_000
	_, err := ParseWithLimits(header, limits)
	requireCode(t, err, CodeMemoryLimit)

	limits = DefaultLimits()
	limits.MaxGlyphs = 2
	defs := []GlyphDef{
		{Index: 1, Width: 1, Height: 1, Bits: []byte{0x80}},
		{Index: 2, Width: 1, Height: 1, Bits: []byte{0x80}},
		{Index: 3, Width: 1, Height: 1, Bits: []byte{0x80}},
	}
	data := mustEncode(t, defs)
	if _, err := ParseWithLimits(data, limits); err == nil {
		t.Fatal("ParseWithLimits accepted three glyphs with MaxGlyphs=2")
	}
	limits = DefaultLimits()
	limits.MaxWidth = 1
	if _, err := ParseWithLimits(mustEncode(t, []GlyphDef{
		{Index: 1, Width: 2, Height: 1, Bits: []byte{0x00}},
	}), limits); err == nil {
		t.Fatal("ParseWithLimits accepted width above limit")
	}
	limits = DefaultLimits()
	limits.MaxInputBytes = 16
	if _, err := ParseWithLimits(data, limits); err == nil {
		t.Fatal("ParseWithLimits accepted input above limit")
	}
}

func TestLimitsValidation(t *testing.T) {
	bad := []Limits{
		{},
		{MaxInputBytes: 1, MaxMemoryBytes: 2, MaxGlyphs: 1, MaxWidth: 1, MaxHeight: 1},
		{MaxInputBytes: 2 << 20, MaxMemoryBytes: 1 << 20, MaxGlyphs: 1, MaxWidth: 1, MaxHeight: 1},
		{MaxInputBytes: 1, MaxMemoryBytes: 65 << 20, MaxGlyphs: 1, MaxWidth: 1, MaxHeight: 1},
	}
	for i, limits := range bad {
		if _, err := ParseWithLimits(nil, limits); err == nil {
			t.Fatalf("bad limits %d accepted", i)
		}
	}
}

func TestZeroGlyphFont(t *testing.T) {
	header := make([]byte, headerLen)
	copy(header[:4], Magic)
	font, err := Parse(header)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if font.GlyphCount() != 0 {
		t.Fatalf("glyph count = %d", font.GlyphCount())
	}
	if _, err := font.Glyph(0); !errors.Is(err, ErrInvalidIndex) {
		t.Fatalf("Glyph(0) error = %v", err)
	}
	requireCode(t, parseErr(t, append(header, 1)), CodeTrailingBytes)
}

func TestEncodeRejectsInconsistentInputs(t *testing.T) {
	cases := []struct {
		name string
		defs []GlyphDef
	}{
		{"descending", []GlyphDef{
			{Index: 2, Width: 1, Height: 1, Bits: []byte{0}},
			{Index: 1, Width: 1, Height: 1, Bits: []byte{0}},
		}},
		{"zero width", []GlyphDef{{Index: 1, Width: 0, Height: 1, Bits: nil}}},
		{"zero height", []GlyphDef{{Index: 1, Width: 1, Height: 0, Bits: nil}}},
		{"bitmap length", []GlyphDef{{Index: 1, Width: 9, Height: 1, Bits: []byte{0}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Encode(tc.defs); err == nil {
				t.Fatal("Encode accepted inconsistent input")
			}
		})
	}
}

func TestEncodeClearsPadding(t *testing.T) {
	defs := []GlyphDef{{Index: 9, Width: 1, Height: 2, Bits: []byte{0xff, 0xff}}}
	font, err := Parse(mustEncode(t, defs))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	glyph, err := font.Glyph(9)
	if err != nil {
		t.Fatalf("Glyph: %v", err)
	}
	if got := glyph.Bitmap(); !bytes.Equal(got, []byte{0x80, 0x80}) {
		t.Fatalf("bitmap = % x, want 80 80", got)
	}
}

func TestMaxIndexAndOutOfRangeAccess(t *testing.T) {
	defs := []GlyphDef{
		{Index: math.MaxUint32, Width: 3, Height: 2, Bits: []byte{0, 0}},
	}
	font, err := Parse(mustEncode(t, defs))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	glyph, err := font.Glyph(math.MaxUint32)
	if err != nil {
		t.Fatalf("Glyph(max): %v", err)
	}
	if glyph.Bit(-1, 0) || glyph.Bit(3, 0) || glyph.Bit(0, -1) || glyph.Bit(0, 2) {
		t.Fatal("out-of-range Bit returned true")
	}
	if _, ok := glyph.Row(-1); ok {
		t.Fatal("out-of-range Row succeeded")
	}
	if glyph.Bitmap() == nil {
		t.Fatal("valid glyph returned nil bitmap")
	}
}
