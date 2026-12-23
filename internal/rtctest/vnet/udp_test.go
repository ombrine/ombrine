package vnet

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"browser/rtc"
)

func TestUDPLatencyAndAddresses(t *testing.T) {
	w := New(1)
	a := mustHost(t, w.Internet(), "a", "203.0.113.1", 10*time.Millisecond)
	b := mustHost(t, w.Internet(), "b", "203.0.113.2", 10*time.Millisecond)
	ca := mustUDP(t, a, "")
	cb := mustUDP(t, b, "203.0.113.2:1000")
	if ca.LocalAddr().Addr() != addr("203.0.113.1") || ca.LocalAddr().Port() < ephemeralPortFirst {
		t.Fatalf("ephemeral bind %v", ca.LocalAddr())
	}
	if _, err := b.ListenUDP(ap("203.0.113.2:1000")); !errors.Is(err, ErrAddrInUse) {
		t.Fatalf("conflict: %v", err)
	}
	if _, err := b.ListenUDP(ap("203.0.113.9:1000")); !errors.Is(err, ErrAddrNotAvail) {
		t.Fatalf("foreign address: %v", err)
	}
	var arrived time.Time
	cb.SetNotify(func() { arrived = w.Clock.Now() })
	sent := w.Clock.Now()
	send(t, ca, cb.LocalAddr(), "hello")
	w.Clock.Advance(time.Second)
	if d := arrived.Sub(sent); d != 20*time.Millisecond {
		t.Fatalf("one-way delay %v", d)
	}
	if got := drain(cb); len(got) != 1 || got[0].data != "hello" || got[0].from != ca.LocalAddr() {
		t.Fatalf("got %v", got)
	}
	// Mutating the caller's buffer after WriteTo does not change the datagram.
	buf := []byte("abc")
	ca.WriteTo(buf, cb.LocalAddr())
	buf[0] = 'X'
	w.Clock.Advance(time.Second)
	if got := drain(cb); got[0].data != "abc" {
		t.Fatalf("payload aliased: %q", got[0].data)
	}
	// Truncation into a short buffer.
	send(t, ca, cb.LocalAddr(), "0123456789")
	w.Clock.Advance(time.Second)
	small := make([]byte, 4)
	if n, _, ok := cb.TryReadFrom(small); !ok || n != 4 || string(small) != "0123" {
		t.Fatalf("truncated read %d %q", n, small)
	}
}

func TestUDPReadFromBlocksAndClose(t *testing.T) {
	w := New(1)
	a := mustHost(t, w.Internet(), "a", "203.0.113.1", time.Millisecond)
	b := mustHost(t, w.Internet(), "b", "203.0.113.2", time.Millisecond)
	ca := mustUDP(t, a, "")
	cb := mustUDP(t, b, "")
	type res struct {
		s   string
		err error
	}
	ch := make(chan res, 2)
	go func() {
		buf := make([]byte, 100)
		n, _, err := cb.ReadFrom(buf)
		ch <- res{string(buf[:n]), err}
		_, _, err = cb.ReadFrom(buf)
		ch <- res{"", err}
	}()
	send(t, ca, cb.LocalAddr(), "wake")
	w.Clock.Advance(10 * time.Millisecond)
	select {
	case r := <-ch:
		if r.err != nil || r.s != "wake" {
			t.Fatalf("read %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReadFrom did not wake")
	}
	cb.Close()
	select {
	case r := <-ch:
		if !errors.Is(r.err, rtc.ErrClosed) || !errors.Is(r.err, net.ErrClosed) {
			t.Fatalf("after close: %v", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReadFrom did not unblock on Close")
	}
	if _, err := cb.WriteTo([]byte("x"), ca.LocalAddr()); !errors.Is(err, rtc.ErrClosed) {
		t.Fatalf("write after close: %v", err)
	}
	if err := cb.Close(); err != nil {
		t.Fatal(err)
	}
	// The port is free again.
	if _, err := b.ListenUDP(cb.LocalAddr()); err != nil {
		t.Fatal(err)
	}
}

func TestUDPQueueBoundAndMisuse(t *testing.T) {
	w := New(1)
	a := mustHost(t, w.Internet(), "a", "203.0.113.1", 0)
	b := mustHost(t, w.Internet(), "b", "203.0.113.2", 0)
	ca, cb := mustUDP(t, a, ""), mustUDP(t, b, "")
	for i := 0; i < maxQueuedDatagrams+88; i++ {
		send(t, ca, cb.LocalAddr(), "x")
	}
	w.Clock.Advance(time.Millisecond)
	if s := cb.Stats(); s.Received != maxQueuedDatagrams || s.QueueDropped != 88 || cb.Pending() != maxQueuedDatagrams {
		t.Fatalf("stats %+v pending %d", s, cb.Pending())
	}
	// Unroutable, wrong family, port nobody listens on: dropped and counted.
	send(t, ca, ap("192.0.2.77:9"), "x")
	send(t, ca, ap("[2001:db8::1]:9"), "x")
	send(t, ca, ap("203.0.113.2:9"), "x")
	w.Clock.Advance(time.Millisecond)
	st := w.Stats()
	if st.Unroutable != 1 || st.FamilyMismatch != 1 || st.NoSocket != 1 {
		t.Fatalf("world stats %+v", st)
	}
	if _, err := ca.WriteTo([]byte("x"), netip.AddrPort{}); err == nil {
		t.Fatal("invalid destination accepted")
	}
	if _, err := ca.WriteTo(make([]byte, maxUDPPayload+1), cb.LocalAddr()); !errors.Is(err, rtc.ErrTooLarge) {
		t.Fatalf("oversized: %v", err)
	}
}

func TestInterfacesAndDown(t *testing.T) {
	w := New(1)
	nat := mustNAT(t, w.Internet(), NATConfig{PublicIP: addr("198.51.100.1"), LAN: pfx("10.0.0.0/24"), Type: FullCone})
	h := nat.NewHost("laptop")
	wifi, err := h.AddInterface("wlan0", addr("10.0.0.2"), rtc.NetWiFi, LinkConfig{Delay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	eth, err := h.AddInterfaceOn(w.Internet(), "eth0", addr("203.0.113.50"), rtc.NetEthernet, LinkConfig{Delay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := eth.AddAddress(addr("2001:db8::50")); err != nil {
		t.Fatal(err)
	}
	ifs, _ := h.Interfaces()
	if len(ifs) != 2 || ifs[0].Name != "wlan0" || !ifs[0].Default || ifs[0].Kind != rtc.NetWiFi || ifs[0].Addrs[0] != pfx("10.0.0.2/24") {
		t.Fatalf("interfaces %+v", ifs)
	}
	if len(ifs[1].Addrs) != 2 || ifs[1].Addrs[1] != pfx("2001:db8::50/128") {
		t.Fatalf("eth addrs %+v", ifs[1].Addrs)
	}
	s := mustUDP(t, mustHost(t, w.Internet(), "s", "203.0.113.10", time.Millisecond), "203.0.113.10:3478")
	c := mustUDP(t, h, "") // default interface: wlan0
	if c.LocalAddr().Addr() != addr("10.0.0.2") {
		t.Fatalf("default bind %v", c.LocalAddr())
	}
	wifi.SetUp(false)
	send(t, c, s.LocalAddr(), "lost")
	w.Clock.Advance(10 * time.Millisecond)
	if len(drain(s)) != 0 {
		t.Fatal("sent through a down interface")
	}
	ifs, _ = h.Interfaces()
	if len(ifs) != 1 || ifs[0].Name != "eth0" || !ifs[0].Default {
		t.Fatalf("after down %+v", ifs)
	}
	c2 := mustUDP(t, h, "") // now binds eth0
	if c2.LocalAddr().Addr() != addr("203.0.113.50") {
		t.Fatalf("bind after switch %v", c2.LocalAddr())
	}
	send(t, c2, s.LocalAddr(), "via eth")
	w.Clock.Advance(10 * time.Millisecond)
	if got := drain(s); len(got) != 1 {
		t.Fatalf("eth delivery %v", got)
	}
	// Datagrams in flight to an interface that goes down are dropped.
	send(t, s, c2.LocalAddr(), "in flight")
	eth.SetUp(false)
	w.Clock.Advance(10 * time.Millisecond)
	if len(drain(c2)) != 0 || w.Stats().IfaceDown == 0 {
		t.Fatal("delivered to a down interface")
	}
	eth.SetUp(true)
	wifi.SetUp(true)
	// IPv6 between two hosts.
	v6 := mustUDP(t, h, "[2001:db8::50]:7000")
	o := mustHost(t, w.Internet(), "o", "2001:db8::99", time.Millisecond)
	ov6 := mustUDP(t, o, "")
	send(t, ov6, v6.LocalAddr(), "six")
	w.Clock.Advance(10 * time.Millisecond)
	if got := drain(v6); len(got) != 1 || got[0].from != ov6.LocalAddr() {
		t.Fatalf("ipv6 %v", got)
	}
	// Host-internal delivery (own address and loopback).
	l1 := mustUDP(t, h, "127.0.0.1:1")
	l2 := mustUDP(t, h, "127.0.0.1:2")
	send(t, l1, l2.LocalAddr(), "lo")
	w.Clock.Advance(0)
	if len(drain(l2)) != 1 {
		t.Fatal("loopback delivery")
	}
}

func TestResolve(t *testing.T) {
	w := New(1)
	h := mustHost(t, w.Internet(), "a", "203.0.113.1", 0)
	w.AddDNS("Stun.Example.", addr("203.0.113.10"), addr("2001:db8::10"))
	got, err := h.Resolve(context.Background(), "stun.example")
	if err != nil || len(got) != 2 || got[0] != addr("203.0.113.10") {
		t.Fatalf("resolve %v %v", got, err)
	}
	var dnsErr *net.DNSError
	if _, err := h.Resolve(context.Background(), "nope.example"); !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
		t.Fatalf("missing name: %v", err)
	}
	if got, _ := h.Resolve(context.Background(), "192.0.2.1"); len(got) != 1 || got[0] != addr("192.0.2.1") {
		t.Fatalf("literal %v", got)
	}
}

// scenario runs an impaired exchange across a NAT and returns a
// fingerprint of everything observable.
func scenario(t *testing.T, seed uint64) (string, NATStats, LinkStats) {
	w := New(seed)
	imp := LinkConfig{Delay: 5 * time.Millisecond, Jitter: 3 * time.Millisecond, Loss: 0.05, Duplicate: 0.02, Reorder: 0.05, BandwidthBps: 2_000_000, QueueBytes: 8000}
	nat := mustNAT(t, w.Internet(), NATConfig{PublicIP: addr("198.51.100.1"), LAN: pfx("10.0.0.0/24"), Type: PortRestricted, Uplink: imp})
	a := mustUDP(t, mustHost(t, nat, "a", "10.0.0.2", time.Millisecond), "")
	bh := mustHost(t, w.Internet(), "b", "203.0.113.2", time.Millisecond)
	b := mustUDP(t, bh, "203.0.113.2:5000")
	var log []byte
	b.SetNotify(func() {
		for _, m := range drain(b) {
			log = append(log, []byte(w.Clock.Now().Sub(Epoch).String()+m.data+";")...)
			b.WriteTo([]byte("r"+m.data), m.from)
		}
	})
	for i := 0; i < 2000; i++ {
		send(t, a, b.LocalAddr(), string(rune('a'+i%26))+string(rune('0'+i%10)))
		w.Clock.Advance(time.Millisecond)
	}
	w.Clock.Advance(time.Second)
	for _, m := range drain(a) {
		log = append(log, m.data...)
	}
	return string(log), nat.Stats(), nat.Uplink().AB.Stats()
}

func TestDeterminism(t *testing.T) {
	l1, n1, s1 := scenario(t, 77)
	l2, n2, s2 := scenario(t, 77)
	if l1 != l2 || n1 != n2 || s1 != s2 {
		t.Fatalf("runs differ:\n%+v %+v\n%+v %+v", n1, s1, n2, s2)
	}
	if s1.Lost == 0 || s1.Duplicated == 0 {
		t.Fatalf("impairments inactive: %+v", s1)
	}
	l3, _, _ := scenario(t, 78)
	if l3 == l1 {
		t.Fatal("different seeds gave identical runs")
	}
}
