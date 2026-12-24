//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"slices"
	"syscall"
	"testing"
	"time"

	"browser/media"
)

func multiBackend(devs map[string]*fakeDev, order []string) backend {
	return backend{
		open: func(p string, _ time.Duration) (device, error) {
			f := devs[p]
			if f == nil {
				return nil, syscall.EACCES
			}
			f.closed = false
			return f, nil
		},
		list: func() []string { return order },
	}
}

func TestProbe(t *testing.T) {
	dec := newFakeDecoder(true, "H264", "NV12")
	enc := newFakeEncoder(false, "NV12")
	cam := newFakeDecoder(false, "H264")
	cam.mode = fakeWebcam
	stateless := newFakeDecoder(true, "H264", "NV12")
	stateless.outFmts = []v4l2Fmtdesc{fmtd("S264", true), fmtd("VP8F", true), fmtd("AV1F", true)}
	tiledOnly := newFakeDecoder(false, "H264")
	tiledOnly.capFmts = []v4l2Fmtdesc{fmtd("Q08C", false)}
	devs := map[string]*fakeDev{"/dev/video0": cam, "/dev/video1": cam, "/dev/video10": dec, "/dev/video11": enc,
		"/dev/video12": stateless, "/dev/video13": tiledOnly}
	order := []string{"/dev/video0", "/dev/video1", "/dev/video2", "/dev/video10", "/dev/video11", "/dev/video12", "/dev/video13"}
	got := probe(multiBackend(devs, order), time.Minute)
	if len(got) != 2 {
		t.Fatalf("Probe found %d devices: %+v", len(got), got)
	}
	d, e := got[0], got[1]
	if d.Path != "/dev/video10" || d.Driver != "fake-dec" || d.Card != "Fake stateful decoder" || len(d.Encode) != 0 ||
		!slices.Equal(d.Decode, []Codec{media.CodecH264, media.CodecVP8, media.CodecVP9, media.CodecHEVC, media.CodecAV1}) ||
		d.MaxW != 4096 || d.MaxH != 2304 {
		t.Errorf("decoder: %+v", d)
	}
	if e.Path != "/dev/video11" || len(e.Decode) != 0 || !slices.Equal(e.Encode, []Codec{media.CodecH264, media.CodecVP8, media.CodecHEVC}) ||
		e.MaxW != 1920 || e.MaxH != 1088 {
		t.Errorf("encoder: %+v", e)
	}
	for p, f := range devs {
		if !f.closed {
			t.Errorf("%s left open", p)
		}
	}
	if n := probe(multiBackend(nil, nil), time.Minute); n == nil || len(n) != 0 {
		t.Errorf("empty probe: %#v", n)
	}
	// Budget exhausted: stop scanning.
	if n := probe(multiBackend(devs, order), -1); len(n) != 0 {
		t.Errorf("probe past its budget: %v", n)
	}
}

func TestProbeFaults(t *testing.T) {
	for _, site := range []string{"querycap", "enumfmt", "framesizes", "errno"} {
		for v := 1; v < 40; v++ {
			dec := newFakeDecoder(v%2 == 0, "H264", "NV12")
			dec.fault = faultAt(site, 1+v%3, v%10)
			got := probe(multiBackend(map[string]*fakeDev{"/dev/video3": dec}, []string{"/dev/video3"}), time.Minute)
			for _, d := range got {
				if d.MaxW < 0 || d.MaxW > media.MaxVideoWidth || d.MaxH < 0 || d.MaxH > media.MaxVideoHeight || len(d.Decode) > 5 {
					t.Errorf("%s=%d: %+v", site, v, d)
				}
				for _, r := range d.Driver + d.Card {
					if r < 0x20 || r == 0x7f {
						t.Errorf("%s=%d: control character in %q", site, v, d.Driver+d.Card)
					}
				}
			}
			if !dec.closed {
				t.Errorf("%s=%d: left open", site, v)
			}
		}
	}
}
