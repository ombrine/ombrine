// Package sctp is SCTP (RFC 9260) over DTLS (RFC 8261), the subset data
// channels need, modelled on dcSCTP. Sans-I/O: the owner feeds packets
// (HandlePacket), sends what Poll returns and calls Poll again at the
// returned deadline; Send, ResetStreams and the event queue are the
// application side.
//
// Owner: SCTP (videoconferencing design, seat 4).
//
// Protocol coverage:
//   - Association setup with a stateless HMAC-SHA256 state cookie,
//     simultaneous open (both sides Connect, as WebRTC does), T1 timers;
//     restarts of an established association are refused.
//   - DATA/SACK with fragmentation, ordered and unordered delivery,
//     delayed SACKs (every second packet, gaps, duplicates and the I bit
//     of RFC 7053 acknowledge at once), receive window with window
//     updates.
//   - Congestion control (RFC 9260 7.2: slow start, congestion
//     avoidance, fast retransmit/fast recovery with HTNA miss counting),
//     RTO estimation (RFC 6298 constants), T3 back-off, association
//     error counter and abort, HEARTBEAT (RTT and liveness).
//   - Partial reliability (RFC 3758 FORWARD-TSN with the RFC 7496 rtx
//     and lifetime policies); messages that expire before their first
//     transmission use no TSN.
//   - Stream reset (RFC 6525 Outgoing SSN Reset Requests in both
//     directions, deferred reset processing with "in progress"); other
//     reconfiguration requests are denied.
//   - Message interleaving (RFC 8260 I-DATA, I-FORWARD-TSN) when both
//     sides offer it (Config.EnableInterleaving): round-robin per chunk
//     across streams; a new message starts only while the messages in
//     progress fit in half the peer's window, so partial messages cannot
//     fill the receiver.
//   - Zero checksum (RFC 9653, DTLS method), offered by default.
//   - Graceful SHUTDOWN and ABORT.
//
// Limits (Limits, defaults from rtc.Limits): advertised max-message-size
// 262144 (a larger inbound message raises EventStreamError and the
// stream's data is dropped until the peer resets it), receive window
// 1 MiB, reassembly at most 2 MiB per association (each buffered fragment
// is charged 64 bytes of overhead on top of its data; only the next
// in-order TSN may use the headroom above the window, and the association
// aborts when even that cannot be stored), 1024 streams announced in
// INIT, send buffer 16 MiB per stream and 64 MiB in all (ErrWouldBlock),
// gap ranges 1024, TSNs at most 2^20 beyond the cumulative ack, SACK gap
// blocks must be ascending and disjoint, FORWARD-TSN and reset requests
// cannot reach beyond that window, at most 1024 chunks per packet, 128
// parameters per chunk, bounded control and error queues. Queued
// messages not yet taken with Events/NextEvents count against the
// receive window (back-pressure).
//
// Tests: self-interop on a virtual network (internal/rtctest/vnet) with
// loss, delay, jitter, reordering, duplication and bandwidth caps, in both
// DATA and I-DATA modes; hostile-peer tests (never-ending messages,
// floods, malformed SACK/FORWARD-TSN/RE-CONFIG, unknown chunks, a peer
// that never acknowledges); recorded Chromium packets (testdata); fuzz
// targets FuzzSCTPPacket, FuzzSCTPInit, FuzzSCTPReassembly,
// FuzzParsePacket. Chromium interop lives in rtc/datachannel
// (interop_chromium_test.go, build tag interop).
package sctp
