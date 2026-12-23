package vaapi

import (
	"browser/media"
	"browser/media/codec/video"
)

// Capability is one codec profile a device can decode and/or encode.
type Capability struct {
	Codec   string // media.CodecH264, media.CodecHEVC, media.CodecVP9, media.CodecAV1, media.CodecVP8
	Profile int32  // VAProfile
	// Name is a readable profile name ("H264High", ...).
	Name string

	Decode   bool
	Encode   bool // EncSlice entrypoint
	EncodeLP bool // EncSliceLP (low-power fixed-function) entrypoint

	// Limits reported by the driver (0 = not reported); always clamped
	// to the media package limits.
	MaxWidth, MaxHeight int

	// Decode: VA_RT_FORMAT_* bits. Encode: rate-control modes (VA_RC_*),
	// packed-header support (VA_ENC_PACKED_HEADER_*), max reference
	// frames (l0 in the low 16 bits, l1 in the high 16 bits) and slices.
	DecodeRTFormats  uint32
	EncodeRTFormats  uint32
	RateControl      uint32
	PackedHeaders    uint32
	MaxRefFrames     uint32
	MaxSlices        uint32
	EncodeEntrypoint int32
}

// DeviceInfo describes one VA-API device (a DRM render node).
type DeviceInfo struct {
	Path         string // /dev/dri/renderD128
	Vendor       string // vaQueryVendorString
	Major, Minor int    // VA-API version
	Caps         []Capability
	ImageFormats []uint32 // fourccs usable with vaCreateImage / vaGetImage
}

// Find returns the capability for codec with the given direction, or
// false.
func (d *DeviceInfo) Find(codec string, encode bool) (Capability, bool) {
	var best Capability
	found := false
	for _, c := range d.Caps {
		if c.Codec != codec || (encode && !c.Encode && !c.EncodeLP) || (!encode && !c.Decode) {
			continue
		}
		if !found || profileRank(c.Profile) > profileRank(best.Profile) {
			best, found = c, true
		}
	}
	return best, found
}

// profileRank orders profiles of one codec from least to most capable.
func profileRank(p int32) int {
	switch p {
	case ProfileH264ConstrainedBase:
		return 1
	case ProfileH264Main:
		return 2
	case ProfileH264High:
		return 3
	case ProfileHEVCMain, ProfileVP9Profile0, ProfileAV1Profile0, ProfileVP8Version0_3:
		return 1
	case ProfileHEVCMain10, ProfileVP9Profile2:
		return 2
	}
	return 0
}

// profileInfo maps a VAProfile to the codec and a readable name. ok is
// false for profiles this package does not use.
func profileInfo(p int32) (codec, name string, ok bool) {
	switch p {
	case ProfileH264ConstrainedBase:
		return media.CodecH264, "H264ConstrainedBaseline", true
	case ProfileH264Main:
		return media.CodecH264, "H264Main", true
	case ProfileH264High:
		return media.CodecH264, "H264High", true
	case ProfileHEVCMain:
		return media.CodecHEVC, "HEVCMain", true
	case ProfileHEVCMain10:
		return media.CodecHEVC, "HEVCMain10", true
	case ProfileVP8Version0_3:
		return media.CodecVP8, "VP8", true
	case ProfileVP9Profile0:
		return media.CodecVP9, "VP9Profile0", true
	case ProfileVP9Profile2:
		return media.CodecVP9, "VP9Profile2", true
	case ProfileAV1Profile0:
		return media.CodecAV1, "AV1Profile0", true
	}
	return "", "", false
}

func clampDim(v uint32, max int) int {
	if v == attribNotSupported || v == 0 || v > uint32(max) {
		return max
	}
	return int(v)
}

func errUnsupportedf(format string, args ...any) error {
	return video.Unsupportedf(format, args...)
}
