package sls

import (
	"fmt"
	"io"
)

// Encoder writes complete SLS/1 frames to an io.Writer.
type Encoder struct {
	w      io.Writer
	limits Limits
}

// NewEncoder returns an encoder. Zero limit fields select DefaultLimits.
func NewEncoder(w io.Writer, limits Limits) *Encoder {
	return &Encoder{w: w, limits: limits.normalized()}
}

// WriteList encodes one list and writes it atomically with respect to frame
// construction. A write error may still leave a partial frame in w.
func (e *Encoder) WriteList(items [][]byte) error {
	bodyLen, err := frameBodyLen(items, e.limits)
	if err != nil {
		return err
	}
	var head [8]byte
	put32(head[0:4], Magic)
	put32(head[4:8], bodyLen)
	if err := writeAll(e.w, head[:]); err != nil {
		return err
	}
	for _, item := range items {
		var n [4]byte
		put32(n[:], uint32(len(item)))
		if err := writeAll(e.w, n[:]); err != nil {
			return err
		}
		if err := writeAll(e.w, item); err != nil {
			return err
		}
	}
	return writeAll(e.w, sentinelBytes[:])
}

// WriteStrings is WriteList for string input.
func (e *Encoder) WriteStrings(items []string) error {
	raw := make([][]byte, len(items))
	for i := range items {
		raw[i] = []byte(items[i])
	}
	return e.WriteList(raw)
}

// AppendList appends one encoded frame to dst. The returned slice may alias
// dst. Zero limit fields select DefaultLimits.
func AppendList(dst []byte, items [][]byte, limits Limits) ([]byte, error) {
	limits = limits.normalized()
	bodyLen, err := frameBodyLen(items, limits)
	if err != nil {
		return dst, err
	}
	need := 8 + int(bodyLen) + 4
	if cap(dst)-len(dst) < need {
		grown := make([]byte, len(dst), len(dst)+need)
		copy(grown, dst)
		dst = grown
	}
	var head [8]byte
	put32(head[0:4], Magic)
	put32(head[4:8], bodyLen)
	dst = append(dst, head[:]...)
	for _, item := range items {
		var n [4]byte
		put32(n[:], uint32(len(item)))
		dst = append(dst, n[:]...)
		dst = append(dst, item...)
	}
	return append(dst, sentinelBytes[:]...), nil
}

// AppendStrings is AppendList for string input.
func AppendStrings(dst []byte, items []string, limits Limits) ([]byte, error) {
	raw := make([][]byte, len(items))
	for i := range items {
		raw[i] = []byte(items[i])
	}
	return AppendList(dst, raw, limits)
}

func frameBodyLen(items [][]byte, limits Limits) (uint32, error) {
	if uint64(len(items)) > uint64(limits.MaxItems) {
		return 0, fmt.Errorf("sls: list has %d items, limit is %d", len(items), limits.MaxItems)
	}
	total := uint64(0)
	for i, item := range items {
		n := uint64(len(item))
		if n > uint64(limits.MaxItemBytes) {
			return 0, fmt.Errorf("sls: item %d is %d bytes, limit is %d", i, n, limits.MaxItemBytes)
		}
		total += 4 + n
		if total > uint64(limits.MaxBodyBytes) {
			return 0, fmt.Errorf("sls: body is %d bytes, limit is %d", total, limits.MaxBodyBytes)
		}
	}
	return uint32(total), nil
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}
