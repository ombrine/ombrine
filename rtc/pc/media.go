package pc

import (
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/cc"
	"browser/rtc/neteq"
	"browser/rtc/rtcp"
	"browser/rtc/rtp"
	"browser/rtc/sdp"
	"browser/rtc/vjb"
)

// Media send and receive plumbing. Protocol state (sendStream, rxState)
// lives on the transport loop; capture callbacks, encode and decode
// workers hand data to it through loop.do with copies.

const (
	rtpMTU        = 1200 // largest RTP packet before SRTP
	rtpPayloadMax = rtpMTU - 12 - 32 - 16
	historySize   = 1024 // sent video packets kept for NACK
	audioFrame    = 20 * time.Millisecond
	rtcpInterval  = time.Second
	maxRxPerPC    = 64 // remote SSRCs bound per peer connection
)

// sendExts are the negotiated header extension ids for a sender.
type sendExts struct {
	mid, absSend, twcc, audioLevel, playoutDelay, rid, rrid, dd uint8
}

func extsFrom(list []sdp.Extmap) sendExts {
	var e sendExts
	for _, x := range list {
		if x.ID < 1 || x.ID > 14 {
			continue // two-byte ids are not sent in M1
		}
		switch x.URI {
		case extMid:
			e.mid = uint8(x.ID)
		case extAbsSendTime:
			e.absSend = uint8(x.ID)
		case extTWCC:
			e.twcc = uint8(x.ID)
		case extAudioLevel:
			e.audioLevel = uint8(x.ID)
		case extPlayoutDelay:
			e.playoutDelay = uint8(x.ID)
		case extRID:
			e.rid = uint8(x.ID)
		case extRepairedRID:
			e.rrid = uint8(x.ID)
		case extDD:
			e.dd = uint8(x.ID)
		}
	}
	return e
}

type histEntry struct {
	seq uint16
	pkt []byte
	ok  bool
}

// sendStream is one outgoing RTP stream (transport loop only).
type sendStream struct {
	s         *Sender
	kind      mstream.Kind
	codec     negCodec
	ssrc      uint32
	rtxSSRC   uint32
	mid       string
	exts      sendExts
	seq       uint16
	rtxSeq    uint16
	payloader rtp.Payloader
	history   []histEntry

	// RTCP sender report state.
	packets, octets uint32
	lastTS          uint32
	lastTSAt        time.Time

	// Stats.
	bytesSent, retransmittedBytes     uint64
	packetsSent, retransmittedPackets uint64
	framesEncoded, keyFramesEncoded   uint64
	nackCount, pliCount, firCount     uint64
	rr                                remoteRR

	pipe pipeline

	// Simulcast: rid of this layer ("" without simulcast), its encoding
	// index; the first layer (in tc.sends) holds the others in layers.
	rid       string
	encIdx    int
	layered   bool   // one of several simulcast layers (rid or SSRC simulcast)
	key       string // layer configuration (updateMedia restarts on change)
	layers    []*sendStream
	dead      bool        // removed from the transport (frames still in flight are dropped)
	encBudget *rtc.Budget // charged ResEncoderTracks when non-nil (root video sendStream)

	// Dependency descriptor (ddCodec streams with the extension
	// negotiated): the next frame number, and whether a structure went
	// out (delta frames before it carry none).
	ddFrame uint16
	ddSent  bool
}

// all returns the stream and its simulcast layers.
func (ss *sendStream) all() []*sendStream {
	if len(ss.layers) == 0 {
		return []*sendStream{ss}
	}
	return append([]*sendStream{ss}, ss.layers...)
}

// stop stops the stream and its layers.
func (ss *sendStream) stop() {
	if ss.encBudget != nil {
		ss.encBudget.Release(rtc.ResEncoderTracks, 1)
		ss.encBudget = nil
	}
	for _, l := range ss.all() {
		l.dead = true
		l.pipe.stop()
	}
}

// eachSend calls fn for every outgoing stream, simulcast layers included.
func (tc *transportController) eachSend(fn func(ss *sendStream)) {
	for _, ss := range tc.sends {
		fn(ss)
		for _, l := range ss.layers {
			fn(l)
		}
	}
}

// layerKey identifies a sender's simulcast configuration.
func layerKey(rids []string, sim, simRTX []uint32) string {
	if len(sim) > 1 {
		var b strings.Builder
		for i, id := range sim {
			fmt.Fprintf(&b, "%d/%d,", id, simRTX[i])
		}
		return b.String()
	}
	return strings.Join(rids, ",")
}

// layerSSRCs returns the SSRCs of a sender's simulcast layer (stable for
// the sender and rid; the first layer uses the sender's own).
func (tc *transportController) layerSSRCs(s *Sender, rid string) (uint32, uint32) {
	if tc.layerSSRC == nil {
		tc.layerSSRC = map[*Sender]map[string][2]uint32{}
	}
	m := tc.layerSSRC[s]
	if m == nil {
		m = map[string][2]uint32{}
		tc.layerSSRC[s] = m
	}
	v, ok := m[rid]
	if !ok {
		v = [2]uint32{randUint32(), randUint32()}
		m[rid] = v
	}
	return v[0], v[1]
}

// layerScale is the scaleResolutionDownBy of a stream: its encoding's
// (simulcast default for layers), else 1.
func layerScale(encs []Encoding, ss *sendStream) float64 {
	if ss.layered || ss.rid != "" { // one accepted rid keeps its encoding's scale
		return simulcastScale(encs, ss.encIdx, len(encs))
	}
	if len(encs) > 0 && encs[0].ScaleResolutionDownBy >= 1 {
		return encs[0].ScaleResolutionDownBy
	}
	return 1
}

// updateScales applies setParameters' scaleResolutionDownBy to the
// sender's running streams (loop goroutine).
func (tc *transportController) updateScales(s *Sender) {
	ss := tc.sends[s]
	if ss == nil || ss.kind != mstream.Video {
		return
	}
	p := tc.p
	p.mu.Lock()
	encs := append([]Encoding(nil), s.encodings...)
	p.mu.Unlock()
	for _, l := range ss.all() {
		if v, ok := l.pipe.(*videoPipeline); ok {
			v.scale.Store(math.Float64bits(layerScale(encs, l)))
		}
	}
}

// simulcastScale is a layer's scaleResolutionDownBy: the encoding's, else
// Chromium's default (factors of two below the last encoding).
func simulcastScale(encs []Encoding, i, n int) float64 {
	if i >= 0 && i < len(encs) && encs[i].ScaleResolutionDownBy >= 1 {
		return encs[i].ScaleResolutionDownBy
	}
	if i < 0 || i >= n {
		return 1
	}
	return float64(int(1) << min(n-1-i, 4))
}

// remoteRR is the latest reception report about a sender's stream
// (remote-inbound-rtp).
type remoteRR struct {
	count         uint64
	fraction      uint8
	totalLost     int32
	jitter        uint32
	rtt, rttTotal time.Duration
	rttCount      uint64
}

// pipeline is the capture-side half of a sender.
type pipeline interface {
	stop()
	requestKeyFrame()
}

// rxState is the receive side of a transceiver (transport loop, except
// the goroutine-safe neteq/vjb streams and the decode worker).
type rxState struct {
	t               *Transceiver
	kind            mstream.Kind
	ssrc            uint32
	rtxSSRC         uint32
	codecs          map[uint8]negCodec
	rtxApt          map[uint8]uint8
	midExt          uint8
	twccExt         uint8 // transport-cc extension id (feedback, cc.go)
	playoutDelayExt uint8 // playout-delay extension id (vjb)
	firSeq          uint8 // RFC 5104 FIR sequence number
	streamIDs       []string

	// SSRC simulcast received (a=ssrc-group:SIM in the remote
	// description): one layer is decoded, the highest one flowing.
	sim, simRTX []uint32
	simSeen     []time.Time
	simSwitched time.Time

	neteq *neteq.Stream

	vjb      *vjb.Stream
	vjbCodec string
	dec      *decodeWorker
	pollStop func() bool
	pollAt   time.Time

	lastSSRCChange  time.Time // rate-limits stream resets on alternating SSRCs
	lastCodecChange time.Time // rate-limits video decoder respawns on alternating codecs

	stats  rxStats
	lastPT uint8
	// Last SR from the remote sender, for reception reports and
	// remote-outbound-rtp.
	lastSR              uint32
	lastSRAt            time.Time
	srNTP               uint64
	srPackets, srOctets uint32
	srCount             uint64

	unmuted bool
}

// rxStats tracks sequence numbers and jitter (RFC 3550 A.3, A.8).
type rxStats struct {
	started                                bool
	baseSeq, maxSeq                        uint16
	cycles                                 uint32
	received, expectedPrior, receivedPrior uint32
	transit                                int64
	jitter                                 float64
	bytes                                  uint64
	lastPacket                             time.Time
	// SSRC-simulcast layer switches: packets expected on earlier layers,
	// and the next packet restarts the sequence space.
	extra  uint32
	resync bool
}

// rebase keeps the counters across a switch to another sequence space
// (a different simulcast layer).
func (s *rxStats) rebase() {
	if !s.started {
		return
	}
	s.extra += s.cycles + uint32(s.maxSeq) - uint32(s.baseSeq) + 1
	s.cycles, s.transit, s.resync = 0, 0, true
}

func (s *rxStats) update(seq uint16, ts uint32, clockRate int, now time.Time, n int) {
	s.bytes += uint64(n)
	s.lastPacket = now
	if !s.started {
		s.started, s.baseSeq, s.maxSeq = true, seq, seq
		s.received = 1
		return
	}
	s.received++
	if s.resync {
		s.resync, s.baseSeq, s.maxSeq = false, seq, seq
		return
	}
	if d := seq - s.maxSeq; d < 0x8000 && d != 0 {
		if seq < s.maxSeq {
			s.cycles += 1 << 16
		}
		s.maxSeq = seq
	}
	if clockRate > 0 {
		arrival := now.UnixNano() / 1000 * int64(clockRate) / 1e6
		transit := arrival - int64(ts)
		if s.transit != 0 {
			d := transit - s.transit
			if d < 0 {
				d = -d
			}
			s.jitter += (float64(d) - s.jitter) / 16
		}
		s.transit = transit
	}
}

// lost is the cumulative number of packets lost (RFC 3550 A.3; negative
// with duplicates).
func (s *rxStats) lost() int64 {
	if !s.started {
		return 0
	}
	return int64(s.extra+s.cycles+uint32(s.maxSeq)-uint32(s.baseSeq)+1) - int64(s.received)
}

func (s *rxStats) report(ssrc uint32, lastSR uint32, lastSRAt, now time.Time) rtcp.ReceptionReport {
	ext := s.cycles + uint32(s.maxSeq)
	expected := s.extra + ext - uint32(s.baseSeq) + 1
	lost := int64(expected) - int64(s.received)
	expInt := expected - s.expectedPrior
	recvInt := s.received - s.receivedPrior
	s.expectedPrior, s.receivedPrior = expected, s.received
	var frac uint8
	if lostInt := int64(expInt) - int64(recvInt); expInt > 0 && lostInt > 0 {
		frac = uint8(lostInt << 8 / int64(expInt))
	}
	if lost > 0x7FFFFF {
		lost = 0x7FFFFF
	} else if lost < -0x800000 {
		lost = -0x800000
	}
	rr := rtcp.ReceptionReport{SSRC: ssrc, FractionLost: frac, TotalLost: int32(lost), HighestSeq: ext, Jitter: uint32(s.jitter)}
	if !lastSRAt.IsZero() {
		rr.LastSR = lastSR
		rr.DelaySinceLastSR = uint32(now.Sub(lastSRAt) * 65536 / time.Second)
	}
	return rr
}

// ntpTime converts a wall time to the 64-bit NTP format.
func ntpTime(t time.Time) uint64 {
	const ntpEpochOffset = 2208988800
	sec := uint64(t.Unix()) + ntpEpochOffset
	frac := uint64(t.Nanosecond()) << 32 / 1e9
	return sec<<32 | frac
}

// updateMedia starts and stops send pipelines and receive state after a
// negotiation or a track change (transport loop).
func (tc *transportController) updateMedia() {
	if tc.closed || tc.tr == nil {
		return
	}
	p := tc.p
	type want struct {
		t             *Transceiver
		track         *mstream.Track
		send          *negCodec
		recv          []negCodec
		exts          []sdp.Extmap
		rext          []sdp.Extmap
		mid           string
		ssrc          uint32
		rtx           uint32
		remote        []uint32
		rsim          []uint32
		rsimTX        []uint32
		remoteStreams []string
		rids          []string
		sim           []uint32
		simRTX        []uint32
		encs          []Encoding
	}
	p.mu.Lock()
	var ws []want
	for _, t := range p.transceivers {
		w := want{t: t, mid: t.mid, ssrc: t.sender.ssrc, rtx: t.sender.rtxSSRC}
		if !t.stopped && !t.stopping && t.mid != "" {
			if hasSend(t.currentDirection) && len(t.sendCodecs) > 0 && t.sender.track != nil {
				c := t.sendCodecs[0]
				w.send, w.track = &c, t.sender.track
			}
			if hasRecv(t.currentDirection) && len(t.recvCodecs) > 0 {
				w.recv = append([]negCodec(nil), t.recvCodecs...)
			}
		}
		w.exts = append([]sdp.Extmap(nil), t.sendExt...)
		w.rext = append([]sdp.Extmap(nil), t.recvExt...)
		w.remote = append([]uint32(nil), t.remoteSSRCs...)
		w.rsim = append([]uint32(nil), t.remoteSim...)
		w.rsimTX = append([]uint32(nil), t.remoteSimRTX...)
		w.remoteStreams = append([]string(nil), t.remoteStreamIDs...)
		w.rids = append([]string(nil), t.sendRIDs...)
		w.sim = append([]uint32(nil), t.sender.sim...)
		w.simRTX = append([]uint32(nil), t.sender.simRTX...)
		w.encs = append([]Encoding(nil), t.sender.encodings...)
		ws = append(ws, w)
	}
	p.mu.Unlock()

	oldSig := tc.signalled
	tc.signalled = make(map[uint32]*rxState, len(oldSig))
	for _, w := range ws {
		s := w.t.sender
		cur := tc.sends[s]
		if w.send == nil || (cur != nil && (cur.codec.PT != w.send.PT || cur.codec.desc.Name != w.send.desc.Name ||
			cur.pipeTrack() != w.track || cur.key != layerKey(w.rids, w.sim, w.simRTX))) {
			if cur != nil {
				tc.rememberStream(cur)
				cur.stop()
				delete(tc.sends, s)
				cur = nil
			}
		}
		if w.send != nil && cur == nil {
			layered := len(w.rids) > 1 || len(w.sim) > 1
			// Simulcast layers share one RTP timestamp clock (a captured
			// frame has the same timestamp in every layer, as libwebrtc
			// does): an SFU switching layers keeps the receiver's timing.
			var shared *rtpClock
			if layered {
				shared = &rtpClock{base: randUint32()}
			}
			resumed := false
			mk := func(rid string, encIdx int, ssrc, rtx uint32) *sendStream {
				ss := &sendStream{s: s, kind: w.t.kind, codec: *w.send, ssrc: ssrc, mid: w.mid, rid: rid, encIdx: encIdx,
					layered: layered, key: layerKey(w.rids, w.sim, w.simRTX),
					exts: extsFrom(w.exts), seq: uint16(randUint32()), rtxSeq: uint16(randUint32())}
				if w.send.RTXPT != 0 {
					ss.rtxSSRC = rtx
				}
				tsBase, cont := tc.resumeStream(ss)
				if w.t.kind == mstream.Video {
					pl, err := newPayloader(w.send.desc, w.send.Fmtp)
					if err != nil {
						return nil
					}
					if vp, ok := pl.(*rtp.VP8Payloader); ok && layered {
						pl = &vp8LayerPayloader{inner: vp}
					}
					ss.payloader = pl
					ss.history = make([]histEntry, historySize)
					v := newVideoPipeline(tc, ss, w.track, layerScale(w.encs, ss))
					if shared != nil {
						if cont && !resumed {
							shared.base, resumed = tsBase, true
						}
						v.clock = shared
					} else if cont {
						v.clock.base = tsBase
					}
					v.setActive(v.active()) // before the first allocation: no start probes on a paused layer
					ss.pipe = v
				} else {
					a := newAudioPipeline(tc, ss, w.track)
					if cont {
						a.ts = tsBase
					}
					ss.pipe = a
				}
				return ss
			}
			var ss *sendStream
			switch {
			case len(w.sim) > 1:
				// SSRC simulcast (a=ssrc-group:SIM in the local description)
				for i, ssrc := range w.sim {
					l := mk("", i, ssrc, w.simRTX[i])
					if l == nil {
						continue
					}
					if ss == nil {
						ss = l
					} else {
						ss.layers = append(ss.layers, l)
					}
				}
			case len(w.rids) == 0:
				// no simulcast: the first encoding, unscaled by default
				ss = mk("", 0, w.ssrc, w.rtx)
			default:
				for i, rid := range w.rids {
					ei := 0
					for j, e := range w.encs {
						if e.RID == rid {
							ei = j
						}
					}
					ssrc, rtx := w.ssrc, w.rtx
					if i > 0 {
						ssrc, rtx = tc.layerSSRCs(s, rid)
					}
					l := mk(rid, ei, ssrc, rtx)
					if l == nil {
						continue
					}
					if ss == nil {
						ss = l
					} else {
						ss.layers = append(ss.layers, l)
					}
				}
			}
			if ss == nil {
				continue
			}
			if w.t.kind == mstream.Video {
				if !tc.p.budget.Charge(rtc.ResEncoderTracks, 1) {
					ss.stop()
					continue
				}
				ss.encBudget = tc.p.budget
			}
			tc.sends[s] = ss
		}
		if cur != nil {
			for _, l := range cur.all() {
				l.exts = extsFrom(w.exts)
			}
		}

		rx := tc.rx[w.t]
		if len(w.recv) == 0 {
			if rx != nil {
				tc.stopRx(rx)
			}
			continue
		}
		if rx == nil {
			if len(tc.rx) >= maxRxPerPC {
				continue
			}
			rx = &rxState{t: w.t, kind: w.t.kind}
			tc.rx[w.t] = rx
		}
		rx.codecs = map[uint8]negCodec{}
		rx.rtxApt = map[uint8]uint8{}
		for _, c := range w.recv {
			rx.codecs[c.PT] = c
			if c.RTXPT != 0 {
				rx.rtxApt[c.RTXPT] = c.PT
			}
		}
		re := extsFrom(w.rext)
		rx.midExt = re.mid
		rx.twccExt = re.twcc
		rx.playoutDelayExt = re.playoutDelay
		rx.streamIDs = w.remoteStreams
		for _, ss := range w.remote {
			tc.bindSignalled(ss, rx)
		}
		if rx.kind == mstream.Video && len(w.rsim) > 1 {
			if layerKey(nil, rx.sim, rx.simRTX) != layerKey(nil, w.rsim, w.rsimTX) {
				rx.sim, rx.simRTX = w.rsim, w.rsimTX
				rx.simSeen = make([]time.Time, len(w.rsim))
			}
			for i, id := range rx.sim {
				for _, ss := range []uint32{id, rx.simRTX[i]} {
					if ss != 0 {
						tc.bindSignalled(ss, rx)
					}
				}
			}
		} else {
			rx.sim, rx.simRTX, rx.simSeen = nil, nil, nil
		}
	}
	// SSRCs no longer signalled (source-remove) stop routing to their
	// receiver; packets of them may bind afresh by MID or payload type.
	for ss, rx := range oldSig {
		if _, still := tc.signalled[ss]; !still && tc.bySSRC[ss] == rx {
			delete(tc.bySSRC, ss)
		}
	}
	tc.scheduleRTCP()
	tc.ccStreamsChanged()
}

// rtpClock maps capture times to 90 kHz RTP timestamps from the first
// frame on; simulcast layers share one.
type rtpClock struct {
	mu      sync.Mutex
	base    uint32
	start   time.Time
	started bool
}

func (c *rtpClock) at(captured time.Time) uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.started {
		c.started, c.start = true, captured
	}
	return c.base + uint32(captured.Sub(c.start)*90000/time.Second)
}

// vp8LayerPayloader adds TL0PICIDX and TID (0) to the VP8 descriptors of
// a simulcast layer, as libwebrtc's simulcast VP8 always carries them:
// the JVB rewrites picture IDs across a layer switch only for streams
// that have them (otherwise the receiver sees a picture ID jump at each
// switch and stalls until a key frame).
type vp8LayerPayloader struct {
	inner *rtp.VP8Payloader
	tl0   uint8
	n     int // frames
	buf   []byte
}

func (p *vp8LayerPayloader) Payload(f *rtp.Unit, mtu int, emit func([]byte, bool)) {
	if len(f.Data) == 0 {
		return
	}
	if f.TemporalID > 0 {
		p.inner.Payload(f, mtu, emit) // real temporal layers: the inner payloader adds them
		return
	}
	if p.n > 0 {
		p.tl0++
	}
	p.n++
	p.inner.Payload(f, mtu-2, func(b []byte, marker bool) {
		// X|I with a 15-bit picture ID and no L/T: insert TL0PICIDX and
		// TID/Y/KEYIDX after the picture ID.
		if len(b) < 4 || b[0]&0x80 == 0 || b[1]&0xE0 != 0x80 || b[2]&0x80 == 0 {
			emit(b, marker)
			return
		}
		p.buf = append(p.buf[:0], b[:4]...)
		p.buf[1] |= 0x60                   // L, T
		p.buf = append(p.buf, p.tl0, 0x20) // TID 0, Y (base layer frames are sync points)
		p.buf = append(p.buf, b[4:]...)
		emit(p.buf, marker)
	})
}

// streamMem is where a stopped send stream left its RTP numbering.
type streamMem struct {
	seq, rtxSeq uint16
	ts          uint32
	at          time.Time
	clock       int
}

// maxStreamMem bounds the remembered streams.
const maxStreamMem = 64

// rememberStream records the numbering of a stream being restarted
// (replaceTrack, codec or layer change) so its successor on the same SSRC
// continues it: receivers see one RTP stream (sequence numbers and
// timestamps without a jump), as with Chromium's replaceTrack.
func (tc *transportController) rememberStream(cur *sendStream) {
	for _, l := range cur.all() {
		if l.packets == 0 {
			continue
		}
		if tc.streamMem == nil {
			tc.streamMem = map[uint32]streamMem{}
		}
		if _, ok := tc.streamMem[l.ssrc]; !ok && len(tc.streamMem) >= maxStreamMem {
			continue
		}
		tc.streamMem[l.ssrc] = streamMem{seq: l.seq, rtxSeq: l.rtxSeq, ts: l.lastTS, at: l.lastTSAt, clock: l.codec.desc.ClockRate}
	}
}

// resumeStream continues a remembered stream's numbering on ss; it
// returns the RTP timestamp to continue from.
func (tc *transportController) resumeStream(ss *sendStream) (uint32, bool) {
	m, ok := tc.streamMem[ss.ssrc]
	if !ok {
		return 0, false
	}
	delete(tc.streamMem, ss.ssrc)
	ss.seq, ss.rtxSeq = m.seq, m.rtxSeq
	clock := ss.codec.desc.ClockRate
	if clock <= 0 || clock != m.clock {
		return 0, false
	}
	gap := max(tc.p.env.now().Sub(m.at), 0)
	return m.ts + uint32(gap*time.Duration(clock)/time.Second) + uint32(clock/100), true
}

// bindSignalled routes an SSRC the remote description signals for rx.
// It overrides a binding learned from packets (bindSSRC's MID or payload
// type guess, made before the description arrived: Jitsi's JVB sends a
// new source's packets before its source-add) and a binding signalled
// by an earlier description, but not one signalled by this description
// for another receiver (the first wins).
//
// A receiver that loses an SSRC keeps its rx.ssrc: the next different
// SSRC it gets starts it over (handleRTP's SSRC change).
func (tc *transportController) bindSignalled(ss uint32, rx *rxState) {
	if _, dup := tc.signalled[ss]; dup {
		return
	}
	old, bound := tc.bySSRC[ss]
	maxTotal := tc.p.limits.MaxSSRCs
	if maxTotal <= 0 {
		maxTotal = maxRxPerPC * 2
	}
	if !bound && len(tc.bySSRC) >= maxTotal {
		// Evict an unsignalled SSRC first so an unsignalled flood cannot block
		// newly signalled streams.
		if !tc.evictUnsignalled() {
			return
		}
	}
	if old != nil && old != rx {
		old.lose(tc, ss)
	}
	tc.removeUnsignalled(ss)
	tc.signalled[ss] = rx
	tc.bySSRC[ss] = rx
}

func (tc *transportController) removeUnsignalled(ss uint32) {
	for i, u := range tc.unsignalled {
		if u == ss {
			copy(tc.unsignalled[i:], tc.unsignalled[i+1:])
			tc.unsignalled = tc.unsignalled[:len(tc.unsignalled)-1]
			return
		}
	}
}

func (tc *transportController) evictUnsignalled() bool {
	for len(tc.unsignalled) > 0 {
		u := tc.unsignalled[0]
		tc.unsignalled = tc.unsignalled[1:]
		if _, sig := tc.signalled[u]; sig {
			continue
		}
		if _, ok := tc.bySSRC[u]; ok {
			delete(tc.bySSRC, u)
			return true
		}
	}
	return false
}

// lose detaches an SSRC that moved to another receiver: the receiver
// that took its packets by a guess (bindSSRC, before the source-add
// that signals it elsewhere) or by an earlier description starts over,
// as if it never got them. Otherwise it keeps reporting the stream
// (getStats then has two inbound-rtp with one id, and the stale one
// hides the live one), sends reception reports and key frame requests
// for it, and does not take a new SSRC by payload type.
func (rx *rxState) lose(tc *transportController, ss uint32) {
	if rx.rtxSSRC == ss {
		rx.rtxSSRC = 0
	}
	if rx.ssrc != ss {
		return
	}
	rx.ssrc, rx.rtxSSRC = 0, 0
	rx.stats, rx.lastPT = rxStats{}, 0
	rx.lastSR, rx.lastSRAt, rx.srNTP, rx.srPackets, rx.srOctets, rx.srCount = 0, time.Time{}, 0, 0, 0, 0
	if rx.neteq != nil {
		rx.neteq = nil
		rx.t.receiver.source.setAudio(nil)
	}
	if rx.dec != nil {
		rx.dec.stop()
		rx.dec = nil
	}
	if rx.pollStop != nil {
		rx.pollStop()
		rx.pollStop, rx.pollAt = nil, time.Time{}
	}
	rx.vjb, rx.vjbCodec = nil, ""
}

func (ss *sendStream) pipeTrack() *mstream.Track {
	switch p := ss.pipe.(type) {
	case *audioPipeline:
		return p.track
	case *videoPipeline:
		return p.track
	}
	return nil
}

// newPayloader returns the RTP payloader of a codec.
func newPayloader(c codecDesc, fmtp string) (rtp.Payloader, error) {
	return rtp.NewPayloader(c.rtpFormat(), sdp.FmtpParams(fmtp))
}

func (tc *transportController) stopRx(rx *rxState) {
	if rx.dec != nil {
		rx.dec.stop()
		rx.dec = nil
	}
	if rx.pollStop != nil {
		rx.pollStop()
		rx.pollStop = nil
	}
	rx.t.receiver.source.setAudio(nil)
	for k, v := range tc.bySSRC {
		if v == rx {
			delete(tc.bySSRC, k)
		}
	}
	delete(tc.rx, rx.t)
}

// writeRTP builds and sends one RTP packet of ss.
func (tc *transportController) writeRTP(ss *sendStream, payload []byte, marker bool, ts uint32, level int, dd []byte) {
	now := tc.p.env.now()
	var h rtp.Header
	h.Marker = marker
	h.PayloadType = ss.codec.PT
	h.SequenceNumber = ss.seq
	ss.seq++
	h.Timestamp = ts
	h.SSRC = ss.ssrc
	h.ExtProfile = rtp.ProfileOneByte
	var ext [16]byte
	e := ext[:0]
	if ss.exts.mid != 0 && ss.mid != "" && len(ss.mid) <= 16 {
		_ = h.SetExtension(ss.exts.mid, []byte(ss.mid))
	}
	if ss.exts.rid != 0 && ss.rid != "" && len(ss.rid) <= 16 {
		_ = h.SetExtension(ss.exts.rid, []byte(ss.rid))
	}
	if ss.exts.dd != 0 && len(dd) > 0 && len(dd) <= 16 {
		_ = h.SetExtension(ss.exts.dd, dd)
	}
	// abs-send-time and the transport-wide sequence are stamped when
	// the packet leaves (emit, after the pacer)
	if ss.exts.absSend != 0 {
		e = append(e, 0, 0, 0)
		_ = h.SetExtension(ss.exts.absSend, e[len(e)-3:])
	}
	if ss.exts.twcc != 0 {
		e = append(e, 0, 0)
		_ = h.SetExtension(ss.exts.twcc, e[len(e)-2:])
	}
	if ss.exts.audioLevel != 0 && level >= 0 {
		e = append(e, byte(level))
		_ = h.SetExtension(ss.exts.audioLevel, e[len(e)-1:])
	}
	if len(h.Ext) == 0 {
		h.ExtProfile = 0
	}
	pkt, err := rtp.AppendPacket(make([]byte, 0, h.MarshalSize()+len(payload)), &h, payload)
	if err != nil {
		return
	}
	if ss.history != nil {
		he := &ss.history[int(h.SequenceNumber)%len(ss.history)]
		he.seq, he.pkt, he.ok = h.SequenceNumber, pkt, true
	}
	ss.packets++
	ss.octets += uint32(len(payload))
	ss.packetsSent++
	ss.bytesSent += uint64(len(payload))
	ss.lastTS, ss.lastTSAt = ts, now
	prio := cc.PriorityVideo
	if ss.kind == mstream.Audio {
		prio = cc.PriorityAudio
	}
	tc.sendPacket(&outPkt{ss: ss, pkt: pkt}, prio)
}

// retransmit resends a NACKed packet, over RTX when negotiated.
func (tc *transportController) retransmit(ss *sendStream, seq uint16) {
	if ss.history == nil {
		return
	}
	he := &ss.history[int(seq)%len(ss.history)]
	if !he.ok || he.seq != seq {
		// too old to resend: let the encoder repair the loss
		if v, ok := ss.pipe.(*videoPipeline); ok {
			v.requestRecovery()
		}
		return
	}
	pkt := he.pkt
	if ss.codec.RTXPT != 0 && ss.rtxSSRC != 0 {
		var h rtp.Header
		if h.Unmarshal(pkt) != nil {
			return
		}
		out, err := rtp.RTXPacket(nil, &h, h.Payload(pkt), ss.codec.RTXPT, ss.rtxSSRC, ss.rtxSeq, ss.exts.rid, ss.exts.rrid)
		if err != nil {
			return
		}
		ss.rtxSeq++
		pkt = out
	}
	ss.retransmittedPackets++
	ss.retransmittedBytes += uint64(len(pkt))
	tc.sendPacket(&outPkt{ss: ss, pkt: pkt, rtx: true}, cc.PriorityRetransmission)
}

// sendAudioFrame is called on the loop with one encoded audio frame.
func (tc *transportController) sendAudioFrame(ss *sendStream, payload []byte, ts uint32, level int) {
	if tc.closed || ss.dead {
		return
	}
	ss.framesEncoded++
	if tc.transformSentAudio(ss, payload, ts, level) {
		return // the transform writes it back (transform.go)
	}
	tc.writeRTP(ss, payload, false, ts, level, nil)
}

// sendVideoFrame packetizes one encoded video frame.
func (tc *transportController) sendVideoFrame(ss *sendStream, u *rtp.Unit) {
	if tc.closed || ss.dead {
		return
	}
	ss.framesEncoded++
	if u.Key {
		ss.keyFramesEncoded++
	}
	if tc.transformSentVideo(ss, u) {
		return // the transform writes it back (transform.go)
	}
	tc.packetize(ss, u)
}

// packetize sends one encoded video frame as RTP packets (loop).
func (tc *transportController) packetize(ss *sendStream, u *rtp.Unit) {
	ss.payload(u, func(b []byte, marker bool, dd []byte) {
		tc.writeRTP(ss, b, marker, u.Timestamp, -1, dd)
	})
}

// payload splits u into RTP payloads, with the dependency descriptor
// of each packet when the stream sends one (dd is nil otherwise; both
// slices are valid during the call only).
func (ss *sendStream) payload(u *rtp.Unit, emit func(b []byte, marker bool, dd []byte)) {
	var dd *rtp.DependencyDescriptor
	mtu := rtpPayloadMax
	if ss.exts.dd != 0 && ddCodec(ss.codec.desc.Name) && u.TemporalID == 0 && u.SpatialLayers <= 1 && (u.Key || ss.ddSent) {
		dd = &rtp.DependencyDescriptor{TemplateID: 1, FrameNumber: ss.ddFrame, StartOfFrame: true}
		if u.Key {
			st := *ddL1T1
			if u.Width > 0 && u.Height > 0 {
				st.Resolutions = []rtp.DDResolution{{Width: u.Width, Height: u.Height}}
			}
			dd.TemplateID, dd.Structure = 0, &st
			ss.ddSent = true
		}
		ss.ddFrame++
		mtu -= 20 // room for the extension (at most 16 bytes and its header)
	}
	var buf [16]byte
	ss.payloader.Payload(u, mtu, func(b []byte, marker bool) {
		var ext []byte
		if dd != nil {
			dd.EndOfFrame = marker
			if e, err := rtp.AppendDependencyDescriptor(buf[:0], dd, ddL1T1); err == nil && len(e) <= len(buf) {
				ext = e
			}
			dd.StartOfFrame, dd.Structure = false, nil // the structure goes on the first packet only
		}
		emit(b, marker, ext)
	})
}

// ddCodec reports whether video of a codec carries the dependency
// descriptor when it is negotiated: H.264, whose payload format says
// nothing about frames or layers. Jitsi's JVB routes H.264 simulcast
// by it: without it, it cannot tell key frames, switches layers in the
// middle of a group of pictures and the receiver stops decoding.
// libwebrtc's H.264 encoder sends it (from its L1T1 scalability
// structure). VP8 keeps its payload descriptor, which the JVB reads.
func ddCodec(name string) bool {
	return name == media.CodecH264
}

// ddL1T1 is libwebrtc's L1T1 structure: one decode target and one
// chain; template 0 for key frames, 1 for delta frames referencing the
// previous frame.
var ddL1T1 = &rtp.DDStructure{DecodeTargets: 1, Chains: 1, ProtectedBy: []int{0},
	Templates: []rtp.DDTemplate{
		{DTIs: []uint8{rtp.DTISwitch}, ChainDiffs: []int{0}},
		{DTIs: []uint8{rtp.DTISwitch}, FDiffs: []int{1}, ChainDiffs: []int{1}},
	}}

// SSRC-simulcast reception: a layer is "flowing" while its packets keep
// arriving within simFresh; the receiver moves to the highest flowing
// layer at most every simHold (at once when the current one stops).
const (
	simFresh = 500 * time.Millisecond
	simHold  = time.Second
)

// simAccept tracks the layers of an SSRC-simulcast receiver and reports
// whether the packet belongs to the decoded layer (its media or RTX
// SSRC). Packets of the other layers are dropped (after transport-cc).
func (tc *transportController) simAccept(rx *rxState, h *rtp.Header, now time.Time) bool {
	layer, isRTX := -1, false
	for i, id := range rx.sim {
		if h.SSRC == id {
			layer = i
			break
		}
		if r := rx.simRTX[i]; r != 0 && h.SSRC == r {
			layer, isRTX = i, true
			break
		}
	}
	if layer < 0 {
		// not in the group: an RTX packet here could belong to any layer
		return rx.rtxApt[h.PayloadType] == 0
	}
	if !isRTX {
		rx.simSeen[layer] = now
	}
	cur := -1
	for i, id := range rx.sim {
		if id == rx.ssrc {
			cur = i
		}
	}
	best := -1
	for i := len(rx.sim) - 1; i >= 0; i-- {
		if t := rx.simSeen[i]; !t.IsZero() && now.Sub(t) < simFresh {
			best = i
			break
		}
	}
	if best < 0 {
		best = layer
	}
	if cur < 0 || (best != cur && (now.Sub(rx.simSwitched) >= simHold || now.Sub(rx.simSeen[cur]) >= simFresh)) {
		if cur >= 0 || !isRTX {
			tc.simSwitch(rx, best, now)
			cur = best
		}
	}
	return layer == cur
}

// simSwitch makes layer i the decoded one: the jitter buffer restarts
// (it asks the new layer for a key frame) and the counters continue.
func (tc *transportController) simSwitch(rx *rxState, i int, now time.Time) {
	if rx.ssrc == rx.sim[i] {
		return
	}
	if rx.ssrc != 0 {
		rx.stats.rebase()
		rx.vjb = nil // recreated by the next packet; the decode worker restarts with it
	}
	rx.ssrc, rx.rtxSSRC = rx.sim[i], rx.simRTX[i]
	rx.simSwitched = now
}

// handleRTP demultiplexes an incoming RTP packet (transport loop).
func (tc *transportController) handleRTP(b []byte) {
	var h rtp.Header
	if h.Unmarshal(b) != nil {
		return
	}
	payload := h.Payload(b)
	rx := tc.bySSRC[h.SSRC]
	if rx == nil {
		rx = tc.bindSSRC(&h)
		if rx == nil {
			tc.unknownRTP++
			return
		}
	}
	now := tc.p.env.now()
	tc.ccReceived(now, &h, rx.twccExt)
	if len(rx.sim) > 1 && !tc.simAccept(rx, &h, now) {
		return
	}
	var c negCodec
	rtx := false
	if h.SSRC == rx.rtxSSRC && rx.rtxSSRC != 0 || rx.rtxApt[h.PayloadType] != 0 {
		apt := rx.rtxApt[h.PayloadType]
		if apt == 0 {
			return
		}
		var ok bool
		c, ok = rx.codecs[apt]
		if !ok {
			return
		}
		osn, orig, err := rtp.ParseRTX(payload)
		if err != nil || len(orig) == 0 {
			return // padding probe
		}
		if rx.rtxSSRC == 0 {
			rx.rtxSSRC = h.SSRC
		}
		h.PayloadType, h.SequenceNumber, payload, rtx = apt, osn, orig, true
		if rx.ssrc != 0 {
			h.SSRC = rx.ssrc
		}
	} else {
		var ok bool
		c, ok = rx.codecs[h.PayloadType]
		if !ok {
			return
		}
		if rx.ssrc != h.SSRC {
			if rx.ssrc != 0 {
				// Rate-limit SSRC switches per receiver (audio and video) so
				// alternating SSRCs at packet rate cannot cause neteq
				// allocation storms or decodeWorker goroutine storms.
				if !rx.lastSSRCChange.IsZero() && now.Sub(rx.lastSSRCChange) < 250*time.Millisecond {
					return
				}
				rx.lastSSRCChange = now
				// SSRC change (new sender): start over.
				rx.vjb, rx.neteq, rx.stats = nil, nil, rxStats{}
			}
			rx.ssrc = h.SSRC
		}
	}
	if rx.kind == mstream.Video && rx.vjb != nil && rx.vjbCodec != c.desc.Name {
		// Rate-limit mid-stream video codec switches so alternating payload
		// types on the same SSRC cannot respawn decodeWorker on every packet.
		if !rx.lastCodecChange.IsZero() && now.Sub(rx.lastCodecChange) < 250*time.Millisecond {
			return
		}
		rx.lastCodecChange = now
	}
	if !rtx {
		rx.stats.update(h.SequenceNumber, h.Timestamp, c.desc.ClockRate, now, len(payload))
		rx.lastPT = h.PayloadType
	}
	if !rx.unmuted {
		rx.unmuted = true
		rx.t.receiver.track.SetMuted(false)
	}
	switch rx.kind {
	case mstream.Audio:
		if tc.transformRecvAudio(rx, &h, payload, now) {
			return // the transform writes it back (transform.go)
		}
		if rx.neteq == nil {
			rx.neteq = tc.newNetEq(rx)
			rx.t.receiver.source.setAudio(rx.neteq)
		}
		rx.neteq.Insert(now, &h, payload)
	case mstream.Video:
		if rx.vjb == nil || rx.vjbCodec != c.desc.Name {
			if rx.dec != nil {
				rx.dec.stop()
			}
			cfg := vjb.Config{Codec: c.desc.Name, Clock: tc.p.env.Clock, Limits: tc.p.limits,
				Fmtp: sdp.FmtpParams(c.Fmtp), ClockRate: c.desc.ClockRate,
				PlayoutDelayExtID: rx.playoutDelayExt}
			if c.desc.RTPFormat != "" {
				if dp, err := rtp.NewDepacketizerLimits(c.desc.RTPFormat, cfg.Fmtp, rtp.LimitsFrom(tc.p.limits)); err == nil {
					cfg.Depacketizer = dp
				}
			}
			rx.vjb = vjb.New(cfg)
			rx.vjbCodec = c.desc.Name
			rx.dec = newDecodeWorker(tc, rx, rx.vjb, c)
		}
		rx.vjb.Insert(now, &h, payload, rtx)
		tc.pollRx(rx)
		rx.dec.kick()
	}
}

// bindSSRC associates an unknown SSRC with a receiver: by the MID header
// extension, else by payload type when exactly one receiver can take it.
func (tc *transportController) bindSSRC(h *rtp.Header) *rxState {
	maxUnsig := tc.p.limits.MaxUnsignalledSSRCs
	if maxUnsig <= 0 {
		maxUnsig = 32
	}
	var found *rxState
	for _, rx := range tc.rx {
		if rx.midExt != 0 {
			if v := h.GetExtension(rx.midExt); v != nil {
				if string(rtp.TrimSDES(v)) == rx.t.mid {
					found = rx
					break
				}
				continue
			}
		}
	}
	if found == nil {
		n := 0
		for _, rx := range tc.rx {
			if _, ok := rx.codecs[h.PayloadType]; ok || rx.rtxApt[h.PayloadType] != 0 {
				if rx.ssrc == 0 || rx.rtxApt[h.PayloadType] != 0 && rx.rtxSSRC == 0 {
					found = rx
					n++
				}
			}
		}
		if n != 1 {
			return nil
		}
	}
	if len(tc.unsignalled) >= maxUnsig {
		// Once at the unsignalled cap, do not evict existing entries for a
		// receiver that is already in its SSRC-switch cooldown (stops SSRC
		// flood eviction storms while allowing <=maxUnsig SSRCs for TWCC/simulcast).
		if len(found.sim) <= 1 && found.ssrc != 0 && found.rtxApt[h.PayloadType] == 0 &&
			!found.lastSSRCChange.IsZero() && tc.p.env.now().Sub(found.lastSSRCChange) < 250*time.Millisecond {
			return nil
		}
		for len(tc.unsignalled) >= maxUnsig {
			if !tc.evictUnsignalled() {
				break
			}
		}
	}
	maxTotal := tc.p.limits.MaxSSRCs
	if maxTotal <= 0 {
		maxTotal = maxRxPerPC * 2
	}
	if len(tc.bySSRC) >= maxTotal && !tc.evictUnsignalled() {
		return nil
	}
	tc.bySSRC[h.SSRC] = found
	tc.unsignalled = append(tc.unsignalled, h.SSRC)
	return found
}

func (tc *transportController) newNetEq(rx *rxState) *neteq.Stream {
	codecs := rx.codecs
	var red uint8
	for pt, c := range codecs {
		if strings.EqualFold(c.desc.Name, "red") {
			red = pt
		}
	}
	st := neteq.New(neteq.Config{
		Decoder: func(pt uint8) audio.Decoder {
			c, ok := codecs[pt]
			if !ok {
				return nil
			}
			d := audio.New(c.desc.Name)
			if d == nil {
				return nil
			}
			ch := c.desc.Channels
			if ch == 0 {
				ch = 1
			}
			if d.Configure(nil, c.desc.ClockRate, ch) != nil {
				d.Close()
				return nil
			}
			return d
		},
		ClockRate: func(pt uint8) int {
			if c, ok := codecs[pt]; ok {
				return c.desc.ClockRate
			}
			return 0
		},
		Clock:          tc.p.env.Clock,
		Limits:         tc.p.limits,
		REDPayloadType: red,
	})
	rx.t.receiver.mu.Lock()
	minDelay := rx.t.receiver.bufferDelay
	rx.t.receiver.mu.Unlock()
	if minDelay > 0 {
		st.SetMinimumDelay(minDelay)
	}
	return st
}

// pollRx sends the jitter buffer's NACK/PLI feedback and schedules the
// next poll.
func (tc *transportController) pollRx(rx *rxState) {
	if rx.vjb == nil || tc.closed {
		return
	}
	now := tc.p.env.now()
	fb, next := rx.vjb.Poll(now)
	if len(fb.Nack) > 0 || fb.KeyFrameRequest {
		var pkts []rtcp.Packet
		sender := tc.feedbackSSRC()
		if len(fb.Nack) > 0 && rx.t.hasFB("nack") {
			pkts = append(pkts, &rtcp.Nack{SenderSSRC: sender, MediaSSRC: rx.ssrc, Seqs: append([]uint16(nil), fb.Nack...)})
		}
		if fb.KeyFrameRequest {
			if rx.t.hasFB("nack pli") || !rx.t.hasFB("ccm fir") {
				pkts = append(pkts, &rtcp.PLI{SenderSSRC: sender, MediaSSRC: rx.ssrc})
			} else {
				rx.firSeq++
				pkts = append(pkts, &rtcp.FIR{SenderSSRC: sender, Entries: []rtcp.FIREntry{{SSRC: rx.ssrc, Seq: rx.firSeq}}})
			}
		}
		tc.writeRTCP(pkts...)
	}
	if next.IsZero() {
		return
	}
	if rx.pollStop != nil && !rx.pollAt.IsZero() && !next.Before(rx.pollAt) {
		return
	}
	if rx.pollStop != nil {
		rx.pollStop()
	}
	d := max(next.Sub(now), 0)
	rx.pollAt = next
	rx.pollStop = tc.p.loop.after(d, func() {
		rx.pollStop, rx.pollAt = nil, time.Time{}
		if tc.rx[rx.t] == rx {
			tc.pollRx(rx)
		}
	})
}

func (t *Transceiver) hasFB(fb string) bool {
	t.pc.mu.Lock()
	defer t.pc.mu.Unlock()
	for _, c := range t.recvCodecs {
		for _, f := range c.FB {
			if f == fb {
				return true
			}
		}
	}
	return false
}

// feedbackSSRC is the sender SSRC of feedback packets: a local send SSRC,
// else a fixed per-PC value.
func (tc *transportController) feedbackSSRC() uint32 {
	for _, ss := range tc.sends {
		return ss.ssrc
	}
	if tc.rtcpSSRC == 0 {
		tc.rtcpSSRC = randUint32()
	}
	return tc.rtcpSSRC
}

func (tc *transportController) writeRTCP(pkts ...rtcp.Packet) {
	if len(pkts) == 0 || tc.tr == nil {
		return
	}
	b, err := rtcp.Marshal(nil, pkts...)
	if err != nil {
		return
	}
	_ = tc.tr.WriteRTCP(b)
}

// scheduleRTCP arms the periodic report timer.
func (tc *transportController) scheduleRTCP() {
	if tc.rtcpStop != nil || tc.closed {
		return
	}
	d := rtcpInterval/2 + time.Duration(randUint32()%uint32(rtcpInterval/time.Millisecond))*time.Millisecond
	tc.rtcpStop = tc.p.loop.after(d, func() {
		tc.rtcpStop = nil
		if tc.closed {
			return
		}
		tc.sendReports()
		tc.scheduleRTCP()
	})
}

// sendReports sends SR (or RR) + SDES and runs periodic lip sync.
func (tc *transportController) sendReports() {
	if len(tc.sends) == 0 && len(tc.rx) == 0 {
		return
	}
	tc.updateLipSync()
	now := tc.p.env.now()
	var reports []rtcp.ReceptionReport
	for _, rx := range tc.rx {
		if rx.stats.started && len(reports) < 31 {
			reports = append(reports, rx.stats.report(rx.ssrc, rx.lastSR, rx.lastSRAt, now))
		}
	}
	var pkts []rtcp.Packet
	cname := tc.p.cname
	sdes := &rtcp.SDES{}
	first := true
	tc.eachSend(func(ss *sendStream) {
		if ss.packets == 0 || len(pkts) >= 31 {
			return
		}
		ts := ss.lastTS
		if !ss.lastTSAt.IsZero() {
			ts += uint32(now.Sub(ss.lastTSAt) * time.Duration(ss.codec.desc.ClockRate) / time.Second)
		}
		sr := &rtcp.SenderReport{SSRC: ss.ssrc, NTPTime: ntpTime(now), RTPTime: ts, PacketCount: ss.packets, OctetCount: ss.octets}
		if first {
			sr.Reports = reports
			first = false
		}
		pkts = append(pkts, sr)
		sdes.Chunks = append(sdes.Chunks, rtcp.SDESChunk{Source: ss.ssrc, Items: []rtcp.SDESItem{{Type: rtcp.SDESCNAME, Text: cname}}})
	})
	if first {
		ssrc := tc.feedbackSSRC()
		pkts = append(pkts, &rtcp.ReceiverReport{SSRC: ssrc, Reports: reports})
		sdes.Chunks = append(sdes.Chunks, rtcp.SDESChunk{Source: ssrc, Items: []rtcp.SDESItem{{Type: rtcp.SDESCNAME, Text: cname}}})
	}
	pkts = append(pkts, sdes)
	tc.writeRTCP(pkts...)
}

const audioOutputLatencyEstimate = 20 * time.Millisecond

// updateLipSync pairs audio and video receivers sharing a remote msid
// stream id and applies vjb.Sync playout adjustments (~1 Hz, transport loop).
func (tc *transportController) updateLipSync() {
	var audioByStream map[string]*rxState
	for _, rx := range tc.rx {
		if rx.kind != mstream.Audio || rx.neteq == nil || len(rx.streamIDs) == 0 {
			continue
		}
		if audioByStream == nil {
			audioByStream = make(map[string]*rxState)
		}
		for _, id := range rx.streamIDs {
			if _, ok := audioByStream[id]; !ok {
				audioByStream[id] = rx
			}
		}
	}
	if len(audioByStream) == 0 {
		return
	}
	for _, rxV := range tc.rx {
		if rxV.kind != mstream.Video || rxV.vjb == nil || len(rxV.streamIDs) == 0 {
			continue
		}
		for _, id := range rxV.streamIDs {
			rxA := audioByStream[id]
			if rxA == nil {
				continue
			}
			if tc.avSync == nil {
				tc.avSync = make(map[string]*vjb.Sync)
			}
			s := tc.avSync[id]
			if s == nil {
				if len(tc.avSync) >= maxRxPerPC {
					continue
				}
				s = &vjb.Sync{}
				tc.avSync[id] = s
			}
			ap := rxA.neteq.Playout()
			at := vjb.StreamTiming{
				RTPTimestamp: ap.RTPTimestamp,
				At:           ap.At,
				ClockRate:    ap.ClockRate,
				Valid:        ap.Valid,
				SRNTP:        ap.SRNTP,
				SRRTP:        ap.SRRTP,
				HaveSR:       ap.HaveSR,
			}
			if aDelay, vDelay, ok := s.Update(at, rxV.vjb.Playout().Timing(), audioOutputLatencyEstimate); ok {
				rxA.neteq.SetSyncDelay(aDelay)
				rxV.vjb.SetSyncOffset(vDelay)
			}
			break
		}
	}
}

// handleRTCP processes an incoming compound RTCP packet.
func (tc *transportController) handleRTCP(b []byte) {
	now := tc.p.env.now()
	_ = rtcp.UnmarshalLimit(b, 64, func(pk rtcp.Packet) {
		switch p := pk.(type) {
		case *rtcp.SenderReport:
			if rx := tc.bySSRC[p.SSRC]; rx != nil {
				rx.lastSR = uint32(p.NTPTime >> 16)
				rx.lastSRAt = now
				rx.srNTP, rx.srPackets, rx.srOctets = p.NTPTime, p.PacketCount, p.OctetCount
				rx.srCount++
				if rx.vjb != nil {
					rx.vjb.OnSenderReport(p.NTPTime, p.RTPTime)
				}
				if rx.neteq != nil {
					rx.neteq.OnSenderReport(p.NTPTime, p.RTPTime)
				}
			}
			tc.receptionReports(p.Reports, now)
			tc.ccFeedback(now, &rtcp.ReceiverReport{SSRC: p.SSRC, Reports: p.Reports}, tc.lastRTT())
		case *rtcp.ReceiverReport:
			tc.receptionReports(p.Reports, now)
			tc.ccFeedback(now, p, tc.lastRTT())
		case *rtcp.TransportCC, *rtcp.REMB:
			tc.ccFeedback(now, pk, 0)
		case *rtcp.Nack:
			if ss := tc.sendBySSRC(p.MediaSSRC); ss != nil {
				ss.nackCount++
				for i, seq := range p.Seqs {
					if i >= 256 {
						break
					}
					tc.retransmit(ss, seq)
				}
			}
		case *rtcp.PLI:
			if ss := tc.sendBySSRC(p.MediaSSRC); ss != nil {
				ss.pliCount++
				ss.pipe.requestKeyFrame()
			}
		case *rtcp.FIR:
			for _, e := range p.Entries {
				if ss := tc.sendBySSRC(e.SSRC); ss != nil {
					ss.firCount++
					ss.pipe.requestKeyFrame()
				}
			}
		}
	})
}

// receptionReports records the peer's reports about our streams and
// derives the round-trip time (RFC 3550 6.4.1), which also feeds the
// video jitter buffers' NACK timing.
func (tc *transportController) receptionReports(rrs []rtcp.ReceptionReport, now time.Time) {
	for i, r := range rrs {
		if i >= 32 {
			return
		}
		ss := tc.sendBySSRC(r.SSRC)
		if ss == nil {
			continue
		}
		ss.rr.count++
		ss.rr.fraction, ss.rr.totalLost, ss.rr.jitter = r.FractionLost, r.TotalLost, r.Jitter
		if r.LastSR == 0 {
			continue
		}
		// Middle 32 bits of NTP time, in 1/65536 s.
		a := uint32(ntpTime(now) >> 16)
		d := int64(a) - int64(r.LastSR) - int64(r.DelaySinceLastSR)
		if d < 0 {
			d += 1 << 32
		}
		rtt := time.Duration(d) * time.Second / 65536
		if rtt <= 0 || rtt > 60*time.Second {
			continue
		}
		ss.rr.rtt, ss.rr.rttTotal, ss.rr.rttCount = rtt, ss.rr.rttTotal+rtt, ss.rr.rttCount+1
		for _, rx := range tc.rx {
			if rx.vjb != nil {
				rx.vjb.SetRTT(rtt)
			}
		}
	}
}

// lastRTT is the latest RTT measured from reception reports (0: none).
func (tc *transportController) lastRTT() time.Duration {
	var rtt time.Duration
	tc.eachSend(func(ss *sendStream) {
		if ss.rr.rtt > 0 && (rtt == 0 || ss.rr.rtt < rtt) {
			rtt = ss.rr.rtt
		}
	})
	return rtt
}

func (tc *transportController) sendBySSRC(ssrc uint32) *sendStream {
	var found *sendStream
	tc.eachSend(func(ss *sendStream) {
		if ss.ssrc == ssrc {
			found = ss
		}
	})
	return found
}

// audioPipeline encodes a local audio track: 10 ms chunks are collected
// into 20 ms frames and encoded inline on the capture goroutine (about
// 0.3 ms of CPU per frame for Opus).
type audioPipeline struct {
	shim  *audioSinkShim // separately allocated: see audioSinkShim
	tc    *transportController
	ss    *sendStream
	track *mstream.Track

	mu      sync.Mutex
	stopped bool
	enc     audio.Encoder
	rate    int
	ch      int
	buf     []float32
	out     []byte
	ts      uint32
	clock   int
	failed  bool

	// Congestion control (setRate from the loop, applied here).
	wantBps, wantLoss atomic.Int64
	bps, loss         int64 // applied to enc
}

func newAudioPipeline(tc *transportController, ss *sendStream, t *mstream.Track) *audioPipeline {
	a := &audioPipeline{tc: tc, ss: ss, track: t, ts: randUint32(), clock: ss.codec.desc.ClockRate, out: make([]byte, 1500)}
	a.shim = &audioSinkShim{}
	a.shim.p.Store(a)
	t.AddAudioSink(a.shim)
	return a
}

func (a *audioPipeline) requestKeyFrame() {}

// setRate sets the congestion controller's share (loop goroutine).
func (a *audioPipeline) setRate(bps, lossPercent int) {
	a.wantBps.Store(int64(bps))
	a.wantLoss.Store(int64(max(0, min(lossPercent, 100))))
}

func (a *audioPipeline) stop() {
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return
	}
	a.stopped = true
	enc := a.enc
	a.enc = nil
	a.mu.Unlock()
	a.track.RemoveAudioSink(a.shim)
	a.shim.p.Store(nil)
	if enc != nil {
		enc.Close()
	}
}

// audioSinkShim / videoSinkShim are what the pipelines register on a
// local track: stop() clears the link, so a track that outlives the peer
// connection (or keeps a stale reference to a removed sink) pins only the
// shim, never the pipeline, transport controller and PeerConnection.
type audioSinkShim struct{ p atomic.Pointer[audioPipeline] }

func (s *audioSinkShim) OnAudio(c *mstream.AudioChunk) {
	if a := s.p.Load(); a != nil {
		a.OnAudio(c)
	}
}

type videoSinkShim struct{ p atomic.Pointer[videoPipeline] }

func (s *videoSinkShim) OnFrame(f *video.Frame, captured time.Time) {
	if v := s.p.Load(); v != nil {
		v.OnFrame(f, captured)
	}
}

// OnAudio implements mstream.AudioSink.
func (a *audioPipeline) OnAudio(c *mstream.AudioChunk) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped || a.failed || c == nil || c.SampleRate <= 0 || c.Channels <= 0 || c.Channels > 2 {
		return
	}
	if a.enc == nil || a.rate != c.SampleRate || a.ch != c.Channels {
		if a.enc != nil {
			a.enc.Close()
		}
		enc, err := audio.NewEncoder(a.ss.codec.desc.Name)
		if err != nil {
			a.failed = true
			return
		}
		fmtp := sdp.FmtpParams(a.ss.codec.Fmtp)
		err = enc.Configure(audio.EncoderConfig{SampleRate: c.SampleRate, Channels: c.Channels, Voice: true,
			FrameDuration: audioFrame, FEC: fmtp["useinbandfec"] == "1", DTX: fmtp["usedtx"] == "1"})
		if err != nil {
			enc.Close()
			a.failed = true
			return
		}
		a.enc, a.rate, a.ch = enc, c.SampleRate, c.Channels
		a.buf = a.buf[:0]
		a.bps, a.loss = 0, 0
	}
	if b := a.wantBps.Load(); b > 0 && b != a.bps {
		a.enc.SetBitrate(int(b))
		a.bps = b
	}
	if l := a.wantLoss.Load(); l != a.loss {
		a.enc.SetExpectedLoss(int(l))
		a.loss = l
	}
	frame := int(int64(a.rate)*int64(audioFrame)/int64(time.Second)) * a.ch
	a.buf = append(a.buf, c.Data...)
	if len(a.buf) > 4*frame {
		a.buf = a.buf[len(a.buf)-frame:]
	}
	step := uint32(int64(a.clock) * int64(audioFrame) / int64(time.Second))
	for len(a.buf) >= frame {
		pcm := a.buf[:frame]
		level := audioLevel(pcm)
		n, err := a.enc.Encode(pcm, a.out)
		a.buf = append(a.buf[:0], a.buf[frame:]...)
		ts := a.ts
		a.ts += step
		if err != nil || n <= 2 {
			continue // DTX or encoder error: nothing to send
		}
		payload := append([]byte(nil), a.out[:n]...)
		ss, tc := a.ss, a.tc
		tc.p.loop.do(func() { tc.sendAudioFrame(ss, payload, ts, level) })
	}
}

// audioLevel returns the RFC 6464 level byte (-dBov, voice bit unset).
func audioLevel(pcm []float32) int {
	var sum float64
	for _, v := range pcm {
		if v == v {
			sum += float64(v) * float64(v)
		}
	}
	if len(pcm) == 0 || sum == 0 {
		return 127
	}
	db := -10 * math.Log10(sum/float64(len(pcm)))
	if db > 127 {
		db = 127
	}
	if db < 0 {
		db = 0
	}
	return int(db)
}

// videoPipeline encodes a local video track on its own goroutine: only
// the newest frame is kept (older ones are dropped while encoding).
type videoPipeline struct {
	shim   *videoSinkShim
	tc     *transportController
	ss     *sendStream
	track  *mstream.Track
	inline bool

	forceKey    atomic.Bool
	recover     atomic.Bool  // NACKed packet no longer in the history: recovery frame
	wantBps     atomic.Int64 // congestion controller's share; 0 before the first allocation
	paused      atomic.Bool  // the share is below the stream's minimum: frames are dropped
	bwLimited   atomic.Bool  // congestion controller limited the stream below its target
	encodeNanos atomic.Int64 // cumulative encoder wall time (stats totalEncodeTime)
	dims        atomic.Uint64
	impl        atomic.Pointer[codecImpl] // encoderImplementation (nil before the first Configure)
	mu          sync.Mutex
	stopped     bool
	pending     *video.Frame
	pendAt      time.Time
	wake        chan struct{}
	done        chan struct{}

	// Encoder state (encode goroutine, or the caller when inline).
	enc    video.Encoder
	w, h   int
	failed bool     // encoder set-up gave up for the call (encRetry exhausted)
	retry  encRetry // encoder set-up backoff and software fallback
	clock  *rtpClock
	bps    int64 // rate applied to enc

	// Simulcast layer: frames are scaled down by scale (>= 1) into scaled.
	scale  atomic.Uint64 // float64 bits
	scaled *video.Frame
}

func newVideoPipeline(tc *transportController, ss *sendStream, t *mstream.Track, scale float64) *videoPipeline {
	v := &videoPipeline{tc: tc, ss: ss, track: t, inline: tc.p.env.Inline, clock: &rtpClock{base: randUint32()},
		wake: make(chan struct{}, 1), done: make(chan struct{})}
	v.forceKey.Store(true)
	v.scale.Store(math.Float64bits(max(scale, 1)))
	if !v.inline {
		go v.run()
	}
	v.shim = &videoSinkShim{}
	v.shim.p.Store(v)
	t.AddVideoSink(v.shim)
	return v
}

func (v *videoPipeline) requestKeyFrame() { v.forceKey.Store(true) }

// requestRecovery asks for a frame the receiver can decode after a loss
// (the encoder's long-term reference, else a key frame).
func (v *videoPipeline) requestRecovery() { v.recover.Store(true) }

// setRate sets the congestion controller's share (loop goroutine); 0
// pauses the stream.
func (v *videoPipeline) setRate(bps int) {
	if bps <= 0 {
		v.paused.Store(true)
		return
	}
	if v.paused.Swap(false) {
		v.forceKey.Store(true) // resume with a key frame
	}
	v.wantBps.Store(int64(bps))
}

// setActive pauses or resumes the stream without changing its rate (no
// congestion controller).
func (v *videoPipeline) setActive(on bool) {
	if !on {
		v.paused.Store(true)
	} else if v.paused.Swap(false) {
		v.forceKey.Store(true)
	}
}

// frameSize is the size last given to the encoder (0, 0 before).
func (v *videoPipeline) frameSize() (int, int) {
	d := v.dims.Load()
	return int(d >> 32), int(uint32(d))
}

// targetBps is the congestion controller's share (0: none yet or paused).
func (v *videoPipeline) targetBps() int64 {
	if v.paused.Load() {
		return 0
	}
	return v.wantBps.Load()
}

// screen reports screen content (contentHint detail/text).
func (v *videoPipeline) screen() bool {
	h := v.track.ContentHint()
	return h == "detail" || h == "text"
}

// defaultMaxBps is the stream's maximum for its current size (libwebrtc's
// VP8 defaults: about 0.6, 1.2, 2.5 Mb/s for QVGA, VGA/360p, 720p).
// simulcastRates is libwebrtc's simulcast ladder (kSimulcastFormats, in
// kb/s), the 720p target lowered to what Chromium reaches in calls: a
// layer's rates by its pixel count, the first row not larger than the
// layer. SFUs (the JVB) allocate layers in order and expect each to cost
// more than the one below.
var simulcastRates = []struct {
	px            int64
	max, tgt, min int64
}{
	{1920 * 1080, 5000, 4000, 800},
	{1280 * 720, 2500, 1700, 600},
	{960 * 540, 1200, 1200, 350},
	{640 * 360, 700, 500, 150},
	{480 * 270, 450, 350, 150},
	{320 * 180, 200, 150, 30},
	{0, 200, 150, 30},
}

// layerRates returns a simulcast layer's min, target and max bitrates
// from its frame size (the 640x360 row before the first frame).
func (v *videoPipeline) layerRates() (mn, tgt, mx int64) {
	d := v.dims.Load()
	px := int64(d>>32) * int64(uint32(d))
	if px == 0 {
		px = 640 * 360
	}
	for _, r := range simulcastRates {
		if px >= r.px {
			return r.min * 1000, r.tgt * 1000, r.max * 1000
		}
	}
	return 30_000, 150_000, 200_000
}

func (v *videoPipeline) defaultMaxBps() int64 {
	d := v.dims.Load()
	px := int64(d>>32) * int64(uint32(d))
	switch {
	case px == 0:
		return 1_200_000
	case px <= 160*120: // simulcast bottom layers (libwebrtc: 320x180 at 200k)
		return 150_000
	case px <= 320*240:
		return 600_000
	case px <= 640*480:
		return 1_200_000
	case px <= 1280*720:
		return 2_500_000
	default:
		return 4_000_000
	}
}

// OnFrame implements mstream.VideoSink.
func (v *videoPipeline) OnFrame(f *video.Frame, captured time.Time) {
	if f == nil {
		return
	}
	v.mu.Lock()
	if v.stopped {
		v.mu.Unlock()
		return
	}
	if v.inline {
		v.mu.Unlock()
		v.encode(f, captured)
		return
	}
	v.pending, v.pendAt = f, captured
	// Signal under v.mu: stop closes v.wake under it too, so a frame
	// racing stop never sends on the closed channel. Non-blocking, and
	// run takes v.mu only after receiving.
	select {
	case v.wake <- struct{}{}:
	default:
	}
	v.mu.Unlock()
}

func (v *videoPipeline) run() {
	defer close(v.done)
	defer func() {
		_ = recover()
		if v.enc != nil {
			v.enc.Close()
			v.enc = nil
		}
	}()
	for range v.wake {
		v.mu.Lock()
		f, at, stopped := v.pending, v.pendAt, v.stopped
		v.pending = nil
		v.mu.Unlock()
		if stopped {
			break
		}
		if f != nil {
			v.encode(f, at)
		}
	}
	if v.enc != nil {
		v.enc.Close()
		v.enc = nil
	}
}

func (v *videoPipeline) stop() {
	v.mu.Lock()
	if v.stopped {
		v.mu.Unlock()
		return
	}
	v.stopped = true
	v.pending = nil
	if !v.inline {
		close(v.wake) // under v.mu, as OnFrame's send
	}
	v.mu.Unlock()
	v.track.RemoveVideoSink(v.shim)
	v.shim.p.Store(nil)
	if v.inline && v.enc != nil {
		v.enc.Close()
		v.enc = nil
	}
}

func (v *videoPipeline) encode(f *video.Frame, captured time.Time) {
	if v.failed {
		return
	}
	if sc := math.Float64frombits(v.scale.Load()); sc > 1 {
		w, h := scaledSize(f.Width, f.Height, sc)
		if w != f.Width || h != f.Height {
			if v.scaled == nil || v.scaled.Width != w || v.scaled.Height != h {
				v.scaled = video.NewI420(w, h)
			}
			video.ScaleI420(v.scaled, f, image.Rect(0, 0, f.Width, f.Height), video.ScaleBox)
			f = v.scaled
		}
	}
	if v.enc == nil || f.Width != v.w || f.Height != v.h {
		now := v.tc.p.env.now()
		if !v.retry.due(now) {
			return // waiting for the next set-up attempt: the frame is dropped
		}
		if noPlatform, err := v.setupEncoder(f); err != nil {
			v.failed = !v.retry.fail(now, noPlatform)
			return
		}
		v.retry.ok()
	}
	if v.paused.Load() {
		return
	}
	if b := v.wantBps.Load(); b > 0 && b != v.bps {
		fps := v.track.Settings().FrameRate
		if fps <= 0 {
			fps = 30
		}
		v.enc.SetRates(int(b), fps)
		v.bps = b
	}
	if v.recover.Swap(false) {
		if r, ok := v.enc.(interface{ RequestRecovery() }); ok {
			r.RequestRecovery()
		} else {
			v.forceKey.Store(true)
		}
	}
	t0 := time.Now()
	ef, err := v.enc.Encode(f, v.forceKey.Swap(false))
	v.encodeNanos.Add(int64(time.Since(t0)))
	if err != nil || ef == nil || len(ef.Data) == 0 {
		return
	}
	if ef.Key {
		noteImpl(&v.impl, v.enc, "go-"+strings.ToLower(v.ss.codec.desc.Name)) // failover to another backend restarts with a key frame
	}
	ts := v.clock.at(captured)
	u := &rtp.Unit{Data: append([]byte(nil), ef.Data...), Key: ef.Key, TemporalID: ef.TemporalID,
		LayerSync: ef.LayerSync, Droppable: ef.Droppable, Width: ef.Width, Height: ef.Height, Timestamp: ts}
	if u.Key && u.Width == 0 && ddCodec(v.ss.codec.desc.Name) {
		u.Width, u.Height = f.Width, f.Height // the dependency descriptor's resolution
	}
	ss, tc := v.ss, v.tc
	tc.p.loop.do(func() { tc.sendVideoFrame(ss, u) })
}

// setupEncoder creates (if needed) and configures the encoder for f's
// size. noPlatform reports whether hardware/OS encoders were excluded
// (site policy or software fallback). On error the encoder is closed.
func (v *videoPipeline) setupEncoder(f *video.Frame) (noPlatform bool, err error) {
	env := v.tc.p.env
	noPlatform = v.retry.soft || (env.NoPlatformVideo != nil && env.NoPlatformVideo())
	if v.enc == nil {
		enc, err := video.NewEncoder(v.ss.codec.desc.Name)
		if err != nil {
			return noPlatform, err
		}
		v.enc = enc
	}
	fps := v.track.Settings().FrameRate
	if fps <= 0 {
		fps = 30
	}
	cfg := video.EncoderConfig{Width: f.Width, Height: f.Height, FPS: fps, TemporalLayers: 1,
		Screen: v.track.ContentHint() == "detail" || v.track.ContentHint() == "text",
		Fmtp:   sdp.FmtpParams(v.ss.codec.Fmtp), NoPlatform: noPlatform}
	if mb := v.maxBitrate(); mb > 0 {
		cfg.MaxBitrate = mb
	}
	if err := v.enc.Configure(cfg); err != nil {
		v.enc.Close()
		v.enc = nil
		return noPlatform, err
	}
	v.w, v.h = f.Width, f.Height
	v.dims.Store(uint64(f.Width)<<32 | uint64(uint32(f.Height)))
	noteImpl(&v.impl, v.enc, "go-"+strings.ToLower(v.ss.codec.desc.Name))
	v.forceKey.Store(true)
	v.bps = 0
	return noPlatform, nil
}

// Encoder set-up retry. Hardware and OS encoders can fail transiently
// (the media helper restarting after a crash, an encoder that registers
// late under load), so a failed video.NewEncoder or Configure does not end
// the stream: like libwebrtc, which keeps the send stream and falls back
// to a software encoder, the set-up is retried after encRetryFirst,
// doubling up to encRetryMax, until encRetryAttempts retries have failed;
// then once more with hardware/OS encoders excluded (the pure-Go encoder,
// for codecs that have one); after that the stream sends no video for the
// rest of the call. Frames arriving before the next attempt are dropped.
// The state is driven by the encode path with the time passed in.
const (
	encRetryFirst    = time.Second
	encRetryMax      = 8 * time.Second
	encRetryAttempts = 6
)

type encRetry struct {
	fails int       // consecutive failed set-ups
	next  time.Time // no attempt before
	soft  bool      // software fallback: hardware/OS encoders excluded from now on
}

// due reports whether a set-up may be attempted at now.
func (r *encRetry) due(now time.Time) bool { return !now.Before(r.next) }

// ok records a successful set-up.
func (r *encRetry) ok() { r.fails, r.next = 0, time.Time{} }

// fail records a failed set-up at now; noPlatform tells whether it already
// excluded hardware/OS encoders. It returns false when nothing is left to
// try.
func (r *encRetry) fail(now time.Time, noPlatform bool) bool {
	if noPlatform {
		// Pure-Go encoders do not fail transiently, and there is no
		// further fallback.
		return false
	}
	r.fails++
	if r.fails > encRetryAttempts {
		r.soft, r.fails, r.next = true, 0, now
		return true
	}
	d := encRetryFirst << (r.fails - 1)
	if d > encRetryMax || d <= 0 {
		d = encRetryMax
	}
	r.next = now.Add(d)
	return true
}

func (v *videoPipeline) maxBitrate() int {
	p := v.tc.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := v.ss.encIdx; i < len(v.ss.s.encodings) {
		return v.ss.s.encodings[i].MaxBitrate
	}
	return 0
}

// active reports setParameters' encodings[i].active for the layer.
func (v *videoPipeline) active() bool {
	p := v.tc.p
	p.mu.Lock()
	defer p.mu.Unlock()
	return v.ss.s.layerActive(v.ss.encIdx, v.ss.rid)
}

// scaledSize divides a frame size by scale (even sides, at least 16x16,
// as Chromium rounds).
func scaledSize(w, h int, scale float64) (int, int) {
	sw, sh := int(float64(w)/scale)&^1, int(float64(h)/scale)&^1
	return max(sw, min(w, 16)), max(sh, min(h, 16))
}

// decodeWorker decodes a remote video stream for the track's sinks. It
// runs on its own goroutine (inline on the loop with Env.Inline) and only
// decodes while the track has sinks.
type decodeWorker struct {
	tc     *transportController
	rx     *rxState
	jb     *vjb.Stream
	codec  negCodec
	inline bool
	ssrc   uint32 // the stream's SSRC when the worker started (a change restarts it)

	// Frames written back by a receiver transform (transform.go).
	injector     decodeInjector
	dropInjected atomic.Bool

	stopc chan struct{}
	done  chan struct{}
	once  sync.Once

	// Decoder state (worker goroutine, or the loop when inline).
	dec        video.Decoder
	decCharged bool
	pxCharged  int64
	needKey    bool
	retry      encRetry // decoder set-up backoff and software fallback, as the encoder's
	noPlatform bool     // dec excludes hardware/OS decoders
	failed     bool     // set-up gave up for the stream (retry exhausted)
	keyFails   int      // consecutive key frames dec rejected as unsupported
	timer      func() bool
	timerAt    time.Time

	// Stats, read by getStats on the loop.
	framesDecoded, keyFramesDecoded atomic.Uint64
	decodeNanos                     atomic.Int64
	lastSize                        atomic.Uint64             // width<<32 | height
	impl                            atomic.Pointer[codecImpl] // decoderImplementation
}

// codecImpl names a codec implementation for getStats
// (encoderImplementation/decoderImplementation, powerEfficient*).
type codecImpl struct {
	name     string
	hardware bool
}

// noteImpl stores the implementation c reports (def for our own Go
// codecs that do not name themselves), when it changed.
func noteImpl(dst *atomic.Pointer[codecImpl], c any, def string) {
	name, hwAccel := def, false
	if r, ok := c.(video.ImplementationReporter); ok {
		if name, hwAccel = r.Implementation(); name == "" {
			return
		}
	}
	if cur := dst.Load(); cur != nil && cur.name == name && cur.hardware == hwAccel {
		return
	}
	dst.Store(&codecImpl{name: name, hardware: hwAccel})
}

func newDecodeWorker(tc *transportController, rx *rxState, jb *vjb.Stream, c negCodec) *decodeWorker {
	d := &decodeWorker{tc: tc, rx: rx, jb: jb, codec: c, inline: tc.p.env.Inline, ssrc: rx.ssrc,
		stopc: make(chan struct{}), done: make(chan struct{})}
	d.injector.wake = make(chan struct{}, 1)
	if !d.inline {
		go d.run()
	}
	return d
}

func (d *decodeWorker) kick() {
	if d.inline {
		d.step()
	}
}

func (d *decodeWorker) stop() {
	d.once.Do(func() {
		close(d.stopc)
		if d.inline {
			if d.timer != nil {
				d.timer()
			}
			d.closeDecoder()
			close(d.done)
		}
	})
}

func (d *decodeWorker) closeDecoder() {
	if d.dec != nil {
		d.dec.Close()
		d.dec = nil
	}
	if d.decCharged {
		d.tc.p.budget.Release(rtc.ResDecoders, 1)
		d.decCharged = false
	}
	if d.pxCharged > 0 {
		d.tc.p.budget.Release(rtc.ResDecodePixelRate, d.pxCharged)
		d.pxCharged = 0
	}
}

func (d *decodeWorker) run() {
	defer close(d.done)
	defer d.closeDecoder()
	defer func() { _ = recover() }()
	clk := d.tc.p.env.Clock
	t := time.NewTimer(time.Hour)
	defer t.Stop()
	for {
		wait := d.step()
		if wait <= 0 || wait > time.Second {
			wait = time.Second
		}
		if clk != nil {
			_ = clk // real time drives the goroutine worker
		}
		t.Reset(wait)
		select {
		case <-d.stopc:
			return
		case <-d.jb.Ready():
		case <-d.injector.wake:
		case <-t.C:
		}
	}
}

// step decodes every due frame; it returns how long to wait for the
// next one.
func (d *decodeWorker) step() time.Duration {
	select {
	case <-d.stopc:
		return 0
	default:
	}
	src := d.rx.t.receiver.source
	if q := d.takeInjected(); len(q) > 0 || d.dropInjected.Load() {
		if d.dropInjected.Swap(false) {
			d.needKey = true // the queue overflowed: restart from a key frame
		}
		for _, in := range q {
			if !src.hasVideoSinks() {
				d.needKey = true
				continue
			}
			if !d.decodeSample(in.s, in.w, in.h, in.render) {
				return time.Second
			}
		}
	}
	for i := 0; i < 64; i++ {
		now := d.tc.p.env.now()
		f, wait := d.jb.NextFrame(now)
		if f == nil {
			if d.inline && wait > 0 {
				d.arm(wait)
			}
			return wait
		}
		if !src.hasVideoSinks() {
			// Nobody displays the track: drop, and restart from a key
			// frame once someone does.
			d.jb.Release(f)
			d.needKey = true
			continue
		}
		if d.transformRecvVideo(&frameForTransform{sample: f.Sample, render: f.RenderTime, now: now,
			rtpTS: f.RTPTimestamp, ssrc: d.ssrc, w: f.Width, h: f.Height, tid: f.TemporalID, sid: f.SpatialID}) {
			d.jb.Release(f) // the transform got a copy and writes it back (inject)
			continue
		}
		ok := d.decodeSample(f.Sample, f.Width, f.Height, f.RenderTime)
		d.jb.Release(f)
		if !ok {
			return time.Second
		}
	}
	return time.Millisecond
}

// videoDimsAllowed checks RTC video dimension and pixel caps before
// configuring a decoder or publishing a decoded frame.
func videoDimsAllowed(l rtc.Limits, w, h int) bool {
	if w < 0 || h < 0 {
		return false
	}
	if l.MaxVideoWidth > 0 && w > l.MaxVideoWidth {
		return false
	}
	if l.MaxVideoHeight > 0 && h > l.MaxVideoHeight {
		return false
	}
	if l.MaxVideoPixels > 0 && int64(w)*int64(h) > int64(l.MaxVideoPixels) {
		return false
	}
	return true
}

// decodeSample decodes one frame and publishes the pictures; false when
// no decoder could be set up (worker goroutine, or the loop when inline).
func (d *decodeWorker) decodeSample(s media.Sample, w, h int, render time.Time) bool {
	lim := d.tc.p.limits
	if !videoDimsAllowed(lim, w, h) {
		d.jb.RequestKeyFrame()
		d.needKey = true
		return true
	}
	src := d.rx.t.receiver.source
	if d.dec == nil {
		env := d.tc.p.env
		now := env.now()
		if d.failed || !d.retry.due(now) {
			d.needKey = true
			return false // no decoder (yet): the frame is dropped
		}
		if !d.tc.p.budget.Charge(rtc.ResDecoders, 1) {
			d.needKey = true
			return false
		}
		d.decCharged = true
		pxRate := int64(w) * int64(h) * 30
		if pxRate > 0 {
			if !d.tc.p.budget.Charge(rtc.ResDecodePixelRate, pxRate) {
				d.closeDecoder()
				d.needKey = true
				return false
			}
			d.pxCharged = pxRate
		}
		// Real-time: OS/hardware decoders in low-latency mode, no
		// frames held for reordering the stream cannot have.
		d.noPlatform = d.retry.soft || (env.NoPlatformVideo != nil && env.NoPlatformVideo())
		d.dec = video.NewWithOptions(d.codec.desc.Name, video.Options{LowLatency: true, NoPlatform: d.noPlatform})
		if d.dec == nil || d.dec.Configure(nil, w, h) != nil {
			d.closeDecoder()
			d.setupFailed(now)
			return false
		}
	}
	if d.needKey && !s.Key {
		d.jb.RequestKeyFrame()
		return true
	}
	d.needKey = false
	t0 := time.Now()
	frames, err := safeDecode(d.dec, s)
	dt := time.Since(t0)
	d.jb.ReportDecodeTime(dt)
	d.decodeNanos.Add(int64(dt))
	if err != nil {
		if s.Key && errors.Is(err, video.ErrUnsupported) && !errors.Is(err, video.ErrTooLarge) {
			// No backend took the key frame (the hardware/OS decoders
			// open at key frames). After decKeyFails of them in a row,
			// set the decoder up afresh with the set-up backoff.
			if d.keyFails++; d.keyFails >= decKeyFails {
				d.keyFails = 0
				d.closeDecoder()
				d.setupFailed(d.tc.p.env.now())
				return true
			}
		}
		d.jb.RequestKeyFrame()
		d.needKey = true
		return true
	}
	if s.Key {
		d.keyFails = 0
		d.retry.ok()
		d.keyFramesDecoded.Add(1)
		noteImpl(&d.impl, d.dec, "go-"+strings.ToLower(d.codec.desc.Name)) // the backend is chosen at key frames
	}
	for _, vf := range frames {
		if vf == nil {
			continue
		}
		if !videoDimsAllowed(lim, vf.Width, vf.Height) {
			d.closeDecoder()
			d.jb.RequestKeyFrame()
			d.needKey = true
			return true
		}
		if need := int64(vf.Width) * int64(vf.Height) * 30; need > d.pxCharged {
			if !d.tc.p.budget.Charge(rtc.ResDecodePixelRate, need-d.pxCharged) {
				d.closeDecoder()
				d.jb.RequestKeyFrame()
				d.needKey = true
				return true
			}
			d.pxCharged = need
		}
		d.framesDecoded.Add(1)
		d.lastSize.Store(uint64(vf.Width)<<32 | uint64(uint32(vf.Height)))
		src.publishVideo(vf, render)
	}
	return true
}

// decKeyFails is how many key frames in a row a decoder may reject as
// unsupported before it is set up afresh: more than the hardware
// wrapper's own retries of a transient backend open (3, one per key
// frame), so a backend it can still open is kept.
const decKeyFails = 4

// setupFailed schedules the next decoder set-up (encRetry: 1 s, 2 s,
// 4 s, then 8 s, 6 times, then once without hardware/OS decoders, as
// libwebrtc falls back to software), or gives up for the stream. A
// key frame is needed once a decoder is back.
func (d *decodeWorker) setupFailed(now time.Time) {
	d.failed = !d.retry.fail(now, d.noPlatform)
	d.needKey = true
}

func (d *decodeWorker) arm(wait time.Duration) {
	at := d.tc.p.env.now().Add(wait)
	if d.timer != nil && !d.timerAt.IsZero() && !at.Before(d.timerAt) {
		return
	}
	if d.timer != nil {
		d.timer()
	}
	d.timerAt = at
	d.timer = d.tc.p.loop.after(wait, func() {
		d.timer, d.timerAt = nil, time.Time{}
		d.step()
	})
}

// safeDecode calls the decoder, turning a panic into an error (decoders
// are written to never panic; this is the last line of defence for
// remote input).
func safeDecode(dec video.Decoder, s media.Sample) (frames []*video.Frame, err error) {
	defer func() {
		if r := recover(); r != nil {
			frames, err = nil, video.ErrCorrupt
		}
	}()
	return dec.Decode(s)
}
