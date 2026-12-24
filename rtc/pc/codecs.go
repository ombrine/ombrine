package pc

import (
	"strings"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/rtc/sdp"
)

// codecDesc is one entry of the RTP codec table. PT numbers follow
// Chromium's so our offers look like Chrome's to services that inspect
// them.
type codecDesc struct {
	Name      string // canonical media.Codec* name, or "rtx", "red", ...
	SDPName   string // as written in a=rtpmap
	Kind      mstream.Kind
	ClockRate int
	Channels  int
	Fmtp      string
	FB        []string
	PT        uint8
	RTXPT     uint8 // 0: no RTX
	// RTPFormat names the RTP payload format when it differs from Name
	// (test codecs travel as VP8 or Opus payloads).
	RTPFormat string
}

func (c codecDesc) rtpFormat() string {
	if c.RTPFormat != "" {
		return c.RTPFormat
	}
	return c.Name
}

var videoFB = []string{"goog-remb", "transport-cc", "ccm fir", "nack", "nack pli"}

// codecTable lists every codec we know how to negotiate, in preference
// order. Which ones are offered depends on the capability probe.
var codecTable = []codecDesc{
	{Name: media.CodecOpus, SDPName: "opus", Kind: mstream.Audio, ClockRate: 48000, Channels: 2,
		Fmtp: "minptime=10;useinbandfec=1", FB: []string{"transport-cc"}, PT: 111},
	{Name: media.CodecVP8, SDPName: "VP8", Kind: mstream.Video, ClockRate: 90000, FB: videoFB, PT: 96, RTXPT: 97},
	{Name: media.CodecH264, SDPName: "H264", Kind: mstream.Video, ClockRate: 90000, FB: videoFB, PT: 102, RTXPT: 103,
		Fmtp: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"},
	{Name: media.CodecVP9, SDPName: "VP9", Kind: mstream.Video, ClockRate: 90000, FB: videoFB, PT: 98, RTXPT: 99,
		Fmtp: "profile-id=0"},
	{Name: media.CodecAV1, SDPName: "AV1", Kind: mstream.Video, ClockRate: 90000, FB: videoFB, PT: 45, RTXPT: 46,
		Fmtp: "level-idx=5;profile=0;tier=0"},
}

// CodecProbe reports which canonical codec names can be sent (encoded) or
// received (decoded) for a kind. Env.Codecs overrides the default, which
// reads the codec registries: video encoders come only from the hardware
// and OS codec probe (media/codec/video/hw), so "no encoder for X here" is
// a normal case.
type CodecProbe func(kind mstream.Kind, send bool) []string

func defaultProbe(kind mstream.Kind, send bool) []string {
	switch kind {
	case mstream.Audio:
		if send {
			return audio.EncoderCodecs()
		}
		return audio.Codecs()
	case mstream.Video:
		if send {
			return video.EncoderCodecs()
		}
		return video.Codecs()
	}
	return nil
}

func (p *PeerConnection) probe(kind mstream.Kind, send bool) map[string]bool {
	f := p.env.Codecs
	if f == nil {
		f = defaultProbe
	}
	m := map[string]bool{}
	for _, n := range f(kind, send) {
		m[strings.ToLower(n)] = true
	}
	return m
}

// localCodecs returns the table entries usable for kind in direction dir
// (the transceiver's direction): sendonly needs an encoder, recvonly a
// decoder, sendrecv both — or, when no codec can do both, the decodable
// ones (we then receive only and the sender stays silent).
func (p *PeerConnection) localCodecs(kind mstream.Kind, dir string) []codecDesc {
	send, recv := p.probe(kind, true), p.probe(kind, false)
	pick := func(ok func(n string) bool) []codecDesc {
		var out []codecDesc
		for _, c := range codecTable {
			if c.Kind == kind && ok(c.Name) {
				out = append(out, c)
			}
		}
		return out
	}
	switch dir {
	case "sendonly":
		return pick(func(n string) bool { return send[n] })
	case "recvonly", "inactive":
		if out := pick(func(n string) bool { return recv[n] }); len(out) > 0 || dir == "recvonly" {
			return out
		}
		return pick(func(n string) bool { return send[n] })
	}
	if out := pick(func(n string) bool { return send[n] && recv[n] }); len(out) > 0 {
		return out
	}
	return pick(func(n string) bool { return recv[n] })
}

// canonicalName maps an a=rtpmap encoding name to the canonical name.
func canonicalName(sdpName string) string { return strings.ToLower(sdpName) }

// codecMatches reports whether a remote codec is the same format as a
// table entry (name, clock rate, channels, and the format parameters that
// define the bitstream).
func codecMatches(c codecDesc, r sdp.Codec) bool {
	if canonicalName(r.Name) != c.Name || r.ClockRate != c.ClockRate {
		return false
	}
	if c.Kind == mstream.Audio && c.Channels > 1 && r.Channels != c.Channels {
		return false
	}
	lp, rp := sdp.FmtpParams(c.Fmtp), sdp.FmtpParams(r.Fmtp)
	switch c.Name {
	case media.CodecH264:
		// Same profile (first two bytes of profile-level-id, constraint
		// flags masked as libwebrtc does for constrained baseline) and
		// packetization mode.
		if pm(rp["packetization-mode"]) != pm(lp["packetization-mode"]) {
			return false
		}
		return h264Profile(rp["profile-level-id"]) == h264Profile(lp["profile-level-id"])
	case media.CodecVP9:
		return orDefault(rp["profile-id"], "0") == orDefault(lp["profile-id"], "0")
	case media.CodecAV1:
		return orDefault(rp["profile"], "0") == orDefault(lp["profile"], "0")
	}
	return true
}

func pm(v string) string { return orDefault(v, "0") }

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// h264Profile classifies a profile-level-id: "cb" (constrained baseline),
// "b" (baseline), "m" (main), "h" (high), or the raw profile_idc.
func h264Profile(plid string) string {
	if len(plid) != 6 {
		plid = "42001f" // RFC 6184 default: baseline
	}
	plid = strings.ToLower(plid)
	idc, iop := plid[:2], plid[2:4]
	var iopByte byte
	for _, ch := range iop {
		iopByte <<= 4
		switch {
		case ch >= '0' && ch <= '9':
			iopByte |= byte(ch - '0')
		case ch >= 'a' && ch <= 'f':
			iopByte |= byte(ch-'a') + 10
		}
	}
	switch idc {
	case "42":
		if iopByte&0x40 != 0 {
			return "cb"
		}
		return "b"
	case "4d":
		if iopByte&0x80 != 0 {
			return "cb"
		}
		return "m"
	case "58":
		if iopByte&0xc0 == 0xc0 {
			return "cb"
		}
		return "b"
	case "64":
		return "h"
	}
	return idc
}

// Header extensions we offer, with Chromium's ids.
type extDesc struct {
	ID   int
	URI  string
	Kind mstream.Kind // 0: both
}

const (
	extAudioLevel   = "urn:ietf:params:rtp-hdrext:ssrc-audio-level"
	extAbsSendTime  = "http://www.webrtc.org/experiments/rtp-hdrext/abs-send-time"
	extTWCC         = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"
	extMid          = "urn:ietf:params:rtp-hdrext:sdes:mid"
	extTOffset      = "urn:ietf:params:rtp-hdrext:toffset"
	extOrientation  = "urn:3gpp:video-orientation"
	extPlayoutDelay = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"
	extRID          = "urn:ietf:params:rtp-hdrext:sdes:rtp-stream-id"
	extRepairedRID  = "urn:ietf:params:rtp-hdrext:sdes:repaired-rtp-stream-id"
	extDD           = "https://aomediacodec.github.io/av1-rtp-spec/#dependency-descriptor-rtp-header-extension"
)

var extTable = []extDesc{
	{1, extAudioLevel, mstream.Audio},
	{14, extTOffset, mstream.Video},
	{2, extAbsSendTime, 0},
	{13, extOrientation, mstream.Video},
	{3, extTWCC, 0},
	{5, extPlayoutDelay, mstream.Video},
	{4, extMid, 0},
	{10, extRID, mstream.Video},
	{11, extRepairedRID, mstream.Video},
	// Dependency descriptor: sent on H.264 (ddCodec, media.go). Jitsi's
	// JVB offers it and routes H.264 simulcast only by it.
	{12, extDD, mstream.Video},
}

// answerOnly lists the extensions accepted when the remote side offers
// them, but neither offered nor listed by getCapabilities: Chromium's
// "stopped by default" extensions, which it still accepts in an answer.
var answerOnly = map[string]bool{extDD: true}

// Capabilities returns what we can send or receive for a kind (from the
// codec registries; RTCRtpSender/Receiver.getCapabilities).
func Capabilities(kind mstream.Kind, send bool) RTPCapabilities {
	return capabilities(defaultProbe, kind, send)
}

// Capabilities is Capabilities for a page whose Env may narrow the
// codecs (Env.Codecs: a per-site hardware video policy, tests): what
// getCapabilities reports must match what the page's offers contain.
func (e *Env) Capabilities(kind mstream.Kind, send bool) RTPCapabilities {
	if e != nil && e.Codecs != nil {
		return capabilities(e.Codecs, kind, send)
	}
	return capabilities(defaultProbe, kind, send)
}

func capabilities(probe CodecProbe, kind mstream.Kind, send bool) RTPCapabilities {
	have := map[string]bool{}
	for _, n := range probe(kind, send) {
		have[strings.ToLower(n)] = true
	}
	var rc RTPCapabilities
	rtx := false
	for _, c := range codecTable {
		if c.Kind != kind || !have[c.Name] {
			continue
		}
		rc.Codecs = append(rc.Codecs, CodecCapability{MimeType: kind.String() + "/" + c.SDPName,
			ClockRate: c.ClockRate, Channels: c.Channels, SDPFmtpLine: c.Fmtp})
		rtx = rtx || c.RTXPT != 0
	}
	if rtx {
		rc.Codecs = append(rc.Codecs, CodecCapability{MimeType: "video/rtx", ClockRate: 90000})
	}
	for _, e := range extTable {
		if (e.Kind == 0 || e.Kind == kind) && !answerOnly[e.URI] {
			rc.HeaderExtensions = append(rc.HeaderExtensions, HeaderExtensionCapability{URI: e.URI, Direction: "sendrecv"})
		}
	}
	return rc
}
