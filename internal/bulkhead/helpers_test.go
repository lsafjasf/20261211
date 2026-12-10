package bulkhead

import (
	"context"
	"sync"
	"testing"
)

// sendLoad 向除 skipCtx 之外的上下文均匀发送 n 个请求，返回成功/失败计数。
func sendLoad(t *testing.T, d *Dispatcher, task Task, workers, n, skipCtx int) (ok, fail int) {
	t.Helper()
	futures := make([]Future, 0, n)
	ctxID := 0
	for i := 0; i < n; i++ {
		if ctxID == skipCtx {
			ctxID = (ctxID + 1) % workers
		}
		task.ContextID = ctxID
		f, err := d.Submit(task)
		if err != nil {
			fail++
			continue
		}
		futures = append(futures, f)
		ctxID = (ctxID + 1) % workers
	}
	for _, f := range futures {
		if _, err := f.Get(context.Background()); err != nil {
			fail++
		} else {
			ok++
		}
	}
	return ok, fail
}

// sendAffinityLoad 向指定上下文（可能正处于故障态）发送请求。
// 这些请求允许被延后，但最终必须全部成功完成。
func sendAffinityLoad(t *testing.T, d *Dispatcher, task Task, ctxID, n int) {
	t.Helper()
	task.ContextID = ctxID
	futures := make([]Future, 0, n)
	for i := 0; i < n; i++ {
		f, err := d.Submit(task)
		if err != nil {
			t.Fatalf("affinity submit rejected: %v", err)
		}
		futures = append(futures, f)
	}
	var wg sync.WaitGroup
	for _, f := range futures {
		wg.Add(1)
		go func(f Future) {
			defer wg.Done()
			if _, err := f.Get(context.Background()); err != nil {
				t.Errorf("deferred affinity task failed: %v", err)
			}
		}(f)
	}
	wg.Wait()
}
