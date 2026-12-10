package handover

import (
	"net"
	"testing"
)

func TestSocketPairPassesListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	tcpLn := ln.(*net.TCPListener)
	file, err := tcpLn.File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	parent, childFile, err := SocketPair()
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	defer childFile.Close()

	if err := parent.Send(Msg{Type: MsgActivate, Generation: 7}, file); err != nil {
		t.Fatalf("send with fd: %v", err)
	}

	child := NewConn(int(childFile.Fd()))
	msg, files, err := child.Recv()
	if err != nil {
		t.Fatalf("recv: %v", err)
	}
	if msg.Type != MsgActivate || msg.Generation != 7 || len(files) != 1 {
		t.Fatalf("unexpected msg=%+v files=%d", msg, len(files))
	}
	defer files[0].Close()

	received, err := net.FileListener(files[0])
	if err != nil {
		t.Fatalf("rebuild listener: %v", err)
	}
	defer received.Close()

	if received.Addr().String() != ln.Addr().String() {
		t.Fatalf("addr mismatch: %s != %s", received.Addr(), ln.Addr())
	}

	// The duplicated descriptor must accept a real connection routed by the
	// same kernel listening socket.
	connErr := make(chan error, 1)
	go func() {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err == nil {
			_ = c.Close()
		}
		connErr <- err
	}()

	accepted, err := received.Accept()
	if err != nil {
		t.Fatalf("accept on passed fd: %v", err)
	}
	_ = accepted.Close()
	if err := <-connErr; err != nil {
		t.Fatalf("dial: %v", err)
	}
}
