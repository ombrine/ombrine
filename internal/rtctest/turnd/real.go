package turnd

import (
	"errors"
	"fmt"
	"net"
	"net/netip"

	"browser/rtc"
)

// Real-socket adapters for the lab binary (stdlib net; this package is
// test-only and never linked into the browser).

type udpConn struct{ c *net.UDPConn }

// ListenUDP opens a real UDP socket as an rtc.PacketConn.
func ListenUDP(local netip.AddrPort) (rtc.PacketConn, error) {
	network := "udp"
	if local.Addr().Is4() {
		network = "udp4"
	} else if local.Addr().Is6() {
		network = "udp6"
	}
	c, err := net.ListenUDP(network, net.UDPAddrFromAddrPort(local))
	if err != nil {
		return nil, err
	}
	return &udpConn{c: c}, nil
}

func (u *udpConn) ReadFrom(p []byte) (int, netip.AddrPort, error) {
	n, from, err := u.c.ReadFromUDPAddrPort(p)
	if err != nil {
		if errors.Is(err, net.ErrClosed) {
			return 0, netip.AddrPort{}, fmt.Errorf("turnd: %w", rtc.ErrClosed)
		}
		return 0, netip.AddrPort{}, err
	}
	return n, unmapAP(from), nil
}

func (u *udpConn) WriteTo(p []byte, to netip.AddrPort) (int, error) {
	return u.c.WriteToUDPAddrPort(p, to)
}

func (u *udpConn) LocalAddr() netip.AddrPort {
	if a, ok := u.c.LocalAddr().(*net.UDPAddr); ok {
		return unmapAP(a.AddrPort())
	}
	return netip.AddrPort{}
}

func (u *udpConn) Close() error { return u.c.Close() }

// SystemRelayNet opens relay sockets with ListenUDP.
type SystemRelayNet struct{}

// ListenUDP implements RelayNet.
func (SystemRelayNet) ListenUDP(local netip.AddrPort) (rtc.PacketConn, error) {
	return ListenUDP(local)
}
