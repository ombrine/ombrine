// Package turnd is a STUN/TURN test server (RFC 8489, RFC 8656) for the
// WebRTC stack: it runs in-process over internal/rtctest/vnet for unit
// tests, and as a small binary (turnd/turnd) on real sockets for LAN
// tests.
//
// Owner: seat 2 (ICE), by coordinator assignment; seat 4 (SCTP) may take
// it over for the hostile-peer workload. Test-only: never linked into the
// browser. Its STUN/TURN wire code is written independently of rtc/stun
// and rtc/turn (and must not import them) so that client and server bugs
// do not cancel out.
//
// Features. Listeners: UDP (an rtc.PacketConn), TCP and TLS (any
// net.Listener; vnet's *Listener works). Binding needs no credentials and
// answers XOR-MAPPED-ADDRESS and MAPPED-ADDRESS on every listener. TURN
// uses long-term credentials (realm, static users, MD5 key; SHA-256 too
// when Config.PasswordAlgorithms enables RFC 8489 algorithm negotiation),
// 401 with REALM and NONCE, stateless nonces that expire after
// Config.NonceLifetime (438), MESSAGE-INTEGRITY or
// MESSAGE-INTEGRITY-SHA256 checked on every authenticated request and
// added to its responses, FINGERPRINT checked when present and echoed.
// Allocate (UDP relays only, 442 otherwise; EVEN-PORT; 437 on a second
// allocation for the 5-tuple, the cached response on a retransmission),
// Refresh (lifetime 0 deletes), CreatePermission (5 min), ChannelBind
// (0x4000-0x4FFF, 10 min, numbers reserved 5 more minutes), Send and Data
// indications, ChannelData (padded to 4 bytes on TCP/TLS, RFC 8656 12.5).
// Relay sockets come from a RelayNet (vnet's *Host, or SystemRelayNet)
// bound to Config.RelayIP. Time comes from Config.Clock, so vnet's
// virtual clock drives allocation, permission, channel and nonce expiry;
// expiry is lazy (on traffic, Stats, Allocations, Sweep).
//
// Limits (Config, with defaults): MaxAllocations 128 (508), UserQuota 16
// per user (486), MaxPermissions and MaxChannels 32 per allocation (508),
// MaxMessageSize 8192 bytes per datagram or frame (larger datagrams are
// dropped, larger stream frames close the connection), one fixed
// reassembly buffer of that size per connection, MaxStreamConns 128,
// StreamQueue 256 outgoing frames per connection (drop when full),
// MaxDelayed 4096 packets held by impairment delays, at most 64 parsed
// attributes per message. Readers that see repeated non-close errors stop.
// Untrusted input never panics; FuzzTURNDServer and FuzzTURNDMessage
// check it.
//
// Impairments: Config.Impair (or SetImpair) decides drop/delay for each
// relayed packet in both directions; RandomImpairment gives seeded
// loss/delay/jitter. Delays run on Config.Scheduler.
//
// Misbehaviour modes for negative client tests (Config.Misbehave or
// SetMisbehaviour, combinable): NeverRespond, Always401,
// AlwaysStaleNonce, BadIntegrity, WrongTransactionID, ShortLifetimes,
// RefusePermissions (403), RefuseChannelBind (403), TryAlternate (300 +
// ALTERNATE-SERVER), DropChannelData, TruncateResponses,
// OversizeResponses. Config.PeerFilter refuses peers with 403.
//
// Introspection: Stats (counters, gauges, error codes sent) and
// Allocations (5-tuple, relay address, user, expiry, permissions,
// channels). NewTestCA makes a runtime CA and server certificate for the
// TLS listener and for the client's trust store (vnet World.SetTLSConfig).
//
// Concurrency: one goroutine per UDP socket, per listener, per relay
// socket, and two per stream connection; all state is under one mutex.
// Close closes everything and joins the goroutines.
//
// Not implemented: RFC 6062 TCP relays (Connect), dual allocations
// (ADDITIONAL-ADDRESS-FAMILY is ignored), RESERVATION-TOKEN (508),
// USERHASH lookup, ICMP attribute, DTLS listeners.
package turnd
