package walcap

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const manifestName = "CAPACITY"

func manifestPath(dir string) string {
	return filepath.Join(dir, manifestName)
}

func loadOrCreateManifest(dir string, initialCapacity int64) (manifestSlot, error) {
	path := manifestPath(dir)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return manifestSlot{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return manifestSlot{}, err
	}
	raw := make([]byte, manifestFileSize)
	if info.Size() > 0 {
		if _, err := io.ReadFull(f, raw[:min64(info.Size(), manifestFileSize)]); err != nil &&
			!errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return manifestSlot{}, err
		}
	}

	var best manifestSlot
	found := false
	for index := 0; index < manifestSlotCount; index++ {
		start := index * manifestSlotSize
		slot, ok := decodeManifestSlot(raw[start : start+manifestSlotSize])
		if ok && (!found || slot.generation > best.generation) {
			best, found = slot, true
		}
	}
	if found {
		return best, nil
	}

	slot := manifestSlot{generation: 1, capacity: initialCapacity}
	encoded := encodeManifestSlot(slot)
	if err := writeAtAndSync(f, encoded, 0); err != nil {
		return manifestSlot{}, err
	}
	if err := syncDir(dir); err != nil {
		return manifestSlot{}, err
	}
	return slot, nil
}

func persistManifest(dir string, current manifestSlot, capacity int64) (manifestSlot, error) {
	if capacity < current.capacity {
		capacity = current.capacity
	}
	next := manifestSlot{generation: current.generation + 1, capacity: capacity}
	slotIndex := int((next.generation - 1) % manifestSlotCount)
	offset := int64(slotIndex * manifestSlotSize)
	encoded := encodeManifestSlot(next)

	f, err := os.OpenFile(manifestPath(dir), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return manifestSlot{}, err
	}
	defer f.Close()
	if err := writeAtAndSync(f, encoded, offset); err != nil {
		return manifestSlot{}, err
	}
	return next, nil
}

func writeAtAndSync(f *os.File, data []byte, offset int64) error {
	if _, err := f.WriteAt(data, offset); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return nil
}

func manifestSizeOnDisk(dir string) int64 {
	info, err := os.Stat(manifestPath(dir))
	if err != nil {
		return 0
	}
	if info.Size() > manifestFileSize {
		return manifestFileSize
	}
	return info.Size()
}

func min64(a, b int64) int {
	if a < b {
		return int(a)
	}
	return int(b)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("walcap: open dir for sync: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("walcap: sync dir: %w", err)
	}
	return nil
}
