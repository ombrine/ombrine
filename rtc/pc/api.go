package pc

import (
	"time"

	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/audiodevice"
	"browser/rtc/dtls"
	"browser/rtc/ice"
	"browser/rtc/mdns"
)

// Env is what the embedder (engine) provides to every peer connection of a
// page.
type Env struct {
	Net   rtc.Net
	Clock rtc.Clock
	// Policy is re-read at gathering time (a permission grant may have
	// changed it).
	Policy func() rtc.Policy
	// Post runs fn on the page event loop (Host.PostTask). Nil runs fn on
	// the calling goroutine (tests).
	Post   func(fn func())
	Audio  *audiodevice.Engine
	Budget *rtc.Budget // the page's budget level; each PC adds a level below it
	MDNS   *mdns.Conn
	Limits rtc.Limits

	// Codecs overrides the codec capability probe (nil: the codec
	// registries; video encoders exist only where the hardware/OS codec
	// probe found one).
	Codecs CodecProbe
	// NoPlatformVideo, when set and true, keeps this page's video
	// encoders and decoders off hardware/OS backends (pure-Go codecs only:
	// the per-site hardware video policy, engine/hwvpolicy.go). Nil: the
	// platform codecs are allowed. Read when a codec is created.
	NoPlatformVideo func() bool
	// NewTransport replaces ICE+DTLS+SRTP by a test transport (pctest);
	// nil in production. dtlsClient tells the transport which DTLS role
	// was negotiated (it decides SCTP stream id parity).
	NewTransport func(dtlsClient bool) (Transport, error)
	// Scheduler runs timers (nil: real time). Tests pass
	// vnet.Clock.Scheduler().
	Scheduler rtc.Scheduler
	// Inline runs the transport loop on the calling goroutine instead of
	// a goroutine of its own (deterministic tests on the virtual clock;
	// everything must then be driven from one goroutine).
	Inline bool
}

func (e *Env) post(fn func()) {
	if e != nil && e.Post != nil {
		e.Post(fn)
		return
	}
	fn()
}

func (e *Env) now() time.Time {
	if e.Clock != nil {
		return e.Clock.Now()
	}
	return rtc.SystemClock.Now()
}

// Configuration is RTCConfiguration (validated by the binding: URL
// schemes, counts).
type Configuration struct {
	ICEServers           []ice.Server
	ICETransportPolicy   string // "all", "relay"
	BundlePolicy         string // "balanced", "max-compat", "max-bundle"
	RTCPMuxPolicy        string // "require"
	ICECandidatePoolSize int
	Certificates         []*dtls.Certificate
}

// OfferOptions is RTCOfferOptions (legacy offerToReceive* included).
type OfferOptions struct {
	ICERestart          bool
	OfferToReceiveAudio *int
	OfferToReceiveVideo *int
}

// ICECandidateInit is RTCIceCandidateInit.
type ICECandidateInit struct {
	Candidate        string
	SDPMid           *string
	SDPMLineIndex    *uint16
	UsernameFragment *string
}

// Encoding is RTCRtpEncodingParameters.
type Encoding struct {
	RID                   string
	Active                bool
	MaxBitrate            int     // bps; 0 = no limit
	MaxFramerate          float64 // 0 = no limit
	ScaleResolutionDownBy float64 // 0 = 1 (or the simulcast default)
	ScalabilityMode       string
	Priority              string // very-low, low, medium, high
	NetworkPriority       string
}

// TransceiverInit is RTCRtpTransceiverInit.
type TransceiverInit struct {
	Direction     string // sendrecv (default), sendonly, recvonly, inactive
	Streams       []string
	SendEncodings []Encoding
}

// CodecParameters is RTCRtpCodecParameters.
type CodecParameters struct {
	PayloadType uint8
	MimeType    string // "video/VP8"
	ClockRate   int
	Channels    int
	SDPFmtpLine string
}

// HeaderExtensionParameters is RTCRtpHeaderExtensionParameters.
type HeaderExtensionParameters struct {
	URI       string
	ID        int
	Encrypted bool
}

// SendParameters is RTCRtpSendParameters.
type SendParameters struct {
	TransactionID         string
	Encodings             []Encoding
	Codecs                []CodecParameters
	HeaderExtensions      []HeaderExtensionParameters
	RTCPCName             string
	RTCPReducedSize       bool
	DegradationPreference string
}

// CodecCapability is RTCRtpCodecCapability.
type CodecCapability struct {
	MimeType    string
	ClockRate   int
	Channels    int
	SDPFmtpLine string
}

// HeaderExtensionCapability is RTCRtpHeaderExtensionCapability.
type HeaderExtensionCapability struct {
	URI       string
	Direction string
}

// RTPCapabilities is RTCRtpCapabilities.
type RTPCapabilities struct {
	Codecs           []CodecCapability
	HeaderExtensions []HeaderExtensionCapability
}

// SessionDescription is RTCSessionDescription.
type SessionDescription struct {
	Type string // offer, pranswer, answer, rollback
	SDP  string
}

// State is a snapshot of the states and descriptions, read on the page
// loop.
type State struct {
	Signaling      string // stable, have-local-offer, have-remote-offer, have-local-pranswer, have-remote-pranswer, closed
	ICEConnection  string // new, checking, connected, completed, disconnected, failed, closed
	ICEGathering   string // new, gathering, complete
	Connection     string // new, connecting, connected, disconnected, failed, closed
	CanTrickle     *bool
	CurrentLocal   *SessionDescription
	PendingLocal   *SessionDescription
	CurrentRemote  *SessionDescription
	PendingRemote  *SessionDescription
	SCTPMaxMessage int // RTCSctpTransport.maxMessageSize, 0 without SCTP
}

// LocalDescription is pendingLocalDescription ?? currentLocalDescription.
func (s State) LocalDescription() *SessionDescription {
	if s.PendingLocal != nil {
		return s.PendingLocal
	}
	return s.CurrentLocal
}

// RemoteDescription is pendingRemoteDescription ?? currentRemoteDescription.
func (s State) RemoteDescription() *SessionDescription {
	if s.PendingRemote != nil {
		return s.PendingRemote
	}
	return s.CurrentRemote
}

// Stats is one RTCStats dictionary: Type is the RTCStatsType
// ("inbound-rtp", ...), Fields hold the members by their IDL names.
type Stats struct {
	ID        string
	Type      string
	Timestamp time.Time
	Fields    map[string]any
}

// Report is an RTCStatsReport (at most rtc.Limits.MaxStatsObjects).
type Report struct {
	Stats []Stats
}

// Observer receives events; every call is posted to the page loop.
type Observer interface {
	OnICECandidate(c *ICECandidateInit, url string) // nil c: end of candidates
	OnICECandidateError(address string, port int, url string, code int, text string)
	OnTrack(r *Receiver, t *Transceiver, streams []*mstream.Stream)
	OnDataChannel(d *DataChannel)
	OnSignalingStateChange(state string)
	OnICEConnectionStateChange(state string)
	OnICEGatheringStateChange(state string)
	OnConnectionStateChange(state string)
	OnNegotiationNeeded()
}

// Error is a failed operation, with the DOMException name the binding
// throws (InvalidStateError, InvalidAccessError, InvalidModificationError,
// OperationError, SyntaxError, TypeError, NotSupportedError,
// InvalidCharacterError, RangeError) and Chromium-like message text.
type Error struct {
	Name    string
	Message string
	Err     error // underlying cause (errors.Is with rtc sentinels)
}

func (e *Error) Error() string { return e.Name + ": " + e.Message }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

func newErr(name, msg string) *Error { return &Error{Name: name, Message: msg} }

func errState(msg string) *Error { return newErr("InvalidStateError", msg) }
func errOp(msg string) *Error    { return newErr("OperationError", msg) }
