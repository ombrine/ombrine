package webcodecs

import (
	"strconv"
	"strings"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// VideoCodec is a parsed WebCodecs video codec string.
type VideoCodec struct {
	Codec    string // media.CodecVP8, CodecVP9, CodecAV1, CodecH264, CodecHEVC
	Profile  int    // -1 unknown (vp8)
	Level    int    // -1 unknown
	BitDepth int    // 8, 10 or 12
	Chroma   int    // 420, 422, 444 (0 = not said: 420)
	Mono     bool
	String   string // as given
}

// Valid levels.
var (
	vp9Levels  = []int{10, 11, 20, 21, 30, 31, 40, 41, 50, 51, 52, 60, 61, 62}
	h264Levels = []int{9, 10, 11, 12, 13, 20, 21, 22, 30, 31, 32, 40, 41, 42, 50, 51, 52, 60, 61, 62}
	// H.264 profile_idc values Chromium's codec string parser knows.
	h264Profiles = []int{66, 77, 88, 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135}
)

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// after returns s[n:], or nil when s is shorter.
func after(s []string, n int) []string {
	if len(s) <= n {
		return nil
	}
	return s[n:]
}

// digits parses exactly n decimal digits.
func digits(s string, n int) (int, bool) {
	if len(s) != n {
		return 0, false
	}
	v := 0
	for i := 0; i < n; i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int(c-'0')
	}
	return v, true
}

// ParseVideoCodec parses a WebCodecs video codec string as Chromium does:
// case-sensitive, no surrounding spaces, no ambiguous forms ("vp9",
// "avc1" alone), the VP9 profile constraints on bit depth and chroma
// subsampling, known H.264 profiles and levels.
func ParseVideoCodec(s string) (VideoCodec, bool) {
	vc := VideoCodec{Profile: -1, Level: -1, BitDepth: 8, String: s}
	if s == "vp8" {
		vc.Codec = media.CodecVP8
		vc.Profile = 0
		return vc, true
	}
	parts := strings.Split(s, ".")
	switch parts[0] {
	case "vp09":
		// vp09.PP.LL.DD[.CC[.cp[.tc[.mc[.FF]]]]]
		if len(parts) < 4 || len(parts) > 9 {
			return vc, false
		}
		var ok bool
		vc.Codec = media.CodecVP9
		if vc.Profile, ok = digits(parts[1], 2); !ok || vc.Profile > 3 {
			return vc, false
		}
		if vc.Level, ok = digits(parts[2], 2); !ok || !containsInt(vp9Levels, vc.Level) {
			return vc, false
		}
		if vc.BitDepth, ok = digits(parts[3], 2); !ok || (vc.BitDepth != 8 && vc.BitDepth != 10 && vc.BitDepth != 12) {
			return vc, false
		}
		vc.Chroma = 420
		if len(parts) > 4 {
			cc, ok := digits(parts[4], 2)
			if !ok || cc > 3 {
				return vc, false
			}
			switch cc {
			case 2:
				vc.Chroma = 422
			case 3:
				vc.Chroma = 444
			}
		}
		for i, p := range after(parts, 5) {
			v, ok := digits(p, 2)
			if !ok {
				return vc, false
			}
			switch i {
			case 0: // colour primaries
				if v == 0 || v == 3 || (v > 12 && v != 22) {
					return vc, false
				}
			case 1: // transfer characteristics
				if v == 0 || v == 3 || v > 18 {
					return vc, false
				}
			case 2: // matrix coefficients
				if v == 3 || v > 14 {
					return vc, false
				}
			case 3: // video full range flag
				if v > 1 {
					return vc, false
				}
			}
		}
		// profile constraints (VP codec ISO media file format binding)
		hbd := vc.BitDepth > 8
		sub420 := vc.Chroma == 420
		switch vc.Profile {
		case 0:
			if hbd || !sub420 {
				return vc, false
			}
		case 1:
			if hbd || sub420 {
				return vc, false
			}
		case 2:
			if !hbd || !sub420 {
				return vc, false
			}
		case 3:
			if !hbd || sub420 {
				return vc, false
			}
		}
		return vc, true
	case "av01":
		// av01.P.LLT.DD[.M[.CCC[.cp[.tc[.mc[.F]]]]]]
		if len(parts) < 4 || len(parts) > 10 {
			return vc, false
		}
		vc.Codec = media.CodecAV1
		var ok bool
		if vc.Profile, ok = digits(parts[1], 1); !ok || vc.Profile > 2 {
			return vc, false
		}
		if len(parts[2]) != 3 || (parts[2][2] != 'M' && parts[2][2] != 'H') {
			return vc, false
		}
		if vc.Level, ok = digits(parts[2][:2], 2); !ok || vc.Level > 31 {
			return vc, false
		}
		if vc.BitDepth, ok = digits(parts[3], 2); !ok || (vc.BitDepth != 8 && vc.BitDepth != 10 && vc.BitDepth != 12) {
			return vc, false
		}
		if vc.BitDepth == 12 && vc.Profile != 2 {
			return vc, false
		}
		vc.Chroma = 420
		if vc.Profile == 1 {
			vc.Chroma = 444
		}
		if len(parts) > 4 {
			m, ok := digits(parts[4], 1)
			if !ok || m > 1 || (m == 1 && vc.Profile == 1) {
				return vc, false
			}
			vc.Mono = m == 1
		}
		if len(parts) > 5 {
			c := parts[5]
			if len(c) != 3 || c[0] > '1' || c[1] > '1' || c[2] > '3' || c[0] < '0' || c[1] < '0' || c[2] < '0' {
				return vc, false
			}
			switch c[:2] {
			case "11":
				vc.Chroma = 420
			case "10":
				vc.Chroma = 422
			case "00":
				vc.Chroma = 444
			default:
				return vc, false
			}
			if c[:2] != "11" && c[2] != '0' {
				return vc, false // chroma sample position is for 4:2:0 only
			}
			switch vc.Profile {
			case 0:
				if vc.Chroma != 420 {
					return vc, false
				}
			case 1:
				if vc.Chroma != 444 {
					return vc, false
				}
			case 2:
				if vc.BitDepth < 12 && vc.Chroma != 422 {
					return vc, false
				}
			}
		}
		for i, p := range after(parts, 6) {
			v, ok := digits(p, map[bool]int{true: 1, false: 2}[i == 3])
			if !ok {
				return vc, false
			}
			switch i {
			case 0:
				if v == 0 || v == 3 || (v > 12 && v != 22) {
					return vc, false
				}
			case 1:
				if v == 0 || v == 3 || v > 18 {
					return vc, false
				}
			case 2:
				if v == 3 || v > 14 {
					return vc, false
				}
			case 3:
				if v > 1 {
					return vc, false
				}
			}
		}
		return vc, true
	case "avc1", "avc3":
		if len(parts) != 2 || len(parts[1]) != 6 {
			return vc, false
		}
		v, err := strconv.ParseUint(parts[1], 16, 32)
		if err != nil {
			return vc, false
		}
		vc.Codec = media.CodecH264
		vc.Profile = int(v >> 16)
		vc.Level = int(v & 0xff)
		if !containsInt(h264Profiles, vc.Profile) || !containsInt(h264Levels, vc.Level) {
			return vc, false
		}
		switch vc.Profile {
		case 110:
			vc.BitDepth = 10
		case 122:
			vc.BitDepth, vc.Chroma = 10, 422
		case 244, 44:
			vc.BitDepth, vc.Chroma = 10, 444
		}
		return vc, true
	case "hev1", "hvc1":
		if len(parts) < 4 {
			return vc, false
		}
		cs, ok := video.ParseCodecString(s)
		if !ok {
			return vc, false
		}
		// general_profile_space? general_profile_idc
		p := parts[1]
		if len(p) > 0 && (p[0] == 'A' || p[0] == 'B' || p[0] == 'C') {
			p = p[1:]
		}
		prof, err := strconv.Atoi(p)
		if err != nil || prof < 1 || prof > 11 {
			return vc, false
		}
		if len(parts[3]) < 2 || (parts[3][0] != 'L' && parts[3][0] != 'H') {
			return vc, false
		}
		vc.Codec = cs.Codec
		vc.Profile = prof
		if prof == 2 {
			vc.BitDepth = 10
		}
		return vc, true
	}
	return vc, false
}

// Accel is a HardwareAcceleration preference.
type Accel int

const (
	NoPreference Accel = iota
	PreferHardware
	PreferSoftware
)

// ParseAccel maps a HardwareAcceleration enum value.
func ParseAccel(s string) (Accel, bool) {
	switch s {
	case "no-preference":
		return NoPreference, true
	case "prefer-hardware":
		return PreferHardware, true
	case "prefer-software":
		return PreferSoftware, true
	}
	return 0, false
}

// capsFn returns the platform codec capabilities (hw.Capabilities);
// tests replace it.
var capsFn = hw.Capabilities

// goDecoder reports codecs the browser decodes in pure Go.
func goDecoder(codec string) bool {
	switch codec {
	case media.CodecVP8, media.CodecVP9, media.CodecAV1:
		return video.Supported(codec)
	}
	return false
}

// VideoDecoderSupported answers isConfigSupported for a parsed codec:
// a decoder must exist for the codec, profile and bit depth, and the
// coded size (0 = unknown) must fit. Pure-Go decoders count as software;
// platform decoders as hardware or software as the registry reports.
func VideoDecoderSupported(vc VideoCodec, w, h int, accel Accel) bool {
	return VideoDecoderSupportedFor(vc, w, h, accel, false)
}

// VideoDecoderSupportedFor is VideoDecoderSupported for a site under the
// hardware video policy: noPlatform (hardware and OS codecs not allowed
// for the site, engine/hwvpolicy.go) counts the pure-Go decoders only,
// so the answer does not depend on this machine's hardware.
func VideoDecoderSupportedFor(vc VideoCodec, w, h int, accel Accel, noPlatform bool) bool {
	if w > media.MaxVideoWidth || h > media.MaxVideoHeight || int64(w)*int64(h) > media.MaxVideoPixels {
		return false
	}
	sw, hwOK := false, false
	if goDecoder(vc.Codec) && video.SupportsCodecString(goCodecString(vc)) {
		sw = true
	}
	for _, c := range capsFn() {
		if c.Encode || c.Codec != vc.Codec || (noPlatform && c.Accel != hw.AccelGo) {
			continue
		}
		if !capHasProfile(c, vc) || !capHasDepth(c, vc.BitDepth) {
			continue
		}
		if (c.MaxWidth > 0 && w > c.MaxWidth) || (c.MaxHeight > 0 && h > c.MaxHeight) {
			continue
		}
		if c.MaxLevel > 0 && vc.Level > c.MaxLevel {
			continue
		}
		switch c.Accel {
		case hw.AccelHardware:
			hwOK = true
		default:
			sw = true
		}
	}
	switch accel {
	case PreferHardware:
		return hwOK
	case PreferSoftware:
		return sw
	}
	return sw || hwOK
}

// goCodecString maps a parsed codec to the string form the video
// registry's SupportsCodecString checks.
func goCodecString(vc VideoCodec) string {
	switch vc.Codec {
	case media.CodecVP8:
		return "vp8"
	}
	return vc.String
}

func capHasProfile(c hw.Capability, vc VideoCodec) bool {
	if vc.Profile < 0 {
		return true
	}
	if c.Profiles == nil {
		// unknown: the codec's main profile only
		switch vc.Codec {
		case media.CodecH264:
			return vc.Profile == 77 || vc.Profile == 66
		case media.CodecHEVC:
			return vc.Profile == 1
		}
		return vc.Profile == 0
	}
	p := vc.Profile
	if vc.Codec == media.CodecH264 && p == 66 && !containsInt(c.Profiles, 66) {
		// Constrained Baseline streams decode on Main/High decoders
		return containsInt(c.Profiles, 77) || containsInt(c.Profiles, 100)
	}
	return containsInt(c.Profiles, p)
}

func capHasDepth(c hw.Capability, d int) bool {
	if d <= 8 {
		return true
	}
	return containsInt(c.BitDepths, d)
}

// EncoderParams are the parts of a VideoEncoderConfig support depends on.
type EncoderParams struct {
	Width, Height  int
	TemporalLayers int // 1..3 (from scalabilityMode)
	Accel          Accel
	Quantizer      bool // bitrateMode "quantizer"
	Alpha          bool // alpha "keep"
	// NoPlatform: hardware and OS encoders are not allowed for the site
	// (engine/hwvpolicy.go); only pure-Go encoders (VP8) count.
	NoPlatform bool
}

// VideoEncoderSupported answers isConfigSupported for an encoder.
func VideoEncoderSupported(vc VideoCodec, p EncoderParams) bool {
	if p.Width <= 0 || p.Height <= 0 || p.Width > media.MaxVideoWidth || p.Height > media.MaxVideoHeight ||
		int64(p.Width)*int64(p.Height) > media.MaxVideoPixels {
		return false
	}
	if p.Alpha || p.Quantizer || vc.BitDepth > 8 || (vc.Chroma != 0 && vc.Chroma != 420) || vc.Mono {
		return false
	}
	if p.TemporalLayers < 1 {
		p.TemporalLayers = 1
	}
	for _, c := range capsFn() {
		if !c.Encode || c.Codec != vc.Codec || (p.NoPlatform && c.Accel != hw.AccelGo) {
			continue
		}
		if !encodeFits(c, p.Width, p.Height) || p.TemporalLayers > max(1, c.MaxTemporalLayers) {
			continue
		}
		if vc.Codec == media.CodecH264 {
			if !capHasProfile(c, vc) || (c.MaxLevel > 0 && vc.Level > c.MaxLevel) {
				continue
			}
		} else if vc.Profile > 0 && !containsInt(c.Profiles, vc.Profile) {
			continue
		}
		hard := c.Accel == hw.AccelHardware
		if (p.Accel == PreferHardware && !hard) || (p.Accel == PreferSoftware && hard) {
			continue
		}
		return true
	}
	return false
}

// encodeFits mirrors hw.Capability.encodeFits (the registry's own size
// rule for encoders).
func encodeFits(c hw.Capability, w, h int) bool {
	fits := (c.MaxWidth == 0 || w <= c.MaxWidth) && (c.MaxHeight == 0 || h <= c.MaxHeight) &&
		w >= c.MinWidth && h >= c.MinHeight
	if c.AnySize {
		return w >= 1 && h >= 1 && fits
	}
	maxW, maxH := c.MaxWidth, c.MaxHeight
	if maxW == 0 {
		maxW = 4096
	}
	if maxH == 0 {
		maxH = 4096
	}
	return w%2 == 0 && h%2 == 0 && w <= maxW && h <= maxH && w >= max(c.MinWidth, 16) && h >= max(c.MinHeight, 16)
}

// TemporalLayers parses a scalabilityMode (only L1T1..L1T3 are
// supported; ok false otherwise).
func TemporalLayers(mode string) (int, bool) {
	switch mode {
	case "L1T1":
		return 1, true
	case "L1T2":
		return 2, true
	case "L1T3":
		return 3, true
	}
	return 0, false
}

// AudioCodec is a parsed WebCodecs audio codec string.
type AudioCodec struct {
	Codec string // media.CodecOpus, ..., "alaw", "ulaw", "pcm-*"
	// PCM: the sample encoding of a pcm-* codec ("u8", "s16", ...).
	PCM string
	// AAC: audio object type (2 LC, 5 SBR, 29 PS), 0 otherwise.
	AOT    int
	String string
}

// ParseAudioCodec parses a WebCodecs audio codec string (Chromium's
// accepted set; case-sensitive except hex digits of mp4a object types).
func ParseAudioCodec(s string) (AudioCodec, bool) {
	ac := AudioCodec{String: s}
	switch s {
	case "opus":
		ac.Codec = media.CodecOpus
	case "vorbis":
		ac.Codec = media.CodecVorbis
	case "flac":
		ac.Codec = media.CodecFLAC
	case "mp3", "mp4a.69", "mp4a.6B", "mp4a.6b", "mp4a.40.34":
		ac.Codec = media.CodecMP3
	case "mp4a.40.2", "mp4a.40.02", "mp4a.67":
		ac.Codec, ac.AOT = media.CodecAAC, 2
	case "mp4a.40.5", "mp4a.40.05":
		ac.Codec, ac.AOT = media.CodecAAC, 5
	case "mp4a.40.29":
		ac.Codec, ac.AOT = media.CodecAAC, 29
	case "alaw", "ulaw":
		ac.Codec = s
	case "pcm-u8", "pcm-s16", "pcm-s24", "pcm-s32", "pcm-f32":
		ac.Codec, ac.PCM = "pcm", s[4:]
	default:
		return ac, false
	}
	return ac, true
}

// AudioDecoderSupported answers AudioDecoder.isConfigSupported for a
// parsed codec. As in Chromium the description is not consulted: codecs
// that need one (Vorbis, FLAC, Opus with more than two channels) are
// supported, and configure() fails without it (AudioDescriptionOK).
func AudioDecoderSupported(ac AudioCodec, rate, channels int) bool {
	if rate < 1 || rate > media.MaxSampleRate || channels < 1 || channels > media.MaxChannels {
		return false
	}
	switch ac.Codec {
	case "alaw", "ulaw", "pcm":
		return audio.Supported(media.CodecPCM)
	}
	return audio.Supported(ac.Codec)
}

// AudioDescriptionOK reports whether a description of descLen bytes can
// configure the codec: Vorbis and FLAC need one, and so does Opus with
// more than two channels (an OpusHead with its channel mapping table).
func AudioDescriptionOK(ac AudioCodec, channels, descLen int) bool {
	switch ac.Codec {
	case media.CodecVorbis, media.CodecFLAC:
		return descLen > 0
	case media.CodecOpus:
		return channels <= 2 || descLen >= 19+2+channels
	}
	return true
}

// AudioEncoderSupported answers AudioEncoder.isConfigSupported: Opus only
// (no AAC encoder is available to the browser), mono or stereo.
func AudioEncoderSupported(ac AudioCodec, rate, channels int) bool {
	if ac.Codec != media.CodecOpus || rate < 3000 || rate > media.MaxSampleRate || channels < 1 || channels > 2 {
		return false
	}
	for _, c := range audio.EncoderCodecs() {
		if c == media.CodecOpus {
			return true
		}
	}
	return false
}
