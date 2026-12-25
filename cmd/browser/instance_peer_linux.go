//go:build linux

package main

import (
	"net"
	"os"
	"syscall"
)

// peerUIDOK verifies that a Unix-socket peer runs as the same user
// (defense-in-depth alongside the 0700 profile directory and 0600 socket).
func peerUIDOK(c net.Conn) bool {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return false
	}
	var allowed bool
	err = raw.Control(func(fd uintptr) {
		cred, gerr := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if gerr == nil && cred != nil && int(cred.Uid) == os.Getuid() {
			allowed = true
		}
	})
	return err == nil && allowed
}
