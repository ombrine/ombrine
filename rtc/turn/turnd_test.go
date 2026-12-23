package turn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	"browser/internal/rtctest/turnd"
	"browser/internal/rtctest/vnet"
	"browser/rtc"
)

// Integration tests: the sans-I/O client over vnet against turnd, the
// independent server implementation.

const (
	tdServer = "203.0.113.1"
	tdClient = "198.51.100.2"
	tdPeer   = "192.0.2.50"
)

type tdEnv struct {
	t      *testing.T
	w      *vnet.World
	srv    *turnd.Server
	ch, ph *vnet.Host
	peer   *vnet.UDPConn
	peerAP netip.AddrPort
}

func newTD(t *testing.T, mod func(*turnd.Config)) *tdEnv {
	t.Helper()
	w := vnet.NewWorld(vnet.NewClock(time.Unix(1_700_000_000, 0)), 3)
	mk := func(name, a string) *vnet.Host {
		h := w.NewHost(name)
		if _, err := h.AddInterface("eth0", netip.MustParseAddr(a), rtc.NetEthernet, vnet.LinkConfig{Delay: 5 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
		return h
	}
	sh := mk("turn", tdServer)
	e := &tdEnv{t: t, w: w, ch: mk("client", tdClient), ph: mk("peer", tdPeer)}
	ca, err := turnd.NewTestCA("turn.test")
	if err != nil {
		t.Fatal(err)
	}
	w.SetTLSConfig(ca.ClientConfig())
	cfg := turnd.Config{
		Users:     map[string]string{"alice": "secret"},
		RelayNet:  sh,
		RelayIP:   netip.MustParseAddr(tdServer),
		Clock:     w.Clock,
		Scheduler: w.Clock.Scheduler(),
		TLS:       ca.ServerConfig(),
	}
	if mod != nil {
		mod(&cfg)
	}
	if e.srv, err = turnd.New(cfg); err != nil {
		t.Fatal(err)
	}
	udp, err := sh.ListenUDP(netip.MustParseAddrPort(tdServer + ":3478"))
	if err != nil {
		t.Fatal(err)
	}
	e.srv.ServeUDP(udp)
	tl, err := sh.ListenTCP(netip.MustParseAddrPort(tdServer + ":3478"))
	if err != nil {
		t.Fatal(err)
	}
	e.srv.ServeTCP(tl)
	sl, err := sh.ListenTCP(netip.MustParseAddrPort(tdServer + ":5349"))
	if err != nil {
		t.Fatal(err)
	}
	e.srv.ServeTLS(sl)
	e.peerAP = netip.MustParseAddrPort(tdPeer + ":4000")
	if e.peer, err = e.ph.ListenUDPConn(e.peerAP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.srv.Close() })
	return e
}

// tdClient drives one Client over UDP or a TCP/TLS stream.
type tdDriver struct {
	e       *tdEnv
	c       *Client
	tr      Transport
	srvAP   netip.AddrPort
	udp     *vnet.UDPConn
	conn    net.Conn
	in      chan []byte // framed messages from the stream reader
	out     chan []byte // to the stream writer
	got     [][]byte    // peer data delivered by the client
	from    []netip.AddrPort
	atPeer  [][]byte // datagrams the peer received
	peerSrc []netip.AddrPort
	next    time.Time
	sent    uint64 // datagrams/frames written to the server
	toRelay uint64 // datagrams the peer wrote to the relay
}

func (d *tdDriver) peerWrite(b []byte, to netip.AddrPort) {
	d.e.peer.WriteTo(b, to)
	d.toRelay++
}

func (e *tdEnv) client(tr Transport, user, pass string) *tdDriver {
	e.t.Helper()
	d := &tdDriver{e: e, tr: tr, srvAP: netip.MustParseAddrPort(tdServer + ":3478")}
	switch tr {
	case UDP:
		u, err := e.ch.ListenUDPConn(netip.MustParseAddrPort(tdClient + ":0"))
		if err != nil {
			e.t.Fatal(err)
		}
		d.udp = u
	default:
		if tr == TLS {
			d.srvAP = netip.MustParseAddrPort(tdServer + ":5349")
		}
		type res struct {
			c   net.Conn
			err error
		}
		ch := make(chan res, 1)
		go func() {
			var c net.Conn
			var err error
			if tr == TLS {
				c, err = e.ch.DialTLS(context.Background(), d.srvAP, "turn.test")
			} else {
				c, err = e.ch.DialTCP(context.Background(), netip.Addr{}, d.srvAP)
			}
			ch <- res{c, err}
		}()
		var r res
		if !e.w.Clock.StepUntil(func() bool {
			select {
			case r = <-ch:
				return true
			default:
				return false
			}
		}, 5*time.Second) {
			e.t.Fatal("dial did not complete")
		}
		if r.err != nil {
			e.t.Fatal(r.err)
		}
		d.conn = r.c
		d.in, d.out = make(chan []byte, 256), make(chan []byte, 256)
		go func() { // reader
			var f Framer
			buf := make([]byte, 4096)
			defer close(d.in)
			for {
				n, err := d.conn.Read(buf)
				if err != nil {
					return
				}
				if f.Push(buf[:n]) != nil {
					return
				}
				for {
					m, ok, err := f.Next()
					if err != nil || !ok {
						break
					}
					d.in <- append([]byte(nil), m...)
				}
			}
		}()
		go func() { // writer
			for b := range d.out {
				if _, err := d.conn.Write(b); err != nil {
					return
				}
			}
		}()
		e.t.Cleanup(func() { close(d.out); d.conn.Close() })
	}
	d.c = NewClient(Config{Server: d.srvAP, Transport: tr, Username: user, Credential: pass})
	return d
}

func (d *tdDriver) now() time.Time { return d.e.w.Clock.Now() }

func (d *tdDriver) write(b []byte) {
	if b == nil { // SendTo queued it behind a request
		return
	}
	d.sent++
	if d.udp != nil {
		d.udp.WriteTo(b, d.srvAP)
		return
	}
	d.out <- append([]byte(nil), b...)
}

func (d *tdDriver) deliver(b []byte) {
	data, peer, ok := d.c.HandlePacket(d.now(), b, d.srvAP)
	if ok {
		d.got = append(d.got, append([]byte(nil), data...))
		d.from = append(d.from, peer)
	}
}

// pump moves packets once; reports whether anything happened.
func (d *tdDriver) pump() bool {
	moved := false
	buf := make([]byte, 70000)
	if d.udp != nil {
		for {
			n, from, ok := d.udp.TryReadFrom(buf)
			if !ok {
				break
			}
			moved = true
			if from == d.srvAP {
				d.deliver(buf[:n])
			}
		}
	} else {
	loop:
		for {
			select {
			case m, ok := <-d.in:
				if !ok {
					break loop
				}
				moved = true
				d.deliver(m)
			default:
				break loop
			}
		}
	}
	for {
		n, from, ok := d.e.peer.TryReadFrom(buf)
		if !ok {
			break
		}
		moved = true
		d.atPeer = append(d.atPeer, append([]byte(nil), buf[:n]...))
		d.peerSrc = append(d.peerSrc, from)
	}
	out, next := d.c.Poll(d.now())
	for _, b := range out {
		moved = true
		d.write(b)
	}
	d.next = next
	return moved
}

// run advances virtual time up to dur, stopping early when cond holds.
func (d *tdDriver) run(dur time.Duration, cond func() bool) bool {
	clk := d.e.w.Clock
	end := clk.Now().Add(dur)
	for {
		moved := d.pump()
		if cond != nil && cond() {
			return true
		}
		if moved {
			continue
		}
		// turnd's goroutines (and our stream reader) run on wall time:
		// give them a moment to handle what was delivered before moving
		// the clock (packets still in flight are clock events).
		behind := func() bool {
			st := d.e.srv.Stats()
			return st.Handled < d.sent || st.FromPeer < d.toRelay
		}
		for start := time.Now(); behind() && time.Since(start) < 300*time.Microsecond; {
			time.Sleep(20 * time.Microsecond)
		}
		if d.udp == nil {
			idle := true
			for i := 0; i < 10 && idle; i++ {
				time.Sleep(20 * time.Microsecond)
				idle = len(d.in) == 0
			}
			if !idle {
				continue
			}
		}
		if !clk.Now().Before(end) {
			return cond == nil
		}
		t := end
		if !d.next.IsZero() && d.next.Before(t) {
			t = d.next
		}
		if ev, ok := clk.Next(); ok && ev.Before(t) {
			t = ev
		}
		if t.After(clk.Now()) {
			clk.AdvanceTo(t)
		} else {
			clk.Step()
		}
	}
}

func (d *tdDriver) allocate() {
	d.e.t.Helper()
	d.c.Allocate(d.now())
	if !d.run(10*time.Second, func() bool { return d.c.State() != StateAllocating }) || d.c.State() != StateAllocated {
		d.e.t.Fatalf("allocate over %v: %v (%v)", d.tr, d.c.State(), d.c.Err())
	}
}

func (d *tdDriver) sendTo(b []byte, peer netip.AddrPort) {
	d.e.t.Helper()
	w, err := d.c.SendTo(d.now(), b, peer)
	if err != nil {
		d.e.t.Fatalf("SendTo: %v", err)
	}
	d.write(w)
}

func TestTurndRelay(t *testing.T) {
	for _, tr := range []Transport{UDP, TCP, TLS} {
		t.Run(tr.String(), func(t *testing.T) {
			e := newTD(t, nil)
			d := e.client(tr, "alice", "secret")
			d.allocate()
			relayed, _ := d.c.Relayed()
			mapped, _ := d.c.Mapped()
			al := e.srv.Allocations()
			if len(al) != 1 || al[0].Relay != relayed || al[0].Transport != tr.String() {
				t.Fatalf("server allocations %+v, client relayed %v", al, relayed)
			}
			if mapped.Addr() != netip.MustParseAddr(tdClient) {
				t.Fatalf("mapped %v", mapped)
			}
			// Odd sizes exercise ChannelData padding on streams; the first
			// packets go as Send indications until the channel is bound.
			const n = 12
			for i := 0; i < n; i++ {
				d.sendTo(bytes.Repeat([]byte{byte('a' + i)}, i+1), e.peerAP)
				d.run(20*time.Millisecond, nil)
			}
			if !d.run(2*time.Second, func() bool { return len(d.atPeer) >= n }) {
				t.Fatalf("peer got %d/%d", len(d.atPeer), n)
			}
			for i, b := range d.atPeer {
				if d.peerSrc[i] != relayed || len(b) != i+1 || b[0] != byte('a'+i) {
					t.Fatalf("peer packet %d: %q from %v", i, b, d.peerSrc[i])
				}
			}
			for i := 0; i < n; i++ {
				d.peerWrite(bytes.Repeat([]byte{byte('A' + i)}, 2*i+1), relayed)
			}
			if !d.run(2*time.Second, func() bool { return len(d.got) >= n }) {
				t.Fatalf("client got %d/%d", len(d.got), n)
			}
			for i, b := range d.got {
				if d.from[i] != e.peerAP || len(b) != 2*i+1 || b[0] != byte('A'+i) {
					t.Fatalf("client packet %d: %q from %v", i, b, d.from[i])
				}
			}
			st := e.srv.Stats()
			if st.ChannelDataIn == 0 || st.ChannelBinds != 1 || st.FramingErrors != 0 || st.Malformed != 0 || st.DropNoPermission != 0 {
				t.Fatalf("server stats %+v", st)
			}
			d.c.Close()
			if !d.run(2*time.Second, func() bool { return len(e.srv.Allocations()) == 0 }) {
				t.Fatalf("allocation not deleted on Close")
			}
		})
	}
}

// Nonces expire every minute and allocations last two: refreshes with
// 438 retries keep a used allocation, its permission and channel alive
// for ten minutes.
func TestTurndStaleNonceRefresh(t *testing.T) {
	for _, tr := range []Transport{UDP, TCP} {
		t.Run(tr.String(), func(t *testing.T) {
			e := newTD(t, func(c *turnd.Config) {
				c.NonceLifetime = time.Minute
				c.DefaultLifetime = 2 * time.Minute
				c.PasswordAlgorithms = true
			})
			d := e.client(tr, "alice", "secret")
			d.allocate()
			relayed, _ := d.c.Relayed()
			for m := 0; m < 10; m++ {
				d.sendTo([]byte(fmt.Sprintf("minute %d", m)), e.peerAP)
				d.run(time.Second, nil) // the permission is installed
				d.peerWrite([]byte("pong"), relayed)
				d.run(time.Minute, nil)
				if d.c.State() != StateAllocated {
					t.Fatalf("minute %d: %v (%v)", m, d.c.State(), d.c.Err())
				}
			}
			st := e.srv.Stats()
			if len(d.atPeer) != 10 || len(d.got) != 10 || st.StaleNonces == 0 || st.Refreshes == 0 || st.AllocsExpired != 0 || st.DropNoPermission != 0 {
				t.Fatalf("peer got %d, client got %d, server %+v", len(d.atPeer), len(d.got), st)
			}
			t.Logf("438 sent %d, refreshes %d, permissions %d, binds %d", st.StaleNonces, st.Refreshes, st.PermissionsCreated, st.ChannelBinds)
		})
	}
}

// A permission that is no longer used lapses after five minutes: the
// server then drops the peer's packets.
func TestTurndPermissionExpiry(t *testing.T) {
	e := newTD(t, nil)
	d := e.client(UDP, "alice", "secret")
	d.allocate()
	relayed, _ := d.c.Relayed()
	d.sendTo([]byte("hello"), e.peerAP)
	d.run(time.Second, nil)
	d.peerWrite([]byte("reply"), relayed)
	d.run(time.Second, nil)
	if len(d.got) != 1 {
		t.Fatalf("client got %d", len(d.got))
	}
	// Twenty idle minutes: the allocation is refreshed; the permission
	// and channel (used in their first period, so refreshed once) lapse.
	d.run(20*time.Minute, nil)
	if d.c.State() != StateAllocated {
		t.Fatalf("allocation: %v", d.c.State())
	}
	al := e.srv.Allocations()
	if len(al) != 1 || len(al[0].Permissions) != 0 || len(al[0].Channels) != 0 {
		t.Fatalf("server state %+v", al)
	}
	before := e.srv.Stats().DropNoPermission
	d.peerWrite([]byte("late"), relayed)
	d.run(time.Second, nil)
	if len(d.got) != 1 || e.srv.Stats().DropNoPermission != before+1 {
		t.Fatalf("late packet: client got %d, drops %d->%d", len(d.got), before, e.srv.Stats().DropNoPermission)
	}
	// Using it again re-creates the permission and a channel.
	d.sendTo([]byte("again"), e.peerAP)
	d.run(time.Second, nil)
	d.peerWrite([]byte("back"), relayed)
	if !d.run(time.Second, func() bool { return len(d.got) == 2 }) {
		t.Fatalf("after re-permit: client got %d", len(d.got))
	}
}

func TestTurndAuthFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		mis  turnd.Misbehaviour
		pass string
		want error
	}{
		{"wrong-password", 0, "nope", ErrAuth},
		{"always-401", turnd.Always401, "secret", ErrAuth},
		{"always-438", turnd.AlwaysStaleNonce, "secret", nil},
		{"bad-integrity", turnd.BadIntegrity, "secret", ErrTimeout},
		{"never-respond", turnd.NeverRespond, "secret", ErrTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTD(t, func(c *turnd.Config) { c.Misbehave = tc.mis })
			d := e.client(UDP, "alice", tc.pass)
			d.c.Allocate(d.now())
			d.run(60*time.Second, func() bool { return d.c.State() == StateFailed })
			if d.c.State() != StateFailed {
				t.Fatalf("state %v", d.c.State())
			}
			if tc.want != nil && !errors.Is(d.c.Err(), tc.want) {
				t.Fatalf("err %v, want %v", d.c.Err(), tc.want)
			}
			// Bounded: no retry storm against a broken server.
			if st := e.srv.Stats(); st.Requests > 8 {
				t.Fatalf("%d requests", st.Requests)
			}
			t.Logf("%v after %d requests", d.c.Err(), e.srv.Stats().Requests)
		})
	}
}

// ShortLifetimes (30 s): refreshes keep the allocation for five minutes.
func TestTurndShortLifetimes(t *testing.T) {
	e := newTD(t, func(c *turnd.Config) { c.Misbehave = turnd.ShortLifetimes })
	d := e.client(TCP, "alice", "secret")
	d.allocate()
	d.run(5*time.Minute, nil)
	if d.c.State() != StateAllocated || len(e.srv.Allocations()) != 1 || e.srv.Stats().AllocsExpired != 0 {
		t.Fatalf("state %v, allocations %d, stats %+v", d.c.State(), len(e.srv.Allocations()), e.srv.Stats())
	}
}
