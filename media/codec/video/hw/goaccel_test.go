package hw_test

import (
	"errors"
	"fmt"
	"testing"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// fakeVP8 is a VP8 encode backend; its encoders record the calls they get.
type fakeVP8 struct {
	id       string
	cap      hw.Capability
	failOpen bool
	plain    bool // encoders without RequestRecovery/SetSpeed
	last     *recEncoder
}

func (b *fakeVP8) Name() string                    { return b.id }
func (b *fakeVP8) Probe() ([]hw.Capability, error) { return []hw.Capability{b.cap}, nil }
func (b *fakeVP8) NewDecoder(hw.Capability, hw.DecoderConfig) (hw.Decoder, error) {
	return nil, video.ErrUnsupported
}
func (b *fakeVP8) NewEncoder(hw.Capability) (video.Encoder, error) {
	if b.failOpen {
		return nil, fmt.Errorf("%w: fake", video.ErrUnsupported)
	}
	b.last = &recEncoder{speed: -100}
	if b.plain {
		return plainEncoder{b.last}, nil
	}
	return b.last, nil
}

type recEncoder struct {
	cfg       video.EncoderConfig
	keys      []bool
	speed     int
	recovered int
}

func (e *recEncoder) Configure(c video.EncoderConfig) error { e.cfg = c; return nil }
func (e *recEncoder) Encode(f *video.Frame, key bool) (*video.EncodedFrame, error) {
	e.keys = append(e.keys, key)
	return &video.EncodedFrame{Data: []byte{1, 2, 3}, Key: key}, nil
}
func (e *recEncoder) SetRates(int, float64) {}
func (e *recEncoder) Close()                {}
func (e *recEncoder) SetSpeed(s int)        { e.speed = s }
func (e *recEncoder) RequestRecovery()      { e.recovered++ }

// plainEncoder hides the optional methods.
type plainEncoder struct{ e *recEncoder }

func (p plainEncoder) Configure(c video.EncoderConfig) error { return p.e.Configure(c) }
func (p plainEncoder) Encode(f *video.Frame, key bool) (*video.EncodedFrame, error) {
	return p.e.Encode(f, key)
}
func (p plainEncoder) SetRates(int, float64) {}
func (p plainEncoder) Close()                {}

func vp8Cap(a hw.Accel, anySize bool) hw.Capability {
	return hw.Capability{Codec: media.CodecVP8, Encode: true, Accel: a, AnySize: anySize, MaxTemporalLayers: 3}
}

func setupVP8(t *testing.T, bs ...*fakeVP8) {
	t.Helper()
	hw.ResetRegistry()
	for _, b := range bs {
		hw.Register(b)
	}
	t.Cleanup(hw.ResetRegistry)
}

func TestGoBackendIgnoresPolicyAndRanksLast(t *testing.T) {
	gocodec := &fakeVP8{id: "go", cap: vp8Cap(hw.AccelGo, true)}
	os := &fakeVP8{id: "os", cap: vp8Cap(hw.AccelSoftware, false)}
	gpu := &fakeVP8{id: "gpu", cap: vp8Cap(hw.AccelHardware, false)}
	setupVP8(t, gocodec, os, gpu)
	var order []hw.Accel
	for _, c := range hw.Capabilities() {
		order = append(order, c.Accel)
	}
	if fmt.Sprint(order) != "[hardware software go]" {
		t.Errorf("capability order %v", order)
	}
	for _, p := range []hw.Policy{{DisableOSSoftware: true}, {DisableHardware: true, DisableOSSoftware: true}} {
		hw.SetPolicy(p)
		gpu.failOpen = true
		e := hw.NewEncoder(media.CodecVP8)
		if err := e.Configure(video.EncoderConfig{Width: 64, Height: 48}); err != nil {
			t.Fatalf("policy %+v: %v", p, err)
		}
		if gocodec.last == nil || gocodec.last.cfg.Width != 64 {
			t.Fatalf("policy %+v: Go backend not used", p)
		}
		gocodec.last = nil
		e.Close()
	}
}

func TestEncodeSizeFromCapability(t *testing.T) {
	os := &fakeVP8{id: "os", cap: vp8Cap(hw.AccelSoftware, false)}
	setupVP8(t, os)
	for _, c := range []struct {
		w, h int
		ok   bool
	}{{64, 48, true}, {16, 16, true}, {4096, 2160, true}, {99, 61, false}, {14, 16, false}, {4098, 16, false}} {
		err := hw.NewEncoder(media.CodecVP8).Configure(video.EncoderConfig{Width: c.w, Height: c.h})
		if (err == nil) != c.ok || err != nil && !errors.Is(err, video.ErrUnsupported) {
			t.Errorf("OS encoder %dx%d: %v", c.w, c.h, err)
		}
	}
	os.cap.MaxWidth, os.cap.MaxHeight, os.cap.MinWidth, os.cap.MinHeight = 8192, 8192, 64, 64
	setupVP8(t, os)
	for _, c := range []struct {
		w, h int
		ok   bool
	}{{8192, 4320, true}, {48, 64, false}} {
		if err := hw.NewEncoder(media.CodecVP8).Configure(video.EncoderConfig{Width: c.w, Height: c.h}); (err == nil) != c.ok {
			t.Errorf("OS encoder with limits %dx%d: %v", c.w, c.h, err)
		}
	}
	gocodec := &fakeVP8{id: "go", cap: vp8Cap(hw.AccelGo, true)}
	gocodec.cap.MaxWidth, gocodec.cap.MaxHeight = 4096, 4096
	setupVP8(t, gocodec)
	for _, c := range []struct {
		w, h int
		ok   bool
	}{{1, 1, true}, {99, 61, true}, {4097, 16, false}, {0, 16, false}, {16, media.MaxVideoHeight + 1, false}} {
		if err := hw.NewEncoder(media.CodecVP8).Configure(video.EncoderConfig{Width: c.w, Height: c.h}); (err == nil) != c.ok {
			t.Errorf("Go encoder %dx%d: %v", c.w, c.h, err)
		}
	}
	// Reconfiguring to a size the current backend refuses moves to one
	// that takes it.
	os = &fakeVP8{id: "os", cap: vp8Cap(hw.AccelSoftware, false)}
	setupVP8(t, os, gocodec)
	e := hw.NewEncoder(media.CodecVP8)
	if err := e.Configure(video.EncoderConfig{Width: 64, Height: 48}); err != nil || os.last == nil {
		t.Fatalf("OS backend not chosen: %v", err)
	}
	if err := e.Configure(video.EncoderConfig{Width: 63, Height: 47}); err != nil || gocodec.last == nil || gocodec.last.cfg.Width != 63 {
		t.Fatalf("odd size not moved to the Go backend: %v", err)
	}
}

func TestOptionalEncoderMethodsForwarded(t *testing.T) {
	gocodec := &fakeVP8{id: "go", cap: vp8Cap(hw.AccelGo, true)}
	setupVP8(t, gocodec)
	e := hw.NewEncoder(media.CodecVP8)
	ss, ok1 := e.(hw.SpeedSetter)
	rr, ok2 := e.(hw.RecoveryRequester)
	if !ok1 || !ok2 {
		t.Fatal("wrapper lacks SetSpeed/RequestRecovery")
	}
	rr.RequestRecovery() // before Configure: no backend, no panic
	ss.SetSpeed(2)
	if err := e.Configure(video.EncoderConfig{Width: 32, Height: 32}); err != nil {
		t.Fatal(err)
	}
	be := gocodec.last
	if be.speed != 2 {
		t.Errorf("speed set before Configure not applied: %d", be.speed)
	}
	ss.SetSpeed(99)
	if be.speed != hw.SpeedFastest {
		t.Errorf("speed not clamped: %d", be.speed)
	}
	ss.SetSpeed(-7)
	if be.speed != hw.SpeedAuto {
		t.Errorf("auto speed not forwarded: %d", be.speed)
	}
	f := picture(32, 32, 0)
	e.Encode(f, false)
	rr.RequestRecovery()
	e.Encode(f, false)
	if be.recovered != 1 || be.keys[1] {
		t.Errorf("recovery: forwarded %d times, keys %v", be.recovered, be.keys)
	}

	// A backend without RequestRecovery gets a key frame instead.
	plain := &fakeVP8{id: "plain", cap: vp8Cap(hw.AccelSoftware, false), plain: true}
	setupVP8(t, plain)
	e = hw.NewEncoder(media.CodecVP8)
	if err := e.Configure(video.EncoderConfig{Width: 32, Height: 32}); err != nil {
		t.Fatal(err)
	}
	e.(hw.SpeedSetter).SetSpeed(1) // ignored
	e.Encode(f, false)
	e.Encode(f, false)
	e.(hw.RecoveryRequester).RequestRecovery()
	e.Encode(f, false)
	if k := plain.last.keys; fmt.Sprint(k) != "[true false true]" {
		t.Errorf("keys %v", k)
	}
}
