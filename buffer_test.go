package tracing

import (
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"
)

func TestCapacityForBytesIsPowerOfTwoAndBounded(t *testing.T) {
	for _, budget := range []int{1024, 4096, 1 << 20, 64 << 20, 256 << 20} {
		cap := capacityForBytes(budget)
		if cap&(cap-1) != 0 {
			t.Fatalf("容量必须是 2 的幂, got %d", cap)
		}
		used := cap * uint64(unsafe.Sizeof(mpmcCell{}))
		if used > uint64(budget) {
			t.Fatalf("缓冲占用 %d 超过预算 %d", used, budget)
		}
	}
}

// TestBufferMemoryUnder256MB 验证 SLO：追踪缓冲内存不超过 256 MB。
func TestBufferMemoryUnder256MB(t *testing.T) {
	const limit256MB = 256 * 1024 * 1024
	rb := NewRingBuffer(limit256MB)
	if used := rb.MemoryBytes(); used > limit256MB {
		t.Fatalf("缓冲内存 %d 字节超过 256 MB", used)
	}
	t.Logf("256MB 预算下容量=%d 条, 实际占用=%.2f MB",
		rb.Capacity(), float64(rb.MemoryBytes())/1024/1024)

	// 缺省配置同样严格在红线内。
	def := NewRingBuffer(defaultBufferBytes)
	if def.MemoryBytes() > limit256MB {
		t.Fatal("默认缓冲超过 256 MB")
	}
}

func TestRingBufferFIFODropAndCount(t *testing.T) {
	rb := NewRingBuffer(1 << 15)
	cap := rb.Capacity()

	// 填满后继续写入应被丢弃并计数，且不阻塞。
	for i := uint64(0); i < cap*2; i++ {
		rec := Record{}
		putUint64(rec.SpanID[:], i)
		rb.Enqueue(rec)
	}
	if rb.Dropped() != cap {
		t.Fatalf("丢弃数 = %d, want %d", rb.Dropped(), cap)
	}
	if rb.Enqueued() != cap {
		t.Fatalf("入队数 = %d, want %d", rb.Enqueued(), cap)
	}

	// FIFO 顺序读出。
	for i := uint64(0); i < cap; i++ {
		rec, ok := rb.Dequeue()
		if !ok {
			t.Fatal("队列非空却出队失败")
		}
		if got := uint64FromBytes(rec.SpanID[:]); got != i {
			t.Fatalf("FIFO 顺序错乱: got %d want %d", got, i)
		}
	}
	if _, ok := rb.Dequeue(); ok {
		t.Fatal("空队列出队应失败")
	}
}

func TestRingBufferConcurrent(t *testing.T) {
	rb := NewRingBuffer(4 << 20)
	const producers = 8
	const perProducer = 20000

	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perProducer; i++ {
				rb.Enqueue(Record{})
			}
		}()
	}
	total := uint64(producers * perProducer)
	wg.Wait()
	if rb.Enqueued()+rb.Dropped() != total {
		t.Fatalf("生产守恒失败: 入队=%d 丢弃=%d 合计=%d 总数=%d",
			rb.Enqueued(), rb.Dropped(), rb.Enqueued()+rb.Dropped(), total)
	}
}

// TestRingBufferMPMC 在小容量、高竞争下验证多生产者多消费者守恒与无丢失。
func TestRingBufferMPMC(t *testing.T) {
	rb := NewRingBuffer(1 << 16)
	const producers = 6
	const consumers = 4
	const perProducer = 15000
	total := uint64(producers * perProducer)

	var pwg sync.WaitGroup
	var consumed atomic.Uint64
	stop := make(chan struct{})

	for p := 0; p < producers; p++ {
		pwg.Add(1)
		go func() {
			defer pwg.Done()
			for i := 0; i < perProducer; i++ {
				// 容量有限，满载时自旋重试，模拟真实反压重试。
				for !rb.Enqueue(Record{}) {
					runtimeYield()
				}
			}
		}()
	}

	var cwg sync.WaitGroup
	for c := 0; c < consumers; c++ {
		cwg.Add(1)
		go func() {
			defer cwg.Done()
			for {
				if _, ok := rb.Dequeue(); ok {
					consumed.Add(1)
					continue
				}
				select {
				case <-stop:
					// 退出前排空残余，避免漏统计。
					for {
						if _, ok := rb.Dequeue(); !ok {
							return
						}
						consumed.Add(1)
					}
				default:
					runtimeYield()
				}
			}
		}()
	}

	pwg.Wait()
	// 等待队列被消费到空，再停止消费者。
	for consumed.Load()+rb.Dropped() < total {
		runtimeYield()
	}
	close(stop)
	cwg.Wait()

	if consumed.Load() != total {
		t.Fatalf("MPMC 守恒失败: 消费=%d 总数=%d", consumed.Load(), total)
	}
	// 满载拒绝会体现在 dropped 计数，但生产者重试后无消息丢失；
	// dropped 仅代表背压次数，数据守恒由 consumed == total 保证。
	t.Logf("MPMC 满载背压拒绝次数=%d（重试后零丢失）", rb.Dropped())
}
