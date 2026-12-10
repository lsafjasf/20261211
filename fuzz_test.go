package kvid

import (
	"bytes"
	"testing"
)

func FuzzEncodeRoundTrip(f *testing.F) {
	id := sampleID()
	f.Add(id.Time, id.Sequence, id.Node, uint8(id.Version))
	f.Add(uint64(0), uint16(0), uint16(0), uint8(Version1))
	f.Add(uint64(1<<48), uint16(1), uint16(2), uint8(Version2))
	f.Fuzz(func(t *testing.T, ts uint64, sequence, node uint16, rawVersion uint8) {
		id := ID{
			Time:     ts,
			Sequence: sequence,
			Node:     node,
			Version:  TimeVersion(rawVersion),
		}
		encoded, err := id.Encode()
		if err != nil {
			if id.Time <= maxTime && (id.Version == Version1 || id.Version == Version2) {
				t.Fatalf("valid ID rejected: %+v: %v", id, err)
			}
			return
		}
		decoded, err := Decode(encoded[:])
		if err != nil {
			t.Fatal(err)
		}
		if decoded != id {
			t.Fatalf("decoded = %+v, want %+v", decoded, id)
		}
	})
}

func FuzzCanonicalizeIsCanonicalAndIdempotent(f *testing.F) {
	canonical, _ := sampleID().Encode()
	little := make([]byte, Size)
	_ = sampleID().writeTo(little, GroupLittle)
	f.Add(canonical[:])
	f.Add(little)
	f.Add(make([]byte, Size))
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) != Size {
			return
		}
		got := append([]byte(nil), input...)
		if err := Canonicalize(got, got); err != nil {
			return
		}
		if _, err := Decode(got); err != nil {
			t.Fatalf("canonical result rejected: %x: %v", got, err)
		}
		before := append([]byte(nil), got...)
		if err := Canonicalize(got, got); err != nil {
			t.Fatalf("second canonicalization: %v", err)
		}
		if !bytes.Equal(got, before) {
			t.Fatalf("migration changed bytes: %x -> %x", before, got)
		}
	})
}
