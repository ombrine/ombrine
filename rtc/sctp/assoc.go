package sctp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"time"

	"browser/rtc"
)

type assocState int

const (
	stClosed assocState = iota // not connected yet (answers INIT statelessly)
	stCookieWait
	stCookieEchoed
	stEstablished
	stShutdownPending
	stShutdownSent
	stShutdownReceived
	stShutdownAckSent
	stDead // terminal: aborted, shut down or closed
)

func (s assocState) String() string {
	return [...]string{"closed", "cookie-wait", "cookie-echoed", "established", "shutdown-pending",
		"shutdown-sent", "shutdown-received", "shutdown-ack-sent", "dead"}[s]
}

const (
	defaultMTU         = 1200
	minMTU             = 256
	maxMTU             = 16384
	cookieLifetime     = 60 * time.Second
	cookieLen          = 44 + 16
	maxCtlQueue        = 64
	heartbeatInfoLen   = 16
	maxEventsQueued    = 1 << 16
	eventOverhead      = 64
	defaultPeerMaxMsg  = 65536
	delayedAckMax      = 200 * time.Millisecond
	defaultRTOInitial  = 500 * time.Millisecond
	defaultRTOMin      = 220 * time.Millisecond
	defaultRTOMax      = 60 * time.Second
	defaultMaxRtx      = 10
	defaultMaxInitRtx  = 8
	defaultHBInterval  = 30 * time.Second
	initialCwndPackets = 10
)

// Association is a sans-I/O SCTP association. It is not goroutine-safe:
// the owner (the peer connection's transport loop) serialises calls.
type Association struct {
	cfg Config
	lim Limits
	rnd io.Reader
	mtu int

	st  assocState
	now time.Time // last instant seen

	myTag, peerTag               uint32
	myInitialTSN, peerInitialTSN uint32
	cookieKey                    [32]byte

	// Negotiated at setup.
	numOut, numIn    uint16
	useForwardTSN    bool
	useReconfig      bool
	useIData         bool
	peerZeroChecksum bool
	peerMaxMessage   int

	// Handshake.
	t1        time.Time
	t1Count   int
	t1RTO     time.Duration
	cookie    []byte // to echo
	ctlOut    [][]byte
	connected bool // EventConnected emitted

	// Shutdown.
	t2      time.Time
	t2Count int

	// Heartbeat.
	hbAt      time.Time
	hbPending bool
	hbNonce   uint64
	hbSentAt  time.Time

	// Retransmission state shared by T3, heartbeats and reconfig.
	srtt, rttvar, rto time.Duration
	rttMeasured       bool
	errorCount        int

	snd sender
	rcv receiver
	rc  reconfigState

	events     []Event
	eventBytes int

	stats    Stats
	chunkBuf []chunk
	gapBuf   []gapBlock
}

// New creates an association.
func New(c Config) *Association {
	a := &Association{cfg: c, lim: c.Limits.withDefaults()}
	if a.cfg.LocalPort == 0 {
		a.cfg.LocalPort = 5000
	}
	if a.cfg.RemotePort == 0 {
		a.cfg.RemotePort = 5000
	}
	a.mtu = c.MTU
	if a.mtu == 0 {
		a.mtu = defaultMTU
	}
	if a.mtu < minMTU {
		a.mtu = minMTU
	}
	if a.mtu > maxMTU {
		a.mtu = maxMTU
	}
	a.mtu &^= 3
	a.peerMaxMessage = c.MaxMessageSize
	if a.peerMaxMessage <= 0 {
		a.peerMaxMessage = defaultPeerMaxMsg
	}
	if a.cfg.RTOInitial <= 0 {
		a.cfg.RTOInitial = defaultRTOInitial
	}
	if a.cfg.RTOMin <= 0 {
		a.cfg.RTOMin = defaultRTOMin
	}
	if a.cfg.RTOMax <= 0 {
		a.cfg.RTOMax = defaultRTOMax
	}
	if a.cfg.RTOMin > a.cfg.RTOMax {
		a.cfg.RTOMin = a.cfg.RTOMax
	}
	if a.cfg.MaxRetransmissions == 0 {
		a.cfg.MaxRetransmissions = defaultMaxRtx
	}
	if a.cfg.MaxInitRetransmits == 0 {
		a.cfg.MaxInitRetransmits = defaultMaxInitRtx
	}
	if a.cfg.HeartbeatInterval == 0 {
		a.cfg.HeartbeatInterval = defaultHBInterval
	}
	a.rnd = c.Rand
	if a.rnd == nil {
		a.rnd = rand.Reader
	}
	var seed [44]byte
	if _, err := io.ReadFull(a.rnd, seed[:]); err != nil {
		// A failing random source is a programming error of the
		// embedder; fall back to crypto/rand.
		_, _ = rand.Read(seed[:])
	}
	a.myTag = binary.BigEndian.Uint32(seed[0:])
	if a.myTag == 0 {
		a.myTag = 1
	}
	a.myInitialTSN = binary.BigEndian.Uint32(seed[4:])
	copy(a.cookieKey[:], seed[8:40])
	a.hbNonce = uint64(binary.BigEndian.Uint32(seed[40:]))
	a.rto = a.cfg.RTOInitial
	a.numOut = uint16(a.lim.MaxStreams)
	a.numIn = uint16(a.lim.MaxStreams)
	a.snd.init(a)
	a.rcv.init(a)
	a.rc.init(a)
	return a
}

func (a *Association) timeNow() time.Time {
	if a.cfg.Clock != nil {
		return a.cfg.Clock.Now()
	}
	return a.now
}

// State returns the protocol state (for tests and debugging).
func (a *Association) State() string { return a.st.String() }

// Connected reports whether the association is established (and not yet
// shutting down or dead).
func (a *Association) Connected() bool { return a.st == stEstablished }

// MaxMessageSize returns the largest message Send accepts (the peer's
// max-message-size).
func (a *Association) MaxMessageSize() int { return a.peerMaxMessage }

// SetMaxMessageSize updates the peer's max-message-size (a renegotiated
// remote description).
func (a *Association) SetMaxMessageSize(n int) {
	if n <= 0 {
		n = defaultPeerMaxMsg
	}
	a.peerMaxMessage = n
}

// Streams returns the negotiated outgoing and incoming stream counts
// (RTCSctpTransport.maxChannels is the smaller one).
func (a *Association) Streams() (out, in int) { return int(a.numOut), int(a.numIn) }

// Stats returns the counters.
func (a *Association) Stats() Stats {
	s := a.stats
	s.Cwnd = a.snd.cwnd
	s.Ssthresh = a.snd.ssthresh
	s.FlightSize = a.snd.flight
	s.PeerRwnd = a.snd.peerRwnd
	s.SRTT = a.srtt
	s.RTO = a.rto
	s.Interleaving = a.useIData
	s.ZeroChecksum = a.peerZeroChecksum && !a.cfg.NoZeroChecksum
	s.ReassemblyBytes = a.rcv.bytes
	return s
}

// Connect starts the association (INIT); both sides call it (WebRTC uses
// simultaneous open).
func (a *Association) Connect(now time.Time) {
	a.now = now
	if a.st != stClosed {
		return
	}
	a.st = stCookieWait
	a.t1Count = 0
	a.t1RTO = a.cfg.RTOInitial
	a.queueCtl(a.buildInit(false, 0, nil))
	a.t1 = now.Add(a.t1RTO)
}

// Close aborts the association (ABORT comes out of the next Poll).
func (a *Association) Close() {
	if a.st == stDead {
		return
	}
	if a.st != stClosed {
		w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.abortTag(), 64)
		off := w.beginChunk(ctAbort, 0)
		w.u16(causeUserAbort)
		w.u16(4)
		w.endChunk(off)
		a.queueCtl(w.finish(false))
	}
	a.die(nil)
}

// Shutdown starts a graceful shutdown: queued data is sent and
// acknowledged first, then SHUTDOWN/SHUTDOWN ACK/SHUTDOWN COMPLETE are
// exchanged and EventClosed (Err nil) follows.
func (a *Association) Shutdown() {
	switch a.st {
	case stEstablished:
		a.st = stShutdownPending
	case stClosed, stCookieWait, stCookieEchoed:
		a.die(nil)
	}
}

func (a *Association) abortTag() uint32 {
	if a.peerTag != 0 {
		return a.peerTag
	}
	return 0
}

// die moves to the terminal state and reports EventClosed once.
func (a *Association) die(err error) {
	if a.st == stDead {
		return
	}
	a.st = stDead
	a.t1, a.t2, a.hbAt = time.Time{}, time.Time{}, time.Time{}
	a.snd.shutdown()
	a.rc.shutdown()
	a.pushEvent(Event{Kind: EventClosed, Err: err})
}

func (a *Association) abort(cause uint16, info string) {
	a.abortErr(cause, info, fmt.Errorf("sctp: %s: %s", causeName(cause), info))
}

// abortErr sends ABORT with cause and info and closes with err.
func (a *Association) abortErr(cause uint16, info string, err error) {
	if a.st == stDead {
		return
	}
	if a.st != stClosed {
		w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.abortTag(), 128)
		off := w.beginChunk(ctAbort, 0)
		w.u16(cause)
		w.u16(uint16(4 + len(info)))
		w.bytes([]byte(info))
		for w.len()%4 != 0 {
			w.u8(0)
		}
		w.endChunk(off)
		a.queueCtl(w.finish(false))
	}
	a.die(err)
}

func (a *Association) queueCtl(p []byte) {
	if len(a.ctlOut) >= maxCtlQueue {
		return
	}
	a.ctlOut = append(a.ctlOut, p)
}

func eventSize(e Event) int {
	return len(e.Data) + len(e.Streams)*2 + eventOverhead
}

func (a *Association) pushEvent(e Event) {
	if len(a.events) >= maxEventsQueued && (e.Kind == EventMessage || e.Kind == EventStreamsReset) {
		// Unreachable with a draining owner (the receive window bounds
		// the queued bytes); refuse rather than grow without bound.
		a.stats.DroppedChunks++
		return
	}
	a.eventBytes += eventSize(e)
	a.events = append(a.events, e)
}

// Events returns and clears pending events.
func (a *Association) Events() []Event { return a.NextEvents(0) }

// NextEvents returns at most max pending events (all if max <= 0) and
// keeps the rest queued. Queued messages count against the receive
// window, so an owner that drains slowly back-pressures the peer.
func (a *Association) NextEvents(max int) []Event {
	if len(a.events) == 0 {
		return nil
	}
	n := len(a.events)
	if max > 0 && max < n {
		n = max
	}
	out := make([]Event, n)
	copy(out, a.events)
	for _, e := range out {
		a.eventBytes -= eventSize(e)
	}
	if n == len(a.events) {
		a.events = a.events[:0]
		if cap(a.events) > 1024 {
			a.events = nil
		}
	} else {
		rest := copy(a.events, a.events[n:])
		for i := rest; i < len(a.events); i++ {
			a.events[i] = Event{}
		}
		a.events = a.events[:rest]
	}
	a.rcv.windowOpened()
	return out
}

// buildInit returns an INIT (ack=false) or INIT ACK packet. For INIT ACK,
// vtag is the peer's initiate tag and cookie the state cookie.
func (a *Association) buildInit(ack bool, vtag uint32, cookie []byte, unrecognized ...[]byte) []byte {
	typ := uint8(ctInit)
	if ack {
		typ = ctInitAck
	}
	w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, vtag, 256+len(cookie))
	off := w.beginChunk(typ, 0)
	w.u32(a.myTag)
	w.u32(uint32(a.lim.ReceiveWindow))
	w.u16(uint16(a.lim.MaxStreams))
	w.u16(uint16(a.lim.MaxStreams))
	w.u32(a.myInitialTSN)
	if ack {
		w.param(ptStateCookie, cookie)
	}
	ext := []byte{ctForwardTSN, ctReconfig}
	if a.cfg.EnableInterleaving {
		ext = append(ext, ctIData, ctIForwardTSN)
	}
	w.param(ptSupportedExt, ext)
	w.param(ptForwardTSN, nil)
	if !a.cfg.NoZeroChecksum {
		var v [4]byte
		binary.BigEndian.PutUint32(v[:], zeroChecksumDTLS)
		w.param(ptZeroChecksum, v[:])
	}
	for _, u := range unrecognized {
		w.param(ptUnrecognized, u)
	}
	w.endChunk(off)
	return w.finish(false) // packets with INIT/INIT ACK always carry a CRC
}

// Cookie layout (all big endian), then a 16-byte HMAC-SHA256 tag:
//
//	0  version (1), flags (1), reserved (2)
//	4  created, unix nanoseconds of the creator's clock (8)
//	12 my tag (4), peer tag (4), my initial TSN (4), peer initial TSN (4)
//	28 peer a_rwnd (4), peer OS (2), peer MIS (2)
//	36 reserved (8)
const (
	cookieFwd   = 1 << 0
	cookieRecfg = 1 << 1
	cookieIData = 1 << 2
	cookieZC    = 1 << 3
)

func (a *Association) makeCookie(now time.Time, peer *initChunk) []byte {
	c := make([]byte, cookieLen)
	c[0] = 1
	var f byte
	if peer.forwardTSN {
		f |= cookieFwd
	}
	if peer.reconfig {
		f |= cookieRecfg
	}
	if peer.idata {
		f |= cookieIData
	}
	if peer.zeroChecksum {
		f |= cookieZC
	}
	c[1] = f
	binary.BigEndian.PutUint64(c[4:], uint64(now.UnixNano()))
	binary.BigEndian.PutUint32(c[12:], a.myTag)
	binary.BigEndian.PutUint32(c[16:], peer.initiateTag)
	binary.BigEndian.PutUint32(c[20:], a.myInitialTSN)
	binary.BigEndian.PutUint32(c[24:], peer.initialTSN)
	binary.BigEndian.PutUint32(c[28:], peer.arwnd)
	binary.BigEndian.PutUint16(c[32:], peer.numOut)
	binary.BigEndian.PutUint16(c[34:], peer.numIn)
	m := hmac.New(sha256.New, a.cookieKey[:])
	m.Write(c[:44])
	copy(c[44:], m.Sum(nil)[:16])
	return c
}

// openCookie verifies a cookie and returns the peer's INIT parameters.
func (a *Association) openCookie(now time.Time, c []byte) (initChunk, bool) {
	var p initChunk
	if len(c) != cookieLen || c[0] != 1 {
		return p, false
	}
	m := hmac.New(sha256.New, a.cookieKey[:])
	m.Write(c[:44])
	if !hmac.Equal(m.Sum(nil)[:16], c[44:]) {
		return p, false
	}
	created := time.Unix(0, int64(binary.BigEndian.Uint64(c[4:])))
	if age := now.Sub(created); age > cookieLifetime || age < -cookieLifetime {
		return p, false
	}
	if binary.BigEndian.Uint32(c[12:]) != a.myTag || binary.BigEndian.Uint32(c[20:]) != a.myInitialTSN {
		return p, false
	}
	f := c[1]
	p.forwardTSN = f&cookieFwd != 0
	p.reconfig = f&cookieRecfg != 0
	p.idata = f&cookieIData != 0
	p.zeroChecksum = f&cookieZC != 0
	p.initiateTag = binary.BigEndian.Uint32(c[16:])
	p.initialTSN = binary.BigEndian.Uint32(c[24:])
	p.arwnd = binary.BigEndian.Uint32(c[28:])
	p.numOut = binary.BigEndian.Uint16(c[32:])
	p.numIn = binary.BigEndian.Uint16(c[34:])
	return p, p.initiateTag != 0
}

// adoptPeer records the peer's INIT parameters.
func (a *Association) adoptPeer(p *initChunk) {
	a.peerTag = p.initiateTag
	a.peerInitialTSN = p.initialTSN
	ours := uint16(a.lim.MaxStreams)
	a.numOut = min(ours, p.numIn)
	a.numIn = min(ours, p.numOut)
	a.useForwardTSN = p.forwardTSN
	a.useReconfig = p.reconfig
	a.useIData = a.cfg.EnableInterleaving && p.idata
	a.peerZeroChecksum = p.zeroChecksum
	a.snd.peerRwnd = int(min(p.arwnd, 1<<30))
	a.snd.peerWindow = max(a.snd.peerRwnd, 4*a.mtu)
	a.snd.ssthresh = max(a.snd.peerRwnd, 4*a.mtu)
	a.rcv.start(p.initialTSN - 1)
	a.rc.start(p.initialTSN)
}

func (a *Association) establish(now time.Time) {
	a.st = stEstablished
	a.t1 = time.Time{}
	a.cookie = nil
	a.errorCount = 0
	if a.cfg.HeartbeatInterval > 0 {
		a.hbAt = now.Add(a.cfg.HeartbeatInterval)
	}
	if !a.connected {
		a.connected = true
		a.pushEvent(Event{Kind: EventConnected})
	}
}

// HandlePacket consumes one SCTP packet (a DTLS application data record).
func (a *Association) HandlePacket(now time.Time, b []byte) {
	a.now = now
	if a.st == stDead {
		return
	}
	defer func() {
		// Defence in depth only: every parser is bounded and checked.
		if r := recover(); r != nil {
			a.abort(causeProtocolViolation, "internal error")
		}
	}()
	p, err := parsePacket(b, a.chunkBuf)
	a.chunkBuf = p.chunks[:0]
	if err != nil || p.srcPort != a.cfg.RemotePort || p.dstPort != a.cfg.LocalPort {
		a.stats.BadPackets++
		return
	}
	first := p.chunks[0]
	if first.typ == ctInit {
		if !checksumOK(b) || len(p.chunks) != 1 || p.vtag != 0 {
			a.stats.BadPackets++
			return
		}
		a.stats.PacketsReceived++
		a.handleInit(now, first)
		return
	}
	if !(p.checksum == 0 && !a.cfg.NoZeroChecksum) && !checksumOK(b) {
		a.stats.BadPackets++
		return
	}
	// Verification tag (RFC 9260 8.5.1).
	switch {
	case first.typ == ctAbort && first.flags&flagT != 0,
		first.typ == ctShutdownComplete && first.flags&flagT != 0:
		if len(p.chunks) != 1 || a.peerTag == 0 || p.vtag != a.peerTag {
			a.stats.BadPackets++
			return
		}
	default:
		if p.vtag != a.myTag {
			a.stats.BadPackets++
			return
		}
	}
	a.stats.PacketsReceived++
	hadData := false
	seenSack := false
	reconfigChunks := 0
	reconfigReq := false
	var unrecognized [][]byte
	for _, c := range p.chunks {
		if a.st == stDead {
			return
		}
		switch c.typ {
		case ctData, ctIData:
			if !a.acceptsData() {
				continue
			}
			if (c.typ == ctIData) != a.useIData {
				a.abort(causeProtocolViolation, "DATA/I-DATA does not match the negotiated mode")
				return
			}
			d, err := parseData(c)
			if err != nil {
				a.abort(causeProtocolViolation, err.Error())
				return
			}
			if len(d.data) == 0 {
				a.abort(causeNoUserData, "")
				return
			}
			hadData = true
			a.rcv.onData(now, &d)
		case ctSack:
			if a.st < stEstablished || seenSack {
				continue
			}
			s, err := parseSack(c.value, a.gapBuf)
			a.gapBuf = s.gaps[:0]
			if err != nil {
				a.stats.BadPackets++
				continue
			}
			seenSack = true
			a.snd.onSack(now, &s)
		case ctInitAck:
			a.handleInitAck(now, c)
		case ctCookieEcho:
			a.handleCookieEcho(now, c)
		case ctCookieAck:
			if a.st == stCookieEchoed {
				a.establish(now)
			}
		case ctHeartbeat:
			a.handleHeartbeat(c)
		case ctHeartbeatAck:
			a.handleHeartbeatAck(now, c)
		case ctAbort:
			msg := "no cause"
			if cs := parseCauses(c.value); len(cs) > 0 {
				msg = causeName(cs[0].code)
				if cs[0].code == causeUserAbort || cs[0].code == causeProtocolViolation {
					if s := printable(cs[0].info); s != "" {
						msg += ": " + s
					}
				}
			}
			a.die(fmt.Errorf("%w: %s", ErrAborted, msg))
			return
		case ctError:
			// Informational; a stale cookie in COOKIE-ECHOED restarts the
			// handshake timer path (the T1 retransmission sends a fresh
			// INIT when the cookie keeps failing).
			for _, ce := range parseCauses(c.value) {
				if ce.code == causeStaleCookie && a.st == stCookieEchoed {
					a.st = stCookieWait
					a.cookie = nil
					a.queueCtl(a.buildInit(false, 0, nil))
				}
			}
		case ctShutdown:
			a.handleShutdown(now, c)
		case ctShutdownAck:
			if a.st == stShutdownSent || a.st == stShutdownAckSent {
				w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, 16)
				off := w.beginChunk(ctShutdownComplete, 0)
				w.endChunk(off)
				a.queueCtl(w.finish(a.zc()))
				a.die(nil)
				return
			}
		case ctShutdownComplete:
			if a.st == stShutdownAckSent {
				a.die(nil)
			}
			return
		case ctForwardTSN, ctIForwardTSN:
			if !a.acceptsData() || !a.useForwardTSN {
				continue
			}
			if (c.typ == ctIForwardTSN) != a.useIData {
				a.abort(causeProtocolViolation, "FORWARD-TSN type does not match the negotiated mode")
				return
			}
			f, err := parseForwardTSN(c)
			if err != nil {
				a.stats.BadPackets++
				continue
			}
			hadData = true
			a.rcv.onForwardTSN(now, &f)
		case ctReconfig:
			// Allow up to 2 RE-CONFIG chunks per packet so a peer can bundle
			// its response to our reset and its own reset request in separate
			// chunks, while capping peer requests to 1 per packet (RFC 6525
			// 5.1) to prevent bundled RE-CONFIG amplification.
			if a.st >= stEstablished && a.useReconfig && reconfigChunks < 2 {
				reconfigChunks++
				a.rc.onChunk(now, c.value, &reconfigReq)
			}
		case ctPad:
		case ctInit:
			// INIT bundled with other chunks: discard the packet rest.
			return
		default:
			switch c.typ >> 6 {
			case 0:
				return
			case 1:
				if len(unrecognized) < 4 {
					unrecognized = append(unrecognized, rawChunk(c))
				}
				a.sendErrorUnrecognized(unrecognized)
				return
			case 2:
			case 3:
				if len(unrecognized) < 4 {
					unrecognized = append(unrecognized, rawChunk(c))
				}
			}
		}
	}
	if len(unrecognized) > 0 {
		a.sendErrorUnrecognized(unrecognized)
	}
	if hadData {
		a.rcv.afterPacket(now)
	}
	a.rc.checkDeferred(now)
}

func printable(b []byte) string {
	if len(b) > 128 {
		b = b[:128]
	}
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c >= 0x20 && c < 0x7f {
			out = append(out, c)
		}
	}
	return string(out)
}

func rawChunk(c chunk) []byte {
	v := c.value
	if len(v) > 128 {
		v = v[:128]
	}
	b := []byte{c.typ, c.flags, 0, 0}
	binary.BigEndian.PutUint16(b[2:], uint16(4+len(v)))
	return append(b, v...)
}

func (a *Association) sendErrorUnrecognized(chunks [][]byte) {
	if a.peerTag == 0 {
		return
	}
	w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, 600)
	off := w.beginChunk(ctError, 0)
	for _, c := range chunks {
		w.u16(causeUnrecognizedChunk)
		w.u16(uint16(4 + len(c)))
		w.bytes(c)
		for w.len()%4 != 0 {
			w.u8(0)
		}
	}
	w.endChunk(off)
	a.queueCtl(w.finish(a.zc()))
}

func (a *Association) acceptsData() bool {
	switch a.st {
	case stEstablished, stShutdownPending, stShutdownSent:
		return true
	}
	return false
}

// zc reports whether outgoing packets may carry a zero checksum.
func (a *Association) zc() bool { return a.peerZeroChecksum && !a.cfg.NoZeroChecksum }

func (a *Association) handleInit(now time.Time, c chunk) {
	p, err := parseInit(c.value)
	if err != nil {
		a.stats.BadPackets++
		return
	}
	switch a.st {
	case stClosed, stCookieWait, stCookieEchoed:
		// RFC 9260 5.2.1: answer with our own tag and initial TSN.
		cookie := a.makeCookie(now, &p)
		a.queueCtl(a.buildInit(true, p.initiateTag, cookie, p.unrecognized...))
	default:
		// An INIT on an established association is a restart attempt
		// (or a stale duplicate): restarts are refused.
		a.stats.RestartsRefused++
	}
}

func (a *Association) handleInitAck(now time.Time, c chunk) {
	if a.st != stCookieWait {
		return
	}
	p, err := parseInit(c.value)
	if err != nil || p.cookie == nil || len(p.cookie) > 1024 {
		a.stats.BadPackets++
		return
	}
	a.adoptPeer(&p)
	a.cookie = append([]byte(nil), p.cookie...)
	a.st = stCookieEchoed
	a.t1Count = 0
	a.t1RTO = a.cfg.RTOInitial
	a.queueCtl(a.buildCookieEcho())
	a.t1 = now.Add(a.t1RTO)
}

func (a *Association) buildCookieEcho() []byte {
	w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, 32+len(a.cookie))
	off := w.beginChunk(ctCookieEcho, 0)
	w.bytes(a.cookie)
	w.endChunk(off)
	return w.finish(a.zc())
}

func (a *Association) handleCookieEcho(now time.Time, c chunk) {
	p, ok := a.openCookie(now, c.value)
	if !ok {
		a.stats.BadPackets++
		return
	}
	switch a.st {
	case stClosed, stCookieWait, stCookieEchoed:
		a.adoptPeer(&p)
		a.establish(now)
	case stEstablished, stShutdownPending:
		if p.initiateTag != a.peerTag {
			// Restart (RFC 9260 5.2.4 case A): refused.
			a.stats.RestartsRefused++
			return
		}
	default:
		return
	}
	w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, 16)
	off := w.beginChunk(ctCookieAck, 0)
	w.endChunk(off)
	a.queueCtl(w.finish(a.zc()))
}

func (a *Association) handleHeartbeat(c chunk) {
	if a.peerTag == 0 || len(c.value) > 1024 {
		return
	}
	w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, 16+len(c.value))
	off := w.beginChunk(ctHeartbeatAck, 0)
	w.bytes(c.value)
	w.endChunk(off)
	a.queueCtl(w.finish(a.zc()))
}

func (a *Association) handleHeartbeatAck(now time.Time, c chunk) {
	ps, _ := parseParams(c.value)
	for _, p := range ps {
		if p.typ != ptHeartbeatInfo || len(p.value) != heartbeatInfoLen || !a.hbPending {
			continue
		}
		if binary.BigEndian.Uint64(p.value[8:]) != a.hbNonce {
			continue
		}
		a.hbPending = false
		a.errorCount = 0
		sent := time.Unix(0, int64(binary.BigEndian.Uint64(p.value)))
		if sent.Equal(a.hbSentAt) {
			a.updateRTT(now.Sub(sent))
		}
	}
}

func (a *Association) handleShutdown(now time.Time, c chunk) {
	if len(c.value) < 4 {
		return
	}
	switch a.st {
	case stEstablished, stShutdownPending, stShutdownReceived:
		cum := binary.BigEndian.Uint32(c.value)
		s := sackChunk{cumTSN: cum, arwnd: uint32(max(a.snd.peerRwnd+a.snd.flight, 0))}
		a.snd.onSack(now, &s)
		a.st = stShutdownReceived
	case stShutdownSent:
		// Simultaneous shutdown: answer with SHUTDOWN ACK.
		a.st = stShutdownReceived
	}
}

// updateRTT feeds an RTT sample into the RTO estimator (RFC 9260 6.3.1).
func (a *Association) updateRTT(r time.Duration) {
	if r < 0 || r > time.Minute {
		return
	}
	if !a.rttMeasured {
		a.srtt = r
		a.rttvar = r / 2
		a.rttMeasured = true
	} else {
		d := a.srtt - r
		if d < 0 {
			d = -d
		}
		a.rttvar = (3*a.rttvar + d) / 4
		a.srtt = (7*a.srtt + r) / 8
	}
	a.rto = a.srtt + 4*a.rttvar
	a.clampRTO()
}

func (a *Association) clampRTO() {
	if a.rto < a.cfg.RTOMin {
		a.rto = a.cfg.RTOMin
	}
	if a.rto > a.cfg.RTOMax {
		a.rto = a.cfg.RTOMax
	}
}

// backoff doubles the RTO after a timeout.
func (a *Association) backoff() {
	a.rto *= 2
	a.clampRTO()
}

// countError increments the association error counter; it reports false
// (and aborts) when the limit is passed.
func (a *Association) countError() bool {
	a.errorCount++
	if a.cfg.MaxRetransmissions >= 0 && a.errorCount > a.cfg.MaxRetransmissions {
		a.abortErr(causeProtocolViolation, "too many retransmissions", fmt.Errorf("%w: retransmission limit", ErrTimeout))
		return false
	}
	return true
}

// Poll returns packets to send and the next deadline.
func (a *Association) Poll(now time.Time) (out [][]byte, next time.Time) {
	a.now = now
	defer func() {
		if r := recover(); r != nil {
			a.abort(causeProtocolViolation, "internal error")
			out = append(out, a.ctlOut...)
			a.ctlOut = nil
			next = time.Time{}
		}
	}()
	a.timers(now)
	out = append(out, a.ctlOut...)
	for i := range a.ctlOut {
		a.ctlOut[i] = nil
	}
	a.ctlOut = a.ctlOut[:0]
	switch a.st {
	case stEstablished, stShutdownPending, stShutdownSent, stShutdownReceived, stShutdownAckSent:
		out = a.snd.build(now, out)
		a.shutdownProgress(now, &out)
	}
	for _, p := range out {
		a.stats.PacketsSent++
		_ = p
	}
	return out, a.nextDeadline()
}

func (a *Association) shutdownProgress(now time.Time, out *[][]byte) {
	switch a.st {
	case stShutdownPending:
		if a.snd.idle() {
			a.st = stShutdownSent
			a.t2Count = 0
			*out = append(*out, a.buildShutdown())
			a.t2 = now.Add(a.rto)
		}
	case stShutdownReceived:
		if a.snd.idle() {
			a.st = stShutdownAckSent
			a.t2Count = 0
			*out = append(*out, a.buildShutdownAck())
			a.t2 = now.Add(a.rto)
		}
	}
}

func (a *Association) buildShutdown() []byte {
	w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, 16)
	off := w.beginChunk(ctShutdown, 0)
	w.u32(a.rcv.cum)
	w.endChunk(off)
	return w.finish(a.zc())
}

func (a *Association) buildShutdownAck() []byte {
	w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, 16)
	off := w.beginChunk(ctShutdownAck, 0)
	w.endChunk(off)
	return w.finish(a.zc())
}

func due(t, now time.Time) bool { return !t.IsZero() && !now.Before(t) }

func (a *Association) timers(now time.Time) {
	if due(a.t1, now) {
		a.t1Count++
		if a.cfg.MaxInitRetransmits >= 0 && a.t1Count > a.cfg.MaxInitRetransmits {
			a.die(fmt.Errorf("%w: handshake", ErrTimeout))
			return
		}
		a.t1RTO = min(a.t1RTO*2, a.cfg.RTOMax)
		switch a.st {
		case stCookieWait:
			a.queueCtl(a.buildInit(false, 0, nil))
		case stCookieEchoed:
			a.queueCtl(a.buildCookieEcho())
		}
		a.t1 = now.Add(a.t1RTO)
	}
	if due(a.t2, now) {
		a.t2 = time.Time{}
		if !a.countError() {
			return
		}
		a.backoff()
		switch a.st {
		case stShutdownSent:
			a.queueCtl(a.buildShutdown())
			a.t2 = now.Add(a.rto)
		case stShutdownAckSent:
			a.queueCtl(a.buildShutdownAck())
			a.t2 = now.Add(a.rto)
		}
	}
	if due(a.hbAt, now) && a.st == stEstablished {
		if a.hbPending {
			if !a.countError() {
				return
			}
			a.backoff()
		}
		a.sendHeartbeat(now)
		a.hbAt = now.Add(a.cfg.HeartbeatInterval + a.rto)
	}
	if a.st == stDead {
		return
	}
	a.snd.timers(now)
	if a.st == stDead {
		return
	}
	a.rc.timers(now)
	a.rcv.timers(now)
}

func (a *Association) sendHeartbeat(now time.Time) {
	a.hbNonce++
	a.hbPending = true
	a.hbSentAt = time.Unix(0, now.UnixNano())
	var info [heartbeatInfoLen]byte
	binary.BigEndian.PutUint64(info[:], uint64(now.UnixNano()))
	binary.BigEndian.PutUint64(info[8:], a.hbNonce)
	w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, 48)
	off := w.beginChunk(ctHeartbeat, 0)
	w.param(ptHeartbeatInfo, info[:])
	w.endChunk(off)
	a.queueCtl(w.finish(a.zc()))
}

func (a *Association) nextDeadline() time.Time {
	if a.st == stDead {
		return time.Time{}
	}
	var n time.Time
	for _, t := range [...]time.Time{a.t1, a.t2, a.hbAt, a.snd.t3, a.rcv.ackAt, a.rc.timer} {
		if !t.IsZero() && (n.IsZero() || t.Before(n)) {
			n = t
		}
	}
	return n
}

// Send queues a message; ErrWouldBlock over the send-buffer cap.
func (a *Association) Send(stream uint16, ppid uint32, data []byte, o SendOptions) error {
	return a.snd.send(stream, ppid, data, o)
}

// BufferedAmount returns the queued, not yet transmitted bytes of a
// stream.
func (a *Association) BufferedAmount(stream uint16) int {
	if s := a.snd.streams[stream]; s != nil {
		return int(s.buffered)
	}
	return 0
}

// SetBufferedAmountLowThreshold sets when EventBufferedAmountLow fires
// (when BufferedAmount falls from above n to n or below).
func (a *Association) SetBufferedAmountLowThreshold(stream uint16, n int) {
	if n < 0 {
		n = 0
	}
	if s := a.snd.stream(stream); s != nil {
		s.lowThreshold = int64(n)
	}
}

// ResetStreams resets outgoing streams (closing data channels). Queued
// messages of those streams are sent first; Send on them fails until the
// reset completes (EventOutgoingStreamsReset).
func (a *Association) ResetStreams(ids ...uint16) error {
	return a.rc.resetStreams(ids)
}

var _ = rtc.ErrClosed
