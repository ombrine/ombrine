package mdns

import (
	"errors"
	"net"
	"net/netip"
	"syscall"
)

// Windows: no received-TTL option in package syscall (HopLimit -1).
func sysConfigure(rc syscall.RawConn, v6 bool) bool {
	_ = control(rc, func(fd uintptr) error {
		h := syscall.Handle(fd)
		if v6 {
			_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_HOPS, 255)
			_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IPV6, syscall.IPV6_UNICAST_HOPS, 255)
			_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_LOOP, 1)
			return nil
		}
		_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
		_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_TTL, 255)
		_ = syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
		return nil
	})
	return false
}

func sysJoin(rc syscall.RawConn, group netip.Addr, ifi *net.Interface) error {
	if group.Is4() {
		a := ifaceAddr4(ifi)
		if !a.IsValid() {
			return errors.New("mdns: interface has no IPv4 address")
		}
		m := &syscall.IPMreq{Multiaddr: group.As4(), Interface: a.As4()}
		return control(rc, func(fd uintptr) error {
			return syscall.SetsockoptIPMreq(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, m)
		})
	}
	m := &syscall.IPv6Mreq{Multiaddr: group.As16(), Interface: uint32(ifi.Index)}
	return control(rc, func(fd uintptr) error {
		return syscall.SetsockoptIPv6Mreq(syscall.Handle(fd), syscall.IPPROTO_IPV6, syscall.IPV6_JOIN_GROUP, m)
	})
}

func sysSetInterface(rc syscall.RawConn, v6 bool, ifi *net.Interface) error {
	if v6 {
		return control(rc, func(fd uintptr) error {
			return syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_IF, ifi.Index)
		})
	}
	a := ifaceAddr4(ifi)
	if !a.IsValid() {
		return errors.New("mdns: interface has no IPv4 address")
	}
	return control(rc, func(fd uintptr) error {
		return syscall.SetsockoptInet4Addr(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, a.As4())
	})
}

func sysParseOOB(oob []byte, v6 bool) (int, netip.Addr, int) { return -1, netip.Addr{}, 0 }
