//go:build linux && !android && (amd64 || arm64) && !nogpu

package mediahelper

import (
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
	"time"
)

// TestUnixConnWriteDeadline verifies that Linux's SOCK_SEQPACKET browser
// transport honors SetWriteDeadline when a compromised helper stops reading.
func TestUnixConnWriteDeadline(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f0 := os.NewFile(uintptr(fds[0]), "browser")
	f1 := os.NewFile(uintptr(fds[1]), "helper")
	defer f0.Close()
	defer f1.Close()

	fc, err := net.FileConn(f0)
	if err != nil {
		t.Fatal(err)
	}
	defer fc.Close()
	uc := unixConn{fc.(*net.UnixConn)}

	// Shrink the send buffer and fill it until Send must block.
	_ = syscall.SetsockoptInt(fds[0], syscall.SOL_SOCKET, syscall.SO_SNDBUF, 8192)
	msg := make([]byte, 4096)
	hitDeadline := false
	for i := 0; i < 1024; i++ {
		if err := uc.SetWriteDeadline(time.Now().Add(30 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if err := uc.Send(msg); err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				hitDeadline = true
				break
			}
			t.Fatalf("unexpected send error: %v", err)
		}
	}
	if !hitDeadline {
		t.Fatal("SOCK_SEQPACKET backpressure never hit write deadline")
	}
}
