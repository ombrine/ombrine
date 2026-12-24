//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !windows

package dnssd

import (
	"errors"
	"net/netip"
	"syscall"
)

// Other systems: the default multicast interface only.
func sysConfigure(rc syscall.RawConn, v6 bool) {}

func sysSetInterface4(rc syscall.RawConn, a netip.Addr) error {
	return errors.New("dnssd: interface selection not supported")
}

func sysSetInterface6(rc syscall.RawConn, index int) error {
	return errors.New("dnssd: interface selection not supported")
}
