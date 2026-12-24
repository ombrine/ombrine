package pc

import (
	"time"

	"browser/rtc/cc"
	"browser/rtc/rtp"
)

// Pacing (transport loop). Streams that negotiated transport-cc send
// through a cc.Pacer: packets leave at the congestion controller's
// pacing rate (target x 2.5) by priority (audio, retransmissions,
// video), and probe clusters go out at their own rate, topped up with
// RTX padding when the queue is empty. Every packet that leaves (media,
// RTX, padding) gets its own transport-wide sequence number and
// abs-send-time here, then cc.Controller.OnPacketSent with its probe
// cluster. Streams without transport-cc send at once.

// outPkt is a built RTP packet waiting for the pacer.
type outPkt struct {
	ss  *sendStream
	pkt []byte
	rtx bool
}

// Padding-only packets carry at most this much padding (the RTP padding
// length is one byte).
const maxPaddingOnly = 255

// sendPacket sends a packet now or queues it in the pacer.
func (tc *transportController) sendPacket(o *outPkt, prio cc.Priority) {
	if o.ss.exts.twcc == 0 {
		tc.emit(o, cc.PaceInfo{})
		return
	}
	if tc.pacer == nil {
		tc.pacer = cc.NewPacer(cc.PacerConfig{})
	}
	if !tc.pacer.Enqueue(tc.p.env.now(), cc.PacedPacket{Priority: prio, Size: len(o.pkt), SSRC: o.ss.ssrc, Ref: o}) {
		return // queue full of higher-priority packets
	}
	tc.pace()
}

// pace releases what the pacer allows and arms its timer.
func (tc *transportController) pace() {
	if tc.pacer == nil || tc.closed {
		return
	}
	now := tc.p.env.now()
	next := tc.pacer.Process(now, tc.paced)
	if n, _ := tc.pacer.QueueSize(); n == 0 && !tc.pacer.Probing() {
		return // the next sendPacket or probe restarts it
	}
	if !next.After(now) {
		next = now.Add(time.Millisecond)
	}
	if tc.paceStop != nil {
		if !tc.paceAt.After(next) {
			return
		}
		tc.paceStop()
	}
	tc.paceAt = next
	tc.paceStop = tc.p.loop.after(next.Sub(now), func() {
		tc.paceStop = nil
		tc.pace()
	})
}

// paced is the pacer's send callback.
func (tc *transportController) paced(pkt cc.PacedPacket, info cc.PaceInfo) {
	if info.Padding {
		tc.padding(pkt.Size, info)
		return
	}
	o, _ := pkt.Ref.(*outPkt)
	if o == nil || o.ss.dead {
		return
	}
	tc.emit(o, info)
}

// emit stamps the send-time extensions and writes the packet.
func (tc *transportController) emit(o *outPkt, info cc.PaceInfo) {
	now := tc.p.env.now()
	ex := o.ss.exts
	if ex.twcc == 0 && ex.absSend == 0 {
		_ = tc.tr.WriteRTP(o.pkt)
		return
	}
	var h rtp.Header
	if h.Unmarshal(o.pkt) != nil {
		return
	}
	var buf [8]byte
	e := buf[:0]
	if ex.absSend != 0 && len(h.GetExtension(ex.absSend)) == 3 {
		e = rtp.PutAbsSendTime(e, rtp.AbsSendTime(time.Duration(now.UnixNano())))
		_ = h.SetExtension(ex.absSend, e[len(e)-3:])
	}
	tw := ex.twcc != 0 && len(h.GetExtension(ex.twcc)) == 2
	seq := tc.twccSeq
	if tw {
		e = rtp.PutTransportSeq(e, seq)
		_ = h.SetExtension(ex.twcc, e[len(e)-2:])
		tc.twccSeq++
	}
	if n := h.MarshalSize(); n > len(o.pkt) || n != h.PayloadOffset {
		return // the header changed size: never happens for placeholders of the right length
	}
	if _, err := h.MarshalTo(o.pkt); err != nil {
		return
	}
	if tw {
		tc.ccSent(now, seq, len(o.pkt), o.ss, info, o.rtx)
	}
	_ = tc.tr.WriteRTP(o.pkt)
}

// padding sends about size bytes of probe padding on a video stream's
// RTX SSRC: the newest packet again (payload padding, as libwebrtc
// prefers), else padding-only packets (also before the first media
// packet: the start probes). Nothing without RTX.
func (tc *transportController) padding(size int, info cc.PaceInfo) {
	var ss *sendStream
	tc.eachSend(func(s *sendStream) {
		if s.dead || s.exts.twcc == 0 || s.codec.RTXPT == 0 || s.rtxSSRC == 0 || s.history == nil {
			return
		}
		if v, ok := s.pipe.(*videoPipeline); ok && v.paused.Load() {
			return // an inactive layer sends nothing, padding included
		}
		if ss == nil || s.packetsSent > ss.packetsSent {
			ss = s
		}
	})
	if ss == nil {
		return
	}
	last := ss.seq - 1
	he := &ss.history[int(last)%len(ss.history)]
	if ss.packets > 0 && he.ok && he.seq == last && len(he.pkt) >= size/2 {
		var h rtp.Header
		if h.Unmarshal(he.pkt) != nil {
			return
		}
		out, err := rtp.RTXPacket(nil, &h, h.Payload(he.pkt), ss.codec.RTXPT, ss.rtxSSRC, ss.rtxSeq, ss.exts.rid, ss.exts.rrid)
		if err != nil {
			return
		}
		ss.rtxSeq++
		tc.emit(&outPkt{ss: ss, pkt: out, rtx: true}, info)
		return
	}
	// padding-only packets until size is covered (the pacer counted it)
	for sent := 0; sent < size; {
		n := tc.paddingOnly(ss, min(size-sent, maxPaddingOnly), info)
		if n == 0 {
			return
		}
		sent += n
	}
}

// paddingOnly sends one padding-only RTX packet with pad bytes of
// padding and returns its size (0 on error).
func (tc *transportController) paddingOnly(ss *sendStream, pad int, info cc.PaceInfo) int {
	var h rtp.Header
	h.PayloadType = ss.codec.RTXPT
	h.SSRC = ss.rtxSSRC
	h.SequenceNumber = ss.rtxSeq
	ss.rtxSeq++
	h.Timestamp = ss.lastTS
	h.PaddingLen = min(max(pad, 1), maxPaddingOnly)
	h.ExtProfile = rtp.ProfileOneByte
	var ext [8]byte
	e := ext[:0]
	if ss.exts.mid != 0 && ss.mid != "" && len(ss.mid) <= 16 {
		_ = h.SetExtension(ss.exts.mid, []byte(ss.mid))
	}
	if ss.exts.absSend != 0 {
		e = append(e, 0, 0, 0)
		_ = h.SetExtension(ss.exts.absSend, e[len(e)-3:])
	}
	e = append(e, 0, 0)
	_ = h.SetExtension(ss.exts.twcc, e[len(e)-2:])
	pkt, err := rtp.AppendPacket(nil, &h, nil)
	if err != nil {
		return 0
	}
	tc.emit(&outPkt{ss: ss, pkt: pkt, rtx: true}, info)
	return len(pkt)
}
