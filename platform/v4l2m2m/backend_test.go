//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"errors"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// TestHWAdapter drives the hw.Backend adapter over fake devices.
func TestHWAdapter(t *testing.T) {
	old := adapterDev
	defer func() { adapterDev = old }()

	adapterDev = multiBackend(nil, nil)
	if _, err := (hwBackend{}).Probe(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no devices: %v", err)
	}

	dec := newFakeDecoder(true, "H264", "NV12")
	enc := newFakeEncoder(false, "NV12")
	adapterDev = multiBackend(map[string]*fakeDev{"/dev/video10": dec, "/dev/video11": enc}, []string{"/dev/video10", "/dev/video11"})
	caps, err := (hwBackend{}).Probe()
	if err != nil {
		t.Fatal(err)
	}
	var dcap, ecap *hw.Capability
	for i := range caps {
		c := &caps[i]
		switch {
		case c.Codec == media.CodecH264 && !c.Encode:
			dcap = c
		case c.Codec == media.CodecH264 && c.Encode:
			ecap = c
		case !c.Encode && c.Codec != media.CodecHEVC:
			t.Errorf("decoder offered without a validator: %+v", c)
		}
	}
	if dcap == nil || ecap == nil || dcap.Framing != hw.FramingAnnexB || dcap.MaxWidth != 4096 {
		t.Fatalf("caps: %+v", caps)
	}

	d, err := (hwBackend{}).NewDecoder(*dcap, hw.DecoderConfig{Codec: media.CodecH264, Width: 318, Height: 180})
	if err != nil {
		t.Fatal(err)
	}
	var got []*video.Frame
	for i, s := range []byte{10, 20, 30} {
		smp := interSample(s)
		if i == 0 {
			smp = keySample(318, 180, s)
		}
		fr, err := d.Decode(&hw.AccessUnit{Data: smp, PTS: time.Duration(i) * time.Millisecond, Key: i == 0})
		if err != nil {
			t.Fatalf("decode %d: %v", i, err)
		}
		got = append(got, fr...)
	}
	got = append(got, d.Drain()...)
	if len(got) != 3 {
		t.Fatalf("got %d frames", len(got))
	}
	checkFrame(t, got[2], 318, 180, 30, 0, 0)
	d.Close()
	checkClean(t, dec)

	ev, err := (hwBackend{}).NewEncoder(*ecap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ev.Encode(testFrame(100, 60, 1, 0), false); err == nil {
		t.Fatal("encode before Configure succeeded")
	}
	if err := ev.Configure(video.EncoderConfig{Width: 100, Height: 60, FPS: 30, StartBitrate: 500_000}); err != nil {
		t.Fatal(err)
	}
	ef, err := ev.Encode(testFrame(100, 60, 10, time.Millisecond), false)
	if err != nil || ef == nil || !ef.Key {
		t.Fatalf("encode: %v %v", ef, err)
	}
	checkPayload(t, ef, media.CodecH264, 100, 60, 10)
	ev.SetRates(800_000, 30)
	ev.Close()
	ev.Close()
	checkClean(t, enc)

	if _, err := (hwBackend{}).NewEncoder(hw.Capability{Codec: media.CodecAV1, Encode: true}); !errors.Is(err, video.ErrUnsupported) {
		t.Fatalf("unknown cap: %v", err)
	}
}
