//go:build linux

package logdir

import (
	"errors"
	"os"
	"syscall"
)

func reserveFile(f *os.File, size int64) error {
	err := syscall.Fallocate(int(f.Fd()), 0, 0, size)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENOSYS) {
		return zeroFill(f, size)
	}
	return err
}

func zeroFill(f *os.File, size int64) error {
	const block = 1 << 20
	buf := make([]byte, block)
	for off := int64(0); off < size; {
		n := int64(block)
		if remaining := size - off; remaining < n {
			n = remaining
		}
		if _, err := f.WriteAt(buf[:n], off); err != nil {
			return err
		}
		off += n
	}
	return f.Sync()
}
