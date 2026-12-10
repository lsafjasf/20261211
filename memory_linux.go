package tsbucket

import "syscall"

// PeakRSSBytes returns the process resident-set high-water mark in bytes.
// Linux reports ru_maxrss in kilobytes.
func PeakRSSBytes() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return ru.Maxrss * 1024
}
