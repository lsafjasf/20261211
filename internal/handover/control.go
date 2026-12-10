package handover

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"syscall"
)

// Msg is the framed JSON control message exchanged between supervisor and
// worker generations. An optional open file descriptor (the listening
// socket) travels alongside an "activate" message via SCM_RIGHTS.
type Msg struct {
	Type       string `json:"type"`
	Generation int64  `json:"generation,omitempty"`
	GraceMS    int    `json:"grace_ms,omitempty"`
	Inflight   int    `json:"inflight,omitempty"`
	SwitchMS   int64  `json:"switch_ms,omitempty"`
	DrainMS    int64  `json:"drain_ms,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

const (
	MsgReady     = "ready"     // worker -> supervisor: booted, waiting for activation
	MsgActivate  = "activate"  // supervisor -> worker: take the listening FD
	MsgStanddown = "standdown" // supervisor -> worker: stop accepting, drain, exit
	MsgAccepting = "accepting" // worker -> supervisor: Accept loop is live
	MsgDrained   = "drained"   // worker -> supervisor: all in-flight work finished
)

// Conn wraps a blocking AF_UNIX/SOCK_SEQPACKET control socket. Reads return
// the decoded message plus any file descriptors received in the same packet.
type Conn struct {
	fd int
	mu sync.Mutex
}

func NewConn(fd int) *Conn { return &Conn{fd: fd} }

// SocketPair returns a connected, close-on-exec SEQPACKET pair. The child
// descriptor is handed back as an os.File so it has a single owner when it
// travels through exec.Cmd.ExtraFiles; wrapping the same number in a *Conn as
// well would create two closers on one descriptor.
func SocketPair() (parent *Conn, childFile *os.File, err error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("socketpair: %w", err)
	}
	return NewConn(fds[0]), os.NewFile(uintptr(fds[1]), "control"), nil
}

func (c *Conn) FD() int { return c.fd }

func (c *Conn) Close() error { return syscall.Close(c.fd) }

// Send writes one datagram, attaching fds (typically one listening socket).
func (c *Conn) Send(m Msg, fds ...*os.File) error {
	payload, err := json.Marshal(m)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	var rights []byte
	if len(fds) > 0 {
		rights = syscall.UnixRights(convertFiles(fds)...)
	}
	msg := []syscall.Iovec{{Base: &payload[0], Len: uint64(len(payload))}}
	return sendmsg(c.fd, msg, rights)
}

// Recv reads one datagram and returns its message plus any attached files.
func (c *Conn) Recv() (Msg, []*os.File, error) {
	buf := make([]byte, 64*1024)
	oob := make([]byte, syscall.CmsgSpace(4)) // at most one listening FD

	n, oobn, _, _, err := syscall.Recvmsg(c.fd, buf, oob, 0)
	if err != nil {
		return Msg{}, nil, err
	}
	var m Msg
	if err := json.Unmarshal(buf[:n], &m); err != nil {
		return Msg{}, nil, fmt.Errorf("decode control msg: %w", err)
	}

	var files []*os.File
	if oobn > 0 {
		headers, err := syscall.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			return Msg{}, nil, fmt.Errorf("parse cmsg: %w", err)
		}
		for _, h := range headers {
			parsed, err := syscall.ParseUnixRights(&h)
			if err != nil {
				return Msg{}, nil, fmt.Errorf("parse unix rights: %w", err)
			}
			for _, fd := range parsed {
				files = append(files, os.NewFile(uintptr(fd), "listen.sock"))
			}
		}
	}
	return m, files, nil
}

func convertFiles(files []*os.File) []int {
	out := make([]int, len(files))
	for i, f := range files {
		out[i] = int(f.Fd())
	}
	return out
}
