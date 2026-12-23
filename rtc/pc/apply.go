package pc

import (
	"errors"
	"strconv"
	"strings"

	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/ice"
	"browser/rtc/sdp"
)

// Applying descriptions (JSEP 5.10, 5.11 and the WebRTC "set the session
// description" algorithm). Runs on the transport loop.

func (p *PeerConnection) parseDesc(typ, text, op string) (*desc, *Error) {
	s, err := sdp.Parse(text, p.limits)
	if err != nil {
		e := &Error{Name: "OperationError", Message: "Failed to execute '" + op + "' on 'RTCPeerConnection': Failed to parse SessionDescription. " + err.Error(), Err: err}
		if errors.Is(err, rtc.ErrTooLarge) {
			e.Err = rtc.ErrTooLarge
		}
		return nil, e
	}
	return &desc{typ: typ, text: text, s: s}, nil
}

func sigEvent(state string) event {
	return func(o Observer) { o.OnSignalingStateChange(state) }
}

func (p *PeerConnection) setLocal(typ, text string) ([]event, *Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	const op = "setLocalDescription"
	if p.closed {
		return nil, errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	if typ == "" {
		switch p.signaling {
		case "stable", "have-local-offer", "have-remote-pranswer":
			typ = "offer"
		default:
			typ = "answer"
		}
	}
	if typ == "rollback" {
		return p.rollbackLocal()
	}
	if text == "" {
		var err *Error
		switch typ {
		case "offer":
			if p.signaling == "have-local-offer" && p.lastOffer != "" && p.pendLocal != nil {
				text = p.lastOffer
			} else {
				text, err = p.createOfferLocked(OfferOptions{})
			}
		case "answer", "pranswer":
			text, err = p.createAnswerLocked()
		default:
			return nil, newErr("TypeError", "invalid type")
		}
		if err != nil {
			return nil, err
		}
	}
	switch typ {
	case "offer":
		if p.signaling != "stable" && p.signaling != "have-local-offer" {
			return nil, errState("Failed to execute '" + op + "' on 'RTCPeerConnection': Failed to set local offer sdp: Called in wrong state: " + p.signaling)
		}
	case "answer", "pranswer":
		if p.signaling != "have-remote-offer" && p.signaling != "have-local-pranswer" {
			return nil, errState("Failed to execute '" + op + "' on 'RTCPeerConnection': Failed to set local " + typ + " sdp: Called in wrong state: " + p.signaling)
		}
	default:
		return nil, newErr("TypeError", "invalid type")
	}
	d, perr := p.parseDesc(typ, text, op)
	if perr != nil {
		return nil, perr
	}
	var evs []event
	if typ == "offer" {
		if p.offerSlots == nil || len(d.s.Media) != len(p.offerSlots) {
			return nil, newErr("InvalidModificationError", "Failed to execute '"+op+"' on 'RTCPeerConnection': The SDP does not match the previously generated SDP for this type")
		}
		for i, m := range d.s.Media {
			if m.Mid() != p.offerSlots[i].mid {
				return nil, newErr("InvalidModificationError", "Failed to execute '"+op+"' on 'RTCPeerConnection': The SDP does not match the previously generated SDP for this type")
			}
		}
		if p.signaling == "stable" {
			p.prevMlines = append([]mline(nil), p.mlines...)
		}
		for _, sl := range p.offerSlots {
			if sl.t != nil && sl.t.mid == "" {
				sl.t.mid = sl.mid
			}
		}
		p.mlines = p.offerSlots
		p.commitCredentials(d.s)
		p.restartPending = false
		p.pendLocal = d
		if p.signaling != "have-local-offer" {
			p.signaling = "have-local-offer"
			evs = append(evs, sigEvent("have-local-offer"))
		}
		p.ensureTransport()
		return evs, nil
	}
	// Answer or pranswer.
	if p.pendRemote == nil || len(d.s.Media) != len(p.pendRemote.s.Media) {
		return nil, newErr("InvalidModificationError", "Failed to execute '"+op+"' on 'RTCPeerConnection': The number of m-sections does not match the offer.")
	}
	for i, m := range d.s.Media {
		if m.Mid() != p.mlines[i].mid {
			return nil, newErr("InvalidModificationError", "Failed to execute '"+op+"' on 'RTCPeerConnection': mid mismatch.")
		}
	}
	p.commitCredentials(d.s)
	if typ == "pranswer" {
		p.pendLocal = d
		if p.signaling != "have-local-pranswer" {
			p.signaling = "have-local-pranswer"
			evs = append(evs, sigEvent("have-local-pranswer"))
		}
		return evs, nil
	}
	p.curLocal, p.curRemote = d, p.pendRemote
	p.pendLocal, p.pendRemote = nil, nil
	p.signaling = "stable"
	p.negotiationNeeded = false
	evs = append(evs, sigEvent("stable"))
	evs = append(evs, p.completeNegotiation(d, p.curRemote, false)...)
	return evs, nil
}

// commitCredentials switches to restart credentials once a local
// description carrying them is applied.
func (p *PeerConnection) commitCredentials(s *sdp.Session) {
	if p.nextUfrag == "" {
		return
	}
	if u := firstUfrag(s); u == p.nextUfrag {
		p.ufrag, p.pwd = p.nextUfrag, p.nextPwd
		p.nextUfrag, p.nextPwd = "", ""
		if p.tc != nil {
			p.tc.restartICE(p.ufrag, p.pwd)
		}
	}
}

func (p *PeerConnection) rollbackLocal() ([]event, *Error) {
	if p.signaling != "have-local-offer" && p.signaling != "have-local-pranswer" {
		return nil, errState("Failed to execute 'setLocalDescription' on 'RTCPeerConnection': Called in wrong state: " + p.signaling)
	}
	if p.signaling == "have-local-pranswer" {
		p.pendLocal = nil
		p.signaling = "have-remote-offer"
		return []event{sigEvent("have-remote-offer")}, nil
	}
	p.pendLocal = nil
	p.undoPendingMids()
	p.mlines = p.prevMlines
	p.offerSlots = nil
	p.signaling = "stable"
	return []event{sigEvent("stable")}, nil
}

// undoPendingMids clears mids that were set by the description being
// rolled back (transceivers not in the current descriptions).
func (p *PeerConnection) undoPendingMids() {
	inCurrent := map[string]bool{}
	for _, d := range []*desc{p.curLocal, p.curRemote} {
		if d == nil {
			continue
		}
		for _, m := range d.s.Media {
			inCurrent[m.Mid()] = true
		}
	}
	for _, t := range p.transceivers {
		if t.mid != "" && !inCurrent[t.mid] {
			t.mid = ""
		}
	}
	if p.pendingDataMid != "" && !inCurrent[p.pendingDataMid] {
		p.pendingDataMid = ""
	}
}

// validateRemote checks what JSEP needs from a remote description.
func (p *PeerConnection) validateRemote(d *desc, op string) *Error {
	fail := func(msg string) *Error {
		return newErr("OperationError", "Failed to execute '"+op+"' on 'RTCPeerConnection': Failed to set remote "+d.typ+" sdp: "+msg)
	}
	mids := map[string]bool{}
	for i, m := range d.s.Media {
		mid := m.Mid()
		if mid == "" {
			// Chromium requires a=mid when BUNDLE is used; legacy
			// descriptions without mids get their index.
			mid = strconv.Itoa(i)
			m.Attributes = append(m.Attributes, sdp.NewAttr("mid", mid))
		}
		if len(mid) > 32 {
			return fail("invalid mid")
		}
		if mids[mid] {
			return fail("Duplicate a=mid value '" + mid + "'.")
		}
		mids[mid] = true
		if m.Rejected() {
			continue
		}
		tr := d.s.TransportOf(m)
		if tr.Ufrag == "" || tr.Pwd == "" {
			if p.inBundleNotTag(d.s, mid) {
				continue
			}
			return fail("Failed to apply the description for m= section with mid='" + mid + "': Local fingerprint does not match identity / missing ICE credentials")
		}
		if len(tr.Ufrag) < 4 || len(tr.Ufrag) > 256 || len(tr.Pwd) < 22 || len(tr.Pwd) > 256 {
			return fail("Invalid ICE credentials")
		}
		if tr.Fingerprint == "" {
			return fail("Called with SDP without DTLS fingerprint.")
		}
		switch tr.FingerprintHash {
		case "sha-256", "sha-384", "sha-512":
		default:
			return fail("Unsupported fingerprint hash " + tr.FingerprintHash)
		}
		switch tr.Setup {
		case "actpass", "active", "passive":
			if d.typ != "offer" && tr.Setup == "actpass" {
				return fail("answer with a=setup:actpass")
			}
		case "":
			// RFC 8842 default: active for an offer, passive... Chromium
			// treats a missing setup in an answer as active.
		default:
			return fail("invalid a=setup")
		}
	}
	return nil
}

func (p *PeerConnection) inBundleNotTag(s *sdp.Session, mid string) bool {
	for _, g := range s.Groups("BUNDLE") {
		for i, m := range g {
			if m == mid && i > 0 {
				return true
			}
		}
	}
	return false
}

func (p *PeerConnection) setRemote(typ, text string) ([]event, *Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	const op = "setRemoteDescription"
	if p.closed {
		return nil, errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	switch typ {
	case "rollback":
		return p.rollbackRemote()
	case "offer":
		if p.signaling != "stable" && p.signaling != "have-remote-offer" {
			return nil, errState("Failed to execute '" + op + "' on 'RTCPeerConnection': Failed to set remote offer sdp: Called in wrong state: " + p.signaling)
		}
	case "answer", "pranswer":
		if p.signaling != "have-local-offer" && p.signaling != "have-remote-pranswer" {
			return nil, errState("Failed to execute '" + op + "' on 'RTCPeerConnection': Failed to set remote " + typ + " sdp: Called in wrong state: " + p.signaling)
		}
	default:
		return nil, newErr("TypeError", "The provided value '"+typ+"' is not a valid enum value of type RTCSdpType.")
	}
	d, perr := p.parseDesc(typ, text, op)
	if perr != nil {
		return nil, perr
	}
	if err := p.validateRemote(d, op); err != nil {
		return nil, err
	}
	var evs []event
	if typ == "offer" {
		if err := p.checkBundleSupport(d.s); err != nil {
			return nil, err
		}
		if p.signaling == "stable" {
			p.prevMlines = append([]mline(nil), p.mlines...)
		}
		slots, err := p.matchRemoteOffer(d.s)
		if err != nil {
			return nil, err
		}
		p.mlines = slots
		p.pendRemote = d
		evs = append(evs, p.processRemoteTracks(d.s)...)
		if p.signaling != "have-remote-offer" {
			p.signaling = "have-remote-offer"
			evs = append(evs, sigEvent("have-remote-offer"))
		}
		p.ensureTransport()
		return evs, nil
	}
	local := p.pendLocal
	if local == nil || len(d.s.Media) != len(local.s.Media) {
		return nil, newErr("OperationError", "Failed to execute '"+op+"' on 'RTCPeerConnection': Failed to set remote answer sdp: The order of m-lines in answer doesn't match order in offer. Rejecting answer.")
	}
	for i, m := range d.s.Media {
		if m.Mid() != local.s.Media[i].Mid() {
			return nil, newErr("OperationError", "Failed to execute '"+op+"' on 'RTCPeerConnection': Failed to set remote answer sdp: The order of m-lines in answer doesn't match order in offer. Rejecting answer.")
		}
	}
	if err := p.checkBundleSupport(d.s); err != nil {
		return nil, err
	}
	evs = append(evs, p.processRemoteTracks(d.s)...)
	if typ == "pranswer" {
		p.pendRemote = d
		if p.signaling != "have-remote-pranswer" {
			p.signaling = "have-remote-pranswer"
			evs = append(evs, sigEvent("have-remote-pranswer"))
		}
		return evs, nil
	}
	p.curLocal, p.curRemote = local, d
	p.pendLocal, p.pendRemote = nil, nil
	p.signaling = "stable"
	p.negotiationNeeded = false
	evs = append(evs, sigEvent("stable"))
	evs = append(evs, p.completeNegotiation(local, d, true)...)
	return evs, nil
}

// checkBundleSupport refuses descriptions that would need more than one
// transport (M1 supports one BUNDLE group covering every accepted
// m-section).
func (p *PeerConnection) checkBundleSupport(s *sdp.Session) *Error {
	groups := s.Groups("BUNDLE")
	accepted := 0
	for _, m := range s.Media {
		if !m.Rejected() {
			accepted++
		}
	}
	if accepted <= 1 {
		return nil
	}
	if len(groups) != 1 {
		return newErr("OperationError", "Descriptions without a single BUNDLE group are not supported yet")
	}
	in := map[string]bool{}
	for _, mid := range groups[0] {
		in[mid] = true
	}
	for _, m := range s.Media {
		if !m.Rejected() && !in[m.Mid()] {
			return newErr("OperationError", "m-sections outside the BUNDLE group are not supported yet")
		}
	}
	return nil
}

// matchRemoteOffer associates the remote offer's m-sections with
// transceivers (JSEP 5.10), creating recvonly transceivers for new ones.
func (p *PeerConnection) matchRemoteOffer(s *sdp.Session) ([]mline, *Error) {
	slots := make([]mline, len(s.Media))
	taken := map[*Transceiver]bool{}
	for i, m := range s.Media {
		mid := m.Mid()
		if i < len(p.mlines) && p.mlines[i].mid != mid {
			return nil, newErr("OperationError", "Failed to set remote offer sdp: The order of m-lines in subsequent offer doesn't match order from previous offer/answer.")
		}
		slots[i] = mline{mid: mid, kind: m.Type}
		p.usedMids[mid] = true
		switch {
		case m.IsRTP() && (m.Type == "audio" || m.Type == "video"):
			kind := mstream.Audio
			if m.Type == "video" {
				kind = mstream.Video
			}
			var t *Transceiver
			if i < len(p.mlines) && p.mlines[i].t != nil {
				t = p.mlines[i].t
			}
			if t == nil {
				for _, x := range p.transceivers {
					if x.mid == mid && !taken[x] {
						t = x
						break
					}
				}
			}
			if t == nil && !m.Rejected() {
				for _, x := range p.transceivers {
					if x.kind == kind && x.mid == "" && x.fromAddTrack && !x.stopped && !x.stopping && !taken[x] {
						t = x
						break
					}
				}
			}
			if t == nil && !m.Rejected() {
				if len(p.transceivers) >= p.limits.MaxMediaSections {
					return nil, &Error{Name: "OperationError", Message: "Too many transceivers", Err: rtc.ErrBudget}
				}
				t = p.newTransceiver(kind, "recvonly", false)
				t.createdBySRD = true
			}
			if t != nil {
				if t.kind != kind {
					return nil, newErr("OperationError", "Failed to set remote offer sdp: media type changed for mid "+mid)
				}
				t.mid = mid
				taken[t] = true
				slots[i].t = t
			}
		case m.Type == "application":
			slots[i].kind = "application"
		}
	}
	return slots, nil
}

// processRemoteTracks fires track events for receivers that the remote
// now sends on, and mutes those it stopped sending on (mu held).
func (p *PeerConnection) processRemoteTracks(s *sdp.Session) []event {
	var evs []event
	for i, m := range s.Media {
		if i >= len(p.mlines) {
			break
		}
		t := p.mlines[i].t
		if t == nil {
			continue
		}
		sending := !m.Rejected() && hasSend(m.Direction())
		if sending && !t.remoteSending {
			t.remoteSending = true
			var streams []*mstream.Stream
			for _, ms := range m.Msids() {
				if ms.Stream == "-" || len(streams) >= 16 {
					continue
				}
				streams = append(streams, p.remoteStream(ms.Stream, t.receiver.track))
			}
			r, tr := t.receiver, t
			evs = append(evs, func(o Observer) { o.OnTrack(r, tr, streams) })
		} else if !sending && t.remoteSending {
			t.remoteSending = false
			t.receiver.track.SetMuted(true)
		}
	}
	return evs
}

// remoteStream returns the MediaStream for a remote stream id, creating
// it (bounded by the m-section count) and adding the track.
func (p *PeerConnection) remoteStream(id string, t *mstream.Track) *mstream.Stream {
	if p.remoteStreams == nil {
		p.remoteStreams = map[string]*mstream.Stream{}
	}
	st := p.remoteStreams[id]
	if st == nil {
		st = mstream.NewStreamWithID(id)
		if len(p.remoteStreams) < p.limits.MaxMediaSections {
			p.remoteStreams[id] = st
		}
	}
	st.AddTrack(t)
	return st
}

func (p *PeerConnection) rollbackRemote() ([]event, *Error) {
	if p.signaling != "have-remote-offer" && p.signaling != "have-remote-pranswer" {
		return nil, errState("Failed to execute 'setRemoteDescription' on 'RTCPeerConnection': Called in wrong state: " + p.signaling)
	}
	if p.signaling == "have-remote-pranswer" {
		p.pendRemote = nil
		p.signaling = "have-local-offer"
		return []event{sigEvent("have-local-offer")}, nil
	}
	p.pendRemote = nil
	// Transceivers created by the rolled-back offer go away unless a
	// track was attached meanwhile.
	var keep []*Transceiver
	for _, t := range p.transceivers {
		if t.createdBySRD && t.sender.track == nil && !p.inCurrentDesc(t) {
			t.stopped = true
			continue
		}
		keep = append(keep, t)
	}
	p.transceivers = keep
	p.undoPendingMids()
	for _, t := range p.transceivers {
		if t.remoteSending && !p.inCurrentDesc(t) {
			t.remoteSending = false
		}
	}
	p.mlines = p.prevMlines
	p.signaling = "stable"
	return []event{sigEvent("stable")}, nil
}

func (p *PeerConnection) inCurrentDesc(t *Transceiver) bool {
	if t.mid == "" || p.curLocal == nil {
		return false
	}
	return p.curLocal.s.MediaByMid(t.mid) != nil
}

// completeNegotiation applies a finished offer/answer exchange: current
// directions, negotiated codecs and extensions, data channel parameters,
// and the transport configuration (mu held).
func (p *PeerConnection) completeNegotiation(local, remote *desc, weOffered bool) []event {
	var evs []event
	answer := remote
	if !weOffered {
		answer = local
	}
	for i, sl := range p.mlines {
		if i >= len(local.s.Media) || i >= len(remote.s.Media) {
			break
		}
		lm, rm, am := local.s.Media[i], remote.s.Media[i], answer.s.Media[i]
		p.usedMids[sl.mid] = true
		if sl.kind == "application" {
			if !lm.Rejected() && !rm.Rejected() {
				p.dataMid = sl.mid
				p.remoteMaxMsg = rm.MaxMessageSize()
				p.remoteSCTPPort = rm.SCTPPort()
			} else if p.dataMid == sl.mid {
				p.dataMid = ""
			}
			continue
		}
		t := sl.t
		if t == nil {
			continue
		}
		t.pendingMid = ""
		if lm.Rejected() || rm.Rejected() {
			if !t.stopped {
				t.stopping, t.stopped = true, true
				t.currentDirection = ""
				t.sendCodecs, t.recvCodecs = nil, nil
				evs = append(evs, stopReceiverEvent(t))
			}
			continue
		}
		if t.stopping {
			t.stopped = true
		}
		if weOffered {
			t.currentDirection = reverseDirection(rm.Direction())
		} else {
			t.currentDirection = lm.Direction()
		}
		p.negotiateTransceiver(t, am)
		t.remoteSSRCs = t.remoteSSRCs[:0]
		for _, s := range rm.SSRCs() {
			if s.Attr == "cname" && len(t.remoteSSRCs) < 16 {
				t.remoteSSRCs = append(t.remoteSSRCs, s.ID)
			}
		}
		t.remoteRIDs = t.remoteRIDs[:0]
		for _, r := range rm.RIDs() {
			if r.Direction == "send" && len(t.remoteRIDs) < p.limits.MaxSimulcastLayers {
				t.remoteRIDs = append(t.remoteRIDs, r.ID)
			}
		}
	}
	p.offerSlots = nil
	p.pendingDataMid = ""
	p.prevMlines = nil
	if p.dataMid != "" {
		p.wantData = true
	}
	p.configureTransport(local, remote, weOffered)
	return evs
}

func stopReceiverEvent(t *Transceiver) event {
	return func(Observer) {
		t.receiver.track.Stop()
	}
}

// negotiateTransceiver derives send/receive codecs and extensions from
// the answer m-section (which carries the offerer's payload types).
func (p *PeerConnection) negotiateTransceiver(t *Transceiver, am *sdp.Media) {
	all := p.negotiateCodecs(t.kind, am.Codecs(), p.tableFor(t.kind))
	send, recv := p.probe(t.kind, true), p.probe(t.kind, false)
	t.sendCodecs, t.recvCodecs = t.sendCodecs[:0], t.recvCodecs[:0]
	for _, c := range all {
		if send[c.desc.Name] {
			t.sendCodecs = append(t.sendCodecs, c)
		}
		if recv[c.desc.Name] {
			t.recvCodecs = append(t.recvCodecs, c)
		}
	}
	exts := am.Extmaps()
	var ours []sdp.Extmap
	for _, e := range exts {
		for _, x := range extTable {
			if x.URI == e.URI && (x.Kind == 0 || x.Kind == t.kind) {
				ours = append(ours, sdp.Extmap{ID: e.ID, URI: e.URI})
			}
		}
	}
	t.sendExt, t.recvExt = ours, ours
}

func (p *PeerConnection) tableFor(kind mstream.Kind) []codecDesc {
	var out []codecDesc
	for _, c := range codecTable {
		if c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

// addICECandidate validates and forwards a remote candidate.
func (p *PeerConnection) addICECandidate(c ICECandidateInit) *Error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	rd := p.remoteDesc()
	if rd == nil {
		return errState("Failed to execute 'addIceCandidate' on 'RTCPeerConnection': The remote description was null")
	}
	if c.SDPMid == nil && c.SDPMLineIndex == nil && c.Candidate != "" {
		return newErr("TypeError", "Failed to execute 'addIceCandidate' on 'RTCPeerConnection': Candidate missing values for both sdpMid and sdpMLineIndex")
	}
	var m *sdp.Media
	if c.SDPMid != nil {
		m = rd.s.MediaByMid(*c.SDPMid)
		if m == nil && c.Candidate != "" {
			return newErr("OperationError", "Failed to execute 'addIceCandidate' on 'RTCPeerConnection': Error processing ICE candidate")
		}
	} else if c.SDPMLineIndex != nil {
		if int(*c.SDPMLineIndex) >= len(rd.s.Media) {
			return newErr("OperationError", "Failed to execute 'addIceCandidate' on 'RTCPeerConnection': Error processing ICE candidate")
		}
		m = rd.s.Media[*c.SDPMLineIndex]
	}
	if c.UsernameFragment != nil && m != nil && *c.UsernameFragment != rd.s.TransportOf(m).Ufrag {
		return newErr("OperationError", "Failed to execute 'addIceCandidate' on 'RTCPeerConnection': Error processing ICE candidate")
	}
	if c.Candidate == "" {
		// End of candidates.
		if p.tc != nil {
			p.tc.endOfRemoteCandidates()
		}
		return nil
	}
	if len(c.Candidate) > 1024 {
		return newErr("OperationError", "Failed to execute 'addIceCandidate' on 'RTCPeerConnection': Error processing ICE candidate")
	}
	cand, err := ice.ParseCandidate(strings.TrimPrefix(c.Candidate, "a="))
	if err != nil && !errors.Is(err, rtc.ErrUnsupported) {
		return &Error{Name: "OperationError", Message: "Failed to execute 'addIceCandidate' on 'RTCPeerConnection': Error processing ICE candidate", Err: err}
	}
	if p.remoteCandidates >= p.limits.MaxRemoteCandidates {
		// Excess candidates are dropped (console warning in the binding).
		return nil
	}
	p.remoteCandidates++
	if m != nil && !m.Rejected() {
		p.appendRemoteCandidate(m, c.Candidate)
	}
	if p.tc != nil && err == nil {
		p.tc.addRemoteCandidate(cand)
	}
	return nil
}

// appendRemoteCandidate records the candidate in the remote description
// text, as Chromium's remoteDescription getter shows it.
func (p *PeerConnection) appendRemoteCandidate(m *sdp.Media, cand string) {
	v := strings.TrimPrefix(strings.TrimPrefix(cand, "a="), "candidate:")
	m.Attributes = append(m.Attributes, sdp.NewAttr("candidate", v))
	if d := p.remoteDesc(); d != nil {
		d.text = d.s.Marshal()
	}
}
