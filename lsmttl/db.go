package lsmttl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

var ErrNotFound = errors.New("lsmttl: key not found")

// Options 控制 DB 行为。
type Options struct {
	// MemtableFlushBytes:memtable 超过该字节数即 flush 为 L0 SSTable。
	MemtableFlushBytes int64
	// L0CompactTrigger:L0 文件数达到该值触发归并压缩。
	L0CompactTrigger int
	// MaintenanceInterval:后台维护(整文件回收 + 压缩检查)周期。
	// 允许延后至 10 分钟;默认 1 秒,使磁盘增长远低于 20% 上限。
	MaintenanceInterval time.Duration
	// Now 可注入时钟(测试用);nil 使用真实时间。
	Now func() int64
}

func (o *Options) withDefaults() Options {
	out := *o
	if out.MemtableFlushBytes <= 0 {
		out.MemtableFlushBytes = 32 << 20
	}
	if out.L0CompactTrigger <= 0 {
		out.L0CompactTrigger = 4
	}
	if out.MaintenanceInterval <= 0 {
		out.MaintenanceInterval = time.Second
	}
	if out.Now == nil {
		out.Now = func() int64 { return time.Now().UnixNano() }
	}
	return out
}

type DB struct {
	dir      string
	opts     Options
	mu       sync.Mutex // 保护 memtable 轮换与文件计数
	mem      *Memtable
	wal      *WAL
	walPath  string
	manifest *Manifest

	tablesMu sync.RWMutex
	tables   map[string]*SSTable // path -> 打开的表(读缓存)

	seq     atomic.Uint64
	fileNum atomic.Uint64

	stopCh  chan struct{}
	stopped sync.WaitGroup

	// 指标
	ExpiredFiltered atomic.Uint64 // 读路径过滤掉的过期记录数
	ReclaimedBytes  atomic.Uint64 // 失效回收的磁盘字节数
}

func Open(dir string, opts *Options) (*DB, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	o := Options{}
	if opts != nil {
		o = *opts
	}
	db := &DB{
		dir:     dir,
		opts:    o.withDefaults(),
		mem:     NewMemtable(),
		tables:  make(map[string]*SSTable),
		stopCh:  make(chan struct{}),
		walPath: filepath.Join(dir, "WAL"),
	}
	m, err := loadManifest(dir)
	if err != nil {
		return nil, err
	}
	db.manifest = m
	// 恢复 WAL
	var maxSeq uint64
	if err := replayWAL(db.walPath, func(r *Record) {
		db.mem.Put(r)
		if r.Seq > maxSeq {
			maxSeq = r.Seq
		}
	}); err != nil {
		return nil, err
	}
	db.seq.Store(maxSeq)
	db.wal, err = openWAL(db.walPath)
	if err != nil {
		return nil, err
	}
	db.stopped.Add(1)
	go db.maintenanceLoop()
	return db, nil
}

func (db *DB) nextFileName() string {
	return fmt.Sprintf("sst-%06d.sst", db.fileNum.Add(1))
}

// Put 写入数据项;ttl <= 0 表示永不过期。
func (db *DB) Put(key, value []byte, ttl time.Duration) error {
	var expireAt int64
	if ttl > 0 {
		expireAt = db.opts.Now() + ttl.Nanoseconds()
	}
	rec := &Record{
		Seq:      db.seq.Add(1),
		Key:      append([]byte(nil), key...),
		Value:    append([]byte(nil), value...),
		ExpireAt: expireAt,
	}
	if err := db.wal.Append(rec); err != nil {
		return err
	}
	db.mem.Put(rec)
	if db.mem.Size() >= db.opts.MemtableFlushBytes {
		return db.flushMemtable()
	}
	return nil
}

func (db *DB) Delete(key []byte) error {
	rec := &Record{
		Seq:     db.seq.Add(1),
		Key:     append([]byte(nil), key...),
		Deleted: true,
	}
	if err := db.wal.Append(rec); err != nil {
		return err
	}
	db.mem.Put(rec)
	return nil
}

// Get 读取 key 的最新值。过期记录一律视为不存在(零过期命中)。
func (db *DB) Get(key []byte) ([]byte, error) {
	now := db.opts.Now()
	if rec := db.mem.Get(key); rec != nil {
		return db.resolve(rec, now)
	}
	// 新层到旧层,层内新文件优先
	entries := db.manifest.snapshot()
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Level != entries[j].Level {
			return entries[i].Level < entries[j].Level
		}
		return entries[i].Path > entries[j].Path
	})
	for _, e := range entries {
		t, err := db.table(e)
		if err != nil {
			return nil, err
		}
		rec, err := t.Get(key)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			return db.resolve(rec, now)
		}
	}
	return nil, ErrNotFound
}

// resolve 统一处理墓碑与 TTL 过滤。
func (db *DB) resolve(rec *Record, now int64) ([]byte, error) {
	if rec.Deleted {
		return nil, ErrNotFound
	}
	if rec.Expired(now) {
		db.ExpiredFiltered.Add(1)
		return nil, ErrNotFound
	}
	return rec.Value, nil
}

func (db *DB) table(e *fileEntry) (*SSTable, error) {
	db.tablesMu.RLock()
	t, ok := db.tables[e.Path]
	db.tablesMu.RUnlock()
	if ok {
		return t, nil
	}
	db.tablesMu.Lock()
	defer db.tablesMu.Unlock()
	if t, ok := db.tables[e.Path]; ok {
		return t, nil
	}
	t, err := OpenSSTable(e.Path, e.Level)
	if err != nil {
		return nil, err
	}
	db.tables[e.Path] = t
	return t, nil
}

func (db *DB) removeTables(paths []string) {
	db.tablesMu.Lock()
	defer db.tablesMu.Unlock()
	for _, p := range paths {
		if t, ok := db.tables[p]; ok {
			t.Close()
			delete(db.tables, p)
		}
	}
}

// flushMemtable 把当前 memtable 落盘为 L0 SSTable 并截断 WAL。
func (db *DB) flushMemtable() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.mem.Len() == 0 {
		return nil
	}
	it := db.mem.Iterator()
	var recs []*Record
	for it.Next() {
		recs = append(recs, it.Record())
	}
	path := filepath.Join(db.dir, db.nextFileName())
	meta, err := BuildSSTable(path, 0, recs)
	if err != nil {
		return err
	}
	if err := db.manifest.apply([]*fileEntry{metaToEntry(meta)}, nil); err != nil {
		os.Remove(path)
		return err
	}
	db.mem = NewMemtable()
	if err := db.wal.Close(); err != nil {
		return err
	}
	if err := os.Remove(db.walPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	db.wal, err = openWAL(db.walPath)
	return err
}

// maintenanceLoop 周期性执行整文件过期回收与压缩,周期可配置(≤10min)。
func (db *DB) maintenanceLoop() {
	defer db.stopped.Done()
	tick := time.NewTicker(db.opts.MaintenanceInterval)
	defer tick.Stop()
	for {
		select {
		case <-db.stopCh:
			return
		case <-tick.C:
			db.Maintain()
		}
	}
}

// Maintain 执行一轮失效回收与压缩。可手动调用。
func (db *DB) Maintain() {
	now := db.opts.Now()
	db.expireWholeFiles(now)
	// L0 文件过多或存在部分过期记录时逐层压缩
	for level := 0; level < 8; level++ {
		entries := db.manifest.snapshot()
		var inLevel, withExpired int
		for _, e := range entries {
			if e.Level != level {
				continue
			}
			inLevel++
			if !e.HasNoTTL && e.MaxExpire != 0 && e.MaxExpire <= now {
				withExpired++
			} else if e.MinExpire != 0 && e.MinExpire <= now {
				withExpired++
			}
		}
		if inLevel >= db.opts.L0CompactTrigger || (withExpired > 0 && inLevel > 1) {
			if err := db.compactLevel(level, now); err != nil {
				return
			}
			continue
		}
		break
	}
}

// DiskUsage 返回当前 SSTable 占用字节数。
func (db *DB) DiskUsage() int64 {
	var total int64
	for _, e := range db.manifest.snapshot() {
		total += e.Size
	}
	return total
}

func (db *DB) Close() error {
	close(db.stopCh)
	db.stopped.Wait()
	if err := db.flushMemtable(); err != nil {
		return err
	}
	db.tablesMu.Lock()
	for _, t := range db.tables {
		t.Close()
	}
	db.tables = make(map[string]*SSTable)
	db.tablesMu.Unlock()
	return db.wal.Close()
}
