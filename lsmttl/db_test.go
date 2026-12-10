package lsmttl

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock 可注入时钟,测试用。
type fakeClock struct{ t atomic.Int64 }

func (c *fakeClock) now() int64              { return c.t.Load() }
func (c *fakeClock) advance(d time.Duration) { c.t.Add(int64(d)) }

func openTestDB(t *testing.T, clk *fakeClock) *DB {
	t.Helper()
	db, err := Open(t.TempDir(), &Options{
		MemtableFlushBytes:  1 << 20,
		L0CompactTrigger:    4,
		MaintenanceInterval: time.Hour, // 测试里手动 Maintain
		Now:                 clk.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestExpiredKeyNeverReturned(t *testing.T) {
	clk := &fakeClock{}
	clk.t.Store(time.Now().UnixNano())
	db := openTestDB(t, clk)

	db.Put([]byte("short"), []byte("v1"), time.Minute)
	db.Put([]byte("forever"), []byte("v2"), 0)
	clk.advance(2 * time.Minute)

	if _, err := db.Get([]byte("short")); err != ErrNotFound {
		t.Fatalf("expired key returned: %v", err)
	}
	if v, err := db.Get([]byte("forever")); err != nil || string(v) != "v2" {
		t.Fatalf("no-ttl key lost: %v %q", err, v)
	}
	// flush 到磁盘后再次验证读路径过滤
	if err := db.flushMemtable(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Get([]byte("short")); err != ErrNotFound {
		t.Fatalf("expired key returned after flush: %v", err)
	}
	if db.ExpiredFiltered.Load() == 0 {
		t.Fatal("expected expired filter counter > 0")
	}
}

func TestFutureKeyNeverDeleted(t *testing.T) {
	clk := &fakeClock{}
	clk.t.Store(time.Now().UnixNano())
	db := openTestDB(t, clk)

	// 同一批:短 TTL 已过期,长 TTL 未过期,无 TTL
	db.Put([]byte("expired"), []byte("x"), time.Second)
	db.Put([]byte("future"), []byte("y"), time.Hour)
	db.Put([]byte("nottl"), []byte("z"), 0)
	if err := db.flushMemtable(); err != nil {
		t.Fatal(err)
	}
	clk.advance(2 * time.Second) // expired 到期,future 仍有效

	// 强制多轮维护(整文件回收 + 压缩)
	for i := 0; i < 5; i++ {
		db.Maintain()
	}
	if v, err := db.Get([]byte("future")); err != nil || string(v) != "y" {
		t.Fatalf("future key wrongly deleted: %v %q", err, v)
	}
	if v, err := db.Get([]byte("nottl")); err != nil || string(v) != "z" {
		t.Fatalf("no-ttl key wrongly deleted: %v %q", err, v)
	}
	if _, err := db.Get([]byte("expired")); err != ErrNotFound {
		t.Fatalf("expired key still visible: %v", err)
	}
}

func TestWholeFileExpiryReclaimsDisk(t *testing.T) {
	clk := &fakeClock{}
	clk.t.Store(time.Now().UnixNano())
	db := openTestDB(t, clk)

	for i := 0; i < 1000; i++ {
		db.Put([]byte(fmt.Sprintf("k%04d", i)), []byte("payload"), time.Minute)
	}
	if err := db.flushMemtable(); err != nil {
		t.Fatal(err)
	}
	before := db.DiskUsage()
	if before == 0 {
		t.Fatal("expected non-zero disk usage")
	}
	clk.advance(2 * time.Minute)
	db.Maintain()
	if after := db.DiskUsage(); after != 0 {
		t.Fatalf("whole-file expiry did not reclaim: before=%d after=%d", before, after)
	}
	if db.ReclaimedBytes.Load() != uint64(before) {
		t.Fatalf("reclaimed=%d want=%d", db.ReclaimedBytes.Load(), before)
	}
}

func TestDeleteAndOverwrite(t *testing.T) {
	clk := &fakeClock{}
	clk.t.Store(time.Now().UnixNano())
	db := openTestDB(t, clk)

	db.Put([]byte("k"), []byte("v1"), 0)
	db.Put([]byte("k"), []byte("v2"), 0) // 覆盖
	if v, _ := db.Get([]byte("k")); string(v) != "v2" {
		t.Fatalf("overwrite failed: %q", v)
	}
	db.Delete([]byte("k"))
	if _, err := db.Get([]byte("k")); err != ErrNotFound {
		t.Fatalf("deleted key visible: %v", err)
	}
	// 跨 flush 后墓碑仍生效
	if err := db.flushMemtable(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Get([]byte("k")); err != ErrNotFound {
		t.Fatalf("deleted key visible after flush: %v", err)
	}
	db.Maintain()
	if _, err := db.Get([]byte("k")); err != ErrNotFound {
		t.Fatalf("deleted key visible after compact: %v", err)
	}
}

func TestWALRecovery(t *testing.T) {
	clk := &fakeClock{}
	clk.t.Store(time.Now().UnixNano())
	dir := t.TempDir()
	opts := &Options{MaintenanceInterval: time.Hour, Now: clk.now}

	db, err := Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	db.Put([]byte("a"), []byte("1"), 0)
	db.Put([]byte("b"), []byte("2"), time.Hour)
	db.wal.Sync()
	db.Close()

	db2, err := Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if v, err := db2.Get([]byte("a")); err != nil || string(v) != "1" {
		t.Fatalf("recovery lost key a: %v %q", err, v)
	}
	if v, err := db2.Get([]byte("b")); err != nil || string(v) != "2" {
		t.Fatalf("recovery lost key b: %v %q", err, v)
	}
}

func TestMixedFileCompactionPreservesFuture(t *testing.T) {
	clk := &fakeClock{}
	clk.t.Store(time.Now().UnixNano())
	db := openTestDB(t, clk)

	// 制造多个 L0 文件,每个文件混合过期与未过期记录
	for batch := 0; batch < 4; batch++ {
		for i := 0; i < 100; i++ {
			key := fmt.Sprintf("b%d-k%03d", batch, i)
			if i%2 == 0 {
				db.Put([]byte(key), []byte("dead"), time.Second)
			} else {
				db.Put([]byte(key), []byte("live"), time.Hour)
			}
		}
		if err := db.flushMemtable(); err != nil {
			t.Fatal(err)
		}
	}
	clk.advance(2 * time.Second)
	db.Maintain()

	live, dead := 0, 0
	for batch := 0; batch < 4; batch++ {
		for i := 0; i < 100; i++ {
			key := fmt.Sprintf("b%d-k%03d", batch, i)
			_, err := db.Get([]byte(key))
			if i%2 == 0 {
				if err != ErrNotFound {
					t.Fatalf("expired key %s visible", key)
				}
				dead++
			} else {
				if err != nil {
					t.Fatalf("live key %s wrongly deleted", key)
				}
				live++
			}
		}
	}
	if live != 200 || dead != 200 {
		t.Fatalf("live=%d dead=%d", live, dead)
	}
}
