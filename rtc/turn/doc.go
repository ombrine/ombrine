// Package turn is the TURN client (RFC 8656): allocations over UDP, TCP
// and TLS (TLS through crypto/tls with normal certificate validation),
// long-term credentials, permissions, channel binding, refresh. It
// presents relayed transport to rtc/ice. Sans-I/O for every transport:
// Allocate, SendTo and Poll return wire bytes; rtc/ice writes them to the
// UDP socket or to the TCP/TLS connection, whose byte stream Framer splits
// back into messages.
//
// Behaviour: the first Allocate goes without credentials; a 401 supplies
// REALM and NONCE (and PASSWORD-ALGORITHMS, answered with MD5 or SHA-256);
// 438 Stale Nonce retries up to 3 times; success responses must carry a
// valid MESSAGE-INTEGRITY. Requests over UDP retransmit at 0.5, 1.5, 3.5,
// 7.5, 15.5, 31.5 s and time out at 39.5 s (RFC 8489 Rc=7, Rm=16); over
// TCP/TLS they time out at 39.5 s. The allocation is refreshed 60 s before
// expiry; permissions (CreatePermission, 300 s) and channels (ChannelBind,
// 600 s) are refreshed only while used. The first SendTo to a peer sends a
// Send indication and asks for a permission and a channel; ChannelData is
// used once the channel is confirmed (padded to 4 bytes on streams).
//
// Owner: ICE (videoconferencing design, seat 2).
//
// Limits: 8 allocations per peer connection (rtc.Budget), bounded
// permissions and channels, bounded TCP framing reassembly. Fuzz:
// FuzzTURNClient, FuzzTURNFramingTCP. The independent test server is
// internal/rtctest/turnd.
package turn
