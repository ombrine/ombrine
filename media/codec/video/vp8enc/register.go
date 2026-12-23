package vp8enc

import (
	"fmt"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// The encoder registers as a software VP8 backend of the hardware/OS
// codec registry (media/codec/video/hw). The registry sorts hardware
// backends first, so a hardware VP8 encoder that the capability probe
// reports (VA-API, V4L2 m2m, Media Foundation) is preferred, and the
// registry's wrapper falls back to this encoder when it fails.
//
// The VP8 entry of the video encoder registry is the registry's wrapper
// (hw.NewEncoder); hw.Install registers the same factory, so the result
// does not depend on initialisation order.

// BackendName is the name of the backend in the hw registry.
const BackendName = "go-vp8"

type backend struct{}

func (backend) Name() string { return BackendName }

func (backend) Probe() ([]hw.Capability, error) {
	return []hw.Capability{{
		Codec:             media.CodecVP8,
		Encode:            true,
		Accel:             hw.AccelGo,
		AnySize:           true,
		Profiles:          []int{0},
		MaxWidth:          min(MaxDimension, media.MaxVideoWidth, MaxPixels/16),
		MaxHeight:         min(MaxDimension, media.MaxVideoHeight, MaxPixels/16),
		MaxTemporalLayers: 3,
		LowLatency:        true,
	}}, nil
}

func (backend) NewDecoder(hw.Capability, hw.DecoderConfig) (hw.Decoder, error) {
	return nil, fmt.Errorf("%w: %s only encodes", video.ErrUnsupported, BackendName)
}

func (backend) NewEncoder(c hw.Capability) (video.Encoder, error) {
	if c.Codec != media.CodecVP8 || !c.Encode {
		return nil, fmt.Errorf("%w: %s encodes VP8 only", video.ErrUnsupported, BackendName)
	}
	return New(), nil
}

func init() {
	hw.Register(backend{})
	video.RegisterEncoder(media.CodecVP8, func() video.Encoder { return hw.NewEncoder(media.CodecVP8) })
}
