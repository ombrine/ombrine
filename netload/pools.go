package netload

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Partitioned connection pools (network state partitioning).
//
// Like Chromium with network state partitioning, every connection (idle
// or in use, HTTP/1.1 or an HTTP/2 session), DNS answer and TLS session
// belongs to one network partition: the top-level site, plus a
// cross-site bit for requests of (or from) frames of another site
// (netPartition, Chromium's NetworkAnonymizationKey). A connection made
// for amazon.fr's page to m.media-amazon.com is never used by a page of
// another site, so a server cannot link a visitor's visits to two sites
// through a shared connection, TLS session or DNS timing. Within a
// partition, credentialed and uncredentialed requests (crossorigin
// anonymous fetches, CORS without credentials) use separate pools too,
// as Chromium's privacy mode does, and the network class (localnet.go)
// stays part of the key.
//
// Each pool is an http.Transport with its own guardDialer; the dialer
// knows its partition, so a dial (and the DNS and TLS caches it uses)
// can never be handed to a request of another partition. Pools are kept
// in an LRU (maxPools; unused ones retired after poolIdle): a retired
// pool's idle connections are closed, and the connections it still has
// in use close when idle (IdleConnTimeout). Connections are capped per
// host in each pool (maxConnsPerGroup, Chromium's 6 per group: a page
// holding 6 hanging requests to an HTTP/1.1 host stalls its own further
// requests there, as in Chromium), per host over all pools
// (maxConnsPerHostAll) and in total (maxConnsTotal, as Chromium's 256
// per socket pool); at a cap, idle connections of retired and least
// recently used pools are closed first, then the dial waits. The caps
// over all pools are shared state: one top-level page reaches at most
// a few pools per host (credentialed or not, cross-site frames, the
// network classes), far below maxConnsPerHostAll, so it cannot exhaust
// it alone; the total cap is Chromium's known socket-pool limit.
// Opaque top-level sites (partition "") get pools that keep no
// connections (Chromium gives them a transient key). Each Loader has its
// own pools, so private profiles (their own loaders) never share one.

const (
	maxPools           = 48
	maxRetiredPools    = 64
	poolIdle           = 5 * time.Minute
	maxConnsPerGroup   = 6
	maxConnsPerHostAll = 64
	maxConnsTotal      = 256
)

// poolKey identifies a connection pool.
type poolKey struct {
	part  string // network partition (netPartition); "": opaque, no reuse
	class netClass
	anon  bool      // uncredentialed requests (Chromium's privacy mode)
	h2    h2Profile // HTTP/2 connection shape (h2shape.go)
	ua    string    // UA identity partition ("" for default UA)
}

// poolIdentity returns a compact key separating connection pools and TLS
// sessions across distinct UA identities ("" for the default UA).
func poolIdentity(p *UAProfile) string {
	if p == nil || p.UA == "" || p.UA == DefaultUserAgent {
		return ""
	}
	if p.Exact {
		return p.Identity.String()
	}
	sum := sha256.Sum256([]byte(p.UA))
	return hex.EncodeToString(sum[:8])
}

type connPool struct {
	key    poolKey
	client *http.Client
	tr     *http.Transport
	dialer *guardDialer
	used   time.Time
}

type retiredPool struct {
	tr *http.Transport
	at time.Time
}

// poolSet holds a loader's connection pools.
//
// Generation stamps: clear bumps gen (under mu) before anything is
// closed, and NetworkState bumps its connGen on every change of trust,
// resolver or clearing. A pool's dialer remembers both as they were when
// the pool was made: a connection it finishes setting up after either
// changed (a preconnect or a dial under way across SetExtraRoots or
// Clear) is closed and fails with ErrNetworkChanged, its TLS session is
// not stored, and the warm pool never parks or hands it out.
type poolSet struct {
	gen     atomic.Uint64
	mu      sync.Mutex
	m       map[poolKey]*connPool
	retired []retiredPool
	limits  connLimits
	warm    warmPool
	newPool func(k poolKey) *connPool
	// configure, if set, adjusts each new pool (tests)
	configure func(*connPool)
	now       func() time.Time // tests
}

func (ps *poolSet) clock() time.Time {
	if ps.now != nil {
		return ps.now()
	}
	return time.Now()
}

// get returns the pool for k, creating it (and retiring the least
// recently used pools beyond maxPools or unused for poolIdle).
func (ps *poolSet) get(k poolKey) *connPool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	now := ps.clock()
	if p := ps.m[k]; p != nil {
		p.used = now
		return p
	}
	if ps.m == nil {
		ps.m = map[poolKey]*connPool{}
	}
	for pk, p := range ps.m {
		if now.Sub(p.used) > poolIdle {
			delete(ps.m, pk)
			ps.retireLocked(p.tr, now)
		}
	}
	for len(ps.m) >= maxPools {
		var oldest *connPool
		for _, p := range ps.m {
			if oldest == nil || p.used.Before(oldest.used) {
				oldest = p
			}
		}
		delete(ps.m, oldest.key)
		ps.retireLocked(oldest.tr, now)
	}
	p := ps.newPool(k)
	if ps.configure != nil {
		ps.configure(p)
	}
	p.used = now
	ps.m[k] = p
	return p
}

// retireLocked closes tr's idle connections and keeps it in the retired
// list (bounded) until its connections still in use went idle and timed
// out, so that connection pressure can close them earlier.
func (ps *poolSet) retireLocked(tr *http.Transport, now time.Time) {
	tr.CloseIdleConnections()
	keep := ps.retired[:0]
	for _, r := range ps.retired {
		if now.Sub(r.at) < idleConnTimeout+time.Minute {
			keep = append(keep, r)
		}
	}
	ps.retired = keep
	if len(ps.retired) >= maxRetiredPools {
		ps.retired[0].tr.CloseIdleConnections()
		ps.retired = append(ps.retired[:0], ps.retired[1:]...)
	}
	ps.retired = append(ps.retired, retiredPool{tr, now})
}

// relieve closes idle connections to make room under the connection
// caps: those of retired pools, then of the least recently used pool.
func (ps *poolSet) relieve() {
	ps.mu.Lock()
	var trs []*http.Transport
	for _, r := range ps.retired {
		trs = append(trs, r.tr)
	}
	var oldest *connPool
	for _, p := range ps.m {
		if oldest == nil || p.used.Before(oldest.used) {
			oldest = p
		}
	}
	if oldest != nil {
		trs = append(trs, oldest.tr)
	}
	ps.mu.Unlock()
	for _, t := range trs {
		t.CloseIdleConnections()
	}
}

// clear retires every pool (clearing site data): no connection made
// before is used again; the ones in use finish their requests.
func (ps *poolSet) clear() {
	ps.mu.Lock()
	ps.gen.Add(1)
	now := ps.clock()
	for k, p := range ps.m {
		delete(ps.m, k)
		ps.retireLocked(p.tr, now)
	}
	for _, r := range ps.retired {
		r.tr.CloseIdleConnections()
	}
	ps.mu.Unlock()
	ps.warm.closeAll()
}

// len returns the number of live pools (tests).
func (ps *poolSet) len() int {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return len(ps.m)
}

// connLimits caps the connections of a loader per host (over all pools)
// and in total.
type connLimits struct {
	mu      sync.Mutex
	total   int
	host    map[string]int
	changed chan struct{} // closed and replaced when a slot frees
	relieve func()
	// caps (tests lower them); 0: the defaults
	maxTotal, maxHost int
}

// acquire takes a connection slot for host, waiting (until ctx ends)
// while a cap is reached; release returns it (idempotent).
func (cl *connLimits) acquire(ctx context.Context, host string) (release func(), err error) {
	host = strings.ToLower(host)
	maxTotal, maxHost := maxConnsTotal, maxConnsPerHostAll
	if cl.maxTotal > 0 {
		maxTotal = cl.maxTotal
	}
	if cl.maxHost > 0 {
		maxHost = cl.maxHost
	}
	relieved := false
	for {
		cl.mu.Lock()
		if cl.total < maxTotal && cl.host[host] < maxHost {
			cl.total++
			if cl.host == nil {
				cl.host = map[string]int{}
			}
			cl.host[host]++
			cl.mu.Unlock()
			var once sync.Once
			return func() { once.Do(func() { cl.release(host) }) }, nil
		}
		if cl.changed == nil {
			cl.changed = make(chan struct{})
		}
		ch := cl.changed
		cl.mu.Unlock()
		if !relieved && cl.relieve != nil {
			relieved = true
			cl.relieve()
			continue
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (cl *connLimits) release(host string) {
	cl.mu.Lock()
	cl.total--
	if cl.host[host]--; cl.host[host] <= 0 {
		delete(cl.host, host)
	}
	if cl.changed != nil {
		close(cl.changed)
		cl.changed = nil
	}
	cl.mu.Unlock()
}

// counts returns the connections held in total and for host (tests).
func (cl *connLimits) counts(host string) (total, forHost int) {
	cl.mu.Lock()
	defer cl.mu.Unlock()
	return cl.total, cl.host[strings.ToLower(host)]
}

// countedConn returns its connection slot when closed.
type countedConn struct {
	net.Conn
	release func()
}

func (c *countedConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

// pool returns the connection pool of a request in partition part and
// network class class, credentialed or not, with the default identity's
// HTTP/2 profile.
func (l *Loader) pool(part string, class netClass, anon bool) *connPool {
	return l.poolFor(part, class, anon, h2ProfileChromium, "")
}

// poolFor is pool for the HTTP/2 profile h2 (h2shape.go) and UA identity ua:
// identities with different connection shapes or User-Agents never share connections.
func (l *Loader) poolFor(part string, class netClass, anon bool, h2 h2Profile, ua string) *connPool {
	return l.pools.get(poolKey{part: part, class: class, anon: anon, h2: h2, ua: ua})
}

// newPool builds the transport and dialer of a pool.
func (l *Loader) newPool(k poolKey) *connPool {
	g := newGuardDialer(k.class, &l.spaces, l.LookupIP)
	g.state = l.Net
	g.key = k
	g.warm = &l.pools.warm
	g.limits = &l.pools.limits
	// generation stamps, taken before the roots are read (called with
	// l.pools.mu held, so gen cannot move under us)
	pgen := l.pools.gen.Load()
	var sgen uint64
	if l.Net != nil {
		sgen = l.Net.connGen.Load()
	}
	g.stale = func() bool {
		return l.pools.gen.Load() != pgen || l.Net != nil && l.Net.connGen.Load() != sgen
	}
	tr := newClassTransport(g)
	if k.h2 == h2ProfileChromium {
		configureChromiumHTTP2(tr)
	}
	if ta := l.Net.anchors(); ta != nil {
		l.Net.useAnchors(tr.TLSClientConfig, ta) // system + added roots (trust.go)
	}
	// Reject in-flight proxied TLS handshakes (where http.Transport runs TLS
	// directly rather than DialTLSContext) if roots or network state changed.
	prevVerify := tr.TLSClientConfig.VerifyConnection
	tr.TLSClientConfig.VerifyConnection = func(cs tls.ConnectionState) error {
		if g.stale != nil && g.stale() {
			return ErrNetworkChanged
		}
		if prevVerify != nil {
			return prevVerify(cs)
		}
		return nil
	}
	tr.MaxConnsPerHost = maxConnsPerGroup
	if k.part == "" {
		tr.DisableKeepAlives = true // opaque top-level site: nothing is reused
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &connPool{key: k, tr: tr, dialer: g, client: &http.Client{Transport: tr, CheckRedirect: noRedirect}}
}
