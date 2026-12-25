package mdns

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"browser/rtc"
)

// Chromium constants (services/network/mdns_responder.cc).
const (
	minIntervalSameRecord = time.Second      // per-record rate limit (RFC 6762 section 6)
	minIntervalResponses  = time.Second      // per-response rate limit (announcements, goodbyes)
	maxScheduledDelay     = 10 * time.Second // a response delayed more is dropped
	sendQueueCap          = 100              // queued responses per socket
	numAnnouncements      = 2                // RFC 6762 section 8.3
	activationRetry       = time.Second      // throttle after a failed socket open
	maxReadErrors         = 1000             // consecutive read errors before a reader gives up
)

// record is one registered name.
type record struct {
	name string
	addr netip.Addr
}

// famState is what is known about one address family of a peer name.
type famState struct {
	addr netip.Addr // valid: resolved
	neg  bool       // NSEC says absent
	exp  time.Time
}

func (f famState) known(now time.Time) bool {
	return (f.addr.IsValid() || f.neg) && now.Before(f.exp)
}

type cacheEntry struct{ v4, v6 famState }

// query is one in-flight resolution, shared by concurrent Resolve calls.
type query struct {
	name    string
	v4, v6  famState
	waiters int
	done    chan struct{}
	err     error
	stop    func() bool
}

func (q *query) result() (netip.Addr, error) {
	if q.err != nil {
		return netip.Addr{}, q.err
	}
	// libwebrtc: GetResolvedAddress(AF_INET6) first, then AF_INET.
	if q.v6.addr.IsValid() {
		return q.v6.addr, nil
	}
	if q.v4.addr.IsValid() {
		return q.v4.addr, nil
	}
	return netip.Addr{}, ErrNotResolved
}

// response classes (Chromium MdnsResponseSendOption::ResponseClass).
type respClass int

const (
	perResponse respClass = iota // announcements and goodbyes
	perRecord                    // resolutions and negative responses
)

type outPkt struct {
	at      time.Time
	b       []byte
	ifIndex int
	name    string // per-record responses: for queued-duplicate suppression
	owner   string // announcements: dropped if the name is released first
}

// sock is one joined socket (one per address family) with Chromium's
// per-interface response scheduler.
type sock struct {
	conn     MulticastConn
	group    netip.AddrPort
	closed   bool
	nextResp time.Time            // per-response scheduler
	nextName map[string]time.Time // per-record scheduler
	queue    []outPkt             // sorted by at
	timerAt  time.Time
	stop     func() bool
}

func (s *sock) write(b []byte, ifIndex int) {
	if !s.closed {
		_ = s.conn.WriteTo(b, s.group, ifIndex)
	}
}

// activateLocked opens the sockets if needed. It returns false when none
// could be opened.
func (c *Conn) activateLocked() bool {
	if c.active {
		return true
	}
	now := c.clock.Now()
	if !c.failedAt.IsZero() && now.Sub(c.failedAt) < activationRetry {
		return false
	}
	ifs, err := c.net.Interfaces()
	if err != nil {
		c.failedAt = now
		return false
	}
	var names4, names6 []string
	var onLink []netip.Prefix
	for _, ifc := range ifs {
		var has4, has6 bool
		for _, p := range ifc.Addrs {
			if !p.IsValid() {
				continue
			}
			onLink = append(onLink, p.Masked())
			if p.Addr().Unmap().Is4() {
				has4 = true
			} else {
				has6 = true
			}
		}
		if has4 {
			names4 = append(names4, ifc.Name)
		}
		if has6 {
			names6 = append(names6, ifc.Name)
		}
	}
	var socks []*sock
	for _, g := range []struct {
		group netip.AddrPort
		names []string
	}{{group4, names4}, {group6, names6}} {
		if len(g.names) == 0 {
			continue
		}
		mc, err := c.mn.ListenMulticast(g.group, g.names)
		if err != nil || mc == nil {
			continue
		}
		socks = append(socks, &sock{conn: mc, group: g.group, nextName: make(map[string]time.Time)})
	}
	if len(socks) == 0 {
		c.failedAt = now
		return false
	}
	c.failedAt = time.Time{}
	c.active = true
	c.socks = socks
	c.onLink = onLink
	for _, s := range socks {
		s.nextResp = now
		c.wg.Add(1)
		go c.readLoop(s)
	}
	return true
}

// deactivateLocked closes the sockets (leaving the groups). The peer cache
// survives (entries expire after at most 120 s; goodbyes sent while we are
// not joined are missed, a stale address only costs a failed ICE check).
func (c *Conn) deactivateLocked() {
	for _, s := range c.socks {
		s.closed = true
		if s.stop != nil {
			s.stop()
		}
		s.queue = nil
		_ = s.conn.Close()
	}
	c.socks = nil
	c.onLink = nil
	c.active = false
}

// maybeDeactivateLocked leaves the groups when nothing needs them.
func (c *Conn) maybeDeactivateLocked() {
	if !c.active || len(c.names) > 0 || len(c.pending) > 0 {
		return
	}
	for _, s := range c.socks {
		if len(s.queue) > 0 {
			return
		}
	}
	c.deactivateLocked()
}

func (c *Conn) newNameLocked() (string, bool) {
	for range 4 {
		name, ok := newUUIDName(c.rand)
		if !ok {
			return "", false
		}
		if _, dup := c.names[name]; !dup {
			return name, true
		}
	}
	return "", false
}

// announceLocked schedules Chromium's two announcements of a new name on
// every socket (paced one second apart by the per-response scheduler).
func (c *Conn) announceLocked(r *record) {
	pkt := resolutionPacket([]*record{r}, recordTTL)
	for _, s := range c.socks {
		for range numAnnouncements {
			if !c.scheduleLocked(s, outPkt{b: pkt, owner: r.name}, perResponse) {
				break
			}
		}
	}
}

func (c *Conn) release(r *record) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.names[r.name] != r {
		return // closed meanwhile
	}
	delete(c.names, r.name)
	pkt := resolutionPacket([]*record{r}, 0)
	for _, s := range c.socks {
		// Drop queued answers and announcements, then say goodbye.
		q := s.queue[:0]
		for _, p := range s.queue {
			if p.name != r.name && p.owner != r.name {
				q = append(q, p)
			}
		}
		clear(s.queue[len(q):])
		s.queue = q
		delete(s.nextName, r.name)
		c.scheduleLocked(s, outPkt{b: pkt}, perResponse)
	}
	c.maybeDeactivateLocked()
}

// scheduleLocked is Chromium's ResponseScheduler::ScheduleNextSend.
func (c *Conn) scheduleLocked(s *sock, p outPkt, class respClass) bool {
	if s.closed || len(s.queue) >= sendQueueCap {
		return false
	}
	now := c.clock.Now()
	switch class {
	case perResponse:
		delay := max(s.nextResp.Sub(now), 0)
		if delay > maxScheduledDelay {
			return false
		}
		s.nextResp = now.Add(delay + minIntervalResponses)
		p.at = now.Add(delay)
	case perRecord:
		// Chromium TODO 2: one queued response per name is enough (both
		// the positive and the negative response carry the address and the
		// NSEC record).
		for _, q := range s.queue {
			if q.name == p.name && (q.ifIndex == p.ifIndex || q.ifIndex == 0) {
				return true
			}
		}
		at := now
		if t, ok := s.nextName[p.name]; ok && t.After(at) {
			at = t
		}
		if at.Sub(now) > maxScheduledDelay {
			return false
		}
		s.nextName[p.name] = at.Add(minIntervalSameRecord)
		p.at = at
	}
	i := sort.Search(len(s.queue), func(i int) bool { return s.queue[i].at.After(p.at) })
	s.queue = append(s.queue, outPkt{})
	copy(s.queue[i+1:], s.queue[i:])
	s.queue[i] = p
	c.dispatchLocked(s)
	return true
}

// dispatchLocked sends due packets and arms the timer for the next one.
func (c *Conn) dispatchLocked(s *sock) {
	now := c.clock.Now()
	n := 0
	for n < len(s.queue) && !s.queue[n].at.After(now) {
		s.write(s.queue[n].b, s.queue[n].ifIndex)
		n++
	}
	if n > 0 {
		copy(s.queue, s.queue[n:])
		clear(s.queue[len(s.queue)-n:])
		s.queue = s.queue[:len(s.queue)-n]
	}
	if len(s.queue) == 0 || s.closed {
		return
	}
	at := s.queue[0].at
	if s.stop != nil && s.timerAt.Equal(at) {
		return
	}
	if s.stop != nil {
		s.stop()
	}
	s.timerAt = at
	s.stop = c.sched.AfterFunc(at.Sub(now), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if s.closed || !s.timerAt.Equal(at) {
			return
		}
		s.stop = nil
		c.dispatchLocked(s)
		c.maybeDeactivateLocked()
	})
}

func isClosedErr(err error) bool {
	return errors.Is(err, rtc.ErrClosed) || errors.Is(err, net.ErrClosed)
}

func (c *Conn) readLoop(s *sock) {
	defer c.wg.Done()
	buf := make([]byte, maxPacket+1)
	var p dnsmessage.Parser
	var m message
	errs := 0
	for {
		n, info, err := s.conn.ReadFrom(buf)
		if err != nil {
			c.mu.Lock()
			closed := s.closed
			c.mu.Unlock()
			if closed || isClosedErr(err) {
				return
			}
			// Transient errors (e.g. ICMP-induced resets on Windows).
			if errs++; errs > maxReadErrors {
				return
			}
			continue
		}
		errs = 0
		if n <= 0 || n >= len(buf) {
			continue // empty or truncated
		}
		c.mu.Lock()
		if !s.closed {
			c.handleLocked(s, &p, &m, buf[:n], info)
		}
		c.mu.Unlock()
	}
}

// acceptLocked is the local-link check (RFC 6762 section 11). A datagram
// is accepted when its TTL / hop limit is 255 (nothing routed arrives with
// 255), or when it was addressed to the mDNS group (224.0.0.251 and ff02::fb
// are link-local and never forwarded). The second rule is needed because
// Chromium sends mDNS with multicast TTL 1 (UDPSocketPosix default; its
// mDNS sockets never raise it), so a 255-only rule cannot resolve Chromium
// peers. A datagram with a known TTL other than 255 sent to a unicast
// address (possibly routed) is dropped. Where the platform reports neither
// (Windows), only the source check applies. In every case the source must
// be link-local, private or inside a prefix of one of our interfaces.
func (c *Conn) acceptLocked(info RecvInfo) bool {
	toGroup := info.Dst == group4.Addr() || info.Dst.WithZone("") == group6.Addr()
	unknown := info.HopLimit < 0 && !info.Dst.IsValid()
	if info.HopLimit != 255 && !toGroup && !unknown {
		return false
	}
	a := info.From.Addr().Unmap()
	if !a.IsValid() || a.IsUnspecified() || a.IsMulticast() || info.From.Port() == 0 {
		return false
	}
	if a.IsLinkLocalUnicast() || a.IsPrivate() {
		return true
	}
	a = a.WithZone("")
	for _, p := range c.onLink {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// handleLocked processes one datagram received on s.
func (c *Conn) handleLocked(s *sock, p *dnsmessage.Parser, m *message, b []byte, info RecvInfo) {
	if !c.acceptLocked(info) {
		return
	}
	if !parseMessage(p, b, m) {
		return
	}
	if !m.response {
		c.answerLocked(s, m, info)
		return
	}
	// RFC 6762 section 6 and 11: responses come from port 5353.
	if info.From.Port() != 5353 {
		return
	}
	c.learnLocked(m)
}

// answerLocked is Chromium's MdnsResponder::OnMdnsQueryReceived, answering
// every question about a name we registered (Chromium: exactly one
// question of class IN, so it ignores QU questions; we answer them, by
// multicast like every response).
func (c *Conn) answerLocked(s *sock, m *message, info RecvInfo) {
	for i, q := range m.questions {
		r := c.names[q.name]
		if r == nil {
			continue
		}
		dup := false
		for _, prev := range m.questions[:i] {
			if prev.name == q.name {
				dup = true
			}
		}
		if dup {
			continue
		}
		// One response per name: positive if any question about it matches
		// the address family (A, AAAA, ANY), else negative (NSEC).
		positive := false
		for _, q2 := range m.questions[i:] {
			if q2.name == q.name && compatible(q2.qtype, r.addr) {
				positive = true
			}
		}
		var pkt []byte
		if positive {
			pkt = resolutionPacket([]*record{r}, recordTTL)
		} else {
			pkt = negativePacket(r)
		}
		c.scheduleLocked(s, outPkt{b: pkt, ifIndex: info.IfIndex, name: r.name}, perRecord)
	}
}

func compatible(qtype uint16, a netip.Addr) bool {
	switch qtype {
	case typeA:
		return a.Is4()
	case typeAAAA:
		return a.Is6()
	case typeANY:
		return true
	}
	return false
}

// usableAddr refuses answers that must never become ICE candidates.
func usableAddr(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" || a.Is4In6() {
		return false
	}
	if a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || a.IsInterfaceLocalMulticast() {
		return false
	}
	if a.Is6() && a.IsLinkLocalUnicast() {
		return false // unusable without a zone
	}
	switch a {
	case broadcast4, metadata4, metadata6:
		return false
	}
	return true
}

var (
	broadcast4 = netip.AddrFrom4([4]byte{255, 255, 255, 255})
	metadata4  = netip.AddrFrom4([4]byte{169, 254, 169, 254}) // cloud metadata
	metadata6  = netip.MustParseAddr("fd00:ec2::254")         // AWS IPv6 metadata
)

// learnLocked applies the records of a response to the cache and pending
// queries.
func (c *Conn) learnLocked(m *message) {
	now := c.clock.Now()
	var touched []*query
	for i := range m.answers {
		a := &m.answers[i]
		if c.names[a.name] != nil {
			continue // our own name (multicast loopback); conflicts are not acted on
		}
		e := c.cache[a.name]
		q := c.pending[a.name]
		// Validate record payload before allocating/evicting cache entries so
		// invalid or unsolicited LAN responses cannot thrash legitimate entries.
		switch a.rtype {
		case typeA, typeAAAA:
			if a.ttl > 0 && (!usableAddr(a.addr) || a.addr.Is4() != (a.rtype == typeA)) {
				continue
			}
		case typeNSEC:
			if a.ttl == 0 {
				continue
			}
		default:
			continue
		}
		if e == nil {
			if a.ttl == 0 || q == nil {
				continue
			}
			e = c.newCacheEntryLocked(a.name, now)
		}
		ttl := time.Duration(min(a.ttl, recordTTL)) * time.Second
		exp := now.Add(ttl)
		switch a.rtype {
		case typeA, typeAAAA:
			f := &e.v4
			if a.rtype == typeAAAA {
				f = &e.v6
			}
			if a.ttl == 0 { // goodbye
				*f = famState{}
				continue
			}
			*f = famState{addr: a.addr, exp: exp}
		case typeNSEC:
			if !a.has4 && !(e.v4.addr.IsValid() && now.Before(e.v4.exp)) {
				e.v4 = famState{neg: true, exp: exp}
			}
			if !a.has6 && !(e.v6.addr.IsValid() && now.Before(e.v6.exp)) {
				e.v6 = famState{neg: true, exp: exp}
			}
		}
		if q != nil {
			// Copy now: a later record of this packet may evict e.
			if !q.v4.known(now) && e.v4.known(now) {
				q.v4 = e.v4
			}
			if !q.v6.known(now) && e.v6.known(now) {
				q.v6 = e.v6
			}
			touched = append(touched, q)
		}
	}
	for _, q := range touched {
		if q.v4.known(now) && q.v6.known(now) {
			c.finishLocked(q, nil)
		}
	}
	c.maybeDeactivateLocked()
}

// newCacheEntryLocked adds an entry, evicting the one closest to expiry
// when the cache is full.
func (c *Conn) newCacheEntryLocked(name string, now time.Time) *cacheEntry {
	if len(c.cache) >= c.lim.MaxCacheEntries {
		var victim string
		var vexp time.Time
		for k, e := range c.cache {
			exp := e.v4.exp
			if e.v6.exp.After(exp) {
				exp = e.v6.exp
			}
			if victim == "" || exp.Before(vexp) {
				victim, vexp = k, exp
			}
		}
		delete(c.cache, victim)
	}
	e := &cacheEntry{}
	c.cache[name] = e
	return e
}

// startQuery returns the result at once (q == nil) or the query to wait
// on, with the caller counted as a waiter.
func (c *Conn) startQuery(name string) (*query, netip.Addr, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, netip.Addr{}, fmt.Errorf("mdns: %w", rtc.ErrClosed)
	}
	if r := c.names[name]; r != nil {
		return nil, r.addr, nil // one of our own names
	}
	if q := c.pending[name]; q != nil {
		q.waiters++
		return q, netip.Addr{}, nil
	}
	now := c.clock.Now()
	q := &query{name: name, done: make(chan struct{}), waiters: 1}
	if e := c.cache[name]; e != nil {
		if e.v4.known(now) {
			q.v4 = e.v4
		}
		if e.v6.known(now) {
			q.v6 = e.v6
		}
		if q.v4.known(now) && q.v6.known(now) {
			a, err := q.result()
			return nil, a, err
		}
	}
	if len(c.pending) >= c.lim.MaxPendingQueries {
		return nil, netip.Addr{}, fmt.Errorf("mdns: too many pending resolutions: %w", rtc.ErrBudget)
	}
	if !c.activateLocked() {
		return nil, netip.Addr{}, fmt.Errorf("mdns: no multicast socket: %w", rtc.ErrUnsupported)
	}
	c.pending[name] = q
	// Chromium's HostResolverMdnsTask: one transaction per type (A and
	// AAAA), each a single QM query sent on every socket, no retransmission.
	for _, s := range c.socks {
		if !q.v4.known(now) {
			s.write(queryPacket(name, typeA), 0)
		}
		if !q.v6.known(now) {
			s.write(queryPacket(name, typeAAAA), 0)
		}
	}
	q.stop = c.sched.AfterFunc(c.lim.ResolveTimeout, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.pending[name] == q {
			c.finishLocked(q, nil) // partial results, like Chromium
			c.maybeDeactivateLocked()
		}
	})
	return q, netip.Addr{}, nil
}

// finishLocked completes q; err nil means "whatever was learned".
func (c *Conn) finishLocked(q *query, err error) {
	select {
	case <-q.done:
		return
	default:
	}
	q.err = err
	if q.stop != nil {
		q.stop()
	}
	if c.pending[q.name] == q {
		delete(c.pending, q.name)
	}
	close(q.done)
}

// leaveQuery detaches a waiter whose context ended; the last one cancels
// the query.
func (c *Conn) leaveQuery(q *query) {
	c.mu.Lock()
	defer c.mu.Unlock()
	q.waiters--
	if q.waiters <= 0 {
		c.finishLocked(q, errCanceled)
		c.maybeDeactivateLocked()
	}
}

var errCanceled = errors.New("mdns: resolution canceled")
