package tsbucket

// appendUvarintCanonical appends the shortest base-128 little-endian group
// encoding of v. The high bit of every byte marks a continuation group; the
// final group has it clear. Zero is encoded as a single 0x00 group.
func appendUvarintCanonical(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

// byteReader is a cursor over an immutable block payload.
type byteReader struct {
	data       []byte
	off        int
	baseOffset int
	record     int
}

// readUvarintCanonical consumes one base-128 varint and rejects any
// non-shortest (leading zero continuation group) encoding as well as groups
// that would overflow a uint64.
func (r *byteReader) readUvarintCanonical() (uint64, error) {
	var value uint64
	start := r.off
	groups := 0
	for shift := uint(0); ; shift += 7 {
		if r.off >= len(r.data) {
			return 0, blockError(CodeTruncatedTail, r.baseOffset+r.off, r.record,
				"varint ended before continuation byte")
		}
		b := r.data[r.off]
		r.off++
		groups++
		if shift == 63 {
			// The tenth group only carries the single high bit of a full
			// uint64. The reader accepts zero here and leaves any signed
			// domain rejection to the caller.
			if b > 1 {
				return 0, blockError(CodeDeltaOverflow, r.baseOffset+start, -1,
					"positive magnitude does not fit int64")
			}
		} else if b == 0x00 && groups > 1 {
			// A multi-group varint whose terminal group is zero is not the
			// shortest encoding (e.g. 0x80 0x00 for zero, or 0xea 0x00). The
			// single-byte 0x00 encoding of zero remains canonical.
			return 0, blockError(CodeNonCanonicalVarint, r.baseOffset+r.off-1,
				r.record, "leading zero varint group")
		}
		value |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return value, nil
		}
	}
}

// encodeSigned writes an explicit sign byte followed by the canonical varint
// of the magnitude. The smallest negative int64 has a representable magnitude.
func encodeSigned(dst []byte, v int64) []byte {
	if v < 0 {
		dst = append(dst, SignNegative)
		dst = appendUvarintCanonical(dst, uint64(-v))
	} else {
		dst = append(dst, SignPositive)
		dst = appendUvarintCanonical(dst, uint64(v))
	}
	return dst
}

// readSigned consumes an explicit sign byte and its magnitude varint,
// reconstructing a signed int64. A negative tag over a zero magnitude is
// rejected because negative zero is not canonical.
func (r *byteReader) readSigned(index int) (int64, error) {
	if r.off >= len(r.data) {
		return 0, blockError(CodeTruncatedTail, r.baseOffset+r.off, index,
			"missing explicit delta sign")
	}
	signOff := r.off
	sign := r.data[r.off]
	r.off++
	if sign != SignPositive && sign != SignNegative {
		return 0, blockError(CodeBadSign, r.baseOffset+signOff, index,
			"sign tag must be 0 or 1")
	}
	mag, err := r.readUvarintCanonical()
	if err != nil {
		return 0, err
	}
	if sign == SignNegative {
		if mag == 0 {
			return 0, blockError(CodeBadSign, r.baseOffset+signOff, index,
				"negative zero is not canonical")
		}
		if mag > uint64(1)<<63-1 {
			return 0, blockError(CodeDeltaOverflow, r.baseOffset+signOff, index,
				"negative magnitude does not fit int64")
		}
		return -int64(mag), nil
	}
	if mag > uint64(1)<<63-1 {
		return 0, blockError(CodeDeltaOverflow, r.baseOffset+signOff, index,
			"positive magnitude does not fit int64")
	}
	return int64(mag), nil
}

// absInt64 returns the magnitude of v as an unsigned value, handling the
// minimum int64 without overflow.
func absInt64(v int64) uint64 {
	if v < 0 {
		return uint64(-v)
	}
	return uint64(v)
}

// addInt64 returns base+delta and reports whether the result stays inside the
// non-negative int64 Unix nanosecond domain.
func addInt64(base, delta int64) (int64, bool) {
	sum := base + delta
	if (delta > 0 && sum < base) || (delta < 0 && sum > base) {
		return 0, false
	}
	if sum < 0 {
		return 0, false
	}
	return sum, true
}

// bucketIndex is floor(ts / width) for a positive width.
func bucketIndex(ts int64, width int64) int64 {
	q := ts / width
	if ts < 0 && ts%width != 0 {
		q--
	}
	return q
}
