package kvid

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func groupName(group Group) string {
	switch group {
	case GroupLittle:
		return "little"
	case GroupBig:
		return "big"
	default:
		return "canonical"
	}
}

func TestLegacyGroupsCanonicalizeToSameBytes(t *testing.T) {
	for _, version := range []TimeVersion{Version1, Version2} {
		id := sampleID()
		id.Version = version
		canonical, err := id.Encode()
		if err != nil {
			t.Fatal(err)
		}
		little := mustEncodeGroup(t, id, GroupLittle)
		big := mustEncodeGroup(t, id, GroupBig)

		if canonical[offsetLayout] == little[offsetLayout] ||
			canonical[offsetLayout] == big[offsetLayout] {
			t.Fatal("layout groups are not unique")
		}
		if _, err := Decode(little); !errors.Is(err, ErrGroup) {
			t.Fatalf("Decode(legacy) = %v, want %v", err, ErrGroup)
		}
		if got, err := DecodeLegacy(little); err != nil || got != id {
			t.Fatalf("DecodeLegacy() = %+v, %v; want %+v, nil", got, err, id)
		}

		for name, input := range map[string][]byte{
			"little": little,
			"big":    big,
		} {
			t.Run(name, func(t *testing.T) {
				got := append([]byte(nil), input...)
				if err := Canonicalize(got, got); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, canonical[:]) {
					t.Fatalf("canonical = %x, want %x", got, canonical)
				}
				before := append([]byte(nil), got...)
				if err := Canonicalize(got, got); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, before) {
					t.Fatalf("second migration changed bytes: %x -> %x", before, got)
				}
			})
		}
	}
}

func TestCanonicalizeRejectsBadLayout(t *testing.T) {
	encoded, err := sampleID().Encode()
	if err != nil {
		t.Fatal(err)
	}
	bad := append([]byte(nil), encoded[:]...)
	bad[offsetCheck] ^= 0xff
	dst := make([]byte, Size)
	if err := Canonicalize(dst, bad); !errors.Is(err, ErrLayout) {
		t.Fatalf("Canonicalize() = %v, want %v", err, ErrLayout)
	}
	if err := Canonicalize(make([]byte, Size-1), encoded[:]); !errors.Is(err, ErrSize) {
		t.Fatalf("short Canonicalize() = %v, want %v", err, ErrSize)
	}
}

func TestConvertBatch(t *testing.T) {
	id := sampleID()
	canonical, err := id.Encode()
	if err != nil {
		t.Fatal(err)
	}
	input := append(mustEncodeGroup(t, id, GroupLittle), mustEncodeGroup(t, id, GroupBig)...)
	input = append(input, canonical[:]...)
	want := bytes.Repeat(canonical[:], 3)
	got := make([]byte, len(input))

	n, err := ConvertBatch(got, input)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 || !bytes.Equal(got, want) {
		t.Fatalf("ConvertBatch() = %d, %x; want 3, %x", n, got, want)
	}

	inPlace := append([]byte(nil), input...)
	n, err = ConvertBatch(inPlace, inPlace)
	if err != nil || n != 3 || !bytes.Equal(inPlace, want) {
		t.Fatalf("in-place ConvertBatch() = %d, %v, %x", n, err, inPlace)
	}

	if _, err := ConvertBatch(make([]byte, Size), make([]byte, 2*Size)); !errors.Is(err, ErrSize) {
		t.Fatalf("size mismatch = %v, want %v", err, ErrSize)
	}
	if _, err := ConvertBatch(make([]byte, Size+1), make([]byte, Size+1)); !errors.Is(err, ErrSize) {
		t.Fatalf("partial record = %v, want %v", err, ErrSize)
	}
}

func TestConvertBatchStopsOnInvalidRecord(t *testing.T) {
	id := sampleID()
	valid := mustEncodeGroup(t, id, GroupLittle)
	input := append(append([]byte(nil), valid...), make([]byte, Size)...)
	got := make([]byte, len(input))
	n, err := ConvertBatch(got, input)
	if n != 1 || !errors.Is(err, ErrMagic) {
		t.Fatalf("ConvertBatch() = %d, %v; want 1, %v", n, err, ErrMagic)
	}
	if _, err := ConvertBatch(got, got); !errors.Is(err, ErrMagic) {
		t.Fatalf("in-place invalid record = %v, want %v", err, ErrMagic)
	}
}

func TestCanonicalizeRejectsLegacyTimeOverflow(t *testing.T) {
	id := sampleID()
	for _, group := range []Group{GroupLittle, GroupBig} {
		t.Run(groupName(group), func(t *testing.T) {
			record := mustEncodeGroup(t, id, group)
			high := offsetTime
			if group == GroupLittle {
				high = offsetTime + Size/2 - 2
			}
			record[high+1] = 1
			if err := Canonicalize(record, record); !errors.Is(err, ErrTime) {
				t.Fatalf("Canonicalize() = %v, want %v", err, ErrTime)
			}
		})
	}
}

type chunkReader struct {
	data []byte
	size int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := r.size
	if n > len(p) {
		n = len(p)
	}
	if n > len(r.data) {
		n = len(r.data)
	}
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

type shortWriter struct {
	data []byte
	max  int
}

func (w *shortWriter) Write(p []byte) (int, error) {
	n := w.max
	if n > len(p) {
		n = len(p)
	}
	w.data = append(w.data, p[:n]...)
	return n, nil
}

func TestConvertReader(t *testing.T) {
	id := sampleID()
	canonical, err := id.Encode()
	if err != nil {
		t.Fatal(err)
	}
	input := append(mustEncodeGroup(t, id, GroupLittle), canonical[:]...)
	var out shortWriter
	out.max = 7
	src := &chunkReader{data: append([]byte(nil), input...), size: 13}
	n, err := ConvertReader(&out, src, 32)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat(canonical[:], 2)
	if n != 2 || !bytes.Equal(out.data, want) {
		t.Fatalf("ConvertReader() = %d, %x; want 2, %x", n, out.data, want)
	}
}

func TestConvertReaderErrors(t *testing.T) {
	valid, err := sampleID().Encode()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		input []byte
		chunk int
		want  error
	}{
		{"partial record", valid[:Size-1], 32, ErrSize},
		{"bad chunk", valid[:], 15, ErrSize},
		{"oversize chunk", valid[:], MaxMemory + Size, ErrSize},
		{"bad record", make([]byte, Size), 32, ErrMagic},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ConvertReader(io.Discard, bytes.NewReader(tt.input), tt.chunk)
			if !errors.Is(err, tt.want) {
				t.Fatalf("ConvertReader() = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestBatchConversionDoesNotAllocate(t *testing.T) {
	id := sampleID()
	record := mustEncodeGroup(t, id, GroupLittle)
	src := bytes.Repeat(record, 64)
	dst := make([]byte, len(src))
	allocs := testing.AllocsPerRun(100, func() {
		if _, err := ConvertBatch(dst, src); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("ConvertBatch allocated %.1f times per run", allocs)
	}
	inPlace := append([]byte(nil), src...)
	allocs = testing.AllocsPerRun(100, func() {
		if _, err := CanonicalizeInPlace(inPlace); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("CanonicalizeInPlace allocated %.1f times per run", allocs)
	}
}
