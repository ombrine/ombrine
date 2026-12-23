package sctp

import (
	"errors"
	"io"
	"time"

	"browser/rtc"
)

// ErrWouldBlock: the stream's send buffer is over its cap.
var ErrWouldBlock = errors.New("sctp: send buffer full")

// ErrAborted is wrapped by the Err of EventClosed when the peer aborted
// the association (the cause text follows).
var ErrAborted = errors.New("sctp: association aborted by peer")

// ErrTimeout is wrapped by the Err of EventClosed when the peer stopped
// answering (handshake, retransmission or heartbeat limit reached).
var ErrTimeout = errors.New("sctp: peer not responding")

// Limits bounds an association.
type Limits struct {
	MaxMessageSize  int   // 262144: our advertised max-message-size (inbound)
	ReceiveWindow   int   // 1 MiB
	MaxReassembly   int   // 2 MiB
	MaxStreams      int   // 1024: announced as the stream counts in INIT
	MaxSendBuffered int64 // 16 MiB per stream
	// MaxTotalSendBuffered caps the unsent bytes of all streams together
	// (64 MiB by default).
	MaxTotalSendBuffered int64
}

// LimitsFrom derives the SCTP limits from the shared caps.
func LimitsFrom(l rtc.Limits) Limits {
	l = l.WithDefaults()
	return Limits{MaxMessageSize: l.MaxMessageSize, ReceiveWindow: l.SCTPReceiveWindow,
		MaxReassembly: l.MaxSCTPReassembly, MaxStreams: l.MaxDataChannels, MaxSendBuffered: l.MaxDataChannelBuffered}
}

func (l Limits) withDefaults() Limits {
	d := LimitsFrom(rtc.Limits{})
	if l.MaxMessageSize <= 0 {
		l.MaxMessageSize = d.MaxMessageSize
	}
	if l.ReceiveWindow <= 0 {
		l.ReceiveWindow = d.ReceiveWindow
	}
	if l.MaxReassembly <= 0 {
		l.MaxReassembly = d.MaxReassembly
	}
	if l.MaxReassembly < l.ReceiveWindow+64<<10 {
		// The headroom above the window is what lets the next in-order
		// chunk through when the window is full (see recv.go).
		l.MaxReassembly = l.ReceiveWindow + 64<<10
	}
	if l.MaxStreams <= 0 || l.MaxStreams > 65535 {
		if l.MaxStreams <= 0 {
			l.MaxStreams = d.MaxStreams
		} else {
			l.MaxStreams = 65535
		}
	}
	if l.MaxSendBuffered <= 0 {
		l.MaxSendBuffered = d.MaxSendBuffered
	}
	if l.MaxTotalSendBuffered <= 0 {
		l.MaxTotalSendBuffered = 64 << 20
	}
	return l
}

// Config configures an association.
type Config struct {
	LocalPort, RemotePort uint16 // a=sctp-port, 5000 by default
	// MaxMessageSize is the peer's a=max-message-size: Send refuses larger
	// messages (0: 65536, the RFC 8841 default when the attribute is
	// absent).
	MaxMessageSize int
	// MTU is the largest SCTP packet (the DTLS record payload); 1200 by
	// default.
	MTU int
	// Clock, when set, timestamps Send for maxPacketLifeTime; otherwise
	// the last `now` given to HandlePacket/Poll/Connect is used.
	Clock  rtc.Clock
	Rand   io.Reader // crypto/rand by default
	Limits Limits

	// EnableInterleaving offers I-DATA (RFC 8260); used when the peer
	// offers it too.
	EnableInterleaving bool
	// NoZeroChecksum stops offering the RFC 9653 zero checksum (it is
	// offered by default, as Chromium does, since DTLS protects the
	// packets).
	NoZeroChecksum bool

	RTOInitial, RTOMin, RTOMax time.Duration // 500 ms, 220 ms, 60 s
	// MaxRetransmissions is Association.Max.Retrans: consecutive
	// retransmission timeouts (data, heartbeat, reconfig, shutdown) before
	// the association is aborted. 0: 10; negative: unlimited (ICE consent
	// then detects dead peers).
	MaxRetransmissions int
	// MaxInitRetransmits bounds INIT and COOKIE ECHO retransmissions.
	// 0: 8; negative: unlimited.
	MaxInitRetransmits int
	// HeartbeatInterval: 0 means 30 s; negative disables heartbeats.
	HeartbeatInterval time.Duration
}

// SendOptions selects reliability per message.
type SendOptions struct {
	Unordered      bool
	MaxRetransmits int           // -1: unlimited
	Lifetime       time.Duration // 0: unlimited
}

// EventKind says which Event fields are set.
type EventKind int

// Event kinds.
const (
	EventConnected         EventKind = iota
	EventMessage                     // Stream, PPID, Data
	EventStreamsReset                // Streams (reset by the peer, incoming)
	EventBufferedAmountLow           // Stream
	EventClosed                      // Err (nil after a graceful shutdown or a local Close)
	// EventOutgoingStreamsReset: Streams whose reset requested with
	// ResetStreams completed (the peer acknowledged it).
	EventOutgoingStreamsReset
	// EventStreamError: the peer broke the protocol on Stream (a message
	// larger than our max-message-size); its incoming data is discarded
	// until the peer resets the stream. Data channels close the channel.
	EventStreamError // Stream, Err
)

// Event is something the owner must act on.
type Event struct {
	Kind    EventKind
	Stream  uint16
	PPID    uint32
	Data    []byte
	Streams []uint16
	Err     error
}

// Stats are counters for tests, getStats and debugging.
type Stats struct {
	PacketsSent, PacketsReceived   uint64
	BytesSent, BytesReceived       uint64 // user data
	MessagesSent, MessagesReceived uint64
	ChunksRetransmitted            uint64
	FastRetransmits, T3Expiries    uint64
	MessagesAbandoned              uint64
	ForwardTSNSent                 uint64
	BadPackets                     uint64 // malformed, bad checksum, bad tag or port
	DroppedChunks                  uint64 // inbound DATA dropped (window, limits)
	DuplicateTSNs                  uint64
	RestartsRefused                uint64
	Cwnd, Ssthresh, FlightSize     int
	PeerRwnd                       int
	SRTT, RTO                      time.Duration
	Interleaving, ZeroChecksum     bool
	ReassemblyBytes                int
}
