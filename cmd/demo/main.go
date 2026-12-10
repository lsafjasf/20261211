// 演示局部隔离模式：向服务注入不可恢复的上下文错误，
// 观察围栏生效耗时、健康上下文成功率和内存增量。
package main

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/example/bulkhead/internal/bulkhead"
)

func main() {
	const (
		workers  = 8
		faultCtx = 3
	)

	var fenceAt atomic.Int64
	d := bulkhead.New(bulkhead.Config{
		WorkerCount:      workers,
		WorkerQueueDepth: 256,
		DeferredCapacity: 8192,
		RestartDelay:     2 * time.Second,
		OnFence: func(id int, at time.Time) {
			fenceAt.Store(at.UnixNano())
			fmt.Printf("[fence] context %d fenced at %s\n", id, at.Format(time.RFC3339Nano))
		},
	})

	okTask := bulkhead.Task{Fn: func() (any, error) { return "ok", nil }}

	fmt.Println("== 阶段 1：故障前基线流量 ==")
	fire(d, okTask, workers, 5000, -1)

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	fmt.Println("== 阶段 2：注入不可恢复上下文错误 ==")
	injectAt := time.Now()
	poison := bulkhead.Task{
		ContextID: faultCtx,
		Fn: func() (any, error) {
			panic(&bulkhead.FatalContextError{ContextID: faultCtx, Reason: "corrupted state"})
		},
	}
	pf, _ := d.Submit(poison)
	_, _ = pf.Get(context.Background())

	for d.WorkerState(faultCtx) == "healthy" {
		time.Sleep(time.Millisecond)
	}
	latency := time.Duration(fenceAt.Load() - injectAt.UnixNano())
	fmt.Printf("隔离生效耗时: %v (SLO <= 10s)\n", latency)

	fmt.Println("== 阶段 3：故障后混合负载 ==")
	var wg sync.WaitGroup
	var healthyOK, healthyFail atomic.Int64
	wg.Add(2)
	go func() {
		defer wg.Done()
		ok, fail := fireCounters(d, okTask, workers, 30000, faultCtx)
		healthyOK.Store(int64(ok))
		healthyFail.Store(int64(fail))
	}()
	go func() {
		defer wg.Done()
		fireCounters(d, withCtx(okTask, faultCtx), workers, 3000, -1)
	}()
	wg.Wait()

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	snap := d.Metrics()
	rate := float64(healthyOK.Load()) / float64(healthyOK.Load()+healthyFail.Load())

	// 等待故障 worker 冷却重启完成。
	deadline := time.Now().Add(5 * time.Second)
	for d.WorkerState(faultCtx) == "faulted" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	fmt.Println()
	fmt.Println("== SLO 结果 ==")
	fmt.Printf("1. 隔离生效: %v <= 10s        -> %v\n", latency, latency <= 10*time.Second)
	fmt.Printf("2. 健康请求成功率: %.5f >= 0.999 -> %v (ok=%d fail=%d)\n",
		rate, rate >= 0.999, healthyOK.Load(), healthyFail.Load())
	fmt.Printf("3. 堆内存增量: %.2f MB <= 128 MB -> %v\n",
		float64(after.HeapAlloc-before.HeapAlloc)/(1<<20),
		after.HeapAlloc-before.HeapAlloc <= 128<<20)
	fmt.Printf("延后任务: %d 提交 / %d 已重新派发；围栏次数=%d；致命panic=%d\n",
		snap.Deferred, snap.DeferredDrained, snap.Fences, snap.FatalPanics)
	fmt.Printf("最终 worker 状态: %d/%d 健康, faultCtx=%s\n",
		d.HealthyWorkers(), workers, d.WorkerState(faultCtx))

	d.Shutdown()
}

func withCtx(t bulkhead.Task, ctx int) bulkhead.Task {
	t.ContextID = ctx
	return t
}

func fire(d *bulkhead.Dispatcher, task bulkhead.Task, workers, n, skip int) {
	fireCounters(d, task, workers, n, skip)
}

func fireCounters(d *bulkhead.Dispatcher, task bulkhead.Task, workers, n, skip int) (ok, fail int) {
	ctx := 0
	futures := make([]bulkhead.Future, 0, n)
	for i := 0; i < n; i++ {
		if ctx == skip {
			ctx = (ctx + 1) % workers
		}
		task.ContextID = ctx
		f, err := d.Submit(task)
		if err != nil {
			fail++
		} else {
			futures = append(futures, f)
		}
		ctx = (ctx + 1) % workers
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
