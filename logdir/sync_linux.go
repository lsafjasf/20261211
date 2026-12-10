//go:build linux

package logdir

import (
	"os"
	"syscall"
)

// syncData flushes record bytes without requiring unrelated inode metadata.
// Segment files are preallocated, so fdatasync is sufficient for acknowledged
// appends. Manifest updates still use a full fsync.
func syncData(f *os.File) error {
	return syscall.Fdatasync(int(f.Fd()))
}
