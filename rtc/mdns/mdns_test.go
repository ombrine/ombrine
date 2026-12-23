package mdns

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/netip"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"browser/rtc"
)

type env struct {
	link *fakeLink
	clk  *fakeClock
}

func newEnv() *env { return &env{link: newFakeLink(), clk: newFakeClock()} }

func (e *env) open(t *testing.T, a4, a6 string, l Limits) (*Conn, *fakeNet) {
	t.Helper()
	n := newFakeNet(e.link, a4, a6)
	c, err := OpenConfig(Config{Net: n, Limits: l, Clock: e.clk, Scheduler: e.clk})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, n
}

type result struct {
	addr netip.Addr
	err  error
}

func resolveAsync(c *Conn, ctx context.Context, name string) chan result {
	ch := make(chan result, 1)
	go func() {
		a, err := c.Resolve(ctx, name)
		ch <- result{a, err}
	}()
	return ch
}

func waitResult(t *testing.T, ch chan result) result {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("Resolve did not return")
		return result{}
	}
}

func (c *Conn) pendingWaiters(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if q := c.pending[name]; q != nil {
		return q.waiters
	}
	return 0
}

func (c *Conn) queued() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, s := range c.socks {
		n += len(s.queue)
	}
	return n
}

const peerName = "0f1e2d3c-4b5a-4987-a6b5-c4d3e2f1a0b9.local"

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\.local$`)

func parse(t *testing.T, b []byte) message {
	t.Helper()
	var p dnsmessage.Parser
	var m message
	if !parseMessage(&p, b, &m) {
		t.Fatalf("unparsable packet %x", b)
	}
	return m
}

func TestRegisterResolve(t *testing.T) {
	e := newEnv()
	a, _ := e.open(t, "10.0.0.1", "fd00::1", Limits{})
	b, _ := e.open(t, "10.0.0.2", "fd00::2", Limits{})
	ctx := context.Background()
	for _, ip := range []string{"10.0.0.1", "fd00::1"} {
		want := netip.MustParseAddr(ip)
		name, release := a.Register(want)
		defer release()
		if !uuidRE.MatchString(name) {
			t.Fatalf("name %q is not a lowercase UUID v4 .local name", name)
		}
		got, err := b.Resolve(ctx, name)
		if err != nil || got != want {
			t.Fatalf("Resolve(%s) = %v, %v; want %v", ip, got, err, want)
		}
		// Upper case is canonicalized; the second lookup is a cache hit.
		before := e.link.countQueries(name)
		got, err = b.Resolve(ctx, strings.ToUpper(name[:36])+".LOCAL")
		if err != nil || got != want {
			t.Fatalf("cached Resolve = %v, %v", got, err)
		}
		if n := e.link.countQueries(name); n != before {
			t.Fatalf("cache hit sent %d queries", n-before)
		}
		// Our own name resolves locally.
		got, err = a.Resolve(ctx, name)
		if err != nil || got != want {
			t.Fatalf("own Resolve = %v, %v", got, err)
		}
	}
}

func TestAnnouncementWire(t *testing.T) {
	e := newEnv()
	n := newFakeNet(e.link, "10.0.0.1", "fd00::1")
	c, err := OpenConfig(Config{Net: n, Clock: e.clk, Scheduler: e.clk, Rand: &seqReader{}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	sn := e.link.sniff(group4, "10.0.0.9")
	name, release := c.Register(netip.MustParseAddr("10.0.0.1"))
	pk := sn.recv(t)
	// Chromium layout: header, A record (cache-flush, TTL 120), NSEC in the
	// additional section with a pointer to its own name (offset 0x46).
	enc := hex.EncodeToString(appendName(nil, name))
	want := "000084000000000100000001" + enc + "0001800100000078" + "00040a000001" +
		enc + "002f800100000078" + "0005c046000140"
	if got := hex.EncodeToString(pk.b); got != want {
		t.Fatalf("announcement\n got %s\nwant %s", got, want)
	}
	m := parse(t, pk.b)
	if !m.response || len(m.answers) != 2 || m.answers[0].ttl != recordTTL ||
		m.answers[1].rtype != typeNSEC || !m.answers[1].has4 || m.answers[1].has6 {
		t.Fatalf("parsed announcement %+v", m)
	}
	if sn.drain() != 0 {
		t.Fatal("second announcement sent without delay")
	}
	e.clk.Advance(time.Second)
	if pk2 := sn.recv(t); string(pk2.b) != string(pk.b) {
		t.Fatal("second announcement differs")
	}
	e.clk.Advance(10 * time.Second)
	if sn.drain() != 0 {
		t.Fatal("more than two announcements")
	}
	release()
	pk3 := sn.recv(t) // goodbye: per-response slot is free again
	m = parse(t, pk3.b)
	if len(m.answers) != 1 || m.answers[0].ttl != 0 || m.answers[0].rtype != typeA {
		t.Fatalf("goodbye %+v", m)
	}
}

func TestReleaseGoodbye(t *testing.T) {
	e := newEnv()
	a, na := e.open(t, "10.0.0.1", "fd00::1", Limits{})
	b, _ := e.open(t, "10.0.0.2", "fd00::2", Limits{})
	_, relB := b.Register(netip.MustParseAddr("10.0.0.2")) // keeps b joined
	defer relB()
	sn := e.link.sniff(group4, "10.0.0.9")
	ctx := context.Background()
	name, release := a.Register(netip.MustParseAddr("10.0.0.1"))
	if _, err := b.Resolve(ctx, name); err != nil {
		t.Fatal(err)
	}
	if na.openSockets() != 2 {
		t.Fatalf("a has %d sockets open, want 2", na.openSockets())
	}
	e.link.quiesce(t) // the IPv6 copy of the answer must not land after the goodbye
	sn.drain()
	release()
	release() // idempotent
	e.clk.Advance(2 * time.Second)
	var bye []byte
	for bye == nil {
		pk := sn.recv(t)
		if m := parse(t, pk.b); m.response && len(m.answers) == 1 && m.answers[0].name == name && m.answers[0].ttl == 0 {
			bye = pk.b
		}
	}
	waitFor(t, "goodbye processed", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		e := b.cache[name]
		return e != nil && !e.v4.addr.IsValid()
	})
	waitFor(t, "a leaves the group", func() bool { return na.openSockets() == 0 })
	ch := resolveAsync(b, ctx, name)
	waitFor(t, "query pending", func() bool { return b.pendingWaiters(name) == 1 })
	e.clk.Advance(3 * time.Second)
	if r := waitResult(t, ch); !errors.Is(r.err, ErrNotResolved) {
		t.Fatalf("after goodbye: %v, %v", r.addr, r.err)
	}
}

func TestNameCap(t *testing.T) {
	e := newEnv()
	a, _ := e.open(t, "10.0.0.1", "fd00::1", Limits{MaxNamesPerProcess: 3})
	var rels []func()
	for i := range 3 {
		name, rel := a.Register(netip.MustParseAddr("10.0.0.1"))
		if name == "" {
			t.Fatalf("register %d failed", i)
		}
		rels = append(rels, rel)
	}
	if name, rel := a.Register(netip.MustParseAddr("10.0.0.1")); name != "" {
		t.Fatal("cap not enforced")
	} else {
		rel()
	}
	rels[0]()
	if name, _ := a.Register(netip.MustParseAddr("10.0.0.1")); name == "" {
		t.Fatal("released slot not reusable")
	}
	for _, bad := range []netip.Addr{{}, netip.MustParseAddr("0.0.0.0"), netip.MustParseAddr("224.0.0.251")} {
		if name, _ := a.Register(bad); name != "" {
			t.Fatalf("Register(%v) = %q", bad, name)
		}
	}
	a.Close()
	if name, rel := a.Register(netip.MustParseAddr("10.0.0.1")); name != "" {
		t.Fatal("Register after Close")
	} else {
		rel()
	}
	for _, r := range rels {
		r() // after Close: no-op
	}
	var nilConn *Conn
	if name, _ := nilConn.Register(netip.MustParseAddr("10.0.0.1")); name != "" {
		t.Fatal("nil Conn registered")
	}
}

func TestResolvePolicy(t *testing.T) {
	e := newEnv()
	b, nb := e.open(t, "10.0.0.2", "fd00::2", Limits{})
	bad := []string{
		"", "foo.local", "example.com", "localhost",
		peerName[:36], peerName + ".", strings.TrimSuffix(peerName, ".local") + ".lan",
		"0f1e2d3c-4b5a-4987-a6b5-c4d3e2f1a0bg.local", "0f1e2d3c_4b5a-4987-a6b5-c4d3e2f1a0b9.local",
		"0f1e2d3c-4b5a-4987-a6b5-c4d3e2f1a0b9xlocal", "10.0.0.1", "[fd00::1]",
		strings.Repeat("a", 10000), "0f1e2d3c-4b5a-4987-a6b5-c4d3e2f1a0b9.local\x00",
		"0f1e2d3c-4b5a-4987-a6b5-c4d3e2f1a0b\u00e9.local",
	}
	for _, name := range bad {
		if _, err := b.Resolve(context.Background(), name); !errors.Is(err, rtc.ErrPolicy) {
			t.Errorf("Resolve(%q) err = %v, want ErrPolicy", name, err)
		}
		if _, err := b.NewResolver().Resolve(context.Background(), name); !errors.Is(err, rtc.ErrPolicy) {
			t.Errorf("Resolver.Resolve(%q) err = %v, want ErrPolicy", name, err)
		}
	}
	if nb.listens != 0 || len(e.link.sent) != 0 {
		t.Fatalf("refused names opened %d sockets and sent %d packets", nb.listens, len(e.link.sent))
	}
}

// answerPkt builds a response for name -> addrs (with NSEC unless noNSEC).
func answerPkt(name string, ttl uint32, noNSEC bool, addrs ...string) []byte {
	var recs []*record
	for _, a := range addrs {
		recs = append(recs, &record{name: name, addr: netip.MustParseAddr(a)})
	}
	b := resolutionPacket(recs, ttl)
	if noNSEC {
		b = resolutionPacket(recs, 0)
		// Restore the TTL of the address records.
		m := b[:0:0]
		m = appendHeader(m, flagsResponse, 0, len(recs), 0, 0)
		for _, r := range recs {
			m = appendAddrRR(m, r, ttl)
		}
		b = m
	}
	return b
}

var hostile = netip.MustParseAddrPort("10.0.0.66:5353")

func TestResolveFromHostileResponder(t *testing.T) {
	e := newEnv()
	b, _ := e.open(t, "10.0.0.2", "fd00::2", Limits{})
	sn := e.link.sniff(group4, "10.0.0.66")
	ctx := context.Background()
	names := []string{
		"00000000-0000-4000-8000-000000000001.local",
		"00000000-0000-4000-8000-000000000002.local",
		"00000000-0000-4000-8000-000000000003.local",
		"00000000-0000-4000-8000-000000000004.local",
		"00000000-0000-4000-8000-000000000005.local",
	}
	var chs []chan result
	for _, n := range names {
		chs = append(chs, resolveAsync(b, ctx, n))
	}
	for _, n := range names {
		waitFor(t, "queries pending", func() bool { return b.pendingWaiters(n) == 1 })
	}
	// 0: unicast with TTL 64 (possibly routed) is dropped.
	sn.injectTo(answerPkt(names[0], 120, false, "10.0.0.50"), hostile, netip.MustParseAddrPort("10.0.0.2:5353"), 64)
	// 1: refused addresses only.
	for _, a := range []string{"127.0.0.1", "169.254.169.254", "0.0.0.0", "224.0.0.1", "255.255.255.255"} {
		sn.inject(answerPkt(names[1], 120, true, a), hostile, 255)
	}
	for _, a := range []string{"::1", "fe80::1", "fd00:ec2::254", "::ffff:10.0.0.5", "ff02::1", "::"} {
		sn.inject(answerPkt(names[1], 120, true, a), hostile, 255)
	}
	// 2: off-link public source and wrong source port are dropped.
	sn.inject(answerPkt(names[2], 120, false, "10.0.0.50"), netip.MustParseAddrPort("8.8.8.8:5353"), 255)
	sn.inject(answerPkt(names[2], 120, false, "10.0.0.50"), netip.MustParseAddrPort("10.0.0.66:5354"), 255)
	// 3: only an A record without NSEC: partial result at the timeout.
	sn.inject(answerPkt(names[3], 120, true, "192.168.1.7"), hostile, 255)
	// 5: Chromium sends with multicast TTL 1: accepted (sent to the group).
	ch5 := resolveAsync(b, ctx, "00000000-0000-4000-8000-000000000006.local")
	waitFor(t, "query pending", func() bool { return b.pendingWaiters("00000000-0000-4000-8000-000000000006.local") == 1 })
	sn.inject(answerPkt("00000000-0000-4000-8000-000000000006.local", 120, false, "192.168.1.9"), hostile, 1)
	if r := waitResult(t, ch5); r.err != nil || r.addr != netip.MustParseAddr("192.168.1.9") {
		t.Fatalf("TTL 1 multicast answer: %v, %v", r.addr, r.err)
	}
	// Unicast with TTL 255 is accepted (RFC 6762 section 11).
	ch6 := resolveAsync(b, ctx, "00000000-0000-4000-8000-000000000007.local")
	waitFor(t, "query pending", func() bool { return b.pendingWaiters("00000000-0000-4000-8000-000000000007.local") == 1 })
	sn.injectTo(answerPkt("00000000-0000-4000-8000-000000000007.local", 120, false, "192.168.1.10"), hostile, netip.MustParseAddrPort("10.0.0.2:5353"), 255)
	if r := waitResult(t, ch6); r.err != nil || r.addr != netip.MustParseAddr("192.168.1.10") {
		t.Fatalf("TTL 255 unicast answer: %v, %v", r.addr, r.err)
	}
	// 4: dual stack: IPv6 preferred.
	sn.inject(answerPkt(names[4], 120, true, "192.168.1.8", "fd00::8"), hostile, 255)
	r := waitResult(t, chs[4])
	if r.err != nil || r.addr != netip.MustParseAddr("fd00::8") {
		t.Fatalf("dual stack: %v, %v", r.addr, r.err)
	}
	e.link.quiesce(t)
	e.clk.Advance(3 * time.Second)
	for i := range 3 {
		if r := waitResult(t, chs[i]); !errors.Is(r.err, ErrNotResolved) {
			t.Errorf("name %d: %v, %v; want ErrNotResolved", i, r.addr, r.err)
		}
	}
	if r := waitResult(t, chs[3]); r.err != nil || r.addr != netip.MustParseAddr("192.168.1.7") {
		t.Errorf("partial: %v, %v", r.addr, r.err)
	}
}

func TestResponderChecks(t *testing.T) {
	e := newEnv()
	a, _ := e.open(t, "10.0.0.1", "fd00::1", Limits{})
	sn := e.link.sniff(group4, "10.0.0.66")
	x, _ := a.Register(netip.MustParseAddr("10.0.0.1"))
	y, _ := a.Register(netip.MustParseAddr("10.0.0.1"))
	z, _ := a.Register(netip.MustParseAddr("fd00::1"))
	e.clk.Advance(10 * time.Second) // flush the paced announcements
	sn.drain()
	q := queryPacket(x, typeA)
	sn.injectTo(q, hostile, netip.MustParseAddrPort("10.0.0.1:5353"), 64)             // unicast, TTL 64: dropped
	sn.inject(q, netip.MustParseAddrPort("8.8.8.8:5353"), 255)                        // off-link: dropped
	sn.inject(queryPacket(peerName, typeA), hostile, 255)                             // not our name
	sn.inject(queryPacket(x, 16 /* TXT */), hostile, 255)                             // negative response
	sn.inject(queryPacket(y, typeA), netip.MustParseAddrPort("10.0.0.66:40000"), 255) // any source port
	pk := sn.recv(t)
	m := parse(t, pk.b)
	if len(m.answers) != 2 || m.answers[0].name != x || m.answers[0].rtype != typeNSEC || m.answers[1].rtype != typeA {
		t.Fatalf("want negative response for x first, got %+v", m)
	}
	m = parse(t, sn.recv(t).b)
	if len(m.answers) != 2 || m.answers[0].name != y || m.answers[0].rtype != typeA {
		t.Fatalf("want positive response for y, got %+v", m)
	}
	// QU question (class 0x8001): answered, by multicast.
	quq := queryPacket(z, typeAAAA)
	quq[len(quq)-2] |= 0x80
	sn.inject(quq, hostile, 255)
	m = parse(t, sn.recv(t).b)
	if len(m.answers) != 2 || m.answers[0].name != z || m.answers[0].rtype != typeAAAA || !m.answers[1].has6 || m.answers[1].has4 {
		t.Fatalf("QU answer %+v", m)
	}
	e.link.mu.Lock()
	last := e.link.sent[len(e.link.sent)-1]
	e.link.mu.Unlock()
	if last.to != group4 || last.from.Port() != 5353 {
		t.Fatalf("QU answer sent to %v from %v, want multicast from 5353", last.to, last.from)
	}
	// Per-record rate limit: a repeat within a second waits; duplicates
	// queued meanwhile are suppressed.
	sn.inject(quq, hostile, 255)
	sn.inject(queryPacket(z, typeA), hostile, 255)
	sn.inject(queryPacket(z, typeANY), hostile, 255)
	e.link.quiesce(t)
	if n := a.queued(); n != 1 {
		t.Fatalf("%d answers queued, want 1", n)
	}
	if sn.drain() != 0 {
		t.Fatal("rate limit not applied")
	}
	e.clk.Advance(time.Second)
	sn.recv(t)
	if sn.drain() != 0 {
		t.Fatal("duplicate answers sent")
	}
	// A multi-question query yields one response per name.
	var mq []byte
	mq = appendHeader(mq, 0, 3, 0, 0, 0)
	for _, qq := range []struct {
		n string
		t uint16
	}{{x, typeA}, {x, typeAAAA}, {peerName, typeA}} {
		mq = appendName(mq, qq.n)
		mq = append(mq, 0, byte(qq.t), 0, 1)
	}
	sn.inject(mq, hostile, 255)
	e.link.quiesce(t)
	e.clk.Advance(time.Second)
	m = parse(t, sn.recv(t).b)
	if len(m.answers) != 2 || m.answers[0].name != x || m.answers[0].rtype != typeA {
		t.Fatalf("multi-question answer %+v", m)
	}
	if sn.drain() != 0 {
		t.Fatal("more than one answer to a multi-question query")
	}
}

func TestMalformedPackets(t *testing.T) {
	e := newEnv()
	a, _ := e.open(t, "10.0.0.1", "fd00::1", Limits{})
	b, _ := e.open(t, "10.0.0.2", "fd00::2", Limits{})
	_, relB := b.Register(netip.MustParseAddr("10.0.0.2"))
	defer relB()
	sn := e.link.sniff(group4, "10.0.0.66")
	x, _ := a.Register(netip.MustParseAddr("10.0.0.1"))
	sn.drain()
	good := queryPacket(x, typeA)
	loop := append(appendHeader(nil, 0, 1, 0, 0, 0), 0xc0, 12, 0, 1, 0, 1)
	huge := appendHeader(nil, 0x8400, 65535, 65535, 65535, 65535)
	badNSEC := answerPkt(peerName, 120, false, "10.0.0.5")
	badNSEC[len(badNSEC)-3] = 0x20 // bitmap length past the end
	garbage := [][]byte{
		nil, {0}, good[:11], good[:20], loop, huge,
		append(appendHeader(nil, 0x8400, 0, 1, 0, 0), good[12:]...),
		make([]byte, maxPacket+1),
		badNSEC,
		append(append([]byte(nil), good[:2]...), 0x78, 0, 0, 1, 0, 0, 0, 0, 0, 0), // opcode 15
	}
	for _, g := range garbage {
		sn.inject(g, hostile, 255)
		sn.inject(g, hostile, -1)
	}
	sn.inject(good, hostile, 255)
	m := parse(t, sn.recv(t).b)
	if len(m.answers) == 0 || m.answers[0].name != x {
		t.Fatalf("responder dead after garbage: %+v", m)
	}
	if got, err := b.Resolve(context.Background(), x); err != nil || got != netip.MustParseAddr("10.0.0.1") {
		t.Fatalf("resolver dead after garbage: %v %v", got, err)
	}
}

func TestCoalesceAndCaps(t *testing.T) {
	e := newEnv()
	b, _ := e.open(t, "10.0.0.2", "fd00::2", Limits{MaxPendingQueries: 2, MaxResolutions: 1})
	sn := e.link.sniff(group4, "10.0.0.66")
	ctx := context.Background()
	ch1 := resolveAsync(b, ctx, peerName)
	ch2 := resolveAsync(b, ctx, peerName)
	waitFor(t, "two waiters", func() bool { return b.pendingWaiters(peerName) == 2 })
	if n := e.link.countQueries(peerName); n != 4 { // A and AAAA on two sockets
		t.Fatalf("%d queries sent, want 4", n)
	}
	other := "00000000-0000-4000-8000-00000000000a.local"
	ch3 := resolveAsync(b, ctx, other)
	waitFor(t, "second name", func() bool { return b.pendingWaiters(other) == 1 })
	if _, err := b.Resolve(ctx, "00000000-0000-4000-8000-00000000000b.local"); !errors.Is(err, rtc.ErrBudget) {
		t.Fatalf("third pending name: %v, want ErrBudget", err)
	}
	r := b.NewResolver()
	ch4 := make(chan result, 1)
	go func() { a, err := r.Resolve(ctx, other); ch4 <- result{a, err} }()
	waitFor(t, "resolver waiter", func() bool { return b.pendingWaiters(other) == 2 })
	if _, err := r.Resolve(ctx, other); !errors.Is(err, rtc.ErrBudget) {
		t.Fatalf("per-caller cap: %v, want ErrBudget", err)
	}
	sn.inject(answerPkt(peerName, 120, false, "10.0.0.77"), hostile, 255)
	for _, ch := range []chan result{ch1, ch2} {
		if r := waitResult(t, ch); r.err != nil || r.addr != netip.MustParseAddr("10.0.0.77") {
			t.Fatalf("coalesced: %v %v", r.addr, r.err)
		}
	}
	e.clk.Advance(3 * time.Second)
	waitResult(t, ch3)
	waitResult(t, ch4)
}

func TestCancelAndClose(t *testing.T) {
	e := newEnv()
	b, nb := e.open(t, "10.0.0.2", "fd00::2", Limits{})
	ctx, cancel := context.WithCancel(context.Background())
	ch := resolveAsync(b, ctx, peerName)
	waitFor(t, "pending", func() bool { return b.pendingWaiters(peerName) == 1 })
	cancel()
	if r := waitResult(t, ch); !errors.Is(r.err, context.Canceled) {
		t.Fatalf("canceled: %v", r.err)
	}
	waitFor(t, "idle after cancel", func() bool { return nb.openSockets() == 0 })

	before := runtime.NumGoroutine()
	ch = resolveAsync(b, context.Background(), peerName)
	ch2 := resolveAsync(b, context.Background(), "00000000-0000-4000-8000-00000000000c.local")
	waitFor(t, "pending", func() bool {
		return b.pendingWaiters(peerName) == 1 && b.pendingWaiters("00000000-0000-4000-8000-00000000000c.local") == 1
	})
	sn := e.link.sniff(group4, "10.0.0.66")
	name1, _ := b.Register(netip.MustParseAddr("10.0.0.2"))
	name2, _ := b.Register(netip.MustParseAddr("10.0.0.2"))
	sn.drain()
	b.Close()
	for _, c := range []chan result{ch, ch2} {
		if r := waitResult(t, c); !errors.Is(r.err, rtc.ErrClosed) {
			t.Fatalf("pending after Close: %v", r.err)
		}
	}
	bye := sn.recv(t).b
	if m := parse(t, bye); len(m.answers) != 2 || m.answers[0].ttl != 0 || !containsName(bye, name1) || !containsName(bye, name2) {
		t.Fatalf("Close goodbye %+v", m)
	}
	if nb.openSockets() != 0 {
		t.Fatal("sockets open after Close")
	}
	if _, err := b.Resolve(context.Background(), peerName); !errors.Is(err, rtc.ErrClosed) {
		t.Fatalf("Resolve after Close: %v", err)
	}
	b.Close()
	waitFor(t, "goroutines exit", func() bool { return runtime.NumGoroutine() <= before })
}

func TestActivation(t *testing.T) {
	e := newEnv()
	a, na := e.open(t, "10.0.0.1", "fd00::1", Limits{})
	if na.openSockets() != 0 {
		t.Fatal("sockets open before use")
	}
	na.failNext = true
	if name, _ := a.Register(netip.MustParseAddr("10.0.0.1")); name != "" {
		t.Fatal("Register without a socket must fail safe")
	}
	na.failNext = false
	if name, _ := a.Register(netip.MustParseAddr("10.0.0.1")); name != "" {
		t.Fatal("activation retry not throttled")
	}
	if _, err := a.Resolve(context.Background(), peerName); !errors.Is(err, rtc.ErrUnsupported) {
		t.Fatalf("Resolve without socket: %v", err)
	}
	e.clk.Advance(time.Second)
	name, release := a.Register(netip.MustParseAddr("10.0.0.1"))
	if name == "" || na.openSockets() != 2 {
		t.Fatalf("activation: %q, %d sockets", name, na.openSockets())
	}
	release()
	if na.openSockets() != 2 {
		t.Fatal("left the group with responses queued")
	}
	e.clk.Advance(5 * time.Second)
	if na.openSockets() != 0 {
		t.Fatal("still joined when idle")
	}
}

func TestOpenUnsupported(t *testing.T) {
	n := newFakeNet(newFakeLink(), "10.0.0.1", "fd00::1")
	if _, err := Open(struct{ rtc.Net }{n}, Limits{}); !errors.Is(err, rtc.ErrUnsupported) {
		t.Fatalf("Open without multicast: %v", err)
	}
	if _, err := Open(nil, Limits{}); !errors.Is(err, rtc.ErrUnsupported) {
		t.Fatalf("Open(nil): %v", err)
	}
	if l := LimitsFrom(rtc.Limits{}); l.MaxNamesPerProcess != 256 || l.MaxResolutions != 8 || l.ResolveTimeout != 3*time.Second {
		t.Fatalf("LimitsFrom defaults %+v", l)
	}
}

func TestCanonicalName(t *testing.T) {
	if got, ok := canonicalName("0F1E2D3C-4B5A-4987-A6B5-C4D3E2F1A0B9.Local"); !ok || got != peerName {
		t.Fatalf("canonicalName = %q, %v", got, ok)
	}
	for range 100 {
		n, ok := newUUIDName(rand.Reader)
		if !ok || !uuidRE.MatchString(n) {
			t.Fatalf("bad name %q", n)
		}
	}
}
