//go:build linux || darwin

package mdns

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"syscall"
)

// sysConfigure sets TTL 255 and loopback and asks for the received TTL and
// destination; it reports whether any control message was enabled.
func sysConfigure(rc syscall.RawConn, v6 bool) (ttlKnown bool) {
	_ = control(rc, func(fd uintptr) error {
		f := int(fd)
		if v6 {
			_ = syscall.SetsockoptInt(f, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_HOPS, 255)
			_ = syscall.SetsockoptInt(f, syscall.IPPROTO_IPV6, syscall.IPV6_UNICAST_HOPS, 255)
			_ = syscall.SetsockoptInt(f, syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_LOOP, 1)
			ttlOK := syscall.SetsockoptInt(f, syscall.IPPROTO_IPV6, sockRecvHopLimit6, 1) == nil
			dstOK := syscall.SetsockoptInt(f, syscall.IPPROTO_IPV6, sockRecvPktinfo6, 1) == nil
			ttlKnown = ttlOK || dstOK
			return nil
		}
		_ = setMulticastTTL4(f, 255)
		_ = syscall.SetsockoptInt(f, syscall.IPPROTO_IP, syscall.IP_TTL, 255)
		_ = syscall.SetsockoptInt(f, syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
		ttlOK := syscall.SetsockoptInt(f, syscall.IPPROTO_IP, syscall.IP_RECVTTL, 1) == nil
		dstOK := syscall.SetsockoptInt(f, syscall.IPPROTO_IP, sockRecvPktinfo4, 1) == nil
		ttlKnown = ttlOK || dstOK
		return nil
	})
	return ttlKnown
}

func sysJoin(rc syscall.RawConn, group netip.Addr, ifi *net.Interface) error {
	if group.Is4() {
		a := ifaceAddr4(ifi)
		if !a.IsValid() {
			return errors.New("mdns: interface has no IPv4 address")
		}
		m := &syscall.IPMreq{Multiaddr: group.As4(), Interface: a.As4()}
		return control(rc, func(fd uintptr) error {
			return syscall.SetsockoptIPMreq(int(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, m)
		})
	}
	m := &syscall.IPv6Mreq{Multiaddr: group.As16(), Interface: uint32(ifi.Index)}
	return control(rc, func(fd uintptr) error {
		return syscall.SetsockoptIPv6Mreq(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_JOIN_GROUP, m)
	})
}

func sysSetInterface(rc syscall.RawConn, v6 bool, ifi *net.Interface) error {
	if v6 {
		return control(rc, func(fd uintptr) error {
			return syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_MULTICAST_IF, ifi.Index)
		})
	}
	a := ifaceAddr4(ifi)
	if !a.IsValid() {
		return errors.New("mdns: interface has no IPv4 address")
	}
	return control(rc, func(fd uintptr) error {
		return syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, a.As4())
	})
}

// sysParseOOB extracts the received TTL / hop limit (-1 if absent), the
// destination address and the interface index (IP_PKTINFO, IPV6_PKTINFO).
func sysParseOOB(oob []byte, v6 bool) (hop int, dst netip.Addr, ifIndex int) {
	hop = -1
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return hop, dst, 0
	}
	for _, m := range msgs {
		typ := int(m.Header.Type)
		switch {
		case v6 && m.Header.Level == syscall.IPPROTO_IPV6 && typ == cmsgHopLimit6 && len(m.Data) >= 4:
			hop = int(int32(binary.NativeEndian.Uint32(m.Data)))
		case v6 && m.Header.Level == syscall.IPPROTO_IPV6 && typ == cmsgPktinfo6 && len(m.Data) >= 20:
			// struct in6_pktinfo { in6_addr ipi6_addr; uint ipi6_ifindex; }
			dst = netip.AddrFrom16([16]byte(m.Data[:16]))
			ifIndex = int(binary.NativeEndian.Uint32(m.Data[16:20]))
		case !v6 && m.Header.Level == syscall.IPPROTO_IP && typ == cmsgTTL4:
			if len(m.Data) >= 4 {
				hop = int(int32(binary.NativeEndian.Uint32(m.Data)))
			} else if len(m.Data) >= 1 { // darwin: u_char
				hop = int(m.Data[0])
			}
		case !v6 && m.Header.Level == syscall.IPPROTO_IP && typ == cmsgPktinfo4 && len(m.Data) >= 12:
			// struct in_pktinfo { int ipi_ifindex; in_addr ipi_spec_dst; in_addr ipi_addr; }
			ifIndex = int(int32(binary.NativeEndian.Uint32(m.Data[:4])))
			dst = netip.AddrFrom4([4]byte(m.Data[8:12]))
		}
	}
	if hop > 255 || hop < -1 {
		hop = -1
	}
	return hop, dst, ifIndex
}
