package pc

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strconv"
	"sync"
	"time"

	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/dtls"
	"browser/rtc/ice"
	"browser/rtc/sdp"
)

// desc is an applied description.
type desc struct {
	typ  string
	text string
	s    *sdp.Session
}

func (d *desc) public() *SessionDescription {
	if d == nil {
		return nil
	}
	return &SessionDescription{Type: d.typ, SDP: d.text}
}

// mline is one m-section slot of the negotiated session, in m-line order.
type mline struct {
	mid  string
	kind string       // "audio", "video", "application", or another type (rejected)
	t    *Transceiver // nil for application and foreign sections
}

// PeerConnection is the Go side of one RTCPeerConnection.
//
// Locking: mu guards the JSEP state (descriptions, transceivers, m-line
// slots, data channel list) which the page loop touches synchronously
// (AddTransceiver, Snapshot) and the transport loop changes in
// operations. Observer callbacks are never called with mu held: they are
// collected and posted after unlocking.
type PeerConnection struct {
	env    *Env
	limits rtc.Limits
	budget *rtc.Budget
	loop   *loop

	mu         sync.Mutex
	config     Configuration
	observer   Observer
	closed     bool
	signaling  string
	iceConn    string
	iceGather  string
	connState  string
	curLocal   *desc
	pendLocal  *desc
	curRemote  *desc
	pendRemote *desc

	transceivers []*Transceiver
	mlines       []mline // negotiated slots (from the last applied offer)
	offerSlots   []mline // slots of the last created offer

	dataChannels []*DataChannel
	dcOpened     uint64 // lifetime opened channels (preserved when closed channels are pruned)
	dcClosed     uint64 // lifetime closed channels
	wantData     bool   // a data channel exists: offer an application section
	dataMid      string // mid of the application section once negotiated
	remoteMaxMsg int

	ufrag, pwd         string
	nextUfrag, nextPwd string // ICE restart credentials, created but not applied
	restartPending     bool
	pendingDataMid     string
	prevMlines         []mline        // slots before the pending offer (rollback)
	gathered           []gatheredCand // local candidates of the current credentials
	gatheredDone       bool           // ... and gathering completed
	reemit             bool           // a local offer carrying them was rolled back
	reemitEvs          []event        // re-emitted candidates, surfaced after setLocalDescription resolves
	remoteCandidates   int
	remoteStreams      map[string]*mstream.Stream
	remoteSCTPPort     int
	cert               *dtls.Certificate
	certs              []*dtls.Certificate
	fingerprint        string
	fingerprints       []string
	sessionID          string
	sessionVersion     uint64
	cname              string
	lastOffer          string
	lastAnswer         string
	usedMids           map[string]bool
	nextMid            int

	negotiationNeeded bool
	nnPosted          bool

	tc *transportController // nil until the first offer/answer completes
}

// New creates a peer connection (the transport starts after the first
// offer/answer exchange).
func New(env *Env, c Configuration) (*PeerConnection, error) {
	if env == nil {
		return nil, fmt.Errorf("pc: nil Env: %w", rtc.ErrUnsupported)
	}
	l := env.Limits.WithDefaults()
	b := rtc.NewBudget(env.Budget, rtc.PeerConnectionCaps(l))
	if !env.Budget.Charge(rtc.ResPeerConnections, 1) {
		return nil, &Error{Name: "OperationError", Message: "Too many peer connections", Err: rtc.ErrBudget}
	}
	if err := validateConfig(c); err != nil {
		env.Budget.Release(rtc.ResPeerConnections, 1)
		return nil, err
	}
	var certs []*dtls.Certificate
	if len(c.Certificates) > 0 {
		if len(c.Certificates) > 8 {
			env.Budget.Release(rtc.ResPeerConnections, 1)
			return nil, newErr("InvalidAccessError", "too many certificates")
		}
		for _, cc := range c.Certificates {
			if cc == nil {
				env.Budget.Release(rtc.ResPeerConnections, 1)
				return nil, newErr("InvalidAccessError", "nil certificate")
			}
			certs = append(certs, cc)
		}
	} else {
		cert, err := dtls.GenerateCertificate(dtls.ECDSAP256, 0, rand.Reader)
		if err != nil {
			env.Budget.Release(rtc.ResPeerConnections, 1)
			return nil, &Error{Name: "OperationError", Message: "certificate generation failed", Err: err}
		}
		certs = []*dtls.Certificate{cert}
	}
	fps := make([]string, len(certs))
	for i, cc := range certs {
		fp, err := dtls.Fingerprint(cc.DER, "sha-256")
		if err != nil {
			env.Budget.Release(rtc.ResPeerConnections, 1)
			return nil, &Error{Name: "OperationError", Message: "fingerprint", Err: err}
		}
		fps[i] = fp
	}
	p := &PeerConnection{
		env: env, limits: l, budget: b,
		config: c, signaling: "stable", iceConn: "new", iceGather: "new", connState: "new",
		cert: certs[0], certs: certs, fingerprint: fps[0], fingerprints: fps,
		sessionID:      strconv.FormatUint(randUint64()>>1, 10),
		sessionVersion: 1,
		cname:          randToken(12),
		usedMids:       map[string]bool{},
		remoteMaxMsg:   65536,
	}
	p.ufrag, p.pwd = newICECredentials()
	p.loop = newLoop(env.Inline, env.Scheduler)
	return p, nil
}

func validateConfig(c Configuration) error {
	switch c.BundlePolicy {
	case "", "balanced", "max-bundle", "max-compat":
	default:
		return newErr("TypeError", "invalid bundlePolicy")
	}
	switch c.RTCPMuxPolicy {
	case "", "require":
	default:
		return newErr("TypeError", "invalid rtcpMuxPolicy")
	}
	switch c.ICETransportPolicy {
	case "", "all", "relay":
	default:
		return newErr("TypeError", "invalid iceTransportPolicy")
	}
	if c.ICECandidatePoolSize < 0 || c.ICECandidatePoolSize > 255 {
		return newErr("TypeError", "invalid iceCandidatePoolSize")
	}
	return nil
}

func randUint64() uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint64(b[:])
}

func randUint32() uint32 {
	for {
		if v := uint32(randUint64()); v != 0 {
			return v
		}
	}
}

// randToken returns n characters of the ICE alphabet (RFC 8839 ice-char:
// ALPHA / DIGIT / "+" / "/").
func randToken(n int) string {
	b := make([]byte, (n*3+3)/4)
	_, _ = rand.Read(b)
	s := base64.StdEncoding.EncodeToString(b)
	return s[:n]
}

func newICECredentials() (ufrag, pwd string) { return randToken(4), randToken(24) }

// do runs fn on the transport loop; when the loop is gone or fn panics before
// returning, fail runs on the page loop instead so callers' callbacks resolve.
func (p *PeerConnection) do(fn func(), fail func()) {
	wrapped := fn
	if fail != nil {
		wrapped = func() {
			completed := false
			defer func() {
				if !completed {
					if r := recover(); r != nil {
						if p.loop != nil && p.loop.onPanic != nil {
							p.loop.onPanic(r)
						}
						p.env.post(fail)
					}
				}
			}()
			fn()
			completed = true
		}
	}
	if !p.loop.do(wrapped) && fail != nil {
		p.env.post(fail)
	}
}

// event is an observer callback collected under mu and posted after.
type event func(o Observer)

func (p *PeerConnection) emit(evs []event) {
	if len(evs) == 0 {
		return
	}
	p.env.post(func() {
		p.mu.Lock()
		o, closed := p.observer, p.closed
		p.mu.Unlock()
		if o == nil {
			return
		}
		for _, ev := range evs {
			if closed {
				return
			}
			ev(o)
		}
	})
}

// CreateOffer produces an offer.
func (p *PeerConnection) CreateOffer(o OfferOptions, done func(sdp string, err error)) {
	p.do(func() {
		text, err := p.createOffer(o)
		p.env.post(func() { done(text, errOrNil(err)) })
	}, func() { done("", errState("The RTCPeerConnection's signalingState is 'closed'.")) })
}

// CreateAnswer produces an answer.
func (p *PeerConnection) CreateAnswer(done func(sdp string, err error)) {
	p.do(func() {
		text, err := p.createAnswer()
		p.env.post(func() { done(text, errOrNil(err)) })
	}, func() { done("", errState("The RTCPeerConnection's signalingState is 'closed'.")) })
}

// SetLocalDescription applies a local description (typ "" or sdp "" is
// the implicit form: create the offer or answer and apply it).
func (p *PeerConnection) SetLocalDescription(typ, text string, done func(err error)) {
	var once sync.Once
	finish := func(err error) {
		if done != nil {
			once.Do(func() { done(err) })
		}
	}
	p.do(func() {
		evs, err := p.setLocal(typ, text)
		p.emit(evs)
		// The operation resolves before ICE reacts: candidates gathered
		// for this description are surfaced after the promise (JSEP 5.9).
		if done != nil {
			p.env.post(func() { finish(errOrNil(err)) })
		}
		p.mu.Lock()
		re := p.reemitEvs
		p.reemitEvs = nil
		p.mu.Unlock()
		p.emit(re)
		if err == nil {
			p.syncTransport()
		}
		p.afterOperation()
	}, func() {
		finish(errState("The RTCPeerConnection's signalingState is 'closed'."))
	})
}

// SetRemoteDescription applies a remote description.
func (p *PeerConnection) SetRemoteDescription(typ, text string, done func(err error)) {
	var once sync.Once
	finish := func(err error) {
		if done != nil {
			once.Do(func() { done(err) })
		}
	}
	p.do(func() {
		evs, err := p.setRemote(typ, text)
		p.emit(evs)
		// The operation resolves before ICE reacts: candidates gathered
		// for this description are surfaced after the promise (JSEP 5.9).
		if done != nil {
			p.env.post(func() { finish(errOrNil(err)) })
		}
		if err == nil {
			p.syncTransport()
		}
		p.afterOperation()
	}, func() {
		finish(errState("The RTCPeerConnection's signalingState is 'closed'."))
	})
}

// errOrNil keeps a nil *Error from becoming a non-nil error interface.
func errOrNil(e *Error) error {
	if e == nil {
		return nil
	}
	return e
}

// AddICECandidate adds a remote candidate (empty Candidate text: end of
// candidates).
func (p *PeerConnection) AddICECandidate(c ICECandidateInit, done func(err error)) {
	p.do(func() {
		err := p.addICECandidate(c)
		if done != nil {
			p.env.post(func() { done(errOrNil(err)) })
		}
	}, func() {
		if done != nil {
			done(errState("The RTCPeerConnection's signalingState is 'closed'."))
		}
	})
}

// Transceivers lists the transceivers in creation order.
func (p *PeerConnection) Transceivers() []*Transceiver {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*Transceiver(nil), p.transceivers...)
}

// SetConfiguration changes the configuration (setConfiguration rules:
// bundle and rtcp-mux policy and certificates cannot change).
func (p *PeerConnection) SetConfiguration(c Configuration) error {
	if err := validateConfig(c); err != nil {
		return err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	if orDefault(c.BundlePolicy, "balanced") != orDefault(p.config.BundlePolicy, "balanced") {
		p.mu.Unlock()
		return newErr("InvalidModificationError", "Attempted to modify the PeerConnection's configuration in an unsupported way.")
	}
	if len(c.Certificates) > 0 && (len(p.config.Certificates) == 0 || c.Certificates[0] != p.config.Certificates[0]) {
		p.mu.Unlock()
		return newErr("InvalidModificationError", "Attempted to modify the PeerConnection's configuration in an unsupported way.")
	}
	c.Certificates = p.config.Certificates
	p.config = c
	tc := p.tc
	p.mu.Unlock()
	if tc != nil && tc.sec != nil {
		servers := append([]ice.Server(nil), c.ICEServers...)
		relayOnly := c.ICETransportPolicy == "relay"
		p.loop.do(func() {
			if tc.sec != nil && tc.sec.agent != nil {
				var pol rtc.Policy
				if p.env.Policy != nil {
					pol = p.env.Policy()
				}
				if relayOnly {
					pol.RelayOnly = true
				}
				tc.sec.agent.UpdateConfig(servers, pol)
			}
		})
	}
	return nil
}

// GetConfiguration returns the configuration.
func (p *PeerConnection) GetConfiguration() Configuration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.config
}

// RestartICE marks the next offer as an ICE restart.
func (p *PeerConnection) RestartICE() {
	p.mu.Lock()
	if p.closed || (p.curLocal == nil && p.pendLocal == nil) {
		p.mu.Unlock()
		return
	}
	p.restartPending = true
	p.mu.Unlock()
	p.updateNegotiationNeeded()
}

// NegotiationNeeded reports whether renegotiation is currently needed
// (webrtc-pc "check if negotiation is needed").
func (p *PeerConnection) NegotiationNeeded() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	return p.checkNegotiationNeeded()
}

// GetStats collects stats for selector (nil, *Sender or *Receiver).
func (p *PeerConnection) GetStats(selector any, done func(Report)) {
	p.do(func() {
		r := p.collectStats(selector)
		p.env.post(func() { done(r) })
	}, func() { done(Report{}) })
}

// Snapshot returns the current states and descriptions.
func (p *PeerConnection) Snapshot() State {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := State{
		Signaling: p.signaling, ICEConnection: p.iceConn, ICEGathering: p.iceGather, Connection: p.connState,
		CurrentLocal: p.curLocal.public(), PendingLocal: p.pendLocal.public(),
		CurrentRemote: p.curRemote.public(), PendingRemote: p.pendRemote.public(),
	}
	if r := p.remoteDesc(); r != nil {
		t := false
		for _, m := range r.s.Media {
			for _, o := range r.s.TransportOf(m).Options {
				if o == "trickle" {
					t = true
				}
			}
		}
		st.CanTrickle = &t
	}
	if p.dataMid != "" {
		st.SCTPMaxMessage = min(p.remoteMaxMsg, p.limits.MaxMessageSize)
		if p.remoteMaxMsg == 0 {
			st.SCTPMaxMessage = p.limits.MaxMessageSize
		}
	}
	return st
}

// SetObserver installs the event observer.
func (p *PeerConnection) SetObserver(o Observer) {
	p.mu.Lock()
	p.observer = o
	p.mu.Unlock()
}

// Close closes the connection: transports, channels, tracks; joins the
// transport loop with a deadline. Idempotent. No event fires afterwards.
func (p *PeerConnection) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.signaling, p.iceConn, p.connState = "closed", "closed", "closed"
	ts := append([]*Transceiver(nil), p.transceivers...)
	dcs := append([]*DataChannel(nil), p.dataChannels...)
	p.mu.Unlock()
	for _, t := range ts {
		t.markStopped()
	}
	for _, d := range dcs {
		d.closeLocal()
	}
	p.loop.close(func() {
		if p.tc != nil {
			p.tc.close()
			p.mu.Lock() // page-thread readers (SetParameters) read tc under mu
			p.tc = nil
			p.mu.Unlock()
		}
	}, 5*time.Second)
	p.env.Budget.Release(rtc.ResPeerConnections, 1)
}

// remoteDesc / localDesc return pending ?? current (mu held).
func (p *PeerConnection) remoteDesc() *desc {
	if p.pendRemote != nil {
		return p.pendRemote
	}
	return p.curRemote
}

func (p *PeerConnection) localDesc() *desc {
	if p.pendLocal != nil {
		return p.pendLocal
	}
	return p.curLocal
}

// AddTransceiver adds a transceiver (synchronous bookkeeping only).
func (p *PeerConnection) AddTransceiver(kind mstream.Kind, t *mstream.Track, init TransceiverInit) (*Transceiver, error) {
	if kind != mstream.Audio && kind != mstream.Video {
		return nil, newErr("TypeError", "The provided value is not a valid enum value of type MediaStreamTrackKind.")
	}
	dir := orDefault(init.Direction, "sendrecv")
	switch dir {
	case "sendrecv", "sendonly", "recvonly", "inactive":
	default:
		return nil, newErr("TypeError", "The provided value '"+dir+"' is not a valid enum value of type RTCRtpTransceiverDirection.")
	}
	encs, err := p.validateEncodings(kind, init.SendEncodings)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	if len(p.transceivers) >= p.limits.MaxMediaSections {
		p.mu.Unlock()
		return nil, &Error{Name: "OperationError", Message: "Too many transceivers", Err: rtc.ErrBudget}
	}
	tr := p.newTransceiver(kind, dir, false)
	tr.sender.encodings = encs
	tr.sender.streams = append([]string(nil), init.Streams...)
	if t != nil {
		tr.sender.track = t
	}
	p.mu.Unlock()
	p.updateNegotiationNeeded()
	return tr, nil
}

func (p *PeerConnection) validateEncodings(kind mstream.Kind, encs []Encoding) ([]Encoding, error) {
	if len(encs) == 0 {
		return []Encoding{{Active: true}}, nil
	}
	if kind == mstream.Audio {
		encs = encs[:1]
	}
	if len(encs) > p.limits.MaxSimulcastLayers {
		encs = encs[:p.limits.MaxSimulcastLayers] // Chromium drops the extra layers
	}
	seen := map[string]bool{}
	out := make([]Encoding, len(encs))
	for i, e := range encs {
		if len(encs) > 1 {
			if e.RID == "" {
				return nil, newErr("TypeError", "Invalid sendEncodings: rid must be set when there is more than one encoding.")
			}
			if !sdp.ValidRID(e.RID) || len(e.RID) > 16 {
				return nil, newErr("TypeError", "Invalid sendEncodings: invalid rid.")
			}
			if seen[e.RID] {
				return nil, newErr("TypeError", "Invalid sendEncodings: duplicate rid.")
			}
			seen[e.RID] = true
		}
		if e.ScaleResolutionDownBy != 0 && e.ScaleResolutionDownBy < 1 {
			return nil, newErr("RangeError", "scaleResolutionDownBy must be >= 1.0")
		}
		if e.MaxBitrate < 0 || e.MaxFramerate < 0 {
			return nil, newErr("RangeError", "negative maxBitrate or maxFramerate")
		}
		out[i] = e
	}
	return out, nil
}

// AddTrack adds a track, reusing a free transceiver when possible.
func (p *PeerConnection) AddTrack(t *mstream.Track, streams ...string) (*Sender, error) {
	if t == nil {
		return nil, newErr("TypeError", "track is null")
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	for _, tr := range p.transceivers {
		if tr.sender.track == t && !tr.stopped {
			p.mu.Unlock()
			return nil, newErr("InvalidAccessError", "A sender already exists for the track.")
		}
	}
	// Reuse a transceiver that never sent (JSEP 5.1.1 / addTrack step 7).
	var tr *Transceiver
	for _, x := range p.transceivers {
		if x.kind == t.Kind() && x.sender.track == nil && !x.sender.everUsed && !x.stopping && !x.stopped {
			tr = x
			break
		}
	}
	if tr != nil {
		tr.sender.track = t
		tr.sender.everUsed = true
		tr.sender.streams = append([]string(nil), streams...)
		switch tr.direction {
		case "recvonly":
			tr.direction = "sendrecv"
		case "inactive":
			tr.direction = "sendonly"
		}
	} else {
		if len(p.transceivers) >= p.limits.MaxMediaSections {
			p.mu.Unlock()
			return nil, &Error{Name: "OperationError", Message: "Too many transceivers", Err: rtc.ErrBudget}
		}
		tr = p.newTransceiver(t.Kind(), "sendrecv", true)
		tr.sender.track = t
		tr.sender.everUsed = true
		tr.sender.streams = append([]string(nil), streams...)
		tr.sender.encodings = []Encoding{{Active: true}}
	}
	s := tr.sender
	p.mu.Unlock()
	p.updateNegotiationNeeded()
	return s, nil
}

// RemoveTrack stops sending a track.
func (p *PeerConnection) RemoveTrack(s *Sender) error {
	if s == nil {
		return newErr("TypeError", "sender is null")
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	if s.t == nil || s.t.pc != p {
		p.mu.Unlock()
		return newErr("InvalidAccessError", "The sender was not created by this peer connection.")
	}
	tr := s.t
	if tr.stopped || s.track == nil {
		p.mu.Unlock()
		return nil
	}
	s.track = nil
	switch tr.direction {
	case "sendrecv":
		tr.direction = "recvonly"
	case "sendonly":
		tr.direction = "inactive"
	}
	p.mu.Unlock()
	p.updateNegotiationNeeded()
	return nil
}

// CreateDataChannel creates a data channel.
func (p *PeerConnection) CreateDataChannel(init datachannel.Init) (*DataChannel, error) {
	if len(init.Label) > 65535 || len(init.Protocol) > 65535 {
		return nil, newErr("TypeError", "RTCDataChannel label or protocol too long")
	}
	if init.MaxRetransmits != nil && init.MaxPacketLifeTime != nil {
		return nil, newErr("TypeError", "RTCDataChannelInit can not have both maxRetransmits and maxPacketLifeTime")
	}
	if init.Negotiated && init.ID == nil {
		return nil, newErr("TypeError", "RTCDataChannelInit.negotiated is true but id is not set")
	}
	if init.ID != nil && *init.ID > 65534 {
		return nil, newErr("TypeError", "RTCDataChannelInit.id is out of range")
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errState("The RTCPeerConnection's signalingState is 'closed'.")
	}
	p.pruneClosedDataChannelsLocked()
	open := len(p.dataChannels)
	for _, d := range p.dataChannels {
		if init.ID != nil && d.ID() == int(*init.ID) && d.ReadyState() != "closed" {
			p.mu.Unlock()
			return nil, newErr("OperationError", "RTCDataChannel creation failed: id in use")
		}
	}
	if open >= p.limits.MaxDataChannels || !p.budget.Charge(rtc.ResDataChannels, 1) {
		p.mu.Unlock()
		return nil, &Error{Name: "OperationError", Message: "RTCDataChannel creation failed: too many channels", Err: rtc.ErrBudget}
	}
	d := newDataChannel(p, init, true)
	d.budgetCharged = true
	p.dataChannels = append(p.dataChannels, d)
	first := !p.wantData
	p.wantData = true
	tc := p.tc
	p.mu.Unlock()
	if first {
		p.updateNegotiationNeeded()
	}
	if tc != nil {
		p.do(func() { tc.openChannel(d) }, nil)
	}
	return d, nil
}

// syncTransport updates ICE after a description was applied (loop, mu
// not held).
func (p *PeerConnection) syncTransport() {
	p.mu.Lock()
	tc := p.tc
	p.mu.Unlock()
	if tc != nil && tc.sec != nil {
		tc.sec.syncICE()
	}
}

// afterOperation runs on the loop after a description was applied.
func (p *PeerConnection) afterOperation() { p.updateNegotiationNeeded() }

// updateNegotiationNeeded implements "update the negotiation-needed flag"
// (coalesced: one event per stable period).
func (p *PeerConnection) updateNegotiationNeeded() {
	p.mu.Lock()
	if p.closed || p.signaling != "stable" {
		p.mu.Unlock()
		return
	}
	need := p.checkNegotiationNeeded()
	if !need {
		p.negotiationNeeded = false
		p.mu.Unlock()
		return
	}
	if p.negotiationNeeded || p.nnPosted {
		p.mu.Unlock()
		return
	}
	p.nnPosted = true
	p.mu.Unlock()
	p.env.post(func() {
		p.mu.Lock()
		p.nnPosted = false
		if p.closed || p.signaling != "stable" || !p.checkNegotiationNeeded() {
			p.mu.Unlock()
			return
		}
		p.negotiationNeeded = true
		o := p.observer
		p.mu.Unlock()
		if o != nil {
			o.OnNegotiationNeeded()
		}
	})
}

// checkNegotiationNeeded is the spec's "check if negotiation is needed"
// (mu held).
func (p *PeerConnection) checkNegotiationNeeded() bool {
	if p.restartPending && p.curLocal != nil {
		return true
	}
	local := p.curLocal
	if p.wantData && p.dataMid == "" {
		return true
	}
	var localByMid map[string]*sdp.Media
	var remoteDirByMid map[string]string
	if len(p.transceivers) > 8 && local != nil {
		localByMid = make(map[string]*sdp.Media, len(local.s.Media))
		for _, m := range local.s.Media {
			if mid := m.Mid(); mid != "" {
				localByMid[mid] = m
			}
		}
		if p.curRemote != nil {
			remoteDirByMid = make(map[string]string, len(p.curRemote.s.Media))
			for _, m := range p.curRemote.s.Media {
				if mid := m.Mid(); mid != "" {
					remoteDirByMid[mid] = m.Direction()
				}
			}
		}
	}
	for _, t := range p.transceivers {
		if t.stopped {
			continue
		}
		if t.stopping {
			return true
		}
		if t.mid == "" {
			return true
		}
		if local == nil {
			return true
		}
		var m *sdp.Media
		if localByMid != nil {
			m = localByMid[t.mid]
		} else {
			m = local.s.MediaByMid(t.mid)
		}
		if m == nil {
			return true
		}
		ldir := m.Direction()
		if local.typ == "offer" {
			if ldir != t.direction {
				return true
			}
		} else {
			rdir := ""
			if remoteDirByMid != nil {
				rdir = remoteDirByMid[t.mid]
			} else {
				rdir = p.remoteDirectionOf(t.mid)
			}
			if ldir != intersectDirection(t.direction, reverseDirection(rdir)) {
				return true
			}
		}
		// msid change while sending.
		if (t.direction == "sendrecv" || t.direction == "sendonly") && !sameStreams(m.Msids(), t.sender) {
			return true
		}
	}
	return false
}

// pruneClosedDataChannelsLocked removes closed channels from p.dataChannels so
// creating/closing channels in a loop cannot grow memory or stats unboundedly.
func (p *PeerConnection) pruneClosedDataChannelsLocked() {
	keep := p.dataChannels[:0]
	for _, d := range p.dataChannels {
		if d.ReadyState() == "closed" {
			continue
		}
		keep = append(keep, d)
	}
	clear(p.dataChannels[len(keep):])
	p.dataChannels = keep
}

// onDataChannelClosed updates lifetime counters and prunes d from p.dataChannels.
func (p *PeerConnection) onDataChannelClosed(d *DataChannel, wasOpened bool) {
	p.mu.Lock()
	if wasOpened {
		p.dcOpened++
	}
	p.dcClosed++
	for i, x := range p.dataChannels {
		if x == d {
			copy(p.dataChannels[i:], p.dataChannels[i+1:])
			p.dataChannels[len(p.dataChannels)-1] = nil
			p.dataChannels = p.dataChannels[:len(p.dataChannels)-1]
			break
		}
	}
	p.mu.Unlock()
}

func (p *PeerConnection) remoteDirectionOf(mid string) string {
	if p.curRemote == nil {
		return "inactive"
	}
	if m := p.curRemote.s.MediaByMid(mid); m != nil {
		return m.Direction()
	}
	return "inactive"
}

func sameStreams(ms []sdp.Msid, s *Sender) bool {
	want := map[string]bool{}
	for _, id := range s.streams {
		if id != "" && id != "-" {
			want[id] = true
		}
	}
	have := map[string]bool{}
	for _, m := range ms {
		if m.Stream != "" && m.Stream != "-" {
			have[m.Stream] = true
		}
	}
	if len(have) != len(want) {
		return false
	}
	for id := range want {
		if !have[id] {
			return false
		}
	}
	return true
}

// reverseDirection swaps send and receive.
func reverseDirection(d string) string {
	switch d {
	case "sendonly":
		return "recvonly"
	case "recvonly":
		return "sendonly"
	}
	return d
}

// intersectDirection is the answer direction for our preferred direction
// a and the direction b we may use given the offer.
func intersectDirection(a, b string) string {
	send := hasSend(a) && hasSend(b)
	recv := hasRecv(a) && hasRecv(b)
	return directionOf(send, recv)
}

func hasSend(d string) bool { return d == "sendrecv" || d == "sendonly" }
func hasRecv(d string) bool { return d == "sendrecv" || d == "recvonly" }

func directionOf(send, recv bool) string {
	switch {
	case send && recv:
		return "sendrecv"
	case send:
		return "sendonly"
	case recv:
		return "recvonly"
	}
	return "inactive"
}
