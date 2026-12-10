package timing

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const fileStoreVersion = 1

type fileLease struct {
	Task      string `json:"task"`
	Owner     string `json:"owner"`
	Token     uint64 `json:"token"`
	ExpiresAt int64  `json:"expires_at"`
}

type fileSample struct {
	AtMono     int64 `json:"at_mono"`
	RemoteTime int64 `json:"remote_time"`
}

type fileState struct {
	Version       int                  `json:"version"`
	BootID        string               `json:"boot_id"`
	AnchorLogical int64                `json:"anchor_logical"`
	AnchorMono    int64                `json:"anchor_mono"`
	RatePPM       float64              `json:"rate_ppm"`
	LastLogical   int64                `json:"last_logical"`
	NextToken     uint64               `json:"next_token"`
	Leases        map[string]fileLease `json:"leases"`
	Completed     map[string]bool      `json:"completed"`
	Reference     []fileSample         `json:"reference_samples,omitempty"`
}

// FileStore is a cross-process lease authority. flock serializes all
// mutations, while deadline arithmetic is based on the host monotonic clock.
// Wall time is used only to recover after a reboot.
type FileStore struct {
	path     string
	lockPath string
	step     time.Duration
}

func OpenFileStore(path string) (*FileStore, error) {
	if path == "" {
		return nil, errors.New("timing: empty file store path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	store := &FileStore{
		path:     path,
		lockPath: path + ".lock",
		step:     2 * time.Second,
	}
	err := store.withState(true, func(state *fileState, _ time.Time) error {
		return nil
	})
	return store, err
}

func (s *FileStore) withState(write bool, fn func(*fileState, time.Time) error) error {
	lock, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	state, err := s.load()
	if err != nil {
		return err
	}
	now, changed := s.stateNow(state, systemMono(time.Now()), time.Now())
	before := *state
	err = fn(state, now)
	if err != nil {
		return err
	}
	if write || changed || state.LastLogical != before.LastLogical {
		state.LastLogical = maxInt64(state.LastLogical, now.UnixNano())
		return s.save(state)
	}
	return nil
}

func (s *FileStore) load() (*fileState, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		now := time.Now()
		return &fileState{
			Version:       fileStoreVersion,
			BootID:        bootID(),
			AnchorLogical: now.UnixNano(),
			AnchorMono:    int64(systemMono(now)),
			LastLogical:   now.UnixNano(),
			NextToken:     1,
			Leases:        make(map[string]fileLease),
			Completed:     make(map[string]bool),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	state := &fileState{}
	if err := json.Unmarshal(data, state); err != nil {
		return nil, fmt.Errorf("timing: decode file store: %w", err)
	}
	if state.Version != fileStoreVersion {
		return nil, fmt.Errorf("timing: unsupported file store version %d", state.Version)
	}
	if state.Leases == nil {
		state.Leases = make(map[string]fileLease)
	}
	if state.Completed == nil {
		state.Completed = make(map[string]bool)
	}
	if state.NextToken == 0 {
		state.NextToken = 1
	}
	return state, nil
}

func (s *FileStore) save(state *fileState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".timing-state-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}
