package wal

import "testing"

func requestChunks(t *testing.T, writer string, seq uint64, size, chunkBytes int) *Request {
	t.Helper()
	request, err := newRequest(writer, seq, make([]byte, size), chunkBytes)
	if err != nil {
		t.Fatalf("newRequest: %v", err)
	}
	return request
}

func drainScheduler(t *testing.T, q Scheduler) {
	t.Helper()
	for q.Len() > 0 {
		chunk := q.Next()
		if chunk == nil {
			t.Fatal("scheduler reported chunks but Next returned nil")
		}
		q.Finish(chunk)
	}
}

func TestFairSchedulerRotatesWritersAfterChunk(t *testing.T) {
	q := &fairScheduler{byWriter: make(map[string]*writerQueue)}
	large := requestChunks(t, "large", 1, 200, 32)
	small := requestChunks(t, "small", 2, 4, 64)

	for _, chunk := range large.Entries {
		q.Enqueue(chunk)
	}
	q.Enqueue(small.Entries[0])

	first := q.Next()
	if first != large.Entries[0] || first.Index != 0 {
		t.Fatalf("first chunk = %p index %d, want large chunk 0", first, first.Index)
	}
	q.Finish(first)

	second := q.Next()
	if second != small.Entries[0] {
		t.Fatalf("second chunk = %p, want small chunk %p", second, small.Entries[0])
	}
	q.Finish(second)

	third := q.Next()
	if third != large.Entries[1] || third.Index != 1 {
		t.Fatalf("third chunk = %p index %d, want large chunk 1", third, third.Index)
	}
	q.Finish(third)

	drainScheduler(t, q)
	if q.Len() != 0 || q.WriterCount() != 0 {
		t.Fatalf("scheduler not drained: chunks=%d writers=%d", q.Len(), q.WriterCount())
	}
}

func TestFairSchedulerServesEverySmallWriterBeforeBigNextChunk(t *testing.T) {
	q := &fairScheduler{byWriter: make(map[string]*writerQueue)}
	big := requestChunks(t, "big", 1, 1<<20, 64<<10)
	q.Enqueue(big.Entries[0])
	for _, chunk := range big.Entries[1:] {
		q.Enqueue(chunk)
	}

	const smallWriters = 16
	smalls := make([]*Request, smallWriters)
	for i := range smalls {
		writer := "small-" + string(rune('a'+i))
		smalls[i] = requestChunks(t, writer, uint64(i+2), 4, 64)
		q.Enqueue(smalls[i].Entries[0])
	}

	bigFirst := q.Next()
	if bigFirst != big.Entries[0] {
		t.Fatal("first turn should serve big writer")
	}
	q.Finish(bigFirst)

	for i, request := range smalls {
		chunk := q.Next()
		if chunk != request.Entries[0] {
			t.Fatalf("small writer %d chunk = %p, want %p", i, chunk, request.Entries[0])
		}
		q.Finish(chunk)
	}

	next := q.Next()
	if next != big.Entries[1] {
		t.Fatalf("next big chunk = %p index %v, want %p index 1", next, next.Index, big.Entries[1])
	}
	q.Finish(next)
	drainScheduler(t, q)
}

func TestFIFOSchedulerPreservesChunkOrderAndCompletes(t *testing.T) {
	q := &fifoScheduler{}
	big := requestChunks(t, "big", 1, 512<<10, 64<<10)
	for _, chunk := range big.Entries {
		q.Enqueue(chunk)
	}

	for index, expected := range big.Entries {
		chunk := q.Next()
		if chunk != expected || chunk.Index != uint32(index) {
			t.Fatalf("chunk %d = %p index %v", index, chunk, chunk.Index)
		}
		q.Finish(chunk)
	}
	if q.Len() != 0 {
		t.Fatalf("FIFO remains %d chunks", q.Len())
	}
}
