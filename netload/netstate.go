package netload

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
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
	return s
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

// Clear forgets every cached resolution and TLS session, closes the idle
// and preconnected connections of the loaders using this state and drops
// their connection pools (pools.go): no connection open before Clear is
// used for a request after it.
func (s *NetworkState) Clear() {
	if s == nil {
		return
	}
	s.DNS.Clear()
	s.TLS.Clear()
	s.CloseConnections()
}

// CloseConnections closes the idle and preconnected connections of every
// partition of the loaders using this state and drops their pools (a
// profile closing); the caches are kept.
func (s *NetworkState) CloseConnections() {
	if s == nil {
		return
	}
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
	addrs   []netip.Addr
	err     error
	expires time.Time
}

type dnsCall struct {
	done  chan struct{}
	addrs []netip.Addr
	err   error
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
				return nil, e.err
			}
			return append([]netip.Addr(nil), e.addrs...), nil
		}
		delete(c.m, k)
	}
	call := c.inflight[k]
	if call == nil {
		call = &dnsCall{done: make(chan struct{})}
		c.inflight[k] = call
		gen := c.gen
		go func() {
			// detached from the first caller: its cancellation must not
			// fail the others waiting on the same query
			lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dnsLookupLimit)
			defer cancel()
			addrs, err := c.resolve(lctx, host, resolve)
			c.mu.Lock()
			delete(c.inflight, k)
			if gen == c.gen {
				c.store(k, addrs, err)
			}
			c.mu.Unlock()
			call.addrs, call.err = addrs, err
			close(call.done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-call.done:
		if call.err != nil {
			return nil, call.err
		}
		return append([]netip.Addr(nil), call.addrs...), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// resolve runs one bounded query.
func (c *DNSCache) resolve(ctx context.Context, host string, resolve func(context.Context, string) ([]netip.Addr, error)) ([]netip.Addr, error) {
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.sem }()
	c.lookups.Add(1)
	addrs, err := resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, min(len(addrs), dnsMaxAddrs))
	for _, a := range addrs {
		if len(out) == dnsMaxAddrs {
			break
		}
		if a.IsValid() {
			out = append(out, a.Unmap())
		}
	}
	if len(out) == 0 {
		return nil, &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
	}
	return out, nil
}

// store caches a result (c.mu held): answers for dnsTTL, "not found" for
// dnsNegativeTTL, other failures (timeouts, cancellation) not at all.
func (c *DNSCache) store(k dnsKey, addrs []netip.Addr, err error) {
	ttl := dnsTTL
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
	c.m[k] = &dnsEntry{addrs: addrs, err: err, expires: c.now().Add(ttl)}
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
// entries; we key by the same partition and the server name (Go's
// session key), without the IP and privacy mode: our connection pool is
// shared by credentialed and uncredentialed requests anyway.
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
	return (*p.c.cur.Load()).Get(p.prefix + key)
}

func (p partSessions) Put(key string, cs *tls.ClientSessionState) {
	(*p.c.cur.Load()).Put(p.prefix+key, cs)
}
