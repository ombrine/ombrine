package ice

import (
	"errors"
	"net/netip"
	"time"

	"browser/rtc"
	"browser/rtc/mdns"
)

// ErrNotConnected: Send before a pair was selected.
var ErrNotConnected = errors.New("ice: not connected")

// CandidateType is host, srflx, prflx or relay.
type CandidateType int

// Candidate types.
const (
	Host CandidateType = iota
	ServerReflexive
	PeerReflexive
	Relay
)

func (t CandidateType) String() string {
	switch t {
	case ServerReflexive:
		return "srflx"
	case PeerReflexive:
		return "prflx"
	case Relay:
		return "relay"
	}
	return "host"
}

// Candidate is one ICE candidate (RFC 8839 a=candidate grammar).
type Candidate struct {
	Foundation    string
	Component     int    // 1 (RTP; rtcp-mux is mandatory)
	Protocol      string // "udp" or "tcp"
	Priority      uint32
	Addr          netip.AddrPort // invalid when Host names an mDNS name not yet resolved
	Host          string         // "<uuid>.local" for mDNS candidates
	Type          CandidateType
	RelAddr       netip.AddrPort
	TCPType       string // active, passive, so
	RelayProtocol string // udp, tcp, tls (relay candidates; for stats)
	URL           string // server URL that produced it (srflx/relay; for stats)

	// SDP extension attributes (libwebrtc's). Ufrag names the ICE
	// generation a trickled candidate belongs to; a remote candidate whose
	// Ufrag differs from the current remote ufrag is stale and dropped.
	Generation  int
	Ufrag       string
	NetworkID   int
	NetworkCost int
}

// Server is one iceServers entry (already validated by rtc/pc: scheme,
// URL count).
type Server struct {
	URLs                 []string
	Username, Credential string
}

// Config configures an Agent.
type Config struct {
	Controlling bool
	Lite        bool // never set for us
	Ufrag, Pwd  string
	Servers     []Server
	Policy      rtc.Policy
	Net         rtc.Net
	Clock       rtc.Clock
	Limits      rtc.Limits
	Budget      *rtc.Budget // per peer connection (sockets, TURN allocations, mDNS names); nil = unlimited
	MDNS        *mdns.Conn
	// Wake is called by socket readers (any goroutine) when a datagram is
	// queued; the owner then calls Poll/Receive on the transport loop.
	Wake func()
}

// GatheringState of the agent.
type GatheringState int

// Gathering states.
const (
	GatheringNew GatheringState = iota
	GatheringGathering
	GatheringComplete
)

// ConnectionState of the agent (RTCIceTransportState).
type ConnectionState int

// Connection states.
const (
	StateNew ConnectionState = iota
	StateChecking
	StateConnected
	StateCompleted
	StateDisconnected
	StateFailed
	StateClosed
)

func (s ConnectionState) String() string {
	switch s {
	case StateChecking:
		return "checking"
	case StateConnected:
		return "connected"
	case StateCompleted:
		return "completed"
	case StateDisconnected:
		return "disconnected"
	case StateFailed:
		return "failed"
	case StateClosed:
		return "closed"
	}
	return "new"
}

func (s GatheringState) String() string {
	switch s {
	case GatheringGathering:
		return "gathering"
	case GatheringComplete:
		return "complete"
	}
	return "new"
}

// EventKind says which Event field is set.
type EventKind int

// Event kinds.
const (
	EventLocalCandidate  EventKind = iota // Candidate (nil Candidate: end of candidates for this generation)
	EventGatheringState                   // Gathering
	EventConnectionState                  // Connection
	EventSelectedPair                     // Local, Remote
	EventRoleConflict                     // Controlling (the new role)
	EventWarning                          // Message: for the console (dropped candidates, policy refusals, no usable server)
)

// Event is something the transport loop must act on.
type Event struct {
	Kind          EventKind
	Candidate     *Candidate
	Gathering     GatheringState
	Connection    ConnectionState
	Local, Remote Candidate
	Controlling   bool
	Message       string
}

// Stats are the agent's counters for getStats (candidate and pair stats).
// Local candidates published as mDNS names keep the name (no address).
type Stats struct {
	Local, Remote []Candidate
	Pairs         []PairStats
	Selected      int // index into Pairs of the pair in use (selected, or best valid before nomination), -1 when none
	Controlling   bool
	// Dropped counts inbound datagrams dropped (queue full, unvalidated
	// source, malformed).
	Dropped uint64
}

// PairStats is one candidate pair.
type PairStats struct {
	Local, Remote                 Candidate
	State                         string
	Nominated                     bool
	BytesSent, BytesReceived      uint64
	PacketsSent, PacketsReceived  uint64
	RequestsSent, ResponsesRecv   uint64
	CurrentRTT                    time.Duration // latest unambiguous STUN round trip (valid when RTTMeasured)
	RTTMeasured                   bool          // a response was timed (CurrentRTT may be 0 on loopback)
	TotalRTT                      time.Duration // sum of the timed round trips
	RTTMeasurements               uint64
	LastPacketSent, LastPacketRcv time.Time
	Priority                      uint64
	RequestsReceived              uint64
	ResponsesSent                 uint64
	ConsentRequestsSent           uint64
}
