package sls

import "encoding/binary"

// Magic is the four-byte frame marker: "SLS1".
const Magic uint32 = 0x534c5331

// Sentinel is the four-byte end-of-list marker. Because it is larger than
// every accepted item length, it can never be confused with a length prefix.
const Sentinel uint32 = 0xffffffff

var (
	magicBytes    = [4]byte{0x53, 0x4c, 0x53, 0x31}
	sentinelBytes = [4]byte{0xff, 0xff, 0xff, 0xff}
)

const (
	// MaxItemBytes is the largest legal payload of one string.
	MaxItemBytes uint32 = 4 << 20
	// MaxBodyBytes is the largest legal encoded body of one list.
	MaxBodyBytes uint32 = 32 << 20
	// MaxItems is the largest legal number of strings in one list.
	MaxItems uint32 = 1 << 20
)

// Limits controls decoder and encoder resource bounds. Zero fields select the
// defaults. Every effective limit must be smaller than Sentinel.
type Limits struct {
	MaxItemBytes uint32
	MaxBodyBytes uint32
	MaxItems     uint32
}

// DefaultLimits returns the normative limits from SPEC.md.
func DefaultLimits() Limits {
	return Limits{
		MaxItemBytes: MaxItemBytes,
		MaxBodyBytes: MaxBodyBytes,
		MaxItems:     MaxItems,
	}
}

func (l Limits) normalized() Limits {
	if l.MaxItemBytes == 0 {
		l.MaxItemBytes = MaxItemBytes
	}
	if l.MaxBodyBytes == 0 {
		l.MaxBodyBytes = MaxBodyBytes
	}
	if l.MaxItems == 0 {
		l.MaxItems = MaxItems
	}
	if l.MaxItemBytes >= Sentinel {
		l.MaxItemBytes = MaxItemBytes
	}
	if l.MaxBodyBytes >= Sentinel {
		l.MaxBodyBytes = MaxBodyBytes
	}
	if l.MaxItems == Sentinel {
		l.MaxItems = MaxItems
	}
	return l
}

func be32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }

func put32(b []byte, v uint32) { binary.BigEndian.PutUint32(b, v) }
