package pc

import (
	"strings"
	"sync/atomic"
	"time"

	"browser/rtc"
	"browser/rtc/dtls"
	"browser/rtc/ice"
	"browser/rtc/sdp"
	"browser/rtc/srtp"
)

// secureTransport is the production Transport: one ICE agent (BUNDLE),
// DTLS on the selected pair, SRTP keyed from DTLS. It lives on the
// transport loop; inbound packets go straight to the controller.
type secureTransport struct {
	tc *transportController
	p  *PeerConnection

	agent       *ice.Agent
	gathering   bool
	remoteUfrag string
	remotePwd   string
	remoteCands map[string]bool
	remoteDone  bool
	iceState    ice.ConnectionState

	conn        *dtls.Conn
	dtlsClient  bool
	dtlsStarted bool
	early       [][]byte // DTLS datagrams that arrived before the conn existed
	srtp        *srtp.Session

	state    TransportState
	closed   bool
	pollStop func() bool
	pollAt   time.Time
	queued   atomic.Bool

	// Stats.
	selLocal, selRemote ice.Candidate
	pairChanges         uint64
	dropped             uint64
}

// srtpProfiles is our use_srtp preference (libwebrtc's default order with
// GCM enabled).
var srtpProfiles = []uint16{srtp.AEAD_AES_128_GCM, srtp.AEAD_AES_256_GCM, srtp.AES128_CM_HMAC_SHA1_80}

const maxEarlyDTLS = 8

func newSecureTransport(tc *transportController) *secureTransport {
	return &secureTransport{tc: tc, p: tc.p, remoteCands: map[string]bool{}, state: TransportNew}
}

var _ Transport = (*secureTransport)(nil)

// wake is called by ICE socket readers (any goroutine).
func (st *secureTransport) wake() {
	if st.queued.Swap(true) {
		return
	}
	if !st.p.loop.do(st.pump) {
		st.queued.Store(false)
	}
}

// syncICE brings the agent in line with the applied descriptions
// (transport loop, mu not held).
func (st *secureTransport) syncICE() {
	if st.closed {
		return
	}
	p := st.p
	p.mu.Lock()
	local, remote := p.localDesc(), p.remoteDesc()
	ufrag, pwd := p.ufrag, p.pwd
	cfg := p.config
	p.mu.Unlock()
	if st.agent == nil {
		if p.env.Net == nil {
			st.fail()
			return
		}
		var pol rtc.Policy
		if p.env.Policy != nil {
			pol = p.env.Policy()
		}
		if cfg.ICETransportPolicy == "relay" {
			pol.RelayOnly = true
		}
		controlling := local != nil && local.typ == "offer"
		if remote != nil {
			if tr := firstTransport(remote.s); tr.Lite {
				controlling = true
			}
		}
		a, err := ice.NewAgent(ice.Config{Controlling: controlling, Ufrag: ufrag, Pwd: pwd, Servers: cfg.ICEServers,
			Policy: pol, Net: p.env.Net, Clock: p.env.Clock, Limits: p.limits, Budget: p.budget, MDNS: p.env.MDNS,
			Wake: st.wake})
		if err != nil {
			st.fail()
			return
		}
		st.agent = a
	}
	if local != nil && !st.gathering {
		st.gathering = true
		st.agent.Gather()
	}
	if remote != nil {
		tr := firstTransport(remote.s)
		if tr.Ufrag != "" && (tr.Ufrag != st.remoteUfrag || tr.Pwd != st.remotePwd) {
			st.remoteUfrag, st.remotePwd = tr.Ufrag, tr.Pwd
			st.remoteCands = map[string]bool{}
			st.remoteDone = false
			st.agent.SetRemote(tr.Ufrag, tr.Pwd, tr.Lite)
		}
		n := 0
		for _, m := range remote.s.Media {
			if m.Rejected() {
				continue
			}
			for _, c := range m.Candidates() {
				if n++; n > p.limits.MaxRemoteCandidates {
					break
				}
				st.addRemote(c)
			}
		}
		if tr.EndOfCandidates && !st.remoteDone {
			st.remoteDone = true
			st.agent.RemoteCandidatesDone()
		}
	}
	st.pump()
}

func firstTransport(s *sdp.Session) sdp.Transport {
	// Per RFC 8843, the BUNDLE-tag is the first non-rejected mid listed in
	// a=group:BUNDLE, even when it is not m-line 0.
	for _, g := range s.Groups("BUNDLE") {
		for _, mid := range g {
			if m := s.MediaByMid(mid); m != nil && !m.Rejected() {
				return s.TransportOf(m)
			}
		}
	}
	for _, m := range s.Media {
		if !m.Rejected() {
			return s.TransportOf(m)
		}
	}
	return sdp.Transport{}
}

func (st *secureTransport) addRemote(text string) {
	if st.remoteCands[text] || len(st.remoteCands) >= st.p.limits.MaxRemoteCandidates {
		return
	}
	st.remoteCands[text] = true
	c, err := ice.ParseCandidate(strings.TrimPrefix(text, "a="))
	if err != nil {
		return
	}
	_ = st.agent.AddRemoteCandidate(c)
}

// setupDTLS creates the DTLS connection once the role and the remote
// fingerprint are known (after an offer/answer exchange).
func (st *secureTransport) setupDTLS(client bool, hash, fingerprint string) {
	if st.conn != nil || st.closed {
		return
	}
	st.dtlsClient = client
	role := dtls.Server
	if client {
		role = dtls.Client
	}
	h, fp := hash, fingerprint
	st.conn = dtls.New(dtls.Config{Role: role, Certificate: st.p.cert, SRTPProfiles: srtpProfiles,
		VerifyPeer: func(der []byte) error { return dtls.VerifyFingerprint(der, h, fp) },
		Limits:     dtls.LimitsFrom(st.p.limits)})
	if st.iceConnected() {
		st.startDTLS()
	}
	early := st.early
	st.early = nil
	now := st.p.env.now()
	for _, b := range early {
		st.handleDTLS(now, b)
	}
	st.pump()
}

func (st *secureTransport) iceConnected() bool {
	return st.iceState == ice.StateConnected || st.iceState == ice.StateCompleted
}

func (st *secureTransport) startDTLS() {
	if st.dtlsStarted || st.conn == nil {
		return
	}
	st.dtlsStarted = true
	st.conn.Start(st.p.env.now())
	st.updateState()
}

// pump runs the protocols: ICE poll and events, inbound datagrams, DTLS
// output, and the next timer.
func (st *secureTransport) pump() {
	st.queued.Store(false)
	if st.closed || st.agent == nil {
		return
	}
	now := st.p.env.now()
	next := st.agent.Poll(now)
	st.handleEvents()
	for i := 0; i < 4096; i++ {
		b, ok := st.agent.Receive()
		if !ok {
			break
		}
		st.demux(now, b.Bytes())
		b.Release()
		if st.closed {
			return
		}
	}
	if st.conn != nil {
		out, dn := st.conn.Poll(now)
		for _, d := range out {
			_ = st.agent.Send(d)
		}
		next = earliestTime(next, dn)
		st.updateState()
	}
	st.schedule(next)
}

func earliestTime(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func (st *secureTransport) schedule(next time.Time) {
	if next.IsZero() || st.closed {
		return
	}
	now := st.p.env.now()
	if st.pollStop != nil && !st.pollAt.IsZero() && !next.Before(st.pollAt) && st.pollAt.After(now) {
		return
	}
	if st.pollStop != nil {
		st.pollStop()
	}
	st.pollAt = next
	st.pollStop = st.p.loop.after(max(next.Sub(now), 0), func() {
		st.pollStop, st.pollAt = nil, time.Time{}
		st.pump()
	})
}

// demux classifies an inbound datagram (RFC 7983; STUN never gets here).
func (st *secureTransport) demux(now time.Time, b []byte) {
	if len(b) == 0 {
		return
	}
	switch c := b[0]; {
	case c >= 20 && c <= 63:
		if st.conn == nil {
			if len(st.early) < maxEarlyDTLS {
				st.early = append(st.early, append([]byte(nil), b...))
			}
			return
		}
		st.handleDTLS(now, b)
	case c >= 128 && c <= 191:
		if st.srtp == nil || len(b) < 2 {
			st.dropped++
			return
		}
		if pt := b[1] & 0x7f; pt >= 64 && pt <= 95 {
			out, err := st.srtp.UnprotectRTCP(nil, b)
			if err == nil {
				st.tc.handleRTCP(out)
			}
			return
		}
		out, err := st.srtp.UnprotectRTP(nil, b)
		if err == nil {
			st.tc.handleRTP(out)
		}
	default:
		st.dropped++
	}
}

func (st *secureTransport) handleDTLS(now time.Time, b []byte) {
	if !st.dtlsStarted && !st.dtlsClient {
		// A server starts when the client's hello arrives (ICE may not
		// have reported connected yet on this side).
		st.startDTLS()
	}
	app, err := st.conn.HandlePacket(now, b)
	for _, d := range app {
		st.tc.handleSCTP(d)
	}
	if err != nil {
		st.updateState()
		return
	}
	st.updateState()
}

// updateState derives the transport state from ICE and DTLS and keys SRTP
// when DTLS connects.
func (st *secureTransport) updateState() {
	if st.closed {
		return
	}
	s := TransportConnecting
	switch {
	case st.iceState == ice.StateFailed || (st.conn != nil && st.conn.State() == dtls.StateFailed):
		s = TransportFailed
	case st.conn != nil && st.conn.State() == dtls.StateClosed:
		s = TransportClosed
	case st.iceState == ice.StateDisconnected:
		s = TransportDisconnected
	case st.iceConnected() && st.conn != nil && st.conn.State() == dtls.StateConnected:
		if st.srtp == nil && !st.keySRTP() {
			s = TransportFailed
		} else {
			s = TransportConnected
		}
	}
	if s == st.state {
		return
	}
	st.state = s
	st.tc.transportState(s)
	if s == TransportConnected {
		for _, d := range st.conn.DrainEarlyData() {
			st.tc.handleSCTP(d)
		}
		st.tc.kick()
	}
}

func (st *secureTransport) keySRTP() bool {
	prof := st.conn.SRTPProfile()
	if prof == 0 {
		return true // data channels only
	}
	lk, ls, rk, rs, err := st.conn.SRTPKeyingMaterial()
	if err != nil {
		return false
	}
	s, err := srtp.NewSession(prof, lk, ls, rk, rs, srtp.LimitsFrom(st.p.limits))
	if err != nil {
		return false
	}
	st.srtp = s
	return true
}

// handleEvents forwards ICE events to the page and DTLS.
func (st *secureTransport) handleEvents() {
	p := st.p
	for _, ev := range st.agent.Events() {
		switch ev.Kind {
		case ice.EventLocalCandidate:
			st.localCandidate(ev.Candidate)
		case ice.EventGatheringState:
			s := "gathering"
			if ev.Gathering == ice.GatheringComplete {
				s = "complete"
			} else if ev.Gathering == ice.GatheringNew {
				s = "new"
			}
			p.mu.Lock()
			changed := p.iceGather != s && !p.closed
			p.iceGather = s
			p.mu.Unlock()
			if changed {
				p.emit([]event{func(o Observer) { o.OnICEGatheringStateChange(s) }})
			}
		case ice.EventConnectionState:
			st.iceState = ev.Connection
			if st.iceConnected() && st.dtlsClient {
				st.startDTLS()
			}
			p.setICEState(iceStateName(ev.Connection))
			st.updateState()
		case ice.EventSelectedPair:
			st.selLocal, st.selRemote = ev.Local, ev.Remote
			st.pairChanges++
		}
	}
}

func iceStateName(s ice.ConnectionState) string {
	switch s {
	case ice.StateChecking:
		return "checking"
	case ice.StateConnected:
		return "connected"
	case ice.StateCompleted:
		return "completed"
	case ice.StateDisconnected:
		return "disconnected"
	case ice.StateFailed:
		return "failed"
	case ice.StateClosed:
		return "closed"
	}
	return "new"
}

// localCandidate trickles a gathered candidate (nil: end of candidates)
// and records it in the local description, as Chromium's
// localDescription shows it.
func (st *secureTransport) localCandidate(c *ice.Candidate) {
	p := st.p
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	d := p.localDesc()
	mid, idx := "", uint16(0)
	if d != nil {
		for i, m := range d.s.Media {
			if !m.Rejected() {
				mid, idx = m.Mid(), uint16(i)
				break
			}
		}
	}
	ufrag := p.ufrag
	var init *ICECandidateInit
	url := ""
	if c == nil {
		p.gatheredDone = true
	} else {
		text := c.String()
		init = &ICECandidateInit{Candidate: text, SDPMid: &mid, SDPMLineIndex: &idx, UsernameFragment: &ufrag}
		url = c.URL
		if len(p.gathered) < maxGathered {
			p.gathered = append(p.gathered, gatheredCand{text, url})
		}
		if d != nil && int(idx) < len(d.s.Media) && len(d.s.Media[idx].Attributes) < 4000 {
			m := d.s.Media[idx]
			m.Attributes = append(m.Attributes, sdp.NewAttr("candidate", strings.TrimPrefix(text, "candidate:")))
			d.text = d.s.Marshal()
		}
	}
	p.mu.Unlock()
	p.emit([]event{func(o Observer) { o.OnICECandidate(init, url) }})
}

// setICEState updates iceConnectionState (connectionState follows the
// transport).
func (p *PeerConnection) setICEState(s string) {
	p.mu.Lock()
	changed := p.iceConn != s && !p.closed
	if changed {
		p.iceConn = s
	}
	p.mu.Unlock()
	if changed {
		p.emit([]event{func(o Observer) { o.OnICEConnectionStateChange(s) }})
	}
}

func (st *secureTransport) fail() {
	if st.state != TransportFailed {
		st.state = TransportFailed
		st.tc.transportState(TransportFailed)
	}
}

// WriteRTP implements Transport.
func (st *secureTransport) WriteRTP(pkt []byte) error {
	if st.srtp == nil || st.agent == nil || st.closed {
		return rtc.ErrClosed
	}
	out, err := st.srtp.ProtectRTP(nil, pkt)
	if err != nil {
		return err
	}
	return st.agent.Send(out)
}

// WriteRTCP implements Transport.
func (st *secureTransport) WriteRTCP(pkt []byte) error {
	if st.srtp == nil || st.agent == nil || st.closed {
		return rtc.ErrClosed
	}
	out, err := st.srtp.ProtectRTCP(nil, pkt)
	if err != nil {
		return err
	}
	return st.agent.Send(out)
}

// WriteSCTP implements Transport.
func (st *secureTransport) WriteSCTP(pkt []byte) error {
	if st.conn == nil || st.conn.State() != dtls.StateConnected || st.closed {
		return rtc.ErrClosed
	}
	out, err := st.conn.Seal(pkt)
	if err != nil {
		return err
	}
	return st.agent.Send(out)
}

// SetHandler implements Transport (inbound packets go to the controller
// directly).
func (st *secureTransport) SetHandler(TransportHandler) {}

// State implements Transport.
func (st *secureTransport) State() TransportState { return st.state }

// Close implements Transport.
func (st *secureTransport) Close() error {
	if st.closed {
		return nil
	}
	if st.conn != nil && st.agent != nil {
		if alert := st.conn.Close(); len(alert) > 0 {
			_ = st.agent.Send(alert)
		}
	}
	st.closed = true
	if st.pollStop != nil {
		st.pollStop()
	}
	if st.agent != nil {
		st.agent.Close()
	}
	st.state = TransportClosed
	return nil
}
