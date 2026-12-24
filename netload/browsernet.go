package netload

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"
)

// The browser's own connections (filter and threat lists, spelling
// dictionaries, the assistant's providers, the address bar's host check,
// WebRTC server names) resolve host names with the same
// Resolver and policy as page loads: in secure-DNS-only mode never the
// system resolver, except the resolver's own local-name exceptions and
// its network sign-in bypass.
//
//   - A Loader with a NetworkState uses that state's resolver; a Loader
//     without one uses the default state's (SetDefaultNetworkState), not
//     cached in its own state (the default resolver may change).
//   - Clients outside netload dial with DialContext / NetworkState.DialContext
//     (an http.Transport's DialContext) and look names up with LookupNetIP
//     or HostLookup.
//   - TestNoResolverBypass (browsernet_test.go) fails on a new
//     http.Transport, http.DefaultClient/DefaultTransport, net.Dial or
//     net.DefaultResolver use outside an allowlist.

// defaultState is the network state of the browser's main profile.
var defaultState atomic.Pointer[NetworkState]

// SetDefaultNetworkState makes s (the main profile's state) the one
// whose resolver serves Loaders without a NetworkState and the
// package-level DialContext / LookupNetIP; nil: the system resolver.
func SetDefaultNetworkState(s *NetworkState) { defaultState.Store(s) }

// DefaultNetworkState returns the state set by SetDefaultNetworkState.
func DefaultNetworkState() *NetworkState { return defaultState.Load() }

// resolverOf returns the resolver for connections of state s: s's own
// (nil: the system resolver), or for a nil s, or one a Loader made for
// itself, the default state's.
func resolverOf(s *NetworkState) Resolver {
	if s != nil {
		if r := s.Resolver(); r != nil || !s.followDefault {
			return r
		}
	}
	return defaultState.Load().Resolver()
}

// lookupSystem asks the system resolver.
func lookupSystem(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// LookupNetIP resolves host for one of the browser's own connections
// with s's resolver (a nil s: the default state's), the system resolver
// if there is none. IP literals are returned as they are.
func (s *NetworkState) LookupNetIP(ctx context.Context, host string) ([]netip.Addr, error) {
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(host, "]"), "["), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	if host == "" {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	if isLocalhostName(normHost(host)) {
		return append([]netip.Addr(nil), loopbackAddrs...), nil
	}
	if r := resolverOf(s); r != nil {
		res, err := r.Resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(res.Addrs) == 0 {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return res.Addrs, nil
	}
	return lookupSystem(ctx, host)
}

// LookupNetIP is NetworkState.LookupNetIP for the default state.
func LookupNetIP(ctx context.Context, host string) ([]netip.Addr, error) {
	return (*NetworkState)(nil).LookupNetIP(ctx, host)
}

// browserDialTimeout bounds the connection attempts of DialContext.
const browserDialTimeout = 15 * time.Second

// DialContext dials addr ("host:port") for one of the browser's own
// HTTP clients, resolving the host with s's resolver (a nil s: the
// default state's). The host's addresses are raced as the page dialers
// do (RFC 8305, happyeyeballs.go), bounded as a whole. It
// applies no local network rules: those protect pages, and these
// clients go where the browser or the user configured them (a local
// assistant server, say).
func (s *NetworkState) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: browserDialTimeout, KeepAlive: 30 * time.Second}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return d.DialContext(ctx, network, addr)
	}
	ips, err := s.LookupNetIP(ctx, host)
	if err != nil {
		return nil, &net.OpError{Op: "dial", Net: network, Err: err}
	}
	order := raceOrder(network, ips)
	if len(order) == 0 {
		return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("no suitable address for " + host)}
	}
	return addrRace{dial: d.DialContext, total: browserDialTimeout}.run(ctx, network, order, port)
}

// DialContext is NetworkState.DialContext for the default state.
func DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return (*NetworkState)(nil).DialContext(ctx, network, addr)
}

// HostProber is implemented by resolvers that restrict which names the
// address bar may look up to tell a host from a search (doh strict mode:
// a single word is not sent to the network's resolver).
type HostProber interface {
	MayProbe(host string) bool
}

// HostLookup resolves names for the address bar's host check with the
// policy of State's resolver (nil State: the default state's). It
// implements the ui's HostResolver.
type HostLookup struct{ State *NetworkState }

// LookupHost returns host's addresses as strings.
func (h HostLookup) LookupHost(ctx context.Context, host string) ([]string, error) {
	ips, err := h.State.LookupNetIP(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(ips))
	for i, ip := range ips {
		out[i] = ip.String()
	}
	return out, nil
}

// MayProbe reports whether host may be looked up at all (HostProber):
// false means "treat the input as a search".
func (h HostLookup) MayProbe(host string) bool {
	if p, ok := resolverOf(h.State).(HostProber); ok {
		return p.MayProbe(host)
	}
	return true
}
