//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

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
	// owner records which render node claimed each "codec/encode" key so
	// profiles on the same node merge while later nodes do not mix into an
	// earlier node's capability (FindDevice opens the first matching node).
	seen := map[string]int{}
	owner := map[string]int{}
	add := func(nodeIdx int, c hw.Capability, profiles []int) {
		key := fmt.Sprintf("%s/%v", c.Codec, c.Encode)
		if i, ok := seen[key]; ok {
			if owner[key] != nodeIdx {
				return
			}
			out[i].Profiles = append(out[i].Profiles, profiles...)
			out[i].MaxWidth = max(out[i].MaxWidth, c.MaxWidth)
			out[i].MaxHeight = max(out[i].MaxHeight, c.MaxHeight)
			return
		}
		c.Profiles = append([]int(nil), profiles...)
		seen[key] = len(out)
		owner[key] = nodeIdx
		out = append(out, c)
	}
	for idx := range infos {
		info := &infos[idx]
		if vp9DecodeReady {
			if m := vp9DeviceProfiles(info); len(m) > 0 {
				c := hw.Capability{Codec: media.CodecVP9, Accel: hw.AccelHardware, LowLatency: true,
					MinWidth: vp9MinSize, MinHeight: vp9MinSize, BitDepths: []int{8}}
				var profiles []int
				for _, p := range []int{0, 2} {
					if dc, ok := m[p]; ok {
						profiles = append(profiles, p)
						c.MaxWidth, c.MaxHeight = max(c.MaxWidth, dc.MaxWidth), max(c.MaxHeight, dc.MaxHeight)
						if p == 2 {
							c.BitDepths = []int{8, 10}
						}
					}
				}
				add(idx, c, profiles)
			}
		}
		if av1DecodeReady {
			if m := av1DeviceProfiles(info); m[8].Decode {
				c := hw.Capability{Codec: media.CodecAV1, Accel: hw.AccelHardware, LowLatency: true,
					MinWidth: av1MinSize, MinHeight: av1MinSize, BitDepths: []int{8},
					MaxWidth: m[8].MaxWidth, MaxHeight: m[8].MaxHeight}
				if m[10].Decode {
					c.BitDepths = []int{8, 10}
				}
				add(idx, c, []int{0})
			}
		}
		for _, c := range info.Caps {
			if c.Codec != media.CodecH264 {
				continue // VP9/AV1 handled above; HEVC not wired up yet
			}
			if c.Decode && h264DecodeReady {
				add(idx, hw.Capability{Codec: c.Codec, Accel: hw.AccelHardware, MaxWidth: c.MaxWidth, MaxHeight: c.MaxHeight,
					Framing: hw.FramingAnnexB, LowLatency: true}, h264ProfileIDCs(c.Profile))
			}
			if c.Encode || c.EncodeLP {
				add(idx, hw.Capability{Codec: c.Codec, Encode: true, Accel: hw.AccelHardware, MaxWidth: c.MaxWidth, MaxHeight: c.MaxHeight,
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
	if c.Codec == media.CodecVP9 && vp9DecodeReady {
		d, err := NewVP9Decoder()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", video.ErrUnsupported, err)
		}
		return d, nil
	}
	if c.Codec == media.CodecAV1 && av1DecodeReady {
		d, err := NewAV1Decoder()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", video.ErrUnsupported, err)
		}
		return d, nil
	}
	if c.Codec != media.CodecH264 || !h264DecodeReady {
		return nil, fmt.Errorf("%w: vaapi %s decode not available", video.ErrUnsupported, c.Codec)
	}
	d, err := NewH264Decoder()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", video.ErrUnsupported, err)
	}
	d.SetLowLatency(cfg.LowLatency)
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

// vp9DecodeReady enables VP9 decode (profiles 0 and 2).
var vp9DecodeReady = true

// av1DecodeReady enables AV1 decode (main profile, 8 and 10-bit).
var av1DecodeReady = true
