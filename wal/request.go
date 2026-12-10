package wal

import (
	"sync"
	"time"
)

// Entry is one independently scheduled WAL chunk.
type Entry struct {
	Request *Request
	Writer  string
	Seq     uint64
	Index   uint32
	Frame   []byte
}

// Request is one Append call and its ordered chunks.
type Request struct {
	Writer     string
	Seq        uint64
	Entries    []*Entry
	EnqueuedAt time.Time

	writtenChunks int

	done sync.Once
	ch   chan error
}

func newRequest(writer string, seq uint64, payload []byte, chunkBytes int) (*Request, error) {
	if len(writer) == 0 || len(writer) > 65535 {
		return nil, ErrInvalidWriter
	}
	if chunkBytes <= 0 {
		chunkBytes = 32 << 10
	}
	if len(payload) > 1<<31-1 {
		return nil, ErrPayloadTooLarge
	}

	count := (len(payload) + chunkBytes - 1) / chunkBytes
	if count == 0 {
		count = 1
	}
	if count > 1<<31-1 {
		return nil, ErrPayloadTooLarge
	}

	request := &Request{
		Writer:     writer,
		Seq:        seq,
		EnqueuedAt: time.Now(),
		ch:         make(chan error, 1),
	}
	request.Entries = make([]*Entry, 0, count)

	for index := uint32(0); index < uint32(count); index++ {
		start := int(index) * chunkBytes
		end := start + chunkBytes
		if end > len(payload) {
			end = len(payload)
		}
		chunkData := payload[start:end]
		frame, err := encodeChunkFrame(
			writer, seq, index, uint32(count), uint32(len(payload)), chunkData,
		)
		if err != nil {
			return nil, err
		}
		request.Entries = append(request.Entries, &Entry{
			Request: request,
			Writer:  writer,
			Seq:     seq,
			Index:   index,
			Frame:   frame,
		})
	}
	return request, nil
}

func (r *Request) notify(err error) {
	r.done.Do(func() {
		r.ch <- err
		close(r.ch)
	})
}

func (r *Request) wait() error {
	return <-r.ch
}

func (r *Request) allChunksWritten() bool {
	return r.writtenChunks == len(r.Entries)
}
