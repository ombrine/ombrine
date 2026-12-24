package vp8enc

import (
	"testing"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
	"browser/media/codec/video/vp8"
)

func isVP8Frame(b []byte) bool { return len(b) >= 3 && !(b[0] == 0 && b[1] == 0) }

func TestRegistryPrefersHardware(t *testing.T) {
	cfg := video.EncoderConfig{Width: 64, Height: 48, FPS: 30, StartBitrate: 200000}
	// The hw registry is process-wide and has no way to remove a backend,
	// so the fake registered below stays for later runs (-count=N). The
	// software baseline therefore forbids platform encoders explicitly
	// instead of relying on none being registered yet.
	swCfg := cfg
	swCfg.NoPlatform = true
	enc, err := video.NewEncoder(media.CodecVP8)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.Configure(swCfg); err != nil {
		t.Fatal(err)
	}
	d := vp8.New(video.Options{Threads: 1})
	defer d.Close()
	ef, err := enc.Encode(synthFrame(64, 48, 0), false)
	if err != nil || ef == nil || !ef.Key {
		t.Fatalf("software encode: %v %+v", err, ef)
	}
	if out, err := d.Decode(media.Sample{Data: ef.Data}); err != nil || len(out) != 1 {
		t.Fatalf("decode: %v", err)
	}
	if ir, ok := enc.(video.ImplementationReporter); ok {
		if name, isHW := ir.Implementation(); name != BackendName || isHW {
			t.Fatalf("software baseline used %q (hardware %v), want %s", name, isHW, BackendName)
		}
	}
	enc.Close()

	// A hardware VP8 encoder reported by its probe is preferred; after
	// repeated failures the wrapper falls back to this encoder.
	fake := &hwtest.Backend{ID: "fake-hw-vp8", FailEncodeAfter: 2, Caps: []hw.Capability{{
		Codec: media.CodecVP8, Encode: true, Accel: hw.AccelHardware, MaxTemporalLayers: 3}}}
	hw.Register(fake)
	enc, _ = video.NewEncoder(media.CodecVP8)
	if err := enc.Configure(cfg); err != nil {
		t.Fatal(err)
	}
	var sawHW, sawSW bool
	for i := 0; i < 8; i++ {
		ef, err := enc.Encode(synthFrame(64, 48, i), false)
		if err != nil || ef == nil {
			continue
		}
		if isVP8Frame(ef.Data) {
			sawSW = true
		} else {
			sawHW = true
			if sawSW {
				t.Fatal("went back to the failed hardware encoder")
			}
		}
	}
	if !sawHW || !sawSW {
		t.Fatalf("hardware used %v, software fallback %v", sawHW, sawSW)
	}
}
