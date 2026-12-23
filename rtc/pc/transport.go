package pc

// Transport is one bundle transport as the transport loop sees it: ICE +
// DTLS + SRTP in production; rtc/pc/pctest provides a plaintext one over a
// virtual link so RTP, SCTP and codec work can be tested before ICE and
// DTLS exist.
//
// All methods are called on the transport loop. Packets passed to Write*
// are plaintext (the production transport protects RTP/RTCP with SRTP and
// wraps SCTP in DTLS); the transport copies what it keeps.
type Transport interface {
	WriteRTP(pkt []byte) error
	WriteRTCP(pkt []byte) error
	WriteSCTP(pkt []byte) error
	// SetHandler installs the receive callbacks, called on the transport
	// loop with plaintext packets valid during the call.
	SetHandler(h TransportHandler)
	State() TransportState
	Close() error
}

// TransportHandler receives what a Transport demultiplexed.
type TransportHandler struct {
	RTP, RTCP, SCTP func(pkt []byte)
	StateChange     func(s TransportState)
}

// TransportState is the combined ICE+DTLS state (RTCPeerConnectionState
// inputs).
type TransportState int

// Transport states.
const (
	TransportNew TransportState = iota
	TransportConnecting
	TransportConnected
	TransportDisconnected
	TransportFailed
	TransportClosed
)

func (s TransportState) String() string {
	switch s {
	case TransportConnecting:
		return "connecting"
	case TransportConnected:
		return "connected"
	case TransportDisconnected:
		return "disconnected"
	case TransportFailed:
		return "failed"
	case TransportClosed:
		return "closed"
	}
	return "new"
}
