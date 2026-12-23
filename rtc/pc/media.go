package pc

import (
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
	"browser/media/mstream"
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
	mid, absSend, twcc, audioLevel uint8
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
	t       *Transceiver
	kind    mstream.Kind
	ssrc    uint32
	rtxSSRC uint32
	codecs  map[uint8]negCodec
	rtxApt  map[uint8]uint8
	midExt  uint8

	neteq *neteq.Stream

	vjb      *vjb.Stream
	vjbCodec string
	dec      *decodeWorker
	pollStop func() bool
	pollAt   time.Time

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
	return int64(s.cycles+uint32(s.maxSeq)-uint32(s.baseSeq)+1) - int64(s.received)
}

func (s *rxStats) report(ssrc uint32, lastSR uint32, lastSRAt, now time.Time) rtcp.ReceptionReport {
	ext := s.cycles + uint32(s.maxSeq)
	expected := ext - uint32(s.baseSeq) + 1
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
		t      *Transceiver
		track  *mstream.Track
		send   *negCodec
		recv   []negCodec
		exts   []sdp.Extmap
		rext   []sdp.Extmap
		mid    string
		ssrc   uint32
		rtx    uint32
		remote []uint32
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
		ws = append(ws, w)
	}
	p.mu.Unlock()

	for _, w := range ws {
		s := w.t.sender
		cur := tc.sends[s]
		if w.send == nil || (cur != nil && (cur.codec.PT != w.send.PT || cur.codec.desc.Name != w.send.desc.Name || cur.pipeTrack() != w.track)) {
			if cur != nil {
				cur.pipe.stop()
				delete(tc.sends, s)
				cur = nil
			}
		}
		if w.send != nil && cur == nil {
			ss := &sendStream{s: s, kind: w.t.kind, codec: *w.send, ssrc: w.ssrc, mid: w.mid,
				exts: extsFrom(w.exts), seq: uint16(randUint32()), rtxSeq: uint16(randUint32())}
			if w.send.RTXPT != 0 {
				ss.rtxSSRC = w.rtx
			}
			if w.t.kind == mstream.Video {
				pl, err := newPayloader(w.send.desc, w.send.Fmtp)
				if err != nil {
					continue
				}
				ss.payloader = pl
				ss.history = make([]histEntry, historySize)
				ss.pipe = newVideoPipeline(tc, ss, w.track)
			} else {
				ss.pipe = newAudioPipeline(tc, ss, w.track)
			}
			tc.sends[s] = ss
		}
		if cur != nil {
			cur.exts = extsFrom(w.exts)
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
		rx.midExt = extsFrom(w.rext).mid
		for _, ss := range w.remote {
			if _, ok := tc.bySSRC[ss]; !ok && len(tc.bySSRC) < maxRxPerPC*2 {
				tc.bySSRC[ss] = rx
			}
		}
	}
	tc.scheduleRTCP()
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
func (tc *transportController) writeRTP(ss *sendStream, payload []byte, marker bool, ts uint32, level int) {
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
	if ss.exts.absSend != 0 {
		e = rtp.PutAbsSendTime(e, rtp.AbsSendTime(time.Duration(now.UnixNano())))
		_ = h.SetExtension(ss.exts.absSend, e[len(e)-3:])
	}
	if ss.exts.twcc != 0 {
		e = rtp.PutTransportSeq(e, tc.twccSeq)
		tc.twccSeq++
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
	_ = tc.tr.WriteRTP(pkt)
}

// retransmit resends a NACKed packet, over RTX when negotiated.
func (tc *transportController) retransmit(ss *sendStream, seq uint16) {
	if ss.history == nil {
		return
	}
	he := &ss.history[int(seq)%len(ss.history)]
	if !he.ok || he.seq != seq {
		return
	}
	pkt := he.pkt
	if ss.codec.RTXPT != 0 && ss.rtxSSRC != 0 {
		var h rtp.Header
		if h.Unmarshal(pkt) != nil {
			return
		}
		out, err := rtp.RTXPacket(nil, &h, h.Payload(pkt), ss.codec.RTXPT, ss.rtxSSRC, ss.rtxSeq, 0, 0)
		if err != nil {
			return
		}
		ss.rtxSeq++
		pkt = out
	}
	ss.retransmittedPackets++
	ss.retransmittedBytes += uint64(len(pkt))
	_ = tc.tr.WriteRTP(pkt)
}

// sendAudioFrame is called on the loop with one encoded audio frame.
func (tc *transportController) sendAudioFrame(ss *sendStream, payload []byte, ts uint32, level int) {
	if tc.closed || tc.sends[ss.s] != ss {
		return
	}
	ss.framesEncoded++
	tc.writeRTP(ss, payload, false, ts, level)
}

// sendVideoFrame packetizes one encoded video frame.
func (tc *transportController) sendVideoFrame(ss *sendStream, u *rtp.Unit) {
	if tc.closed || tc.sends[ss.s] != ss {
		return
	}
	ss.framesEncoded++
	if u.Key {
		ss.keyFramesEncoded++
	}
	ss.payloader.Payload(u, rtpPayloadMax, func(b []byte, marker bool) {
		tc.writeRTP(ss, b, marker, u.Timestamp, -1)
	})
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
	rtx := false
	if h.SSRC == rx.rtxSSRC && rx.rtxSSRC != 0 || rx.rtxApt[h.PayloadType] != 0 {
		apt := rx.rtxApt[h.PayloadType]
		if apt == 0 {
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
	} else if rx.ssrc != h.SSRC {
		if rx.ssrc != 0 {
			// SSRC change (new sender): start over.
			rx.vjb, rx.neteq, rx.stats = nil, nil, rxStats{}
		}
		rx.ssrc = h.SSRC
	}
	c, ok := rx.codecs[h.PayloadType]
	if !ok {
		return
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
				Fmtp: sdp.FmtpParams(c.Fmtp), ClockRate: c.desc.ClockRate}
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
	if len(tc.bySSRC) >= maxRxPerPC*2 {
		return nil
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
	tc.bySSRC[h.SSRC] = found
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
	return neteq.New(neteq.Config{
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
			pkts = append(pkts, &rtcp.PLI{SenderSSRC: sender, MediaSSRC: rx.ssrc})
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

// sendReports sends SR (or RR) + SDES.
func (tc *transportController) sendReports() {
	if len(tc.sends) == 0 && len(tc.rx) == 0 {
		return
	}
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
	for _, ss := range tc.sends {
		if ss.packets == 0 {
			continue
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
	}
	if first {
		ssrc := tc.feedbackSSRC()
		pkts = append(pkts, &rtcp.ReceiverReport{SSRC: ssrc, Reports: reports})
		sdes.Chunks = append(sdes.Chunks, rtcp.SDESChunk{Source: ssrc, Items: []rtcp.SDESItem{{Type: rtcp.SDESCNAME, Text: cname}}})
	}
	pkts = append(pkts, sdes)
	tc.writeRTCP(pkts...)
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
		case *rtcp.ReceiverReport:
			tc.receptionReports(p.Reports, now)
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

func (tc *transportController) sendBySSRC(ssrc uint32) *sendStream {
	for _, ss := range tc.sends {
		if ss.ssrc == ssrc {
			return ss
		}
	}
	return nil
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
}

func newAudioPipeline(tc *transportController, ss *sendStream, t *mstream.Track) *audioPipeline {
	a := &audioPipeline{tc: tc, ss: ss, track: t, ts: randUint32(), clock: ss.codec.desc.ClockRate, out: make([]byte, 1500)}
	a.shim = &audioSinkShim{}
	a.shim.p.Store(a)
	t.AddAudioSink(a.shim)
	return a
}

func (a *audioPipeline) requestKeyFrame() {}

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

	forceKey atomic.Bool
	mu       sync.Mutex
	stopped  bool
	pending  *video.Frame
	pendAt   time.Time
	wake     chan struct{}
	done     chan struct{}

	// Encoder state (encode goroutine, or the caller when inline).
	enc     video.Encoder
	w, h    int
	failed  bool
	start   time.Time
	tsBase  uint32
	started bool
}

func newVideoPipeline(tc *transportController, ss *sendStream, t *mstream.Track) *videoPipeline {
	v := &videoPipeline{tc: tc, ss: ss, track: t, inline: tc.p.env.Inline, tsBase: randUint32(),
		wake: make(chan struct{}, 1), done: make(chan struct{})}
	v.forceKey.Store(true)
	if !v.inline {
		go v.run()
	}
	v.shim = &videoSinkShim{}
	v.shim.p.Store(v)
	t.AddVideoSink(v.shim)
	return v
}

func (v *videoPipeline) requestKeyFrame() { v.forceKey.Store(true) }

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
	v.mu.Unlock()
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

func (v *videoPipeline) run() {
	defer close(v.done)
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
	v.mu.Unlock()
	v.track.RemoveVideoSink(v.shim)
	v.shim.p.Store(nil)
	if v.inline {
		if v.enc != nil {
			v.enc.Close()
			v.enc = nil
		}
		return
	}
	close(v.wake)
}

func (v *videoPipeline) encode(f *video.Frame, captured time.Time) {
	if v.failed {
		return
	}
	if v.enc == nil || f.Width != v.w || f.Height != v.h {
		if v.enc == nil {
			enc, err := video.NewEncoder(v.ss.codec.desc.Name)
			if err != nil {
				v.failed = true
				return
			}
			v.enc = enc
		}
		fps := v.track.Settings().FrameRate
		if fps <= 0 {
			fps = 30
		}
		cfg := video.EncoderConfig{Width: f.Width, Height: f.Height, FPS: fps, TemporalLayers: 1,
			Screen: v.track.ContentHint() == "detail" || v.track.ContentHint() == "text",
			Fmtp:   sdp.FmtpParams(v.ss.codec.Fmtp)}
		if mb := v.maxBitrate(); mb > 0 {
			cfg.MaxBitrate = mb
		}
		if err := v.enc.Configure(cfg); err != nil {
			v.enc.Close()
			v.enc = nil
			v.failed = true
			return
		}
		v.w, v.h = f.Width, f.Height
		v.forceKey.Store(true)
	}
	if !v.started {
		v.started, v.start = true, captured
	}
	ef, err := v.enc.Encode(f, v.forceKey.Swap(false))
	if err != nil || ef == nil || len(ef.Data) == 0 {
		return
	}
	ts := v.tsBase + uint32(captured.Sub(v.start)*90000/time.Second)
	u := &rtp.Unit{Data: append([]byte(nil), ef.Data...), Key: ef.Key, TemporalID: ef.TemporalID,
		LayerSync: ef.LayerSync, Droppable: ef.Droppable, Width: ef.Width, Height: ef.Height, Timestamp: ts}
	ss, tc := v.ss, v.tc
	tc.p.loop.do(func() { tc.sendVideoFrame(ss, u) })
}

func (v *videoPipeline) maxBitrate() int {
	p := v.tc.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(v.ss.s.encodings) > 0 {
		return v.ss.s.encodings[0].MaxBitrate
	}
	return 0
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

	stopc chan struct{}
	done  chan struct{}
	once  sync.Once

	// Decoder state (worker goroutine, or the loop when inline).
	dec     video.Decoder
	needKey bool
	timer   func() bool
	timerAt time.Time

	// Stats, read by getStats on the loop.
	framesDecoded, keyFramesDecoded atomic.Uint64
	lastSize                        atomic.Uint64 // width<<32 | height
}

func newDecodeWorker(tc *transportController, rx *rxState, jb *vjb.Stream, c negCodec) *decodeWorker {
	d := &decodeWorker{tc: tc, rx: rx, jb: jb, codec: c, inline: tc.p.env.Inline,
		stopc: make(chan struct{}), done: make(chan struct{})}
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
}

func (d *decodeWorker) run() {
	defer close(d.done)
	defer d.closeDecoder()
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
		if d.dec == nil {
			d.dec = video.New(d.codec.desc.Name)
			if d.dec == nil || d.dec.Configure(nil, f.Width, f.Height) != nil {
				d.jb.Release(f)
				d.closeDecoder()
				return time.Second
			}
		}
		if d.needKey && !f.Sample.Key {
			d.jb.Release(f)
			d.jb.RequestKeyFrame()
			continue
		}
		d.needKey = false
		t0 := time.Now()
		frames, err := safeDecode(d.dec, f.Sample)
		d.jb.ReportDecodeTime(time.Since(t0))
		render := f.RenderTime
		d.jb.Release(f)
		if err != nil {
			d.jb.RequestKeyFrame()
			d.needKey = true
			continue
		}
		if f.Sample.Key {
			d.keyFramesDecoded.Add(1)
		}
		for _, vf := range frames {
			d.framesDecoded.Add(1)
			if vf != nil {
				d.lastSize.Store(uint64(vf.Width)<<32 | uint64(uint32(vf.Height)))
			}
			src.publishVideo(vf, render)
		}
	}
	return time.Millisecond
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
