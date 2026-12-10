package wal

// Scheduler decides which WAL chunk receives the next write.
type Scheduler interface {
	Enqueue(*Entry)
	Next() *Entry
	Finish(*Entry)
	FailAll(error)
	Len() int
	WriterCount() int
}

func newScheduler(mode Mode) Scheduler {
	if mode == ModeFIFO {
		return &fifoScheduler{}
	}
	return &fairScheduler{byWriter: make(map[string]*writerQueue)}
}
