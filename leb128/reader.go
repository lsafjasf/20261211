package leb128

// FieldReader walks a buffer containing back-to-back varint fields without
// copying it. A single bad field stops the walk deterministically; callers can
// inspect Offset and LastStatus instead of risking an out-of-bounds read.
type FieldReader struct {
	buf        []byte
	offset     int
	lastStatus int
}

// NewFieldReader wraps buf for sequential decoding.
func NewFieldReader(buf []byte) *FieldReader {
	return &FieldReader{buf: buf, lastStatus: StatusValid}
}

// Next decodes the next field. It returns ok=false once the buffer is
// exhausted or a field cannot be classified as valid.
func (r *FieldReader) Next() (value uint64, ok bool) {
	if r.offset >= len(r.buf) || r.lastStatus != StatusValid {
		return 0, false
	}
	v, n, status := DecodeUvarint(r.buf[r.offset:])
	r.lastStatus = status
	if status != StatusValid {
		return 0, false
	}
	r.offset += n
	return v, true
}

// Offset reports the number of bytes consumed so far, i.e. the next field
// boundary.
func (r *FieldReader) Offset() int { return r.offset }

// LastStatus reports the classification that ended the last call to Next.
func (r *FieldReader) LastStatus() int { return r.lastStatus }
