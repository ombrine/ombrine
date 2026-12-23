// Package rtp is the RTP header and header-extension codec (one-byte and
// two-byte forms, RFC 8285), the extension registry (mid, rid,
// repaired-rid, abs-send-time, transport-wide-cc, ssrc-audio-level,
// toffset, video-orientation, playout-delay, abs-capture-time, dependency
// descriptor, video-layers-allocation), sequence and timestamp unwrapping,
// and the payload formats: Opus (RFC 7587), VP8 (RFC 7741), VP9
// (RFC 9628), H.264 (RFC 6184), AV1 (receive), RTX (RFC 4588), RED
// (RFC 2198), ulpfec/flexfec receive, telephone-event, comfort noise.
// Sans-I/O.
//
// Owner: RTP-CC (videoconferencing design, seat 5).
//
// Files: api.go (Header, ExtensionMap, Unit/PacketInfo, Payloader and
// Depacketizer), ext.go (extension URIs and value codecs, sequence and
// timestamp unwrapping), payload.go (codec registry), vp8.go, vp9.go,
// h264.go (RFC 6184 modes 0 and 1, SPS size), av1.go, red.go, rtx.go (RTX,
// telephone-event), fec.go (ULPFEC receive and a test encoder), dd.go
// (dependency descriptor), vla.go (video layers allocation), simulcast.go
// (SSRC binding by MID/RID/repaired-RID or by SDP SSRCs for munged
// simulcast).
//
// Limits: header parsing bounds CSRC count, extension length and padding
// against the datagram; at most MaxExtensions extensions are kept and
// unknown ones are skipped; Unmarshal does not allocate. Depacketizers
// bound reassembly by Limits.MaxFrameBytes (rtc.Limits.MaxFrameBytes);
// RED blocks, OBUs per packet, dependency-descriptor templates, VLA layers
// and FEC state are capped by constants. Fuzz: FuzzRTPHeader,
// FuzzDepacketize{Opus,VP8,VP9,H264,AV1}, FuzzDependencyDescriptor,
// FuzzRED, FuzzFEC, FuzzVLA, FuzzPayloaders.
package rtp
