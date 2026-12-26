package ice

import (
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/rtc"
	"browser/rtc/stun"
	"browser/rtc/turn"
)

// Protocol timers.
const (
	checkRTO          = 250 * time.Millisecond // first retransmission of a check
	checkRTOMax       = 2 * time.Second
	checkTransmits    = 7
	checkFinalWait    = 2 * time.Second
	srflxRTO          = 500 * time.Millisecond
	srflxTransmits    = 4 // 0, 0.5, 1.5, 3.5 s; give up at 5.5 s
	srflxFinalWait    = 2 * time.Second
	nominationWait    = 500 * time.Millisecond // controlling: wait for better pairs after the first success
	consentInterval   = 5 * time.Second        // RFC 7675, randomised 0.8-1.2
	consentFastRetry  = time.Second            // while a response is overdue
	consentExpiry     = 30 * time.Second
	backupConsent     = 15 * time.Second // checks on backup valid pairs
	disconnectTimeout = 5 * time.Second  // nothing received on the selected pair
	failGrace         = 5 * time.Second  // after the last remote candidate, before failing
	turnGatherCap     = 10 * time.Second
	maxLocalAddrs     = 8
	maxTCPDials       = 8
	maxTriggered      = 128
)

type pairState int

const (
	pairFrozen pairState = iota
	pairWaiting
	pairInProgress
	pairSucceeded
	pairFailed
)

func (s pairState) String() string {
	return [...]string{"frozen", "waiting", "in-progress", "succeeded", "failed"}[s]
}

type creds struct{ ufrag, pwd string }

// generation is one ICE session between restarts.
type generation struct {
	n                 int
	local, remote     creds
	remoteLite        bool
	remoteEnd         bool
	localSet          bool // local creds were set for this generation (not inherited)
	remoteRestart     bool // created by SetRemote with new remote creds
	remotes           []*remoteCand
	pairs             []*pair
	lastRemoteAdd     time.Time
	firstSuccess      time.Time
	pendingTriggers   []pendingTrigger // requests that arrived before the remote credentials
	everPaired        bool
	droppedCandidates int
	mdnsPending       int // pending mDNS candidates counted against MaxRemoteCandidates
}

type mdnsPendingCand struct {
	gen  int
	cand Candidate
}

type pendingTrigger struct {
	base     *localCand
	from     netip.AddrPort
	prio     uint32
	useCand  bool
	tcp      *streamConn
	received time.Time
}

// localCand is a local candidate. Bases (host per UDP socket, relay per
// allocation, active TCP per address) are paired; srflx candidates are
// only published (their base is the host candidate of the socket).
type localCand struct {
	c         Candidate // published form (mDNS name instead of address)
	base      netip.AddrPort
	sock      *udpSock
	relay     *relay
	tcpActive bool
	localPref int
	published bool
	release   func() // mDNS name
}

func (l *localCand) protocol() string {
	if l.tcpActive {
		return "tcp"
	}
	return "udp"
}

type remoteCand struct {
	c    Candidate
	addr netip.AddrPort
}

type pair struct {
	gen        *generation
	local      *localCand
	remote     *remoteCand
	prio       uint64
	state      pairState
	foundation string

	tx                *checkTx
	shown             *localCand // local candidate as stats show it (srflx/prflx learned from the mapped address)
	nominated         bool
	nominating        bool // controlling: a USE-CANDIDATE check is outstanding or due
	nominateOnSuccess bool // controlled: USE-CANDIDATE received before our check succeeded
	remoteValidated   bool // an authenticated request arrived on this pair

	tcp        *streamConn
	tcpDialing bool

	lastRecv, lastSend time.Time
	lastConsent        time.Time // last authenticated response (or request) seen
	consentNext        time.Time
	consentSent        time.Time
	consentLost        bool
	rtt                time.Duration
	st                 PairStats
}

func (p *pair) valid() bool { return p.state == pairSucceeded && !p.consentLost }

type checkTx struct {
	id       [12]byte
	raw      []byte
	sent     time.Time
	rto      time.Duration
	tries    int
	next     time.Time
	deadline time.Time
	useCand  bool
	consent  bool
}

// stunQuery is a server-reflexive gathering request.
type stunQuery struct {
	sock     *udpSock
	server   netip.AddrPort
	url      serverURL
	id       [12]byte
	raw      []byte
	tries    int
	rto      time.Duration
	next     time.Time
	deadline time.Time
	done     bool
}

// relay is one TURN allocation.
type relay struct {
	url      serverURL
	server   netip.AddrPort
	client   *turn.Client
	sock     *udpSock    // UDP transport
	stream   *streamConn // TCP/TLS transport
	dialID   int
	cand     *localCand
	done     bool // allocated, failed or abandoned (gathering-wise)
	failed   bool // failRelay ran
	deadline time.Time
	idx      int
	charged  bool
}

type txRef struct {
	pair  *pair
	query *stunQuery
}

type pairKey struct {
	base   *localCand
	remote netip.AddrPort
}

// Agent is an ICE agent, driven by exactly one goroutine.
type Agent struct {
	cfg         Config
	lim         rtc.Limits
	controlling bool
	tieBreaker  uint64

	cur, old *generation
	genN     int

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	in     inbox
	items  []inItem
	nextID int

	socks      map[int]*udpSock
	streams    map[int]*streamConn
	streamPair map[int]*pair  // ICE-TCP stream -> pair
	streamRly  map[int]*relay // TURN stream -> relay
	dials      map[int]any    // dial id -> *pair or *relay
	bases      []*localCand
	published  []*localCand
	relays     []*relay
	queries    []*stunQuery
	urls       []serverURL
	resolving  map[string]bool
	resolved   map[string][]netip.Addr
	mdnsQueue  []string
	mdnsActive int
	mdnsWait   map[string][]mdnsPendingCand // name -> candidates waiting for it
	mdnsNames  int

	txs       map[[12]byte]txRef
	byKey     map[pairKey]*pair
	triggered []*pair
	lastCheck time.Time

	selected   *pair
	announced  *pair
	gathering  GatheringState
	gatherGen  int // generation whose candidates are being emitted
	gatherDone bool
	gatherEnd  time.Time
	state      ConnectionState
	events     []Event
	recvQ      []*rtc.Buffer
	dropped    uint64
	closed     bool
	tcpDials   int
	sockets    int // budget charged
	rng        *rand.Rand
	warned     map[string]bool
}

// NewAgent creates an agent.
func NewAgent(c Config) (*Agent, error) {
	if c.Net == nil {
		return nil, fmt.Errorf("ice: Config.Net is nil: %w", rtc.ErrUnsupported)
	}
	if c.Clock == nil {
		c.Clock = rtc.SystemClock
	}
	if c.Lite {
		return nil, fmt.Errorf("ice: lite agents: %w", rtc.ErrUnsupported)
	}
	if !validCreds(c.Ufrag, c.Pwd) {
		return nil, fmt.Errorf("ice: local ufrag/pwd: %w", rtc.ErrCorrupt)
	}
	var seed [16]byte
	crand.Read(seed[:])
	a := &Agent{
		cfg:         c,
		lim:         c.Limits.WithDefaults(),
		controlling: c.Controlling,
		tieBreaker:  binary.BigEndian.Uint64(seed[:8]),
		socks:       make(map[int]*udpSock),
		streams:     make(map[int]*streamConn),
		streamPair:  make(map[int]*pair),
		streamRly:   make(map[int]*relay),
		dials:       make(map[int]any),
		resolving:   make(map[string]bool),
		resolved:    make(map[string][]netip.Addr),
		mdnsWait:    make(map[string][]mdnsPendingCand),
		txs:         make(map[[12]byte]txRef),
		byKey:       make(map[pairKey]*pair),
		rng:         rand.New(rand.NewPCG(binary.BigEndian.Uint64(seed[8:]), 0x1ce)),
		warned:      make(map[string]bool),
	}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	a.in.wake = c.Wake
	a.cur = &generation{local: creds{c.Ufrag, c.Pwd}, localSet: true}
	a.loadServers(c.Servers)
	return a, nil
}

func (a *Agent) loadServers(servers []Server) {
	a.urls = a.urls[:0]
	for i, s := range servers {
		for _, raw := range s.URLs {
			if len(a.urls) >= a.lim.MaxICEServerURLs {
				a.warn("ice: more than %d server URLs; the rest are ignored", a.lim.MaxICEServerURLs)
				return
			}
			u, err := parseURL(raw)
			if err != nil {
				a.warn("ice: server URL #%d ignored: %v", i, err)
				continue
			}
			if u.isTURN() {
				if s.Username == "" || s.Credential == "" {
					a.warn("ice: TURN URL %s without credentials ignored", u.scheme)
					continue
				}
				u.username, u.credential = s.Username, s.Credential
			}
			a.urls = append(a.urls, u)
		}
	}
}

// UpdateConfig updates the ICE server list and network policy for
// subsequent gathering and restarts (SetConfiguration / dynamic policy).
func (a *Agent) UpdateConfig(servers []Server, pol rtc.Policy) {
	if a.closed {
		return
	}
	a.cfg.Servers = servers
	a.cfg.Policy = pol
	a.loadServers(servers)
	if pol.IPHandling == rtc.ProxiedOnly {
		for _, s := range a.sortedSocks() {
			a.closeSock(s)
		}
	}
}

func validCreds(ufrag, pwd string) bool {
	return len(ufrag) >= 4 && len(ufrag) <= 256 && len(pwd) >= 22 && len(pwd) <= 256 && iceChars(ufrag) && iceChars(pwd)
}

func (a *Agent) wake() {
	if a.cfg.Wake != nil {
		a.cfg.Wake()
	}
}

func (a *Agent) emit(e Event) { a.events = append(a.events, e) }

func (a *Agent) warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if a.warned[msg] || len(a.warned) > 64 {
		return
	}
	a.warned[msg] = true
	a.emit(Event{Kind: EventWarning, Message: msg})
}

func (a *Agent) setState(s ConnectionState) {
	if a.state == s || a.state == StateClosed {
		return
	}
	a.state = s
	a.emit(Event{Kind: EventConnectionState, Connection: s})
}

func (a *Agent) id() int {
	a.nextID++
	return a.nextID
}

// SetRemote sets the remote credentials. New credentials while the
// current ones are set start a new generation (remote ICE restart); the
// previously selected pair keeps carrying data until the new generation
// selects one.
func (a *Agent) SetRemote(ufrag, pwd string, lite bool) {
	if a.closed || len(ufrag) > 256 || len(pwd) > 256 || ufrag == "" || pwd == "" {
		return
	}
	g := a.cur
	if g.remote.ufrag == "" {
		g.remote = creds{ufrag, pwd}
		g.remoteLite = lite
	} else if g.remote != (creds{ufrag, pwd}) {
		g = a.newGeneration(g.local)
		g.remote = creds{ufrag, pwd}
		g.remoteLite = lite
		g.remoteRestart = true
		g.localSet = false
		a.pairAll(g)
	} else {
		g.remoteLite = lite
	}
	if lite && !a.controlling {
		// A full agent facing a lite agent is controlling (RFC 8445 6.1.1).
		a.controlling = true
		a.recomputePriorities()
		a.emit(Event{Kind: EventRoleConflict, Controlling: true})
	}
	now := a.cfg.Clock.Now()
	for _, t := range g.pendingTriggers {
		a.learnFromRequest(now, g, t.base, t.from, t.prio, t.useCand, t.tcp)
	}
	g.pendingTriggers = nil
	if a.state == StateNew && len(g.pairs) > 0 {
		a.setState(StateChecking)
	}
}

// newGeneration retires the current generation, keeping the selected pair
// usable until the new one selects.
func (a *Agent) newGeneration(local creds) *generation {
	prev := a.cur
	a.genN++
	g := &generation{n: a.genN, local: local, localSet: true}
	sel := a.selected
	if sel != nil && sel.gen == prev {
		if a.old != nil {
			a.dropGeneration(a.old, nil)
		}
		a.dropGeneration(prev, sel)
		prev.pairs = []*pair{sel}
		a.old = prev
	} else {
		// The generation holding the selected pair (if any) stays old.
		a.dropGeneration(prev, nil)
		if sel == nil && a.old != nil {
			a.dropGeneration(a.old, nil)
			a.old = nil
		}
	}
	prev.pendingTriggers = nil
	a.triggered = a.triggered[:0]
	a.cur = g
	return g
}

func (a *Agent) dropGeneration(g *generation, keep *pair) {
	for _, p := range g.pairs {
		if p != keep {
			a.dropPair(p)
		}
	}
	g.pairs = nil
}

func (a *Agent) dropPair(p *pair) {
	if p.tx != nil {
		delete(a.txs, p.tx.id)
		p.tx = nil
	}
	if k := (pairKey{p.local, p.remote.addr}); a.byKey[k] == p {
		delete(a.byKey, k)
	}
	if p.tcp != nil {
		p.tcp.close()
		p.tcp.closed = true
	}
	p.state = pairFailed
}

// Restart begins an ICE restart with new local credentials: candidates are
// gathered again (new ufrag) and interfaces re-enumerated; the selected
// pair keeps carrying data until the new generation selects one.
func (a *Agent) Restart(ufrag, pwd string) {
	if a.closed || !validCreds(ufrag, pwd) {
		return
	}
	if a.cur.remoteRestart && !a.cur.localSet {
		a.cur.local = creds{ufrag, pwd}
		a.cur.localSet = true
	} else {
		a.newGeneration(creds{ufrag, pwd})
	}
	if a.gathering == GatheringNew {
		return // Gather will use the new credentials
	}
	a.regather()
}

// Gather starts gathering (idempotent); candidates arrive through Events.
func (a *Agent) Gather() {
	if a.closed || a.gathering != GatheringNew {
		return
	}
	a.gathering = GatheringGathering
	a.emit(Event{Kind: EventGatheringState, Gathering: GatheringGathering})
	now := a.cfg.Clock.Now()
	a.gatherEnd = now.Add(turnGatherCap)
	a.gatherInterfaces(now)
	a.startServers(now)
	a.checkGatherDone()
}

// Poll runs checks, retransmits, keepalives and consent; it returns
// when it next needs to run.
func (a *Agent) Poll(now time.Time) (next time.Time) {
	if a.closed {
		return time.Time{}
	}
	soon := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	a.drain(now)
	a.pollServers(now, soon)
	a.pollChecks(now, soon)
	a.pollConsent(now, soon)
	a.updateState(now, soon)
	a.flushRelays(now, soon)
	if a.in.pending() {
		soon(now)
	}
	return next
}

// Receive returns the next non-STUN datagram from a validated remote
// address (the caller releases the buffer).
func (a *Agent) Receive() (b *rtc.Buffer, ok bool) {
	if len(a.recvQ) == 0 && !a.closed {
		a.drain(a.cfg.Clock.Now())
	}
	if len(a.recvQ) == 0 {
		return nil, false
	}
	b = a.recvQ[0]
	a.recvQ[0] = nil
	a.recvQ = a.recvQ[1:]
	if len(a.recvQ) == 0 {
		a.recvQ = nil
	}
	return b, true
}

// Send writes b on the selected pair (before nomination: the best valid
// pair); ErrNotConnected when there is none.
func (a *Agent) Send(b []byte) error {
	if a.closed {
		return rtc.ErrClosed
	}
	p := a.sendPair()
	if p == nil {
		return ErrNotConnected
	}
	now := a.cfg.Clock.Now()
	if !a.writePair(now, p, b) {
		return ErrNotConnected
	}
	p.st.BytesSent += uint64(len(b))
	p.st.PacketsSent++
	p.st.LastPacketSent = now
	return nil
}

func (a *Agent) sendPair() *pair {
	if a.selected != nil && !a.selected.consentLost {
		return a.selected
	}
	var best *pair
	for _, g := range []*generation{a.cur, a.old} {
		if g == nil {
			continue
		}
		for _, p := range g.pairs {
			if p.valid() && (best == nil || p.prio > best.prio) {
				best = p
			}
		}
	}
	return best
}

// Events returns and clears the pending events.
func (a *Agent) Events() []Event {
	ev := a.events
	a.events = nil
	return ev
}

// RemoteCandidatesDone records the remote end-of-candidates indication: once
// every pair has failed the agent fails at once instead of waiting.
func (a *Agent) RemoteCandidatesDone() { a.cur.remoteEnd = true }

// Controlling reports the current role.
func (a *Agent) Controlling() bool { return a.controlling }

// State returns the connection state.
func (a *Agent) State() ConnectionState { return a.state }

// Stats returns the counters.
func (a *Agent) Stats() Stats {
	a.in.mu.Lock() // the socket readers count inbox drops under it
	inDropped := a.in.dropped
	a.in.mu.Unlock()
	st := Stats{Selected: -1, Controlling: a.controlling, Dropped: a.dropped + inDropped}
	inUse := a.sendPair()
	for _, l := range a.published {
		st.Local = append(st.Local, l.c)
	}
	for _, g := range []*generation{a.cur, a.old} {
		if g == nil {
			continue
		}
		for _, r := range g.remotes {
			st.Remote = append(st.Remote, r.c)
		}
		for _, p := range g.pairs {
			ps := p.st
			ps.Local = a.statsLocal(p.shownLocal())
			ps.Remote = p.remote.c
			ps.State = p.state.String()
			ps.Nominated = p.nominated
			ps.CurrentRTT = p.rtt
			ps.Priority = p.prio
			if p == inUse {
				st.Selected = len(st.Pairs)
			}
			st.Pairs = append(st.Pairs, ps)
		}
	}
	return st
}

// statsLocal is the local candidate of a pair as getStats shows it: the
// published form (never an obfuscated address).
func (a *Agent) statsLocal(l *localCand) Candidate {
	if l.published {
		return l.c
	}
	c := l.c
	if c.Host == "" && a.hideAddrs() && c.Type == Host {
		c.Addr = netip.AddrPortFrom(netip.Addr{}, c.Addr.Port())
	}
	return c
}

// Close closes every socket and joins the readers.
func (a *Agent) Close() {
	if a.closed {
		return
	}
	now := a.cfg.Clock.Now()
	for _, r := range a.relays {
		if r.client.State() == turn.StateAllocated {
			r.client.Close()
			out, _ := r.client.Poll(now)
			for _, b := range out {
				a.writeRelayServer(r, b)
			}
		}
	}
	a.closed = true
	a.cancel()
	for _, s := range a.socks {
		s.closed = true
		s.conn.Close()
	}
	for _, st := range a.streams {
		st.closed = true
		st.close()
	}
	for _, l := range a.bases {
		if l.release != nil {
			l.release()
			l.release = nil
		}
	}
	for _, l := range a.published {
		if l.release != nil {
			l.release()
			l.release = nil
		}
	}
	a.cfg.Budget.Release(rtc.ResSockets, int64(a.sockets))
	a.cfg.Budget.Release(rtc.ResMDNSNames, int64(a.mdnsNames))
	for _, r := range a.relays {
		if r.charged {
			r.charged = false
			a.cfg.Budget.Release(rtc.ResTURNAllocations, 1)
		}
	}
	a.sockets, a.mdnsNames = 0, 0
	done := make(chan struct{})
	go func() { a.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		// A Net implementation that ignores Close/ctx: do not hang the
		// transport loop; the goroutines exit when it unblocks.
	}
	for _, b := range a.recvQ {
		b.Release()
	}
	a.recvQ = nil
	for _, it := range a.in.take(nil) {
		it.buf.Release()
		if it.conn != nil {
			it.conn.Close()
		}
	}
	a.state = StateClosed
	a.events = append(a.events, Event{Kind: EventConnectionState, Connection: StateClosed})
}

// hideAddrs reports whether local addresses must not appear in candidates
// (related addresses of srflx and relay candidates are zeroed, as
// libwebrtc does when host candidates are obfuscated or filtered).
func (a *Agent) hideAddrs() bool {
	p := a.cfg.Policy
	return p.MDNSHost || p.RelayOnly || p.IPHandling != rtc.AllInterfaces
}

func (a *Agent) charge(r rtc.Resource) bool {
	return a.cfg.Budget.Charge(r, 1)
}

func (a *Agent) releaseSocket() {
	if a.sockets > 0 {
		a.sockets--
		a.cfg.Budget.Release(rtc.ResSockets, 1)
	}
}

// ---- gathering ----

func (a *Agent) gatherInterfaces(now time.Time) {
	p := &a.cfg.Policy
	if p.IPHandling == rtc.ProxiedOnly {
		return // no direct UDP, no host candidates (RFC 8828 mode 4)
	}
	ifs, err := a.cfg.Net.Interfaces()
	if err != nil {
		a.warn("ice: listing interfaces failed: %v", err)
		return
	}
	defaultOnly := p.IPHandling == rtc.DefaultRouteAndPrivate || p.IPHandling == rtc.DefaultRoutePublicOnly
	hasDefault := false
	for _, ifc := range ifs {
		hasDefault = hasDefault || ifc.Default
	}
	var addrs []struct {
		a    netip.Addr
		kind rtc.NetKind
	}
	v6 := 0
	for i, ifc := range ifs {
		if defaultOnly && !(ifc.Default || (!hasDefault && i == 0)) {
			continue
		}
		if ifc.Kind == rtc.NetLoopback && !p.AllowLoopback {
			continue
		}
		for _, pf := range ifc.Addrs {
			ad := pf.Addr().Unmap()
			if !usableLocal(p, ad) || len(addrs) >= maxLocalAddrs {
				continue
			}
			if ad.Is6() {
				if v6 >= maxLocalAddrs/2 {
					continue
				}
				v6++
			}
			dup := false
			for _, x := range addrs {
				dup = dup || x.a == ad
			}
			if !dup {
				addrs = append(addrs, struct {
					a    netip.Addr
					kind rtc.NetKind
				}{ad, ifc.Kind})
			}
		}
	}
	for _, s := range a.socks {
		// Regather: keep sockets whose address still exists.
		keep := false
		for _, x := range addrs {
			keep = keep || x.a == s.base.Addr()
		}
		if !keep {
			a.closeSock(s)
		}
	}
	first := len(a.bases)
	for idx, x := range addrs {
		var have *udpSock
		for _, s := range a.socks {
			if s.base.Addr() == x.a {
				have = s
			}
		}
		if have != nil {
			have.idx = idx
			continue
		}
		if !a.charge(rtc.ResSockets) {
			a.warn("ice: socket budget exhausted; not every interface is used")
			break
		}
		conn, err := a.cfg.Net.ListenUDP(netip.AddrPortFrom(x.a, 0))
		if err != nil {
			a.cfg.Budget.Release(rtc.ResSockets, 1)
			continue
		}
		a.sockets++
		s := &udpSock{id: a.id(), conn: conn, base: conn.LocalAddr(), kind: x.kind, idx: idx}
		if !s.base.IsValid() || s.base.Port() == 0 {
			s.base = netip.AddrPortFrom(x.a, s.base.Port())
		}
		a.socks[s.id] = s
		a.startUDPReader(s)
		lp := 65535 - 256*idx
		h := &localCand{
			c: Candidate{
				Foundation: foundation(Host, "udp", x.a, ""), Component: componentRTP, Protocol: "udp",
				Priority: priority(prefHost, lp), Addr: s.base, Type: Host,
			},
			base: s.base, sock: s, localPref: lp,
		}
		s.host = h
		a.bases = append(a.bases, h)
		// ICE-TCP active candidate on the same address (RFC 6544).
		if !p.RelayOnly {
			tlp := 6<<13 | (8191 - idx)
			t := &localCand{
				c: Candidate{
					Foundation: foundation(Host, "tcp", x.a, ""), Component: componentRTP, Protocol: "tcp",
					Priority: priority(prefHostTCP, tlp), Addr: netip.AddrPortFrom(x.a, discardPort), Type: Host, TCPType: "active",
				},
				base: netip.AddrPortFrom(x.a, 0), tcpActive: true, localPref: tlp,
			}
			a.bases = append(a.bases, t)
		}
	}
	a.pairNewBases(a.bases[first:])
	a.publishHosts()
}

// pairNewBases pairs host bases gathered after remote candidates arrived:
// an answerer whose offer carried the candidates (Jitsi's JVB, mediasoup)
// learns them at setRemoteDescription, before it gathers.
func (a *Agent) pairNewBases(bases []*localCand) {
	g := a.cur
	if len(g.remotes) == 0 {
		return
	}
	for _, l := range bases {
		if l.relay != nil {
			continue // paired when the allocation succeeds
		}
		for _, rc := range g.remotes {
			a.addPair(g, l, rc)
		}
	}
	if a.state == StateNew && g.remote.ufrag != "" && len(g.pairs) > 0 {
		a.setState(StateChecking)
	}
}

// publishHosts emits the host candidates the policy allows.
func (a *Agent) publishHosts() {
	p := &a.cfg.Policy
	if p.RelayOnly {
		return
	}
	for _, l := range a.bases {
		if l.relay != nil || l.published {
			continue
		}
		if p.IPHandling == rtc.DefaultRoutePublicOnly && !isPublic(l.base.Addr()) {
			continue
		}
		if p.MDNSHost {
			if l.release == nil {
				name := ""
				var release func()
				if a.cfg.MDNS != nil && a.charge(rtc.ResMDNSNames) {
					name, release = a.cfg.MDNS.Register(l.base.Addr())
					if name == "" {
						a.cfg.Budget.Release(rtc.ResMDNSNames, 1)
						release = nil
					} else {
						a.mdnsNames++
					}
				}
				if name == "" {
					// No responder: never publish the address.
					continue
				}
				l.c.Host = name
				l.release = release
			}
			l.c.Addr = netip.AddrPortFrom(netip.Addr{}, l.c.Addr.Port())
		}
		a.publish(l)
	}
}

func (a *Agent) publish(l *localCand) {
	l.published = true
	l.c.Ufrag = a.cur.local.ufrag
	l.c.Generation = 0
	for _, x := range a.published {
		if x == l {
			a.emitCandidate(l)
			return
		}
	}
	a.published = append(a.published, l)
	a.emitCandidate(l)
}

func (a *Agent) emitCandidate(l *localCand) {
	c := l.c
	c.Ufrag = a.cur.local.ufrag
	a.emit(Event{Kind: EventLocalCandidate, Candidate: &c})
}

// regather re-enumerates interfaces and republishes candidates for a new
// local generation.
func (a *Agent) regather() {
	now := a.cfg.Clock.Now()
	if a.gathering != GatheringGathering {
		a.gathering = GatheringGathering
		a.emit(Event{Kind: EventGatheringState, Gathering: GatheringGathering})
	}
	a.gatherDone = false
	a.gatherEnd = now.Add(turnGatherCap)
	old := a.published
	a.published = nil
	for _, l := range old {
		l.published = false
	}
	a.gatherInterfaces(now)
	// Server-reflexive candidates are rediscovered (the mapping may have
	// changed with the network); allocations are kept and republished.
	for _, q := range a.queries {
		delete(a.txs, q.id)
	}
	a.queries = nil
	for _, l := range old {
		if l.c.Type == ServerReflexive && l.release != nil {
			l.release()
		}
	}
	a.startServers(now)
	for _, r := range a.relays {
		if r.cand != nil && r.client.State() == turn.StateAllocated {
			a.publish(r.cand)
		}
	}
	a.checkGatherDone()
}

func (a *Agent) closeSock(s *udpSock) {
	if s.closed {
		return
	}
	s.closed = true
	s.conn.Close()
	delete(a.socks, s.id)
	a.releaseSocket()
	keep := a.bases[:0]
	for _, l := range a.bases {
		if l.sock == s || (l.tcpActive && l.base.Addr() == s.base.Addr()) {
			if l.release != nil {
				l.release()
				l.release = nil
				if a.mdnsNames > 0 {
					a.mdnsNames--
					a.cfg.Budget.Release(rtc.ResMDNSNames, 1)
				}
			}
			a.failPairsOf(l)
			continue
		}
		keep = append(keep, l)
	}
	a.bases = keep
	for _, r := range a.relays {
		if r.sock == s {
			a.failRelay(r, "socket closed")
		}
	}
}

func (a *Agent) failPairsOf(l *localCand) {
	for _, g := range []*generation{a.cur, a.old} {
		if g == nil {
			continue
		}
		for _, p := range g.pairs {
			if p.local == l {
				a.failPair(p)
			}
		}
	}
}

func (a *Agent) failPair(p *pair) {
	if p.tx != nil {
		delete(a.txs, p.tx.id)
		p.tx = nil
	}
	p.state = pairFailed
	p.nominating = false
	if p.tcp != nil {
		p.tcp.close()
		p.tcp.closed = true
	}
	if p == a.selected {
		a.selected = nil
		a.selectionLost()
	}
}

// startServers resolves server names and starts STUN queries and TURN
// allocations.
func (a *Agent) startServers(now time.Time) {
	p := &a.cfg.Policy
	proxied := p.IPHandling == rtc.ProxiedOnly
	usable := 0
	for _, u := range a.urls {
		if !u.isTURN() && (proxied || p.RelayOnly) {
			continue
		}
		if u.isTURN() && proxied && u.relayProto() == "udp" {
			continue
		}
		usable++
		kind := "stun"
		if u.isTURN() {
			kind = "turn"
		}
		if why := serverRefused(p, u.host, netip.Addr{}, u.port, kind); why != "" {
			a.warn("ice: %s server refused: %s", kind, why)
			continue
		}
		if _, err := netip.ParseAddr(u.host); err != nil {
			// In ProxiedOnly mode, if Net supports hostname-based proxy tunnels,
			// skip local DNS resolution to avoid leaking TURN server hostnames
			// to the local resolver.
			if proxied && u.isTURN() && u.relayProto() != "udp" {
				if _, ok := a.cfg.Net.(rtc.ProxyHostDialer); ok {
					continue
				}
			}
			if !a.resolving[u.host] && a.resolved[u.host] == nil {
				a.resolving[u.host] = true
				a.resolve(u.host)
			}
		}
	}
	if proxied && usable == 0 {
		a.warn("ice: a proxy is configured and direct UDP is disabled, but no TURN server over TCP or TLS is available; the connection cannot be established")
	}
	if p.RelayOnly && usable == 0 {
		a.warn("ice: iceTransportPolicy is relay but no TURN server is configured")
	}
	a.startSTUN(now)
	a.startTURN(now)
}

// serverAddr returns the resolved, policy-checked address of u for the
// family of local (any family when local is invalid), and whether the name
// is still resolving.
func (a *Agent) serverAddr(u serverURL, local netip.Addr) (netip.AddrPort, bool) {
	kind := "stun"
	if u.isTURN() {
		kind = "turn"
	}
	var cands []netip.Addr
	if ad, err := netip.ParseAddr(u.host); err == nil {
		cands = []netip.Addr{ad.Unmap()}
	} else if a.resolving[u.host] {
		return netip.AddrPort{}, true
	} else {
		cands = a.resolved[u.host]
	}
	for _, ad := range cands {
		if local.IsValid() && ad.Is4() != local.Is4() {
			continue
		}
		if why := serverRefused(&a.cfg.Policy, "", ad, u.port, kind); why != "" {
			a.warn("ice: %s server address refused: %s", kind, why)
			continue
		}
		return netip.AddrPortFrom(ad, u.port), false
	}
	return netip.AddrPort{}, false
}

func (a *Agent) startSTUN(now time.Time) {
	if a.cfg.Policy.RelayOnly || a.cfg.Policy.IPHandling == rtc.ProxiedOnly {
		return
	}
	for _, u := range a.urls {
		if u.isTURN() {
			continue
		}
		for _, s := range a.sortedSocks() {
			if a.hasQuery(s, u) {
				continue
			}
			srv, pending := a.serverAddr(u, s.base.Addr())
			if pending || !srv.IsValid() {
				continue
			}
			q := &stunQuery{sock: s, server: srv, url: u, rto: srflxRTO}
			m := stun.New(stun.BindingRequest)
			q.id = m.TransactionID
			q.raw = m.Marshal(nil, nil, true)
			q.tries = 1
			q.next = now.Add(q.rto)
			total := time.Duration(0)
			r := srflxRTO
			for i := 1; i < srflxTransmits; i++ {
				total += r
				r *= 2
			}
			q.deadline = now.Add(total + srflxFinalWait)
			a.queries = append(a.queries, q)
			a.txs[q.id] = txRef{query: q}
			s.conn.WriteTo(q.raw, srv)
		}
	}
}

func (a *Agent) hasQuery(s *udpSock, u serverURL) bool {
	for _, q := range a.queries {
		if q.sock == s && q.url.raw == u.raw {
			return true
		}
	}
	return false
}

func (a *Agent) sortedSocks() []*udpSock {
	out := make([]*udpSock, 0, len(a.socks))
	for _, s := range a.socks {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].idx < out[j].idx })
	return out
}

func (a *Agent) startTURN(now time.Time) {
	proxied := a.cfg.Policy.IPHandling == rtc.ProxiedOnly
	idx := 0
	for _, u := range a.urls {
		if !u.isTURN() {
			continue
		}
		proto := u.relayProto()
		if proxied && proto == "udp" {
			continue
		}
		if serverRefused(&a.cfg.Policy, u.host, netip.Addr{}, u.port, "turn") != "" {
			continue
		}
		started := false
		for _, r := range a.relays {
			started = started || r.url.raw == u.raw
		}
		if started {
			idx++
			continue
		}
		var sock *udpSock
		var local netip.Addr
		if proto == "udp" {
			socks := a.sortedSocks()
			if len(socks) == 0 {
				continue
			}
			sock = socks[0]
			local = sock.base.Addr()
		}
		var srv netip.AddrPort
		var proxyHostDial rtc.ProxyHostDialer
		useProxyHost := false
		if proxied && proto != "udp" {
			if _, err := netip.ParseAddr(u.host); err != nil {
				if phd, ok := a.cfg.Net.(rtc.ProxyHostDialer); ok {
					proxyHostDial = phd
					useProxyHost = true
				}
			}
		}
		if !useProxyHost {
			var pending bool
			srv, pending = a.serverAddr(u, local)
			if pending {
				continue
			}
			if !srv.IsValid() {
				continue
			}
		}
		if len(a.relays) >= a.lim.MaxTURNAllocations || !a.charge(rtc.ResTURNAllocations) {
			a.warn("ice: TURN allocation budget exhausted")
			return
		}
		tr := turn.UDP
		switch proto {
		case "tcp":
			tr = turn.TCP
		case "tls":
			tr = turn.TLS
		}
		r := &relay{url: u, server: srv, sock: sock, idx: idx, charged: true, deadline: now.Add(turnGatherCap)}
		r.client = turn.NewClient(turn.Config{Server: srv, Transport: tr, Username: u.username, Credential: u.credential, Limits: a.lim})
		a.relays = append(a.relays, r)
		idx++
		if tr == turn.UDP {
			r.client.Allocate(now)
		} else {
			if !a.charge(rtc.ResSockets) {
				a.failRelay(r, "socket budget exhausted")
				continue
			}
			a.sockets++
			r.dialID = a.id()
			a.dials[r.dialID] = r
			if useProxyHost {
				a.dialProxiedHost(r.dialID, proxyHostDial, tr == turn.TLS, u.host, u.port)
			} else {
				a.dial(r.dialID, tr == turn.TLS, srv, u.host)
			}
		}
	}
}

func (a *Agent) failRelay(r *relay, why string) {
	r.done = true
	if !r.failed && r.cand == nil {
		a.warn("ice: TURN server %s unusable: %s", r.url.raw, why)
	}
	r.failed = true
	if r.stream != nil {
		r.stream.close()
		r.stream.closed = true
	}
	if r.cand != nil {
		a.failPairsOf(r.cand)
	}
}

// pollServers handles STUN retransmissions, TURN timers and the gathering
// end.
func (a *Agent) pollServers(now time.Time, soon func(time.Time)) {
	for _, q := range a.queries {
		if q.done {
			continue
		}
		if !now.Before(q.deadline) {
			q.done = true
			delete(a.txs, q.id)
			continue
		}
		if !now.Before(q.next) && q.tries < srflxTransmits {
			q.tries++
			q.rto *= 2
			q.next = now.Add(q.rto)
			if !q.sock.closed {
				q.sock.conn.WriteTo(q.raw, q.server)
			}
		}
		if q.tries < srflxTransmits {
			soon(q.next)
		}
		soon(q.deadline)
	}
	for _, r := range a.relays {
		if !r.done && !now.Before(r.deadline) && r.client.State() != turn.StateAllocated {
			r.done = true // gathering does not wait longer; the allocation may still finish
		}
		if !r.done {
			soon(r.deadline)
		}
	}
	a.checkGatherDone()
}

// flushRelays sends what the TURN clients queued and notes their deadlines.
func (a *Agent) flushRelays(now time.Time, soon func(time.Time)) {
	for _, r := range a.relays {
		st := r.client.State()
		if st == turn.StateIdle || st == turn.StateClosed {
			continue
		}
		out, next := r.client.Poll(now)
		for _, b := range out {
			a.writeRelayServer(r, b)
		}
		soon(next)
		a.relayStateChanged(now, r)
	}
}

func (a *Agent) writeRelayServer(r *relay, b []byte) {
	if r.sock != nil {
		if !r.sock.closed {
			r.sock.conn.WriteTo(b, r.server)
		}
	} else if r.stream != nil {
		r.stream.write(b)
	}
}

// relayStateChanged publishes the relay candidate once allocated, or
// fails its pairs.
func (a *Agent) relayStateChanged(now time.Time, r *relay) {
	switch r.client.State() {
	case turn.StateAllocated:
		if r.cand != nil {
			return
		}
		relayed, _ := r.client.Relayed()
		if relayed.IsValid() {
			relayed = netip.AddrPortFrom(relayed.Addr().Unmap(), relayed.Port())
		}
		if !relayed.IsValid() || relayed.Port() == 0 || addrRefused(&a.cfg.Policy, relayed.Addr()) != "" ||
			a.cfg.Policy.Blocked(relayed.Addr().String(), relayed.Port(), "candidate") {
			a.failRelay(r, "relayed address refused by policy")
			a.checkGatherDone()
			return
		}
		mapped, _ := r.client.Mapped()
		pref := prefRelayUDP
		switch r.url.relayProto() {
		case "tcp":
			pref = prefRelayTCP
		case "tls":
			pref = prefRelayTLS
		}
		lp := 65535 - r.idx
		rel := mapped
		if a.hideAddrs() {
			rel = netip.AddrPortFrom(netip.IPv4Unspecified(), 0)
		}
		l := &localCand{
			c: Candidate{
				Foundation: foundation(Relay, "udp", relayed.Addr(), r.url.raw), Component: componentRTP, Protocol: "udp",
				Priority: priority(pref, lp), Addr: relayed, Type: Relay, RelAddr: rel,
				RelayProtocol: r.url.relayProto(), URL: r.url.raw,
			},
			base: relayed, relay: r, localPref: lp,
		}
		r.cand = l
		r.done = true
		a.bases = append(a.bases, l)
		a.publish(l)
		// A TURN/UDP allocation also reveals the server-reflexive address.
		if r.sock != nil && mapped.IsValid() && !a.cfg.Policy.RelayOnly {
			a.addSrflx(r.sock, mapped, r.url)
		}
		for _, g := range []*generation{a.cur} {
			for _, rc := range g.remotes {
				a.addPair(g, l, rc)
				if rc.addr.Addr().Is4() == relayed.Addr().Is4() {
					r.client.Permit(now, rc.addr.Addr())
				}
			}
		}
		a.checkGatherDone()
	case turn.StateFailed:
		if !r.failed {
			a.failRelay(r, fmt.Sprintf("allocation failed: %v", r.client.Err()))
			r.cand = nil
			a.checkGatherDone()
		}
	}
}

func (a *Agent) addSrflx(s *udpSock, mapped netip.AddrPort, u serverURL) {
	if !mapped.IsValid() {
		return
	}
	mapped = netip.AddrPortFrom(mapped.Addr().Unmap(), mapped.Port())
	if mapped == s.base || mapped.Port() == 0 || mapped.Addr().Is4() != s.base.Addr().Is4() {
		return
	}
	if addrRefused(&a.cfg.Policy, mapped.Addr()) != "" ||
		a.cfg.Policy.Blocked(mapped.Addr().String(), mapped.Port(), "candidate") {
		return
	}
	for _, l := range a.published {
		if l.c.Type == ServerReflexive && l.c.Addr == mapped && l.sock == s {
			return
		}
	}
	rel := s.base
	if a.hideAddrs() {
		rel = netip.AddrPortFrom(netip.IPv4Unspecified(), 0)
		if s.base.Addr().Is6() {
			rel = netip.AddrPortFrom(netip.IPv6Unspecified(), 0)
		}
	}
	l := &localCand{
		c: Candidate{
			Foundation: foundation(ServerReflexive, "udp", s.base.Addr(), u.host), Component: componentRTP, Protocol: "udp",
			Priority: priority(prefSrflx, s.host.localPref), Addr: mapped, Type: ServerReflexive, RelAddr: rel, URL: u.raw,
		},
		base: s.base, sock: s, localPref: s.host.localPref,
	}
	a.publish(l)
}

func (a *Agent) checkGatherDone() {
	if a.gathering != GatheringGathering {
		return
	}
	if len(a.resolving) > 0 || len(a.dials) > 0 {
		for _, v := range a.dials {
			if _, ok := v.(*relay); ok {
				return
			}
		}
		if len(a.resolving) > 0 {
			return
		}
	}
	for _, q := range a.queries {
		if !q.done {
			return
		}
	}
	for _, r := range a.relays {
		if !r.done {
			return
		}
	}
	a.gathering = GatheringComplete
	a.emit(Event{Kind: EventLocalCandidate})
	a.emit(Event{Kind: EventGatheringState, Gathering: GatheringComplete})
}

// ---- remote candidates ----

// AddRemoteCandidate adds a policy-checked candidate (bounded count).
// Stale candidates (another generation's ufrag), RTCP components and
// active TCP candidates are ignored without error.
func (a *Agent) AddRemoteCandidate(c Candidate) error {
	if a.closed {
		return rtc.ErrClosed
	}
	g := a.cur
	if c.Ufrag != "" && g.remote.ufrag != "" && c.Ufrag != g.remote.ufrag {
		return nil // previous generation
	}
	if c.Component != 0 && c.Component != componentRTP {
		return nil // rtcp-mux is mandatory
	}
	c.Protocol = strings.ToLower(c.Protocol)
	if c.Protocol == "" {
		c.Protocol = "udp"
	}
	if c.Protocol != "udp" && c.Protocol != "tcp" {
		return fmt.Errorf("ice: remote candidate transport: %w", rtc.ErrUnsupported)
	}
	if c.Protocol == "tcp" && c.TCPType == "active" {
		return nil // we never listen
	}
	if len(g.remotes)+g.mdnsPending+g.droppedCandidates >= a.lim.MaxRemoteCandidates {
		g.droppedCandidates++
		a.warn("ice: more than %d remote candidates in this ICE generation; the rest are dropped", a.lim.MaxRemoteCandidates)
		return fmt.Errorf("ice: remote candidate cap: %w", rtc.ErrBudget)
	}
	g.lastRemoteAdd = a.cfg.Clock.Now()
	if c.Host != "" {
		// Under ProxiedOnly or RelayOnly, never trigger LAN UDP mDNS queries.
		if a.cfg.Policy.IPHandling == rtc.ProxiedOnly || a.cfg.Policy.RelayOnly {
			return fmt.Errorf("ice: mDNS candidate refused by policy: %w", rtc.ErrPolicy)
		}
		if c.Addr.Port() == 0 || (c.Protocol == "tcp" && IsBadPort(c.Addr.Port())) {
			return fmt.Errorf("ice: remote mDNS candidate port refused: %w", rtc.ErrPolicy)
		}
		name := strings.ToLower(c.Host)
		if !IsMDNSName(name) {
			return fmt.Errorf("ice: remote candidate host name: %w", rtc.ErrPolicy)
		}
		if a.cfg.MDNS == nil {
			return fmt.Errorf("ice: mDNS candidate without a resolver: %w", rtc.ErrUnsupported)
		}
		c.Host = name
		if addrs, ok := a.resolved["mdns:"+name]; ok {
			if len(addrs) == 0 {
				return nil
			}
			c.Addr = netip.AddrPortFrom(addrs[0], c.Addr.Port())
			return a.addRemote(g, c)
		}
		if w := a.mdnsWait[name]; len(w) >= 16 {
			return fmt.Errorf("ice: mDNS candidate cap: %w", rtc.ErrBudget)
		}
		if _, waiting := a.mdnsWait[name]; !waiting {
			if len(a.mdnsWait) >= a.lim.MaxRemoteCandidates {
				return fmt.Errorf("ice: mDNS candidate cap: %w", rtc.ErrBudget)
			}
			a.mdnsQueue = append(a.mdnsQueue, name)
		}
		g.mdnsPending++
		a.mdnsWait[name] = append(a.mdnsWait[name], mdnsPendingCand{gen: g.n, cand: c})
		a.startMDNS()
		return nil
	}
	return a.addRemote(g, c)
}

func (a *Agent) startMDNS() {
	for a.mdnsActive < a.lim.MaxMDNSResolutionsPerPC && len(a.mdnsQueue) > 0 {
		name := a.mdnsQueue[0]
		a.mdnsQueue = a.mdnsQueue[1:]
		a.mdnsActive++
		a.resolveMDNS(name)
	}
}

func (a *Agent) addRemote(g *generation, c Candidate) error {
	if len(g.remotes) >= a.lim.MaxRemoteCandidates {
		g.droppedCandidates++
		return fmt.Errorf("ice: remote candidate cap: %w", rtc.ErrBudget)
	}
	c.Addr = netip.AddrPortFrom(c.Addr.Addr().Unmap(), c.Addr.Port())
	if why := remoteRefused(&a.cfg.Policy, c.Addr, c.Protocol); why != "" {
		return fmt.Errorf("ice: remote candidate refused (%s): %w", why, rtc.ErrPolicy)
	}
	for _, r := range g.remotes {
		if r.addr == c.Addr && r.c.Protocol == c.Protocol {
			if r.c.Type == PeerReflexive {
				// Signalled later than learned: adopt the signalled form.
				r.c = c
			}
			return nil
		}
	}
	rc := &remoteCand{c: c, addr: c.Addr}
	g.remotes = append(g.remotes, rc)
	now := a.cfg.Clock.Now()
	for _, l := range a.bases {
		a.addPair(g, l, rc)
		if l.relay != nil && l.relay.client.State() == turn.StateAllocated && rc.addr.Addr().Is4() == l.base.Addr().Is4() {
			l.relay.client.Permit(now, rc.addr.Addr())
		}
	}
	if a.state == StateNew && g.remote.ufrag != "" && len(g.pairs) > 0 {
		a.setState(StateChecking)
	}
	return nil
}

// compatible reports whether a local base can pair with a remote candidate.
func compatible(l *localCand, r *remoteCand) bool {
	if l.base.Addr().Is4() != r.addr.Addr().Is4() {
		return false
	}
	if l.tcpActive {
		return r.c.Protocol == "tcp" && (r.c.TCPType == "passive" || r.c.TCPType == "so")
	}
	if r.c.Protocol != "udp" {
		return false
	}
	if l.relay != nil {
		return l.relay.cand != nil
	}
	// A host base never talks to a loopback peer unless it is loopback
	// itself, and link-local scopes do not mix.
	return l.base.Addr().IsLoopback() == r.addr.Addr().IsLoopback()
}

func (a *Agent) addPair(g *generation, l *localCand, r *remoteCand) *pair {
	if !compatible(l, r) {
		return nil
	}
	if a.cfg.Policy.RelayOnly && l.relay == nil {
		return nil
	}
	k := pairKey{l, r.addr}
	if p := findPair(g, l, r.addr); p != nil {
		return p
	}
	p := &pair{gen: g, local: l, remote: r, foundation: l.c.Foundation + ":" + r.c.Foundation}
	p.prio = pairPriority(a.controlling, l.c.Priority, r.c.Priority)
	if len(g.pairs) >= a.lim.MaxCandidatePairs {
		// Replace the lowest-priority idle pair if the new one is better.
		low := -1
		for i, q := range g.pairs {
			if (q.state == pairFrozen || q.state == pairWaiting || q.state == pairFailed) && q != a.selected &&
				(low < 0 || q.prio < g.pairs[low].prio) {
				low = i
			}
		}
		if low < 0 || g.pairs[low].prio >= p.prio {
			return nil
		}
		a.dropPair(g.pairs[low])
		g.pairs = append(g.pairs[:low], g.pairs[low+1:]...)
	}
	p.state = pairFrozen
	unfrozen := false
	for _, q := range g.pairs {
		if q.foundation == p.foundation && q.state != pairFailed {
			unfrozen = true
		}
	}
	if !unfrozen {
		p.state = pairWaiting
	}
	g.pairs = append(g.pairs, p)
	sort.SliceStable(g.pairs, func(i, j int) bool { return g.pairs[i].prio > g.pairs[j].prio })
	a.byKey[k] = p
	g.everPaired = true
	return p
}

// shownLocal is the local candidate of p for stats and events: the srflx
// or prflx candidate matching the address the peer saw, else the base.
func (p *pair) shownLocal() *localCand {
	if p.shown != nil {
		return p.shown
	}
	return p.local
}

func findPair(g *generation, l *localCand, addr netip.AddrPort) *pair {
	for _, p := range g.pairs {
		if p.local == l && p.remote.addr == addr {
			return p
		}
	}
	return nil
}

// pairAll forms pairs for a fresh generation with existing remotes (none
// yet: remote candidates arrive after SetRemote).
func (a *Agent) pairAll(g *generation) {
	for _, r := range g.remotes {
		for _, l := range a.bases {
			a.addPair(g, l, r)
		}
	}
}

func (a *Agent) recomputePriorities() {
	for _, g := range []*generation{a.cur, a.old} {
		if g == nil {
			continue
		}
		for _, p := range g.pairs {
			p.prio = pairPriority(a.controlling, p.local.c.Priority, p.remote.c.Priority)
		}
		sort.SliceStable(g.pairs, func(i, j int) bool { return g.pairs[i].prio > g.pairs[j].prio })
	}
}
