// Package pctest provides ICE-less and DTLS-less transports for tests, so
// RTP, SCTP, congestion control and codec work can run before ICE and
// DTLS exist, deterministically on the virtual clock of
// internal/rtctest/vnet:
//
//   - Pipe: two connected datagram Ends over an impaired vnet.Link (loss,
//     delay, jitter, reordering, duplication, bandwidth, MTU).
//   - Run: drives two sans-I/O endpoints (HandlePacket/Poll, the shape of
//     sctp.Association; Funcs adapts others such as dtls.Conn) over a
//     Pipe until a condition holds or a virtual-time limit passes.
//   - Transport: a plaintext pc.Transport over a Pipe (RTP, RTCP and SCTP
//     tagged and demultiplexed), for pc.Env.NewTransport.
//
// Owner: LEAD-PC (videoconferencing design, seat 1). Test-only: never
// imported by non-test code of the browser.
package pctest
