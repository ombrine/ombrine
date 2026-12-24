package hw_test

import (
	"errors"
	"testing"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
)

// The per-site hardware video policy (video.Options.NoPlatform): a stream
// of a site without permission never reaches a hardware or OS backend.
func TestNoPlatformDecoder(t *testing.T) {
	b := &hwtest.Backend{ID: "gpu", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingAnnexB)}
	setup(t, b)
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{Options: video.Options{NoPlatform: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	aus, _ := pcmStream(32, 32, 2, 10)
	_, err = d.Decode(media.Sample{Data: aus[0], Key: true})
	if !errors.Is(err, video.ErrPlatformNotAllowed) || !errors.Is(err, video.ErrUnsupported) {
		t.Fatalf("H.264 with NoPlatform: %v", err)
	}
	if b.Decoders.Load() != 0 {
		t.Fatalf("backend opened %d decoders", b.Decoders.Load())
	}

	// The registry path (video.New then SetOptions) behaves the same.
	d2, _ := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	defer d2.Close()
	d2.(video.Tunable).SetOptions(video.Options{NoPlatform: true})
	if _, err := d2.Decode(media.Sample{Data: aus[0], Key: true}); !errors.Is(err, video.ErrPlatformNotAllowed) {
		t.Fatalf("SetOptions path: %v", err)
	}
	if b.Decoders.Load() != 0 {
		t.Fatal("backend opened")
	}

	// Allowed: the backend decodes.
	d3, _ := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	defer d3.Close()
	if fr, err := d3.Decode(media.Sample{Data: aus[0], Key: true}); err != nil || len(fr) != 1 {
		t.Fatalf("allowed: %v %d", err, len(fr))
	}
	if b.Decoders.Load() != 1 {
		t.Fatal("backend not used when allowed")
	}
}

// fakeGo is a stand-in Go fallback decoder.
type fakeGo struct{ n *int }

func (f fakeGo) Configure([]byte, int, int) error                { return nil }
func (f fakeGo) Decode(media.Sample) ([]*video.Frame, error)     { *f.n++; return nil, nil }
func (f fakeGo) Flush() []*video.Frame                            { return nil }
func (f fakeGo) Close()                                           {}

func TestNoPlatformUsesGoFallback(t *testing.T) {
	b := &hwtest.Backend{ID: "gpu", Caps: []hw.Capability{{Codec: media.CodecVP9, Accel: hw.AccelHardware, Profiles: []int{0}}}}
	setup(t, b)
	n := 0
	hw.SetFallback(media.CodecVP9, func(video.Options) video.Decoder { return fakeGo{&n} })
	t.Cleanup(func() { hw.SetFallback(media.CodecVP9, nil) })
	d, err := hw.NewDecoder(media.CodecVP9, hw.DecoderOptions{Options: video.Options{NoPlatform: true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.(fakeGo); !ok {
		t.Fatalf("NoPlatform VP9 decoder is %T, want the Go fallback", d)
	}
	d.Decode(media.Sample{Data: []byte{1}, Key: true})
	if n != 1 || b.Decoders.Load() != 0 {
		t.Fatalf("go decoded %d, backend opened %d", n, b.Decoders.Load())
	}
}

func TestNoPlatformEncoder(t *testing.T) {
	gpu := &hwtest.Backend{ID: "gpu", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingAnnexB)}
	setup(t, gpu)
	cfg := video.EncoderConfig{Width: 64, Height: 48, FPS: 30, TemporalLayers: 1, NoPlatform: true,
		Fmtp: map[string]string{"profile-level-id": "42e01f", "packetization-mode": "1"}}
	e := hw.NewEncoder(media.CodecH264)
	defer e.Close()
	if err := e.Configure(cfg); !errors.Is(err, video.ErrPlatformNotAllowed) {
		t.Fatalf("H.264 encoder with NoPlatform: %v", err)
	}
	if gpu.Encoders.Load() != 0 {
		t.Fatal("hardware encoder opened")
	}
	// A pure-Go encoder still serves the stream.
	goEnc := &hwtest.Backend{ID: "goenc", Caps: []hw.Capability{{Codec: media.CodecH264, Encode: true, Accel: hw.AccelGo,
		Profiles: []int{66}, MaxTemporalLayers: 1, LowLatency: true}}}
	hw.Register(goEnc)
	e2 := hw.NewEncoder(media.CodecH264)
	defer e2.Close()
	if err := e2.Configure(cfg); err != nil {
		t.Fatalf("go encoder: %v", err)
	}
	if gpu.Encoders.Load() != 0 || goEnc.Encoders.Load() != 1 {
		t.Fatalf("gpu %d go %d", gpu.Encoders.Load(), goEnc.Encoders.Load())
	}
	// Reconfiguring an encoder opened on hardware with NoPlatform moves
	// it off the hardware.
	e3 := hw.NewEncoder(media.CodecH264)
	defer e3.Close()
	cfg.NoPlatform = false
	if err := e3.Configure(cfg); err != nil {
		t.Fatal(err)
	}
	if gpu.Encoders.Load() != 1 {
		t.Fatal("hardware not used when allowed")
	}
	cfg.NoPlatform = true
	if err := e3.Configure(cfg); err != nil || goEnc.Encoders.Load() != 2 {
		t.Fatalf("reconfigure: %v, go encoders %d", err, goEnc.Encoders.Load())
	}
}
