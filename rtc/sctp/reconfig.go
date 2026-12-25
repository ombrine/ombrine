package sctp

import (
	"encoding/binary"
	"fmt"
	"slices"
	"time"

	"browser/rtc"
)

// Stream reconfiguration (RFC 6525), the part WebRTC uses: Outgoing SSN
// Reset Requests in both directions. Other request types are denied.

const (
	maxResetPerRequest = 256 // streams per Outgoing SSN Reset Request
	maxRespQueue       = 16
)

type outReq struct {
	seq      uint32
	streams  []uint16
	lastTSN  uint32
	needSend bool
}

type reconfigResp struct{ seq, result uint32 }

type reconfigState struct {
	a *Association

	nextSeq uint32
	pending []uint16 // waiting for their queued data to get TSNs
	out     *outReq
	timer   time.Time

	peerSeq    uint32 // next request sequence number expected from the peer
	lastResult uint32 // result given to request peerSeq-1
	deferred   *outReq
	resps      []reconfigResp
}

func (rc *reconfigState) init(a *Association) {
	rc.a = a
	rc.nextSeq = a.myInitialTSN
}

func (rc *reconfigState) start(peerInitialTSN uint32) {
	rc.peerSeq = peerInitialTSN
	rc.lastResult = reconfigSuccessNothing
}

func (rc *reconfigState) shutdown() {
	rc.pending = nil
	rc.out = nil
	rc.timer = time.Time{}
	rc.deferred = nil
	rc.resps = nil
}

func (rc *reconfigState) resetStreams(ids []uint16) error {
	a := rc.a
	if a.st >= stShutdownPending {
		return fmt.Errorf("sctp: association %s: %w", a.st, rtc.ErrClosed)
	}
	if a.st == stEstablished && !a.useReconfig {
		return fmt.Errorf("sctp: peer does not support stream reset: %w", rtc.ErrUnsupported)
	}
	for _, id := range ids {
		st := a.snd.stream(id)
		if st == nil {
			return fmt.Errorf("sctp: stream %d out of range: %w", id, rtc.ErrBudget)
		}
	}
	for _, id := range ids {
		st := a.snd.stream(id)
		if st.resetPending {
			continue
		}
		st.resetPending = true
		rc.pending = append(rc.pending, id)
	}
	return nil
}

func (rc *reconfigState) wantsWrite() bool {
	if len(rc.resps) > 0 || rc.out != nil && rc.out.needSend {
		return true
	}
	if rc.out == nil {
		for _, id := range rc.pending {
			if st := rc.a.snd.streams[id]; st != nil && rc.a.snd.drained(st) {
				return true
			}
		}
	}
	return false
}

// write adds RE-CONFIG chunks to w when a request or responses are due.
func (rc *reconfigState) write(now time.Time, w *packetWriter) {
	a := rc.a
	if !a.useReconfig {
		rc.resps = nil
		return
	}
	if rc.out == nil && len(rc.pending) > 0 && a.st == stEstablished || rc.out == nil && len(rc.pending) > 0 && a.st == stShutdownPending {
		var ready, rest []uint16
		for _, id := range rc.pending {
			st := a.snd.streams[id]
			if st != nil && a.snd.drained(st) && len(ready) < maxResetPerRequest {
				ready = append(ready, id)
			} else {
				rest = append(rest, id)
			}
		}
		if len(ready) > 0 {
			rc.pending = rest
			rc.out = &outReq{seq: rc.nextSeq, streams: ready, lastTSN: a.snd.nextTSN - 1, needSend: true}
			rc.nextSeq++
		}
	}
	for (rc.out != nil && rc.out.needSend) || len(rc.resps) > 0 {
		need := 4
		if rc.out != nil && rc.out.needSend {
			need += 16 + pad4(2*len(rc.out.streams))
		}
		if len(rc.resps) > 0 {
			need += 12
		}
		if w.len()+need > a.mtu {
			return
		}
		off := w.beginChunk(ctReconfig, 0)
		if rc.out != nil && rc.out.needSend {
			o := rc.out
			w.u16(ptOutgoingReset)
			w.u16(uint16(16 + 2*len(o.streams)))
			w.u32(o.seq)
			w.u32(rc.peerSeq - 1)
			w.u32(o.lastTSN)
			for _, s := range o.streams {
				w.u16(s)
			}
			for w.len()%4 != 0 {
				w.u8(0)
			}
			o.needSend = false
			rc.timer = now.Add(a.rto)
		}
		if len(rc.resps) > 0 {
			r := rc.resps[0]
			rc.resps = rc.resps[1:]
			w.u16(ptReconfigResponse)
			w.u16(12)
			w.u32(r.seq)
			w.u32(r.result)
		}
		w.endChunk(off)
	}
}

func (rc *reconfigState) timers(now time.Time) {
	if !due(rc.timer, now) {
		return
	}
	rc.timer = time.Time{}
	if rc.out == nil {
		return
	}
	if !rc.a.countError() {
		return
	}
	rc.a.backoff()
	rc.out.needSend = true
}

func (rc *reconfigState) respond(seq, result uint32) {
	if len(rc.resps) >= maxRespQueue {
		return
	}
	rc.resps = append(rc.resps, reconfigResp{seq, result})
}

func (rc *reconfigState) onChunk(now time.Time, v []byte, seenReq *bool) {
	ps, _ := parseParams(v)
	if len(ps) > 2 {
		ps = ps[:2]
	}
	for _, p := range ps {
		switch p.typ {
		case ptOutgoingReset:
			if *seenReq || len(p.value) < 12 {
				continue
			}
			*seenReq = true
			seq := binary.BigEndian.Uint32(p.value)
			lastTSN := binary.BigEndian.Uint32(p.value[8:])
			var streams []uint16
			for b := p.value[12:]; len(b) >= 2; b = b[2:] {
				streams = append(streams, binary.BigEndian.Uint16(b))
			}
			rc.onPeerReset(seq, lastTSN, streams)
		case ptIncomingReset, ptSSNTSNReset, ptAddOutgoingStreams, ptAddIncomingStreams:
			if *seenReq || len(p.value) < 4 {
				continue
			}
			*seenReq = true
			seq := binary.BigEndian.Uint32(p.value)
			switch {
			case seq == rc.peerSeq:
				rc.peerSeq++
				rc.lastResult = reconfigDenied
				rc.respond(seq, reconfigDenied)
			case seq == rc.peerSeq-1:
				rc.respond(seq, rc.lastResult)
			default:
				rc.respond(seq, reconfigErrBadSeq)
			}
		case ptReconfigResponse:
			if len(p.value) < 8 {
				continue
			}
			seq := binary.BigEndian.Uint32(p.value)
			result := binary.BigEndian.Uint32(p.value[4:])
			rc.onResponse(seq, result)
		}
	}
}

func (rc *reconfigState) onPeerReset(seq, lastTSN uint32, streams []uint16) {
	a := rc.a
	switch {
	case seq == rc.peerSeq:
	case seq == rc.peerSeq-1:
		rc.respond(seq, rc.lastResult)
		return
	default:
		rc.respond(seq, reconfigErrBadSeq)
		return
	}
	if len(rc.resps) >= maxRespQueue || len(a.events) >= maxEventsQueued || a.eventBytes >= a.lim.MaxReassembly {
		return
	}
	rc.peerSeq++
	if len(streams) > int(a.numIn) {
		rc.lastResult = reconfigDenied
		rc.respond(seq, reconfigDenied)
		return
	}
	// Keep only valid stream ids, deduplicated; an empty list means all.
	valid := streams[:0]
	for _, s := range streams {
		if int(s) < int(a.numIn) {
			valid = append(valid, s)
		}
	}
	slices.Sort(valid)
	valid = slices.Compact(valid)
	if len(streams) > 0 && len(valid) == 0 {
		rc.lastResult = reconfigDenied
		rc.respond(seq, reconfigDenied)
		return
	}
	if lastTSN-a.rcv.cum > maxTSNAhead && tsnLT(a.rcv.cum, lastTSN) || rc.deferred != nil {
		rc.lastResult = reconfigDenied
		rc.respond(seq, reconfigDenied)
		return
	}
	if tsnLTE(lastTSN, a.rcv.cum) {
		rc.perform(valid)
		rc.lastResult = reconfigSuccessPerformed
		rc.respond(seq, reconfigSuccessPerformed)
		return
	}
	rc.deferred = &outReq{seq: seq, streams: slices.Clone(valid), lastTSN: lastTSN}
	a.rcv.deferReset(valid, lastTSN)
	rc.lastResult = reconfigInProgress
	rc.respond(seq, reconfigInProgress)
}

func (rc *reconfigState) perform(streams []uint16) {
	ids := rc.a.rcv.performReset(streams)
	rc.a.pushEvent(Event{Kind: EventStreamsReset, Streams: ids})
}

// checkDeferred performs a deferred incoming reset once all data before
// it arrived.
func (rc *reconfigState) checkDeferred(now time.Time) {
	d := rc.deferred
	if d == nil || !tsnLTE(d.lastTSN, rc.a.rcv.cum) {
		return
	}
	rc.deferred = nil
	rc.perform(d.streams)
	if d.seq == rc.peerSeq-1 {
		rc.lastResult = reconfigSuccessPerformed
	}
	rc.respond(d.seq, reconfigSuccessPerformed)
}

func (rc *reconfigState) onResponse(seq, result uint32) {
	a := rc.a
	o := rc.out
	if o == nil || seq != o.seq {
		return
	}
	switch result {
	case reconfigInProgress:
		// Retry when the timer fires (the peer is waiting for data).
		return
	case reconfigErrInProgressReq:
		return
	}
	rc.out = nil
	rc.timer = time.Time{}
	a.errorCount = 0
	for _, id := range o.streams {
		if st := a.snd.streams[id]; st != nil {
			st.nextSSN, st.nextMID, st.nextUMID = 0, 0, 0
			st.resetPending = false
		}
	}
	a.pushEvent(Event{Kind: EventOutgoingStreamsReset, Streams: o.streams})
}
