package orphan

import "os"

// FileLock is an advisory whole-database lock held for startup and reclaim.
type FileLock struct {
	file *os.File
}

// AcquireLock opens/creates the LOCK file and acquires an exclusive,
// non-blocking lock.
func AcquireLock(path string) (*FileLock, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return &FileLock{file: file}, nil
}

// Close releases the lock and closes the underlying file.
func (l *FileLock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	_ = unlockFile(l.file)
	return l.file.Close()
}
