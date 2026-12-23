// Package srtp is SRTP and SRTCP (RFC 3711): key derivation, AES-CM with
// HMAC-SHA1-80/32, AEAD AES-128/256-GCM (RFC 7714), rollover counter
// estimation, replay windows, per-SSRC state in a bounded table. Sans-I/O.
//
// Owner: DTLS-SRTP (videoconferencing design, seat 3).
//
// Authentication and the replay check run before anything else looks at a
// packet. Limits: replay window 1024 (RTP) and 64 (RTCP), at most 1024 SSRC
// contexts with LRU eviction. Zero allocations per packet. Fuzz:
// FuzzSRTPUnprotect, FuzzSRTCPUnprotect; RFC 3711 and RFC 7714 vectors.
//
// A context for a new SSRC is created only after its first packet
// authenticated, so forged traffic cannot evict real streams. The ROC is
// estimated as in RFC 3711 appendix A; the replay windows track 48-bit
// indexes (RTP) and 31-bit SRTCP indexes per SSRC. ProtectRTP/UnprotectRTP
// and the RTCP variants work in place (dst = pkt[:0]) or into a disjoint
// buffer. Protect and unprotect sides have separate locks.
//
// Conformance: RFC 3711 B.2/B.3, RFC 7714 sections 16 and 17 vectors,
// libsrtp's AES-CM reference packet, and SRTP/SRTCP interop with Chromium
// (rtc/dtls interop test: Chromium decodes media we re-protect and
// answers our SRTCP NACKs).
package srtp
