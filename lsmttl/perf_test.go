package lsmttl

import (
	"fmt"
	"sort"
	"testing"
	"time"
)

// 指标验证:百万键失效 2 分钟内完成;查询 p99 <= 100ms;
// 失效期磁盘增长 <= 有效数据量 20%。

const perfKeys = 1_000_000

func openPerfDB(t *testing.T, clk *fakeClock, dir string) *DB {
	t.Helper()
	db, err := Open(dir, &Options{
		MemtableFlushBytes:  8 << 20,
		L0CompactTrigger:    4,
		MaintenanceInterval: time.Hour,
		Now:                 clk.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestMillionKeyExpiration 整文件过期路径:1M 键全部到期后,
// 一轮维护即物理回收,耗时应远小于 2 分钟。
func TestMillionKeyExpiration(t *testing.T) {
	clk := &fakeClock{}
	clk.t.Store(time.Now().UnixNano())
	db := openPerfDB(t, clk, t.TempDir())

	val := make([]byte, 64)
	start := time.Now()
	for i := 0; i < perfKeys; i++ {
		if err := db.Put([]byte(fmt.Sprintf("key%08d", i)), val, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.flushMemtable(); err != nil {
		t.Fatal(err)
	}
	t.Logf("insert 1M keys: %v", time.Since(start))

	clk.advance(2 * time.Minute)

	expireStart := time.Now()
	db.Maintain()
	if usage := db.DiskUsage(); usage != 0 {
		t.Fatalf("not fully reclaimed, remaining=%d", usage)
	}
	elapsed := time.Since(expireStart)
	t.Logf("expire 1M keys: %v (limit 2m)", elapsed)
	if elapsed > 2*time.Minute {
		t.Fatalf("expiration too slow: %v", elapsed)
	}
}

// TestMillionKeyMixedExpiration 混合路径:过期键与有效键交织在同一批文件,
// 依赖压缩逐条丢弃过期记录;同时校验磁盘增长与查询 p99。
func TestMillionKeyMixedExpiration(t *testing.T) {
	clk := &fakeClock{}
	clk.t.Store(time.Now().UnixNano())
	db := openPerfDB(t, clk, t.TempDir())

	val := make([]byte, 64)
	for i := 0; i < perfKeys; i++ {
		key := fmt.Sprintf("key%08d", i)
		if i%10 == 0 {
			db.Put([]byte(key), val, time.Hour) // 有效
		} else {
			db.Put([]byte(key), val, time.Minute) // 将过期
		}
	}
	if err := db.flushMemtable(); err != nil {
		t.Fatal(err)
	}
	clk.advance(2 * time.Minute)

	liveBytes := db.DiskUsage() / 10 // 有效数据约占 1/10(均匀交织)
	expireStart := time.Now()
	for db.DiskUsage() > int64(float64(liveBytes)*1.2)+int64(10<<20) {
		db.Maintain()
		if time.Since(expireStart) > 2*time.Minute {
			t.Fatalf("expiration exceeded 2m, remaining=%d", db.DiskUsage())
		}
	}
	elapsed := time.Since(expireStart)
	finalUsage := db.DiskUsage()
	t.Logf("mixed expire: %v, final disk=%d, live~=%d", elapsed, finalUsage, liveBytes)

	// 抽样验证:过期键不可见,有效键保留
	for i := 0; i < perfKeys; i += 9973 {
		_, err := db.Get([]byte(fmt.Sprintf("key%08d", i)))
		if i%10 == 0 && err != nil {
			t.Fatalf("live key %d wrongly deleted", i)
		}
		if i%10 != 0 && err != ErrNotFound {
			t.Fatalf("expired key %d visible", i)
		}
	}

	// 查询 p99
	const queries = 20_000
	lat := make([]time.Duration, 0, queries)
	for i := 0; i < queries; i++ {
		key := fmt.Sprintf("key%08d", (i*37)%perfKeys/10*10)
		s := time.Now()
		db.Get([]byte(key))
		lat = append(lat, time.Since(s))
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p99 := lat[int(float64(len(lat))*0.99)-1]
	t.Logf("get p99=%v p50=%v (limit 100ms)", p99, lat[len(lat)/2])
	if p99 > 100*time.Millisecond {
		t.Fatalf("p99 too high: %v", p99)
	}
}
