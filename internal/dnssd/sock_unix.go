//go:build linux || darwin || freebsd || netbsd || openbsd

package dnssd

import (
	"net/netip"
	"syscall"
)

// sysConfigure sets the multicast hop limit to 255 (RFC 6762 11) and
// enables multicast loopback (a responder on this host answers too).
func sysConfigure(rc syscall.RawConn, v6 bool) {
	_ = control(rc, func(fd uintptr) error {
		f := int(fd)
		if v6 {
			_ = syscall.SetsockoptInt(f, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_HOPS, 255)
			_ = syscall.SetsockoptInt(f, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_LOOP, 1)
			return nil
		}
		setMulticastTTL4(f, 255)
		_ = setMulticastLoop4(f)
		return nil
	})
}

func sysSetInterface4(rc syscall.RawConn, a netip.Addr) error {
	return control(rc, func(fd uintptr) error {
		return syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, a.As4())
	})
}

func sysSetInterface6(rc syscall.RawConn, index int) error {
	return control(rc, func(fd uintptr) error {
		return syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_IF, index)
	})
}
