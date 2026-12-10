package kvid

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"testing"
)

func sampleID() ID {
	return ID{
		Time:     0x0123456789ab,
		Sequence: 0xbeef,
		Node:     0x1234,
		Version:  Version2,
	}
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustEncodeGroup(t *testing.T, id ID, group Group) []byte {
	t.Helper()
	out := make([]byte, Size)
	if err := id.writeTo(out, group); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCanonicalVector(t *testing.T) {
	got, err := sampleID().Encode()
	if err != nil {
		t.Fatal(err)
	}
	want := mustHex(t, "4b5610ef00000123456789abbeef1234")
	if !bytes.Equal(got[:], want) {
		t.Fatalf("canonical bytes = %x, want %x", got, want)
	}
}

func TestRoundTrip(t *testing.T) {
	for _, version := range []TimeVersion{Version1, Version2} {
		id := sampleID()
		id.Version = version
		encoded, err := id.Encode()
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := Decode(encoded[:])
		if err != nil {
			t.Fatal(err)
		}
		if decoded != id {
			t.Fatalf("decoded = %+v, want %+v", decoded, id)
		}

		migrated := make([]byte, Size)
		copy(migrated, encoded[:])
		if err := Canonicalize(migrated, migrated); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(migrated, encoded[:]) {
			t.Fatalf("canonical migration changed bytes: %x -> %x", encoded, migrated)
		}
	}
}

func TestIDValidation(t *testing.T) {
	tests := []struct {
		name string
		id   ID
		want error
	}{
		{"time overflow", ID{Time: 1 << 48, Version: Version2}, ErrTime},
		{"zero version", ID{Version: 0}, ErrVersion},
		{"unknown version", ID{Version: 3}, ErrVersion},
		{"max time", ID{Time: math.MaxUint64 >> 16, Version: Version1}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.id.Validate()
			if !errors.Is(err, tt.want) {
				t.Fatalf("Validate() = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestCanonicalDecodeRejectsLayouts(t *testing.T) {
	valid, err := sampleID().Encode()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		mutate func([]byte)
		want   error
	}{
		{"magic", func(b []byte) { b[0] ^= 1 }, ErrMagic},
		{"check byte", func(b []byte) { b[offsetCheck] ^= 1 }, ErrLayout},
		{"reserved bit", func(b []byte) {
			b[offsetLayout] |= 1
			b[offsetCheck] = ^b[offsetLayout]
		}, ErrReserved},
		{"group 3", func(b []byte) {
			b[offsetLayout] = 3 << layoutOrderShift
			b[offsetCheck] = ^b[offsetLayout]
		}, ErrGroup},
		{"version 0", func(b []byte) {
			b[offsetLayout] = 0
			b[offsetCheck] = ^b[offsetLayout]
		}, ErrVersion},
		{"version 3", func(b []byte) {
			b[offsetLayout] = 3 << layoutVersionShift
			b[offsetCheck] = ^b[offsetLayout]
		}, ErrVersion},
		{"time overflow", func(b []byte) { b[offsetTime] = 1 }, ErrTime},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := append([]byte(nil), valid[:]...)
			tt.mutate(input)
			if _, err := Decode(input); !errors.Is(err, tt.want) {
				t.Fatalf("Decode() = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := Decode(valid[:Size-1]); !errors.Is(err, ErrSize) {
		t.Fatalf("short Decode() = %v, want %v", err, ErrSize)
	}
}

func TestAllowedLayouts(t *testing.T) {
	tests := []struct {
		group   Group
		version TimeVersion
		layout  byte
		check   byte
	}{
		{GroupCanonical, Version1, 0x08, 0xf7},
		{GroupCanonical, Version2, 0x10, 0xef},
		{GroupLittle, Version1, 0x48, 0xb7},
		{GroupLittle, Version2, 0x50, 0xaf},
		{GroupBig, Version1, 0x88, 0x77},
		{GroupBig, Version2, 0x90, 0x6f},
	}
	for _, tt := range tests {
		layout := makeLayout(tt.group, tt.version)
		if layout != tt.layout || checkLayout(layout) != tt.check {
			t.Fatalf(
				"%s/v%d layout = %#x/%#x, want %#x/%#x",
				groupName(tt.group),
				tt.version,
				layout,
				checkLayout(layout),
				tt.layout,
				tt.check,
			)
		}
		group, version, err := splitLayout(layout)
		if err != nil || group != tt.group || version != tt.version {
			t.Fatalf("splitLayout(%#x) = %v, %v, %v", layout, group, version, err)
		}
	}
}
