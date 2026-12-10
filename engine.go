package memtable

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type view struct {
	active     *table
	immutables []*table
	ssts       []*sstable
}

type Stats struct {
	Writes         uint64
	Rotations      uint64
	Flushes        uint64
	BytesFlushed   uint64
	DurableSeq     uint64
	FlushedSeq     uint64
	InMemoryBytes  int64
	ImmutableBytes int64
	PendingFlush   int64
}

// Engine is an LSM-style in-memory table with online generation handoff.
// Writers append to an active table and a buffered WAL, then wait for one
// group fsync before receiving an acknowledgement.
type Engine struct {
	opts Options

	writeMu    sync.Mutex
	stateMu    sync.Mutex
	nextSeq    uint64
	closed     bool
	nextTable  uint64
	nextSST    uint64
	rotations  atomic.Uint64
	writes     atomic.Uint64
	flushes    atomic.Uint64
	flushedB   atomic.Uint64
	flushedSeq atomic.Uint64
	durableSeq atomic.Uint64
	view       atomic.Pointer[view]

	commitMu   sync.Mutex
	commitCond *sync.Cond
	lastQueued uint64
	commitErr  error
	wakeWAL    chan struct{}
	stopWAL    chan struct{}
	walDone    chan struct{}

	flushMu      sync.Mutex
	flushCond    *sync.Cond
	flushQueue   []*table
	immutableMem atomic.Int64
	flushErr     error
	flushing     bool
	stopFlush    bool
	flushDone    chan struct{}

	wal *wal
}

func Open(opts Options) (*Engine, error) {
	var err error
	opts, err = opts.normalized()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, err
	}
	ssts, err := listSSTables(opts.Dir)
	if err != nil {
		return nil, err
	}
	var nextSST uint64 = 1
	var durableFlush uint64
	for _, s := range ssts {
		if s.id >= nextSST {
			nextSST = s.id + 1
		}
		if s.maxSeq > durableFlush {
			durableFlush = s.maxSeq
		}
	}
	recovered := newTable(1)
	walMax, err := replayWAL(opts.Dir, func(rec recoveredRecord) error {
		recovered.put(string(rec.key), rec.value, rec.seq, rec.typ == recordDelete)
		return nil
	})
	if err != nil {
		return nil, err
	}
	maxSeq := durableFlush
	if walMax > maxSeq {
		maxSeq = walMax
	}
	w, err := openWAL(opts.Dir, opts.WALSegmentBytes)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		opts:      opts,
		nextSeq:   maxSeq + 1,
		nextTable: 2,
		nextSST:   nextSST,
		wakeWAL:   make(chan struct{}, 1),
		stopWAL:   make(chan struct{}),
		walDone:   make(chan struct{}),
		flushDone: make(chan struct{}),
		wal:       w,
	}
	e.commitCond = sync.NewCond(&e.commitMu)
	e.flushCond = sync.NewCond(&e.flushMu)
	e.durableSeq.Store(durableFlush)
	e.flushedSeq.Store(durableFlush)
	e.view.Store(&view{active: recovered, ssts: ssts})
	if recovered.bytes() >= opts.MemtableBytes {
		if err := e.rotateLocked(); err != nil {
			_ = w.close()
			return nil, err
		}
	}
	if err := w.trim(durableFlush); err != nil {
		_ = w.close()
		return nil, err
	}
	go e.syncLoop()
	go e.flushLoop()
	return e, nil
}

func (e *Engine) syncLoop() {
	defer close(e.walDone)
	for {
		select {
		case <-e.wakeWAL:
			e.drainWAL()
		case <-e.stopWAL:
			e.drainWAL()
			return
		}
	}
}

func (e *Engine) drainWAL() {
	for {
		batch, ok, err := e.wal.nextBatch()
		if err != nil {
			e.failCommit(err)
			return
		}
		if !ok {
			return
		}
		if err := e.wal.writeAndSync(batch); err != nil {
			e.wal.fail(err)
			e.failCommit(err)
			return
		}
		e.commitMu.Lock()
		if batch.lastSeq > e.lastQueued {
			e.lastQueued = batch.lastSeq
		}
		if batch.lastSeq > e.durableSeq.Load() {
			e.durableSeq.Store(batch.lastSeq)
		}
		e.commitCond.Broadcast()
		e.commitMu.Unlock()
	}
}

func (e *Engine) failCommit(err error) {
	e.commitMu.Lock()
	if e.commitErr == nil {
		e.commitErr = fmt.Errorf("%w: %v", ErrCommitFailed, err)
	}
	e.commitCond.Broadcast()
	e.commitMu.Unlock()
}

func (e *Engine) signalWAL() {
	select {
	case e.wakeWAL <- struct{}{}:
	default:
	}
}

func (e *Engine) waitDurable(seq uint64) error {
	e.commitMu.Lock()
	for e.durableSeq.Load() < seq && e.commitErr == nil {
		e.commitCond.Wait()
	}
	err := e.commitErr
	e.commitMu.Unlock()
	return err
}

func (e *Engine) Put(key, value []byte) (uint64, error) {
	return e.write(key, value, false)
}

func (e *Engine) Delete(key []byte) (uint64, error) {
	return e.write(key, nil, true)
}

func (e *Engine) write(key, value []byte, deleted bool) (uint64, error) {
	if len(key) > 1<<20 {
		return 0, fmt.Errorf("memtable: key exceeds 1 MiB")
	}
	if len(value) > 8<<20 {
		return 0, fmt.Errorf("memtable: value exceeds 8 MiB")
	}
	if err := e.checkFlushError(); err != nil {
		return 0, err
	}
	limit := e.opts.MaxInMemoryBytes - e.opts.MemtableBytes
	for {
		e.writeMu.Lock()
		if e.closed {
			e.writeMu.Unlock()
			return 0, ErrClosed
		}
		v := e.view.Load()
		if v.active.bytes() >= e.opts.MemtableBytes && v.active.bytes() > 0 {
			if err := e.rotateLocked(); err != nil {
				e.writeMu.Unlock()
				return 0, err
			}
		}
		if e.immutableMem.Load() > limit {
			e.writeMu.Unlock()
			if err := e.waitForFlushSpace(limit); err != nil {
				return 0, err
			}
			continue
		}
		seq := e.nextSeq
		e.nextSeq++
		tab := e.view.Load().active
		tab.put(string(key), value, seq, deleted)
		if err := e.wal.append(encodeRecord(recordType(deleted), seq, key, value), seq); err != nil {
			e.writeMu.Unlock()
			return 0, err
		}
		e.writes.Add(1)
		e.writeMu.Unlock()
		e.signalWAL()
		e.commitMu.Lock()
		if seq > e.lastQueued {
			e.lastQueued = seq
		}
		e.commitMu.Unlock()
		if err := e.waitDurable(seq); err != nil {
			return seq, err
		}
		return seq, nil
	}
}

func recordType(deleted bool) byte {
	if deleted {
		return recordDelete
	}
	return recordPut
}

func (e *Engine) waitForFlushSpace(limit int64) error {
	e.flushMu.Lock()
	defer e.flushMu.Unlock()
	for !e.closed && e.immutableMem.Load() > limit {
		if e.flushErr != nil {
			return e.flushErr
		}
		e.flushCond.Wait()
	}
	if e.closed {
		return ErrClosed
	}
	return e.flushErr
}

func (e *Engine) checkFlushError() error {
	e.flushMu.Lock()
	err := e.flushErr
	e.flushMu.Unlock()
	return err
}

// Rotate switches the active generation without touching the WAL or waiting
// for flush I/O. The old generation is handed to the background flusher.
func (e *Engine) Rotate() (uint64, error) {
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	if e.closed {
		return 0, ErrClosed
	}
	if err := e.rotateLocked(); err != nil {
		return 0, err
	}
	return e.view.Load().active.id, nil
}

func (e *Engine) rotateLocked() error {
	e.stateMu.Lock()
	oldView := e.view.Load()
	old := oldView.active
	newActive := newTable(e.nextTable)
	e.nextTable++
	next := &view{
		active: newActive,
		ssts:   oldView.ssts,
	}
	hasOld := old != nil && old.bytes() > 0
	if hasOld {
		next.immutables = make([]*table, 0, len(oldView.immutables)+1)
		next.immutables = append(next.immutables, old)
		next.immutables = append(next.immutables, oldView.immutables...)
	} else {
		next.immutables = oldView.immutables
	}
	e.view.Store(next)
	e.stateMu.Unlock()
	e.rotations.Add(1)
	if hasOld {
		e.immutableMem.Add(old.bytes())
		e.flushMu.Lock()
		e.flushQueue = append(e.flushQueue, old)
		e.flushCond.Signal()
		e.flushMu.Unlock()
	}
	return nil
}

func (e *Engine) flushLoop() {
	defer close(e.flushDone)
	for {
		e.flushMu.Lock()
		for len(e.flushQueue) == 0 && !e.stopFlush {
			e.flushCond.Wait()
		}
		if e.stopFlush {
			e.flushMu.Unlock()
			return
		}
		batch, batchBytes := e.takeFlushBatchLocked()
		e.flushing = true
		e.flushMu.Unlock()

		sst, err := e.flushOne(batch)

		e.flushMu.Lock()
		e.flushing = false
		if err != nil {
			if e.flushErr == nil {
				e.flushErr = err
			}
			e.flushCond.Broadcast()
			e.flushMu.Unlock()
			return
		}
		e.flushCond.Broadcast()
		e.flushMu.Unlock()

		e.installFlushed(batch, batchBytes, sst)
	}
}

func (e *Engine) takeFlushBatchLocked() ([]*table, int64) {
	var bytes int64
	n := 0
	for n < len(e.flushQueue) {
		next := e.flushQueue[n]
		if n > 0 && bytes+next.bytes() > e.opts.FlushBatchBytes {
			break
		}
		bytes += next.bytes()
		n++
	}
	batch := append([]*table(nil), e.flushQueue[:n]...)
	e.flushQueue = e.flushQueue[n:]
	return batch, bytes
}

func (e *Engine) flushOne(tables []*table) (*sstable, error) {
	id := e.nextSST
	e.nextSST++
	var data map[string]entry
	if len(tables) == 1 {
		data = tables[0].snapshot()
	} else {
		data = make(map[string]entry)
		for _, tab := range tables {
			for key, ent := range tab.snapshot() {
				if old, ok := data[key]; !ok || ent.seq >= old.seq {
					data[key] = ent
				}
			}
		}
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		sst, err := flushEntries(e.opts.Dir, id, data, e.opts.SSTBlockBytes)
		if err == nil {
			return sst, nil
		}
		lastErr = err
		time.Sleep(time.Duration(attempt+1) * 5 * time.Millisecond)
	}
	return nil, fmt.Errorf("memtable: flush %d generations: %w", len(tables), lastErr)
}

func (e *Engine) installFlushed(tables []*table, batchBytes int64, sst *sstable) {
	remove := make(map[*table]struct{}, len(tables))
	var maxSeq uint64
	for _, tab := range tables {
		remove[tab] = struct{}{}
		if seq := tab.maxSeq.Load(); seq > maxSeq {
			maxSeq = seq
		}
	}
	e.stateMu.Lock()
	old := e.view.Load()
	imm := make([]*table, 0, len(old.immutables))
	for _, item := range old.immutables {
		if _, dropped := remove[item]; !dropped {
			imm = append(imm, item)
		}
	}
	ssts := old.ssts
	if sst != nil {
		ssts = make([]*sstable, 0, len(old.ssts)+1)
		ssts = append(ssts, sst)
		ssts = append(ssts, old.ssts...)
	}
	e.view.Store(&view{active: old.active, immutables: imm, ssts: ssts})
	e.stateMu.Unlock()

	e.immutableMem.Add(-batchBytes)
	if maxSeq > e.flushedSeq.Load() {
		e.flushedSeq.Store(maxSeq)
	}
	if sst != nil {
		e.flushes.Add(1)
		e.flushedB.Add(uint64(batchBytes))
	}
	_ = e.wal.trim(maxSeq)
	e.flushMu.Lock()
	e.flushCond.Broadcast()
	e.flushMu.Unlock()
}

func (e *Engine) Get(key []byte) ([]byte, bool, error) {
	k := string(key)
	v := e.view.Load()
	if ent, ok := v.active.get(k); ok {
		return valueResult(ent)
	}
	for _, tab := range v.immutables {
		if ent, ok := tab.get(k); ok {
			return valueResult(ent)
		}
	}
	for _, sst := range v.ssts {
		ent, ok, err := sst.get(k)
		if err != nil {
			return nil, false, err
		}
		if ok {
			return valueResult(ent)
		}
	}
	return nil, false, nil
}

// Walk visits the latest non-deleted value of every key visible in the
// snapshot. It is intended for verification and operational tooling.
func (e *Engine) Walk(fn func(key string, value []byte) error) error {
	v := e.view.Load()
	latest := make(map[string]entry)
	merge := func(key string, ent entry) {
		if old, ok := latest[key]; !ok || ent.seq > old.seq {
			latest[key] = ent
		}
	}
	for key, ent := range v.active.snapshot() {
		merge(key, ent)
	}
	for _, tab := range v.immutables {
		for key, ent := range tab.snapshot() {
			merge(key, ent)
		}
	}
	for _, sst := range v.ssts {
		if err := sst.scan(func(key string, ent entry) error {
			merge(key, ent)
			return nil
		}); err != nil {
			return err
		}
	}
	keys := make([]string, 0, len(latest))
	for key := range latest {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		ent := latest[key]
		if ent.deleted {
			continue
		}
		if err := fn(key, ent.value); err != nil {
			return err
		}
	}
	return nil
}

func valueResult(ent entry) ([]byte, bool, error) {
	if ent.deleted {
		return nil, false, nil
	}
	return append([]byte(nil), ent.value...), true, nil
}

func (e *Engine) Stats() Stats {
	v := e.view.Load()
	var live int64
	if v.active != nil {
		live += v.active.bytes()
	}
	for _, tab := range v.immutables {
		live += tab.bytes()
	}
	e.flushMu.Lock()
	pending := int64(len(e.flushQueue))
	if e.flushing {
		pending++
	}
	e.flushMu.Unlock()
	return Stats{
		Writes:         e.writes.Load(),
		Rotations:      e.rotations.Load(),
		Flushes:        e.flushes.Load(),
		BytesFlushed:   e.flushedB.Load(),
		DurableSeq:     e.durableSeq.Load(),
		FlushedSeq:     e.flushedSeq.Load(),
		InMemoryBytes:  live,
		ImmutableBytes: e.immutableMem.Load(),
		PendingFlush:   pending,
	}
}

func (e *Engine) Close() error {
	return e.shutdown(true)
}

// Crash closes the engine without flushing live memtables. Only WAL records
// that were acknowledged before the call are guaranteed to be present.
func (e *Engine) Crash() error {
	return e.shutdown(false)
}

func (e *Engine) shutdown(flushLive bool) error {
	e.writeMu.Lock()
	if e.closed {
		e.writeMu.Unlock()
		return nil
	}
	e.closed = true
	var err error
	if flushLive {
		v := e.view.Load()
		if v.active.bytes() > 0 {
			err = e.rotateLocked()
		}
	}
	e.writeMu.Unlock()

	close(e.stopWAL)
	<-e.walDone
	if flushLive {
		e.waitForFlushes()
	}
	e.flushMu.Lock()
	e.stopFlush = true
	e.flushCond.Broadcast()
	e.flushMu.Unlock()
	<-e.flushDone

	if werr := e.wal.close(); werr != nil && err == nil {
		err = werr
	}
	e.commitMu.Lock()
	if e.commitErr != nil && err == nil {
		err = e.commitErr
	}
	e.commitMu.Unlock()
	e.flushMu.Lock()
	if e.flushErr != nil && err == nil {
		err = e.flushErr
	}
	e.flushMu.Unlock()
	return err
}

func (e *Engine) waitForFlushes() {
	e.flushMu.Lock()
	defer e.flushMu.Unlock()
	for (len(e.flushQueue) > 0 || e.flushing) && e.flushErr == nil {
		e.flushCond.Wait()
	}
}

// ListSSTables is useful for recovery and operational verification.
func (e *Engine) ListSSTables() []string {
	v := e.view.Load()
	paths := make([]string, 0, len(v.ssts))
	for _, sst := range v.ssts {
		paths = append(paths, sst.path)
	}
	sort.Strings(paths)
	return paths
}
