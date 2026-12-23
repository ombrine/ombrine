// Package pc is the peer connection core that webapi binds as
// RTCPeerConnection: signaling state machine, transceivers, senders and
// receivers, the BUNDLE transport controller (one ICE+DTLS transport per
// bundle), RFC 7983 demux, RTP demux by MID/RID/SSRC/PT, send and receive
// stream objects wiring codecs to RTP, RTCP scheduling, stats, per-PC
// budget enforcement, and the real rtc.Net (netreal.go, with policy
// checks).
//
// Owner: LEAD-PC (videoconferencing design, seat 1).
//
// Threading: every PeerConnection owns one transport loop goroutine that
// holds all protocol state (ICE, DTLS, SCTP, SRTP, RTCP timers, congestion
// control, pacer). Public methods are called on the page event loop: they
// validate, enqueue a command and return; results come back through the
// done callbacks and the Observer, both run through Env.Post. Encode and
// decode run on per-track workers, never on the transport loop.
//
// Limits: rtc.Limits through Env.Limits and Env.Budget (per peer
// connection, chained to the page and process budgets). Fuzz:
// FuzzSetRemoteDescription, FuzzCandidateParse, FuzzDemux.
//
// Tests run on internal/rtctest/vnet, or with Env.NewTransport returning a
// pctest transport (no ICE, no DTLS). M0: the API (api.go) is a stub that
// fails every operation with rtc.ErrUnsupported, so bindings can start.
package pc
