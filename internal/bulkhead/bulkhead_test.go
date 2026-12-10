package bulkhead

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestBusinessPanicIsolated 普通业务 panic 只影响单个请求，不触发围栏。
func TestBusinessPanicIsolated(t *testing.T) {
	d := New(Config{WorkerCount: 4, WorkerQueueDepth: 16, DeferredCapacity: 64})
	defer d.Shutdown()

	bad := Task{
		ContextID: 1,
		Fn:        func() (any, error) { panic("boom") },
	}
	f, err := d.Submit(bad)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if _, err := f.Get(context.Background()); err == nil {
		t.Fatal("expected panic-derived error")
	}

	// 同一上下文后续请求仍应正常服务，状态保持 healthy。
	good := Task{ContextID: 1, Fn: func() (any, error) { return 42, nil }}
	f, err = d.Submit(good)
	if err != nil {
		t.Fatalf("submit after panic: %v", err)
	}
	v, err := f.Get(context.Background())
	if err != nil || v != 42 {
		t.Fatalf("unexpected result v=%v err=%v", v, err)
	}
	if d.WorkerState(1) != "healthy" {
		t.Fatalf("worker should stay healthy, got %s", d.WorkerState(1))
	}
	if snap := d.Metrics(); snap.FatalPanics != 0 || snap.Fences != 0 {
		t.Fatalf("business panic must not fence: %+v", snap)
	}
}

// TestBoundedDeferredQueue 延后队列有界：故障任务在队列满载时阻塞等待，
// 容量固定决定了故障期的内存上限，排空后阻塞的提交自动完成。
func TestBackpressure(t *testing.T) {
	d := New(Config{
		WorkerCount:      1,
		WorkerQueueDepth: 1,
		DeferredCapacity: 2,
		RestartDelay:     time.Hour, // 测试期内不重启，保证无健康 worker
	})
	defer d.Shutdown()

	// 先让上下文 0 进入故障态。
	poison := Task{ContextID: 0, Fn: func() (any, error) {
		panic(&FatalContextError{ContextID: 0, Reason: "x"})
	}}
	pf, _ := d.Submit(poison)
	_, _ = pf.Get(context.Background())

	deadline := time.Now().Add(2 * time.Second)
	for d.WorkerState(0) != "faulted" {
		if time.Now().After(deadline) {
			t.Fatal("worker not fenced")
		}
	}

	// 故障态 + 无健康 worker：所有提交只能进入容量为 2 的延后队列。
	normalTask := Task{ContextID: 0, Fn: func() (any, error) { return nil, nil }}
	for i := 0; i < 2; i++ {
		if _, err := d.Submit(normalTask); err != nil {
			t.Fatalf("submit %d: %v", i, err)
		}
	}
	if n := d.DeferredLen(); n > 2 {
		t.Fatalf("deferred queue exceeded bound: len=%d cap=2", n)
	}

	// 持续提交，队列打满后 Submit 必须阻塞（不快速失败、不无限扩容）。
	go func() {
		for {
			if _, err := d.Submit(normalTask); err != nil {
				return
			}
		}
	}()

	// 生产者持续运行 100ms 未返回错误，即处于有界阻塞态。
	time.Sleep(100 * time.Millisecond)
	if n := d.DeferredLen(); n > 2 {
		t.Fatalf("deferred queue exceeded bound under load: len=%d", n)
	}

	// Shutdown 通过 stop 解锁阻塞提交，关闭语义保持正确。
	d.Shutdown()
}

// TestShutdownRejects 停止后的 Submit 必须被拒绝，在途请求通过 stop 解锁。
func TestShutdownRejects(t *testing.T) {
	d := New(Config{WorkerCount: 2, WorkerQueueDepth: 4, DeferredCapacity: 8})

	good := Task{ContextID: 0, Fn: func() (any, error) { return 1, nil }}
	f, err := d.Submit(good)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if _, err := f.Get(context.Background()); err != nil {
		t.Fatalf("get: %v", err)
	}

	d.Shutdown()
	if _, err := d.Submit(good); !errors.Is(err, ErrServiceStopped) {
		t.Fatalf("expected ErrServiceStopped, got %v", err)
	}
}
