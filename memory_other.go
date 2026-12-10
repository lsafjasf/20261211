//go:build !linux

package tsbucket

// PeakRSSBytes returns zero on platforms without a Linux rusage reader. The
// acceptance harness targets linux/amd64 where memory_linux.go provides the
// real resident-set high-water mark.
func PeakRSSBytes() int64 {
	return 0
}
