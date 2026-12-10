package seqalloc

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func BenchmarkAllocateParallel(b *testing.B) {
	delay := func(Op) time.Duration { return 50 * time.Microsecond }
	a := NewMemoryReplica(ReplicaOptions{Initial: initialSnapshot(), Delay: delay})
	c := NewMemoryReplica(ReplicaOptions{Initial: initialSnapshot(), Delay: delay})
	alloc, err := New(a, c, Options{MaxBatch: 512, BatchDelay: time.Millisecond})
	if err != nil {
		b.Fatal(err)
	}
	defer alloc.Close()

	var requestID atomic.Uint64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			id := "bench-" + strconv.FormatUint(requestID.Add(1), 10)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			if _, err := alloc.Allocate(ctx, id); err != nil {
				cancel()
				b.Error(err)
				return
			}
			cancel()
		}
	})
}
