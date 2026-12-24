//go:build windows

package mf

import (
	"fmt"
	"os"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

func init() { hw.Register(backend{}) }

type backend struct{}

func (backend) Name() string { return "mediafoundation" }

// Probe enumerates decoder and encoder MFTs and the DXVA decoder profiles
// of the default adapter.
func (backend) Probe() ([]hw.Capability, error) {
	w, err := newWorker()
	if err != nil {
		return nil, err
	}
	defer w.close()
	var caps []hw.Capability
	err = w.do(probeTimeout, func() error {
		if err := startup(); err != nil {
			return err
		}
		caps = probe()
		return nil
	})
	return caps, err
}

type codecInfo struct {
	codec    string
	sub      *guid
	profiles []int
	dxva     *guid
}

var decodeCodecs = []codecInfo{
	{media.CodecH264, &MFVideoFormat_H264, []int{66, 77, 100}, &D3D11_DECODER_PROFILE_H264_VLD_NOFGT},
	{media.CodecHEVC, &MFVideoFormat_HEVC, []int{1}, &D3D11_DECODER_PROFILE_HEVC_VLD_MAIN},
	{media.CodecVP9, &MFVideoFormat_VP90, []int{0}, &D3D11_DECODER_PROFILE_VP9_VLD_PROFILE0},
	{media.CodecAV1, &MFVideoFormat_AV1, []int{0}, nil},
}

func probe() []hw.Capability {
	var caps []hw.Capability
	profiles, _ := decoderProfiles()
	hasProfile := func(g *guid) bool {
		if g == nil || os.Getenv("BROWSER_MF_NO_DXVA") != "" {
			return false
		}
		if testFailD3D() {
			return true // tests: advertise DXVA that cannot open (newD3DDevice fails)
		}
		for _, p := range profiles {
			if p == *g {
				return true
			}
		}
		return false
	}
	for _, ci := range decodeCodecs {
		in := regType{MFMediaType_Video, *ci.sub}
		list, err := enumMFTs(&MFT_CATEGORY_VIDEO_DECODER, enumSync|enumLocal|enumSortFilter, &in, nil)
		if err != nil || len(list) == 0 {
			continue
		}
		releaseAll(list)
		base := hw.Capability{Codec: ci.codec, Profiles: ci.profiles, MaxWidth: 4096, MaxHeight: 2304,
			Framing: hw.FramingAnnexB, LowLatency: true, Interlaced: ci.codec == media.CodecH264}
		if hasProfile(ci.dxva) {
			c := base
			c.Accel = hw.AccelHardware
			caps = append(caps, c)
		}
		c := base
		c.Accel = hw.AccelSoftware
		caps = append(caps, c)
	}
	// Encoders: the Microsoft software H.264 encoder (always present on
	// non-N editions). Vendor hardware encoders are asynchronous MFTs;
	// they are listed by Describe but not used yet.
	out := regType{MFMediaType_Video, MFVideoFormat_H264}
	if list, err := enumMFTs(&MFT_CATEGORY_VIDEO_ENCODER, enumSync|enumLocal|enumSortFilter, nil, &out); err == nil && len(list) > 0 {
		releaseAll(list)
		caps = append(caps, hw.Capability{Codec: media.CodecH264, Encode: true, Accel: hw.AccelSoftware,
			Profiles: []int{66}, MaxWidth: 4096, MaxHeight: 2304, MaxTemporalLayers: 1, SliceSizeLimit: true, LowLatency: true})
	}
	return caps
}

func (backend) NewDecoder(c hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	return newDecoder(c, cfg)
}

func (backend) NewEncoder(c hw.Capability) (video.Encoder, error) {
	if c.Codec != media.CodecH264 {
		return nil, fmt.Errorf("%w: mf encodes H.264 only", video.ErrUnsupported)
	}
	return newEncoder(c)
}

// HardwareEncoders lists the names of hardware encoder MFTs (diagnostics).
func HardwareEncoders() []string {
	w, err := newWorker()
	if err != nil {
		return nil
	}
	defer w.close()
	var names []string
	w.do(probeTimeout, func() error {
		if err := startup(); err != nil {
			return err
		}
		out := regType{MFMediaType_Video, MFVideoFormat_H264}
		list, err := enumMFTs(&MFT_CATEGORY_VIDEO_ENCODER, enumHardware|enumAsync|enumSortFilter, nil, &out)
		if err != nil {
			return err
		}
		defer releaseAll(list)
		for _, a := range list {
			names = append(names, a.getString(&MFT_FRIENDLY_NAME_Attribute))
		}
		return nil
	})
	return names
}
