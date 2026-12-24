package webapi

// WebRTC bindings (videoconferencing design, seat 13 API-INTEROP): the
// backend seam.
//
// The JS classes in rtc_*.go talk to the peer connection core through the
// small interfaces below instead of the concrete rtc/pc types. Production
// wraps *pc.PeerConnection (pcPeer and friends, this file); tests install
// a scripted fake through rtcNewPeer so the binding semantics (operations
// chain, event order, state attributes, argument validation) are tested on
// their own, before and independently of the real transports.
//
// Every backend callback (done functions and observer methods) runs on the
// page event loop: the binding gives the backend an Env whose Post queues
// through Window.Post (closed-window check, panic guard, microtask
// checkpoint).

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/pc"
)

// rtcPeer is the Go side of one RTCPeerConnection.
type rtcPeer interface {
	CreateOffer(o pc.OfferOptions, done func(sdp string, err error))
	CreateAnswer(done func(sdp string, err error))
	SetLocalDescription(typ, sdp string, done func(err error))
	SetRemoteDescription(typ, sdp string, done func(err error))
	AddICECandidate(c pc.ICECandidateInit, done func(err error))
	AddTransceiver(kind mstream.Kind, t *mstream.Track, init pc.TransceiverInit) (rtcTransceiver, error)
	AddTrack(t *mstream.Track, streams ...string) (rtcSender, error)
	RemoveTrack(s rtcSender) error
	Transceivers() []rtcTransceiver
	CreateDataChannel(init datachannel.Init) (rtcChannel, error)
	SetConfiguration(c pc.Configuration) error
	GetConfiguration() pc.Configuration
	RestartICE()
	GetStats(selector any, done func(pc.Report))
	Snapshot() pc.State
	SetObserver(o rtcObserver)
	Close()
}

// rtcObserver receives the peer connection's events on the page loop.
type rtcObserver interface {
	OnICECandidate(c *pc.ICECandidateInit, url string)
	OnICECandidateError(address string, port int, url string, code int, text string)
	OnTrack(r rtcReceiver, t rtcTransceiver, streams []*mstream.Stream)
	OnDataChannel(d rtcChannel)
	OnSignalingStateChange(state string)
	OnICEConnectionStateChange(state string)
	OnICEGatheringStateChange(state string)
	OnConnectionStateChange(state string)
	OnNegotiationNeeded()
}

// rtcTransceiver is RTCRtpTransceiver's Go side. Implementations must be
// comparable and equal for the same underlying transceiver (the binding
// keys its wrapper caches by them).
type rtcTransceiver interface {
	Mid() string
	Kind() mstream.Kind
	Direction() string
	SetDirection(d string) error
	CurrentDirection() string
	Stop() error
	Sender() rtcSender
	Receiver() rtcReceiver
	SetCodecPreferences(codecs []pc.CodecCapability) error
}

// rtcSender is RTCRtpSender's Go side (comparable, see rtcTransceiver).
type rtcSender interface {
	Track() *mstream.Track
	ReplaceTrack(t *mstream.Track, done func(error))
	Parameters() pc.SendParameters
	SetParameters(sp pc.SendParameters, done func(error))
	SetStreams(ids ...string) error
}

// rtcReceiver is RTCRtpReceiver's Go side (comparable).
type rtcReceiver interface {
	Track() *mstream.Track
	SetJitterBufferTarget(d time.Duration)
}

// rtcChannel is RTCDataChannel's Go side (comparable).
type rtcChannel interface {
	Label() string
	ID() int
	ReadyState() string
	Send(binary bool, data []byte) error
	BufferedAmount() int
	SetBufferedAmountLowThreshold(n int)
	SetObserver(o pc.DataChannelObserver)
	Close()
}

// Optional backend capabilities, checked by type assertion so the core can
// add them without a lockstep change here (requested in rtc/TODO.md).
type (
	// rtcNegotiationChecker answers "is negotiation needed" when a
	// negotiationneeded event was held back by a busy operations chain or
	// a non-stable signaling state (JSEP "update the negotiation-needed
	// flag").
	rtcNegotiationChecker interface{ NegotiationNeeded() bool }
	// rtcChannelIniter reports the parameters of a remotely opened data
	// channel (DCEP OPEN: ordered, reliability, protocol, negotiated).
	rtcChannelIniter interface{ Init() datachannel.Init }
	// rtcStoppedReporter reports a transceiver stopped by negotiation.
	rtcStoppedReporter interface{ Stopped() bool }
	// rtcDTMFInserter sends RFC 4733 telephone events on a sender.
	rtcDTMFInserter interface {
		CanInsertDTMF() bool
		InsertDTMF(tone byte, duration, gap time.Duration) error
	}
	// rtcReceiveParameterser is RTCRtpReceiver.getParameters.
	rtcReceiveParameterser interface {
		Parameters() pc.SendParameters
	}
)

// rtcErrorInfo is implemented by core errors that carry their WebIDL
// exception name and RTCError details. Errors without it are mapped from
// the rtc sentinels (rtcErrName).
type rtcErrorInfo interface {
	error
	// DOMName is the DOMException name: InvalidStateError,
	// InvalidAccessError, InvalidModificationError, OperationError,
	// NotSupportedError, TypeError, RangeError, ...
	DOMName() string
}

// rtcSCTPCauser is implemented by the errors of an SCTP abort
// (RTCError.sctpCauseCode; 12 = user-initiated abort).
type rtcSCTPCauser interface{ SCTPCauseCode() int }

// rtcErrorDetailer adds RTCError members (errorDetail and the SDP line
// of a syntax error).
type rtcErrorDetailer interface {
	RTCErrorDetail() (detail string, sdpLine int)
}

// rtcErrName returns the DOMException name for a core error.
func rtcErrName(err error, def string) string {
	var pe *pc.Error
	if errors.As(err, &pe) && pe.Name != "" {
		return pe.Name
	}
	var ei rtcErrorInfo
	if errors.As(err, &ei) {
		if n := ei.DOMName(); n != "" {
			return n
		}
	}
	switch {
	case errors.Is(err, rtc.ErrClosed):
		return "InvalidStateError"
	case errors.Is(err, rtc.ErrPolicy):
		return "NotAllowedError"
	case errors.Is(err, rtc.ErrBudget), errors.Is(err, rtc.ErrTooLarge):
		return "OperationError"
	case errors.Is(err, rtc.ErrCorrupt):
		return "OperationError"
	case errors.Is(err, rtc.ErrUnsupported):
		return def
	}
	return def
}

// rtcErrMessage is the human part of a core error: the package prefix
// ("pc: ") is dropped, secrets never reach it (the core does not put
// them in errors).
func rtcErrMessage(err error) string {
	s := err.Error()
	var pe *pc.Error
	if errors.As(err, &pe) {
		s = pe.Message
	}
	for _, p := range []string{"pc: ", "sdp: ", "rtc: "} {
		s = strings.TrimPrefix(s, p)
	}
	// the core may already say "Failed to execute 'op' on 'Iface': ";
	// the binding adds its own prefix
	if m := rtcExecPrefixRE.FindStringIndex(s); m != nil {
		s = s[m[1]:]
	}
	if len(s) > 512 {
		s = s[:512]
	}
	return s
}

var rtcExecPrefixRE = regexp.MustCompile(`^Failed to (?:execute|construct) '[^']*'(?: on '[^']*')?: `)

// rtcNewPeer creates the backend of a new RTCPeerConnection (tests
// replace it with a fake).
var rtcNewPeer = func(env *pc.Env, c pc.Configuration) (rtcPeer, error) {
	p, err := pc.New(env, c)
	if err != nil {
		return nil, err
	}
	return &pcPeer{p: p}, nil
}

// rtcCapabilities is RTCRtpSender/Receiver.getCapabilities' source (tests
// replace it).
var rtcCapabilities = pc.Capabilities

// rtcCapsOverridden is set while a test replaced rtcCapabilities.
var rtcCapsOverridden bool

// rtcCaps is getCapabilities for this window: the page's RTC environment
// may narrow the codecs (pc.Env.Codecs, e.g. a per-site hardware video
// policy), so the answer matches what its offers contain.
func (w *Window) rtcCaps(k mstream.Kind, send bool) pc.RTPCapabilities {
	if !rtcCapsOverridden {
		if st := w.rtcState(); st != nil && st.env != nil && st.env.Codecs != nil {
			return st.env.Capabilities(k, send)
		}
	}
	return rtcCapabilities(k, send)
}

// ---------------------------------------------------------------------------
// Production adapters over rtc/pc.

type pcPeer struct{ p *pc.PeerConnection }

func (a *pcPeer) CreateOffer(o pc.OfferOptions, done func(string, error)) { a.p.CreateOffer(o, done) }
func (a *pcPeer) CreateAnswer(done func(string, error))                   { a.p.CreateAnswer(done) }
func (a *pcPeer) SetLocalDescription(typ, sdp string, done func(error)) {
	a.p.SetLocalDescription(typ, sdp, done)
}
func (a *pcPeer) SetRemoteDescription(typ, sdp string, done func(error)) {
	a.p.SetRemoteDescription(typ, sdp, done)
}
func (a *pcPeer) AddICECandidate(c pc.ICECandidateInit, done func(error)) {
	a.p.AddICECandidate(c, done)
}
func (a *pcPeer) AddTransceiver(kind mstream.Kind, t *mstream.Track, init pc.TransceiverInit) (rtcTransceiver, error) {
	x, err := a.p.AddTransceiver(kind, t, init)
	if err != nil || x == nil {
		return nil, rtcNilErr(err)
	}
	return pcTx{x}, nil
}
func (a *pcPeer) AddTrack(t *mstream.Track, streams ...string) (rtcSender, error) {
	s, err := a.p.AddTrack(t, streams...)
	if err != nil || s == nil {
		return nil, rtcNilErr(err)
	}
	return pcSender{s}, nil
}
func (a *pcPeer) RemoveTrack(s rtcSender) error {
	ps, ok := s.(pcSender)
	if !ok {
		return rtc.ErrClosed
	}
	return a.p.RemoveTrack(ps.s)
}
func (a *pcPeer) Transceivers() []rtcTransceiver {
	xs := a.p.Transceivers()
	out := make([]rtcTransceiver, 0, len(xs))
	for _, x := range xs {
		if x != nil {
			out = append(out, pcTx{x})
		}
	}
	return out
}
func (a *pcPeer) CreateDataChannel(init datachannel.Init) (rtcChannel, error) {
	d, err := a.p.CreateDataChannel(init)
	if err != nil || d == nil {
		return nil, rtcNilErr(err)
	}
	return pcChannel{d}, nil
}
func (a *pcPeer) SetConfiguration(c pc.Configuration) error { return a.p.SetConfiguration(c) }
func (a *pcPeer) GetConfiguration() pc.Configuration        { return a.p.GetConfiguration() }
func (a *pcPeer) RestartICE()                               { a.p.RestartICE() }
func (a *pcPeer) GetStats(selector any, done func(pc.Report)) {
	switch s := selector.(type) {
	case pcSender:
		selector = s.s
	case pcReceiver:
		selector = s.r
	}
	a.p.GetStats(selector, done)
}
func (a *pcPeer) Snapshot() pc.State { return a.p.Snapshot() }
func (a *pcPeer) SetObserver(o rtcObserver) {
	if o == nil {
		a.p.SetObserver(nil)
		return
	}
	a.p.SetObserver(pcObserver{o})
}
func (a *pcPeer) Close() { a.p.Close() }

// NegotiationNeeded forwards the optional capability when the core has
// it.
func (a *pcPeer) NegotiationNeeded() bool {
	if c, ok := any(a.p).(rtcNegotiationChecker); ok {
		return c.NegotiationNeeded()
	}
	return true
}

func rtcNilErr(err error) error {
	if err == nil {
		return rtc.ErrUnsupported
	}
	return err
}

type pcObserver struct{ o rtcObserver }

func (a pcObserver) OnICECandidate(c *pc.ICECandidateInit, url string) { a.o.OnICECandidate(c, url) }
func (a pcObserver) OnICECandidateError(address string, port int, url string, code int, text string) {
	a.o.OnICECandidateError(address, port, url, code, text)
}
func (a pcObserver) OnTrack(r *pc.Receiver, t *pc.Transceiver, streams []*mstream.Stream) {
	var rr rtcReceiver
	var tt rtcTransceiver
	if r != nil {
		rr = pcReceiver{r}
	}
	if t != nil {
		tt = pcTx{t}
	}
	a.o.OnTrack(rr, tt, streams)
}
func (a pcObserver) OnDataChannel(d *pc.DataChannel) {
	if d != nil {
		a.o.OnDataChannel(pcChannel{d})
	}
}
func (a pcObserver) OnSignalingStateChange(s string)     { a.o.OnSignalingStateChange(s) }
func (a pcObserver) OnICEConnectionStateChange(s string) { a.o.OnICEConnectionStateChange(s) }
func (a pcObserver) OnICEGatheringStateChange(s string)  { a.o.OnICEGatheringStateChange(s) }
func (a pcObserver) OnConnectionStateChange(s string)    { a.o.OnConnectionStateChange(s) }
func (a pcObserver) OnNegotiationNeeded()                { a.o.OnNegotiationNeeded() }

type pcTx struct{ t *pc.Transceiver }

func (a pcTx) Mid() string                 { return a.t.Mid() }
func (a pcTx) Kind() mstream.Kind          { return a.t.Kind() }
func (a pcTx) Direction() string           { return a.t.Direction() }
func (a pcTx) SetDirection(d string) error { return a.t.SetDirection(d) }
func (a pcTx) CurrentDirection() string    { return a.t.CurrentDirection() }
func (a pcTx) Stop() error                 { return a.t.Stop() }
func (a pcTx) Sender() rtcSender {
	if s := a.t.Sender(); s != nil {
		return pcSender{s}
	}
	return nil
}
func (a pcTx) Receiver() rtcReceiver {
	if r := a.t.Receiver(); r != nil {
		return pcReceiver{r}
	}
	return nil
}
func (a pcTx) SetCodecPreferences(c []pc.CodecCapability) error { return a.t.SetCodecPreferences(c) }
func (a pcTx) Stopped() bool {
	if s, ok := any(a.t).(rtcStoppedReporter); ok {
		return s.Stopped()
	}
	return a.t.CurrentDirection() == "stopped"
}

type pcSender struct{ s *pc.Sender }

func (a pcSender) Track() *mstream.Track                             { return a.s.Track() }
func (a pcSender) ReplaceTrack(t *mstream.Track, done func(error))   { a.s.ReplaceTrack(t, done) }
func (a pcSender) Parameters() pc.SendParameters                     { return a.s.Parameters() }
func (a pcSender) SetParameters(sp pc.SendParameters, d func(error)) { a.s.SetParameters(sp, d) }
func (a pcSender) SetStreams(ids ...string) error                    { return a.s.SetStreams(ids...) }
func (a pcSender) CanInsertDTMF() bool {
	if d, ok := any(a.s).(rtcDTMFInserter); ok {
		return d.CanInsertDTMF()
	}
	return false
}
func (a pcSender) InsertDTMF(tone byte, duration, gap time.Duration) error {
	if d, ok := any(a.s).(rtcDTMFInserter); ok {
		return d.InsertDTMF(tone, duration, gap)
	}
	return rtc.ErrUnsupported
}

// SetTransform installs an encoded transform (rtc_transform.go).
func (a pcSender) SetTransform(sink pc.FrameSink) *pc.TransformPort { return a.s.SetTransform(sink) }

type pcReceiver struct{ r *pc.Receiver }

// SetTransform installs an encoded transform (rtc_transform.go).
func (a pcReceiver) SetTransform(sink pc.FrameSink) *pc.TransformPort { return a.r.SetTransform(sink) }

func (a pcReceiver) Track() *mstream.Track                 { return a.r.Track() }
func (a pcReceiver) SetJitterBufferTarget(d time.Duration) { a.r.SetJitterBufferTarget(d) }
func (a pcReceiver) Parameters() pc.SendParameters {
	if p, ok := any(a.r).(rtcReceiveParameterser); ok {
		return p.Parameters()
	}
	return pc.SendParameters{}
}

type pcChannel struct{ d *pc.DataChannel }

func (a pcChannel) Label() string                        { return a.d.Label() }
func (a pcChannel) ID() int                              { return a.d.ID() }
func (a pcChannel) ReadyState() string                   { return a.d.ReadyState() }
func (a pcChannel) Send(binary bool, data []byte) error  { return a.d.Send(binary, data) }
func (a pcChannel) BufferedAmount() int                  { return a.d.BufferedAmount() }
func (a pcChannel) SetBufferedAmountLowThreshold(n int)  { a.d.SetBufferedAmountLowThreshold(n) }
func (a pcChannel) SetObserver(o pc.DataChannelObserver) { a.d.SetObserver(o) }
func (a pcChannel) Close()                               { a.d.Close() }
func (a pcChannel) Init() datachannel.Init {
	if i, ok := any(a.d).(rtcChannelIniter); ok {
		return i.Init()
	}
	return datachannel.Init{Label: a.d.Label(), Ordered: true}
}
