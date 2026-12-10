package sls

import (
	"bytes"
	"math/rand"
	"runtime"
	"testing"
)

func TestFourMiBChunks(t *testing.T) {
	item := bytes.Repeat([]byte{0xa5}, int(MaxItemBytes))
	item[0], item[1], item[2], item[3] = magicBytes[0], magicBytes[1], magicBytes[2], magicBytes[3]
	item[len(item)-4], item[len(item)-3], item[len(item)-2], item[len(item)-1] = 0xff, 0xff, 0xff, 0xff
	frame := mustFrame(t, [][]byte{item, []byte("tail")}, Limits{})
	want := []List{{Items: [][]byte{item, []byte("tail")}}}

	sizes := []int{
		1, 2, 3, 4, 5, 7, 8, 11, 13, 31, 32, 255, 256, 4095, 4096,
		65535, 65536, 1 << 20, 4 << 20, len(frame),
	}
	for _, size := range sizes {
		got, problems := collectChunks(frame, []int{size}, Limits{})
		if len(problems) != 0 || !equalLists(got, want) {
			t.Fatalf("chunk %d: lists=%s problems=%s", size,
				summarizeLists(got), summarizeProblems(problems))
		}
	}
}

func TestLargeFrameSplitPoints(t *testing.T) {
	item := bytes.Repeat([]byte{0x5a}, 300_000)
	frame := mustFrame(t, [][]byte{item}, Limits{})
	bodyEnd := frameBodyEnd(frame)
	points := []int{
		0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13,
		300_000, 300_001, 300_004, bodyEnd - 5, bodyEnd - 4,
		bodyEnd - 1, bodyEnd, bodyEnd + 1, bodyEnd + 2, bodyEnd + 3,
		len(frame) - 1, len(frame),
	}
	want := []List{{Items: [][]byte{item}}}
	for _, cut := range points {
		if cut < 0 || cut > len(frame) {
			continue
		}
		got, problems := collectChunks(frame, []int{cut, len(frame) - cut, 7}, Limits{})
		if len(problems) != 0 || !equalLists(got, want) {
			t.Fatalf("cut %d: lists=%s problems=%s", cut,
				summarizeLists(got), summarizeProblems(problems))
		}
	}
}

func TestRandomChunkInvariance(t *testing.T) {
	rng := rand.New(rand.NewSource(20261211))
	var stream []byte
	var want []List
	for i := 0; i < 200; i++ {
		n := rng.Intn(6)
		items := make([][]byte, n)
		for j := range items {
			size := rng.Intn(300)
			items[j] = make([]byte, size)
			rng.Read(items[j])
		}
		stream = append(stream, mustFrame(t, items, Limits{})...)
		want = append(want, List{Items: items})
	}
	for trial := 0; trial < 100; trial++ {
		sizes := make([]int, 1+rng.Intn(33))
		for i := range sizes {
			sizes[i] = 1 + rng.Intn(155)
		}
		got, problems := collectChunks(stream, sizes, Limits{})
		if len(problems) != 0 || !equalLists(got, want) {
			t.Fatalf("trial %d chunks %v: lists=%s problems=%s", trial, sizes,
				summarizeLists(got), summarizeProblems(problems))
		}
	}
}

func TestMemoryBoundedByOneItem(t *testing.T) {
	if testing.Short() {
		t.Skip("streams 32 MiB")
	}
	const itemCount = 8
	itemLen := int(MaxItemBytes) - 8
	bodyLen := uint32(itemCount * (4 + itemLen))

	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	itemEvents := 0
	dec := NewDecoder(func(e Event) error {
		if e.Type == EventItem {
			itemEvents++
		}
		return nil
	}, Limits{})

	var head [8]byte
	put32(head[0:4], Magic)
	put32(head[4:8], bodyLen)
	if err := dec.Feed(head[:]); err != nil {
		t.Fatal(err)
	}
	item := bytes.Repeat([]byte{0x3c}, itemLen)
	var lenbuf [4]byte
	put32(lenbuf[:], uint32(itemLen))
	peak := base.HeapAlloc
	for i := 0; i < itemCount; i++ {
		if err := dec.Feed(lenbuf[:]); err != nil {
			t.Fatal(err)
		}
		for off := 0; off < len(item); off += 1 << 20 {
			end := off + 1<<20
			if end > len(item) {
				end = len(item)
			}
			if err := dec.Feed(item[off:end]); err != nil {
				t.Fatal(err)
			}
			if off%(4<<20) == 0 {
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > peak {
					peak = m.HeapAlloc
				}
			}
		}
	}
	if err := dec.Feed(sentinelBytes[:]); err != nil {
		t.Fatal(err)
	}
	if err := dec.Finish(); err != nil {
		t.Fatal(err)
	}
	if itemEvents != itemCount {
		t.Fatalf("got %d items, want %d", itemEvents, itemCount)
	}
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > peak {
		peak = after.HeapAlloc
	}
	t.Logf("peak heap while decoding a %d-byte list: %d bytes", bodyLen+12, peak)
	if peak > 64<<20 {
		t.Fatalf("peak heap %d bytes exceeds 64 MiB", peak)
	}
}

func TestMemoryBoundedLongStream(t *testing.T) {
	if testing.Short() {
		t.Skip("streams 128 MiB")
	}
	items := make([][]byte, 8)
	for i := range items {
		items[i] = bytes.Repeat([]byte{byte(i)}, 64)
	}
	frame := mustFrame(t, items, Limits{})
	const chunkSize = 64 << 10
	const listCount = 200000
	total := listCount * len(frame)
	chunk := make([]byte, chunkSize)
	pos := 0
	sent := 0

	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	lists := 0
	problems := 0
	firstProblem := ""
	dec := NewDecoder(func(e Event) error {
		if e.Type == EventListEnd {
			lists++
			if e.Err != ErrNone {
				problems++
				if firstProblem == "" {
					firstProblem = e.Err.String()
				}
			}
		}
		return nil
	}, Limits{})
	peak := base.HeapAlloc
	for sent < total {
		n := chunkSize
		if total-sent < n {
			n = total - sent
		}
		for i := 0; i < n; i++ {
			chunk[i] = frame[pos]
			pos++
			if pos == len(frame) {
				pos = 0
			}
		}
		if err := dec.Feed(chunk[:n]); err != nil {
			t.Fatal(err)
		}
		sent += n
		if sent%(64*chunkSize) == 0 {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak {
				peak = m.HeapAlloc
			}
		}
	}
	if err := dec.Finish(); err != nil {
		t.Fatal(err)
	}
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > peak {
		peak = after.HeapAlloc
	}
	t.Logf("frame=%d decoded %d lists (%d problems) from %d MiB, peak heap %d bytes",
		len(frame), lists, problems, total>>20, peak)
	if firstProblem != "" {
		t.Logf("first problem: %s", firstProblem)
	}
	if lists != listCount {
		t.Fatalf("decoded %d lists, want %d", lists, listCount)
	}
	if problems != 0 {
		t.Fatalf("unexpected problems: %d", problems)
	}
	if peak > 64<<20 {
		t.Fatalf("peak heap %d bytes exceeds 64 MiB", peak)
	}
}
