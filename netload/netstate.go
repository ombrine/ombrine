package netload

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

// Network state shared by the loaders of a profile: a DNS cache in front
// of the system resolver and a TLS session cache for resumption. Both are
// partitioned by the network partition key of the request (the top-level
// site and whether the request comes from a cross-site frame, like
// Chromium's NetworkAnonymizationKey), so neither a cache hit nor a
// resumed session links a user's visits across sites; requests without a
// site (opaque top-level origins) use neither. A private profile gets its
// own NetworkState without TLS session resumption, and Clear (clearing
// cookies or site data) empties both caches and closes the loaders' idle
// and preconnected connections.

// NetworkState holds the DNS and TLS session caches of a profile.
type NetworkState struct {
	DNS *DNSCache
	// TLS is the session cache for resumption; nil disables resumption
	// (private browsing).
	TLS *TLSSessionCache

	resolver atomic.Pointer[Resolver] // SetResolver (resolver.go); nil: the system resolver
	// followDefault: made by a Loader without a NetworkState; without a
	// resolver of its own it uses the default state's (browsernet.go)
	followDefault bool
	trust         trustState // added root certificates (trust.go)

	preflights PreflightCache // CORS preflights (Loader.Preflights, isolation.go)
	addrPrefs  addrPrefCache  // Happy Eyeballs working address per (partition, host) (happyeyeballs.go)

	// connGen counts the changes after which no connection set up
	// before is used: Clear, CloseConnections, added roots, resolver
	// (pools.go generation stamps)
	connGen atomic.Uint64

	mu      sync.Mutex
	loaders []weak.Pointer[Loader]
}

// NewNetworkState returns an empty state; resumption enables the TLS
// session cache.
func NewNetworkState(resumption bool) *NetworkState {
	s := &NetworkState{DNS: NewDNSCache()}
	if resumption {
		s.TLS = NewTLSSessionCache(0)
	}
	registerNetworkState(s)
	return s
}

// liveStates tracks active NetworkStates weakly so OS network changes
// (Android) can flush every profile's DNS cache without retaining closed
// states.
var liveStates struct {
	mu   sync.Mutex
	list []weak.Pointer[NetworkState]
}

const maxLiveStates = 256

func registerNetworkState(s *NetworkState) {
	liveStates.mu.Lock()
	defer liveStates.mu.Unlock()
	live := liveStates.list[:0]
	for _, w := range liveStates.list {
		if w.Value() != nil {
			live = append(live, w)
		}
	}
	clear(liveStates.list[len(live):])
	liveStates.list = live
	if len(liveStates.list) < maxLiveStates {
		liveStates.list = append(liveStates.list, weak.Make(s))
	}
}

// flushAllDNS clears the DNS cache of every live NetworkState (called on
// an Android network change, androiddns.go).
func flushAllDNS() {
	liveStates.mu.Lock()
	var states []*NetworkState
	live := liveStates.list[:0]
	for _, w := range liveStates.list {
		if s := w.Value(); s != nil {
			live = append(live, w)
			states = append(states, s)
		}
	}
	clear(liveStates.list[len(live):])
	liveStates.list = live
	liveStates.mu.Unlock()
	for _, s := range states {
		s.DNS.Clear()
	}
}

const maxStateLoaders = 256

// register records a loader whose connections Clear closes.
func (s *NetworkState) register(l *Loader) {
	s.mu.Lock()
	defer s.mu.Unlock()
	live := s.loaders[:0]
	for _, w := range s.loaders {
		if w.Value() != nil {
			live = append(live, w)
		}
	}
	clear(s.loaders[len(live):])
	s.loaders = live
	if len(s.loaders) < maxStateLoaders {
		s.loaders = append(s.loaders, weak.Make(l))
	}
}

// Clear forgets every cached resolution, TLS session and CORS preflight, closes the idle
// and preconnected connections of the loaders using this state and drops
// their connection pools (pools.go): no connection open before Clear is
// used for a request after it.
func (s *NetworkState) Clear() {
	if s == nil {
		return
	}
	s.connGen.Add(1) // first: a handshake finishing now is not kept
	s.DNS.Clear()
	s.TLS.Clear()
	s.preflights.Clear()
	s.addrPrefs.clear()
	s.CloseConnections()
}

// CloseConnections closes the idle and preconnected connections of every
// partition of the loaders using this state and drops their pools (a
// profile closing); the caches are kept. Connections still being set up
// fail with ErrNetworkChanged instead of being used.
func (s *NetworkState) CloseConnections() {
	if s == nil {
		return
	}
	s.connGen.Add(1)
	s.mu.Lock()
	var ls []*Loader
	for _, w := range s.loaders {
		if l := w.Value(); l != nil {
			ls = append(ls, l)
		}
	}
	s.mu.Unlock()
	for _, l := range ls {
		l.CloseIdleConnections()
	}
}

// ---------------------------------------------------------------------------
// DNS cache

// DNS cache limits. The system resolver does not report TTLs, so answers
// are kept for dnsTTL (Chromium caches system resolver answers for one
// minute too); a "no such host" answer is kept briefly.
const (
	dnsTTL         = 60 * time.Second
	dnsNegativeTTL = 10 * time.Second
	dnsMaxEntries  = 1000
	dnsMaxInflight = 32 // concurrent lookups
	dnsMaxAddrs    = 16
	dnsLookupLimit = 15 * time.Second
)

// DNSCache caches host name lookups per network partition. It is safe
// for concurrent use; the zero value is not usable (NewDNSCache).
type DNSCache struct {
	mu       sync.Mutex
	m        map[dnsKey]*dnsEntry
	inflight map[dnsKey]*dnsCall
	gen      uint64 // bumped by Clear: lookups started before do not store
	sem      chan struct{}
	now      func() time.Time
	lookups  atomic.Int64 // resolver calls (tests)
}

type dnsKey struct{ partition, host string }

type dnsEntry struct {
	ans     dnsAnswer
	err     error
	expires time.Time
}

type dnsCall struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	ans     dnsAnswer
	err     error
}

// NewDNSCache returns an empty cache.
func NewDNSCache() *DNSCache {
	return &DNSCache{m: map[dnsKey]*dnsEntry{}, inflight: map[dnsKey]*dnsCall{},
		sem: make(chan struct{}, dnsMaxInflight), now: time.Now}
}

// Clear drops every entry.
func (c *DNSCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.m = map[dnsKey]*dnsEntry{}
	c.gen++
	c.mu.Unlock()
}

// Len returns the number of cached entries (expired ones included).
func (c *DNSCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// lookup resolves host for a request of the given partition through
// resolve, from the cache when fresh. Concurrent lookups of one key share
// a query. partition "" bypasses the cache (still bounded in
// concurrency).
func (c *DNSCache) lookup(ctx context.Context, partition, host string, resolve func(context.Context, string) ([]netip.Addr, error)) ([]netip.Addr, error) {
	ans, err := c.lookupAnswer(ctx, partition, host, func(ctx context.Context, h string) (dnsAnswer, error) {
		addrs, err := resolve(ctx, h)
		return dnsAnswer{addrs: addrs}, err
	})
	return ans.addrs, err
}

// lookupAnswer is lookup for resolvers that report more than addresses
// (TTL, ECH configuration: resolver.go).
func (c *DNSCache) lookupAnswer(ctx context.Context, partition, host string, resolve func(context.Context, string) (dnsAnswer, error)) (dnsAnswer, error) {
	host = normHost(host)
	if partition == "" {
		return c.resolve(ctx, host, resolve)
	}
	k := dnsKey{partition, host}
	c.mu.Lock()
	if e := c.m[k]; e != nil {
		if c.now().Before(e.expires) {
			c.mu.Unlock()
			if e.err != nil {
				return dnsAnswer{}, e.err
			}
			return e.ans.clone(), nil
		}
		delete(c.m, k)
	}
	call := c.inflight[k]
	if call == nil {
		if len(c.inflight) >= dnsMaxInflight*2 {
			// Bound inflight goroutines and map growth under flood/cancel.
			c.mu.Unlock()
			return c.resolve(ctx, host, resolve)
		}
		// Detached from the first caller so its cancellation does not fail
		// other waiters, but cancelled once the last waiter exits.
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dnsLookupLimit)
		call = &dnsCall{done: make(chan struct{}), cancel: cancel, waiters: 1}
		c.inflight[k] = call
		gen := c.gen
		go func() {
			defer cancel()
			ans, err := c.resolve(lctx, host, resolve)
			c.mu.Lock()
			if c.inflight[k] == call {
				delete(c.inflight, k)
			}
			if gen == c.gen && lctx.Err() == nil {
				c.store(k, ans, err)
			}
			c.mu.Unlock()
			call.ans, call.err = ans, err
			close(call.done)
		}()
	} else {
		call.waiters++
	}
	c.mu.Unlock()
	select {
	case <-call.done:
		if call.err != nil {
			return dnsAnswer{}, call.err
		}
		return call.ans.clone(), nil
	case <-ctx.Done():
		c.mu.Lock()
		call.waiters--
		var cancel context.CancelFunc
		if call.waiters == 0 {
			if c.inflight[k] == call {
				delete(c.inflight, k)
			}
			cancel = call.cancel
		}
		c.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return dnsAnswer{}, ctx.Err()
	}
}

// clone copies the slices of a (cached answers are shared).
func (a dnsAnswer) clone() dnsAnswer {
	a.addrs = append([]netip.Addr(nil), a.addrs...)
	return a // ech and alpn are never modified
}

// resolve runs one bounded query.
func (c *DNSCache) resolve(ctx context.Context, host string, resolve func(context.Context, string) (dnsAnswer, error)) (dnsAnswer, error) {
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return dnsAnswer{}, ctx.Err()
	}
	defer func() { <-c.sem }()
	c.lookups.Add(1)
	ans, err := resolve(ctx, host)
	if err != nil {
		return dnsAnswer{}, err
	}
	addrs := ans.addrs
	out := make([]netip.Addr, 0, min(len(addrs), dnsMaxAddrs))
	for _, a := range addrs {
		if len(out) == dnsMaxAddrs {
			break
		}
		if a = a.Unmap(); a.IsValid() && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return dnsAnswer{}, &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
	}
	ans.addrs = out
	if len(ans.ech) > maxECHConfig {
		ans.ech = nil
	}
	return ans, nil
}

// store caches a result (c.mu held): answers for dnsTTL, "not found" for
// dnsNegativeTTL, other failures (timeouts, cancellation) not at all.
func (c *DNSCache) store(k dnsKey, ans dnsAnswer, err error) {
	ttl := dnsTTL
	if ans.ttl > 0 {
		ttl = min(max(ans.ttl, minResolverTTL), maxResolverTTL)
	}
	if err != nil {
		var de *net.DNSError
		if !errors.As(err, &de) || !de.IsNotFound {
			return
		}
		ttl = dnsNegativeTTL
	}
	if len(c.m) >= dnsMaxEntries {
		now := c.now()
		for key, e := range c.m {
			if !now.Before(e.expires) {
				delete(c.m, key)
			}
		}
		// still full: drop random entries (map order) down to 7/8
		for key := range c.m {
			if len(c.m) < dnsMaxEntries*7/8 {
				break
			}
			delete(c.m, key)
		}
	}
	c.m[k] = &dnsEntry{ans: ans, err: err, expires: c.now().Add(ttl)}
}

// ---------------------------------------------------------------------------
// TLS session cache

const defaultTLSSessions = 1024 // as Chromium's SSLClientSessionCache

// TLSSessionCache stores TLS sessions for resumption, keyed by network
// partition and server name, bounded (LRU). It is safe for concurrent
// use. Chromium (net/socket/ssl_client_socket_impl.cc GetSessionCacheKey)
// keys its session cache by server host:port, the
// NetworkAnonymizationKey when network state partitioning is on, the
// destination IP and the privacy mode (credentialed or not), 1024
// entries; guardDialer.sessionCacheFor prefixes Go's server-name key
// with the partition, port, destination IP, credentials mode and UA
// identity.
type TLSSessionCache struct {
	capacity int
	cur      atomic.Pointer[tls.ClientSessionCache]
}

// NewTLSSessionCache returns a cache of at most capacity sessions (<= 0:
// 1024).
func NewTLSSessionCache(capacity int) *TLSSessionCache {
	if capacity <= 0 {
		capacity = defaultTLSSessions
	}
	c := &TLSSessionCache{capacity: capacity}
	c.Clear()
	return c
}

// Clear forgets every session.
func (c *TLSSessionCache) Clear() {
	if c == nil {
		return
	}
	lru := tls.NewLRUClientSessionCache(c.capacity)
	c.cur.Store(&lru)
}

// forPartition returns the session cache view of a network partition
// (nil: no resumption).
func (c *TLSSessionCache) forPartition(partition string) tls.ClientSessionCache {
	if c == nil || partition == "" {
		return nil
	}
	return partSessions{c: c, prefix: partition + "\x00"}
}

// partSessions prefixes session keys with the partition. It reads the
// current LRU on every call, so a Clear also affects connections being
// set up.
type partSessions struct {
	c      *TLSSessionCache
	prefix string
}

func (p partSessions) Get(key string) (*tls.ClientSessionState, bool) {
	if cur := p.c.cur.Load(); cur != nil {
		return (*cur).Get(p.prefix + key)
	}
	return nil, false
}

func (p partSessions) Put(key string, cs *tls.ClientSessionState) {
	if cur := p.c.cur.Load(); cur != nil {
		(*cur).Put(p.prefix+key, cs)
	}
}
