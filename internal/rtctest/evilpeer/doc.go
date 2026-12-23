// Package evilpeer is the hostile-peer suite of the videoconferencing
// design (d.2 item 5): a scripted remote peer on the virtual network
// (internal/rtctest/vnet) that completes ICE (as an ICE-lite agent) and
// DTLS honestly, then misbehaves at the SCTP, data channel, RTP, RTCP,
// DTLS or ICE layer. The tests in this package run it against a real
// rtc/pc PeerConnection (ICE, DTLS, SRTP, SCTP, data channels, media
// pipelines) and assert that memory stays under the budget, that the
// transport loop stays responsive (wall time per 10 ms virtual step) and
// that the connection closes cleanly.
//
// The peer has its own SCTP, RTP and RTCP encoders (independent of
// rtc/sctp, rtc/rtp and rtc/rtcp, so that a shared bug cannot hide an
// attack); it uses rtc/dtls and rtc/srtp for the honest part, since the
// attacks start after the handshake.
//
// Owner: SCTP (videoconferencing design, seat 4). Test-only package.
package evilpeer
