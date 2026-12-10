package bulkhead

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestIsolationSLO 注入不可恢复的上下文错误，并验证三项 SLO：
// 1. 隔离在 10 秒内生效；
// 2. 非故障请求成功率不低于 99.9%；
// 3. 故障期间内存增量不超过 128 MB。
func TestIsolationSLO(t *testing.T) {
	const (
		workers         = 8
		faultCtx        = 3
		healthyReqs     = 20000
		faultAffinityN  = 2000
		sloIsolationMax = 10 * time.Second
		sloSuccessFloor = 0.999
		sloMemMaxBytes  = 128 << 20
	)

	var fenceAt atomic.Int64
	d := New(Config{
		WorkerCount:      workers,
		WorkerQueueDepth: 256,
		DeferredCapacity: 8192,
		RestartDelay:     300 * time.Millisecond,
		OnFence: func(_ int, at time.Time) {
			fenceAt.Store(at.UnixNano())
		},
	})
	defer d.Shutdown()

	okTask := Task{Fn: func() (any, error) { return "ok", nil }}

	// 阶段一：故障前基线流量，确认服务正常。
	baselineOK, baselineFail := sendLoad(t, d, okTask, workers, 2000, 0)
	if baselineFail != 0 || baselineOK != 2000 {
		t.Fatalf("baseline expected 2000 ok, got ok=%d fail=%d", baselineOK, baselineFail)
	}

	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	// 阶段二：向 faultCtx 注入不可恢复错误，记录注入时刻。
	injectAt := time.Now()
	poison := Task{
		ContextID: faultCtx,
		Fn: func() (any, error) {
			panic(&FatalContextError{ContextID: faultCtx, Reason: "corrupted execution state"})
		},
	}
	pf, err := d.Submit(poison)
	if err != nil {
		t.Fatalf("poison submit rejected: %v", err)
	}
	if _, err := pf.Get(context.Background()); err == nil {
		t.Fatal("poison task expected error")
	}

	// SLO-1：围栏必须在 10 秒内生效。
	deadline := time.Now().Add(sloIsolationMax)
	for d.WorkerState(faultCtx) == "healthy" {
		if time.Now().After(deadline) {
			t.Fatalf("isolation not effective within %v", sloIsolationMax)
		}
		time.Sleep(time.Millisecond)
	}
	isolationLatency := time.Duration(fenceAt.Load() - injectAt.UnixNano())
	if isolationLatency > sloIsolationMax {
		t.Fatalf("isolation latency %v exceeds %v", isolationLatency, sloIsolationMax)
	}
	t.Logf("SLO-1 isolation effective in %v, worker=%s", isolationLatency, d.WorkerState(faultCtx))

	// 阶段三：故障后混合负载。
	//  - 非故障上下文：只路由到健康 worker，任何失败都违反隔离承诺。
	//  - 故障上下文：任务允许延后，最终由重启/其他健康 worker 完成。
	var healthyOK, healthyFail atomic.Int64
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		ok, fail := sendLoad(t, d, okTask, workers, healthyReqs, faultCtx)
		healthyOK.Store(int64(ok))
		healthyFail.Store(int64(fail))
	}()

	faultDone := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(faultDone)
		sendAffinityLoad(t, d, okTask, faultCtx, faultAffinityN)
	}()

	select {
	case <-faultDone:
	case <-time.After(15 * time.Second):
		t.Fatal("fault-context deferred tasks did not drain in time")
	}
	wg.Wait()

	// SLO-2：非故障请求成功率 >= 99.9%（这里期望 100%）。
	rate := float64(healthyOK.Load()) / float64(healthyReqs)
	if rate < sloSuccessFloor {
		t.Fatalf("SLO-2 healthy success rate %.5f below %.3f (ok=%d fail=%d)",
			rate, sloSuccessFloor, healthyOK.Load(), healthyFail.Load())
	}
	t.Logf("SLO-2 healthy success rate=%.5f (ok=%d fail=%d)", rate, healthyOK.Load(), healthyFail.Load())

	// 延后任务必须全部被重新派发完成，没有请求被静默丢弃。
	snap := d.Metrics()
	if snap.Deferred != snap.DeferredDrained {
		t.Fatalf("deferred mismatch: deferred=%d drained=%d", snap.Deferred, snap.DeferredDrained)
	}

	// SLO-3：内存增量 <= 128 MB。
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	growth := int64(memAfter.HeapAlloc) - int64(memBefore.HeapAlloc)
	if growth > sloMemMaxBytes {
		t.Fatalf("SLO-3 heap growth %d bytes exceeds %d", growth, sloMemMaxBytes)
	}
	t.Logf("SLO-3 heap growth=%d KB, deferred peak capacity bounded=%d, fences=%d fatalPanics=%d",
		growth/1024, d.cfg.DeferredCapacity, snap.Fences, snap.FatalPanics)

	// 故障 worker 应被重启并恢复服务。
	deadline = time.Now().Add(5 * time.Second)
	for d.WorkerState(faultCtx) == "faulted" {
		if time.Now().After(deadline) {
			t.Fatal("faulted worker was not restarted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d.HealthyWorkers() != workers {
		t.Fatalf("expected %d healthy workers after recovery, got %d", workers, d.HealthyWorkers())
	}
}
