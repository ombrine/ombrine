package turnd

import (
	"maps"
	"net/netip"
	"sort"
	"time"
)

// Stats are the server counters (totals since New) and current gauges.
type Stats struct {
	// Gauges, filled by Server.Stats.
	Allocations int // live allocations
	PermsActive int // unexpired permissions over all allocations
	ChansActive int // unexpired channel bindings
	Streams     int // open TCP/TLS connections
	Delayed     int // relay packets waiting on an impairment delay
	ErrorCodes  map[int]uint64

	// Client side.
	Handled        uint64 // datagrams and stream frames processed
	Requests       uint64
	Indications    uint64
	ChannelDataIn  uint64
	Responses      uint64 // success and error responses sent
	Unanswered     uint64 // requests dropped by NeverRespond
	Ignored        uint64 // responses received from clients
	Malformed      uint64
	BadFingerprint uint64
	TooLarge       uint64 // datagrams, frames or peer packets over the size limit
	FramingErrors  uint64 // TCP/TLS connections closed for bad framing
	QueueDropped   uint64 // frames dropped on a full connection queue

	// Protocol.
	Bindings           uint64
	AuthChallenges     uint64 // 401 for requests without integrity
	AuthFailures       uint64 // bad user, realm, integrity or attributes
	StaleNonces        uint64 // 438 sent
	AllocsCreated      uint64
	AllocsDeleted      uint64 // Refresh with lifetime 0, or connection closed
	AllocsExpired      uint64
	Refreshes          uint64
	QuotaRefusals      uint64 // 486 and 508 on Allocate
	PermissionsCreated uint64 // successful CreatePermission requests
	PermissionRefusals uint64 // 508 for the permission cap
	ChannelBinds       uint64 // successful ChannelBind requests
	ChannelRefusals    uint64 // 508 for the channel cap

	// Relay path.
	RelayedToPeer    uint64
	BytesToPeer      uint64
	FromPeer         uint64 // datagrams read from relay sockets
	RelayedToClient  uint64
	BytesToClient    uint64
	DropNoAlloc      uint64 // Send/ChannelData without an allocation
	DropNoPermission uint64 // either direction, no (unexpired) permission
	DropNoChannel    uint64 // ChannelData on an unbound or expired channel
	DropChannelData  uint64 // DropChannelData misbehaviour
	ImpairDropped    uint64
	ImpairDelayed    uint64

	// Connections.
	StreamsAccepted      uint64
	StreamsRefused       uint64 // over MaxStreamConns
	TLSHandshakeFailures uint64
}

// Stats returns a snapshot of the counters (expiring what is due first).
func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	st := s.st
	now := s.cfg.Clock.Now()
	st.Allocations = len(s.allocs)
	for _, a := range s.allocs {
		for _, exp := range a.perms {
			if now.Before(exp) {
				st.PermsActive++
			}
		}
		for _, ch := range a.chans {
			if now.Before(ch.expires) {
				st.ChansActive++
			}
		}
	}
	st.Streams = len(s.streams)
	st.Delayed = len(s.timers)
	st.ErrorCodes = maps.Clone(s.errCodes)
	return st
}

// AllocationInfo describes one allocation.
type AllocationInfo struct {
	Transport   string // "udp", "tcp" or "tls"
	Client      netip.AddrPort
	Server      netip.AddrPort
	Relay       netip.AddrPort // advertised relayed address
	User        string
	Expires     time.Time
	Permissions map[netip.Addr]time.Time // unexpired, with their expiry
	Channels    map[uint16]netip.AddrPort
}

// Allocations lists the live allocations, ordered by relay address.
func (s *Server) Allocations() []AllocationInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	now := s.cfg.Clock.Now()
	out := make([]AllocationInfo, 0, len(s.allocs))
	for _, a := range s.allocs {
		ai := AllocationInfo{Transport: a.key.proto.String(), Client: a.key.client, Server: a.key.server,
			Relay: a.relayAddr, User: a.user, Expires: a.expires,
			Permissions: make(map[netip.Addr]time.Time), Channels: make(map[uint16]netip.AddrPort)}
		for p, exp := range a.perms {
			if now.Before(exp) {
				ai.Permissions[p] = exp
			}
		}
		for n, ch := range a.chans {
			if now.Before(ch.expires) {
				ai.Channels[n] = ch.peer
			}
		}
		out = append(out, ai)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Relay.Compare(out[j].Relay) < 0 })
	return out
}
