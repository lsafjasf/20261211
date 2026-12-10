//go:build linux

package orphan

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestFileLockExclusiveAndReentrantAfterRelease(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "LOCK")
	first, err := AcquireLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	second, err := AcquireLock(lockPath)
	if !errors.Is(err, ErrLockBusy) {
		t.Fatalf("second lock error = %v, want ErrLockBusy", err)
	}
	if second != nil {
		_ = second.Close()
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("lock after release failed: %v", err)
	}
	if err := third.Close(); err != nil {
		t.Fatal(err)
	}
}
