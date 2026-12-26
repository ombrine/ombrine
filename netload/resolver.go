package netload

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"time"
)

// A pluggable resolver for the loaders of a NetworkState: DNS over HTTPS
// (package doh) installs one when the user turns it on. It answers the
// host lookups of direct connections (proxied requests leave names to
// the proxy), and its answers go through the same partitioned DNS cache
// and the same address checks as the system resolver's. When it reports
// an Encrypted Client Hello configuration for a host (from the host's
// HTTPS record), TLS connections to port 443 of that host use ECH.

// Resolver resolves host names. Implementations must be goroutine-safe
// and bounded in time (ctx).
type Resolver interface {
	Resolve(ctx context.Context, host string) (Resolution, error)
}

// Resolution is a Resolver's answer.
type Resolution struct {
	Addrs []netip.Addr
	// TTL is how long the answer may be cached (clamped to
	// [minResolverTTL, maxResolverTTL]); 0 uses the default (one
	// minute).
	TTL time.Duration
	// ECHConfigList is the host's ECH configuration list (HTTPS record,
	// port 443), nil if none.
	ECHConfigList []byte
	// ALPN is the protocol list of the host's HTTPS record including the
	// implied default, nil without a record.
	ALPN []string
}

// echPort is the port HTTPS records (and so ECH configurations) apply to
// (a variable for tests).
var echPort = "443"

const (
	minResolverTTL = 10 * time.Second
	maxResolverTTL = 10 * time.Minute
	maxECHConfig   = 4096
)

// SecureDNSError is returned for lookups that failed because the secure
// DNS server could not be used and the settings forbid falling back to
// the system resolver (engine shows a dedicated error page).
type SecureDNSError struct {
	// Provider names the DNS over HTTPS server.
	Provider string
	// Captive is set when the network works but the server cannot be
	// reached properly: a sign-in page (captive portal) or a network that
	// blocks DNS over HTTPS.
	Captive bool
	Err     error
}

func (e *SecureDNSError) Error() string {
	s := "secure DNS lookup failed"
	if e.Provider != "" {
		s += " (" + e.Provider + ")"
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *SecureDNSError) Unwrap() error { return e.Err }

// FlushNotifier is implemented by resolvers whose earlier answers can
// turn stale all at once (doh's network sign-in bypass ending):
// SetResolver hands them a function that forgets the state's cached DNS
// answers and closes its idle connections.
type FlushNotifier interface {
	SetFlush(flush func())
}

// SetResolver installs r for every loader of s (nil: the system
// resolver), forgets the cached DNS answers and closes idle connections
// so nothing resolved the old way is reused. A FlushNotifier gets the
// same flush for its own use.
func (s *NetworkState) SetResolver(r Resolver) {
	if s == nil {
		return
	}
	s.connGen.Add(1) // connections being set up with the old resolver's answers are not used
	if r == nil {
		s.resolver.Store(nil)
	} else {
		if fn, ok := r.(FlushNotifier); ok {
			fn.SetFlush(func() { s.DNS.Clear(); s.CloseConnections() })
		}
		s.resolver.Store(&r)
	}
	s.DNS.Clear()
	s.CloseConnections()
}

// Resolver returns the installed resolver (nil: the system resolver).
func (s *NetworkState) Resolver() Resolver {
	if s == nil {
		return nil
	}
	if p := s.resolver.Load(); p != nil {
		return *p
	}
	return nil
}

// dnsAnswer is what the DNS cache keeps per host.
type dnsAnswer struct {
	addrs []netip.Addr
	ech   []byte
	alpn  []string
	ttl   time.Duration
}

// echFor returns the ECH configuration to use for a TLS connection to
// port of a host resolved to ans ("" or "443" only: HTTPS records with
// other ports are not looked up).
func (ans dnsAnswer) echFor(port string) []byte {
	if port != echPort || len(ans.ech) == 0 || len(ans.ech) > maxECHConfig {
		return nil
	}
	return ans.ech
}

// nextProtos narrows the offered ALPN protocols to those the host's
// HTTPS record lists (RFC 9460 7.1.2), keeping the default otherwise.
func (ans dnsAnswer) nextProtos(def []string) []string {
	if len(ans.alpn) == 0 {
		return def
	}
	var out []string
	for _, p := range def {
		for _, q := range ans.alpn {
			if p == q {
				out = append(out, p)
				break
			}
		}
	}
	if len(out) == 0 {
		return def // only protocols we lack (h3): ignore the record
	}
	return out
}

// resolveHost resolves host for a connection of partition part: the
// loader's LookupIP (tests), else the state's Resolver (a Loader's own
// state without one: the default state's, browsernet.go), else the
// system resolver, through the state's DNS cache.
func (g *guardDialer) resolveHost(ctx context.Context, part, host string) (dnsAnswer, error) {
	if g.lookup == nil && isLocalhostName(normHost(host)) {
		// RFC 6761 §6.3: localhost and *.localhost always resolve to loopback
		// locally, never through external DNS (which could return a public IP
		// for a name that gets Secure Context and AddressLoopback privileges).
		return dnsAnswer{addrs: append([]netip.Addr(nil), loopbackAddrs...)}, nil
	}
	var resolve func(context.Context, string) (dnsAnswer, error)
	viaDefault := false // the default state's resolver: not cached here, it may change
	if lk := g.lookup; lk != nil {
		resolve = func(ctx context.Context, h string) (dnsAnswer, error) {
			addrs, err := lk(ctx, h)
			return dnsAnswer{addrs: addrs}, err
		}
	} else if r := resolverOf(g.state); r != nil {
		viaDefault = g.state == nil || g.state.Resolver() == nil
		resolve = func(ctx context.Context, h string) (dnsAnswer, error) {
			res, err := r.Resolve(ctx, h)
			if err != nil {
				return dnsAnswer{}, err
			}
			return dnsAnswer{addrs: res.Addrs, ech: res.ECHConfigList, alpn: res.ALPN, ttl: res.TTL}, nil
		}
	} else {
		resolve = func(ctx context.Context, h string) (dnsAnswer, error) {
			addrs, err := lookupSystem(ctx, h)
			return dnsAnswer{addrs: addrs}, err
		}
	}
	if g.state != nil && !viaDefault {
		return g.state.DNS.lookupAnswer(ctx, part, host, resolve)
	}
	return resolve(ctx, host)
}

// handshakeECH runs the TLS handshake on raw, with Encrypted Client
// Hello when ech is set (a resolver's list crypto/tls cannot use counts
// as none: echUsable). A server that rejects ECH either sends retry
// configurations, used once on a new connection, or none, which is a
// signal (authenticated by its certificate for the ECH public name) that
// ECH is disabled: the connection is then retried once without ECH. Any
// other outcome once ECH was attempted fails closed, never retrying with
// the real name in the clear: retry configurations over maxECHConfig, a
// second rejection, retry configurations crypto/tls cannot use.
// Handshake failures of TLS itself come back as *TLSError.
func (g *guardDialer) handshakeECH(ctx context.Context, network, addr string, raw net.Conn, cfg *tls.Config, ech []byte) (net.Conn, error) {
	if len(ech) > 0 && !echUsable(ech) {
		ech = nil
	}
	for attempt := 0; ; attempt++ {
		c := cfg
		if len(ech) > 0 {
			c = cfg.Clone()
			c.EncryptedClientHelloConfigList = ech
			c.MinVersion = tls.VersionTLS13
		}
		tc := tls.Client(raw, c)
		hctx, cancel := context.WithTimeout(ctx, tlsHandshakeLimit)
		err := tc.HandshakeContext(hctx)
		cancel()
		if err == nil {
			if g.stale != nil && g.stale() { // pools.go: a trust or network state change during the handshake
				tc.Close()
				return nil, ErrNetworkChanged
			}
			return tc, nil
		}
		raw.Close()
		var rej *tls.ECHRejectionError
		if len(ech) == 0 || attempt > 0 || !errors.As(err, &rej) {
			return nil, tlsHandshakeError(err)
		}
		n := len(rej.RetryConfigList)
		if n > maxECHConfig {
			return nil, &TLSError{Err: err} // fail closed: no plaintext retry
		}
		ech = nil
		if n > 0 {
			ech = rej.RetryConfigList // a list crypto/tls cannot use fails the retry
		}
		if raw, _, err = g.dialRecordAns(ctx, network, addr); err != nil {
			return nil, err
		}
		if _, port, perr := net.SplitHostPort(addr); perr == nil {
			cfg = cfg.Clone()
			cfg.ClientSessionCache = g.sessionCacheFor(raw, port)
		}
	}
}
