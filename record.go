package kvid

import "encoding/binary"

const maxTime = 1<<48 - 1

// ID holds the logical fields shared by every byte-order group.
//
// Time is a raw 48-bit tick value. Version determines its units: Version1 is
// seconds and Version2 is milliseconds, both relative to the Unix epoch.
type ID struct {
	Time     uint64
	Sequence uint16
	Node     uint16
	Version  TimeVersion
}

// Validate checks fields that are not implied by the encoded layout.
func (id ID) Validate() error {
	if id.Time > maxTime {
		return ErrTime
	}
	if id.Version != Version1 && id.Version != Version2 {
		return ErrVersion
	}
	return nil
}

// Encode returns the unique canonical representation of id.
func (id ID) Encode() ([Size]byte, error) {
	var out [Size]byte
	if err := id.writeTo(out[:], GroupCanonical); err != nil {
		return out, err
	}
	return out, nil
}

// EncodeLegacy emits a record in an explicit byte-order group. It exists for
// compatibility fixtures and migration writers; new storage should use Encode.
func (id ID) EncodeLegacy(group Group) ([Size]byte, error) {
	var out [Size]byte
	if group != GroupCanonical && group != GroupLittle && group != GroupBig {
		return out, ErrGroup
	}
	if err := id.writeTo(out[:], group); err != nil {
		return out, err
	}
	return out, nil
}

func (id ID) writeTo(dst []byte, group Group) error {
	if err := id.Validate(); err != nil {
		return err
	}
	layout := makeLayout(group, id.Version)
	dst[offsetMagic] = magic0
	dst[offsetMagic+1] = magic1
	dst[offsetLayout] = layout
	dst[offsetCheck] = checkLayout(layout)
	writeUint64(dst[offsetTime:], id.Time, group)
	writeUint16(dst[offsetSequence:], id.Sequence, group)
	writeUint16(dst[offsetNode:], id.Node, group)
	return nil
}

// Decode parses a canonical record. Legacy byte-order groups are rejected;
// use Canonicalize when reading data produced by a migrating host.
func Decode(src []byte) (ID, error) {
	return decode(src, false)
}

// DecodeLegacy parses a record in any supported byte-order group.
func DecodeLegacy(src []byte) (ID, error) {
	return decode(src, true)
}

func decode(src []byte, allowLegacy bool) (ID, error) {
	id, _, err := decodeRecord(src, allowLegacy)
	return id, err
}

func decodeRecord(src []byte, allowLegacy bool) (ID, Group, error) {
	if len(src) != Size {
		return ID{}, 0, ErrSize
	}
	if src[offsetMagic] != magic0 || src[offsetMagic+1] != magic1 {
		return ID{}, 0, ErrMagic
	}
	layout := src[offsetLayout]
	if src[offsetCheck] != checkLayout(layout) {
		return ID{}, 0, ErrLayout
	}
	group, version, err := splitLayout(layout)
	if err != nil {
		return ID{}, 0, err
	}
	if group != GroupCanonical && !allowLegacy {
		return ID{}, 0, ErrGroup
	}
	id := ID{
		Version:  version,
		Time:     readUint64(src[offsetTime:]),
		Sequence: readUint16(src[offsetSequence:]),
		Node:     readUint16(src[offsetNode:]),
	}
	if group == GroupLittle {
		id.Time = binary.LittleEndian.Uint64(src[offsetTime:])
		id.Sequence = binary.LittleEndian.Uint16(src[offsetSequence:])
		id.Node = binary.LittleEndian.Uint16(src[offsetNode:])
	}
	if id.Time > maxTime {
		return ID{}, 0, ErrTime
	}
	return id, group, nil
}

func readUint64(src []byte) uint64 { return binary.BigEndian.Uint64(src) }
func readUint16(src []byte) uint16 { return binary.BigEndian.Uint16(src) }
func writeUint64(dst []byte, v uint64, g Group) {
	if g == GroupLittle {
		binary.LittleEndian.PutUint64(dst, v)
		return
	}
	binary.BigEndian.PutUint64(dst, v)
}
func writeUint16(dst []byte, v uint16, g Group) {
	if g == GroupLittle {
		binary.LittleEndian.PutUint16(dst, v)
		return
	}
	binary.BigEndian.PutUint16(dst, v)
}
