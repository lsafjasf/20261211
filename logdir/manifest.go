package logdir

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	manifestName = "CURRENT"
	manifestVer  = 1
)

type segmentMeta struct {
	ID     uint64 `json:"id"`
	Bytes  int64  `json:"bytes"`
	Sealed bool   `json:"sealed"`
}

type manifest struct {
	Version  int           `json:"version"`
	Active   uint64        `json:"active"`
	Segments []segmentMeta `json:"segments"`
}

func segmentName(id uint64) string {
	return fmt.Sprintf("seg-%020d.log", id)
}

func parseSegmentName(name string) (uint64, bool) {
	if !strings.HasPrefix(name, "seg-") || !strings.HasSuffix(name, ".log") {
		return 0, false
	}
	body := strings.TrimSuffix(strings.TrimPrefix(name, "seg-"), ".log")
	if len(body) != 20 {
		return 0, false
	}
	id, err := strconv.ParseUint(body, 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}

func loadManifest(dir string) (*manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorruptManifest, err)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

func (m *manifest) validate() error {
	if m.Version != manifestVer {
		return fmt.Errorf("%w: unsupported version %d", ErrCorruptManifest, m.Version)
	}
	if m.Active == 0 || len(m.Segments) == 0 {
		return fmt.Errorf("%w: missing active segment", ErrCorruptManifest)
	}
	seen := make(map[uint64]bool, len(m.Segments))
	foundActive := false
	last := uint64(0)
	for i, seg := range m.Segments {
		if seg.ID == 0 || seen[seg.ID] {
			return fmt.Errorf("%w: duplicate or zero segment id", ErrCorruptManifest)
		}
		if i > 0 && seg.ID <= last {
			return fmt.Errorf("%w: segment ids are not ordered", ErrCorruptManifest)
		}
		if seg.Bytes < 0 || seg.Bytes > 1<<62 {
			return fmt.Errorf("%w: invalid segment byte count", ErrCorruptManifest)
		}
		if seg.ID == m.Active {
			foundActive = true
			if seg.Sealed {
				return fmt.Errorf("%w: active segment is sealed", ErrCorruptManifest)
			}
		}
		seen[seg.ID] = true
		last = seg.ID
	}
	if !foundActive {
		return fmt.Errorf("%w: active segment is not listed", ErrCorruptManifest)
	}
	if m.Segments[len(m.Segments)-1].ID != m.Active {
		return fmt.Errorf("%w: active segment must be last", ErrCorruptManifest)
	}
	return nil
}

func writeManifest(dir string, m *manifest) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, manifestName+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o644); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, manifestName)); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func listSegmentIDs(dir string) ([]uint64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	ids := make([]uint64, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if id, ok := parseSegmentName(entry.Name()); ok {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

func removeManifestTemps(dir string) error {
	matches, err := filepath.Glob(filepath.Join(dir, manifestName+".tmp-*"))
	if err != nil {
		return err
	}
	for _, name := range matches {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
