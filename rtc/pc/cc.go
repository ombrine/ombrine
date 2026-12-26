package pc

import (
	"time"

	"browser/media/mstream"
	"browser/rtc/cc"
	"browser/rtc/rtcp"
	"browser/rtc/rtp"
)

// Congestion control (rtc/cc) on one bundle transport, transport loop only:
//
//   - send side: every RTP packet with a transport-wide sequence number
//     goes to the Controller (OnPacketSent); transport-cc feedback, REMB
//     and reception reports come back to it. Every ccTick the target is
//     split across the senders by the Allocator: audio (Opus SetBitrate,
//     SetExpectedLoss), video (encoder SetRates; a stream whose minimum
//     does not fit is paused). No pacer yet: packets go out as they are
//     produced, and probes are not sent (the estimate ramps up by AIMD).
//   - receive side: a FeedbackGenerator records the arrival of every
//     packet that carries the negotiated transport-cc extension and sends
//     feedback about every 50-250 ms (so the remote sender adapts).
const (
	ccTick = 25 * time.Millisecond
	// Audio share (Opus): the minimum is always granted.
	audioMinBps = 16_000
	audioMaxBps = 32_000
	// Video stream minimum (cc.DefaultMinBps).
	videoMinBps = cc.DefaultMinBps
	// A target change below this fraction is not re-applied before
	// ccReapply (encoders adapt to their own rate anyway).
	ccChange  = 0.05
	ccReapply = time.Second
)

type ccState struct {
	ctl   *cc.Controller
	alloc cc.Allocator
	fb    *cc.FeedbackGenerator
	stop  func() bool

	lastTarget int64
	lastApply  time.Time
	streamsGen int // bumped when the senders change
	appliedGen int
	ids        map[*sendStream]int
	nextID     int
}

// ccSent records a sent RTP packet (writeRTP, transport-cc sequence
// twSeq).
func (tc *transportController) ccSent(now time.Time, twSeq uint16, size int, ss *sendStream, info cc.PaceInfo, rtx bool) {
	if tc.cc.ctl == nil {
		tc.cc.ctl = cc.NewController(cc.Config{MaxBps: tc.p.limits.MaxSendBitrate})
		tc.ccSchedule()
	}
	tc.cc.ctl.OnPacketSent(now, twSeq, size, cc.SendInfo{SSRC: ss.ssrc, Audio: ss.kind == mstream.Audio,
		Probe: info.ProbeID != 0, ProbeID: info.ProbeID, Retransm: rtx})
}

// ccReceived records an incoming RTP packet's transport-wide sequence
// number for feedback (handleRTP; id is the negotiated extension).
func (tc *transportController) ccReceived(now time.Time, h *rtp.Header, id uint8) {
	if id == 0 {
		return
	}
	e := h.GetExtension(id)
	if len(e) != 2 {
		return
	}
	if tc.cc.fb == nil {
		tc.cc.fb = cc.NewFeedbackGenerator(tc.feedbackSSRC(), h.SSRC)
	}
	tc.cc.fb.OnPacket(now, uint16(e[0])<<8|uint16(e[1]))
	tc.ccSchedule()
}

// ccFeedback hands RTCP congestion feedback to the controller.
func (tc *transportController) ccFeedback(now time.Time, pk rtcp.Packet, rtt time.Duration) {
	if tc.cc.ctl == nil {
		return // nothing sent yet
	}
	switch p := pk.(type) {
	case *rtcp.TransportCC:
		tc.cc.ctl.OnTransportFeedback(now, p)
	case *rtcp.REMB:
		tc.cc.ctl.OnREMB(now, p.Bitrate)
	case *rtcp.ReceiverReport:
		tc.cc.ctl.OnReceiverReport(now, tc.ownReports(p), rtt)
	}
}

// ownReports keeps the report blocks about our send streams: the
// controller tracks a bounded set of SSRCs, which blocks about streams we
// do not send must not fill.
func (tc *transportController) ownReports(rr *rtcp.ReceiverReport) *rtcp.ReceiverReport {
	out := &rtcp.ReceiverReport{SSRC: rr.SSRC}
	for _, r := range rr.Reports {
		own := false
		tc.eachSend(func(ss *sendStream) { own = own || ss.ssrc == r.SSRC })
		if own {
			out.Reports = append(out.Reports, r)
		}
	}
	return out
}

// ccStreamsChanged notes that the senders changed (updateMedia).
func (tc *transportController) ccStreamsChanged() {
	tc.cc.streamsGen++
	if len(tc.sends) > 0 {
		tc.ccSchedule()
	}
}

// ccSchedule arms the tick timer.
func (tc *transportController) ccSchedule() {
	if tc.cc.stop != nil || tc.closed {
		return
	}
	tc.cc.stop = tc.p.loop.after(ccTick, func() {
		tc.cc.stop = nil
		if tc.closed {
			return
		}
		if tc.ccTickNow() {
			tc.ccSchedule()
		}
	})
}

// ccTickNow sends due feedback and applies the send target; false when
// there is nothing to do any more (no senders, no feedback to send).
func (tc *transportController) ccTickNow() bool {
	now := tc.p.env.now()
	busy := false
	if tc.cc.fb != nil {
		busy = len(tc.rx) > 0
		if pkts, _ := tc.cc.fb.Poll(now); len(pkts) > 0 {
			out := make([]rtcp.Packet, len(pkts))
			for i, p := range pkts {
				out[i] = p
			}
			tc.writeRTCP(out...)
		}
	}
	if len(tc.sends) > 0 {
		busy = true
		if tc.cc.ctl != nil {
			t, probes, _ := tc.cc.ctl.Poll(now)
			if tc.pacer != nil {
				tc.pacer.SetRates(t.PacingBps, 0)
				for _, pr := range probes {
					tc.pacer.AddProbe(now, pr)
				}
				if len(probes) > 0 {
					tc.pace()
				}
			}
			tc.ccApply(now, t)
		} else if tc.cc.appliedGen != tc.cc.streamsGen {
			// no transport-cc: encoders keep their own rate; only
			// encodings[i].active applies
			tc.cc.appliedGen = tc.cc.streamsGen
			tc.eachSend(func(ss *sendStream) {
				if v, ok := ss.pipe.(*videoPipeline); ok {
					v.setActive(v.active())
				}
			})
		}
	}
	return busy
}

// ccApply splits target t across the senders.
func (tc *transportController) ccApply(now time.Time, t cc.Target) {
	d := t.Bps - tc.cc.lastTarget
	if d < 0 {
		d = -d
	}
	if tc.cc.appliedGen == tc.cc.streamsGen && float64(d) < ccChange*float64(tc.cc.lastTarget) && now.Sub(tc.cc.lastApply) < ccReapply {
		return
	}
	if tc.cc.ids == nil {
		tc.cc.ids = map[*sendStream]int{}
	}
	var streams []cc.StreamConfig
	byID := map[int]*sendStream{}
	for _, ss := range tc.sends {
		id, ok := tc.cc.ids[ss]
		if !ok {
			tc.cc.nextID++
			id = tc.cc.nextID
			tc.cc.ids[ss] = id
		}
		byID[id] = ss
		if ss.kind == mstream.Audio {
			streams = append(streams, cc.StreamConfig{ID: id, Audio: true, Priority: 1, MinBps: audioMinBps, MaxBps: audioMaxBps})
			continue
		}
		// one stream; simulcast layers bottom-up (the allocator enables
		// them while their minimum fits)
		var layers []cc.LayerConfig
		screen := false
		var prevTgt int64
		for _, l := range ss.all() {
			v, _ := l.pipe.(*videoPipeline)
			if v == nil {
				continue
			}
			screen = v.screen()
			mx := v.defaultMaxBps()
			mn, tgt := int64(videoMinBps), mx*3/4
			if len(ss.layers) > 0 && !screen {
				// simulcast: the ladder by layer size, so that every
				// layer costs more than the one below
				mn, tgt, mx = v.layerRates()
				// a layer runs only with more than the one below gets
				// (SFUs expect the rates to rise with the layer)
				mn = max(mn, videoMinBps, prevTgt)
				tgt, mx = max(tgt, mn), max(mx, mn)
				prevTgt = tgt
			}
			if m := int64(v.maxBitrate()); m > 0 {
				mx = min(mx, max(m, videoMinBps))
				tgt, mn = min(tgt, mx), min(mn, mx)
			}
			layers = append(layers, cc.LayerConfig{MinBps: mn, TargetBps: tgt, MaxBps: mx, Active: v.active()})
		}
		if len(layers) == 0 {
			continue
		}
		streams = append(streams, cc.StreamConfig{ID: id, Priority: 1, Screen: screen, Layers: layers})
	}
	for ss := range tc.cc.ids {
		if tc.sends[ss.s] != ss {
			delete(tc.cc.ids, ss)
		}
	}
	tc.cc.alloc.SetStreams(streams)
	tc.cc.ctl.SetMaxAllocated(now, tc.cc.alloc.MaxTotal())
	a := tc.cc.alloc.Allocate(t.Bps)
	tc.cc.ctl.SetAllocationLimited(a.Limited)
	loss := int(t.LossFraction * 100)
	for _, sa := range a.Streams {
		ss := byID[sa.ID]
		if ss == nil {
			continue
		}
		if p, ok := ss.pipe.(*audioPipeline); ok {
			p.setRate(int(sa.Bps), loss)
			continue
		}
		for i, l := range ss.all() {
			if v, ok := l.pipe.(*videoPipeline); ok && i < len(sa.Layers) {
				v.setRate(int(sa.Layers[i]))
				v.bwLimited.Store(a.Limited || sa.Layers[i] == 0)
			}
		}
	}
	tc.cc.lastTarget, tc.cc.lastApply, tc.cc.appliedGen = t.Bps, now, tc.cc.streamsGen
}

// ccStop stops the timer (transport closed).
func (tc *transportController) ccStop() {
	if tc.cc.stop != nil {
		tc.cc.stop()
		tc.cc.stop = nil
	}
	if tc.paceStop != nil {
		tc.paceStop()
		tc.paceStop = nil
	}
}

// CCEstimate is the send-side estimate (getStats
// availableOutgoingBitrate; 0 before any feedback).
func (tc *transportController) ccEstimate() int64 {
	if tc.cc.ctl == nil {
		return 0
	}
	return tc.cc.lastTarget
}
