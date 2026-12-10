package lsmttl

import (
	"os"
	"path/filepath"
	"sort"
)

// 压缩与失效回收的核心规则:
//
//  1. 整文件回收:文件不含无 TTL 记录,且 max_expire <= now
//     => 文件内所有记录均已过期,直接删除文件(O(1))。
//  2. 合并压缩:同层文件数超阈值或文件含部分过期记录时,
//     归并排序后丢弃 expire_at <= now 的记录与被覆盖的旧版本,
//     写入下一层新文件。
//
// 两条路径都只丢弃 expire_at <= now 的记录,未来键零误删。

// mergeRecords 归并多路有序记录,去重同 key 保留最大 seq,
// 丢弃墓碑与 now 时刻已过期的记录。lastLevel 为 true 时墓碑可安全丢弃。
func mergeRecords(inputs [][]*Record, now int64, lastLevel bool) []*Record {
	var all []*Record
	for _, in := range inputs {
		all = append(all, in...)
	}
	sort.Slice(all, func(i, j int) bool { return lessRecord(all[i], all[j]) })
	out := all[:0]
	for i := 0; i < len(all); {
		j := i + 1
		for j < len(all) && string(all[j].Key) == string(all[i].Key) {
			j++
		}
		latest := all[i] // 同 key 按 seq 降序,首个即最新
		if latest.Deleted {
			if !lastLevel {
				out = append(out, latest)
			}
		} else if !latest.Expired(now) {
			out = append(out, latest)
		}
		i = j
	}
	return out
}

// expireWholeFiles 删除整体已过期的文件,返回删除的字节数与文件数。
func (db *DB) expireWholeFiles(now int64) (int64, int, error) {
	var reclaimedBytes int64
	var reclaimedFiles int
	var remove []string
	for _, e := range db.manifest.snapshot() {
		if e.HasNoTTL || e.MaxExpire == 0 || e.MaxExpire > now {
			continue // 含未过期或无 TTL 记录,绝不可删
		}
		remove = append(remove, e.Path)
		reclaimedBytes += e.Size
		reclaimedFiles++
	}
	if len(remove) == 0 {
		return 0, 0, nil
	}
	if err := db.manifest.apply(nil, remove); err != nil {
		return 0, 0, err
	}
	db.removeTables(remove)
	for _, p := range remove {
		os.Remove(p)
	}
	db.ReclaimedBytes.Add(uint64(reclaimedBytes))
	return reclaimedBytes, reclaimedFiles, nil
}

// compactLevel 把 level 层全部文件归并到 level+1,同时丢弃过期记录。
func (db *DB) compactLevel(level int, now int64) error {
	entries := db.manifest.snapshot()
	var inputs []*fileEntry
	maxLevel := 0
	for _, e := range entries {
		if e.Level == level {
			inputs = append(inputs, e)
		}
		if e.Level > maxLevel {
			maxLevel = e.Level
		}
	}
	if len(inputs) == 0 {
		return nil
	}
	var recs [][]*Record
	var remove []string
	for _, e := range inputs {
		t, err := OpenSSTable(e.Path, e.Level)
		if err != nil {
			return err
		}
		rs, err := t.ScanAll()
		t.Close()
		if err != nil {
			return err
		}
		recs = append(recs, rs)
		remove = append(remove, e.Path)
	}
	lastLevel := level+1 > maxLevel
	merged := mergeRecords(recs, now, lastLevel)

	var add []*fileEntry
	if len(merged) > 0 {
		newPath := filepath.Join(db.dir, db.nextFileName())
		meta, err := BuildSSTable(newPath, level+1, merged)
		if err != nil {
			return err
		}
		add = append(add, metaToEntry(meta))
	}
	if err := db.manifest.apply(add, remove); err != nil {
		if len(add) > 0 {
			os.Remove(add[0].Path)
		}
		return err
	}
	db.removeTables(remove)
	for _, p := range remove {
		os.Remove(p)
	}
	return nil
}
