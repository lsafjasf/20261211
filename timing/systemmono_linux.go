//go:build linux

package timing

import (
	"syscall"
	"time"
	"unsafe"
)

const clockMonotonic = 1

func systemMono(fallbackStart time.Time) time.Duration {
	var ts syscall.Timespec
	_, _, errno := syscall.Syscall(
		syscall.SYS_CLOCK_GETTIME,
		uintptr(clockMonotonic),
		uintptr(unsafe.Pointer(&ts)),
		0,
	)
	if errno != 0 {
		return time.Since(fallbackStart)
	}
	return time.Duration(ts.Sec)*time.Second + time.Duration(ts.Nsec)
}
