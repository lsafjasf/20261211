package sls

import (
	"bytes"
	"testing"
)

func chunkPatterns(n int) [][]int {
	patterns := [][]int{{1}, {2}, {3}, {4}, {5}, {7}, {8}, {11}, {13}, {64}, {255}, {256}, {1024}, {4096}}
	for i := 0; i <= n && i <= 128; i++ {
		patterns = append(patterns, []int{i, n - i})
	}
	patterns = append(patterns, []int{1, 2, 3, 5, 8, 13, 21, 34}, []int{4096, 1, 17, 3})
	return patterns
}

func checkAllChunks(t *testing.T, data []byte, wantLists []List, wantProblems []Problem) {
	t.Helper()
	for _, sizes := range chunkPatterns(len(data)) {
		if len(sizes) == 2 && sizes[0] <= 0 {
			sizes = []int{1, len(data)}
		}
		gotLists, gotProblems := collectChunks(data, sizes, Limits{})
		if !equalLists(gotLists, wantLists) || !equalProblems(gotProblems, wantProblems) {
			t.Fatalf("chunks %v\n lists: %s\nprobs: %s\nwant lists: %s\nwant probs: %s",
				sizes, summarizeLists(gotLists), summarizeProblems(gotProblems),
				summarizeLists(wantLists), summarizeProblems(wantProblems))
		}
	}
}

func equalLists(a, b []List) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if len(a[i].Items) != len(b[i].Items) {
			return false
		}
		for j := range a[i].Items {
			if !bytes.Equal(a[i].Items[j], b[i].Items[j]) {
				return false
			}
		}
	}
	return true
}

func equalProblems(a, b []Problem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func summarizeLists(lists []List) string {
	var b bytes.Buffer
	for i, l := range lists {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString("[")
		for j, item := range l.Items {
			if j > 0 {
				b.WriteByte(',')
			}
			if len(item) > 16 {
				b.WriteString("long")
			} else {
				b.Write(item)
			}
		}
		b.WriteString("]")
	}
	return b.String()
}

func summarizeProblems(problems []Problem) string {
	var b bytes.Buffer
	for i, p := range problems {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(p.Kind.String())
	}
	return b.String()
}

func TestMissingTerminator(t *testing.T) {
	a := mustFrame(t, patternedItems(4), Limits{})
	b := mustFrame(t, [][]byte{[]byte("next")}, Limits{})
	wantB := List{Items: [][]byte{[]byte("next")}}

	checkAllChunks(t, withoutSentinel(a), nil,
		[]Problem{{List: 0, Kind: ErrMissingTerminator, Items: 4}})
	checkAllChunks(t, append(withoutSentinel(a), b...), []List{wantB},
		[]Problem{{List: 0, Kind: ErrMissingTerminator, Items: 4}})

	empty := mustFrame(t, nil, Limits{})
	checkAllChunks(t, append(withoutSentinel(empty), b...), []List{wantB},
		[]Problem{{List: 0, Kind: ErrMissingTerminator, Items: 0}})
}

func TestDuplicateTerminator(t *testing.T) {
	a := mustFrame(t, [][]byte{[]byte("a"), []byte("b")}, Limits{})
	b := mustFrame(t, [][]byte{[]byte("next")}, Limits{})
	wantB := List{Items: [][]byte{[]byte("next")}}

	checkAllChunks(t, withExtraSentinels(a, 1), nil,
		[]Problem{{List: 0, Kind: ErrDuplicateTerminator, Items: 2}})
	checkAllChunks(t, withExtraSentinels(a, 2), nil,
		[]Problem{{List: 0, Kind: ErrDuplicateTerminator, Items: 2}})
	checkAllChunks(t, append(withExtraSentinels(a, 3), b...), []List{wantB},
		[]Problem{{List: 0, Kind: ErrDuplicateTerminator, Items: 2}})

	stream := append(append([]byte{}, b...), withExtraSentinels(a, 1)...)
	stream = append(stream, b...)
	checkAllChunks(t, stream, []List{wantB, wantB},
		[]Problem{{List: 1, Kind: ErrDuplicateTerminator, Items: 2}})
}

func TestEveryTruncation(t *testing.T) {
	frame := mustFrame(t, patternedItems(100), Limits{})
	bodyEnd := frameBodyEnd(frame)
	for cut := 0; cut <= len(frame); cut++ {
		var wantLists []List
		var wantProblems []Problem
		switch {
		case cut == 0:
		case cut == len(frame):
			wantLists = []List{{Items: patternedItems(100)}}
		case cut == bodyEnd:
			wantProblems = []Problem{{List: 0, Kind: ErrMissingTerminator, Items: 6}}
		default:
			wantProblems = []Problem{{List: 0, Kind: ErrTruncatedTail}}
		}
		for _, size := range []int{1, 2, 3, 5, 8, 13, 64, len(frame)} {
			gotLists, gotProblems := collectChunks(frame[:cut], []int{size}, Limits{})
			ok := equalLists(gotLists, wantLists) && len(gotProblems) == len(wantProblems)
			if ok && len(wantProblems) > 0 {
				ok = gotProblems[0].List == wantProblems[0].List &&
					gotProblems[0].Kind == wantProblems[0].Kind
			}
			if !ok {
				t.Fatalf("cut %d/%d chunk %d: lists=%s problems=%s", cut, len(frame),
					size, summarizeLists(gotLists), summarizeProblems(gotProblems))
			}
		}
	}
}

func TestTruncatedBodyBeforeNextList(t *testing.T) {
	next := mustFrame(t, [][]byte{[]byte("survivor")}, Limits{})
	bad := append([]byte{}, magicBytes[:]...)
	bad = append(bad, 0, 0, 0, 100)
	stream := append(bad, next...)

	checkAllChunks(t, stream, []List{{Items: [][]byte{[]byte("survivor")}}},
		[]Problem{{List: 0, Kind: ErrTruncatedTail}})
}

func TestBodyMismatchBeforeNextList(t *testing.T) {
	next := mustFrame(t, [][]byte{[]byte("survivor")}, Limits{})
	bad := append([]byte{}, magicBytes[:]...)
	bad = append(bad, 0, 0, 0, 8)
	bad = append(bad, 0, 0, 0, 100)
	bad = append(bad, 0, 0, 0, 0)
	bad = append(bad, sentinelBytes[:]...)
	stream := append(bad, next...)

	checkAllChunks(t, stream, []List{{Items: [][]byte{[]byte("survivor")}}},
		[]Problem{{List: 0, Kind: ErrBodyMismatch}})
}

func TestBadMagicBeforeNextList(t *testing.T) {
	next := mustFrame(t, [][]byte{[]byte("survivor")}, Limits{})
	stream := append([]byte("junk-before-frame"), next...)

	checkAllChunks(t, stream, []List{{Items: [][]byte{[]byte("survivor")}}},
		[]Problem{{List: 0, Kind: ErrBadMagic}})
}

func TestMixedRecoverySequence(t *testing.T) {
	good1 := mustFrame(t, [][]byte{[]byte("one")}, Limits{})
	badMissing := mustFrame(t, [][]byte{[]byte("two")}, Limits{})
	good2 := mustFrame(t, [][]byte{[]byte("three")}, Limits{})
	badDuplicate := mustFrame(t, [][]byte{[]byte("four")}, Limits{})
	good3 := mustFrame(t, [][]byte{[]byte("five")}, Limits{})

	var stream []byte
	stream = append(stream, good1...)
	stream = append(stream, withoutSentinel(badMissing)...)
	stream = append(stream, good2...)
	stream = append(stream, withExtraSentinels(badDuplicate, 2)...)
	stream = append(stream, []byte("junk")...)
	stream = append(stream, good3...)

	checkAllChunks(t, stream,
		[]List{
			{Items: [][]byte{[]byte("one")}},
			{Items: [][]byte{[]byte("three")}},
			{Items: [][]byte{[]byte("five")}},
		},
		[]Problem{
			{List: 1, Kind: ErrMissingTerminator, Items: 1},
			{List: 3, Kind: ErrDuplicateTerminator, Items: 1},
			{List: 4, Kind: ErrBadMagic},
		})
}
