package main

import (
	"testing"

	"bitmapfont"
)

func TestCrossGlyphFixtureIsCleanAndIsolated(t *testing.T) {
	defs := crossFixtureDefs()
	data, err := bitmapfont.Encode(defs)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	font, err := bitmapfont.Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	stats := checkCrossGlyph(font, defs)
	if stats.Violations != 0 || !stats.Pass {
		t.Fatalf("cross checks failed: %+v", stats)
	}
	if stats.GlyphsChecked != len(defs) || stats.MalformedProbes != 8 {
		t.Fatalf("unexpected check coverage: %+v", stats)
	}
}
