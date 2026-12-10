package sls

import (
	"bytes"
	"reflect"
	"testing"
)

func mustFrame(t *testing.T, items [][]byte, limits Limits) []byte {
	t.Helper()
	b, err := AppendList(nil, items, limits)
	if err != nil {
		t.Fatalf("AppendList: %v", err)
	}
	return b
}

func collectChunks(data []byte, sizes []int, limits Limits) ([]List, []Problem) {
	var (
		lists    []List
		problems []Problem
		current  [][]byte
	)
	dec := NewDecoder(func(e Event) error {
		switch e.Type {
		case EventListStart:
			current = nil
		case EventItem:
			current = append(current, append([]byte{}, e.Item...))
		case EventListEnd:
			if e.Err == ErrNone {
				lists = append(lists, List{Items: current})
			} else {
				problems = append(problems, Problem{
					List:  e.List,
					Kind:  e.Err,
					Items: uint32(len(current)),
				})
			}
			current = nil
		}
		return nil
	}, limits)
	pos, si := 0, 0
	for pos < len(data) {
		n := sizes[si%len(sizes)]
		si++
		if n <= 0 {
			n = 1
		}
		if pos+n > len(data) {
			n = len(data) - pos
		}
		if err := dec.Feed(data[pos : pos+n]); err != nil {
			panic(err)
		}
		pos += n
	}
	if err := dec.Finish(); err != nil {
		panic(err)
	}
	return lists, problems
}

func requireEqual(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func frameBodyEnd(frame []byte) int {
	return 8 + int(be32(frame[4:8]))
}

func withoutSentinel(frame []byte) []byte {
	return frame[:len(frame)-4]
}

func withExtraSentinels(frame []byte, n int) []byte {
	out := append([]byte(nil), frame...)
	for i := 0; i < n; i++ {
		out = append(out, sentinelBytes[:]...)
	}
	return out
}

func patternedItems(max int) [][]byte {
	items := [][]byte{
		{},
		[]byte("a"),
		[]byte("hello world"),
		magicBytes[:],
		sentinelBytes[:],
		[]byte{0, 0xff, 0x53, 0x4c, 0x53, 0x31, 0xff},
	}
	if max < len(items) {
		return items[:max]
	}
	return items
}

func TestBasicRoundTrip(t *testing.T) {
	cases := [][][]byte{
		nil,
		{},
		{{}},
		{{}, {}},
		patternedItems(100),
	}
	for ci, items := range cases {
		frame := mustFrame(t, items, Limits{})
		got, problems := DecodeAll(frame, Limits{})
		if len(problems) != 0 {
			t.Fatalf("case %d: unexpected problems: %+v", ci, problems)
		}
		want := []List{{Items: items}}
		if len(items) == 0 {
			want = []List{{}}
		}
		requireEqual(t, got, want)
	}
}

func TestManyLists(t *testing.T) {
	var stream []byte
	var want []List
	for i := 0; i < 100; i++ {
		items := [][]byte{
			[]byte{byte(i), byte(i >> 8)},
			bytes.Repeat([]byte{byte(i)}, i*13),
		}
		stream = append(stream, mustFrame(t, items, Limits{})...)
		want = append(want, List{Items: items})
	}
	for _, chunk := range []int{1, 2, 3, 7, 16, 255, 4096, len(stream)} {
		got, problems := collectChunks(stream, []int{chunk}, Limits{})
		if len(problems) != 0 {
			t.Fatalf("chunk %d: problems %+v", chunk, problems)
		}
		requireEqual(t, got, want)
	}
}
