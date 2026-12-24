package doh

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/netload"
)

// The DNS over HTTPS client (RFC 8484): queries go over HTTP/2 (HTTP/1.1
// if the server cannot) to one server, connecting to its bootstrap
// addresses so its own name is never looked up. No cookies, no
// User-Agent, no cache, no redirects; answers must be 200
// application/dns-message of at most 64 KiB.
//
// Failover between the server's addresses: each new connection makes
// the TCP connection and the TLS handshake with one address under its
// own deadline (attemptTimeout). When that address has not completed
// both within staggerDelay (or failed), the next one is tried as well,
// and the first handshake to complete wins; the others are closed. So an
// address that accepts TCP but never finishes TLS costs staggerDelay,
// not the whole lookup. The address that last worked is tried first,
// one that failed is tried last for badFor. A server failure on an
// established connection (HTTP 5xx, a malformed answer, a reset or
// header timeout) marks its address failed, and the query is sent once
// more, over another address. The lookup's deadline (resolver.go) bounds
// it all. Only the configured provider is used: another provider would
// see the user's lookups without the user choosing it.

// Server is a DoH server.
type Server struct {
	Name     string // for messages (provider name or host)
	Template string
	// Bootstrap are the addresses to connect to; empty: the template's
	// host is looked up with the system resolver.
	Bootstrap []netip.Addr
}

// Timeouts.
const (
	dialTimeout      = 5 * time.Second
	handshakeTimeout = 5 * time.Second // through a proxy
	headerTimeout    = 8 * time.Second
	attemptTimeout   = 4 * time.Second // TCP and TLS with one address
	staggerDelay     = time.Second     // then the next address is tried too
	badFor           = 2 * time.Minute // a failed address is tried last
	minRetryTime     = 500 * time.Millisecond
	maxServerAddrs   = 8 // addresses of the server tried per connection
	maxBadAddrs      = 64
)

// Client sends queries to one server. Safe for concurrent use.
type Client struct {
	srv    Server
	tmpl   Template
	hc     *http.Client
	tr     *http.Transport
	dialer *net.Dialer
	boot   []netip.Addr
	// lookup resolves the server's name when it has no bootstrap
	// addresses (nil: net.DefaultResolver).
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)

	mu    sync.Mutex
	pref  netip.Addr               // the address that last worked
	bad   map[netip.Addr]time.Time // failed addresses, tried last until then
	known []netip.Addr             // the server's addresses (last lookup)
}

// transportError wraps a failure to get an answer from the server
// (connection, TLS, HTTP status, content type). captive marks the
// failures a network sign-in page typically causes: certificate errors,
// redirects, HTML instead of a DNS message, status 511. retry marks
// failures of the server at one address, worth sending again elsewhere.
type transportError struct {
	err     error
	captive bool
	retry   bool
}

func (e *transportError) Error() string { return e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

// tlsTimeoutError is a TLS handshake that did not complete in time.
type tlsTimeoutError struct{ addr string }

func (e *tlsTimeoutError) Error() string   { return "TLS handshake with " + e.addr + " timed out" }
func (e *tlsTimeoutError) Timeout() bool   { return true }
func (e *tlsTimeoutError) Temporary() bool { return true }

// NewClient returns a client for srv.
func NewClient(srv Server) (*Client, error) {
	t, err := ParseTemplate(srv.Template)
	if err != nil {
		return nil, err
	}
	c := &Client{srv: srv, tmpl: t}
	for _, a := range srv.Bootstrap {
		if a = a.Unmap(); a.IsValid() && !slices.Contains(c.boot, a) && len(c.boot) < maxServerAddrs {
			c.boot = append(c.boot, a)
		}
	}
	c.dialer = &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	c.tr = &http.Transport{
		Proxy:                  http.ProxyFromEnvironment,
		DialContext:            c.dialer.DialContext, // an http proxy
		DialTLSContext:         c.dialTLS,
		TLSClientConfig:        tlsConfig(),
		TLSHandshakeTimeout:    handshakeTimeout,
		ResponseHeaderTimeout:  headerTimeout,
		IdleConnTimeout:        90 * time.Second,
		MaxIdleConns:           2,
		MaxIdleConnsPerHost:    2,
		MaxResponseHeaderBytes: 64 << 10,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
	}
	c.hc = &http.Client{Transport: c.tr, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return c, nil
}

// tlsConfig is the browser's TLS client configuration (the same
// ClientHello as page loads: netload.NewTLSConfig) with a small session
// cache of its own.
func tlsConfig() *tls.Config {
	c := netload.NewTLSConfig()
	c.ClientSessionCache = tls.NewLRUClientSessionCache(4)
	return c
}

// Close closes idle connections.
func (c *Client) Close() { c.tr.CloseIdleConnections() }

// dialTLS is the transport's DialTLSContext: TCP and TLS to the server,
// over its addresses in turn (or to an https proxy).
func (c *Client) dialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	// RootCAs may be set after NewClient (Config.RootCAs), before use
	cfg := c.tr.TLSClientConfig.Clone()
	cfg.ServerName = host
	cfg.NextProtos = []string{"h2", "http/1.1"}
	if !strings.EqualFold(host, c.tmpl.u.Hostname()) {
		return c.attempt(ctx, network, addr, cfg, dialTimeout+handshakeTimeout) // an https proxy
	}
	addrs, err := c.serverAddrs(ctx, host)
	if err != nil {
		return nil, err
	}
	return c.dialAddrs(ctx, network, port, addrs, cfg)
}

// serverAddrs returns the server's addresses: the bootstrap ones, else
// the system resolver's.
func (c *Client) serverAddrs(ctx context.Context, host string) ([]netip.Addr, error) {
	if len(c.boot) > 0 {
		return c.boot, nil
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a.Unmap()}, nil
	}
	lookup := c.lookup
	if lookup == nil {
		lookup = func(ctx context.Context, h string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		}
	}
	found, err := lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	var addrs []netip.Addr
	for _, a := range found {
		if a = a.Unmap(); a.IsValid() && !slices.Contains(addrs, a) && len(addrs) < maxServerAddrs {
			addrs = append(addrs, a)
		}
	}
	if len(addrs) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	c.mu.Lock()
	c.known = addrs
	c.mu.Unlock()
	return addrs, nil
}

// attempt makes one TCP connection and TLS handshake within timeout.
func (c *Client) attempt(ctx context.Context, network, addr string, cfg *tls.Config, timeout time.Duration) (*tls.Conn, error) {
	actx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := c.dialer.DialContext(actx, network, addr)
	if err != nil {
		return nil, err
	}
	tc := tls.Client(raw, cfg)
	if err := tc.HandshakeContext(actx); err != nil {
		raw.Close()
		if ctx.Err() == nil && errors.Is(actx.Err(), context.DeadlineExceeded) {
			return nil, &tlsTimeoutError{addr: addr}
		}
		return nil, fmt.Errorf("TLS handshake with %s: %w", addr, err)
	}
	return tc, nil
}

type dialResult struct {
	conn *tls.Conn
	ip   netip.Addr
	err  error
}

// dialAddrs connects to the first of addrs to complete a TLS handshake,
// starting the attempts staggerDelay apart (at once after a failure).
func (c *Client) dialAddrs(ctx context.Context, network, port string, addrs []netip.Addr, cfg *tls.Config) (net.Conn, error) {
	order := c.order(addrs)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan dialResult, len(order)) // attempts never block on it
	next, running := 0, 0
	start := func() {
		ip := order[next]
		next++
		running++
		go func() {
			conn, err := c.attempt(ctx, network, net.JoinHostPort(ip.String(), port), cfg, attemptTimeout)
			ch <- dialResult{conn: conn, ip: ip, err: err}
		}()
	}
	// drain closes what the attempts still running connect (they end
	// within attemptTimeout, sooner once ctx is cancelled)
	drain := func(n int) {
		if n > 0 {
			go func() {
				for range n {
					if r := <-ch; r.conn != nil {
						r.conn.Close()
					}
				}
			}()
		}
	}
	start()
	timer := time.NewTimer(staggerDelay)
	defer timer.Stop()
	var firstErr, certErr error
	failed := 0
	for running > 0 {
		select {
		case r := <-ch:
			running--
			if r.err == nil {
				c.noteGood(r.ip)
				drain(running)
				return r.conn, nil
			}
			failed++
			if firstErr == nil {
				firstErr = r.err
			}
			if certErr == nil && certError(r.err) {
				certErr = r.err
			}
			if ctx.Err() != nil {
				continue // the lookup is over, not the address's fault
			}
			c.noteBad(r.ip)
			if next < len(order) {
				start()
				timer.Reset(staggerDelay)
			}
		case <-timer.C:
			if next < len(order) {
				start()
				timer.Reset(staggerDelay)
			}
		case <-ctx.Done():
			drain(running)
			if firstErr != nil {
				return nil, fmt.Errorf("%w; %w", firstErr, ctx.Err())
			}
			return nil, ctx.Err()
		}
	}
	err := firstErr
	if certErr != nil {
		err = certErr // what a sign-in portal causes (captive)
	}
	if failed > 1 {
		err = fmt.Errorf("%w (and %d other addresses failed)", err, failed-1)
	}
	return nil, err
}

// order sorts the server's addresses for a connection: the one that
// last worked first, then the others (IPv6 first when usable,
// orderAddrs), then those that failed recently.
func (c *Client) order(addrs []netip.Addr) []netip.Addr {
	base := orderAddrs(addrs)
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	isBad := func(a netip.Addr) bool {
		t, ok := c.bad[a]
		return ok && now.Before(t)
	}
	out := make([]netip.Addr, 0, len(base))
	if c.pref.IsValid() && !isBad(c.pref) && slices.Contains(base, c.pref) {
		out = append(out, c.pref)
	}
	for _, a := range base {
		if !isBad(a) && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	for _, a := range base {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func (c *Client) noteGood(a netip.Addr) {
	c.mu.Lock()
	c.pref = a
	delete(c.bad, a)
	c.mu.Unlock()
}

func (c *Client) noteBad(a netip.Addr) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pref == a {
		c.pref = netip.Addr{}
	}
	if c.bad == nil {
		c.bad = map[netip.Addr]time.Time{}
	}
	for k, t := range c.bad {
		if !now.Before(t) {
			delete(c.bad, k)
		}
	}
	if len(c.bad) >= maxBadAddrs {
		clear(c.bad)
	}
	c.bad[a] = now.Add(badFor)
}

// preferred returns the address that last worked (tests, status).
func (c *Client) preferred() netip.Addr {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pref
}

// alternative reports whether the server has an address other than a
// that has not failed recently (a is one of its addresses).
func (c *Client) alternative(a netip.Addr) bool {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	addrs := c.boot
	if len(addrs) == 0 {
		addrs = c.known
	}
	if !slices.Contains(addrs, a) {
		return false // a proxy's address
	}
	for _, b := range addrs {
		if t, bad := c.bad[b]; b != a && (!bad || !now.Before(t)) {
			return true
		}
	}
	return false
}

// servedBy records the connection a request went over.
type servedBy struct {
	mu   sync.Mutex
	conn net.Conn
	addr netip.Addr
}

func (s *servedBy) got(info httptrace.GotConnInfo) {
	if info.Conn == nil {
		return
	}
	var a netip.Addr
	if ra := info.Conn.RemoteAddr(); ra != nil {
		if ap, err := netip.ParseAddrPort(ra.String()); err == nil {
			a = ap.Addr().Unmap()
		}
	}
	s.mu.Lock()
	s.conn, s.addr = info.Conn, a
	s.mu.Unlock()
}

func (s *servedBy) get() (net.Conn, netip.Addr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn, s.addr
}

// Exchange sends one query and returns the raw response message. When
// the server fails at one of its addresses, the query is sent once more
// over another (if the deadline leaves time).
func (c *Client) Exchange(ctx context.Context, query []byte) ([]byte, error) {
	var closed net.Conn // the failed connection, closed here
	var err error
	for try := 0; try < 3; try++ {
		sb := &servedBy{}
		var body []byte
		body, err = c.exchange(ctx, query, sb)
		if err == nil || ctx.Err() != nil {
			return body, err
		}
		var te *transportError
		conn, addr := sb.get()
		if !errors.As(err, &te) || !te.retry || conn == nil {
			return nil, err
		}
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < minRetryTime {
			return nil, err
		}
		if closed != nil && conn == closed {
			continue // the pool handed out the connection being closed: again
		}
		// (a second failure at a failing address is possible: concurrent
		// queries, or a connection the transport dialed to it before it
		// was noted, can still hand it out once; tries stay bounded)
		if !addr.IsValid() || !c.alternative(addr) {
			return nil, err
		}
		c.noteBad(addr)
		conn.Close() // the next request dials, the failed address last
		closed = conn
		c.tr.CloseIdleConnections()
	}
	return nil, err
}

func (c *Client) exchange(ctx context.Context, query []byte, sb *servedBy) ([]byte, error) {
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: sb.got})
	var req *http.Request
	var err error
	if c.tmpl.get != "" {
		u := *c.tmpl.u
		u.RawQuery = ""
		s := u.String()
		if c.tmpl.u.RawQuery != "" {
			s += "?" + c.tmpl.u.RawQuery
		}
		s += c.tmpl.get + base64.RawURLEncoding.EncodeToString(query)
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, s, nil)
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, c.tmpl.u.String(), bytes.NewReader(query))
		if req != nil {
			req.Header.Set("Content-Type", "application/dns-message")
		}
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/dns-message")
	req.Header.Set("User-Agent", "")
	resp, err := c.hc.Do(req)
	if err != nil {
		captive := certError(err)
		// a failure on an established connection (reset, header
		// timeout); dial failures already tried every address
		conn, _ := sb.get()
		return nil, &transportError{err: err, captive: captive, retry: !captive && conn != nil}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		captive := resp.StatusCode == http.StatusNetworkAuthenticationRequired ||
			(resp.StatusCode >= 300 && resp.StatusCode < 400)
		return nil, &transportError{err: errors.New("DNS over HTTPS server answered HTTP " + strconv.Itoa(resp.StatusCode)), captive: captive,
			retry: resp.StatusCode >= 500 && !captive}
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt != "application/dns-message" {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, &transportError{err: errors.New("DNS over HTTPS server sent " + strconv.Quote(trunc(mt, 64)) + " instead of a DNS message"),
			captive: mt == "text/html", retry: mt != "text/html"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMessage+1))
	if err != nil {
		return nil, &transportError{err: err, retry: true}
	}
	if len(body) > maxMessage {
		return nil, &transportError{err: errors.New("DNS over HTTPS answer too large"), retry: true}
	}
	if _, err := ParseMessage(body); err != nil {
		return nil, &transportError{err: fmt.Errorf("DNS over HTTPS server sent a malformed answer: %w", err), retry: true}
	}
	return body, nil
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// certError reports TLS certificate failures (what an intercepting
// sign-in portal produces).
func certError(err error) bool {
	var ua x509.UnknownAuthorityError
	var he x509.HostnameError
	var ci x509.CertificateInvalidError
	var cv *tls.CertificateVerificationError
	return errors.As(err, &ua) || errors.As(err, &he) || errors.As(err, &ci) || errors.As(err, &cv)
}

// orderAddrs puts IPv6 addresses first when the host seems to have IPv6
// connectivity, IPv4 first otherwise.
func orderAddrs(in []netip.Addr) []netip.Addr {
	v6 := ipv6Usable()
	out := make([]netip.Addr, 0, len(in))
	for _, pass := range []bool{v6, !v6} {
		for _, a := range in {
			if isV6 := a.Is6() && !a.Is4In6(); isV6 == pass {
				out = append(out, a)
			}
		}
	}
	return out
}
