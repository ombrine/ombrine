package support

import (
	"browser/media"
	"browser/media/codec/video"
)

// Per-site answers under the hardware video policy (engine/hwvpolicy.go,
// owner decision 2026-12-24): hardware and OS video codecs are allowed
// only on some sites. The *For functions take noPlatform, true when the
// asking document's site may not use them; false gives the same answers
// as the functions without the suffix.
//
// For a site without permission the answers depend only on the build,
// never on this machine's hardware (no extra fingerprinting surface):
//
//   - VP8, VP9 and AV1: the pure-Go decoders' capabilities (registered
//     by the Go decoders; the hardware wrapper keeps them registered).
//   - H.264: answered with a fixed set (Constrained Baseline, Baseline,
//     Main and High, 8-bit) whenever the build has a platform H.264
//     decoder at all (as before the policy), so a page whose only
//     format is H.264 tries to play it and the browser can offer to
//     allow hardware decoding for the site (the decode fails with
//     video.ErrPlatformNotAllowed; engine/hwvpolicy.go asks). Pages
//     that offer several formats (YouTube, Vimeo, shaka/dash players)
//     pick VP9 or AV1 themselves: the MSE steering towards H.264
//     (prefer.go) is off for these sites.
//   - HEVC: not supported (no Go decoder; browsers expose it only with
//     hardware support).
//   - MediaCapabilities: powerEfficient is false (software decoding);
//     smooth follows the Go decoders' rates (H.264 counts as smooth:
//     it would decode in hardware once allowed).
//
// WebCodecs (media/webcodecs.VideoDecoderSupportedFor) and WebRTC (the
// engine's per-page codec probe) do not offer H.264 to these sites:
// real-time applications choose another codec when asked.

// noPlatformH264Profiles is the fixed H.264 answer for sites without
// hardware video (profile_idc; Constrained Baseline is 66 with a flag).
var noPlatformH264Profiles = []int{66, 77, 100}

// playableNoPlatform answers codecPlayable for a video codec when the
// site may not use platform codecs; isVideo false: not a video codec
// (the caller answers as usual).
func playableNoPlatform(entry, canon string) (ok, isVideo bool) {
	switch canon {
	case media.CodecVP8, media.CodecVP9, media.CodecAV1:
		return video.SupportsCodecString(entry), true
	case media.CodecHEVC:
		return false, true
	case media.CodecH264:
		if !video.Supported(media.CodecH264) {
			return false, true
		}
		cs, ok := video.ParseCodecString(entry)
		if !ok || cs.BitDepth > 8 {
			return false, true
		}
		if cs.Profile < 0 {
			return true, true
		}
		for _, p := range noPlatformH264Profiles {
			if p == cs.Profile {
				return true, true
			}
		}
		return false, true
	}
	return false, false
}

// videoCodecIn reports whether a video codec counts for a container's
// "maybe" answer (no codecs parameter).
func videoCodecIn(codec string, noPlatform bool) bool {
	if noPlatform && codec == media.CodecHEVC {
		return false
	}
	return video.Supported(codec)
}

// CanPlayTypeFor is CanPlayType for a site; noPlatform: the site may not
// use hardware or OS video codecs.
func CanPlayTypeFor(t string, noPlatform bool) string { return canPlayType(t, noPlatform) }

// IsTypeSupportedFor is IsTypeSupported (addSourceBuffer, changeType)
// for a site.
func IsTypeSupportedFor(t string, noPlatform bool) bool { return isTypeSupported(t, noPlatform) }

// IsTypeAdvertisedFor is IsTypeAdvertised (the static
// MediaSource.isTypeSupported) for a site: without platform codecs
// nothing is hidden (the hardware H.264 preference does not apply).
func IsTypeAdvertisedFor(t string, noPlatform bool) bool {
	if noPlatform {
		return isTypeSupported(t, true)
	}
	return IsTypeAdvertised(t)
}

// HardwareDecodesFor is HardwareDecodes (MediaCapabilities'
// powerEfficient) for a site: always false without platform codecs.
func HardwareDecodesFor(codec string, noPlatform bool) bool {
	if noPlatform {
		return false
	}
	return HardwareDecodes(codec)
}

// SmoothFor is Smooth for a site: without platform codecs the Go
// decoders' rates decide for VP8/VP9/AV1 (H.264 is reported smooth).
func SmoothFor(codec string, width, height, fps float64, noPlatform bool) bool {
	if !noPlatform {
		return Smooth(codec, width, height, fps)
	}
	if !(fps > 0) {
		fps = 30
	}
	if !(width > 0) || !(height > 0) {
		return true
	}
	return smoothSW(codec, width, height, fps, cpuShare())
}

// NeedsPlatform reports whether a media type names a video codec that
// only hardware or OS decoders handle here (H.264, HEVC): resource
// selection prefers another <source> for a site without hardware video.
func NeedsPlatform(t string) bool {
	_, codecs, _, ok := ParseType(t)
	if !ok {
		return false
	}
	for _, e := range codecs {
		if canon, ok := CanonicalCodec(e); ok && (canon == media.CodecH264 || canon == media.CodecHEVC) {
			return true
		}
	}
	return false
}
