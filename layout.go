package kvid

import "errors"

// Size is the encoded size of a KVID in bytes.
const Size = 16

const (
	magic0 byte = 'K'
	magic1 byte = 'V'

	offsetMagic    = 0
	offsetLayout   = 2
	offsetCheck    = 3
	offsetTime     = 4
	offsetSequence = 12
	offsetNode     = 14

	layoutOrderShift   = 6
	layoutVersionShift = 3
	layoutReservedMask = 0x07

	canonicalOrder Group = 0
	legacyLittle   Group = 1
	legacyBig      Group = 2
)

var (
	// ErrSize reports a buffer that is not exactly one KVID, or a batch
	// buffer whose length is not a multiple of Size.
	ErrSize = errors.New("kvid: invalid buffer size")
	// ErrMagic reports a record without the KVID magic bytes.
	ErrMagic = errors.New("kvid: invalid magic")
	// ErrLayout reports an invalid or inconsistent layout byte.
	ErrLayout = errors.New("kvid: invalid layout")
	// ErrGroup reports a reserved or unsupported byte-order group.
	ErrGroup = errors.New("kvid: invalid byte-order group")
	// ErrVersion reports a reserved or unsupported time-field version.
	ErrVersion = errors.New("kvid: invalid time-field version")
	// ErrReserved reports non-zero reserved bits.
	ErrReserved = errors.New("kvid: reserved bits are non-zero")
	// ErrTime reports a timestamp that does not fit the 48-bit field.
	ErrTime = errors.New("kvid: timestamp exceeds 48 bits")
)

var layoutMeta [256]uint8

func init() {
	for _, group := range []Group{GroupCanonical, GroupLittle, GroupBig} {
		for _, version := range []TimeVersion{Version1, Version2} {
			layout := makeLayout(group, version)
			layoutMeta[layout] = uint8(group)<<4 | uint8(version)
		}
	}
}

// Group identifies how the integer payload was serialized.
//
// GroupCanonical is the only form emitted by Encode and Canonicalize.
// GroupLittle and GroupBig are legacy inputs accepted by Canonicalize.
type Group uint8

const (
	// GroupCanonical uses big-endian payload fields.
	GroupCanonical Group = canonicalOrder
	// GroupLittle is a legacy little-endian payload.
	GroupLittle Group = legacyLittle
	// GroupBig is a legacy big-endian payload with the legacy header group.
	GroupBig Group = legacyBig
)

// TimeVersion versions the meaning of the 48-bit Time field.
type TimeVersion uint8

const (
	// Version1 is the first supported time-field schema.
	Version1 TimeVersion = 1
	// Version2 is the second supported time-field schema.
	Version2 TimeVersion = 2
)

func makeLayout(group Group, version TimeVersion) byte {
	return byte(group)<<layoutOrderShift |
		byte(version)<<layoutVersionShift
}

func splitLayout(layout byte) (Group, TimeVersion, error) {
	if layout&layoutReservedMask != 0 {
		return 0, 0, ErrReserved
	}
	group := Group((layout >> layoutOrderShift) & 0x03)
	if group > legacyBig {
		return 0, 0, ErrGroup
	}
	version := TimeVersion((layout >> layoutVersionShift) & 0x07)
	if version != Version1 && version != Version2 {
		return 0, 0, ErrVersion
	}
	return group, version, nil
}

func checkLayout(layout byte) byte { return ^layout }
