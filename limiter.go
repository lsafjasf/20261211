package timerreconfig

type callbackLimiter struct {
	tokens chan struct{}
}

func newCallbackLimiter(workers int) *callbackLimiter {
	workers = normalizeWorkers(workers)
	limiter := &callbackLimiter{tokens: make(chan struct{}, workers)}
	for range workers {
		limiter.tokens <- struct{}{}
	}
	return limiter
}

func (l *callbackLimiter) acquire() { <-l.tokens }

func (l *callbackLimiter) release() { l.tokens <- struct{}{} }

func normalizeWorkers(workers int) int {
	if workers <= 0 {
		return defaultWorkerCount()
	}
	if workers > maxWorkers {
		return maxWorkers
	}
	return workers
}
