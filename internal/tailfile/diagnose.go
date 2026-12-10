package tailfile

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"tailfile/internal/format"
)

const candidateWindow = 4 << 20

func diagnoseFile(f *File) (*Report, error) {
	return f.Verify()
}

func (f *File) classifyFailure(pos, lastEnd int64, lastSeq uint64, hasLast bool,
	expectedSeq uint64, reason string) *TailError {
	base := func(class TailClass, offset, length int64, why string) *TailError {
		if length < 0 {
			length = 0
		}
		return &TailError{
			Class:        class,
			Offset:       offset,
			Length:       length,
			Reason:       why,
			RecoveredEnd: lastEnd,
			LastSeq:      lastSeq,
			HasLast:      hasLast,
		}
	}
	remaining := f.size - pos
	if remaining <= 0 {
		return base(TailStale, pos, 0, "no trailing bytes")
	}
	if f.looksHalfWritten(pos, expectedSeq) {
		return base(TailHalfWritten, pos, remaining,
			fmt.Sprintf("tail is a truncated record: %s", reason))
	}

	if header, ok := f.readRecordHeaderAt(pos); ok {
		switch {
		case header.Seq < expectedSeq:
			return base(TailStale, pos, remaining,
				fmt.Sprintf("obsolete record sequence %d (expected %d)", header.Seq, expectedSeq))
		case header.Seq > expectedSeq:
			return base(TailForged, pos, remaining,
				fmt.Sprintf("future record sequence %d (expected %d)", header.Seq, expectedSeq))
		case header.RecordStart != uint64(pos):
			return base(TailForged, pos, remaining,
				fmt.Sprintf("record start %d does not match offset %d", header.RecordStart, pos))
		default:
			return base(TailForged, pos, remaining,
				fmt.Sprintf("complete record header has no trustworthy tail: %s", reason))
		}
	}

	if trailer, trailerPos, ok := f.eofTrailer(); ok {
		return f.classifyTrailer(base, trailer, trailerPos, lastEnd, expectedSeq)
	}

	if trailer, trailerPos, ok := f.findTrailerCandidate(pos, lastEnd, expectedSeq); ok {
		return f.classifyTrailer(base, trailer, trailerPos, lastEnd, expectedSeq)
	}

	prefix := make([]byte, minInt64(remaining, 4096))
	if err := f.readFull(prefix, pos); err == nil && allZero(prefix) {
		return base(TailStale, pos, remaining, "trailing zero padding after the last committed tail")
	}
	return base(TailForged, pos, remaining,
		fmt.Sprintf("trailing bytes do not form a committed tail: %s", reason))
}

func (f *File) classifyTrailer(base func(TailClass, int64, int64, string) *TailError,
	trailer format.Trailer, trailerPos, lastEnd int64, expectedSeq uint64) *TailError {
	length := f.size - trailerPos
	payloadLen, lengthOK := trailer.PayloadLen()
	if !lengthOK || payloadLen > f.opts.MaxPayload {
		return base(TailForged, trailerPos, length, "tail record length is out of range")
	}
	end, endOK := trailer.FrameEnd()
	if !endOK || end != trailer.FileEnd {
		return base(TailForged, trailerPos, length, "tail length and file offset disagree")
	}
	if trailer.Seq > expectedSeq {
		return base(TailForged, trailerPos, length,
			fmt.Sprintf("tail sequence %d is in the future (expected %d)", trailer.Seq, expectedSeq))
	}
	if trailer.RecordStart > uint64(f.size) || trailer.RecordStart < f.header.FirstRecordOffset {
		return base(TailForged, trailerPos, length, "tail record start is outside the file")
	}
	if trailer.FileEnd != uint64(f.size) || trailer.Seq < expectedSeq ||
		int64(trailer.FileEnd) <= lastEnd {
		return base(TailStale, trailerPos, length,
			fmt.Sprintf("tail ends at %d but file ends at %d", trailer.FileEnd, f.size))
	}
	return base(TailForged, trailerPos, length, "tail marker is complete but its record is absent")
}

func (f *File) readRecordHeaderAt(pos int64) (format.RecordHeader, bool) {
	if pos < 0 || pos+int64(format.RecordHeaderSize) > f.size {
		return format.RecordHeader{}, false
	}
	buf := make([]byte, format.RecordHeaderSize)
	if err := f.readFull(buf, pos); err != nil {
		return format.RecordHeader{}, false
	}
	header, err := format.DecodeRecordHeader(buf)
	return header, err == nil
}

func (f *File) eofTrailer() (format.Trailer, int64, bool) {
	if f.size < int64(format.FileHeaderSize) {
		return format.Trailer{}, 0, false
	}
	pos := f.size - int64(format.TrailerSize)
	if pos < int64(format.FileHeaderSize) {
		return format.Trailer{}, 0, false
	}
	buf := make([]byte, format.TrailerSize)
	if err := f.readFull(buf, pos); err != nil {
		return format.Trailer{}, 0, false
	}
	if string(buf[40:48]) != format.TailMagic {
		return format.Trailer{}, 0, false
	}
	trailer, err := format.DecodeTrailer(buf)
	if err != nil {
		return format.Trailer{}, pos, false
	}
	return trailer, pos, true
}

func (f *File) findTrailerCandidate(from, lastEnd int64, expectedSeq uint64) (format.Trailer, int64, bool) {
	start := from
	if f.size-start > candidateWindow {
		start = f.size - candidateWindow
	}
	if start < lastEnd {
		start = lastEnd
	}
	if start < 0 || start >= f.size {
		return format.Trailer{}, 0, false
	}
	buf := make([]byte, f.size-start)
	if err := f.readFull(buf, start); err != nil {
		return format.Trailer{}, 0, false
	}
	for marker := len(buf) - 8; marker >= format.TrailerSize-8; marker-- {
		if string(buf[marker:marker+8]) != format.TailMagic {
			continue
		}
		trailerPos := start + int64(marker-40)
		if trailerPos < from {
			continue
		}
		trailer, err := format.DecodeTrailer(buf[marker-40 : marker+8])
		if err != nil {
			continue
		}
		return trailer, trailerPos, true
	}
	return format.Trailer{}, 0, false
}

func (f *File) looksHalfWritten(pos int64, expectedSeq uint64) bool {
	remaining := f.size - pos
	if remaining <= 0 {
		return false
	}
	headLen := minInt64(remaining, int64(format.RecordHeaderSize))
	buf := make([]byte, headLen)
	if err := f.readFull(buf, pos); err != nil {
		return false
	}
	magic := []byte(format.RecordMagic)
	if len(buf) < 8 {
		return bytes.HasPrefix(magic, buf)
	}
	if !bytes.Equal(buf[:8], magic) {
		return false
	}
	if len(buf) < 16 {
		return true
	}
	if binary.LittleEndian.Uint64(buf[8:16]) != expectedSeq {
		return false
	}
	if len(buf) < 24 {
		return true
	}
	payloadLen := binary.LittleEndian.Uint64(buf[16:24])
	if payloadLen > f.opts.MaxPayload {
		return false
	}
	if len(buf) < 32 {
		return true
	}
	if binary.LittleEndian.Uint64(buf[24:32]) != uint64(pos) {
		return false
	}
	if len(buf) < int(format.RecordHeaderSize) {
		return true
	}
	if _, err := format.DecodeRecordHeader(buf); err != nil {
		return false
	}
	frameLen := int64(format.MinFrameSize) + int64(payloadLen)
	if remaining < frameLen {
		return true
	}
	return false
}

func allZero(buf []byte) bool {
	for _, b := range buf {
		if b != 0 {
			return false
		}
	}
	return true
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
