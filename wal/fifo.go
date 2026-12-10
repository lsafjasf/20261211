package wal

import "sync"

type fifoScheduler struct {
	mu      sync.Mutex
	entries []*Entry
}

func (q *fifoScheduler) Enqueue(entry *Entry) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.entries = append(q.entries, entry)
}

func (q *fifoScheduler) Next() *Entry {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.entries) == 0 {
		return nil
	}
	return q.entries[0]
}

func (q *fifoScheduler) Finish(entry *Entry) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.entries) > 0 && q.entries[0] == entry {
		q.entries = q.entries[1:]
	}
}

func (q *fifoScheduler) FailAll(err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, entry := range q.entries {
		entry.Request.notify(err)
	}
	q.entries = nil
}

func (q *fifoScheduler) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.entries)
}

func (q *fifoScheduler) WriterCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	seen := make(map[string]struct{})
	for _, entry := range q.entries {
		seen[entry.Writer] = struct{}{}
	}
	return len(seen)
}
