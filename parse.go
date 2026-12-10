package bitmapfont

// Parse validates data and returns a zero-copy font view. The caller must keep
// data immutable for the font's lifetime.
func Parse(data []byte) (*Font, error) {
	return ParseWithLimits(data, DefaultLimits())
}

// ParseWithLimits is Parse with an explicit budget. A malformed record is
// rejected at its first failing byte; no partially valid font is returned.
func ParseWithLimits(data []byte, limits Limits) (*Font, error) {
	if err := limits.validate(); err != nil {
		return nil, err
	}
	if uint64(len(data)) > limits.MaxInputBytes {
		return nil, &Error{
			Code: CodeInputLimit, Offset: int64(len(data)),
			Detail: "input exceeds configured size budget",
		}
	}
	if len(data) < headerLen {
		return nil, &Error{Code: CodeTruncated, Offset: int64(len(data))}
	}
	if data[0] != 'B' || data[1] != 'G' || data[2] != 'F' || data[3] != 1 {
		return nil, &Error{Code: CodeBadMagic, Offset: 0}
	}
	if data[flagsOff] != 0 {
		return nil, &Error{Code: CodeBadFlags, Offset: flagsOff}
	}
	if data[5] != 0 || data[6] != 0 || data[7] != 0 {
		return nil, &Error{Code: CodeBadReserved, Offset: 5}
	}

	count := uint64(be32(data[glyphCountOff:headerLen]))
	if count > limits.MaxGlyphs {
		return nil, &Error{
			Code: CodeGlyphLimit, Offset: glyphCountOff,
			Detail: "declared glyph count exceeds budget",
		}
	}
	meta := count * glyphCost
	if uint64(len(data)) > limits.MaxMemoryBytes || meta > limits.MaxMemoryBytes-uint64(len(data)) {
		return nil, &Error{
			Code: CodeMemoryLimit, Offset: glyphCountOff,
			Detail: "input plus glyph metadata exceeds memory budget",
		}
	}

	font := &Font{}
	if count == 0 {
		if len(data) != headerLen {
			return nil, &Error{Code: CodeTrailingBytes, Offset: headerLen}
		}
		return font, nil
	}
	font.glyphs = make([]Glyph, int(count))

	off := headerLen
	var previous uint32
	for i := uint64(0); i < count; i++ {
		if len(data)-off < recordLen {
			return nil, &Error{Code: CodeTruncated, Offset: int64(off), Glyph: previous}
		}
		index := be32(data[off : off+4])
		width := be16(data[off+4 : off+6])
		height := be16(data[off+6 : off+8])
		stride := be16(data[off+8 : off+10])
		recordStart := off
		off += recordLen

		if i > 0 && index <= previous {
			return nil, &Error{
				Code: CodeIndexOrder, Offset: int64(recordStart), Glyph: index,
				Detail: "indices must be strictly increasing and unique",
			}
		}
		if width == 0 || width > limits.MaxWidth {
			return nil, &Error{Code: CodeBadWidth, Offset: int64(recordStart + 4), Glyph: index, Width: width}
		}
		if height == 0 || height > limits.MaxHeight {
			return nil, &Error{Code: CodeBadHeight, Offset: int64(recordStart + 6), Glyph: index, Height: height}
		}
		wantStride := strideFor(width)
		if stride != wantStride {
			return nil, &Error{
				Code: CodeRowMismatch, Offset: int64(recordStart + 8), Glyph: index,
				Width: width, Height: height, Stride: stride,
				Detail: "stride must equal ceil(width/8)",
			}
		}
		if be16(data[recordStart+10:recordStart+12]) != 0 {
			return nil, &Error{Code: CodeBadReserved, Offset: int64(recordStart + 10), Glyph: index}
		}
		size := uint64(stride) * uint64(height)
		if size > uint64(len(data)-off) {
			return nil, &Error{
				Code: CodeTruncated, Offset: int64(off), Glyph: index,
				Width: width, Height: height, Stride: stride,
				Detail: "declared bitmap extends past input",
			}
		}

		bitmap := data[off : off+int(size)]
		mask := paddingMask(width)
		if mask != 0 {
			for y := 0; y < int(height); y++ {
				last := bitmap[(y+1)*int(stride)-1]
				if last&mask != 0 {
					return nil, &Error{
						Code: CodePadNonZero, Offset: int64(off + (y+1)*int(stride) - 1), Glyph: index,
						Width: width, Height: height, Stride: stride,
						Detail: "padding bits after width must be zero",
					}
				}
			}
		}
		font.glyphs[i] = Glyph{
			index: index, width: width, height: height, stride: stride, bitmap: bitmap,
		}
		previous = index
		off += int(size)
	}
	if off != len(data) {
		return nil, &Error{Code: CodeTrailingBytes, Offset: int64(off)}
	}
	return font, nil
}
