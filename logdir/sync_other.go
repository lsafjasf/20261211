//go:build !linux

package logdir

import "os"

func syncData(f *os.File) error {
	return f.Sync()
}
