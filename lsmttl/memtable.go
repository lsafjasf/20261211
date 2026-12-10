package lsmttl

import (
	"bytes"
	"math/rand"
	"sync"
)

const (
	skiplistMaxLevel = 20
	skiplistP        = 0.25
)

type skiplistNode struct {
	rec  *Record
	next []*skiplistNode
}

// Memtable 基于跳表,按 (key asc, seq desc) 排序。
type Memtable struct {
	mu     sync.RWMutex
	head   *skiplistNode
	level  int
	length int
	size   int64 // 近似字节数
	rnd    *rand.Rand
}

func NewMemtable() *Memtable {
	return &Memtable{
		head:  &skiplistNode{next: make([]*skiplistNode, skiplistMaxLevel)},
		level: 1,
		rnd:   rand.New(rand.NewSource(42)),
	}
}

func (m *Memtable) randomLevel() int {
	lvl := 1
	for lvl < skiplistMaxLevel && m.rnd.Float64() < skiplistP {
		lvl++
	}
	return lvl
}

// Put 插入或覆盖同 key 记录(同 key 保留 seq 最大者)。
func (m *Memtable) Put(r *Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var update [skiplistMaxLevel]*skiplistNode
	x := m.head
	for i := m.level - 1; i >= 0; i-- {
		for x.next[i] != nil && lessRecord(x.next[i].rec, r) {
			x = x.next[i]
		}
		update[i] = x
	}
	next := x.next[0]
	if next != nil && bytes.Equal(next.rec.Key, r.Key) {
		// 同 key:跳表中只保留最新版本
		delta := int64(recordHeaderSize+len(r.Key)+len(r.Value)) -
			int64(recordHeaderSize+len(next.rec.Key)+len(next.rec.Value))
		next.rec = r
		m.size += delta
		return
	}
	lvl := m.randomLevel()
	if lvl > m.level {
		for i := m.level; i < lvl; i++ {
			update[i] = m.head
		}
		m.level = lvl
	}
	n := &skiplistNode{rec: r, next: make([]*skiplistNode, lvl)}
	for i := 0; i < lvl; i++ {
		n.next[i] = update[i].next[i]
		update[i].next[i] = n
	}
	m.length++
	m.size += int64(recordHeaderSize + len(r.Key) + len(r.Value))
}

// Get 返回 key 的最新记录,未找到返回 nil。
func (m *Memtable) Get(key []byte) *Record {
	m.mu.RLock()
	defer m.mu.RUnlock()
	x := m.head
	for i := m.level - 1; i >= 0; i-- {
		for x.next[i] != nil && string(x.next[i].rec.Key) < string(key) {
			x = x.next[i]
		}
	}
	x = x.next[0]
	if x != nil && bytes.Equal(x.rec.Key, key) {
		return x.rec
	}
	return nil
}

func (m *Memtable) Len() int    { m.mu.RLock(); defer m.mu.RUnlock(); return m.length }
func (m *Memtable) Size() int64 { m.mu.RLock(); defer m.mu.RUnlock(); return m.size }

// Iterator 按序遍历全部记录。
func (m *Memtable) Iterator() *MemtableIterator {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var recs []*Record
	for x := m.head.next[0]; x != nil; x = x.next[0] {
		recs = append(recs, x.rec)
	}
	return &MemtableIterator{recs: recs}
}

type MemtableIterator struct {
	recs []*Record
	idx  int
}

func (it *MemtableIterator) Next() bool {
	it.idx++
	return it.idx <= len(it.recs)
}

func (it *MemtableIterator) Record() *Record { return it.recs[it.idx-1] }
