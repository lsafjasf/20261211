//go:build !linux

package logdir

import "os"

func reserveFile(f *os.File, size int64) error {
	return zeroFill(f, size)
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
