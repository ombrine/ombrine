package mdns

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"sync"
	"time"

	"browser/rtc"
)

// ErrNotResolved: no usable answer arrived before the timeout (or every
// answer was refused by the address policy).
var ErrNotResolved = errors.New("mdns: name not resolved")

// Limits bounds the responder and resolver.
type Limits struct {
	MaxNamesPerProcess int           // 256 registered names
	MaxResolutions     int           // 8 concurrent per caller (Resolver; rtc/ice may bound itself)
	ResolveTimeout     time.Duration // 3 s (Chromium's MDnsTransaction::kTransactionTimeout)

	// Additions (zero = default).
	MaxPendingQueries int // 64 distinct names being queried at once, process-wide
	MaxCacheEntries   int // 256 cached peer names
}

// LimitsFrom derives the mDNS limits from the shared caps.
func LimitsFrom(l rtc.Limits) Limits {
	l = l.WithDefaults()
	return Limits{MaxNamesPerProcess: l.MaxMDNSNamesPerProcess, MaxResolutions: l.MaxMDNSResolutionsPerPC, ResolveTimeout: l.MDNSResolveTimeout}.withDefaults()
}

func (l Limits) withDefaults() Limits {
	d := rtc.DefaultLimits()
	if l.MaxNamesPerProcess <= 0 {
		l.MaxNamesPerProcess = d.MaxMDNSNamesPerProcess
	}
	if l.MaxResolutions <= 0 {
		l.MaxResolutions = d.MaxMDNSResolutionsPerPC
	}
	if l.ResolveTimeout <= 0 {
		l.ResolveTimeout = d.MDNSResolveTimeout
	}
	if l.MaxPendingQueries <= 0 {
		l.MaxPendingQueries = 64
	}
	if l.MaxCacheEntries <= 0 {
		l.MaxCacheEntries = 256
	}
	return l
}

// MulticastNet is the optional extension of rtc.Net that mDNS needs: rtc.Net
// has no multicast. Open type-asserts its rtc.Net to MulticastNet.
// SystemMulticast is the stdlib + x/net implementation; a policy-checking
// rtc.Net (rtc/pc netreal.go) can embed or wrap it.
type MulticastNet interface {
	// ListenMulticast opens a socket bound to the group's port (5353),
	// shared with other mDNS responders on the host where the OS allows
	// it, and joins group on each named interface (names from
	// rtc.Net.Interfaces). It fails only if the socket cannot be opened or
	// no interface could join. Closing the conn leaves the group.
	ListenMulticast(group netip.AddrPort, ifaces []string) (MulticastConn, error)
}

// RecvInfo describes one received datagram.
type RecvInfo struct {
	From     netip.AddrPort
	HopLimit int        // received IPv4 TTL or IPv6 hop limit; -1 if unknown
	Dst      netip.Addr // destination address of the IP header; invalid if unknown
	IfIndex  int        // receiving interface index; 0 if unknown
}

// MulticastConn is a joined mDNS socket. Implementations must be
// goroutine-safe (one reader, writers under the responder's lock).
type MulticastConn interface {
	// ReadFrom blocks until a datagram arrives or the conn is closed (then
	// it returns an error). A datagram longer than p is truncated and
	// reported with n == len(p); the responder drops such datagrams.
	ReadFrom(p []byte) (n int, info RecvInfo, err error)
	// WriteTo sends p to the group or to a unicast address. For the group,
	// ifIndex selects the outgoing interface and 0 sends one copy on every
	// joined interface. It must not block for long; a full send buffer
	// drops the datagram.
	WriteTo(p []byte, to netip.AddrPort, ifIndex int) error
	Close() error
}

// Config is Open with injectable dependencies (tests, fuzzing).
type Config struct {
	Net       rtc.Net // must implement MulticastNet
	Limits    Limits
	Clock     rtc.Clock     // nil = rtc.SystemClock
	Scheduler rtc.Scheduler // nil = rtc.SystemScheduler
	Rand      io.Reader     // name generation; nil = crypto/rand
}

// Conn is the process-wide mDNS responder and resolver. Sockets are opened
// (the groups joined) only while a name is registered, a resolution is
// pending or a scheduled response is still queued; then one reader
// goroutine per address family runs.
type Conn struct {
	mn    MulticastNet
	net   rtc.Net
	lim   Limits
	clock rtc.Clock
	sched rtc.Scheduler
	rand  io.Reader

	wg sync.WaitGroup // reader goroutines

	mu       sync.Mutex
	closed   bool
	active   bool
	socks    []*sock
	onLink   []netip.Prefix
	failedAt time.Time // last activation failure (retries throttled)
	names    map[string]*record
	pending  map[string]*query
	cache    map[string]*cacheEntry
}

// Open starts the responder on n (one per process). n must implement
// MulticastNet, else the error wraps rtc.ErrUnsupported. No socket is
// opened until the first Register or Resolve.
func Open(n rtc.Net, l Limits) (*Conn, error) {
	return OpenConfig(Config{Net: n, Limits: l})
}

// OpenConfig is Open with injectable clock, scheduler and randomness.
func OpenConfig(cfg Config) (*Conn, error) {
	if cfg.Net == nil {
		return nil, fmt.Errorf("mdns: nil rtc.Net: %w", rtc.ErrUnsupported)
	}
	mn, ok := cfg.Net.(MulticastNet)
	if !ok {
		return nil, fmt.Errorf("mdns: rtc.Net has no multicast (MulticastNet): %w", rtc.ErrUnsupported)
	}
	c := &Conn{
		mn: mn, net: cfg.Net, lim: cfg.Limits.withDefaults(),
		clock: cfg.Clock, sched: cfg.Scheduler, rand: cfg.Rand,
		names:   make(map[string]*record),
		pending: make(map[string]*query),
		cache:   make(map[string]*cacheEntry),
	}
	if c.clock == nil {
		c.clock = rtc.SystemClock
	}
	if c.sched == nil {
		c.sched = rtc.SystemScheduler
	}
	if c.rand == nil {
		c.rand = rand.Reader
	}
	return c, nil
}

// Register publishes addr under a fresh "<uuidv4>.local" name until release
// is called (release is idempotent and sends a goodbye). It fails safe:
// name is "" (and release a no-op) when the per-process cap is reached, the
// Conn is closed, addr is unusable or no multicast socket could be opened;
// the caller then publishes no host candidate for addr.
func (c *Conn) Register(addr netip.Addr) (name string, release func()) {
	noop := func() {}
	if c == nil || !addr.IsValid() {
		return "", noop
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsUnspecified() || addr.IsMulticast() {
		return "", noop
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || len(c.names) >= c.lim.MaxNamesPerProcess {
		return "", noop
	}
	if !c.activateLocked() {
		return "", noop
	}
	name, ok := c.newNameLocked()
	if !ok {
		c.maybeDeactivateLocked()
		return "", noop
	}
	r := &record{name: name, addr: addr}
	c.names[name] = r
	c.announceLocked(r)
	var once sync.Once
	return name, func() { once.Do(func() { c.release(r) }) }
}

// Resolve looks up a UUID-shaped .local name (anything else is refused
// with rtc.ErrPolicy and never sent). It returns the peer's address,
// preferring IPv6 over IPv4 like libwebrtc. Loopback, unspecified,
// multicast, broadcast, IPv6 link-local and cloud metadata answers are
// refused. Concurrent lookups of one name share one query.
func (c *Conn) Resolve(ctx context.Context, name string) (netip.Addr, error) {
	key, ok := canonicalName(name)
	if !ok {
		return netip.Addr{}, fmt.Errorf("mdns: not a UUID-shaped .local name: %w", rtc.ErrPolicy)
	}
	if c == nil {
		return netip.Addr{}, fmt.Errorf("mdns: nil Conn: %w", rtc.ErrClosed)
	}
	q, addr, err := c.startQuery(key)
	if q == nil {
		return addr, err
	}
	select {
	case <-q.done:
		return q.result()
	case <-ctx.Done():
		c.leaveQuery(q)
		select {
		case <-q.done: // finished meanwhile (or canceled by us)
			if q.err != errCanceled {
				return q.result()
			}
		default:
		}
		return netip.Addr{}, ctx.Err()
	}
}

// Close stops the responder: goodbyes for every registered name are sent
// at once, sockets are closed, pending resolutions fail with rtc.ErrClosed
// and Register returns "" from then on. Close waits for the reader
// goroutines.
func (c *Conn) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	if len(c.names) > 0 && c.active {
		recs := make([]*record, 0, len(c.names))
		for _, r := range c.names {
			recs = append(recs, r)
		}
		for _, pkt := range goodbyePackets(recs) {
			for _, s := range c.socks {
				s.write(pkt, 0)
			}
		}
	}
	clear(c.names)
	for _, q := range c.pending {
		c.finishLocked(q, fmt.Errorf("mdns: %w", rtc.ErrClosed))
	}
	c.deactivateLocked()
	clear(c.cache)
	c.mu.Unlock()
	c.wg.Wait()
	return nil
}

// Resolver bounds concurrent resolutions to Limits.MaxResolutions (one
// Resolver per peer connection). Over the cap Resolve fails at once with
// rtc.ErrBudget.
type Resolver struct {
	c   *Conn
	sem chan struct{}
}

// NewResolver returns a per-caller resolver on c.
func (c *Conn) NewResolver() *Resolver {
	n := 8
	if c != nil {
		n = c.lim.MaxResolutions
	}
	return &Resolver{c: c, sem: make(chan struct{}, n)}
}

// Resolve is Conn.Resolve under the per-caller cap.
func (r *Resolver) Resolve(ctx context.Context, name string) (netip.Addr, error) {
	if _, ok := canonicalName(name); !ok {
		return netip.Addr{}, fmt.Errorf("mdns: not a UUID-shaped .local name: %w", rtc.ErrPolicy)
	}
	select {
	case r.sem <- struct{}{}:
	default:
		return netip.Addr{}, fmt.Errorf("mdns: too many concurrent resolutions: %w", rtc.ErrBudget)
	}
	defer func() { <-r.sem }()
	return r.c.Resolve(ctx, name)
}
