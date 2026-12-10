// Package bitmapfont loads and validates indexed one-bit-per-pixel bitmap
// glyph tables.
//
// The wire format is canonical and self-delimiting:
//
//	magic  "BGF\x01"
//	flags  u8, must be zero (MSB-first bits, one bit per pixel)
//	res       3 bytes, must be zero
//	count  u32be number of glyph records
//	glyph  index:u32be width:u16be height:u16be stride:u16be res:u16be bitmap
//
// stride must be exactly ceil(width/8), record indices must be strictly
// increasing, and every padding bit after width in a row must be zero. The
// bitmap is exposed as a read-only view into the input so loading does not
// duplicate glyph data.
package bitmapfont
