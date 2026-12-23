package vnet

import (
	"net/netip"
	"testing"
	"time"

	"browser/rtc"
)

var (
	ap   = netip.MustParseAddrPort
	addr = netip.MustParseAddr
	pfx  = netip.MustParsePrefix
)

func mustNAT(t *testing.T, r *Router, cfg NATConfig) *Router {
	t.Helper()
	n, err := r.NewNAT(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func mustHost(t *testing.T, r *Router, name, a string, delay time.Duration) *Host {
	t.Helper()
	h := r.NewHost(name)
	if _, err := h.AddInterface("eth0", addr(a), rtc.NetEthernet, LinkConfig{Delay: delay}); err != nil {
		t.Fatal(err)
	}
	return h
}

func mustUDP(t *testing.T, h *Host, local string) *UDPConn {
	t.Helper()
	var l netip.AddrPort
	if local != "" {
		l = ap(local)
	}
	c, err := h.ListenUDPConn(l)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type rx struct {
	from netip.AddrPort
	data string
}

func drain(c *UDPConn) []rx {
	var out []rx
	buf := make([]byte, 2048)
	for {
		n, from, ok := c.TryReadFrom(buf)
		if !ok {
			return out
		}
		out = append(out, rx{from, string(buf[:n])})
	}
}

func send(t *testing.T, c *UDPConn, to netip.AddrPort, msg string) {
	t.Helper()
	if _, err := c.WriteTo([]byte(msg), to); err != nil {
		t.Fatal(err)
	}
}
