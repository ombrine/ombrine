package netload

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/androidenv"
)

// Android DNS. Android has no /etc/resolv.conf: its resolver lives in
// netd, which a Go binary does not use. Under the Android shell, init
// points net.DefaultResolver (Go's own resolver: the system resolver of
// lookupSystem, of doh's fallback, local names and bootstrap, and of
// rtc) at the active network's DNS servers that the shell reports
// (androidenv.CurrentNetwork, read on every query, so a network change
// applies at once).
//
// Android's Private DNS setting maps as follows:
//
//   - "Private DNS provider hostname" (strict): every query goes over
//     DNS over TLS (RFC 7858, port 853) to that host, as Android itself
//     does, verified against Android's root store (androidtrust.go).
//     The host's own addresses are looked up with the network's plain
//     DNS servers, as Android does. A failure is a lookup failure, never
//     a fall back to plain DNS. DoT works for every provider (dns.google,
//     one.one.one.one, dns.quad9.net, ...), so no DoH mapping table is
//     needed, and DoT is what the user configured.
//   - "Automatic" (opportunistic) and "Off": plain DNS to the network's
//     servers. (Android's opportunistic DoT to the network's own
//     resolver is not attempted.)
//
// The browser's secure DNS setting (doh, per profile) stays
// authoritative: it replaces the system resolver for page loads and the
// browser's own connections (NetworkState.SetResolver). Only names it
// leaves to the system resolver (fallback mode after a DoH failure,
// local and company names, the sign-in bypass) reach the mapping above.

var errNoAndroidDNS = errors.New("netload: the active network has no DNS server")

func init() {
	androidenv.OnNetworkChange(onAndroidNetworkChange)
	if androidenv.Active() {
		net.DefaultResolver.PreferGo = true
		net.DefaultResolver.Dial = androidDNS.dial
	}
}

func onAndroidNetworkChange(androidenv.Network) {
	androidDNS.reset()
	flushAllDNS()
}

// androidDNS is the process's Android DNS dialer.
var androidDNS = &androidDNSDialer{}

type androidDNSDialer struct {
	next atomic.Uint32 // rotates the second server slot over servers 2..n

	mu      sync.Mutex
	idle    []idleDoT // DoT connections between queries
	dotHost string    // the host idle and addrs belong to
	addrs   []netip.Addr
	addrsAt time.Time
	tlsSess tls.ClientSessionCache

	// network replaces androidenv.CurrentNetwork, dialFn the dials and
	// rootCAs the roots (tests).
	network func() androidenv.Network
	dialFn  func(ctx context.Context, network, addr string) (net.Conn, error)
	rootCAs *x509.CertPool
}

type idleDoT struct {
	c     net.Conn
	since time.Time
}

// DoT limits.
const (
	dotPort     = "853"
	dotMaxIdle  = 2
	dotIdleFor  = 8 * time.Second  // servers drop idle connections (RFC 7766 suggests seconds)
	dotAddrsFor = 10 * time.Minute // the provider's addresses
	dotMaxAddrs = 4
	dotDialTO   = 5 * time.Second
)

func (a *androidDNSDialer) net() androidenv.Network {
	if a.network != nil {
		return a.network()
	}
	return androidenv.CurrentNetwork()
}

// reset forgets the DoT connections, TLS sessions and provider addresses
// (network change).
func (a *androidDNSDialer) reset() {
	a.mu.Lock()
	idle := a.idle
	a.idle, a.addrs, a.dotHost, a.tlsSess = nil, nil, "", nil
	a.mu.Unlock()
	for _, c := range idle {
		c.c.Close()
	}
}

// dial is net.DefaultResolver.Dial: address is one of Go's default
// servers (127.0.0.1:53, [::1]:53, used in that order), mapped to the
// network's first server and to the others in turn.
func (a *androidDNSDialer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	n := a.net()
	if n.PrivateDNS == androidenv.PrivateDNSStrict {
		return a.dialDoT(ctx, n)
	}
	srv, ok := a.pick(n.DNS, address)
	if !ok {
		return nil, errNoAndroidDNS
	}
	return a.dialPlain(ctx, network, srv)
}

// pick maps Go's server slot to one of servers.
func (a *androidDNSDialer) pick(servers []netip.Addr, address string) (netip.Addr, bool) {
	if len(servers) == 0 {
		return netip.Addr{}, false
	}
	slot := 0
	if ap, err := netip.ParseAddrPort(address); err == nil && ap.Addr().Is6() {
		slot = 1
	}
	if slot == 0 || len(servers) == 1 {
		return servers[0], true
	}
	return servers[1+int((a.next.Add(1)-1)%uint32(len(servers)-1))], true
}

func (a *androidDNSDialer) dialPlain(ctx context.Context, network string, srv netip.Addr) (net.Conn, error) {
	addr := netip.AddrPortFrom(srv, 53).String()
	if a.dialFn != nil {
		return a.dialFn(ctx, network, addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// plainResolver looks up the DoT provider's own name with the network's
// plain DNS servers.
func (a *androidDNSDialer) plainResolver() *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		srv, ok := a.pick(a.net().DNS, address)
		if !ok {
			return nil, errNoAndroidDNS
		}
		return a.dialPlain(ctx, network, srv)
	}}
}

// providerAddrs returns the DoT host's addresses (cached).
func (a *androidDNSDialer) providerAddrs(ctx context.Context, host string) ([]netip.Addr, error) {
	a.mu.Lock()
	if a.dotHost == host && len(a.addrs) > 0 && time.Since(a.addrsAt) < dotAddrsFor {
		addrs := a.addrs
		a.mu.Unlock()
		return addrs, nil
	}
	a.mu.Unlock()
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else if addrs, err = a.plainResolver().LookupNetIP(ctx, "ip", host); err != nil {
		return nil, err
	}
	if len(addrs) > dotMaxAddrs {
		addrs = addrs[:dotMaxAddrs]
	}
	a.mu.Lock()
	if a.dotHost != host {
		a.dropIdleLocked()
		a.tlsSess = nil
		a.dotHost = host
	}
	a.addrs, a.addrsAt = addrs, time.Now()
	a.mu.Unlock()
	return addrs, nil
}

func (a *androidDNSDialer) dropIdleLocked() {
	for _, c := range a.idle {
		c.c.Close()
	}
	a.idle = nil
}

// dialDoT returns a stream connection to the Private DNS host: Go's
// resolver frames queries on a non-packet connection with the TCP
// length prefix, which is DoT's framing.
func (a *androidDNSDialer) dialDoT(ctx context.Context, n androidenv.Network) (net.Conn, error) {
	host := n.PrivateDNSHost
	if host == "" {
		return nil, &net.DNSError{Err: "strict private DNS has no provider hostname"}
	}
	a.mu.Lock()
	if a.dotHost == host {
		for len(a.idle) > 0 {
			c := a.idle[len(a.idle)-1]
			a.idle = a.idle[:len(a.idle)-1]
			if time.Since(c.since) < dotIdleFor {
				a.mu.Unlock()
				return &dotConn{Conn: c.c, owner: a, host: host}, nil
			}
			c.c.Close()
		}
	}
	a.mu.Unlock()
	addrs, err := a.providerAddrs(ctx, host)
	if err != nil {
		return nil, &net.DNSError{Err: "private DNS provider " + host + " not found: " + err.Error(), Name: host}
	}
	if len(addrs) == 0 {
		return nil, &net.DNSError{Err: "private DNS provider " + host + " has no addresses", Name: host}
	}
	var first error
	for _, ip := range addrs {
		c, err := a.handshakeDoT(ctx, host, net.JoinHostPort(ip.Unmap().String(), dotPort))
		if err == nil {
			return &dotConn{Conn: c, owner: a, host: host}, nil
		}
		if first == nil {
			first = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, first
}

func (a *androidDNSDialer) handshakeDoT(ctx context.Context, host, addr string) (net.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, dotDialTO)
	defer cancel()
	var raw net.Conn
	var err error
	if a.dialFn != nil {
		raw, err = a.dialFn(dctx, "tcp", addr)
	} else {
		d := net.Dialer{KeepAlive: 30 * time.Second}
		raw, err = d.DialContext(dctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	if a.tlsSess == nil {
		a.tlsSess = tls.NewLRUClientSessionCache(4)
	}
	cfg := NewTLSConfig() // tlsconfig.go
	cfg.ServerName, cfg.ClientSessionCache = host, a.tlsSess
	cfg.RootCAs = androidRootPool() // nil off Android: the system roots
	if a.rootCAs != nil {
		cfg.RootCAs = a.rootCAs
	}
	a.mu.Unlock()
	tc := tls.Client(raw, cfg)
	if err := tc.HandshakeContext(dctx); err != nil {
		raw.Close()
		return nil, err
	}
	return tc, nil
}

// dotConn is one query's use of a DoT connection: when Go's resolver
// closes it after reading exactly one whole answer to its query, the
// connection goes back to the idle list instead.
type dotConn struct {
	net.Conn
	owner *androidDNSDialer
	host  string

	failed  bool
	closed  bool
	writes  int
	written int
	wantW   int     // the query's length with its prefix
	qid     [2]byte // the query's ID
	hdr     [4]byte // the answer's length prefix and ID
	hdrN    int
	want    int // answer bytes after the prefix (from hdr)
	got     int
}

func (c *dotConn) Write(b []byte) (int, error) {
	if c.writes == 0 && len(b) >= 4 {
		c.wantW = int(b[0])<<8 | int(b[1]) + 2
		c.qid = [2]byte{b[2], b[3]}
	}
	c.writes++
	n, err := c.Conn.Write(b)
	c.written += n
	if err != nil {
		c.failed = true
	}
	return n, err
}

func (c *dotConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	for i := 0; i < n; i++ {
		if c.hdrN < len(c.hdr) {
			c.hdr[c.hdrN] = b[i]
			c.hdrN++
			if c.hdrN == 2 {
				c.want = int(c.hdr[0])<<8 | int(c.hdr[1])
			}
		}
	}
	if n > 0 {
		c.got += n
	}
	if err != nil {
		c.failed = true
	}
	return n, err
}

// reusable: one whole query written, one whole answer with its ID read.
func (c *dotConn) reusable() bool {
	return !c.failed && c.writes == 1 && c.wantW > 0 && c.written == c.wantW &&
		c.hdrN == 4 && c.got == c.want+2 && c.want >= 2 && c.hdr[2] == c.qid[0] && c.hdr[3] == c.qid[1]
}

func (c *dotConn) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	if !c.reusable() || c.Conn.SetDeadline(time.Time{}) != nil {
		return c.Conn.Close()
	}
	a := c.owner
	a.mu.Lock()
	if a.dotHost == c.host && len(a.idle) < dotMaxIdle {
		a.idle = append(a.idle, idleDoT{c: c.Conn, since: time.Now()})
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	return c.Conn.Close()
}
