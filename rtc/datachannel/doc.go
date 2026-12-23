// Package datachannel is WebRTC data channels (RFC 8831) and DCEP
// (RFC 8832) on top of rtc/sctp: DATA_CHANNEL_OPEN/ACK, stream id parity
// by DTLS role (client even, server odd), ordered/unordered,
// maxRetransmits/maxPacketLifeTime, negotiated channels, string/binary
// PPIDs and the empty-message PPIDs (sent as one byte), bufferedAmount
// and its low-threshold event, close by resetting both stream directions.
// Sans-I/O: the owner passes association events to Manager.Handle and
// collects channel events from it and from TakeEvents.
//
// Owner: SCTP (videoconferencing design, seat 4).
//
// Behaviour: an in-band channel is open as soon as its OPEN is sent (as
// in Chromium); until the peer's ACK (or any message) arrives its
// messages are sent ordered (RFC 8832 6). A remote OPEN with the wrong id
// parity, a malformed OPEN, an unknown channel type or one over the
// channel cap is refused by resetting the stream; deprecated PPIDs 52/54
// and data on streams without a channel are dropped. A channel whose
// peer sends a message over our max-message-size is closed.
//
// Limits: 1024 open channels per peer connection (ids at or above the cap,
// or above the negotiated stream count, are refused), 16 MiB
// bufferedAmount per channel (Send fails with rtc.ErrBudget, which the
// binding maps to OperationError), messages up to the peer's
// max-message-size (rtc.ErrTooLarge: TypeError), labels and protocols at
// most 65535 bytes.
//
// Tests: two managers over associations on the virtual network (loss,
// back-pressure with 100 MiB, 1024 channels, close in both directions,
// id reuse, unreliable channels), FuzzDCEP, and Chromium interop
// (interop_chromium_test.go, build tag interop: both DTLS roles, I-DATA,
// in-band and negotiated channels, all message kinds, 100 MiB each way,
// close in both directions).
package datachannel
