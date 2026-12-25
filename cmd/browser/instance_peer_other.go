//go:build !linux && !js

package main

import "net"

// peerUIDOK relies on the 0700 profile directory / user ACL on platforms
// where stdlib syscall does not expose SO_PEERCRED.
func peerUIDOK(net.Conn) bool { return true }
