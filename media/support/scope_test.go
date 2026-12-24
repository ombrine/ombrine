package support

import (
	"testing"

	"browser/media"
	"browser/media/codec/video"
)

type nopDecoder struct{}

func (nopDecoder) Configure([]byte, int, int) error            { return nil }
func (nopDecoder) Decode(media.Sample) ([]*video.Frame, error) { return nil, nil }
func (nopDecoder) Flush() []*video.Frame                       { return nil }
func (nopDecoder) Close()                                      {}

// TestNoPlatformAnswers: for a site without hardware video the answers
// come from the Go decoders and a fixed H.264 set, whatever the platform
// decoders can do; the H.264 steering is off; for an allowed site they
// are the usual ones.
func TestNoPlatformAnswers(t *testing.T) {
	old, oldPref := h264Available, preferHW.Load()
	t.Cleanup(func() { h264Available = old; preferHW.Store(oldPref) })
	SetPreferHardwareCodecs(true)

	answers := func() map[string]string {
		m := map[string]string{}
		for _, typ := range []string{
			`video/mp4; codecs="avc1.42E01E"`, `video/mp4; codecs="avc1.640028"`, `video/mp4; codecs="avc1.6E0028"`,
			`video/mp4; codecs="hvc1.1.6.L93.B0"`, `video/webm; codecs="vp09.00.51.08"`, `video/mp4; codecs="av01.0.08M.08"`,
			`video/webm; codecs="vp8"`, `video/mp4`,
		} {
			m["cpt "+typ] = CanPlayTypeFor(typ, true)
			if IsTypeSupportedFor(typ, true) {
				m["its "+typ] = "1"
			}
			if IsTypeAdvertisedFor(typ, true) {
				m["adv "+typ] = "1"
			}
		}
		for _, c := range []string{media.CodecH264, media.CodecHEVC, media.CodecVP9, media.CodecAV1} {
			if HardwareDecodesFor(c, true) {
				m["pe "+c] = "1"
			}
		}
		return m
	}

	// A machine whose platform decodes H.264 High 10 and HEVC.
	video.Register(media.CodecH264, func() video.Decoder { return nopDecoder{} })
	video.RegisterCaps(media.CodecH264, video.Caps{Profiles: []int{66, 77, 100, 110}, BitDepths: []int{8, 10}})
	video.Register(media.CodecHEVC, func() video.Decoder { return nopDecoder{} })
	video.RegisterCaps(media.CodecHEVC, video.Caps{Profiles: []int{1, 2}, BitDepths: []int{8, 10}})
	h264Available = func() bool { return true }
	a := answers()

	// Another machine: H.264 Baseline only, no HEVC.
	video.RegisterCaps(media.CodecH264, video.Caps{Profiles: []int{66}})
	video.RegisterCaps(media.CodecHEVC, video.Caps{Profiles: []int{}})
	b := answers()
	for k, v := range a {
		if b[k] != v {
			t.Errorf("%s: %q on one machine, %q on another", k, v, b[k])
		}
	}
	for k, v := range b {
		if a[k] != v {
			t.Errorf("%s: %q vs %q", k, a[k], v)
		}
	}

	const avcHigh, avcHigh10 = `video/mp4; codecs="avc1.640028"`, `video/mp4; codecs="avc1.6E0028"`
	const hevc, vp9 = `video/mp4; codecs="hvc1.1.6.L93.B0"`, `video/webm; codecs="vp09.00.51.08"`
	if a["cpt "+avcHigh] != "probably" || a["its "+avcHigh] != "1" || a["adv "+avcHigh] != "1" {
		t.Errorf("not allowed: H.264 High must stay playable (the prompt path): %v", a)
	}
	if a["cpt "+avcHigh10] != "" || a["cpt "+hevc] != "" || a["its "+hevc] != "" {
		t.Errorf("not allowed: High 10 / HEVC offered: %v", a)
	}
	if a["adv "+vp9] != "1" {
		t.Error("not allowed: VP9 hidden by the hardware steering")
	}
	if len(a) == 0 || a["pe "+media.CodecH264] != "" {
		t.Errorf("not allowed: powerEfficient %v", a)
	}

	// Allowed site: the platform's own answers and the steering.
	video.RegisterCaps(media.CodecH264, video.Caps{Profiles: []int{66, 77, 100, 110}, BitDepths: []int{8, 10}})
	if CanPlayTypeFor(avcHigh10, false) != "probably" {
		t.Error("allowed: High 10 not playable")
	}
	if !hwDecodes(media.CodecVP9) && IsTypeAdvertisedFor(vp9, false) {
		t.Error("allowed: software VP9 advertised next to hardware H.264")
	}
	if !HardwareDecodesFor(media.CodecH264, false) {
		t.Error("allowed: H.264 not power efficient")
	}
	if !SmoothFor(media.CodecH264, 3840, 2160, 60, true) || SmoothFor(media.CodecAV1, 3840, 2160, 60, true) {
		t.Error("smooth answers")
	}
}
