package dnssd

import (
	"net/netip"
	"syscall"
)

func sysConfigure(rc syscall.RawConn, v6 bool) {
	_ = control(rc, func(fd uintptr) error {
		h := syscall.Handle(fd)
		if v6 {
			_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_HOPS, 255)
			_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_LOOP, 1)
			return nil
		}
		_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
		_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
		return nil
	})
}

func sysSetInterface4(rc syscall.RawConn, a netip.Addr) error {
	return control(rc, func(fd uintptr) error {
		return syscall.SetsockoptInet4Addr(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, a.As4())
	})
}

func sysSetInterface6(rc syscall.RawConn, index int) error {
	return control(rc, func(fd uintptr) error {
		return syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_IF, index)
	})
}
