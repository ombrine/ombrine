package turnd

import (
	"crypto/md5"
	crand "crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"browser/rtc"
)

type transport uint8

const (
	tUDP transport = iota
	tTCP
	tTLS
)

func (t transport) String() string {
	switch t {
	case tTCP:
		return "tcp"
	case tTLS:
		return "tls"
	}
	return "udp"
}

// fiveTuple identifies an allocation (RFC 8656 2). conn distinguishes
// stream connections (0 for UDP).
type fiveTuple struct {
	proto          transport
	client, server netip.AddrPort
	conn           uint64
}

// source is where a client message came from and how to answer it.
type source struct {
	proto          transport
	client, server netip.AddrPort
	pc             rtc.PacketConn // UDP
	sc             *streamConn    // TCP, TLS
}

func (s *source) key() fiveTuple {
	k := fiveTuple{proto: s.proto, client: s.client, server: s.server}
	if s.sc != nil {
		k.conn = s.sc.id
	}
	return k
}

// send writes one datagram or frame to the client; never blocks.
func (s *source) send(b []byte) bool {
	if s.sc != nil {
		return s.sc.enqueue(b)
	}
	_, err := s.pc.WriteTo(b, s.client)
	return err == nil
}

type userKeys struct{ md5, sha256 []byte }

type channel struct {
	peer    netip.AddrPort
	expires time.Time // bound until; the number stays reserved 5 min more
}

type allocation struct {
	key       fiveTuple
	src       source
	user      string
	relay     rtc.PacketConn
	relayAddr netip.AddrPort // advertised
	expires   time.Time
	tid       [12]byte // Allocate transaction (retransmissions)
	resp      []byte   // its success response
	perms     map[netip.Addr]time.Time
	chans     map[uint16]*channel
	byPeer    map[netip.AddrPort]uint16
	closed    bool
}

// channelReserve is how long an expired channel number stays tied to its
// peer (RFC 8656 11).
const channelReserve = 5 * time.Minute

// Server is a STUN/TURN test server. Create it with New, attach listeners
// with ServeUDP/ServeTCP/ServeTLS, and stop it with Close.
type Server struct {
	cfg  Config
	keys map[string]userKeys
	pwa  []byte // PASSWORD-ALGORITHMS value

	mu        sync.Mutex
	closed    bool
	allocs    map[fiveTuple]*allocation
	perUser   map[string]int
	udp       []rtc.PacketConn
	lis       []net.Listener
	streams   map[uint64]*streamConn
	nextID    uint64
	timers    map[uint64]func() bool
	nextSweep time.Time
	misbehave Misbehaviour
	impair    ImpairFunc
	secret    [32]byte
	rng       *rand.Rand
	st        Stats
	errCodes  map[int]uint64

	wg sync.WaitGroup
}

// New returns a server; it opens nothing until a Serve method is called.
func New(cfg Config) (*Server, error) {
	cfg.defaults()
	if cfg.RelayNet != nil && !cfg.RelayIP.IsValid() {
		return nil, errors.New("turnd: RelayNet without RelayIP")
	}
	cfg.RelayIP = cfg.RelayIP.Unmap()
	cfg.ExternalIP = cfg.ExternalIP.Unmap()
	s := &Server{
		cfg:       cfg,
		keys:      make(map[string]userKeys, len(cfg.Users)),
		allocs:    make(map[fiveTuple]*allocation),
		perUser:   make(map[string]int),
		streams:   make(map[uint64]*streamConn),
		timers:    make(map[uint64]func() bool),
		misbehave: cfg.Misbehave,
		impair:    cfg.Impair,
		errCodes:  make(map[int]uint64),
	}
	for u, p := range cfg.Users {
		s1 := u + ":" + cfg.Realm + ":" + p
		m := md5.Sum([]byte(s1))
		h := sha256.Sum256([]byte(s1))
		s.keys[u] = userKeys{md5: m[:], sha256: h[:]}
	}
	s.pwa = []byte{0, algMD5, 0, 0, 0, algSHA256, 0, 0}
	if _, err := crand.Read(s.secret[:]); err != nil {
		return nil, err
	}
	var seed [32]byte
	copy(seed[:], s.secret[:])
	seed[0] ^= 0x5a
	s.rng = rand.New(rand.NewChaCha8(seed))
	return s, nil
}

func (s *Server) logf(format string, args ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}

// SetMisbehaviour replaces the misbehaviour modes.
func (s *Server) SetMisbehaviour(m Misbehaviour) {
	s.mu.Lock()
	s.misbehave = m
	s.mu.Unlock()
}

// SetImpair replaces the relay impairment hook (nil: none).
func (s *Server) SetImpair(f ImpairFunc) {
	s.mu.Lock()
	s.impair = f
	s.mu.Unlock()
}

func isClosedErr(err error) bool {
	return errors.Is(err, rtc.ErrClosed) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF)
}

// maxConsecutiveErrors stops a reader that keeps failing with errors
// other than "closed" (it would otherwise spin).
const maxConsecutiveErrors = 1000

// ServeUDP serves STUN/TURN on a UDP socket (one reader goroutine). The
// server owns c and closes it on Close.
func (s *Server) ServeUDP(c rtc.PacketConn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		c.Close()
		return rtc.ErrClosed
	}
	s.udp = append(s.udp, c)
	s.wg.Add(1)
	go s.readUDP(c)
	return nil
}

func (s *Server) readUDP(c rtc.PacketConn) {
	defer s.wg.Done()
	buf := make([]byte, s.cfg.MaxMessageSize+1)
	server := c.LocalAddr()
	errs := 0
	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			if isClosedErr(err) || s.isClosed() {
				return
			}
			if errs++; errs > maxConsecutiveErrors {
				s.logf("turnd: udp reader %v: %v", server, err)
				return
			}
			continue
		}
		errs = 0
		src := source{proto: tUDP, client: unmapAP(from), server: server, pc: c}
		if n > s.cfg.MaxMessageSize {
			s.mu.Lock()
			s.st.TooLarge++
			s.st.Handled++
			s.mu.Unlock()
			continue
		}
		s.handlePacket(&src, buf[:n])
	}
}

func unmapAP(ap netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

func (s *Server) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// ServeTCP accepts STUN/TURN over TCP connections from l (one accept
// goroutine, two per connection). The server closes l on Close.
func (s *Server) ServeTCP(l net.Listener) error { return s.serveListener(l, tTCP) }

// ServeTLS is ServeTCP with TLS (Config.TLS) on each connection.
func (s *Server) ServeTLS(l net.Listener) error {
	if s.cfg.TLS == nil {
		return errors.New("turnd: ServeTLS without Config.TLS")
	}
	return s.serveListener(l, tTLS)
}

func (s *Server) serveListener(l net.Listener, proto transport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		l.Close()
		return rtc.ErrClosed
	}
	s.lis = append(s.lis, l)
	s.wg.Add(1)
	go s.acceptLoop(l, proto)
	return nil
}

func (s *Server) acceptLoop(l net.Listener, proto transport) {
	defer s.wg.Done()
	errs := 0
	for {
		c, err := l.Accept()
		if err != nil {
			if isClosedErr(err) || s.isClosed() {
				return
			}
			if errs++; errs > maxConsecutiveErrors {
				s.logf("turnd: accept %v: %v", l.Addr(), err)
				return
			}
			continue
		}
		errs = 0
		s.startStream(c, proto)
	}
}

func addrPortOf(a net.Addr) netip.AddrPort {
	switch v := a.(type) {
	case *net.TCPAddr:
		return unmapAP(v.AddrPort())
	case *net.UDPAddr:
		return unmapAP(v.AddrPort())
	}
	if a != nil {
		if ap, err := netip.ParseAddrPort(a.String()); err == nil {
			return unmapAP(ap)
		}
	}
	return netip.AddrPort{}
}

// streamConn is one TCP or TLS client connection.
type streamConn struct {
	s       *Server
	id      uint64
	raw     net.Conn
	c       net.Conn // raw, or the TLS conn over it
	src     source
	out     chan []byte
	pending atomic.Int64 // queued plus being written
	done    chan struct{}
	once    sync.Once
}

func (sc *streamConn) enqueue(b []byte) bool {
	sc.pending.Add(1)
	select {
	case sc.out <- b:
		return true
	default:
		sc.pending.Add(-1)
		sc.s.st.QueueDropped++ // callers hold s.mu
		return false
	}
}

func (s *Server) startStream(c net.Conn, proto transport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.streams) >= s.cfg.MaxStreamConns {
		s.st.StreamsRefused++
		c.Close()
		return
	}
	s.nextID++
	sc := &streamConn{s: s, id: s.nextID, raw: c, c: c,
		out: make(chan []byte, s.cfg.StreamQueue), done: make(chan struct{})}
	if proto == tTLS {
		sc.c = tls.Server(c, s.cfg.TLS)
	}
	sc.src = source{proto: proto, client: addrPortOf(c.RemoteAddr()), server: addrPortOf(c.LocalAddr()), sc: sc}
	s.streams[sc.id] = sc
	s.st.StreamsAccepted++
	s.wg.Add(2)
	go s.streamReader(sc)
	go s.streamWriter(sc)
}

func (s *Server) streamReader(sc *streamConn) {
	defer s.wg.Done()
	defer s.closeStream(sc)
	if tc, ok := sc.c.(*tls.Conn); ok {
		if s.cfg.HandshakeTimeout > 0 {
			sc.raw.SetDeadline(s.cfg.Clock.Now().Add(s.cfg.HandshakeTimeout))
		}
		if err := tc.Handshake(); err != nil {
			s.mu.Lock()
			s.st.TLSHandshakeFailures++
			s.mu.Unlock()
			return
		}
		if s.cfg.HandshakeTimeout > 0 {
			sc.raw.SetDeadline(time.Time{})
		}
	}
	fr := newFramer(s.cfg.MaxMessageSize)
	buf := make([]byte, 4096)
	emit := func(f []byte) { s.handlePacket(&sc.src, f) }
	for {
		if s.cfg.StreamIdle > 0 {
			sc.raw.SetReadDeadline(s.cfg.Clock.Now().Add(s.cfg.StreamIdle))
		}
		n, err := sc.c.Read(buf)
		if n > 0 {
			if ferr := fr.push(buf[:n], emit); ferr != nil {
				s.mu.Lock()
				if errors.Is(ferr, rtc.ErrTooLarge) {
					s.st.TooLarge++
				} else {
					s.st.FramingErrors++
				}
				s.mu.Unlock()
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *Server) streamWriter(sc *streamConn) {
	defer s.wg.Done()
	for {
		select {
		case b := <-sc.out:
			_, err := sc.c.Write(b)
			sc.pending.Add(-1)
			if err != nil {
				s.closeStream(sc)
				return
			}
		case <-sc.done:
			return
		}
	}
}

// closeStream closes a connection and deletes its allocations.
func (s *Server) closeStream(sc *streamConn) {
	sc.once.Do(func() {
		close(sc.done)
		sc.raw.Close()
		s.mu.Lock()
		delete(s.streams, sc.id)
		for k, a := range s.allocs {
			if k.conn == sc.id {
				s.deleteAllocLocked(a)
				s.st.AllocsDeleted++
			}
		}
		s.mu.Unlock()
	})
}

// Close stops the server: listeners, sockets, connections and relay
// sockets are closed and all goroutines joined.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	for _, c := range s.udp {
		c.Close()
	}
	for _, l := range s.lis {
		l.Close()
	}
	var streams []*streamConn
	for _, sc := range s.streams {
		streams = append(streams, sc)
	}
	for _, a := range s.allocs {
		s.deleteAllocLocked(a)
	}
	for id, stop := range s.timers {
		stop()
		delete(s.timers, id)
	}
	s.mu.Unlock()
	for _, sc := range streams {
		s.closeStream(sc)
	}
	s.wg.Wait()
	return nil
}

// handlePacket processes one datagram or stream frame from a client.
func (s *Server) handlePacket(src *source, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Handled++
	if s.closed {
		return
	}
	s.sweepLocked()
	if len(b) == 0 {
		s.st.Malformed++
		return
	}
	switch b[0] >> 6 {
	case 0:
		s.handleSTUN(src, b)
	case 1:
		s.handleChannelData(src, b)
	default:
		s.st.Malformed++
	}
}

func (s *Server) handleSTUN(src *source, b []byte) {
	m, err := parseMessage(b)
	if err != nil {
		s.st.Malformed++
		return
	}
	if !m.checkFingerprint() {
		s.st.BadFingerprint++
		return
	}
	switch m.class {
	case classRequest:
		s.st.Requests++
		s.handleRequest(src, m)
	case classIndication:
		s.st.Indications++
		if m.method == methodSend {
			s.handleSend(src, m)
		}
	default:
		s.st.Ignored++
	}
}

// resp is a response under construction.
type resp struct {
	b      *builder
	key    []byte
	sha256 bool
}

func (s *Server) newResp(m *message, class uint8) *resp {
	return &resp{b: newBuilder(m.method, class, m.tid)}
}

func (s *Server) errResp(m *message, code int, reason string) *resp {
	r := s.newResp(m, classError)
	r.b.addError(code, reason)
	s.errCodes[code]++
	if len(s.errCodes) > 64 { // bounded: codes are ours, but be safe
		clear(s.errCodes)
	}
	return r
}

// finish adds SOFTWARE, integrity and fingerprint, applies the response
// misbehaviours and returns the bytes to send (nil: send nothing).
func (s *Server) finish(m *message, r *resp) []byte {
	b := r.b
	if s.cfg.Software != "" {
		b.add(attrSoftware, []byte(s.cfg.Software))
	}
	if s.misbehave&WrongTransactionID != 0 {
		for i := 8; i < 20; i++ {
			b.b[i] ^= 0xA5
		}
	}
	if s.misbehave&OversizeResponses != 0 {
		b.add(attrOversize, make([]byte, s.cfg.OversizeBytes))
	}
	if r.key != nil {
		if r.sha256 {
			b.addIntegrity256(r.key)
		} else {
			b.addIntegrity(r.key)
		}
		if s.misbehave&BadIntegrity != 0 {
			b.b[len(b.b)-1] ^= 0x01
		}
	}
	if m.fp >= 0 {
		b.addFingerprint()
	}
	out := b.bytes()
	if s.misbehave&TruncateResponses != 0 {
		out = out[:len(out)/2]
	}
	return out
}

func (s *Server) reply(src *source, m *message, r *resp) []byte {
	out := s.finish(m, r)
	if src.send(out) {
		s.st.Responses++
	}
	return out
}

func (s *Server) handleRequest(src *source, m *message) {
	if s.misbehave&NeverRespond != 0 {
		s.st.Unanswered++
		return
	}
	if unk := m.unknownRequired(); len(unk) > 0 {
		r := s.errResp(m, 420, "Unknown Attribute")
		v := make([]byte, 0, 2*len(unk))
		for _, t := range unk {
			v = binary.BigEndian.AppendUint16(v, t)
		}
		r.b.add(attrUnknownAttributes, v)
		s.reply(src, m, r)
		return
	}
	switch m.method {
	case methodBinding:
		r := s.newResp(m, classSuccess)
		r.b.addXORAddr(attrXORMappedAddress, src.client)
		r.b.addAddr(attrMappedAddress, src.client)
		s.st.Bindings++
		s.reply(src, m, r)
	case methodAllocate, methodRefresh, methodCreatePermission, methodChannelBind:
		s.handleTURN(src, m)
	default:
		s.reply(src, m, s.errResp(m, 400, "Unknown method"))
	}
}

// Nonces are stateless: [cookie] hex(issue time) hex(mac).

const nonceCookie = "obMatJos2"

// securityFeatures is the base64 encoding of the 24-bit feature set with
// bit 0 (the most significant, "password algorithms") set.
const securityFeatures = "gAAA"

func (s *Server) makeNonce() []byte {
	prefix := ""
	if s.cfg.PasswordAlgorithms {
		prefix = nonceCookie + securityFeatures
	}
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(s.cfg.Clock.Now().UnixNano()))
	mac := s.nonceMAC(prefix, ts[:])
	return fmt.Appendf(nil, "%s%x%x", prefix, ts, mac)
}

func (s *Server) nonceMAC(prefix string, ts []byte) []byte {
	h := sha256.New()
	h.Write(s.secret[:])
	h.Write([]byte(prefix))
	h.Write(ts)
	return h.Sum(nil)[:8]
}

// nonceOK reports whether n is a nonce we issued that has not expired.
func (s *Server) nonceOK(n []byte) bool {
	prefix := ""
	if s.cfg.PasswordAlgorithms {
		prefix = nonceCookie + securityFeatures
	}
	if len(n) != len(prefix)+32 || string(n[:len(prefix)]) != prefix {
		return false
	}
	var raw [16]byte
	if _, err := hex.Decode(raw[:], n[len(prefix):]); err != nil {
		return false
	}
	mac := s.nonceMAC(prefix, raw[:8])
	if string(mac) != string(raw[8:]) {
		return false
	}
	issued := time.Unix(0, int64(binary.BigEndian.Uint64(raw[:8])))
	now := s.cfg.Clock.Now()
	return !issued.After(now) && now.Sub(issued) < s.cfg.NonceLifetime
}

func (s *Server) challenge(m *message, code int, reason string) *resp {
	r := s.errResp(m, code, reason)
	r.b.add(attrRealm, []byte(s.cfg.Realm))
	r.b.add(attrNonce, s.makeNonce())
	if s.cfg.PasswordAlgorithms {
		r.b.add(attrPasswordAlgorithms, s.pwa)
	}
	return r
}

type auth struct {
	user   string
	key    []byte
	sha256 bool
}

// authenticate checks long-term credentials (RFC 8489 9.2.4); on failure
// it sends the error response and returns false.
func (s *Server) authenticate(src *source, m *message) (auth, bool) {
	if s.misbehave&Always401 != 0 {
		s.st.AuthChallenges++
		s.reply(src, m, s.challenge(m, 401, "Unauthorized"))
		return auth{}, false
	}
	if m.mi < 0 && m.mi256 < 0 {
		s.st.AuthChallenges++
		s.reply(src, m, s.challenge(m, 401, "Unauthorized"))
		return auth{}, false
	}
	user, okU := m.get(attrUsername)
	realm, okR := m.get(attrRealm)
	nonce, okN := m.get(attrNonce)
	if !okU || !okR || !okN {
		s.st.AuthFailures++
		s.reply(src, m, s.errResp(m, 400, "Missing USERNAME, REALM or NONCE"))
		return auth{}, false
	}
	if !s.nonceOK(nonce) {
		s.st.StaleNonces++
		s.reply(src, m, s.challenge(m, 438, "Stale Nonce"))
		return auth{}, false
	}
	alg := uint16(algMD5)
	if s.cfg.PasswordAlgorithms {
		pas, okA := m.get(attrPasswordAlgorithms)
		pa, okP := m.get(attrPasswordAlgorithm)
		switch {
		case !okA && !okP:
		case !okA || !okP || string(pas) != string(s.pwa) || len(pa) != 4 || pa[2] != 0 || pa[3] != 0:
			s.st.AuthFailures++
			s.reply(src, m, s.errResp(m, 400, "Bad PASSWORD-ALGORITHM(S)"))
			return auth{}, false
		default:
			alg = binary.BigEndian.Uint16(pa[0:2])
			if alg != algMD5 && alg != algSHA256 {
				s.st.AuthFailures++
				s.reply(src, m, s.errResp(m, 400, "Unsupported PASSWORD-ALGORITHM"))
				return auth{}, false
			}
		}
	}
	keys, known := s.keys[string(user)]
	if !known || string(realm) != s.cfg.Realm {
		s.st.AuthFailures++
		s.reply(src, m, s.challenge(m, 401, "Unauthorized"))
		return auth{}, false
	}
	a := auth{user: string(user), key: keys.md5}
	if alg == algSHA256 {
		a.key = keys.sha256
	}
	var ok bool
	if m.mi256 >= 0 {
		ok, a.sha256 = m.checkIntegrity256(a.key), true
	} else {
		ok = m.checkIntegrity(a.key)
	}
	if !ok {
		s.st.AuthFailures++
		s.reply(src, m, s.challenge(m, 401, "Unauthorized"))
		return auth{}, false
	}
	if s.misbehave&AlwaysStaleNonce != 0 {
		s.st.StaleNonces++
		s.reply(src, m, s.challenge(m, 438, "Stale Nonce"))
		return auth{}, false
	}
	return a, true
}

func (s *Server) authResp(m *message, a auth, class uint8) *resp {
	r := s.newResp(m, class)
	r.key, r.sha256 = a.key, a.sha256
	return r
}

func (s *Server) authErr(m *message, a auth, code int, reason string) *resp {
	r := s.errResp(m, code, reason)
	r.key, r.sha256 = a.key, a.sha256
	return r
}

func (s *Server) handleTURN(src *source, m *message) {
	a, ok := s.authenticate(src, m)
	if !ok {
		return
	}
	switch m.method {
	case methodAllocate:
		s.handleAllocate(src, m, a)
	case methodRefresh:
		s.handleRefresh(src, m, a)
	case methodCreatePermission:
		s.handleCreatePermission(src, m, a)
	case methodChannelBind:
		s.handleChannelBind(src, m, a)
	}
}

// lifetime computes a granted lifetime from a requested LIFETIME value
// (RFC 8656 7.2: max(default, min(requested, max))).
func (s *Server) lifetime(m *message) (time.Duration, bool) {
	d := s.cfg.DefaultLifetime
	v, has := m.get(attrLifetime)
	if has && len(v) == 4 {
		req := time.Duration(binary.BigEndian.Uint32(v)) * time.Second
		if req == 0 {
			return 0, true
		}
		d = max(min(req, s.cfg.MaxLifetime), s.cfg.DefaultLifetime)
	}
	if s.misbehave&ShortLifetimes != 0 {
		d = s.cfg.ShortLifetime
	}
	return d, false
}

func secs(d time.Duration) uint32 { return uint32((d + time.Second - 1) / time.Second) }

func (s *Server) handleAllocate(src *source, m *message, au auth) {
	key := src.key()
	if a := s.allocs[key]; a != nil {
		if a.tid == m.tid && a.user == au.user {
			if src.send(a.resp) {
				s.st.Responses++
			}
			return
		}
		s.reply(src, m, s.authErr(m, au, 437, "Allocation Mismatch"))
		return
	}
	rt, ok := m.get(attrRequestedTransport)
	if !ok || len(rt) != 4 {
		s.reply(src, m, s.authErr(m, au, 400, "Missing REQUESTED-TRANSPORT"))
		return
	}
	if rt[0] != 17 {
		s.reply(src, m, s.authErr(m, au, 442, "Unsupported Transport Protocol"))
		return
	}
	if _, ok := m.get(attrReservationToken); ok {
		s.reply(src, m, s.authErr(m, au, 508, "Reservations not supported"))
		return
	}
	if v, ok := m.get(attrRequestedFamily); ok {
		if len(v) != 4 || (v[0] != 1 && v[0] != 2) {
			s.reply(src, m, s.authErr(m, au, 400, "Bad REQUESTED-ADDRESS-FAMILY"))
			return
		}
		if (v[0] == 2) != s.cfg.RelayIP.Is6() {
			s.reply(src, m, s.authErr(m, au, 440, "Address Family not Supported"))
			return
		}
	}
	if s.misbehave&TryAlternate != 0 {
		r := s.authErr(m, au, 300, "Try Alternate")
		r.b.addAddr(attrAlternateServer, s.cfg.AlternateServer)
		if src.proto == tTLS && s.cfg.AlternateDomain != "" {
			r.b.add(attrAlternateDomain, []byte(s.cfg.AlternateDomain))
		}
		s.reply(src, m, r)
		return
	}
	if s.perUser[au.user] >= s.cfg.UserQuota {
		s.st.QuotaRefusals++
		s.reply(src, m, s.authErr(m, au, 486, "Allocation Quota Reached"))
		return
	}
	if len(s.allocs) >= s.cfg.MaxAllocations || s.cfg.RelayNet == nil {
		s.st.QuotaRefusals++
		s.reply(src, m, s.authErr(m, au, 508, "Insufficient Capacity"))
		return
	}
	_, even := m.get(attrEvenPort)
	var relay rtc.PacketConn
	for try := 0; try < 8; try++ {
		c, err := s.cfg.RelayNet.ListenUDP(netip.AddrPortFrom(s.cfg.RelayIP, 0))
		if err != nil {
			break
		}
		if !even || c.LocalAddr().Port()%2 == 0 {
			relay = c
			break
		}
		c.Close()
	}
	if relay == nil {
		s.reply(src, m, s.authErr(m, au, 508, "Insufficient Capacity"))
		return
	}
	lt, _ := s.lifetime(m)
	if lt == 0 {
		lt = s.cfg.DefaultLifetime
	}
	now := s.cfg.Clock.Now()
	adv := unmapAP(relay.LocalAddr())
	if !adv.Addr().IsValid() || adv.Addr().IsUnspecified() {
		adv = netip.AddrPortFrom(s.cfg.RelayIP, adv.Port())
	}
	if s.cfg.ExternalIP.IsValid() {
		adv = netip.AddrPortFrom(s.cfg.ExternalIP, adv.Port())
	}
	a := &allocation{key: key, src: *src, user: au.user, relay: relay, relayAddr: adv,
		expires: now.Add(lt), tid: m.tid,
		perms: make(map[netip.Addr]time.Time), chans: make(map[uint16]*channel),
		byPeer: make(map[netip.AddrPort]uint16)}
	s.allocs[key] = a
	s.perUser[au.user]++
	s.st.AllocsCreated++
	s.noteExpiry(a.expires)
	s.wg.Add(1)
	go s.readRelay(a)
	r := s.authResp(m, au, classSuccess)
	r.b.addXORAddr(attrXORRelayedAddress, adv)
	r.b.addUint32(attrLifetime, secs(lt))
	r.b.addXORAddr(attrXORMappedAddress, src.client)
	a.resp = s.reply(src, m, r)
}

// lookup returns the allocation of the request's 5-tuple, answering 437
// or 441 when there is none or it belongs to another user.
func (s *Server) lookup(src *source, m *message, au auth) *allocation {
	a := s.allocs[src.key()]
	if a == nil {
		s.reply(src, m, s.authErr(m, au, 437, "Allocation Mismatch"))
		return nil
	}
	if a.user != au.user {
		s.reply(src, m, s.authErr(m, au, 441, "Wrong Credentials"))
		return nil
	}
	return a
}

func (s *Server) handleRefresh(src *source, m *message, au auth) {
	a := s.lookup(src, m, au)
	if a == nil {
		return
	}
	lt, del := s.lifetime(m)
	if del {
		s.deleteAllocLocked(a)
		s.st.AllocsDeleted++
		lt = 0
	} else {
		a.expires = s.cfg.Clock.Now().Add(lt)
		s.noteExpiry(a.expires)
		s.st.Refreshes++
	}
	r := s.authResp(m, au, classSuccess)
	r.b.addUint32(attrLifetime, secs(lt))
	s.reply(src, m, r)
}

// peerOK validates a peer address against the allocation family and the
// filter; it returns the error code to answer (0: fine).
func (s *Server) peerOK(p netip.AddrPort) (int, string) {
	if p.Addr().Is6() != s.cfg.RelayIP.Is6() {
		return 443, "Peer Address Family Mismatch"
	}
	if p.Addr().IsUnspecified() {
		return 400, "Bad XOR-PEER-ADDRESS"
	}
	if s.cfg.PeerFilter != nil && !s.cfg.PeerFilter(p) {
		return 403, "Forbidden"
	}
	return 0, ""
}

func (s *Server) handleCreatePermission(src *source, m *message, au auth) {
	a := s.lookup(src, m, au)
	if a == nil {
		return
	}
	var peers []netip.Addr
	for _, at := range m.attrs {
		if at.typ != attrXORPeerAddress {
			continue
		}
		p, err := parseXORAddr(at.val, m.tid)
		if err != nil {
			s.reply(src, m, s.authErr(m, au, 400, "Bad XOR-PEER-ADDRESS"))
			return
		}
		if code, why := s.peerOK(p); code != 0 {
			s.reply(src, m, s.authErr(m, au, code, why))
			return
		}
		peers = append(peers, p.Addr())
	}
	if len(peers) == 0 {
		s.reply(src, m, s.authErr(m, au, 400, "Missing XOR-PEER-ADDRESS"))
		return
	}
	if s.misbehave&RefusePermissions != 0 {
		s.reply(src, m, s.authErr(m, au, 403, "Forbidden"))
		return
	}
	now := s.cfg.Clock.Now()
	s.purgePermsLocked(a, now)
	added := 0
	for i, p := range peers {
		if _, ok := a.perms[p]; ok {
			continue
		}
		dup := false
		for _, q := range peers[:i] {
			dup = dup || q == p
		}
		if !dup {
			added++
		}
	}
	if len(a.perms)+added > s.cfg.MaxPermissions {
		s.st.PermissionRefusals++
		s.reply(src, m, s.authErr(m, au, 508, "Insufficient Capacity"))
		return
	}
	exp := now.Add(s.cfg.PermissionLifetime)
	for _, p := range peers {
		a.perms[p] = exp
	}
	s.noteExpiry(exp)
	s.st.PermissionsCreated++
	s.reply(src, m, s.authResp(m, au, classSuccess))
}

func (s *Server) handleChannelBind(src *source, m *message, au auth) {
	a := s.lookup(src, m, au)
	if a == nil {
		return
	}
	cv, ok1 := m.get(attrChannelNumber)
	pv, ok2 := m.get(attrXORPeerAddress)
	if !ok1 || !ok2 || len(cv) != 4 {
		s.reply(src, m, s.authErr(m, au, 400, "Missing CHANNEL-NUMBER or XOR-PEER-ADDRESS"))
		return
	}
	num := binary.BigEndian.Uint16(cv)
	if !isChannel(num) {
		s.reply(src, m, s.authErr(m, au, 400, "Bad channel number"))
		return
	}
	peer, err := parseXORAddr(pv, m.tid)
	if err != nil || peer.Port() == 0 {
		s.reply(src, m, s.authErr(m, au, 400, "Bad XOR-PEER-ADDRESS"))
		return
	}
	if code, why := s.peerOK(peer); code != 0 {
		s.reply(src, m, s.authErr(m, au, code, why))
		return
	}
	if s.misbehave&RefuseChannelBind != 0 {
		s.reply(src, m, s.authErr(m, au, 403, "Forbidden"))
		return
	}
	now := s.cfg.Clock.Now()
	s.purgePermsLocked(a, now)
	ch := a.chans[num]
	if ch != nil && ch.peer != peer {
		s.reply(src, m, s.authErr(m, au, 400, "Channel bound to another peer"))
		return
	}
	if n, ok := a.byPeer[peer]; ok && n != num {
		s.reply(src, m, s.authErr(m, au, 400, "Peer bound to another channel"))
		return
	}
	_, hasPerm := a.perms[peer.Addr()]
	if (ch == nil && len(a.chans) >= s.cfg.MaxChannels) || (!hasPerm && len(a.perms) >= s.cfg.MaxPermissions) {
		s.st.ChannelRefusals++
		s.reply(src, m, s.authErr(m, au, 508, "Insufficient Capacity"))
		return
	}
	if ch == nil {
		ch = &channel{peer: peer}
		a.chans[num] = ch
		a.byPeer[peer] = num
	}
	ch.expires = now.Add(s.cfg.ChannelLifetime)
	a.perms[peer.Addr()] = now.Add(s.cfg.PermissionLifetime)
	s.noteExpiry(a.perms[peer.Addr()])
	s.st.ChannelBinds++
	s.reply(src, m, s.authResp(m, au, classSuccess))
}

func (s *Server) permitted(a *allocation, p netip.Addr, now time.Time) bool {
	exp, ok := a.perms[p]
	return ok && now.Before(exp)
}

func (s *Server) handleSend(src *source, m *message) {
	a := s.allocs[src.key()]
	if a == nil {
		s.st.DropNoAlloc++
		return
	}
	pv, ok1 := m.get(attrXORPeerAddress)
	data, ok2 := m.get(attrData)
	if !ok1 || !ok2 {
		s.st.Malformed++
		return
	}
	peer, err := parseXORAddr(pv, m.tid)
	if err != nil || peer.Port() == 0 || peer.Addr().Is6() != s.cfg.RelayIP.Is6() {
		s.st.Malformed++
		return
	}
	if !s.permitted(a, peer.Addr(), s.cfg.Clock.Now()) {
		s.st.DropNoPermission++
		return
	}
	s.relayToPeer(a, peer, data)
}

func (s *Server) handleChannelData(src *source, b []byte) {
	num, data, err := parseChannelData(b)
	if err != nil {
		s.st.Malformed++
		return
	}
	s.st.ChannelDataIn++
	if s.misbehave&DropChannelData != 0 {
		s.st.DropChannelData++
		return
	}
	a := s.allocs[src.key()]
	if a == nil {
		s.st.DropNoAlloc++
		return
	}
	now := s.cfg.Clock.Now()
	ch := a.chans[num]
	if ch == nil || !now.Before(ch.expires) {
		s.st.DropNoChannel++
		return
	}
	if !s.permitted(a, ch.peer.Addr(), now) {
		s.st.DropNoPermission++
		return
	}
	s.relayToPeer(a, ch.peer, data)
}

// impaired runs the impairment hook; send is called now, later, or never.
func (s *Server) impaired(dir Direction, peer netip.AddrPort, size int, send func()) {
	if s.impair == nil {
		send()
		return
	}
	drop, delay := s.impair(dir, peer, size)
	switch {
	case drop:
		s.st.ImpairDropped++
	case delay <= 0:
		send()
	case len(s.timers) >= s.cfg.MaxDelayed:
		s.st.ImpairDropped++
	default:
		s.st.ImpairDelayed++
		s.nextID++
		id := s.nextID
		s.timers[id] = s.cfg.Scheduler.AfterFunc(delay, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if _, ok := s.timers[id]; !ok || s.closed {
				return
			}
			delete(s.timers, id)
			send()
		})
	}
}

func (s *Server) relayToPeer(a *allocation, peer netip.AddrPort, data []byte) {
	buf := append([]byte(nil), data...)
	relay := a.relay
	s.impaired(ToPeer, peer, len(buf), func() {
		if _, err := relay.WriteTo(buf, peer); err == nil {
			s.st.RelayedToPeer++
			s.st.BytesToPeer += uint64(len(buf))
		}
	})
}

// readRelay reads peer datagrams from an allocation's relay socket.
func (s *Server) readRelay(a *allocation) {
	defer s.wg.Done()
	buf := make([]byte, s.cfg.MaxMessageSize+1)
	maxPayload := s.cfg.MaxMessageSize - 48 // Data indication overhead (IPv6 peer)
	errs := 0
	for {
		n, from, err := a.relay.ReadFrom(buf)
		if err != nil {
			if isClosedErr(err) || s.isClosed() {
				return
			}
			if errs++; errs > maxConsecutiveErrors {
				s.logf("turnd: relay reader %v: %v", a.relayAddr, err)
				return
			}
			continue
		}
		errs = 0
		s.mu.Lock()
		if a.closed || s.closed {
			s.mu.Unlock()
			return
		}
		s.st.FromPeer++
		s.sweepLocked()
		if a.closed {
			s.mu.Unlock()
			return
		}
		if n > maxPayload {
			s.st.TooLarge++
		} else {
			s.fromPeerLocked(a, unmapAP(from), buf[:n])
		}
		s.mu.Unlock()
	}
}

func (s *Server) fromPeerLocked(a *allocation, from netip.AddrPort, data []byte) {
	now := s.cfg.Clock.Now()
	if !s.permitted(a, from.Addr(), now) {
		s.st.DropNoPermission++
		return
	}
	var frame []byte
	if num, ok := a.byPeer[from]; ok && now.Before(a.chans[num].expires) {
		if s.misbehave&DropChannelData != 0 {
			s.st.DropChannelData++
			return
		}
		frame = appendChannelData(make([]byte, 0, 4+len(data)+3), num, data, a.src.proto != tUDP)
	} else {
		var tid [12]byte
		binary.LittleEndian.PutUint64(tid[0:8], s.rng.Uint64())
		binary.LittleEndian.PutUint32(tid[8:12], s.rng.Uint32())
		b := newBuilder(methodData, classIndication, tid)
		b.addXORAddr(attrXORPeerAddress, from)
		b.add(attrData, data)
		frame = b.bytes()
	}
	src := a.src
	size := len(data)
	s.impaired(ToClient, from, size, func() {
		if src.send(frame) {
			s.st.RelayedToClient++
			s.st.BytesToClient += uint64(size)
		}
	})
}

// deleteAllocLocked removes an allocation and closes its relay socket.
func (s *Server) deleteAllocLocked(a *allocation) {
	if a.closed {
		return
	}
	a.closed = true
	a.relay.Close()
	if s.allocs[a.key] == a {
		delete(s.allocs, a.key)
	}
	if s.perUser[a.user]--; s.perUser[a.user] <= 0 {
		delete(s.perUser, a.user)
	}
}

func (s *Server) noteExpiry(t time.Time) {
	if s.nextSweep.IsZero() || t.Before(s.nextSweep) {
		s.nextSweep = t
	}
}

func (s *Server) purgePermsLocked(a *allocation, now time.Time) {
	for p, exp := range a.perms {
		if !now.Before(exp) {
			delete(a.perms, p)
		}
	}
	for n, ch := range a.chans {
		if !now.Before(ch.expires.Add(channelReserve)) {
			delete(a.chans, n)
			delete(a.byPeer, ch.peer)
		}
	}
}

// sweepLocked expires allocations, permissions and channels; it does
// work only when something is due.
func (s *Server) sweepLocked() {
	now := s.cfg.Clock.Now()
	if s.nextSweep.IsZero() || now.Before(s.nextSweep) {
		return
	}
	var next time.Time
	note := func(t time.Time) {
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	for _, a := range s.allocs {
		if !now.Before(a.expires) {
			s.deleteAllocLocked(a)
			s.st.AllocsExpired++
			continue
		}
		note(a.expires)
		s.purgePermsLocked(a, now)
		for _, exp := range a.perms {
			note(exp)
		}
		for _, ch := range a.chans {
			note(ch.expires.Add(channelReserve))
		}
	}
	s.nextSweep = next
}

// Sweep expires due allocations, permissions and channels now (they also
// expire lazily on traffic and in Stats/Allocations). The binary calls it
// periodically so relay sockets are released.
func (s *Server) Sweep() {
	s.mu.Lock()
	s.sweepLocked()
	s.mu.Unlock()
}

// quiet reports whether every stream connection has written all queued
// frames (tests use it to know responses are on the wire).
func (s *Server) quiet() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sc := range s.streams {
		if sc.pending.Load() != 0 {
			return false
		}
	}
	return true
}
