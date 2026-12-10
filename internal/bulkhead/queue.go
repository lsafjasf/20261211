package bulkhead

// deferredQueue 是有界的延后任务队列（舱壁的第二道隔离）。
// 容量固定，内存占用可预测，避免故障上下文无限堆积拖垮进程。
type deferredQueue struct {
	tasks chan queuedTask
}

func newDeferredQueue(capacity int) *deferredQueue {
	return &deferredQueue{tasks: make(chan queuedTask, capacity)}
}

// Enqueue 阻塞入队；stop 关闭时立即返回 false，保证关闭流程不卡死。
func (q *deferredQueue) Enqueue(t queuedTask, stop <-chan struct{}) bool {
	select {
	case q.tasks <- t:
		return true
	case <-stop:
		return false
	}
}

// TryEnqueue 非阻塞入队，队列满时返回 false，用于向调用方施加背压。
func (q *deferredQueue) TryEnqueue(t queuedTask) bool {
	select {
	case q.tasks <- t:
		return true
	default:
		return false
	}
}

func (q *deferredQueue) pop() <-chan queuedTask {
	return q.tasks
}

func (q *deferredQueue) len() int {
	return len(q.tasks)
}
