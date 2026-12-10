package memtable

import (
	"sync"
	"sync/atomic"
)

type entry struct {
	seq     uint64
	value   []byte
	deleted bool
}

// table is a generation-local mutable map. The engine serializes writers, but
// readers may run concurrently with an active generation.
type table struct {
	id uint64

	mu     sync.RWMutex
	data   map[string]entry
	size   atomic.Int64
	maxSeq atomic.Uint64
}

func newTable(id uint64) *table {
	return &table{id: id, data: make(map[string]entry)}
}

func (t *table) put(key string, value []byte, seq uint64, deleted bool) {
	t.mu.Lock()
	old, ok := t.data[key]
	if ok {
		t.size.Add(int64(len(key) + len(old.value)))
	}
	valueCopy := append([]byte(nil), value...)
	t.data[key] = entry{seq: seq, value: valueCopy, deleted: deleted}
	t.size.Add(int64(len(key) + len(valueCopy)))
	if seq > t.maxSeq.Load() {
		t.maxSeq.Store(seq)
	}
	t.mu.Unlock()
}

func (t *table) get(key string) (entry, bool) {
	t.mu.RLock()
	e, ok := t.data[key]
	t.mu.RUnlock()
	return e, ok
}

func (t *table) bytes() int64 {
	return t.size.Load()
}

func (t *table) snapshot() map[string]entry {
	t.mu.RLock()
	out := make(map[string]entry, len(t.data))
	for k, v := range t.data {
		out[k] = v
	}
	t.mu.RUnlock()
	return out
}
