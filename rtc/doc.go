// Package rtc holds the types shared by the WebRTC stack (rtc/...): the
// Clock and Net abstractions, the network Policy, resource Limits and the
// Budget that enforces them, pooled packet buffers, error sentinels and the
// user preferences (Prefs). It contains no protocol logic.
//
// Owner: LEAD-PC (videoconferencing design, seat 1). Other seats add to
// this package only through LEAD-PC (record needs in rtc/TODO.md).
//
// Layering (design b.1):
//
//   - rtc/... never imports webapi, engine, js, dom, ui or platform. It is
//     a Go library; webapi/rtc_*.go is the only JS-facing layer and engine
//     the only wiring layer.
//   - Protocol cores (stun, dtls, srtp, sctp, datachannel, rtp, rtcp, sdp,
//     cc, neteq, vjb) are sans-I/O: no sockets, no goroutines, no
//     time.Now. They take `now time.Time`, consume []byte and return bytes
//     to send plus the next deadline.
//   - Only rtc/ice (socket readers through Net), rtc/pc (transport loop,
//     encode/decode workers), rtc/audiodevice (capture and render loops)
//     and the platform capture backends own goroutines.
//   - Every byte from the network, a capture device or the page is hostile:
//     bounded by Limits, never panics, never loops without consuming input,
//     never allocates from an unchecked length.
//
// Tests use internal/rtctest/vnet (a virtual Net with a virtual Clock) and
// rtc/pc/pctest (ICE-less and DTLS-less pipes); a test that sleeps is a bug.
package rtc
