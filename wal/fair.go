package wal

import "sync"

type writerQueue struct {
	id      string
	entries []*Entry
	active  bool
}

// fairScheduler keeps one FIFO chunk queue per writer and rotates writer
// queues after every chunk. A large request's chunks therefore yield to other
// writers instead of occupying the worker until the whole request is logged.
type fairScheduler struct {
	mu       sync.Mutex
	ring     []*writerQueue
	byWriter map[string]*writerQueue
}

func (q *fairScheduler) Enqueue(entry *Entry) {
	q.mu.Lock()
	defer q.mu.Unlock()

	queue := q.byWriter[entry.Writer]
	if queue == nil {
		queue = &writerQueue{id: entry.Writer}
		q.byWriter[entry.Writer] = queue
	}
	queue.entries = append(queue.entries, entry)
	if !queue.active {
		queue.active = true
		q.ring = append(q.ring, queue)
	}
}

func (q *fairScheduler) Next() *Entry {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.ring) == 0 {
		return nil
	}
	queue := q.ring[0]
	q.ring = q.ring[1:]
	return queue.entries[0]
}

func (q *fairScheduler) Finish(entry *Entry) {
	q.mu.Lock()
	defer q.mu.Unlock()

	queue := q.byWriter[entry.Writer]
	if queue == nil {
		return
	}
	if len(queue.entries) > 0 && queue.entries[0] == entry {
		queue.entries = queue.entries[1:]
	}

	if len(queue.entries) == 0 {
		queue.active = false
		delete(q.byWriter, queue.id)
		return
	}
	q.ring = append(q.ring, queue)
}

func (q *fairScheduler) FailAll(err error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for _, queue := range q.byWriter {
		for _, entry := range queue.entries {
			entry.Request.notify(err)
		}
	}
	q.ring = nil
	q.byWriter = make(map[string]*writerQueue)
}

func (q *fairScheduler) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	total := 0
	for _, queue := range q.byWriter {
		total += len(queue.entries)
	}
	return total
}

func (q *fairScheduler) WriterCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.byWriter)
}
