package pc

import (
	"slices"
	"sort"
	"strconv"
	"strings"

	"browser/media/mstream"
	"browser/rtc/sdp"
)

// JSEP (RFC 9429) offer and answer generation. Runs on the transport loop
// with mu held.

const (
	protoRTP  = "UDP/TLS/RTP/SAVPF"
	protoSCTP = "UDP/DTLS/SCTP"
)

func (p *PeerConnection) createOffer(o OfferOptions) (string, *Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.createOfferLocked(o)
}

func (p *PeerConnection) createOfferLocked(o OfferOptions) (string, *Error) {
	if p.closed {
		return "", errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	if p.signaling != "stable" && p.signaling != "have-local-offer" {
		return "", errState("Failed to execute 'createOffer' on 'RTCPeerConnection': The RTCPeerConnection's signalingState is '" + p.signaling + "'.")
	}
	// Legacy offerToReceive{Audio,Video}: ensure that many receiving
	// transceivers exist (Chromium semantics: 0 turns receiving off).
	p.applyOfferToReceive(mstream.Audio, o.OfferToReceiveAudio)
	p.applyOfferToReceive(mstream.Video, o.OfferToReceiveVideo)

	ufrag, pwd := p.ufrag, p.pwd
	if o.ICERestart || p.restartPending || p.pendingCreds() {
		if p.nextUfrag == "" {
			p.nextUfrag, p.nextPwd = newICECredentials()
		}
		ufrag, pwd = p.nextUfrag, p.nextPwd
	}

	// Slots: negotiated m-lines keep their position; new transceivers and
	// the data section are appended.
	slots := append([]mline(nil), p.mlines...)
	have := map[*Transceiver]bool{}
	haveData := false
	for _, s := range slots {
		if s.t != nil {
			have[s.t] = true
		}
		if s.kind == "application" {
			haveData = true
		}
	}
	for _, t := range p.transceivers {
		if have[t] || t.stopped {
			continue
		}
		if t.pendingMid == "" {
			t.pendingMid = p.allocMid()
		}
		slots = append(slots, mline{mid: t.pendingMid, kind: t.kind.String(), t: t})
	}
	if p.wantData && !haveData {
		if p.pendingDataMid == "" {
			p.pendingDataMid = p.allocMid()
		}
		slots = append(slots, mline{mid: p.pendingDataMid, kind: "application"})
	}
	if len(slots) > p.limits.MaxMediaSections {
		return "", errOp("Too many m-sections")
	}

	s := p.newSession()
	pts := p.newPTAllocator()
	var bundle []string
	for _, sl := range slots {
		var m *sdp.Media
		switch {
		case sl.kind == "application":
			m = p.dataSection(sl.mid, ufrag, pwd, "actpass")
		case sl.t != nil:
			m = p.offerMediaSection(sl.t, sl.mid, ufrag, pwd, pts)
		default:
			m = rejectedSection(sl.kind, sl.mid)
		}
		if m.Port != 0 {
			bundle = append(bundle, sl.mid)
		}
		s.Media = append(s.Media, m)
	}
	p.finishSession(s, bundle)
	p.offerSlots = slots
	text := s.Marshal()
	p.lastOffer = text
	return text, nil
}

// pendingCreds reports that a created-but-unapplied restart is pending.
func (p *PeerConnection) pendingCreds() bool { return p.nextUfrag != "" }

func (p *PeerConnection) applyOfferToReceive(kind mstream.Kind, n *int) {
	if n == nil {
		return
	}
	count := 0
	for _, t := range p.transceivers {
		if t.kind != kind || t.stopped || t.stopping {
			continue
		}
		if *n == 0 {
			switch t.direction {
			case "sendrecv":
				t.direction = "sendonly"
			case "recvonly":
				t.direction = "inactive"
			}
			continue
		}
		if hasRecv(t.direction) {
			count++
		} else if count < *n {
			if t.direction == "sendonly" {
				t.direction = "sendrecv"
			} else if t.direction == "inactive" {
				t.direction = "recvonly"
			}
			count++
		}
	}
	for ; count < *n && count < 16 && len(p.transceivers) < p.limits.MaxMediaSections; count++ {
		p.newTransceiver(kind, "recvonly", false)
	}
}

// allocMid returns the smallest unused numeric mid.
func (p *PeerConnection) allocMid() string {
	for {
		m := strconv.Itoa(p.nextMid)
		p.nextMid++
		if !p.usedMids[m] {
			p.usedMids[m] = true
			return m
		}
	}
}

func (p *PeerConnection) newSession() *sdp.Session {
	if p.localDesc() != nil {
		p.sessionVersion++
	}
	return &sdp.Session{
		Version: 0,
		Origin: sdp.Origin{Username: "-", SessionID: p.sessionID, SessionVersion: p.sessionVersion,
			NetType: "IN", AddrType: "IP4", Address: "127.0.0.1"},
		Name:   "-",
		Timing: []string{"0 0"},
	}
}

// finishSession adds the session-level attributes Chromium writes.
func (p *PeerConnection) finishSession(s *sdp.Session, bundle []string) {
	if len(bundle) > 0 {
		s.Attributes = append(s.Attributes, sdp.NewAttr("group", "BUNDLE "+strings.Join(bundle, " ")))
	}
	s.Attributes = append(s.Attributes, sdp.Flag("extmap-allow-mixed"))
	var streams []string
	seen := map[string]bool{}
	for _, m := range s.Media {
		for _, ms := range m.Msids() {
			if ms.Stream != "-" && !seen[ms.Stream] {
				seen[ms.Stream] = true
				streams = append(streams, ms.Stream)
			}
		}
	}
	v := " WMS"
	for _, st := range streams {
		v += " " + st
	}
	s.Attributes = append(s.Attributes, sdp.NewAttr("msid-semantic", v))
}

// transportAttrs appends the ICE/DTLS attributes of an m-section.
func (p *PeerConnection) transportAttrs(m *sdp.Media, ufrag, pwd, setup string) {
	m.Attributes = append(m.Attributes,
		sdp.NewAttr("ice-ufrag", ufrag),
		sdp.NewAttr("ice-pwd", pwd),
		sdp.NewAttr("ice-options", "trickle"),
	)
	for _, fp := range p.fingerprints {
		m.Attributes = append(m.Attributes, sdp.NewAttr("fingerprint", "sha-256 "+fp))
	}
	m.Attributes = append(m.Attributes, sdp.NewAttr("setup", setup))
}

func (p *PeerConnection) dataSection(mid, ufrag, pwd, setup string) *sdp.Media {
	m := &sdp.Media{Type: "application", Port: 9, Proto: protoSCTP, Formats: []string{"webrtc-datachannel"},
		Connection: &sdp.Connection{NetType: "IN", AddrType: "IP4", Address: "0.0.0.0"}}
	p.transportAttrs(m, ufrag, pwd, setup)
	m.Attributes = append(m.Attributes,
		sdp.NewAttr("mid", mid),
		sdp.NewAttr("sctp-port", "5000"),
		sdp.NewAttr("max-message-size", strconv.Itoa(p.limits.MaxMessageSize)),
	)
	return m
}

func rejectedSection(kind, mid string) *sdp.Media {
	proto, formats := protoRTP, []string{"0"}
	if kind == "application" {
		proto, formats = protoSCTP, []string{"webrtc-datachannel"}
	}
	m := &sdp.Media{Type: kind, Port: 0, Proto: proto, Formats: formats,
		Connection: &sdp.Connection{NetType: "IN", AddrType: "IP4", Address: "0.0.0.0"}}
	if mid != "" {
		m.Attributes = append(m.Attributes, sdp.NewAttr("mid", mid))
	}
	return m
}

// ptAllocator keeps payload types consistent across a bundle: a PT means
// the same codec in every m-section.
type ptAllocator struct {
	used map[uint8]string // pt -> codec key
}

func codecKey(c codecDesc, rtx bool) string {
	if rtx {
		return "rtx/" + c.Name + "/" + c.Fmtp
	}
	return c.Name + "/" + c.Fmtp
}

func (p *PeerConnection) newPTAllocator() *ptAllocator {
	a := &ptAllocator{used: map[uint8]string{}}
	for _, t := range p.transceivers {
		for _, list := range [][]negCodec{t.sendCodecs, t.recvCodecs} {
			for _, n := range list {
				a.used[n.PT] = codecKey(n.desc, false)
				if n.RTXPT != 0 {
					a.used[n.RTXPT] = codecKey(n.desc, true)
				}
			}
		}
	}
	return a
}

// pick returns want if free (or already bound to key), else a free PT.
func (a *ptAllocator) pick(want uint8, key string) uint8 {
	if k, ok := a.used[want]; !ok || k == key {
		a.used[want] = key
		return want
	}
	for pt := uint8(96); pt <= 127; pt++ {
		if _, ok := a.used[pt]; !ok {
			a.used[pt] = key
			return pt
		}
	}
	for pt := uint8(35); pt <= 63; pt++ {
		if _, ok := a.used[pt]; !ok {
			a.used[pt] = key
			return pt
		}
	}
	return want
}

// orderByPrefs applies setCodecPreferences.
func orderByPrefs(kind mstream.Kind, list []codecDesc, prefs []CodecCapability) []codecDesc {
	if len(prefs) == 0 {
		return list
	}
	var out []codecDesc
	used := map[int]bool{}
	for _, pr := range prefs {
		for i, c := range list {
			if used[i] {
				continue
			}
			if strings.EqualFold(pr.MimeType, kind.String()+"/"+c.SDPName) && pr.ClockRate == c.ClockRate &&
				(pr.SDPFmtpLine == "" || pr.SDPFmtpLine == c.Fmtp) {
				out = append(out, c)
				used[i] = true
			}
		}
	}
	return out
}

func (p *PeerConnection) offerMediaSection(t *Transceiver, mid, ufrag, pwd string, pts *ptAllocator) *sdp.Media {
	if t.stopping || t.stopped {
		return rejectedSection(t.kind.String(), mid)
	}
	codecs := orderByPrefs(t.kind, p.localCodecs(t.kind, t.direction), t.codecPrefs)
	if len(codecs) == 0 {
		// Nothing we can encode or decode: offer the section rejected
		// rather than an invalid one.
		return rejectedSection(t.kind.String(), mid)
	}
	neg := negotiatedByName(t)
	var entries []negCodec
	for _, c := range codecs {
		pt, rtx := c.PT, c.RTXPT
		if n, ok := neg[c.Name]; ok {
			pt, rtx = n.PT, n.RTXPT
		}
		e := negCodec{desc: c, PT: pts.pick(pt, codecKey(c, false)), Fmtp: c.Fmtp, FB: c.FB}
		if rtx != 0 {
			e.RTXPT = pts.pick(rtx, codecKey(c, true))
		}
		entries = append(entries, e)
	}
	m := p.rtpSection(t, mid, entries, extensionsFor(t.kind, t.recvExt), t.direction)
	p.transportAttrsBefore(m, ufrag, pwd, "actpass")
	return m
}

func negotiatedByName(t *Transceiver) map[string]negCodec {
	m := map[string]negCodec{}
	for _, list := range [][]negCodec{t.recvCodecs, t.sendCodecs} {
		for _, n := range list {
			if _, ok := m[n.desc.Name]; !ok {
				m[n.desc.Name] = n
			}
		}
	}
	return m
}

// extensionsFor returns our header extensions for kind, keeping the ids
// already negotiated.
func extensionsFor(kind mstream.Kind, negotiated []sdp.Extmap) []sdp.Extmap {
	ids := map[string]int{}
	for _, e := range negotiated {
		ids[e.URI] = e.ID
	}
	var out []sdp.Extmap
	for _, e := range extTable {
		if e.Kind != 0 && e.Kind != kind {
			continue
		}
		id := e.ID
		v, ok := ids[e.URI]
		if ok {
			id = v
		} else if answerOnly[e.URI] {
			continue
		}
		out = append(out, sdp.Extmap{ID: id, URI: e.URI})
	}
	return out
}

// rtpSection builds an audio/video m-section (transport attributes are
// inserted by the caller in front of a=mid).
func (p *PeerConnection) rtpSection(t *Transceiver, mid string, codecs []negCodec, exts []sdp.Extmap, dir string) *sdp.Media {
	m := &sdp.Media{Type: t.kind.String(), Port: 9, Proto: protoRTP,
		Connection: &sdp.Connection{NetType: "IN", AddrType: "IP4", Address: "0.0.0.0"}}
	for _, c := range codecs {
		m.Formats = append(m.Formats, strconv.Itoa(int(c.PT)))
		if c.RTXPT != 0 {
			m.Formats = append(m.Formats, strconv.Itoa(int(c.RTXPT)))
		}
	}
	a := func(k, v string) { m.Attributes = append(m.Attributes, sdp.NewAttr(k, v)) }
	a("rtcp", "9 IN IP4 0.0.0.0")
	a("mid", mid)
	for _, e := range exts {
		a("extmap", strconv.Itoa(e.ID)+" "+e.URI)
	}
	m.Attributes = append(m.Attributes, sdp.Flag(dir))
	s := t.sender
	sending := hasSend(dir)
	var msids []string
	if sending {
		if len(s.streams) == 0 {
			msids = []string{"- " + s.trackID}
		}
		for _, st := range s.streams {
			msids = append(msids, st+" "+s.trackID)
		}
		for _, v := range msids {
			a("msid", v)
		}
	}
	m.Attributes = append(m.Attributes, sdp.Flag("rtcp-mux"), sdp.Flag("rtcp-rsize"))
	rtx := false
	for _, c := range codecs {
		pt := strconv.Itoa(int(c.PT))
		if c.desc.Channels > 1 {
			a("rtpmap", pt+" "+c.desc.SDPName+"/"+strconv.Itoa(c.desc.ClockRate)+"/"+strconv.Itoa(c.desc.Channels))
		} else {
			a("rtpmap", pt+" "+c.desc.SDPName+"/"+strconv.Itoa(c.desc.ClockRate))
		}
		for _, fb := range c.FB {
			a("rtcp-fb", pt+" "+fb)
		}
		if c.Fmtp != "" {
			a("fmtp", pt+" "+c.Fmtp)
		}
		if c.RTXPT != 0 {
			rtx = true
			r := strconv.Itoa(int(c.RTXPT))
			a("rtpmap", r+" rtx/"+strconv.Itoa(c.desc.ClockRate))
			a("fmtp", r+" apt="+pt)
		}
	}
	if sending {
		rids := ridsOf(s.encodings)
		if len(rids) > 1 {
			for _, r := range rids {
				a("rid", r+" send")
			}
			a("simulcast", "send "+strings.Join(rids, ";"))
		} else if len(s.sim) > 1 {
			// SSRC simulcast adopted from a munged local description:
			// keep signaling it, as Chromium does
			ids := make([]string, len(s.sim))
			for i, id := range s.sim {
				ids[i] = u32(id)
			}
			a("ssrc-group", "SIM "+strings.Join(ids, " "))
			var all []uint32
			for i, id := range s.sim {
				all = append(all, id)
				if rtx && s.simRTX[i] != 0 {
					a("ssrc-group", "FID "+u32(id)+" "+u32(s.simRTX[i]))
					all = append(all, s.simRTX[i])
				}
			}
			for _, id := range all {
				a("ssrc", u32(id)+" cname:"+p.cname)
				for _, v := range msids {
					a("ssrc", u32(id)+" msid:"+v)
				}
			}
		} else {
			if rtx {
				a("ssrc-group", "FID "+u32(s.ssrc)+" "+u32(s.rtxSSRC))
			}
			ssrcs := []uint32{s.ssrc}
			if rtx {
				ssrcs = append(ssrcs, s.rtxSSRC)
			}
			for _, id := range ssrcs {
				a("ssrc", u32(id)+" cname:"+p.cname)
				for _, v := range msids {
					a("ssrc", u32(id)+" msid:"+v)
				}
			}
		}
	}
	return m
}

func ridsOf(encs []Encoding) []string {
	var out []string
	for _, e := range encs {
		if e.RID != "" {
			out = append(out, e.RID)
		}
	}
	return out
}

func u32(v uint32) string { return strconv.FormatUint(uint64(v), 10) }

// transportAttrsBefore inserts the transport attributes in front of a=mid
// (Chromium's attribute order: c=, a=rtcp, ICE, fingerprint, setup, mid).
func (p *PeerConnection) transportAttrsBefore(m *sdp.Media, ufrag, pwd, setup string) {
	tmp := &sdp.Media{}
	p.transportAttrs(tmp, ufrag, pwd, setup)
	idx := len(m.Attributes)
	for i, a := range m.Attributes {
		if a.Key == "mid" {
			idx = i
			break
		}
	}
	out := make([]sdp.Attribute, 0, len(m.Attributes)+len(tmp.Attributes))
	out = append(out, m.Attributes[:idx]...)
	out = append(out, tmp.Attributes...)
	out = append(out, m.Attributes[idx:]...)
	m.Attributes = out
}

func (p *PeerConnection) createAnswer() (string, *Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.createAnswerLocked()
}

func (p *PeerConnection) createAnswerLocked() (string, *Error) {
	if p.closed {
		return "", errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	if p.signaling != "have-remote-offer" && p.signaling != "have-local-pranswer" {
		return "", errState("Failed to execute 'createAnswer' on 'RTCPeerConnection': PeerConnection cannot create an answer in a state other than have-remote-offer or have-local-pranswer.")
	}
	remote := p.pendRemote
	if remote == nil {
		return "", errState("no remote offer")
	}
	ufrag, pwd := p.ufrag, p.pwd
	if p.remoteRestarted(remote) || p.pendingCreds() {
		if p.nextUfrag == "" {
			p.nextUfrag, p.nextPwd = newICECredentials()
		}
		ufrag, pwd = p.nextUfrag, p.nextPwd
	}
	setup := p.answerSetup(remote)
	s := p.newSession()
	bundleOffered := map[string]bool{}
	if g := remote.s.Groups("BUNDLE"); len(g) > 0 {
		for _, mid := range g[0] {
			bundleOffered[mid] = true
		}
	}
	var bundle []string
	dataTaken := false
	for i, rm := range remote.s.Media {
		sl := p.mlines[i]
		var m *sdp.Media
		switch {
		case rm.Rejected():
			m = rejectedLike(rm)
		case sl.kind == "application" && rm.IsSCTP() && !dataTaken:
			dataTaken = true
			m = p.dataSection(sl.mid, ufrag, pwd, setup)
		case sl.t != nil && rm.IsRTP():
			m = p.answerMediaSection(sl.t, rm, ufrag, pwd, setup)
		default:
			m = rejectedLike(rm)
		}
		if m.Port != 0 && (len(bundleOffered) == 0 || bundleOffered[sl.mid]) {
			bundle = append(bundle, sl.mid)
		}
		s.Media = append(s.Media, m)
	}
	p.finishSession(s, bundle)
	text := s.Marshal()
	p.lastAnswer = text
	return text, nil
}

// rejectedLike rejects a remote m-section, echoing what JSEP requires.
func rejectedLike(rm *sdp.Media) *sdp.Media {
	m := &sdp.Media{Type: rm.Type, Port: 0, Proto: rm.Proto, Formats: append([]string(nil), rm.Formats...),
		Connection: &sdp.Connection{NetType: "IN", AddrType: "IP4", Address: "0.0.0.0"}}
	if len(m.Formats) == 0 {
		m.Formats = []string{"0"}
	}
	if len(m.Formats) > 1 && rm.IsRTP() {
		m.Formats = m.Formats[:1]
	}
	if mid := rm.Mid(); mid != "" {
		m.Attributes = append(m.Attributes, sdp.NewAttr("mid", mid))
	}
	return m
}

// answerSetup picks our a=setup for an answer (RFC 8842): active unless
// the offerer insists on being active.
func (p *PeerConnection) answerSetup(remote *desc) string {
	for _, m := range remote.s.Media {
		if m.Rejected() {
			continue
		}
		if p.remoteSetupOf(remote, m) == "active" {
			return "passive"
		}
		break
	}
	return "active"
}

func (p *PeerConnection) remoteSetupOf(d *desc, m *sdp.Media) string {
	return d.s.TransportOf(m).Setup
}

// remoteRestarted reports whether the remote offer changed its ICE
// credentials relative to the current remote description.
func (p *PeerConnection) remoteRestarted(remote *desc) bool {
	if p.curRemote == nil || remote == nil {
		return false
	}
	return firstUfrag(p.curRemote.s) != firstUfrag(remote.s)
}

func firstUfrag(s *sdp.Session) string {
	for _, m := range s.Media {
		if !m.Rejected() {
			return s.TransportOf(m).Ufrag
		}
	}
	return ""
}

// negotiateCodecs matches the remote codecs against ours for a direction;
// it keeps the remote order and PT numbers. RTX is kept for kept codecs
// whose apt points at them.
func (p *PeerConnection) negotiateCodecs(kind mstream.Kind, remote []sdp.Codec, local []codecDesc) []negCodec {
	rtxFor := map[uint8]uint8{} // apt -> rtx pt
	for _, rc := range remote {
		if strings.EqualFold(rc.Name, "rtx") {
			if apt, err := strconv.Atoi(sdp.FmtpParams(rc.Fmtp)["apt"]); err == nil && apt >= 0 && apt < 128 {
				rtxFor[uint8(apt)] = rc.PT
			}
		}
	}
	var out []negCodec
	usedLocal := map[int]bool{}
	for _, rc := range remote {
		for i, lc := range local {
			if usedLocal[i] && lc.Name != "h264" {
				continue
			}
			if !codecMatches(lc, rc) {
				continue
			}
			usedLocal[i] = true
			n := negCodec{desc: lc, PT: rc.PT, Fmtp: lc.Fmtp, FB: intersectFB(lc.FB, rc.FB)}
			if lc.Name == "h264" {
				// Answer with our profile-level-id but keep packetization
				// mode and level asymmetry from the offer.
				n.Fmtp = h264AnswerFmtp(lc.Fmtp, rc.Fmtp)
			}
			if lc.RTXPT != 0 {
				n.RTXPT = rtxFor[rc.PT]
			}
			out = append(out, n)
			break
		}
	}
	return out
}

// orderByLocal sorts negotiated codecs by their position in local (stable
// for several matches of one local codec, e.g. H.264 profiles).
func orderByLocal(codecs []negCodec, local []codecDesc) []negCodec {
	rank := func(c negCodec) int {
		for i, l := range local {
			if l.Name == c.desc.Name && l.Fmtp == c.desc.Fmtp {
				return i
			}
		}
		return len(local)
	}
	out := append([]negCodec(nil), codecs...)
	slices.SortStableFunc(out, func(a, b negCodec) int { return rank(a) - rank(b) })
	return out
}

func intersectFB(local, remote []string) []string {
	var out []string
	for _, l := range local {
		for _, r := range remote {
			if l == r {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

func h264AnswerFmtp(local, remote string) string {
	lp, rp := sdp.FmtpParams(local), sdp.FmtpParams(remote)
	out := map[string]string{"profile-level-id": orDefault(rp["profile-level-id"], lp["profile-level-id"])}
	if v := rp["packetization-mode"]; v != "" {
		out["packetization-mode"] = v
	}
	if v := rp["level-asymmetry-allowed"]; v != "" {
		out["level-asymmetry-allowed"] = v
	}
	keys := make([]string, 0, len(out))
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, k+"="+out[k])
	}
	return strings.Join(parts, ";")
}

func (p *PeerConnection) answerMediaSection(t *Transceiver, rm *sdp.Media, ufrag, pwd, setup string) *sdp.Media {
	mid := rm.Mid()
	if t.stopping || t.stopped {
		return rejectedLike(rm)
	}
	dir := intersectDirection(t.direction, reverseDirection(rm.Direction()))
	local := orderByPrefs(t.kind, p.localCodecs(t.kind, dir), t.codecPrefs)
	codecs := p.negotiateCodecs(t.kind, rm.Codecs(), local)
	if len(t.codecPrefs) > 0 {
		// the answerer's setCodecPreferences order wins over the offer's
		// (Chromium; webrtc samples change-codecs)
		codecs = orderByLocal(codecs, local)
	}
	if len(codecs) == 0 {
		return rejectedLike(rm)
	}
	// Extensions: the offered ones we support, with the offered ids.
	var exts []sdp.Extmap
	for _, re := range rm.Extmaps() {
		for _, e := range extTable {
			if e.URI == re.URI && (e.Kind == 0 || e.Kind == t.kind) {
				exts = append(exts, sdp.Extmap{ID: re.ID, URI: re.URI})
				break
			}
		}
	}
	m := p.rtpSection(t, mid, codecs, exts, dir)
	if !rm.Has("rtcp-rsize") {
		var keep []sdp.Attribute
		for _, a := range m.Attributes {
			if a.Key != "rtcp-rsize" {
				keep = append(keep, a)
			}
		}
		m.Attributes = keep
	}
	// An offer that sends simulcast (rids) is answered without a=rid and
	// a=simulcast, as Chromium does: the offerer then sends only its first
	// encoding as a plain stream (JSEP 5.3.1), which one receiver can
	// decode. Answering the rids as recv would bring every layer, each on
	// its own SSRC, into one receiver.
	p.transportAttrsBefore(m, ufrag, pwd, setup)
	return m
}
