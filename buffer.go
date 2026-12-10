package tracing

import (
	"sync/atomic"
	"unsafe"
)

// mpmcCell 为环形队列单元，sequence 用于无锁多生产者/多消费者协调。
type mpmcCell struct {
	sequence uint64
	data     Record
}

// RingBuffer 为定长有界 MPMC 环形队列（Dmitry Vyukov 算法）。
// 容量在构造时按字节上限推导并一次性分配，运行期不再扩容，
// 因此缓冲内存严格有界；满载时 Enqueue 立即失败而非阻塞或增长。
type RingBuffer struct {
	cells      []mpmcCell
	mask       uint64
	capacity   uint64
	enqueuePos atomic.Uint64
	dequeuePos atomic.Uint64

	dropped  atomic.Uint64
	enqueued atomic.Uint64
}

// recordSize 为单条记录的静态体积，用于由字节预算推导容量。
var recordSize = unsafe.Sizeof(Record{})

// capacityForBytes 将字节预算换算为不小于 1 的 2 的幂容量，
// 并保证 cells 总占用不超过预算。
func capacityForBytes(bufferBytes int) uint64 {
	if bufferBytes <= 0 {
		bufferBytes = defaultBufferBytes
	}
	cellSize := unsafe.Sizeof(mpmcCell{})
	raw := uint64(bufferBytes) / uint64(cellSize)
	if raw < 1 {
		raw = 1
	}
	// 向下取整到 2 的幂，确保 mask 可用。
	capacity := uint64(1)
	for capacity<<1 <= raw {
		capacity <<= 1
	}
	return capacity
}

// NewRingBuffer 按缓冲字节上限构造环形队列。
func NewRingBuffer(bufferBytes int) *RingBuffer {
	capacity := capacityForBytes(bufferBytes)
	rb := &RingBuffer{
		cells:    make([]mpmcCell, capacity),
		mask:     capacity - 1,
		capacity: capacity,
	}
	for i := range rb.cells {
		rb.cells[i].sequence = uint64(i)
	}
	return rb
}

// Enqueue 非阻塞入队。满载返回 false 并累计丢弃计数，绝不分配新内存。
func (rb *RingBuffer) Enqueue(rec Record) bool {
	cells := rb.cells
	mask := rb.mask
	pos := rb.enqueuePos.Load()
	for {
		cell := &cells[pos&mask]
		seq := atomic.LoadUint64(&cell.sequence)
		dif := int64(seq) - int64(pos)
		if dif == 0 {
			if rb.enqueuePos.CompareAndSwap(pos, pos+1) {
				cell.data = rec
				atomic.StoreUint64(&cell.sequence, pos+1)
				rb.enqueued.Add(1)
				return true
			}
		} else if dif < 0 {
			// 队列已满。
			rb.dropped.Add(1)
			return false
		} else {
			// 其他生产者已推进，重读位置。
			pos = rb.enqueuePos.Load()
		}
	}
}

// Dequeue 非阻塞出队，队空时返回 false。
func (rb *RingBuffer) Dequeue() (Record, bool) {
	cells := rb.cells
	mask := rb.mask
	pos := rb.dequeuePos.Load()
	for {
		cell := &cells[pos&mask]
		seq := atomic.LoadUint64(&cell.sequence)
		dif := int64(seq) - int64(pos+1)
		if dif == 0 {
			if rb.dequeuePos.CompareAndSwap(pos, pos+1) {
				rec := cell.data
				atomic.StoreUint64(&cell.sequence, pos+mask+1)
				return rec, true
			}
		} else if dif < 0 {
			return Record{}, false
		} else {
			pos = rb.dequeuePos.Load()
		}
	}
}

// Dropped 返回因满载而丢弃的记录总数。
func (rb *RingBuffer) Dropped() uint64 { return rb.dropped.Load() }

// Enqueued 返回成功入队的记录总数。
func (rb *RingBuffer) Enqueued() uint64 { return rb.enqueued.Load() }

// Capacity 返回队列容量（条数）。
func (rb *RingBuffer) Capacity() uint64 { return rb.capacity }

// MemoryBytes 返回缓冲实际占用的字节数。
func (rb *RingBuffer) MemoryBytes() uint64 {
	return rb.capacity * uint64(unsafe.Sizeof(mpmcCell{}))
}
