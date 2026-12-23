package mdns

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"syscall"
)

// SystemMulticast returns the MulticastNet of the host, built on stdlib net
// plus a few socket options set through syscall.RawConn (no cgo; no x/sys,
// which x/net/ipv4 and ipv6 would add to go.mod):
//
//   - net.ListenMulticastUDP binds the wildcard address on port 5353 with
//     SO_REUSEADDR (Linux, Windows) or SO_REUSEADDR + SO_REUSEPORT (darwin
//     and the BSDs), so it shares the port with avahi, systemd-resolved,
//     mDNSResponder or another browser where they also allow sharing (as
//     Chromium's AllowAddressSharingForMulticast does). "udp6" sockets are
//     IPV6_V6ONLY, so the IPv4 and IPv6 sockets do not collide. Further
//     interfaces join with IP_ADD_MEMBERSHIP / IPV6_JOIN_GROUP. With
//     several sharers on Linux, unicast datagrams to 5353 reach only one
//     socket; we only use multicast, so that does not matter.
//   - Outgoing TTL / hop limit is 255 (RFC 6762 section 11) and multicast
//     loopback is re-enabled (the stdlib turns it off), so two browsers on
//     one host can resolve each other (linux, darwin, windows).
//   - The received TTL / hop limit, destination address and interface come
//     from IP_RECVTTL / IPV6_RECVHOPLIMIT and IP_PKTINFO / IPV6_PKTINFO
//     control messages on linux and darwin. Package syscall has neither on
//     Windows: HopLimit is -1, Dst invalid and IfIndex 0 there, so only the
//     source-address check applies and replies go out on every joined
//     interface. The Windows DNS Client service may hold 5353
//     exclusively; then ListenMulticast fails and Register fails safe.
//   - Each send selects the outgoing interface with IP_MULTICAST_IF /
//     IPV6_MULTICAST_IF.
//   - Other GOOS values get the plain stdlib socket: one interface, stdlib
//     defaults (multicast TTL 1, no loopback, no received TTL).
func SystemMulticast() MulticastNet { return systemMulticast{} }

type systemMulticast struct{}

func (systemMulticast) ListenMulticast(group netip.AddrPort, ifaces []string) (MulticastConn, error) {
	if !group.Addr().IsMulticast() || group.Port() == 0 {
		return nil, fmt.Errorf("mdns: %v is not a multicast group", group)
	}
	v6 := group.Addr().Is6()
	var ifis []*net.Interface
	for _, name := range ifaces {
		ifi, err := net.InterfaceByName(name)
		if err != nil || ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		if !v6 && !ifaceAddr4(ifi).IsValid() {
			continue
		}
		ifis = append(ifis, ifi)
	}
	if len(ifis) == 0 {
		return nil, errors.New("mdns: no multicast-capable interface")
	}
	network := "udp4"
	if v6 {
		network = "udp6"
	}
	gaddr := net.UDPAddrFromAddrPort(group)
	// The first interface that accepts the join creates the socket.
	var uc *net.UDPConn
	var err error
	first := 0
	for ; first < len(ifis); first++ {
		uc, err = net.ListenMulticastUDP(network, ifis[first], gaddr)
		if err == nil {
			break
		}
	}
	if uc == nil {
		return nil, fmt.Errorf("mdns: listen %v: %w", group, err)
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		uc.Close()
		return nil, fmt.Errorf("mdns: %w", err)
	}
	sc := &systemConn{uc: uc, rc: rc, v6: v6, group: group}
	sc.ttlKnown = sysConfigure(rc, v6)
	joined := []*net.Interface{ifis[first]}
	for _, ifi := range ifis[first+1:] {
		if sysJoin(rc, group.Addr(), ifi) == nil {
			joined = append(joined, ifi)
		}
	}
	sc.ifis = joined
	return sc, nil
}

// ifaceAddr4 is the first IPv4 address of ifi (IPv4 multicast options name
// interfaces by address).
func ifaceAddr4(ifi *net.Interface) netip.Addr {
	addrs, err := ifi.Addrs()
	if err != nil {
		return netip.Addr{}
	}
	for _, a := range addrs {
		if in, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(in.IP); ok && ip.Unmap().Is4() {
				return ip.Unmap()
			}
		}
	}
	return netip.Addr{}
}

type systemConn struct {
	uc       *net.UDPConn
	rc       syscall.RawConn
	v6       bool
	group    netip.AddrPort
	ttlKnown bool // control messages enabled
	ifis     []*net.Interface

	wmu sync.Mutex // serializes IP_MULTICAST_IF + send
}

func (c *systemConn) ReadFrom(p []byte) (int, RecvInfo, error) {
	var oob [128]byte
	n, oobn, _, from, err := c.uc.ReadMsgUDPAddrPort(p, oob[:])
	info := RecvInfo{From: from, HopLimit: -1}
	if err != nil {
		return 0, info, err
	}
	if c.ttlKnown && oobn > 0 && oobn <= len(oob) {
		info.HopLimit, info.Dst, info.IfIndex = sysParseOOB(oob[:oobn], c.v6)
	}
	return n, info, nil
}

func (c *systemConn) WriteTo(p []byte, to netip.AddrPort, ifIndex int) error {
	if !to.Addr().IsMulticast() {
		_, err := c.uc.WriteToUDPAddrPort(p, to)
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if ifIndex != 0 && !slices.ContainsFunc(c.ifis, func(ifi *net.Interface) bool { return ifi.Index == ifIndex }) {
		ifIndex = 0 // not joined there: every joined interface
	}
	var firstErr error
	for _, ifi := range c.ifis {
		if ifIndex != 0 && ifi.Index != ifIndex {
			continue
		}
		err := sysSetInterface(c.rc, c.v6, ifi)
		if err == nil {
			_, err = c.uc.WriteToUDPAddrPort(p, to)
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (c *systemConn) Close() error { return c.uc.Close() }

// control runs fn on the socket descriptor.
func control(rc syscall.RawConn, fn func(fd uintptr) error) error {
	var ferr error
	if err := rc.Control(func(fd uintptr) { ferr = fn(fd) }); err != nil {
		return err
	}
	return ferr
}
