package sctp

import (
	"encoding/binary"
	"fmt"
	"time"

	"browser/rtc"
)

// outStream is the send side of one stream.
type outStream struct {
	id           uint16
	queue        []*outMsg // messages not yet fully cut into chunks
	buffered     int64     // unsent bytes (BufferedAmount)
	lowThreshold int64
	nextSSN      uint16 // DATA, ordered
	nextMID      uint32 // I-DATA, ordered
	nextUMID     uint32 // I-DATA, unordered
	resetPending bool   // ResetStreams called; Send refused until done
	inRR         bool
}

// outMsg is one queued message.
type outMsg struct {
	s         *outStream
	ppid      uint32
	data      []byte
	off       int // bytes already cut into chunks
	unordered bool
	maxRtx    int // -1: unlimited
	expires   time.Time
	ssn       uint16
	mid       uint32
	started   bool
	nextFSN   uint32
	firstTSN  uint32
	lastTSN   uint32
	abandoned bool
}

// sentChunk is a DATA chunk that has a TSN (in flight, acked by a gap
// block, waiting for retransmission or abandoned).
type sentChunk struct {
	tsn      uint32
	msg      *outMsg
	fsn      uint32
	flags    uint8
	data     []byte
	sentAt   time.Time
	nsent    int
	miss     int
	acked    bool
	inFlight bool
	rtx      bool
	fastRtx  bool // fast-retransmitted once already
	abandon  bool
}

type sender struct {
	a       *Association
	streams map[uint16]*outStream
	rr      []*outStream
	rrPos   int
	cur     *outMsg // DATA mode: the message being cut (fragments must be consecutive TSNs)
	total   int64   // unsent bytes of all streams

	nextTSN uint32
	cumAck  uint32       // highest TSN cumulatively acked by the peer
	q       []*sentChunk // q[qHead+i] has TSN cumAck+1+i
	qHead   int
	qBytes  int64 // payload bytes of un-cum-acked chunks in q

	flight   int // bytes of chunks in flight
	cwnd     int
	ssthresh int
	pba      int // partial_bytes_acked
	peerRwnd int
	inFR     bool
	frExit   uint32
	rtxCount int
	fastRtx  bool // the next packet may ignore cwnd (fast retransmit)
	t3       time.Time

	// I-DATA: full sizes of the messages started but not yet cut
	// completely, and the peer's initial window. New messages start only
	// while the started ones fit in half that window, so a receiver can
	// always complete what it holds (partial messages cannot fill its
	// window and stall the association).
	started    int
	peerWindow int

	advPeerAck uint32 // Advanced.Peer.Ack.Point (RFC 3758)
	fwdPending bool
	fwdSentAt  time.Time
}

func (s *sender) init(a *Association) {
	s.a = a
	s.streams = make(map[uint16]*outStream)
	s.nextTSN = a.myInitialTSN
	s.cumAck = a.myInitialTSN - 1
	s.advPeerAck = s.cumAck
	s.cwnd = initialCwndPackets * a.mtu
	s.ssthresh = 1 << 30
	s.peerRwnd = a.lim.ReceiveWindow
	s.peerWindow = a.lim.ReceiveWindow
}

func (s *sender) stream(id uint16) *outStream {
	if int(id) >= int(s.a.numOut) {
		return nil
	}
	st := s.streams[id]
	if st == nil {
		st = &outStream{id: id}
		s.streams[id] = st
	}
	return st
}

func (s *sender) send(id uint16, ppid uint32, data []byte, o SendOptions) error {
	a := s.a
	switch a.st {
	case stClosed, stCookieWait, stCookieEchoed, stEstablished:
	default:
		return fmt.Errorf("sctp: association %s: %w", a.st, rtc.ErrClosed)
	}
	if len(data) == 0 {
		return fmt.Errorf("sctp: empty message: %w", rtc.ErrCorrupt)
	}
	if len(data) > a.peerMaxMessage {
		return fmt.Errorf("sctp: message of %d bytes over the peer's limit %d: %w", len(data), a.peerMaxMessage, rtc.ErrTooLarge)
	}
	st := s.stream(id)
	if st == nil {
		return fmt.Errorf("sctp: stream %d out of range: %w", id, rtc.ErrBudget)
	}
	if st.resetPending {
		return fmt.Errorf("sctp: stream %d is being reset: %w", id, rtc.ErrClosed)
	}
	n := int64(len(data))
	if st.buffered+n > a.lim.MaxSendBuffered || s.total+s.qBytes+n > a.lim.MaxTotalSendBuffered {
		return ErrWouldBlock
	}
	m := &outMsg{s: st, ppid: ppid, data: append([]byte(nil), data...), unordered: o.Unordered, maxRtx: o.MaxRetransmits}
	if o.MaxRetransmits < 0 {
		m.maxRtx = -1
	}
	if o.Lifetime > 0 {
		m.expires = a.timeNow().Add(o.Lifetime)
	}
	st.queue = append(st.queue, m)
	st.buffered += n
	s.total += n
	if !st.inRR {
		st.inRR = true
		s.rr = append(s.rr, st)
	}
	return nil
}

// drained reports whether a stream has no unsent bytes (all its messages
// have TSNs), the condition for including it in a reset request.
func (s *sender) drained(st *outStream) bool {
	return len(st.queue) == 0 && (s.cur == nil || s.cur.s != st)
}

// idle reports whether everything was sent and acknowledged.
func (s *sender) idle() bool {
	return s.total == 0 && s.cur == nil && s.qHead == len(s.q)
}

func (s *sender) shutdown() {
	s.streams = map[uint16]*outStream{}
	s.rr = nil
	s.cur = nil
	s.total = 0
	s.q = nil
	s.qHead = 0
	s.qBytes = 0
	s.flight = 0
	s.t3 = time.Time{}
	s.rtxCount = 0
}

func (s *sender) outstanding() int { return len(s.q) - s.qHead }

// chunkAt returns the chunk with TSN tsn, or nil.
func (s *sender) chunkAt(tsn uint32) *sentChunk {
	i := int(tsn - s.cumAck - 1)
	if tsnLTE(tsn, s.cumAck) || i >= s.outstanding() {
		return nil
	}
	return s.q[s.qHead+i]
}

func (s *sender) consumed(st *outStream, n int64) {
	old := st.buffered
	st.buffered -= n
	s.total -= n
	if old > st.lowThreshold && st.buffered <= st.lowThreshold {
		s.a.pushEvent(Event{Kind: EventBufferedAmountLow, Stream: st.id})
	}
}

// prExpired reports whether partial reliability abandons chunk c's
// message now.
func (s *sender) prExpired(now time.Time, c *sentChunk) bool {
	if !s.a.useForwardTSN {
		return false
	}
	m := c.msg
	if m.maxRtx >= 0 && c.nsent > m.maxRtx {
		return true
	}
	return !m.expires.IsZero() && !now.Before(m.expires)
}

// abandon gives up on a message (RFC 3758): its chunks are no longer
// retransmitted and a FORWARD-TSN moves the peer past them.
func (s *sender) abandon(m *outMsg) {
	if m.abandoned {
		return
	}
	m.abandoned = true
	s.a.stats.MessagesAbandoned++
	if m.started {
		for t := m.firstTSN; ; t++ {
			if c := s.chunkAt(t); c != nil && c.msg == m {
				if c.inFlight {
					s.flight -= len(c.data)
					c.inFlight = false
				}
				if c.rtx {
					c.rtx = false
					s.rtxCount--
				}
				c.abandon = true
			}
			if t == m.lastTSN {
				break
			}
		}
	}
	if rem := len(m.data) - m.off; rem > 0 {
		if m.started && s.a.useIData {
			s.started -= len(m.data)
		}
		m.off = len(m.data)
		s.consumed(m.s, int64(rem))
		if s.cur == m {
			s.cur = nil
		}
		st := m.s
		for i, x := range st.queue {
			if x == m {
				copy(st.queue[i:], st.queue[i+1:])
				st.queue[len(st.queue)-1] = nil
				st.queue = st.queue[:len(st.queue)-1]
				break
			}
		}
	}
	m.data = nil
	s.updateAdvPeerAck()
}

func (s *sender) updateAdvPeerAck() {
	if tsnLT(s.advPeerAck, s.cumAck) {
		s.advPeerAck = s.cumAck
	}
	for {
		c := s.chunkAt(s.advPeerAck + 1)
		if c == nil || !c.abandon {
			break
		}
		s.advPeerAck++
	}
	if tsnLT(s.cumAck, s.advPeerAck) {
		s.fwdPending = true
	}
}

// markRtx flags a chunk for retransmission (or abandons its message).
func (s *sender) markRtx(now time.Time, c *sentChunk) {
	if c.abandon || c.acked {
		return
	}
	if s.prExpired(now, c) {
		s.abandon(c.msg)
		return
	}
	if c.inFlight {
		s.flight -= len(c.data)
		c.inFlight = false
	}
	if !c.rtx {
		c.rtx = true
		s.rtxCount++
	}
}

func (s *sender) timers(now time.Time) {
	if !due(s.t3, now) {
		return
	}
	s.t3 = time.Time{}
	anyInFlight := false
	for _, c := range s.q[s.qHead:] {
		if c.inFlight {
			anyInFlight = true
			break
		}
	}
	if !anyInFlight && !tsnLT(s.cumAck, s.advPeerAck) {
		return
	}
	a := s.a
	a.stats.T3Expiries++
	if !a.countError() {
		return
	}
	a.backoff()
	s.ssthresh = max(s.cwnd/2, 4*a.mtu)
	s.cwnd = a.mtu
	s.pba = 0
	s.inFR = false
	for _, c := range s.q[s.qHead:] {
		if c.inFlight {
			s.markRtx(now, c)
		}
	}
	if tsnLT(s.cumAck, s.advPeerAck) {
		s.fwdPending = true
	}
}

func (s *sender) onSack(now time.Time, k *sackChunk) {
	a := s.a
	if tsnLT(k.cumTSN, s.cumAck) {
		return // out of order SACK
	}
	if !tsnLT(k.cumTSN, s.nextTSN) {
		a.stats.BadPackets++
		return // acknowledges TSNs never sent
	}
	// Gap blocks must be ascending and disjoint (bounds the work below).
	prevEnd := uint16(0)
	for i, g := range k.gaps {
		if i > 0 && g.start <= prevEnd+1 {
			a.stats.BadPackets++
			return
		}
		prevEnd = g.end
	}
	flightBefore := s.flight
	bytesAcked := 0
	var rttFrom time.Time
	cumAdvanced := k.cumTSN != s.cumAck
	ack := func(c *sentChunk) {
		if c.acked {
			return
		}
		c.acked = true
		if !c.abandon {
			bytesAcked += len(c.data)
		}
		if c.inFlight {
			s.flight -= len(c.data)
			c.inFlight = false
		}
		if c.rtx {
			c.rtx = false
			s.rtxCount--
		}
		if c.nsent == 1 && !c.abandon && c.sentAt.After(rttFrom) {
			rttFrom = c.sentAt
		}
	}
	for s.cumAck != k.cumTSN {
		c := s.q[s.qHead]
		ack(c)
		s.qBytes -= int64(len(c.data))
		s.q[s.qHead] = nil
		s.qHead++
		s.cumAck++
	}
	if s.qHead > 256 && s.qHead*2 > len(s.q) {
		n := copy(s.q, s.q[s.qHead:])
		for i := n; i < len(s.q); i++ {
			s.q[i] = nil
		}
		s.q = s.q[:n]
		s.qHead = 0
	}
	// Gap blocks.
	var highestNew, highestGap uint32
	haveNew := false
	n := s.outstanding()
	for _, g := range k.gaps {
		lo, hi := int(g.start)-1, int(g.end)-1
		if lo >= n {
			break
		}
		if hi >= n {
			hi = n - 1
		}
		for i := lo; i <= hi; i++ {
			c := s.q[s.qHead+i]
			if !c.acked {
				ack(c)
				highestNew = c.tsn
				haveNew = true
			}
		}
		highestGap = s.cumAck + uint32(hi) + 1
	}
	// RFC 9260 8.1: reset the error counter only when the cumulative TSN
	// actually advances, not on gap-only SACKs.
	if cumAdvanced && bytesAcked > 0 {
		a.errorCount = 0
	}
	if !rttFrom.IsZero() {
		a.updateRTT(now.Sub(rttFrom))
	}
	// Miss indications and fast retransmit (RFC 9260 7.2.4, HTNA).
	if len(k.gaps) > 0 {
		limit := highestNew
		ok := haveNew
		if s.inFR && cumAdvanced {
			limit, ok = highestGap, true
		}
		if ok {
			entered := false
			for i := 0; i < n; i++ {
				c := s.q[s.qHead+i]
				if !tsnLT(c.tsn, limit) {
					break
				}
				if c.acked || c.abandon || !c.inFlight || c.fastRtx {
					continue
				}
				c.miss++
				if c.miss < 3 {
					continue
				}
				c.miss = 0
				c.fastRtx = true
				s.markRtx(now, c)
				if c.rtx {
					a.stats.FastRetransmits++
					if !s.inFR && !entered {
						entered = true
						s.inFR = true
						s.ssthresh = max(s.cwnd/2, 4*a.mtu)
						s.cwnd = s.ssthresh
						s.pba = 0
						s.frExit = s.nextTSN - 1
					}
					s.fastRtx = true
				}
			}
		}
	}
	if s.inFR && tsnLTE(s.frExit, s.cumAck) {
		s.inFR = false
	}
	// Congestion window (RFC 9260 7.2.1, 7.2.2).
	if cumAdvanced && !s.inFR && bytesAcked > 0 {
		full := flightBefore+a.mtu >= s.cwnd
		if s.cwnd <= s.ssthresh {
			if full {
				s.cwnd += min(bytesAcked, a.mtu)
			}
		} else {
			s.pba += bytesAcked
			if s.pba >= s.cwnd && full {
				s.pba -= s.cwnd
				s.cwnd += a.mtu
			}
		}
	}
	s.peerRwnd = max(int(min(k.arwnd, 1<<30))-s.flight, 0)
	// T3 (RFC 9260 6.3.2).
	if s.flight == 0 && !tsnLT(s.cumAck, s.advPeerAck) {
		s.t3 = time.Time{}
	} else if cumAdvanced || s.t3.IsZero() {
		s.t3 = now.Add(a.rto)
	}
	// Partial reliability.
	s.updateAdvPeerAck()
	if tsnLT(s.cumAck, s.advPeerAck) && !s.fwdPending && now.Sub(s.fwdSentAt) > max(a.srtt, 10*time.Millisecond) {
		s.fwdPending = true
	}
}

// hasSendable reports whether a DATA chunk could go out now.
func (s *sender) hasSendable() bool {
	if s.rtxCount == 0 && s.total == 0 && s.cur == nil {
		return false
	}
	return s.fastRtx || s.flight < s.cwnd
}

// maxPacketsPerPoll bounds one Poll's output (cwnd bounds it in practice).
const maxPacketsPerPoll = 4096

func (s *sender) build(now time.Time, out [][]byte) [][]byte {
	a := s.a
	for i := 0; i < maxPacketsPerPoll; i++ {
		w := newPacketWriter(a.cfg.LocalPort, a.cfg.RemotePort, a.peerTag, a.mtu)
		sendable := s.hasSendable()
		if a.rcv.pending && (a.rcv.sackNow || sendable) {
			a.rcv.writeSack(w)
		}
		if s.fwdPending {
			s.writeForwardTSN(now, w)
		}
		a.rc.write(now, w)
		data := false
		if sendable {
			data = s.fill(now, w)
		}
		if w.empty() {
			break
		}
		out = append(out, w.finish(a.zc()))
		if !data && !s.fwdPending && !a.rc.wantsWrite() && !(a.rcv.pending && a.rcv.sackNow) {
			if !s.hasSendable() {
				break
			}
		}
	}
	return out
}

// fill adds retransmissions, then new data, to w. It reports whether a
// DATA chunk was added.
func (s *sender) fill(now time.Time, w *packetWriter) bool {
	a := s.a
	hdr := dataHeaderLen
	if a.useIData {
		hdr = idataHeaderLen
	}
	added := false
	if s.rtxCount > 0 {
		for _, c := range s.q[s.qHead:] {
			if s.rtxCount == 0 {
				break
			}
			if !c.rtx {
				continue
			}
			if !s.fastRtx && s.flight >= s.cwnd {
				break
			}
			if s.prExpired(now, c) {
				s.abandon(c.msg)
				continue
			}
			if w.len()+hdr+len(c.data) > a.mtu {
				if w.empty() || !added && w.len() == commonHeaderLen {
					// Cannot happen: chunks are cut to fit an empty packet.
					s.abandon(c.msg)
					continue
				}
				s.fastRtx = false
				return true
			}
			s.transmit(now, c, w)
			added = true
		}
		if added {
			s.fastRtx = false
		}
		if s.rtxCount > 0 {
			return added
		}
	}
	if a.st != stEstablished && a.st != stShutdownPending && a.st != stShutdownReceived {
		return added
	}
	for {
		if s.flight >= s.cwnd {
			break
		}
		if s.peerRwnd <= 0 && s.flight > 0 {
			break
		}
		room := a.mtu - w.len() - hdr
		m := s.nextMessage(now)
		if m == nil {
			break
		}
		rem := len(m.data) - m.off
		if room < rem && room < 128 {
			if w.len() == commonHeaderLen {
				// Room is never this small in an empty packet (MTU >= 256).
				break
			}
			break
		}
		c := s.cut(m, min(rem, room))
		if s.total == 0 && s.cur == nil {
			c.flags |= flagImmediate
		}
		s.transmit(now, c, w)
		added = true
		if w.len()+hdr+16 > a.mtu {
			break
		}
	}
	return added
}

// nextMessage returns the message to cut the next chunk from, honouring
// the DATA rule that one message's fragments are consecutive and
// rotating over streams (per message without interleaving, per chunk
// with I-DATA).
func (s *sender) nextMessage(now time.Time) *outMsg {
	if !s.a.useIData && s.cur != nil {
		return s.cur
	}
	for tries := 0; len(s.rr) > 0; tries++ {
		if s.rrPos >= len(s.rr) {
			s.rrPos = 0
		}
		st := s.rr[s.rrPos]
		if len(st.queue) == 0 || int(st.id) >= int(s.a.numOut) {
			if int(st.id) >= int(s.a.numOut) {
				for len(st.queue) > 0 {
					s.abandon(st.queue[0])
				}
			}
			st.inRR = false
			copy(s.rr[s.rrPos:], s.rr[s.rrPos+1:])
			s.rr[len(s.rr)-1] = nil
			s.rr = s.rr[:len(s.rr)-1]
			continue
		}
		m := st.queue[0]
		if !m.started && s.a.useForwardTSN && !m.expires.IsZero() && !now.Before(m.expires) {
			s.abandon(m) // expired before its first transmission: no TSN used
			continue
		}
		if s.a.useIData && !m.started && s.started > 0 && s.started+len(m.data) > s.peerWindow/2 {
			if tries >= 2*len(s.rr) {
				return nil // only unstartable heads left (cannot happen: started ones exist)
			}
			s.rrPos++
			continue
		}
		if !s.a.useIData {
			st.queue[0] = nil
			st.queue = st.queue[1:]
			if len(st.queue) == 0 {
				st.queue = nil
			}
			s.cur = m
		}
		s.rrPos++
		return m
	}
	return nil
}

// cut assigns the next TSN to up to n bytes of m.
func (s *sender) cut(m *outMsg, n int) *sentChunk {
	st := m.s
	c := &sentChunk{tsn: s.nextTSN, msg: m, data: m.data[m.off : m.off+n]}
	if !m.started {
		m.started = true
		if s.a.useIData {
			s.started += len(m.data)
		}
		m.firstTSN = s.nextTSN
		c.flags |= flagBegin
		switch {
		case !m.unordered && !s.a.useIData:
			m.ssn = st.nextSSN
			st.nextSSN++
		case !m.unordered:
			m.mid = st.nextMID
			st.nextMID++
		case s.a.useIData:
			m.mid = st.nextUMID
			st.nextUMID++
		}
	}
	if m.unordered {
		c.flags |= flagUnordered
	}
	c.fsn = m.nextFSN
	m.nextFSN++
	m.off += n
	m.lastTSN = s.nextTSN
	s.nextTSN++
	if m.off == len(m.data) {
		c.flags |= flagEnd
		if s.a.useIData {
			s.started -= len(m.data)
		}
		s.a.stats.MessagesSent++
		if s.cur == m {
			s.cur = nil
		}
		if s.a.useIData && len(st.queue) > 0 && st.queue[0] == m {
			st.queue[0] = nil
			st.queue = st.queue[1:]
			if len(st.queue) == 0 {
				st.queue = nil
			}
		}
	}
	s.q = append(s.q, c)
	s.qBytes += int64(len(c.data))
	s.consumed(st, int64(n))
	return c
}

func (s *sender) transmit(now time.Time, c *sentChunk, w *packetWriter) {
	a := s.a
	m := c.msg
	if a.useIData {
		off := w.beginChunk(ctIData, c.flags)
		w.u32(c.tsn)
		w.u16(m.s.id)
		w.u16(0)
		w.u32(m.mid)
		if c.flags&flagBegin != 0 {
			w.u32(m.ppid)
		} else {
			w.u32(c.fsn)
		}
		w.bytes(c.data)
		w.endChunk(off)
	} else {
		off := w.beginChunk(ctData, c.flags)
		w.u32(c.tsn)
		w.u16(m.s.id)
		w.u16(m.ssn)
		w.u32(m.ppid)
		w.bytes(c.data)
		w.endChunk(off)
	}
	if c.nsent > 0 {
		a.stats.ChunksRetransmitted++
	} else {
		a.stats.BytesSent += uint64(len(c.data))
	}
	if c.rtx {
		c.rtx = false
		s.rtxCount--
	}
	c.miss = 0
	c.nsent++
	c.sentAt = now
	c.inFlight = true
	s.flight += len(c.data)
	s.peerRwnd = max(s.peerRwnd-len(c.data), 0)
	if s.t3.IsZero() {
		s.t3 = now.Add(a.rto)
	}
}

// writeForwardTSN adds a FORWARD-TSN (or I-FORWARD-TSN) for the
// abandoned chunks up to the advanced peer ack point.
func (s *sender) writeForwardTSN(now time.Time, w *packetWriter) {
	a := s.a
	if !tsnLT(s.cumAck, s.advPeerAck) {
		s.fwdPending = false
		return
	}
	entry := 4
	if a.useIData {
		entry = 8
	}
	room := (a.mtu - w.len() - 8) / entry
	if room <= 0 {
		return // next packet
	}
	type key struct {
		stream    uint16
		unordered bool
		mid       uint32
	}
	var keys []key
	idx := map[key]int{}
	for t := s.cumAck + 1; tsnLTE(t, s.advPeerAck); t++ {
		c := s.chunkAt(t)
		if c == nil {
			break
		}
		m := c.msg
		if !c.abandon || (m.unordered && !a.useIData) {
			continue
		}
		var k key
		if a.useIData {
			k = key{stream: m.s.id, unordered: m.unordered}
			if m.unordered {
				k.mid = m.mid
			}
		} else {
			k = key{stream: m.s.id}
		}
		v := m.mid
		if !a.useIData {
			v = uint32(m.ssn)
		}
		if i, ok := idx[k]; ok {
			if m.unordered {
				continue
			}
			if a.useIData && tsnLT(keys[i].mid, v) || !a.useIData && ssnLT(uint16(keys[i].mid), uint16(v)) {
				keys[i].mid = v
			}
			continue
		}
		if len(keys) >= room {
			continue
		}
		k2 := k
		k2.mid = v
		idx[k] = len(keys)
		keys = append(keys, k2)
	}
	if a.useIData {
		off := w.beginChunk(ctIForwardTSN, 0)
		w.u32(s.advPeerAck)
		for _, k := range keys {
			w.u16(k.stream)
			if k.unordered {
				w.u16(1)
			} else {
				w.u16(0)
			}
			w.u32(k.mid)
		}
		w.endChunk(off)
	} else {
		off := w.beginChunk(ctForwardTSN, 0)
		w.u32(s.advPeerAck)
		for _, k := range keys {
			w.u16(k.stream)
			w.u16(uint16(k.mid))
		}
		w.endChunk(off)
	}
	s.fwdPending = false
	s.fwdSentAt = now
	a.stats.ForwardTSNSent++
	if s.t3.IsZero() {
		s.t3 = now.Add(a.rto)
	}
}

var _ = binary.BigEndian
