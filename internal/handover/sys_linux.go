package handover

import (
	"syscall"
	"unsafe"
)

func sendmsg(fd int, iov []syscall.Iovec, oob []byte) error {
	msg := syscall.Msghdr{
		Iov:    &iov[0],
		Iovlen: uint64(len(iov)),
	}
	if len(oob) > 0 {
		msg.Control = &oob[0]
		msg.Controllen = uint64(len(oob))
	}
	_, _, errno := syscall.Syscall(syscall.SYS_SENDMSG, uintptr(fd), uintptr(unsafe.Pointer(&msg)), 0)
	if errno != 0 {
		return errno
	}
	return nil
}
