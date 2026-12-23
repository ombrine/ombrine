// Package sdp is the RFC 8866 SDP parser and serializer (bounded), typed
// access to the WebRTC attribute set (mid, msid, ice-ufrag/pwd/options,
// fingerprint, setup, rtpmap/fmtp/rtcp-fb, extmap, ssrc/ssrc-group, rid,
// simulcast, sctp-port, max-message-size, candidate, group:BUNDLE,
// rtcp-mux, rtcp-rsize, extmap-allow-mixed), JSEP (RFC 9429) offer/answer
// construction and application helpers, and the codec capability tables.
// Sans-I/O.
//
// Owner: LEAD-PC (videoconferencing design, seat 1).
//
// Limits (rtc.Limits): 1 MiB of SDP text, 64 KiB per line, 1024
// m-sections; attribute counts per section bounded; the parser never
// panics and never allocates from an unchecked length. Fuzz:
// FuzzSDPParse, FuzzSDPRoundTrip. Golden corpus: testdata/rtc/sdp/.
//
// M0: the data model and signatures; the parser lands in M1.
package sdp
