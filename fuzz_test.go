package bitmapfont

import "testing"

func FuzzParse(f *testing.F) {
	valid := mustSeedFont()
	f.Add(valid)
	f.Add([]byte(Magic))
	f.Add([]byte{})
	f.Add([]byte("BGF\x01\x00\x00\x00\x00\x01"))
	f.Fuzz(func(t *testing.T, data []byte) {
		font, err := Parse(data)
		if err != nil {
			requireClassified(t, err)
			return
		}
		for i := 0; i < font.GlyphCount(); i++ {
			glyph, err := font.Ordinal(i)
			if err != nil {
				t.Fatalf("Ordinal(%d): %v", i, err)
			}
			_ = glyph.Bitmap()
			for y := 0; y < glyph.Height(); y++ {
				_, _ = glyph.Row(y)
			}
			_ = glyph.Bit(glyph.Width(), glyph.Height())
		}
	})
}

func mustSeedFont() []byte {
	defs := sampleDefs()
	data, err := Encode(defs)
	if err != nil {
		panic(err)
	}
	return data
}

func requireClassified(t *testing.T, err error) {
	t.Helper()
	var classified *Error
	if !asError(err, &classified) {
		t.Fatalf("Parse returned non-classified error: %T %v", err, err)
	}
}

func asError(err error, target **Error) bool {
	for err != nil {
		if e, ok := err.(*Error); ok {
			*target = e
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
