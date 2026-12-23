package webapi_test

// A scripted fake of the rtc/pc core for the binding tests: a small JSEP
// state machine with a toy SDP, transceivers, data channels that connect
// in-process between two fake peers of one hub, track events, stats and
// DTMF. It is deliberately simple; the real JSEP is tested in rtc/pc.

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/pc"
	"browser/webapi"
)

type fakeErr struct {
	name, msg, detail string
	line              int
}

func (e *fakeErr) Error() string   { return e.msg }
func (e *fakeErr) DOMName() string { return e.name }
func (e *fakeErr) RTCErrorDetail() (string, int) {
	return e.detail, e.line
}

// fakeHub connects the fake peers of one test.
type fakeHub struct {
	mu    sync.Mutex
	peers map[string]*fakePeer
	n     int
	log   []string
	// statsExtra is added to every report (for filtering tests).
	statsExtra []pc.Stats
}

func newFakeHub() *fakeHub { return &fakeHub{peers: map[string]*fakePeer{}} }

func (h *fakeHub) logf(format string, args ...any) {
	h.mu.Lock()
	h.log = append(h.log, fmt.Sprintf(format, args...))
	h.mu.Unlock()
}

func (h *fakeHub) newPeer(env *pc.Env, c pc.Configuration) (webapi.RTCPeerT, error) {
	h.mu.Lock()
	h.n++
	id := "p" + strconv.Itoa(h.n)
	p := &fakePeer{hub: h, id: id, env: env, cfg: c, sig: "stable", ice: "new", gather: "new", conn: "new"}
	h.peers[id] = p
	h.mu.Unlock()
	return p, nil
}

type fakePeer struct {
	hub    *fakeHub
	id     string
	env    *pc.Env
	cfg    pc.Configuration
	obs    webapi.RTCObserverT
	closed bool

	sig                   string
	ice, gather, conn     string
	curLocal, pendLocal   *pc.SessionDescription
	curRemote, pendRemote *pc.SessionDescription
	txs                   []*fakeTx
	chans                 []*fakeChan
	wantData, remoteData  bool
	remoteID              string
	connected             bool
	nextMid               int
	gathered              bool
	lastOfferOpts         pc.OfferOptions
	lastLocalSDP          string
	negQueued             bool
	nextChanID            int
}

func (p *fakePeer) post(fn func()) { p.env.Post(fn) }

func (p *fakePeer) negotiationNeeded() {
	if p.negQueued {
		return
	}
	p.negQueued = true
	p.post(func() {
		p.negQueued = false
		if !p.closed && p.obs != nil {
			p.obs.OnNegotiationNeeded()
		}
	})
}

func (p *fakePeer) NegotiationNeeded() bool { return true }

func (p *fakePeer) makeSDP(typ string) string {
	var b strings.Builder
	b.WriteString("v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n")
	b.WriteString("a=x-fake-peer:" + p.id + "\r\n")
	if typ == "offer" {
		for _, t := range p.txs {
			if t.mid == "" {
				t.mid = strconv.Itoa(p.nextMid)
				p.nextMid++
			}
		}
	}
	for _, t := range p.txs {
		if t.mid == "" {
			continue
		}
		kind := t.kind.String()
		fmt.Fprintf(&b, "m=%s 9 UDP/TLS/RTP/SAVPF 96\r\na=mid:%s\r\na=%s\r\n", kind, t.mid, t.effectiveDir())
	}
	if p.wantData || p.remoteData {
		b.WriteString("m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\na=mid:data\r\n")
	}
	if p.lastOfferOpts.OfferToReceiveAudio != nil && *p.lastOfferOpts.OfferToReceiveAudio > 0 && typ == "offer" {
		b.WriteString("a=x-offer-to-receive-audio\r\n")
	}
	return b.String()
}

func (p *fakePeer) CreateOffer(o pc.OfferOptions, done func(string, error)) {
	p.lastOfferOpts = o
	p.hub.logf("%s createOffer", p.id)
	sdp := p.makeSDP("offer")
	p.post(func() { done(sdp, nil) })
}

func (p *fakePeer) CreateAnswer(done func(string, error)) {
	p.hub.logf("%s createAnswer", p.id)
	sdp := p.makeSDP("answer")
	p.post(func() { done(sdp, nil) })
}

func (p *fakePeer) SetLocalDescription(typ, sdp string, done func(error)) {
	p.hub.logf("%s SLD %s", p.id, typ)
	p.lastLocalSDP = sdp
	fail := func(e error) { p.post(func() { done(e) }) }
	if typ == "" {
		if p.sig == "have-remote-offer" {
			typ = "answer"
		} else {
			typ = "offer"
		}
	}
	if sdp == "" && typ != "rollback" {
		sdp = p.makeSDP(typ)
	}
	if typ != "rollback" && !strings.HasPrefix(sdp, "v=0") {
		fail(&fakeErr{"OperationError", "Failed to parse SessionDescription.", "sdp-syntax-error", 1})
		return
	}
	switch typ {
	case "offer":
		if p.sig != "stable" && p.sig != "have-local-offer" {
			fail(&fakeErr{name: "InvalidStateError", msg: "Called in wrong state: " + p.sig})
			return
		}
		p.pendLocal = &pc.SessionDescription{Type: typ, SDP: sdp}
		p.setSig("have-local-offer", done)
	case "answer", "pranswer":
		if p.sig != "have-remote-offer" && p.sig != "have-local-pranswer" {
			fail(&fakeErr{name: "InvalidStateError", msg: "Called in wrong state: " + p.sig})
			return
		}
		p.curLocal = &pc.SessionDescription{Type: typ, SDP: sdp}
		p.curRemote, p.pendRemote = p.pendRemote, nil
		p.negotiated()
		p.setSig("stable", done)
	case "rollback":
		if p.sig != "have-local-offer" {
			fail(&fakeErr{name: "InvalidStateError", msg: "Called in wrong state: " + p.sig})
			return
		}
		p.pendLocal = nil
		p.setSig("stable", done)
	}
	p.gatherOnce()
}

func (p *fakePeer) setSig(s string, done func(error)) {
	p.sig = s
	p.post(func() {
		if p.obs != nil && !p.closed {
			p.obs.OnSignalingStateChange(s)
		}
		done(nil)
		if s == "stable" {
			p.maybeConnect()
		}
	})
}

func (p *fakePeer) gatherOnce() {
	if p.gathered {
		return
	}
	p.gathered = true
	p.gather = "gathering"
	mid := "0"
	p.post(func() {
		if p.obs == nil || p.closed {
			return
		}
		p.obs.OnICEGatheringStateChange("gathering")
		p.obs.OnICECandidate(&pc.ICECandidateInit{Candidate: "candidate:1 1 udp 2122260223 " + p.id + "-uuid.local 5000 typ host", SDPMid: &mid}, "")
		p.gather = "complete"
		p.obs.OnICEGatheringStateChange("complete")
		p.obs.OnICECandidate(nil, "")
	})
}

func (p *fakePeer) negotiated() {
	for _, t := range p.txs {
		if t.mid != "" && !t.stopped {
			t.curDir = t.effectiveDir()
		}
		if t.stopped {
			t.curDir = "stopped"
		}
	}
}

func (p *fakePeer) SetRemoteDescription(typ, sdp string, done func(error)) {
	p.hub.logf("%s SRD %s", p.id, typ)
	fail := func(e error) { p.post(func() { done(e) }) }
	if typ != "rollback" && !strings.HasPrefix(sdp, "v=0") {
		fail(&fakeErr{"OperationError", "Failed to parse SessionDescription. " + sdp, "sdp-syntax-error", 1})
		return
	}
	type mline struct{ kind, mid, dir string }
	var ms []mline
	for _, l := range strings.Split(sdp, "\r\n") {
		switch {
		case strings.HasPrefix(l, "a=x-fake-peer:"):
			p.remoteID = strings.TrimPrefix(l, "a=x-fake-peer:")
		case strings.HasPrefix(l, "m=application"):
			p.remoteData = true
		case strings.HasPrefix(l, "m="):
			ms = append(ms, mline{kind: strings.Fields(l[2:])[0]})
		case strings.HasPrefix(l, "a=mid:") && len(ms) > 0:
			ms[len(ms)-1].mid = strings.TrimPrefix(l, "a=mid:")
		case (l == "a=sendrecv" || l == "a=sendonly" || l == "a=recvonly" || l == "a=inactive") && len(ms) > 0:
			ms[len(ms)-1].dir = l[2:]
		}
	}
	var tracks []*fakeTx
	for _, m := range ms {
		var t *fakeTx
		for _, x := range p.txs {
			if x.mid == m.mid {
				t = x
			}
		}
		if t == nil {
			// match an unassociated transceiver of the kind, else create
			for _, x := range p.txs {
				if x.mid == "" && x.kind.String() == m.kind {
					t = x
					t.mid = m.mid
					break
				}
			}
		}
		if t == nil {
			k := mstream.Audio
			if m.kind == "video" {
				k = mstream.Video
			}
			t = p.newTx(k, nil, "recvonly")
			t.mid = m.mid
		}
		if (m.dir == "sendrecv" || m.dir == "sendonly") && !t.trackFired {
			t.trackFired = true
			tracks = append(tracks, t)
		}
	}
	switch typ {
	case "offer":
		p.pendRemote = &pc.SessionDescription{Type: typ, SDP: sdp}
		p.sig = "have-remote-offer"
	case "answer", "pranswer":
		p.curRemote = &pc.SessionDescription{Type: typ, SDP: sdp}
		p.curLocal, p.pendLocal = p.pendLocal, nil
		p.negotiated()
		p.sig = "stable"
	case "rollback":
		p.pendRemote = nil
		p.sig = "stable"
	}
	s := p.sig
	p.post(func() {
		if p.obs != nil && !p.closed {
			p.obs.OnSignalingStateChange(s)
			for _, t := range tracks {
				st := mstream.NewStreamWithID("remote-stream-"+p.id, t.receiver.track)
				p.obs.OnTrack(t.receiver, t, []*mstream.Stream{st})
			}
		}
		done(nil)
		if s == "stable" {
			p.maybeConnect()
		}
	})
}

func (p *fakePeer) maybeConnect() {
	if p.connected || p.closed || p.sig != "stable" || p.curLocal == nil || p.curRemote == nil {
		return
	}
	p.hub.mu.Lock()
	r := p.hub.peers[p.remoteID]
	p.hub.mu.Unlock()
	if r == nil || r.sig != "stable" || r.curLocal == nil || r.curRemote == nil {
		return
	}
	for _, x := range []*fakePeer{p, r} {
		x := x
		x.connected = true
		x.ice, x.conn = "connected", "connected"
		x.post(func() {
			if x.obs == nil || x.closed {
				return
			}
			x.obs.OnICEConnectionStateChange("checking")
			x.obs.OnConnectionStateChange("connecting")
			x.obs.OnICEConnectionStateChange("connected")
			x.obs.OnConnectionStateChange("connected")
		})
	}
	p.pairChannels(r)
	r.pairChannels(p)
}

// pairChannels creates the remote ends of p's unpaired channels on r.
func (p *fakePeer) pairChannels(r *fakePeer) {
	if !p.connected || !r.connected {
		return
	}
	for _, c := range p.chans {
		if c.other != nil || c.state == "closed" {
			continue
		}
		var o *fakeChan
		if c.init.Negotiated {
			for _, x := range r.chans {
				if x.init.Negotiated && x.other == nil && x.init.ID != nil && c.init.ID != nil && *x.init.ID == *c.init.ID {
					o = x
				}
			}
			if o == nil {
				continue
			}
		} else {
			o = &fakeChan{peer: r, init: c.init, state: "open", id: c.id, remote: true}
			r.chans = append(r.chans, o)
		}
		c.other, o.other = c, o
		o.other = c
		c.other = o
		c.state, o.state = "open", "open"
		cc, oo := c, o
		p.post(func() {
			if cc.obs != nil {
				cc.obs.OnOpen()
			}
		})
		if oo.remote {
			r.post(func() {
				if r.obs != nil && !r.closed {
					r.obs.OnDataChannel(oo)
				}
			})
		} else {
			r.post(func() {
				if oo.obs != nil {
					oo.obs.OnOpen()
				}
			})
		}
	}
}

func (p *fakePeer) AddICECandidate(c pc.ICECandidateInit, done func(error)) {
	p.hub.logf("%s addIceCandidate %q", p.id, c.Candidate)
	p.post(func() { done(nil) })
}

func (p *fakePeer) newTx(kind mstream.Kind, track *mstream.Track, dir string) *fakeTx {
	t := &fakeTx{peer: p, kind: kind, dir: dir}
	t.sender = &fakeSender{tx: t, track: track}
	t.receiver = &fakeReceiver{tx: t, track: mstream.NewTrack(&stubSource{kind: kind, remote: true})}
	p.txs = append(p.txs, t)
	return t
}

func (p *fakePeer) AddTransceiver(kind mstream.Kind, track *mstream.Track, init pc.TransceiverInit) (webapi.RTCTransceiverT, error) {
	t := p.newTx(kind, track, init.Direction)
	t.sender.params.Encodings = init.SendEncodings
	t.sender.streams = init.Streams
	p.negotiationNeeded()
	return t, nil
}

func (p *fakePeer) AddTrack(track *mstream.Track, streams ...string) (webapi.RTCSenderT, error) {
	for _, t := range p.txs {
		if t.kind == track.Kind() && t.sender.track == nil && !t.stopped && !t.usedForSend {
			t.sender.track = track
			t.usedForSend = true
			if t.dir == "recvonly" {
				t.dir = "sendrecv"
			}
			p.negotiationNeeded()
			return t.sender, nil
		}
	}
	t := p.newTx(track.Kind(), track, "sendrecv")
	t.usedForSend = true
	t.sender.streams = streams
	p.negotiationNeeded()
	return t.sender, nil
}

func (p *fakePeer) RemoveTrack(s webapi.RTCSenderT) error {
	fs, ok := s.(*fakeSender)
	if !ok || fs.tx.peer != p {
		return &fakeErr{name: "InvalidAccessError", msg: "not ours"}
	}
	if fs.track == nil {
		return nil
	}
	fs.track = nil
	if fs.tx.dir == "sendrecv" {
		fs.tx.dir = "recvonly"
	} else if fs.tx.dir == "sendonly" {
		fs.tx.dir = "inactive"
	}
	p.negotiationNeeded()
	return nil
}

func (p *fakePeer) Transceivers() []webapi.RTCTransceiverT {
	out := make([]webapi.RTCTransceiverT, len(p.txs))
	for i, t := range p.txs {
		out[i] = t
	}
	return out
}

func (p *fakePeer) CreateDataChannel(init datachannel.Init) (webapi.RTCChannelT, error) {
	c := &fakeChan{peer: p, init: init, state: "connecting", id: -1}
	if init.ID != nil {
		c.id = int(*init.ID)
	}
	p.chans = append(p.chans, c)
	if !p.wantData && !p.remoteData {
		p.wantData = true
		p.negotiationNeeded()
	}
	p.wantData = true
	if p.connected {
		p.hub.mu.Lock()
		r := p.hub.peers[p.remoteID]
		p.hub.mu.Unlock()
		if r != nil {
			p.post(func() { p.pairChannels(r) })
		}
	}
	return c, nil
}

func (p *fakePeer) SetConfiguration(c pc.Configuration) error { p.cfg = c; return nil }
func (p *fakePeer) GetConfiguration() pc.Configuration        { return p.cfg }
func (p *fakePeer) RestartICE()                               { p.negotiationNeeded() }

func (p *fakePeer) GetStats(sel any, done func(pc.Report)) {
	now := time.Date(2025, 1, 1, 0, 0, 1, 0, time.UTC)
	r := pc.Report{Stats: []pc.Stats{
		{ID: "P", Type: "peer-connection", Timestamp: now, Fields: map[string]any{"dataChannelsOpened": len(p.chans), "dataChannelsClosed": 0}},
		{ID: "T01", Type: "transport", Timestamp: now, Fields: map[string]any{
			"bytesSent": uint64(10), "iceLocalUsernameFragment": "ufrag", "icePassword": "secret", "dtlsState": "connected",
		}},
		{ID: "X", Type: "bogus-type", Timestamp: now, Fields: map[string]any{"a": 1}},
	}}
	switch s := sel.(type) {
	case *fakeSender:
		r.Stats = append(r.Stats, pc.Stats{ID: "OT" + s.tx.mid, Type: "outbound-rtp", Timestamp: now, Fields: map[string]any{
			"kind": s.tx.kind.String(), "ssrc": uint32(1234), "qualityLimitationDurations": map[string]float64{"none": 1.5, "cpu": 0},
		}})
	case *fakeReceiver:
		r.Stats = append(r.Stats, pc.Stats{ID: "IT" + s.tx.mid, Type: "inbound-rtp", Timestamp: now, Fields: map[string]any{"kind": s.tx.kind.String(), "jitter": 0.01}})
	}
	r.Stats = append(r.Stats, p.hub.statsExtra...)
	p.post(func() { done(r) })
}

func (p *fakePeer) Snapshot() pc.State {
	s := pc.State{Signaling: p.sig, ICEConnection: p.ice, ICEGathering: p.gather, Connection: p.conn,
		CurrentLocal: p.curLocal, PendingLocal: p.pendLocal, CurrentRemote: p.curRemote, PendingRemote: p.pendRemote}
	if p.curRemote != nil || p.pendRemote != nil {
		t := true
		s.CanTrickle = &t
	}
	if p.remoteData {
		s.SCTPMaxMessage = 262144
	}
	if p.closed {
		s.Signaling, s.ICEConnection, s.Connection = "closed", "closed", "closed"
	}
	return s
}

func (p *fakePeer) SetObserver(o webapi.RTCObserverT) { p.obs = o }

func (p *fakePeer) Close() {
	p.hub.logf("%s close", p.id)
	p.closed = true
	for _, c := range p.chans {
		c.state = "closed"
		if o := c.other; o != nil && o.state != "closed" {
			o.state = "closed"
			o.peer.post(func() {
				if o.obs != nil {
					o.obs.OnClosing()
					o.obs.OnClose()
				}
			})
		}
	}
}

type fakeTx struct {
	peer        *fakePeer
	kind        mstream.Kind
	mid         string
	dir, curDir string
	stopped     bool
	trackFired  bool
	usedForSend bool
	prefs       []pc.CodecCapability
	sender      *fakeSender
	receiver    *fakeReceiver
}

func (t *fakeTx) effectiveDir() string {
	if t.stopped {
		return "inactive"
	}
	return t.dir
}
func (t *fakeTx) Mid() string        { return t.mid }
func (t *fakeTx) Kind() mstream.Kind { return t.kind }
func (t *fakeTx) Direction() string  { return t.dir }
func (t *fakeTx) SetDirection(d string) error {
	if t.dir != d {
		t.dir = d
		t.peer.negotiationNeeded()
	}
	return nil
}
func (t *fakeTx) CurrentDirection() string { return t.curDir }
func (t *fakeTx) Stop() error {
	t.stopped = true
	t.peer.negotiationNeeded()
	return nil
}
func (t *fakeTx) Stopped() bool                 { return t.stopped && t.curDir == "stopped" }
func (t *fakeTx) Sender() webapi.RTCSenderT     { return t.sender }
func (t *fakeTx) Receiver() webapi.RTCReceiverT { return t.receiver }
func (t *fakeTx) SetCodecPreferences(c []pc.CodecCapability) error {
	t.prefs = c
	return nil
}

type fakeSender struct {
	tx      *fakeTx
	track   *mstream.Track
	params  pc.SendParameters
	streams []string
	tones   []string
}

func (s *fakeSender) Track() *mstream.Track { return s.track }
func (s *fakeSender) ReplaceTrack(t *mstream.Track, done func(error)) {
	s.tx.peer.hub.logf("%s replaceTrack", s.tx.peer.id)
	s.track = t
	s.tx.peer.post(func() { done(nil) })
}
func (s *fakeSender) Parameters() pc.SendParameters {
	p := s.params
	p.Encodings = append([]pc.Encoding(nil), s.params.Encodings...)
	p.RTCPCName = "fakecname"
	if s.tx.curDir != "" {
		p.Codecs = []pc.CodecParameters{{PayloadType: 96, MimeType: s.tx.kind.String() + "/fake", ClockRate: 90000}}
	}
	return p
}
func (s *fakeSender) SetParameters(sp pc.SendParameters, done func(error)) {
	s.params.Encodings = sp.Encodings
	s.params.DegradationPreference = sp.DegradationPreference
	s.tx.peer.post(func() { done(nil) })
}
func (s *fakeSender) SetStreams(ids ...string) error { s.streams = ids; return nil }
func (s *fakeSender) CanInsertDTMF() bool {
	return s.tx.kind == mstream.Audio && (s.tx.curDir == "sendrecv" || s.tx.curDir == "sendonly")
}
func (s *fakeSender) InsertDTMF(tone byte, d, gap time.Duration) error {
	s.tones = append(s.tones, fmt.Sprintf("%c/%d/%d", tone, d.Milliseconds(), gap.Milliseconds()))
	return nil
}

type fakeReceiver struct {
	tx    *fakeTx
	track *mstream.Track
	jb    time.Duration
}

func (r *fakeReceiver) Track() *mstream.Track                 { return r.track }
func (r *fakeReceiver) SetJitterBufferTarget(d time.Duration) { r.jb = d }

type fakeChan struct {
	peer      *fakePeer
	init      datachannel.Init
	id        int
	state     string
	obs       pc.DataChannelObserver
	other     *fakeChan
	remote    bool
	buffered  int
	threshold int
}

func (c *fakeChan) Label() string      { return c.init.Label }
func (c *fakeChan) ID() int            { return c.id }
func (c *fakeChan) ReadyState() string { return c.state }
func (c *fakeChan) Init() datachannel.Init {
	return c.init
}
func (c *fakeChan) Send(binary bool, data []byte) error {
	if c.state != "open" || c.other == nil {
		return rtc.ErrClosed
	}
	if c.buffered+len(data) > 16<<20 {
		return fmt.Errorf("queue full: %w", rtc.ErrBudget)
	}
	c.buffered += len(data)
	o := c.other
	b := append([]byte(nil), data...)
	o.peer.post(func() {
		if o.obs != nil && o.state == "open" {
			o.obs.OnMessage(binary, b)
		}
	})
	c.peer.post(func() {
		before := c.buffered
		c.buffered -= len(b)
		if before > c.threshold && c.buffered <= c.threshold && c.obs != nil {
			c.obs.OnBufferedAmountLow()
		}
	})
	return nil
}
func (c *fakeChan) BufferedAmount() int                  { return c.buffered }
func (c *fakeChan) SetBufferedAmountLowThreshold(n int)  { c.threshold = n }
func (c *fakeChan) SetObserver(o pc.DataChannelObserver) { c.obs = o }
func (c *fakeChan) Close() {
	if c.state == "closed" {
		return
	}
	c.state = "closed"
	c.peer.post(func() {
		if c.obs != nil {
			c.obs.OnClose()
		}
	})
	if o := c.other; o != nil && o.state != "closed" {
		o.state = "closed"
		o.peer.post(func() {
			if o.obs != nil {
				o.obs.OnClosing()
				o.obs.OnClose()
			}
		})
	}
}

// stubSource is a do-nothing mstream.Source.
type stubSource struct {
	kind   mstream.Kind
	remote bool
}

func (s *stubSource) Kind() mstream.Kind                            { return s.kind }
func (s *stubSource) Label() string                                 { return "stub " + s.kind.String() }
func (s *stubSource) Remote() bool                                  { return s.remote }
func (s *stubSource) AddVideoSink(mstream.VideoSink, mstream.Wants) {}
func (s *stubSource) RemoveVideoSink(mstream.VideoSink)             {}
func (s *stubSource) AddAudioSink(mstream.AudioSink)                {}
func (s *stubSource) RemoveAudioSink(mstream.AudioSink)             {}
func (s *stubSource) Capabilities() mstream.Capabilities            { return mstream.Capabilities{} }
func (s *stubSource) Settings() mstream.Settings                    { return mstream.Settings{} }
func (s *stubSource) Apply(mstream.Constraints) error               { return nil }
func (s *stubSource) Stop()                                         {}
func (s *stubSource) OnEnded(func())                                {}
func (s *stubSource) OnMuted(func(bool))                            {}
