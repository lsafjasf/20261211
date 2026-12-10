// Package bulkhead 提供按执行上下文（context/线程）隔离的任务执行服务。
//
// 当某个执行上下文发生不可恢复错误时，调度器在秒级内将其围栏
// (fence)：该上下文的后续任务进入有界延后队列，其他上下文的请求
// 仍然由健康 worker 正常处理，错误不会跨上下文扩散。
package bulkhead

import (
	"context"
	"errors"
)

var (
	// ErrServiceStopped 服务已停止，不再接收请求。
	ErrServiceStopped = errors.New("bulkhead: service stopped")
	// ErrDeferredQueueFull 延后队列已满的哨兵错误。当前 Submit 采用有界
	// 阻塞背压而不是快速失败，该错误保留给未来显式非阻塞 API 使用。
	ErrDeferredQueueFull = errors.New("bulkhead: deferred queue full")
)

// FatalContextError 由任务在执行上下文不可恢复时 panic 抛出。
// worker 捕获到该错误后会触发对应上下文的围栏流程。
type FatalContextError struct {
	ContextID int
	Reason    string
}

func (e *FatalContextError) Error() string {
	return "bulkhead: fatal context error, ctx=" + itoa(e.ContextID) + ", reason=" + e.Reason
}

// Task 是一次可执行请求。
type Task struct {
	// ContextID 标识请求归属的执行上下文（线程/租户/分区）。
	ContextID int
	// Fn 业务逻辑。若执行上下文损坏，Fn 应 panic *FatalContextError。
	Fn func() (any, error)
}

// Result 是任务完成后的结果，通过 Future 返回。
type Result struct {
	Value any
	Err   error
}

// Future 代表一次异步任务的完成通知。
type Future struct {
	ch chan Result
}

func newFuture() Future {
	return Future{ch: make(chan Result, 1)}
}

// Get 阻塞等待结果，ctx 取消时返回 ctx.Err()。
func (f Future) Get(ctx context.Context) (any, error) {
	select {
	case r := <-f.ch:
		return r.Value, r.Err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f Future) resolve(r Result) {
	select {
	case f.ch <- r:
	default:
	}
}

// queuedTask 是调度器内部的调度单元。
type queuedTask struct {
	task   Task
	future Future
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
