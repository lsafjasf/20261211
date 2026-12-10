package lsmttl

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

const manifestFile = "MANIFEST.json"

// fileEntry 是 manifest 中持久化的文件条目。
type fileEntry struct {
	Path      string `json:"path"`
	Level     int    `json:"level"`
	Size      int64  `json:"size"`
	Count     uint64 `json:"count"`
	MinExpire int64  `json:"min_expire"`
	MaxExpire int64  `json:"max_expire"`
	HasNoTTL  bool   `json:"has_no_ttl"`
}

// Manifest 跟踪所有存活 SSTable 文件及其层级。
type Manifest struct {
	mu    sync.Mutex
	dir   string
	Files []*fileEntry
}

func loadManifest(dir string) (*Manifest, error) {
	m := &Manifest{dir: dir}
	data, err := os.ReadFile(filepath.Join(dir, manifestFile))
	if os.IsNotExist(err) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &m.Files); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	return m, nil
}

// apply 原子地增删文件条目并落盘。
func (m *Manifest) apply(add []*fileEntry, remove []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rm := make(map[string]bool, len(remove))
	for _, p := range remove {
		rm[p] = true
	}
	var next []*fileEntry
	for _, e := range m.Files {
		if !rm[e.Path] {
			next = append(next, e)
		}
	}
	next = append(next, add...)
	sort.Slice(next, func(i, j int) bool {
		if next[i].Level != next[j].Level {
			return next[i].Level < next[j].Level
		}
		return next[i].Path < next[j].Path
	})
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(m.dir, manifestFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(m.dir, manifestFile)); err != nil {
		return err
	}
	m.Files = next
	return nil
}

func (m *Manifest) snapshot() []*fileEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*fileEntry, len(m.Files))
	copy(out, m.Files)
	return out
}

func metaToEntry(meta *SSTableMeta) *fileEntry {
	return &fileEntry{
		Path: meta.Path, Level: meta.Level, Size: meta.Size, Count: meta.Count,
		MinExpire: meta.MinExpire, MaxExpire: meta.MaxExpire, HasNoTTL: meta.HasNoTTL,
	}
}
