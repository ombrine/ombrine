package pc

import (
	"crypto/rand"
	"errors"
	"time"

	"browser/rtc"
	"browser/rtc/cc"
	"browser/rtc/datachannel"
	"browser/rtc/ice"
	"browser/rtc/sctp"
	"browser/rtc/vjb"
)

// transportController owns the bundle transport of a peer connection and
// the protocols on top of it (SCTP, data channels, RTP streams). Every
// method runs on the transport loop.
type transportController struct {
	p  *PeerConnection
	tr Transport

	dtlsClient bool
	started    bool
	closed     bool

	assoc    *sctp.Association
	dcm      *datachannel.Manager
	channels map[*datachannel.Channel]*DataChannel

	pollStop func() bool
	sctpDead bool // the DTLS transport closed or failed: no SCTP any more
	pollAt   time.Time

	// Media (media.go).
	sends       map[*Sender]*sendStream
	rx          map[*Transceiver]*rxState
	bySSRC      map[uint32]*rxState
	signalled   map[uint32]*rxState  // the bySSRC entries the remote description signals (media.go)
	unsignalled []uint32             // FIFO of unsignalled SSRCs in bySSRC (capped at MaxUnsignalledSSRCs)
	streamMem   map[uint32]streamMem // numbering of stopped send streams, by SSRC (media.go)
	twccSeq     uint16
	rtcpSSRC    uint32
	rtcpStop    func() bool
	unknownRTP  uint64
	cc          ccState                          // congestion control (cc.go)
	layerSSRC   map[*Sender]map[string][2]uint32 // simulcast layer SSRCs (media.go)
	pacer       *cc.Pacer                        // created with the first transport-cc stream (pace.go)
	paceStop    func() bool
	paceAt      time.Time
	avSync      map[string]*vjb.Sync // lip sync per remote msid stream id (media.go)

	sec *secureTransport // production transport (nil with Env.NewTransport)
}

// ensureTransport creates the controller (mu held). Gathering starts here
// once rtc/ice is wired.
func (p *PeerConnection) ensureTransport() {
	if p.tc == nil {
		p.tc = &transportController{p: p, channels: map[*datachannel.Channel]*DataChannel{},
			sends: map[*Sender]*sendStream{}, rx: map[*Transceiver]*rxState{}, bySSRC: map[uint32]*rxState{}}
		if p.env.NewTransport == nil {
			p.tc.sec = newSecureTransport(p.tc)
			p.tc.tr = p.tc.sec
		}
	}
}

// configureTransport starts or updates the transport after an exchange
// completed (mu held).
func (p *PeerConnection) configureTransport(local, remote *desc, weOffered bool) {
	p.ensureTransport()
	tc := p.tc
	// DTLS role (RFC 8842): the answerer's a=setup decides.
	var answerSetup string
	var answer *desc
	if weOffered {
		answer = remote
	} else {
		answer = local
	}
	for _, m := range answer.s.Media {
		if !m.Rejected() {
			answerSetup = answer.s.TransportOf(m).Setup
			break
		}
	}
	if weOffered {
		// The remote answered: active means it is the DTLS client.
		tc.dtlsClient = answerSetup == "passive"
	} else {
		tc.dtlsClient = answerSetup == "active" || answerSetup == ""
	}
	rt := firstTransport(remote.s)
	fpHash, fp := rt.FingerprintHash, rt.Fingerprint
	// Starting calls into the transport and SCTP, which take mu: run it
	// as the next loop function (queued; we hold mu here).
	p.loop.do(func() {
		if tc.closed {
			return
		}
		if !tc.started {
			tc.start()
		}
		if tc.sec != nil {
			tc.sec.setupDTLS(tc.dtlsClient, fpHash, fp)
		}
		tc.maybeStartSCTP()
		tc.updateMedia()
	})
}

// start brings up the transport.
func (tc *transportController) start() {
	p := tc.p
	tc.started = true
	if tc.sec != nil {
		return // created with the first description; DTLS set up by the caller
	}
	tr, err := p.env.NewTransport(tc.dtlsClient)
	if err != nil {
		p.setConnState("failed", "failed")
		return
	}
	tc.tr = tr
	tr.SetHandler(TransportHandler{
		RTP:         func(b []byte) { tc.inbound(b, tc.handleRTP) },
		RTCP:        func(b []byte) { tc.inbound(b, tc.handleRTCP) },
		SCTP:        func(b []byte) { tc.inbound(b, tc.handleSCTP) },
		StateChange: func(s TransportState) { p.loop.do(func() { tc.transportState(s) }) },
	})
	tc.transportState(tr.State())
}

// inbound copies a packet from the transport and handles it on the loop.
func (tc *transportController) inbound(b []byte, h func([]byte)) {
	c := append([]byte(nil), b...)
	tc.p.loop.do(func() {
		if !tc.closed {
			h(c)
		}
	})
}

func (tc *transportController) transportState(s TransportState) {
	if tc.sec != nil {
		// ICE reports iceConnectionState itself.
		conn := map[TransportState]string{TransportNew: "new", TransportConnecting: "connecting", TransportConnected: "connected",
			TransportDisconnected: "disconnected", TransportFailed: "failed", TransportClosed: "closed"}[s]
		tc.p.setConnState("", conn)
		switch s {
		case TransportConnected:
			tc.maybeStartSCTP()
		case TransportClosed, TransportFailed:
			tc.sctpGone()
		}
		return
	}
	switch s {
	case TransportConnecting:
		tc.p.setConnState("checking", "connecting")
	case TransportConnected:
		tc.p.setConnState("connected", "connected")
	case TransportDisconnected:
		tc.p.setConnState("disconnected", "disconnected")
	case TransportFailed:
		tc.p.setConnState("failed", "failed")
		tc.sctpGone()
	case TransportClosed:
		tc.p.setConnState("closed", "closed")
		tc.sctpGone()
	}
}

// sctpGone tears down the SCTP transport when the DTLS transport under it
// closed (the peer's close_notify) or failed: the association is dropped
// without sending anything (there is no transport left to carry it) and
// every data channel closes, as RTCSctpTransport does in browsers. A
// later ICE/DTLS recovery does not revive it (the DTLS session is gone).
func (tc *transportController) sctpGone() {
	if tc.sctpDead {
		return
	}
	tc.sctpDead = true
	if tc.pollStop != nil {
		tc.pollStop()
		tc.pollStop = nil
	}
	if tc.assoc != nil {
		tc.assoc.Close()
		tc.assoc, tc.dcm = nil, nil
	}
	for ch, d := range tc.channels {
		delete(tc.channels, ch)
		d.setClosed()
	}
	p := tc.p
	p.mu.Lock()
	dcs := append([]*DataChannel(nil), p.dataChannels...)
	p.mu.Unlock()
	for _, d := range dcs {
		d.setClosed()
	}
}

// setConnState updates the ICE and connection states and fires events
// (mu not held).
func (p *PeerConnection) setConnState(iceState, conn string) {
	p.mu.Lock()
	var evs []event
	if iceState != "" && p.iceConn != iceState && !p.closed {
		p.iceConn = iceState
		evs = append(evs, func(o Observer) { o.OnICEConnectionStateChange(iceState) })
	}
	if p.connState != conn && !p.closed {
		p.connState = conn
		evs = append(evs, func(o Observer) { o.OnConnectionStateChange(conn) })
	}
	p.mu.Unlock()
	p.emit(evs)
}

func (tc *transportController) startSCTP() {
	p := tc.p
	p.mu.Lock()
	port, maxMsg := p.remoteSCTPPort, p.remoteMaxMsg
	p.mu.Unlock()
	if port == 0 {
		port = 5000
	}
	// MTU 1191 fits SCTP packets through TURN over IPv6 (Chromium's
	// value); dead peers are detected by ICE consent, so SCTP never aborts
	// on retransmission count (MaxRetransmissions -1, as Chromium).
	tc.assoc = sctp.New(sctp.Config{LocalPort: 5000, RemotePort: uint16(port), MaxMessageSize: maxMsg,
		MTU: 1191, MaxRetransmissions: -1, Clock: p.env.Clock, Rand: rand.Reader, Limits: sctp.LimitsFrom(p.limits)})
	tc.dcm = datachannel.NewManager(tc.assoc, tc.dtlsClient, datachannel.LimitsFrom(p.limits))
	tc.assoc.Connect(p.env.now())
	p.mu.Lock()
	dcs := append([]*DataChannel(nil), p.dataChannels...)
	p.mu.Unlock()
	for _, d := range dcs {
		if d.local && d.ch == nil {
			tc.openChannel(d)
		}
	}
	tc.kick()
}

// openChannel creates the protocol channel of a local DataChannel.
func (tc *transportController) openChannel(d *DataChannel) {
	if tc.dcm == nil || d.ch != nil || d.ReadyState() != "connecting" {
		return
	}
	ch, err := tc.dcm.Open(d.init)
	if err != nil {
		d.fire(func(o DataChannelObserver) { o.OnError(err) })
		d.setClosed()
		return
	}
	d.ch = ch
	tc.channels[ch] = d
	tc.takeDataEvents()
	tc.kick()
}

// takeDataEvents delivers channel events the manager produced outside
// Handle (a negotiated channel opening on a live association, a channel
// closed before the association connected).
func (tc *transportController) takeDataEvents() {
	if tc.dcm == nil {
		return
	}
	for _, de := range tc.dcm.TakeEvents() {
		tc.dataEvent(de)
	}
}

func (tc *transportController) sendData(d *DataChannel, binary bool, data []byte) {
	d.handedOff(len(data))
	if d.ch == nil {
		d.sent(len(data))
		return
	}
	if err := d.ch.Send(binary, data); err != nil {
		// send() validated state, size and the queue synchronously; this
		// is the protocol's late verdict (the state or the peer's limit
		// changed meanwhile).
		d.sent(len(data))
		e := sendError(err)
		d.fire(func(o DataChannelObserver) { o.OnError(e) })
		return
	}
	tc.kick()
}

// sendError maps a datachannel Send error to its DOMException.
func sendError(err error) *Error {
	switch {
	case errors.Is(err, datachannel.ErrNotOpen):
		return &Error{Name: "InvalidStateError", Message: "RTCDataChannel.readyState is not 'open'", Err: err}
	case errors.Is(err, rtc.ErrTooLarge):
		return &Error{Name: "TypeError", Message: "message too large for the peer", Err: err}
	case errors.Is(err, rtc.ErrBudget):
		return &Error{Name: "OperationError", Message: "send queue is full", Err: err}
	}
	return &Error{Name: "OperationError", Message: "send failed", Err: err}
}

// kick polls the sans-I/O protocols now.
func (tc *transportController) kick() { tc.poll() }

// poll drives SCTP: sends its output and schedules the next deadline.
func (tc *transportController) poll() {
	if tc.closed || tc.assoc == nil || tc.tr == nil {
		return
	}
	now := tc.p.env.now()
	for round := 0; round < 64; round++ {
		out, next := tc.assoc.Poll(now)
		for _, pkt := range out {
			_ = tc.tr.WriteSCTP(pkt)
		}
		more := tc.handleSCTPEvents()
		if len(out) == 0 && !more {
			tc.schedule(next)
			break
		}
	}
	tc.updateBuffered()
}

func (tc *transportController) schedule(next time.Time) {
	if next.IsZero() {
		return
	}
	if tc.pollStop != nil && !tc.pollAt.IsZero() && !next.Before(tc.pollAt) && tc.pollAt.After(tc.p.env.now()) {
		return
	}
	if tc.pollStop != nil {
		tc.pollStop()
	}
	d := next.Sub(tc.p.env.now())
	if d < 0 {
		d = 0
	}
	tc.pollAt = next
	tc.pollStop = tc.p.loop.after(d, func() {
		tc.pollStop, tc.pollAt = nil, time.Time{}
		tc.poll()
	})
}

func (tc *transportController) handleSCTP(b []byte) {
	if tc.assoc == nil {
		return
	}
	tc.assoc.HandlePacket(tc.p.env.now(), b)
	tc.poll()
}

// handleSCTPEvents drains association events, at most 256 message
// events per call (design b'): undrained messages stay in SCTP and count
// against its receive window, throttling a flooding peer.
func (tc *transportController) handleSCTPEvents() bool {
	if tc.assoc == nil || tc.dcm == nil {
		return false
	}
	evs := tc.assoc.NextEvents(256)
	for _, ev := range evs {
		for _, de := range tc.dcm.Handle(ev) {
			tc.dataEvent(de)
		}
	}
	tc.takeDataEvents()
	return len(evs) == 256
}

func (tc *transportController) dataEvent(ev datachannel.Event) {
	p := tc.p
	d := tc.channels[ev.Channel]
	switch ev.Kind {
	case datachannel.EventOpen:
		if d == nil {
			// Opened by the peer.
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				return
			}
			p.pruneClosedDataChannelsLocked()
			if len(p.dataChannels) >= p.limits.MaxDataChannels || !p.budget.Charge(rtc.ResDataChannels, 1) {
				p.mu.Unlock()
				ev.Channel.Close()
				return
			}
			c := ev.Channel
			d = newDataChannel(p, datachannel.Init{Label: c.Label(), Protocol: c.Protocol(), Ordered: c.Ordered(),
				MaxRetransmits: c.MaxRetransmits(), MaxPacketLifeTime: c.MaxPacketLifeTime(), Negotiated: c.Negotiated()}, false)
			d.ch = ev.Channel
			d.budgetCharged = true
			p.dataChannels = append(p.dataChannels, d)
			p.mu.Unlock()
			tc.channels[ev.Channel] = d
			d.mu.Lock()
			d.state, d.id, d.everOpened = "open", ev.Channel.ID(), true
			d.mu.Unlock()
			p.emit([]event{func(o Observer) { o.OnDataChannel(d) }})
			d.fire(func(o DataChannelObserver) { o.OnOpen() })
			return
		}
		d.setOpen(ev.Channel.ID())
	case datachannel.EventMessage:
		if d != nil {
			bin, data := ev.Binary, ev.Data
			d.mu.Lock()
			d.msgsRecv++
			d.bytesRecv += uint64(len(data))
			d.mu.Unlock()
			d.fire(func(o DataChannelObserver) { o.OnMessage(bin, data) })
		}
	case datachannel.EventClosing:
		if d != nil {
			d.mu.Lock()
			d.state = "closing"
			d.mu.Unlock()
			d.fire(func(o DataChannelObserver) { o.OnClosing() })
		}
	case datachannel.EventClosed:
		if d != nil {
			delete(tc.channels, ev.Channel)
			d.setClosed()
		}
	case datachannel.EventBufferedAmountLow:
		tc.updateBuffered()
	}
}

// updateBuffered mirrors the protocol's buffered amounts into the page
// objects.
func (tc *transportController) updateBuffered() {
	for ch, d := range tc.channels {
		now := ch.BufferedAmount()
		d.mu.Lock()
		diff := d.buffered - d.inFlight - now // bytes still on the loop queue are not sent yet
		d.mu.Unlock()
		if diff > 0 {
			d.sent(diff)
		}
	}
}

// maybeStartSCTP starts the association once a data section is
// negotiated and the transport is connected.
func (tc *transportController) maybeStartSCTP() {
	p := tc.p
	p.mu.Lock()
	want := p.dataMid != "" && !p.closed
	p.mu.Unlock()
	if want && !tc.sctpDead && tc.assoc == nil && tc.tr != nil && tc.tr.State() == TransportConnected {
		tc.startSCTP()
	}
}

// restartICE starts an ICE restart with new local credentials (mu held).
func (tc *transportController) restartICE(ufrag, pwd string) {
	if tc.sec != nil && tc.sec.agent != nil {
		var pol rtc.Policy
		if tc.p.env.Policy != nil {
			pol = tc.p.env.Policy()
		}
		if tc.p.config.ICETransportPolicy == "relay" {
			pol.RelayOnly = true
		}
		tc.sec.agent.UpdateConfig(tc.p.config.ICEServers, pol)
		tc.sec.agent.Restart(ufrag, pwd)
	}
}

// endOfRemoteCandidates is addIceCandidate(null/empty) (mu held).
func (tc *transportController) endOfRemoteCandidates() {
	if tc.sec != nil && tc.sec.agent != nil && !tc.sec.remoteDone {
		tc.sec.remoteDone = true
		tc.sec.agent.RemoteCandidatesDone()
	}
}

// addRemoteCandidate passes a trickled candidate to ICE (mu held).
func (tc *transportController) addRemoteCandidate(c ice.Candidate) {
	if tc.sec != nil && tc.sec.agent != nil {
		_ = tc.sec.agent.AddRemoteCandidate(c)
		tc.p.loop.do(tc.sec.pump)
	}
}

// senderTrackChanged applies replaceTrack: updateMedia restarts the
// sender's pipeline on the new track, or stops it for null.
func (tc *transportController) senderTrackChanged(s *Sender) {
	if !tc.closed {
		tc.updateMedia()
	}
}

func (tc *transportController) senderParamsChanged(s *Sender) {
	if !tc.closed {
		tc.ccStreamsChanged() // maxBitrate and active reach the allocation at the next tick
		tc.updateScales(s)
	}
}

func (tc *transportController) close() {
	if tc.closed {
		return
	}
	tc.closed = true
	if tc.pollStop != nil {
		tc.pollStop()
	}
	if tc.rtcpStop != nil {
		tc.rtcpStop()
	}
	tc.ccStop()
	for s, ss := range tc.sends {
		ss.stop()
		delete(tc.sends, s)
	}
	for _, rx := range tc.rx {
		tc.stopRx(rx)
	}
	if tc.assoc != nil {
		tc.assoc.Close()
		if tc.tr != nil {
			out, _ := tc.assoc.Poll(tc.p.env.now())
			for _, pkt := range out {
				_ = tc.tr.WriteSCTP(pkt)
			}
		}
	}
	if tc.tr != nil {
		_ = tc.tr.Close()
	}
}

var _ = rtc.ErrClosed
