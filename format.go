package bitmapfont

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// Magic identifies format version 1.
	Magic = "BGF\x01"

	// HardMemoryLimit is the process-wide ceiling from the acceptance contract.
	HardMemoryLimit uint64 = 64 << 20

	headerLen     = 12
	recordLen     = 12
	glyphCost     = uint64(48)
	headerOff     = 0
	flagsOff      = 4
	glyphCountOff = 8
)

// Code is a stable parse error classification.
type Code string

const (
	CodeTruncated     Code = "truncated"
	CodeBadMagic      Code = "bad_magic"
	CodeBadFlags      Code = "bad_flags"
	CodeBadReserved   Code = "bad_reserved"
	CodeInputLimit    Code = "input_limit"
	CodeMemoryLimit   Code = "memory_limit"
	CodeGlyphLimit    Code = "glyph_limit"
	CodeIndexOrder    Code = "index_order"
	CodeBadWidth      Code = "bad_width"
	CodeBadHeight     Code = "bad_height"
	CodeRowMismatch   Code = "row_mismatch"
	CodePadNonZero    Code = "padding_nonzero"
	CodeSizeOverflow  Code = "size_overflow"
	CodeTrailingBytes Code = "trailing_bytes"
	CodeInvalidIndex  Code = "invalid_index"
)

// Error reports a stable code plus the byte or glyph that failed validation.
type Error struct {
	Code   Code
	Offset int64
	Glyph  uint32
	Width  uint16
	Height uint16
	Stride uint16
	Detail string
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	where := ""
	if e.Offset >= 0 {
		where = fmt.Sprintf(" at byte %d", e.Offset)
	}
	if e.Glyph != 0 || e.Code == CodeIndexOrder || e.Code == CodePadNonZero {
		where += fmt.Sprintf(" (glyph %d)", e.Glyph)
	}
	if e.Detail != "" {
		where += ": " + e.Detail
	}
	return "bitmapfont: " + string(e.Code) + where
}

// ErrInvalidIndex matches every lookup failure caused by an absent or
// out-of-range glyph index.
var ErrInvalidIndex = errors.New("bitmapfont: invalid glyph index")

// IndexError is returned by Glyph and Ordinal when the requested index is not
// present in the font.
type IndexError struct {
	Index uint32
}

func (e *IndexError) Error() string {
	return fmt.Sprintf("bitmapfont: glyph index %d is not present", e.Index)
}

func (e *IndexError) Unwrap() error { return ErrInvalidIndex }

// Limits bound untrusted input before any glyph backing array is allocated.
// A zero Limits value is invalid; use DefaultLimits for the accepted defaults.
type Limits struct {
	MaxInputBytes  uint64
	MaxMemoryBytes uint64
	MaxGlyphs      uint64
	MaxWidth       uint16
	MaxHeight      uint16
}

// DefaultLimits leaves room for the Go runtime inside the 64 MiB RSS budget.
func DefaultLimits() Limits {
	return Limits{
		MaxInputBytes:  32 << 20,
		MaxMemoryBytes: 48 << 20,
		MaxGlyphs:      1_000_000,
		MaxWidth:       16_384,
		MaxHeight:      16_384,
	}
}

func (l Limits) validate() error {
	switch {
	case l.MaxInputBytes == 0:
		return fmt.Errorf("bitmapfont: max input bytes must be positive")
	case l.MaxMemoryBytes == 0:
		return fmt.Errorf("bitmapfont: max memory bytes must be positive")
	case l.MaxGlyphs == 0:
		return fmt.Errorf("bitmapfont: max glyphs must be positive")
	case l.MaxWidth == 0:
		return fmt.Errorf("bitmapfont: max width must be positive")
	case l.MaxHeight == 0:
		return fmt.Errorf("bitmapfont: max height must be positive")
	case l.MaxInputBytes > l.MaxMemoryBytes:
		return fmt.Errorf("bitmapfont: max input bytes exceeds max memory bytes")
	case l.MaxMemoryBytes > HardMemoryLimit:
		return fmt.Errorf("bitmapfont: max memory bytes exceeds hard limit %d", HardMemoryLimit)
	}
	return nil
}

func strideFor(width uint16) uint16 {
	return uint16((uint32(width) + 7) / 8)
}

func paddingMask(width uint16) byte {
	used := width & 7
	if used == 0 {
		return 0
	}
	return byte((1 << (8 - used)) - 1)
}

func be16(b []byte) uint16 { return binary.BigEndian.Uint16(b) }
func be32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }

func put16(b []byte, v uint16) { binary.BigEndian.PutUint16(b, v) }
func put32(b []byte, v uint32) { binary.BigEndian.PutUint32(b, v) }
