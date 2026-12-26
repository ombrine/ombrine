package netload

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"weak"
)

// raceNet is a fake network for addrRace: what a connection attempt to
// each address does.
//
//	ok       connects
//	unreach  fails at once (no route)
//	refused  fails at once
//	hang     waits for its context to end, then fails as the dialer does
//	late     waits for its context to end, then connects all the same
type raceNet struct {
	mu      sync.Mutex
	plan    map[string]string // by IP
	dialled []string          // IPs, in the order the attempts started
	at      map[string]time.Time
	ended   map[string]error // context error of the attempts that waited
	conns   map[string]*raceConn
	running atomic.Int64
}

type raceConn struct {
	net.Conn
	ip     string
	closed atomic.Bool
}

func (c *raceConn) Close() error { c.closed.Store(true); return nil }

func (c *raceConn) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(c.ip), 443))
}

func newRaceNet(plan map[string]string) *raceNet {
	return &raceNet{plan: plan, at: map[string]time.Time{}, ended: map[string]error{}, conns: map[string]*raceConn{}}
}

func (n *raceNet) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	n.running.Add(1)
	defer n.running.Add(-1)
	ap := netip.MustParseAddrPort(addr)
	ip := ap.Addr().String()
	n.mu.Lock()
	n.dialled = append(n.dialled, ip)
	n.at[ip] = time.Now()
	plan := n.plan[ip]
	n.mu.Unlock()
	fail := func(err error) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: network, Addr: net.TCPAddrFromAddrPort(ap), Err: err}
	}
	connect := func() (net.Conn, error) {
		c := &raceConn{ip: ip}
		n.mu.Lock()
		n.conns[ip] = c
		n.mu.Unlock()
		return c, nil
	}
	switch plan {
	case "ok":
		return connect()
	case "unreach":
		return fail(os.NewSyscallError("connect", syscall.ENETUNREACH))
	case "refused":
		return fail(os.NewSyscallError("connect", syscall.ECONNREFUSED))
	case "hang", "late":
		<-ctx.Done()
		n.mu.Lock()
		n.ended[ip] = ctx.Err()
		n.mu.Unlock()
		if plan == "late" {
			return connect()
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fail(os.ErrDeadlineExceeded) // "i/o timeout", as package net
		}
		return fail(ctx.Err())
	}
	return fail(errors.New("no plan for " + ip))
}

func (n *raceNet) order() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.dialled)
}

func (n *raceNet) startOf(ip string) time.Time {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.at[ip]
}

func (n *raceNet) endOf(ip string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ended[ip]
}

// settle waits for every attempt to have returned.
func (n *raceNet) settle(t *testing.T) {
	t.Helper()
	if !waitFor(func() bool { return n.running.Load() == 0 }) {
		t.Errorf("%d attempts still running", n.running.Load())
	}
}

func waitFor(cond func() bool) bool {
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
	return true
}

func raceAddrs(ips ...string) []netip.Addr {
	out := make([]netip.Addr, len(ips))
	for i, s := range ips {
		out[i] = netip.MustParseAddr(s)
	}
	return out
}

// runRace runs the race over ips; a race that does not end fails the
// test instead of hanging it.
func runRace(t *testing.T, ctx context.Context, r addrRace, ips ...string) (net.Conn, error) {
	t.Helper()
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := r.run(ctx, "tcp", raceOrder("tcp", raceAddrs(ips...)), "443")
		ch <- res{c, err}
	}()
	select {
	case r := <-ch:
		return r.c, r.err
	case <-time.After(20 * time.Second):
		t.Fatal("the race did not end")
		return nil, nil
	}
}

const (
	v6a, v6b, v6c = "2001:db8::1", "2001:db8::2", "2001:db8::3"
	v4a, v4b      = "192.0.2.1", "192.0.2.2"
)

func TestRaceOrder(t *testing.T) {
	for _, tc := range []struct {
		network string
		in      []string
		want    []string
	}{
		{"tcp", []string{v6a, v6b, v4a, v4b}, []string{v6a, v4a, v6b, v4b}},
		{"tcp", []string{v4a, v4b, v6a}, []string{v4a, v6a, v4b}},
		{"tcp", []string{v6a, v4a, v6b, v6c}, []string{v6a, v4a, v6b, v6c}},
		{"tcp", []string{v6a, v6b}, []string{v6a, v6b}},
		{"tcp", []string{v4a}, []string{v4a}},
		{"tcp4", []string{v6a, v4a, v6b, v4b}, []string{v4a, v4b}},
		{"tcp6", []string{v6a, v4a, v6b, v4b}, []string{v6a, v6b}},
		{"tcp6", []string{v4a}, nil},
		{"tcp", []string{"::ffff:192.0.2.1", v6a, v4b}, []string{v4a, v6a, v4b}}, // mapped: IPv4
		{"tcp", nil, nil},
	} {
		got := raceOrder(tc.network, raceAddrs(tc.in...))
		if !slices.Equal(got, raceAddrs(tc.want...)) {
			t.Errorf("raceOrder(%s, %v) = %v, want %v", tc.network, tc.in, got, tc.want)
		}
	}
	var many []netip.Addr
	for i := 0; i < 3*dnsMaxAddrs; i++ {
		many = append(many, netip.AddrFrom4([4]byte{192, 0, 2, byte(i)}), netip.Addr{})
	}
	if got := raceOrder("tcp", many); len(got) != dnsMaxAddrs {
		t.Errorf("%d addresses kept, want %d", len(got), dnsMaxAddrs)
	}
}

// A network without an IPv6 route: the IPv6 address fails at once and
// the IPv4 address is tried without waiting for the attempt delay.
func TestRaceUnreachableFamily(t *testing.T) {
	n := newRaceNet(map[string]string{v6a: "unreach", v6b: "unreach", v4a: "ok"})
	c, err := runRace(t, context.Background(), addrRace{dial: n.dial, delay: time.Hour}, v6a, v6b, v4a)
	if err != nil {
		t.Fatal(err)
	}
	if c.(*raceConn).ip != v4a {
		t.Errorf("connected to %s", c.(*raceConn).ip)
	}
	if got := n.order(); !slices.Equal(got, []string{v6a, v4a}) {
		t.Errorf("attempts %v", got)
	}
	n.settle(t)
}

// IPv6 packets vanish: the IPv4 address starts after the attempt delay
// and wins, and the IPv6 attempt is cancelled.
func TestRaceSlowFamily(t *testing.T) {
	const delay = 40 * time.Millisecond
	n := newRaceNet(map[string]string{v6a: "hang", v4a: "ok", v6b: "hang"})
	c, err := runRace(t, context.Background(), addrRace{dial: n.dial, delay: delay}, v6a, v6b, v4a)
	if err != nil {
		t.Fatal(err)
	}
	if c.(*raceConn).ip != v4a || c.(*raceConn).closed.Load() {
		t.Errorf("connected to %s (closed %v)", c.(*raceConn).ip, c.(*raceConn).closed.Load())
	}
	if got := n.order(); !slices.Equal(got, []string{v6a, v4a}) {
		t.Errorf("attempts %v", got)
	}
	if d := n.startOf(v4a).Sub(n.startOf(v6a)); d < delay {
		t.Errorf("the second attempt started after %v, before the delay of %v", d, delay)
	}
	n.settle(t)
	if err := n.endOf(v6a); !errors.Is(err, context.Canceled) {
		t.Errorf("the losing attempt ended with %v", err)
	}
}

// IPv6 works: IPv4 is never dialled.
func TestRaceFirstFamilyWins(t *testing.T) {
	n := newRaceNet(map[string]string{v6a: "ok", v4a: "ok"})
	c, err := runRace(t, context.Background(), addrRace{dial: n.dial, delay: time.Hour}, v6a, v4a)
	if err != nil {
		t.Fatal(err)
	}
	if c.(*raceConn).ip != v6a {
		t.Errorf("connected to %s", c.(*raceConn).ip)
	}
	n.settle(t)
	time.Sleep(20 * time.Millisecond)
	if got := n.order(); !slices.Equal(got, []string{v6a}) {
		t.Errorf("attempts %v", got)
	}
}

func TestRaceAllFail(t *testing.T) {
	// every address at once, in the interleaved order
	n := newRaceNet(map[string]string{v6a: "unreach", v6b: "unreach", v4a: "refused", v4b: "refused"})
	c, err := runRace(t, context.Background(), addrRace{dial: n.dial, delay: time.Hour}, v6a, v6b, v4a, v4b)
	if err == nil || c != nil {
		t.Fatalf("got %v, %v", c, err)
	}
	if got := n.order(); !slices.Equal(got, []string{v6a, v4a, v6b, v4b}) {
		t.Errorf("attempts %v", got)
	}
	var re *raceError
	if !errors.As(err, &re) || len(re.errs) != 4 {
		t.Fatalf("error %#v", err)
	}
	var oe *net.OpError
	if !errors.As(err, &oe) || oe.Addr.String() != "["+v6a+"]:443" {
		t.Errorf("the error is not the first failure: %v", err)
	}
	if !strings.HasPrefix(err.Error(), re.errs[0].Error()) || !strings.Contains(err.Error(), "network is unreachable") {
		t.Errorf("error text %q", err)
	}
	// the other family's failure is told too, and found by errors.Is
	if !strings.Contains(err.Error(), "3 more addresses failed") || !strings.Contains(err.Error(), v4a+":443") ||
		!strings.Contains(err.Error(), "connection refused") {
		t.Errorf("error text %q", err)
	}
	if !errors.Is(err, syscall.ENETUNREACH) || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("errors.Is does not find the failures in %v", err)
	}
	var ne net.Error
	if !errors.As(err, &ne) || ne.Timeout() {
		t.Errorf("net.Error %v, timeout %v", ne, ne != nil && ne.Timeout())
	}
	n.settle(t)

	// no IPv6 route and an IPv4 address that does not answer: a timeout
	// (the error page's "The connection timed out"), still the first
	// failure first
	n = newRaceNet(map[string]string{v6a: "unreach", v4a: "hang"})
	_, err = runRace(t, context.Background(), addrRace{dial: n.dial, total: 60 * time.Millisecond}, v6a, v4a)
	if err == nil {
		t.Fatal("no error")
	}
	if !strings.HasPrefix(err.Error(), "dial tcp ["+v6a+"]:443: connect: network is unreachable (1 more address failed: dial tcp "+v4a+":443: ") {
		t.Errorf("error text %q", err)
	}
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Errorf("not a timeout: %v", err)
	}
	n.settle(t)

	// alike failures are counted, not repeated
	n = newRaceNet(map[string]string{v6a: "unreach", v6b: "unreach", v6c: "unreach"})
	_, err = runRace(t, context.Background(), addrRace{dial: n.dial}, v6a, v6b, v6c)
	if err == nil || !strings.HasSuffix(err.Error(), "network is unreachable (2 more addresses failed alike)") {
		t.Errorf("error %v", err)
	}

	// one address: its error as it is
	n = newRaceNet(map[string]string{v4a: "refused"})
	_, err = runRace(t, context.Background(), addrRace{dial: n.dial}, v4a)
	if _, ok := err.(*net.OpError); !ok || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("error %#v", err)
	}
	// none
	_, err = runRace(t, context.Background(), addrRace{dial: n.dial})
	if err == nil || !strings.Contains(err.Error(), "no suitable address") {
		t.Errorf("error %v", err)
	}
}

// The whole race is bounded, however many addresses hang.
func TestRaceTotalBound(t *testing.T) {
	n := newRaceNet(map[string]string{v6a: "hang", v6b: "hang", v4a: "hang", v4b: "hang"})
	start := time.Now()
	_, err := runRace(t, context.Background(), addrRace{dial: n.dial, delay: 5 * time.Millisecond, total: 80 * time.Millisecond}, v6a, v6b, v4a, v4b)
	if err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(start); d < 80*time.Millisecond {
		t.Errorf("gave up after %v", d)
	}
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Errorf("not a timeout: %v", err)
	}
	n.settle(t)
	if got := n.order(); len(got) == 0 || got[0] != v6a {
		t.Errorf("attempts %v", got)
	}
	for _, ip := range n.order() {
		if !errors.Is(n.endOf(ip), context.DeadlineExceeded) {
			t.Errorf("%s ended with %v", ip, n.endOf(ip))
		}
	}
	// a single address is bounded too
	n = newRaceNet(map[string]string{v4a: "hang"})
	if _, err := runRace(t, context.Background(), addrRace{dial: n.dial, total: 30 * time.Millisecond}, v4a); err == nil {
		t.Error("no error")
	}
	n.settle(t)
}

// Cancelling the caller's context ends the attempts under way and starts
// no other.
func TestRaceCancel(t *testing.T) {
	n := newRaceNet(map[string]string{v6a: "hang", v6b: "hang", v6c: "hang", v4a: "hang", v4b: "hang"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		waitFor(func() bool { return len(n.order()) >= 2 })
		cancel()
	}()
	_, err := runRace(t, ctx, addrRace{dial: n.dial, delay: 10 * time.Millisecond}, v6a, v6b, v6c, v4a, v4b)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
	n.settle(t)
	started := n.order()
	if len(started) < 2 {
		t.Errorf("attempts %v", started)
	}
	for _, ip := range started {
		if !errors.Is(n.endOf(ip), context.Canceled) {
			t.Errorf("%s ended with %v", ip, n.endOf(ip))
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := n.order(); len(got) != len(started) {
		t.Errorf("attempts started after the cancellation: %v", got)
	}
	// already cancelled: at most the first attempt, which fails at once
	n = newRaceNet(map[string]string{v6a: "hang", v4a: "ok"})
	if _, err := runRace(t, ctx, addrRace{dial: n.dial}, v6a, v4a); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
	if got := n.order(); len(got) != 1 {
		t.Errorf("attempts %v", got)
	}
	n.settle(t)
}

// A losing attempt that connects after all has its connection closed.
func TestRaceLateLoserClosed(t *testing.T) {
	n := newRaceNet(map[string]string{v6a: "late", v6b: "late", v4a: "hang", v4b: "ok"})
	c, err := runRace(t, context.Background(), addrRace{dial: n.dial, delay: 5 * time.Millisecond}, v6a, v6b, v4a, v4b)
	if err != nil {
		t.Fatal(err)
	}
	if c.(*raceConn).ip != v4b {
		t.Errorf("connected to %s", c.(*raceConn).ip)
	}
	n.settle(t)
	closed := func(ip string) bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.conns[ip] != nil && n.conns[ip].closed.Load()
	}
	if !waitFor(func() bool { return closed(v6a) && closed(v6b) }) {
		t.Error("a losing attempt's connection was left open")
	}
	if c.(*raceConn).closed.Load() {
		t.Error("the winner was closed")
	}
}

// No goroutine outlives the races, whoever wins.
func TestRaceNoGoroutines(t *testing.T) {
	before := runtime.NumGoroutine()
	for i := 0; i < 30; i++ {
		for _, plan := range []map[string]string{
			{v6a: "unreach", v6b: "unreach", v4a: "ok", v4b: "ok"},
			{v6a: "hang", v6b: "hang", v4a: "ok", v4b: "ok"},
			{v6a: "late", v6b: "hang", v4a: "hang", v4b: "ok"},
			{v6a: "unreach", v6b: "refused", v4a: "refused", v4b: "unreach"},
			{v6a: "hang", v6b: "hang", v4a: "hang", v4b: "hang"},
		} {
			n := newRaceNet(plan)
			ctx, cancel := context.WithCancel(context.Background())
			if i%3 == 2 {
				time.AfterFunc(2*time.Millisecond, cancel)
			}
			c, err := runRace(t, ctx, addrRace{dial: n.dial, delay: time.Millisecond, total: 15 * time.Millisecond}, v6a, v6b, v4a, v4b)
			if (c == nil) == (err == nil) {
				t.Fatalf("got %v, %v", c, err)
			}
			cancel()
		}
	}
	if !waitFor(func() bool { return runtime.NumGoroutine() <= before+2 }) {
		buf := make([]byte, 1<<16)
		t.Errorf("%d goroutines, %d before\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
	}
}

// The page dialers check every address before its attempt: one the
// class may not connect to costs the race its turn and is never dialled.
func TestRaceGuardChecksEachAddress(t *testing.T) {
	const pub4, pub6 = "93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"
	newGuard := func(n *raceNet) *guardDialer {
		g := newGuardDialer(classPublic, &hostSpaces{}, nil)
		g.dialIP = n.dial
		return g
	}
	n := newRaceNet(map[string]string{pub4: "ok", pub6: "unreach"})
	g := newGuard(n)
	ips := raceAddrs("fd00:ec2::254", "10.0.0.1", "::1", "169.254.169.254", pub6, "127.0.0.1", "192.168.1.1", pub4)
	c, err := g.dialAddrs(context.Background(), "tcp", ips, "443")
	if err != nil {
		t.Fatal(err)
	}
	if c.(*raceConn).ip != pub4 {
		t.Errorf("connected to %s", c.(*raceConn).ip)
	}
	if got := n.order(); !slices.Equal(got, []string{pub6, pub4}) {
		t.Errorf("attempts %v, want only the public addresses", got)
	}
	n.settle(t)

	// nothing but addresses the class may not reach: the reason, and no
	// attempt
	n = newRaceNet(map[string]string{})
	g = newGuard(n)
	_, err = g.dialAddrs(context.Background(), "tcp", raceAddrs("10.0.0.1", "fd00:ec2::254", "127.0.0.1"), "443")
	if !errors.Is(err, ErrLocalNetworkAccess) || !errors.Is(err, ErrCloudMetadata) {
		t.Errorf("error %v", err)
	}
	if !strings.HasPrefix(err.Error(), "dial tcp 10.0.0.1:443: ") {
		t.Errorf("error text %q", err)
	}
	_, err = g.dialAddrs(context.Background(), "tcp", raceAddrs("10.0.0.1"), "443")
	if !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("error %v", err)
	}
	// a bad port
	_, err = g.dialAddrs(context.Background(), "tcp", raceAddrs(pub4, pub6), "25")
	if !errors.Is(err, ErrBadPort) {
		t.Errorf("error %v", err)
	}
	if got := n.order(); len(got) != 0 {
		t.Errorf("dialled %v", got)
	}
	// the real dialer checks the address it connects to as well
	g = newGuardDialer(classPublic, &hostSpaces{}, nil)
	if err := g.d.ControlContext(context.Background(), "tcp4", "10.0.0.1:443", nil); !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("ControlContext: %v", err)
	}
	if err := g.d.ControlContext(context.Background(), "tcp4", pub4+":443", nil); err != nil {
		t.Errorf("ControlContext: %v", err)
	}
}

// The race only replaces how one of the resolved addresses is picked:
// the names still go to the state's resolver (secure DNS) and nowhere
// else, and a connection to a proxy is still exempt from the target
// checks, with or without the mark of a proxied request.
func TestRaceKeepsResolverAndProxyPaths(t *testing.T) {
	const pub4, pub6 = "93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"
	n := newRaceNet(map[string]string{pub6: "unreach", pub4: "ok", "127.0.0.1": "ok"})
	r := &fakeResolver{res: Resolution{Addrs: raceAddrs(pub6, pub4)}}
	var spaces hostSpaces
	g := newGuardDialer(classPublic, &spaces, nil)
	g.state = NewNetworkState(false)
	g.state.SetResolver(r)
	g.key = poolKey{part: "https://a.test"}
	g.dialIP = n.dial
	ctx, di := withDialInfo(context.Background())
	c, err := g.DialContext(ctx, "tcp", "dual.test:443")
	if err != nil {
		t.Fatal(err)
	}
	if c.(*raceConn).ip != pub4 {
		t.Errorf("connected to %s", c.(*raceConn).ip)
	}
	if got := n.order(); !slices.Equal(got, []string{pub6, pub4}) {
		t.Errorf("attempts %v", got)
	}
	if r.calls.Load() != 1 {
		t.Errorf("%d lookups by the state's resolver, want 1", r.calls.Load())
	}
	if sp, ok := spaces.get("dual.test"); !ok || sp != AddressPublic {
		t.Errorf("address space recorded: %v, %v", sp, ok)
	}
	n.settle(t)
	// a local resolver answer for a public page is refused per address
	r2 := &fakeResolver{res: Resolution{Addrs: raceAddrs("::1", "127.0.0.1")}}
	g.state.SetResolver(r2)
	if _, err := g.DialContext(ctx, "tcp", "rebind.test:443"); !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("error %v", err)
	}
	// the proxy's own address: refused without the mark of a proxied
	// request, connected with it
	if _, err := g.DialContext(ctx, "tcp", "127.0.0.1:3128"); !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("unmarked dial to a loopback proxy: %v", err)
	}
	if got := n.order(); len(got) != 2 {
		t.Errorf("attempts %v", got)
	}
	di.proxied.Store(true)
	c, err = g.DialContext(ctx, "tcp", "127.0.0.1:3128")
	if err != nil {
		t.Fatalf("marked dial to a loopback proxy: %v", err)
	}
	if c.(*raceConn).ip != "127.0.0.1" {
		t.Errorf("connected to %s", c.(*raceConn).ip)
	}
	if _, ok := spaces.get("127.0.0.1"); ok {
		t.Error("the proxy's address was recorded as a host's")
	}
}

// A page loads from a host whose first address family does not work:
// the first address is refused (or has no route) and the second one
// serves the request.
func TestFetchFallsBackToOtherFamily(t *testing.T) {
	ts := newNetTestServer(t, false) // listens on 127.0.0.1 only
	l := ts.loader(t, nil)
	l.LookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return raceAddrs("::1", "127.0.0.1"), nil
	}
	start := time.Now()
	fetchWithPayload(t, ts, l, "a.test", 0)
	if ts.requests.Load() != 1 {
		t.Errorf("%d requests", ts.requests.Load())
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the fetch took %v", d)
	}
}

// The first family's packets vanish: the request is served by the other
// family after the attempt delay, the attempt left behind is cancelled,
// and nothing of the request stays reachable through it.
func TestFetchRaceKeepsNoRequestContext(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	l.Timeout = ctxTestFetchTimeout
	l.LookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return raceAddrs("2001:db8::1", "127.0.0.1"), nil
	}
	var hung, cancelled, sawValue atomic.Int64
	configure := l.pools.configure
	l.pools.configure = func(p *connPool) {
		configure(p)
		g := p.dialer
		g.dialIP = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if strings.HasPrefix(addr, "[2001:db8::1]:") {
				if p, _ := ctx.Value(ctxPayloadKey{}).(*ctxPayload); p != nil {
					sawValue.Add(1)
				}
				hung.Add(1)
				<-ctx.Done()
				cancelled.Add(1)
				return nil, &net.OpError{Op: "dial", Net: network, Err: ctx.Err()}
			}
			return g.d.DialContext(ctx, network, addr)
		}
	}
	start := time.Now()
	val, traced := fetchWithPayload(t, ts, l, "a.test", 0)
	if d := time.Since(start); d < attemptDelay {
		t.Errorf("served after %v, before the attempt delay", d)
	}
	if hung.Load() != 1 || sawValue.Load() != 1 {
		t.Errorf("%d attempts on the first address, %d with the request's value", hung.Load(), sawValue.Load())
	}
	if !waitFor(func() bool { return cancelled.Load() == 1 }) {
		t.Error("the attempt left behind was not cancelled")
	}
	if alive := waitCollected([]weak.Pointer[ctxPayload]{val, traced}); alive > 0 {
		t.Errorf("%d request context values are still reachable after the race", alive)
	}
	// the connection that won is in the pool
	before := ts.conns.Load()
	fetchWithPayload(t, ts, l, "a.test", 0)
	if ts.conns.Load() != before || hung.Load() != 1 {
		t.Errorf("connections %d -> %d, %d attempts on the first address", before, ts.conns.Load(), hung.Load())
	}
}

// Happy Eyeballs remembers which address/family worked last for a
// (partition, host) pair, avoiding repeated delays on broken IPv6
// networks while keeping network partitions isolated.
func TestRaceRemembersWorkingAddressPerPartition(t *testing.T) {
	const pub6 = "2606:2800:220:1:248:1893:25c8:1946"
	const pub4a = "93.184.216.34"
	const pub4b = "93.184.216.35"

	n := newRaceNet(map[string]string{pub6: "unreach", pub4a: "ok", pub4b: "ok"})
	r := &fakeResolver{res: Resolution{Addrs: raceAddrs(pub6, pub4a)}}
	state := NewNetworkState(false)
	state.SetResolver(r)

	dial := func(part string) (string, []string) {
		n.mu.Lock()
		n.dialled = nil
		n.mu.Unlock()
		g := newGuardDialer(classPublic, nil, nil)
		g.state = state
		g.key = poolKey{part: part}
		g.dialIP = n.dial
		c, err := g.DialContext(context.Background(), "tcp", "dual.test:443")
		if err != nil {
			t.Fatalf("dial %q: %v", part, err)
		}
		ip := c.(*raceConn).ip
		c.Close()
		n.settle(t)
		return ip, n.order()
	}

	// First dial in partition A tries IPv6 then falls back to IPv4.
	ip, order := dial("https://a.test")
	if ip != pub4a || !slices.Equal(order, []string{pub6, pub4a}) {
		t.Fatalf("first dial: ip=%s order=%v, want %s [%s %s]", ip, order, pub4a, pub6, pub4a)
	}
	// Second dial in partition A tries the remembered IPv4 address first.
	ip, order = dial("https://a.test")
	if ip != pub4a || !slices.Equal(order, []string{pub4a}) {
		t.Fatalf("second dial in same partition: ip=%s order=%v, want %s [%s]", ip, order, pub4a, pub4a)
	}
	// Another partition must not observe partition A's remembered family.
	ip, order = dial("https://b.test")
	if ip != pub4a || !slices.Equal(order, []string{pub6, pub4a}) {
		t.Fatalf("other partition leaked memory: ip=%s order=%v, want %s [%s %s]", ip, order, pub4a, pub6, pub4a)
	}
	// Opaque partition ("") never stores or reuses remembered addresses.
	ip, order = dial("")
	if ip != pub4a || !slices.Equal(order, []string{pub6, pub4a}) {
		t.Fatalf("opaque partition #1: ip=%s order=%v", ip, order)
	}
	ip, order = dial("")
	if ip != pub4a || !slices.Equal(order, []string{pub6, pub4a}) {
		t.Fatalf("opaque partition #2 reused memory: ip=%s order=%v", ip, order)
	}
	// DNS IP rotation: remembered family (IPv4) is still tried first.
	state.DNS.Clear()
	r.res = Resolution{Addrs: raceAddrs(pub6, pub4b)}
	ip, order = dial("https://a.test")
	if ip != pub4b || !slices.Equal(order, []string{pub4b}) {
		t.Fatalf("rotated IPv4 in same partition: ip=%s order=%v, want %s [%s]", ip, order, pub4b, pub4b)
	}
	// Recovery when the remembered family breaks and the other works.
	n.mu.Lock()
	n.plan[pub4b] = "unreach"
	n.plan[pub6] = "ok"
	n.mu.Unlock()
	ip, order = dial("https://a.test")
	if ip != pub6 || !slices.Equal(order, []string{pub4b, pub6}) {
		t.Fatalf("recovery fallback: ip=%s order=%v, want %s [%s %s]", ip, order, pub6, pub4b, pub6)
	}
	ip, order = dial("https://a.test")
	if ip != pub6 || !slices.Equal(order, []string{pub6}) {
		t.Fatalf("after recovery: ip=%s order=%v, want %s [%s]", ip, order, pub6, pub6)
	}
	// NetworkState.Clear forgets remembered preferences.
	n.mu.Lock()
	n.plan[pub6] = "unreach"
	n.plan[pub4b] = "ok"
	n.mu.Unlock()
	state.Clear()
	ip, order = dial("https://a.test")
	if ip != pub4b || !slices.Equal(order, []string{pub6, pub4b}) {
		t.Fatalf("after Clear: ip=%s order=%v, want %s [%s %s]", ip, order, pub4b, pub6, pub4b)
	}
}
