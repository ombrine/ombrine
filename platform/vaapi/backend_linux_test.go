//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"slices"
	"testing"

	"browser/media"
	"browser/media/codec/video/hw"
)

// TestBackendProbeMultiNode verifies that backend.Probe scans every
// render node (not just infos[:1]) and keeps each (codec, direction)
// bound to the first node offering it, matching FindDevice.
func TestBackendProbeMultiNode(t *testing.T) {
	// Ensure probeOnce has already run before swapping probed.
	_ = Probe()
	orig := probed
	t.Cleanup(func() { probed = orig })

	probed = []DeviceInfo{
		{
			Path: "/dev/dri/renderD128",
			Caps: []Capability{
				{Codec: media.CodecH264, Profile: ProfileH264ConstrainedBase, Decode: true, MaxWidth: 1920, MaxHeight: 1080},
				{Codec: media.CodecH264, Profile: ProfileH264High, Decode: true, MaxWidth: 1920, MaxHeight: 1080},
			},
		},
		{
			Path: "/dev/dri/renderD129",
			Caps: []Capability{
				{Codec: media.CodecH264, Profile: ProfileH264High, Decode: true, MaxWidth: 4096, MaxHeight: 2160},
				{Codec: media.CodecH264, Profile: ProfileH264ConstrainedBase, Encode: true, MaxWidth: 3840, MaxHeight: 2160},
				{Codec: media.CodecVP9, Profile: ProfileVP9Profile0, Decode: true, DecodeRTFormats: rtFormatYUV420, MaxWidth: 4096, MaxHeight: 2160},
				{Codec: media.CodecVP9, Profile: ProfileVP9Profile2, Decode: true, DecodeRTFormats: rtFormatYUV420_10, MaxWidth: 4096, MaxHeight: 2160},
				{Codec: media.CodecAV1, Profile: ProfileAV1Profile0, Decode: true, DecodeRTFormats: rtFormatYUV420 | rtFormatYUV420_10, MaxWidth: 4096, MaxHeight: 2160},
			},
		},
	}

	caps, err := (backend{}).Probe()
	if err != nil {
		t.Fatalf("backend.Probe: %v", err)
	}
	find := func(codec string, enc bool) *hw.Capability {
		for i := range caps {
			if caps[i].Codec == codec && caps[i].Encode == enc {
				return &caps[i]
			}
		}
		return nil
	}

	h264Dec := find(media.CodecH264, false)
	if h264Dec == nil || h264Dec.MaxWidth != 1920 || h264Dec.MaxHeight != 1080 {
		t.Fatalf("H.264 decode cap = %+v, want 1920x1080 from renderD128 only", h264Dec)
	}
	if !slices.Contains(h264Dec.Profiles, 66) || !slices.Contains(h264Dec.Profiles, 100) {
		t.Errorf("H.264 decode profiles = %v, want 66 and 100", h264Dec.Profiles)
	}
	h264Enc := find(media.CodecH264, true)
	if h264Enc == nil || h264Enc.MaxWidth != 3840 {
		t.Fatalf("H.264 encode cap = %+v, want 3840x2160 from renderD129", h264Enc)
	}
	vp9Dec := find(media.CodecVP9, false)
	if vp9Dec == nil || !slices.Contains(vp9Dec.Profiles, 0) || !slices.Contains(vp9Dec.Profiles, 2) || !slices.Contains(vp9Dec.BitDepths, 10) {
		t.Fatalf("VP9 decode cap = %+v, want profiles 0/2 and 10-bit from renderD129", vp9Dec)
	}
	av1Dec := find(media.CodecAV1, false)
	if av1Dec == nil || !slices.Contains(av1Dec.Profiles, 0) || !slices.Contains(av1Dec.BitDepths, 10) {
		t.Fatalf("AV1 decode cap = %+v, want profile 0 and 10-bit from renderD129", av1Dec)
	}
}

// TestH264EncoderBitrateClamp checks that extreme bitrates are clamped
// so uint32(e.bitrate) cannot wrap in VA rate-control buffers.
func TestH264EncoderBitrateClamp(t *testing.T) {
	e := &H264Encoder{}
	e.SetRates(5_000_000_000, 30)
	if e.bitrate <= 0 || e.bitrate > 400_000_000 {
		t.Fatalf("bitrate = %d, want clamped <= 400000000", e.bitrate)
	}
	e.SetRates(1_500_000, 30)
	if e.bitrate != 1_500_000 {
		t.Fatalf("bitrate = %d, want 1500000", e.bitrate)
	}
}
