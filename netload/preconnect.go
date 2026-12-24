package netload

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// <link rel=preconnect> and rel=dns-prefetch.
//
// Preconnect opens a connection (DNS, TCP and, for https, the TLS
// handshake) to an origin a document announced, before any request needs
// it, and parks it for the connection pool (pools.go: network partition,
// network class, credentials mode) the document's requests will use,
// keyed by server address: only a request of that pool takes it (as
// Chromium only uses a preconnected socket for requests with the same
// NetworkAnonymizationKey and privacy mode). The request's Credentials
// stand for the crossorigin attribute: anonymous (CredentialsSameOrigin)
// to another origin warms the uncredentialed pool, as in Chromium.
// Unused connections are closed after warmIdle. A request that needs the
// connection while the preconnect is still under way waits for it
// instead of dialing a second one. Every dial goes through the class's
// address checks and the loader's connection caps, like any request.
//
// PrefetchDNS only resolves the name into the DNS cache (in the
// partition of the request).

// warmIdle is how long an unused preconnected connection stays open
// (Chromium closes unused idle sockets after 10s too).
var warmIdle = 10 * time.Second

const (
	warmMax        = 16 // parked connections per loader
	warmMaxDialing = 8  // preconnects under way per loader
)

type warmKey struct {
	addr string // host:port as the transport dials it
	pool poolKey
	tls  bool
}

type warmConn struct {
	c     net.Conn
	timer *time.Timer
	stale func() bool // the dialer's generation check (pools.go); nil: never
}

// warmPool holds the preconnected connections of one network class.
type warmPool struct {
	mu      sync.Mutex
	m       map[warmKey]*warmConn
	dialing map[warmKey]chan struct{}
}

// take returns the parked connection for k, waiting for a preconnect of
// k under way (until ctx ends); nil if there is none.
func (p *warmPool) take(k warmKey) net.Conn { return p.takeWait(context.Background(), k, false) }

func (p *warmPool) takeWait(ctx context.Context, k warmKey, wait bool) net.Conn {
	for {
		p.mu.Lock()
		if w := p.m[k]; w != nil {
			delete(p.m, k)
			p.mu.Unlock()
			if !w.timer.Stop() {
				return nil // the idle timer is closing it
			}
			if w.stale != nil && w.stale() {
				w.c.Close() // made before a trust or clearing change
				return nil
			}
			return w.c
		}
		ch := p.dialing[k]
		p.mu.Unlock()
		if ch == nil || !wait {
			return nil
		}
		select {
		case <-ch:
			wait = false // one more look, then dial
		case <-ctx.Done():
			return nil
		}
	}
}

// begin marks a preconnect of k as under way; false if one is (or a
// connection is parked) already, or too many are.
func (p *warmPool) begin(k warmKey) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m[k] != nil || p.dialing[k] != nil || len(p.dialing) >= warmMaxDialing || len(p.m) >= warmMax {
		return false
	}
	if p.dialing == nil {
		p.dialing = map[warmKey]chan struct{}{}
	}
	p.dialing[k] = make(chan struct{})
	return true
}

// end parks c (if not nil) for k and wakes the requests waiting for it.
// A connection whose dialer went stale (stale, checked under the lock
// closeAll takes: a clear either sees it parked or it sees the clear) is
// closed instead.
func (p *warmPool) end(k warmKey, c net.Conn, stale func() bool) {
	p.mu.Lock()
	ch := p.dialing[k]
	delete(p.dialing, k)
	if c != nil && (stale == nil || !stale()) {
		if p.m == nil {
			p.m = map[warmKey]*warmConn{}
		}
		if p.m[k] == nil && len(p.m) < warmMax {
			w := &warmConn{c: c, stale: stale}
			w.timer = time.AfterFunc(warmIdle, func() {
				p.mu.Lock()
				if p.m[k] == w {
					delete(p.m, k)
				}
				p.mu.Unlock()
				w.c.Close()
			})
			p.m[k] = w
			c = nil
		}
	}
	p.mu.Unlock()
	if c != nil {
		c.Close()
	}
	if ch != nil {
		close(ch)
	}
}

// closeAll closes every parked connection.
func (p *warmPool) closeAll() {
	p.mu.Lock()
	m := p.m
	p.m = nil
	p.mu.Unlock()
	for _, w := range m {
		if w.timer.Stop() {
			w.c.Close()
		}
	}
}

// size returns the number of parked connections (tests).
func (p *warmPool) size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.m)
}

// CloseIdleConnections closes the loader's idle and preconnected
// connections and drops its connection pools (clearing browsing data):
// connections still in use finish their requests and are not reused.
func (l *Loader) CloseIdleConnections() {
	l.pools.clear()
	l.acceptCH.clear()
}

// ErrPreconnectSkipped reports a preconnect or DNS prefetch that was not
// done (another scheme, a proxy, a supplied Client, limits, policy).
var ErrPreconnectSkipped = errors.New("netload: preconnect skipped")

// preconnectTarget applies the request's policies to its URL as a fetch
// would (Mixed Content upgrade, HSTS, bad ports) and returns the URL, the
// dialer that will serve the document's requests and the partition.
func (l *Loader) preconnectTarget(ctx context.Context, req *Request) (*url.URL, *guardDialer, string, error) {
	l.init()
	u := req.URL
	if l.client != nil || u == nil || u.Host == "" || u.User != nil {
		return nil, nil, "", ErrPreconnectSkipped
	}
	if l.blocked(ctx, req, u, BlockPreconnect) {
		return nil, nil, "", ErrBlockedByClient
	}
	switch u.Scheme {
	case "http", "https":
	default:
		return nil, nil, "", ErrPreconnectSkipped
	}
	u = &url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}
	beforeUpgrade := u
	if !l.AllowMixedContent {
		switch MixedContentPolicy(req, u) {
		case MixedContentBlock:
			return nil, nil, "", ErrPreconnectSkipped
		case MixedContentUpgrade:
			u = upgradeToSecure(u)
		}
	}
	if l.HSTS != nil {
		if up, ok := l.HSTS.Upgrade(u); ok {
			u = up
		}
	}
	if up := httpsOnlyUpgrade(req, u); up != nil {
		u = up
	}
	if u != beforeUpgrade && l.blocked(ctx, req, u, BlockPreconnect) {
		return nil, nil, "", ErrBlockedByClient
	}
	if !netHostOK(u.Host) {
		return nil, nil, "", ErrInvalidURL
	}
	if err := checkPort(u); err != nil {
		return nil, nil, "", err
	}
	if pu, err := http.ProxyFromEnvironment(&http.Request{URL: u}); err != nil || pu != nil {
		return nil, nil, "", ErrPreconnectSkipped // the proxy connects
	}
	part := netPartition(req, u)
	if part == "" {
		return nil, nil, "", ErrPreconnectSkipped
	}
	class := l.netClassFor(req, u, "GET", false)
	classes := l.transportClasses(class, u.Hostname())
	uap := UAProfileOf(l.userAgentFor(ctx, req, u))
	h2 := h2ProfileFor(uap) // the pool the fetch will use
	return u, l.poolFor(part, classes[0], !l.credentialsAllowed(req, u), h2, poolIdentity(uap)).dialer, part, nil
}

// Preconnect opens a connection for the requests req stands for (URL:
// the origin; Initiator, TopLevel, InitiatorAddressSpace and Dest as for
// those requests) and parks it for them; it returns when the connection
// is up or failed. A connection already parked or being opened for the
// same server and partition is not duplicated.
func (l *Loader) Preconnect(ctx context.Context, req Request) error {
	u, g, part, err := l.preconnectTarget(ctx, &req)
	if err != nil {
		return err
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	k := warmKey{addr: net.JoinHostPort(u.Hostname(), port), pool: g.key, tls: u.Scheme == "https"}
	if !g.warm.begin(k) {
		return ErrPreconnectSkipped
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout+tlsHandshakeTimeout)
	defer cancel()
	ctx, di := withDialInfo(ctx)
	di.partition = part
	var c net.Conn
	if k.tls {
		c, err = g.dialTLS(ctx, "tcp", k.addr)
	} else {
		c, err = g.dialRecord(ctx, "tcp", k.addr)
	}
	g.warm.end(k, c, g.stale)
	if err == nil && g.stale != nil && g.stale() {
		err = ErrNetworkChanged // closed by end, never parked
	}
	return err
}

// PrefetchDNS resolves req.URL's host into the DNS cache, in the
// partition of the requests req stands for.
func (l *Loader) PrefetchDNS(ctx context.Context, req Request) error {
	u, g, part, err := l.preconnectTarget(ctx, &req)
	if err != nil {
		return err
	}
	h := normHost(u.Hostname())
	if _, isIP, err := hostIP(h); err != nil || isIP || isLocalhostName(h) {
		return ErrPreconnectSkipped
	}
	ctx, cancel := context.WithTimeout(ctx, dnsLookupLimit)
	defer cancel()
	_, err = g.resolveHost(ctx, part, h)
	return err
}
