//go:build linux && (amd64 || arm64) && !novaapi

package vaapi

import (
	"fmt"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// backend adapts this package to the hardware codec registry
// (media/codec/video/hw).
type backend struct{}

func init() { hw.Register(backend{}) }

func (backend) Name() string { return "vaapi" }

// h264ProfileIDCs maps a VA H.264 profile to the profile_idc values it
// decodes or encodes.
func h264ProfileIDCs(p int32) []int {
	switch p {
	case ProfileH264ConstrainedBase:
		return []int{66}
	case ProfileH264Main:
		return []int{77}
	case ProfileH264High:
		return []int{100}
	}
	return nil
}

// Probe implements hw.Backend.
func (backend) Probe() ([]hw.Capability, error) {
	infos := Probe()
	if len(infos) == 0 {
		return nil, ErrUnavailable
	}
	var out []hw.Capability
	seen := map[string]int{}
	add := func(c hw.Capability, profiles []int) {
		key := fmt.Sprintf("%s/%v", c.Codec, c.Encode)
		if i, ok := seen[key]; ok {
			out[i].Profiles = append(out[i].Profiles, profiles...)
			out[i].MaxWidth = max(out[i].MaxWidth, c.MaxWidth)
			out[i].MaxHeight = max(out[i].MaxHeight, c.MaxHeight)
			return
		}
		c.Profiles = append([]int(nil), profiles...)
		seen[key] = len(out)
		out = append(out, c)
	}
	for _, info := range infos[:1] { // the first render node serves everything
		for _, c := range info.Caps {
			if c.Codec != media.CodecH264 {
				continue // HEVC/VP9/AV1: not wired up yet
			}
			if c.Decode && h264DecodeReady {
				add(hw.Capability{Codec: c.Codec, Accel: hw.AccelHardware, MaxWidth: c.MaxWidth, MaxHeight: c.MaxHeight,
					Framing: hw.FramingAnnexB, LowLatency: true}, h264ProfileIDCs(c.Profile))
			}
			if c.Encode || c.EncodeLP {
				add(hw.Capability{Codec: c.Codec, Encode: true, Accel: hw.AccelHardware, MaxWidth: c.MaxWidth, MaxHeight: c.MaxHeight,
					MaxTemporalLayers: 2, LowLatency: true}, h264ProfileIDCs(c.Profile))
			}
		}
	}
	if len(out) == 0 {
		return nil, ErrUnavailable
	}
	return out, nil
}

// NewDecoder implements hw.Backend.
func (backend) NewDecoder(c hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	if c.Codec != media.CodecH264 || !h264DecodeReady {
		return nil, fmt.Errorf("%w: vaapi %s decode not available", video.ErrUnsupported, c.Codec)
	}
	d, err := NewH264Decoder()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", video.ErrUnsupported, err)
	}
	return d, nil
}

// NewEncoder implements hw.Backend.
func (backend) NewEncoder(c hw.Capability) (video.Encoder, error) {
	if c.Codec != media.CodecH264 {
		return nil, fmt.Errorf("%w: vaapi %s encode", video.ErrUnsupported, c.Codec)
	}
	e, err := NewH264Encoder()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", video.ErrUnsupported, err)
	}
	return e, nil
}

// h264DecodeReady enables H.264 decode (JVT AVCv1: 130 of 135 bit-exact on radeonsi, the rest use FMO/ASO or SP/SI, which VA does not decode; FRExt: every 4:2:0 8-bit stream).
var h264DecodeReady = true
