package hw_test

import (
	"errors"
	"fmt"
	"testing"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
)

// flakyOpen fails its first fails opens with a transient error (the media
// helper restarting or busy).
type flakyOpen struct {
	*hwtest.Backend
	fails    int
	encFails int
	cfgFails int
}

func (f *flakyOpen) NewDecoder(c hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	if f.fails > 0 {
		f.fails--
		return nil, fmt.Errorf("%w (%w)", video.ErrUnsupported, hw.ErrTransient)
	}
	return f.Backend.NewDecoder(c, cfg)
}

func (f *flakyOpen) NewEncoder(c hw.Capability) (video.Encoder, error) {
	if f.encFails > 0 {
		f.encFails--
		return nil, fmt.Errorf("%w (%w)", video.ErrUnsupported, hw.ErrTransient)
	}
	e, err := f.Backend.NewEncoder(c)
	if err != nil {
		return nil, err
	}
	if f.cfgFails > 0 {
		return &flakyCfgEncoder{Encoder: e, f: f}, nil
	}
	return e, nil
}

type flakyCfgEncoder struct {
	video.Encoder
	f *flakyOpen
}

func (e *flakyCfgEncoder) Configure(c video.EncoderConfig) error {
	if e.f.cfgFails > 0 {
		e.f.cfgFails--
		return fmt.Errorf("%w (%w)", video.ErrUnsupported, hw.ErrTransient)
	}
	return e.Encoder.Configure(c)
}

func setupFlaky(t *testing.T, fails int) *flakyOpen {
	t.Helper()
	f := &flakyOpen{Backend: &hwtest.Backend{ID: "flaky", Caps: hwtest.H264Caps(hw.AccelHardware, hw.FramingAnnexB)}, fails: fails}
	hw.ResetRegistry()
	hw.Register(f)
	t.Cleanup(hw.ResetRegistry)
	return f
}

// A transient open failure does not rule the backend out for the stream:
// the next key frame tries again (H.264 has no Go fallback, so before
// this a stream stayed black for good).
func TestTransientOpenRetried(t *testing.T) {
	f := setupFlaky(t, 2)
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	aus, _ := pcmStream(32, 32, 1, 1)
	for i := 0; i < 2; i++ {
		if _, err := d.Decode(media.Sample{Data: aus[0], Key: true}); !errors.Is(err, hw.ErrTransient) {
			t.Fatalf("key frame %d: %v, want the transient error", i, err)
		}
	}
	if _, err := d.Decode(media.Sample{Data: aus[0], Key: true}); err != nil {
		t.Fatalf("third key frame: %v", err)
	}
	if f.Decoders.Load() != 1 {
		t.Errorf("%d decoders opened", f.Decoders.Load())
	}
}

// Transient failures are retried a bounded number of times.
func TestTransientOpenBounded(t *testing.T) {
	f := setupFlaky(t, 100)
	d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	aus, _ := pcmStream(32, 32, 1, 1)
	for i := 0; i < 10; i++ {
		d.Decode(media.Sample{Data: aus[0], Key: true})
	}
	if tried := 100 - f.fails; tried != 4 {
		t.Errorf("backend tried %d times, want 4 (3 transient retries, then ruled out)", tried)
	}
}

// A transient encoder open or Configure failure does not rule the backend
// out for the session: later Configure or Encode calls retry it.
func TestTransientEncoderOpenRetried(t *testing.T) {
	f := setupFlaky(t, 0)
	f.encFails = 1
	f.cfgFails = 1
	e := hw.NewEncoder(media.CodecH264)
	defer e.Close()
	cfg := video.EncoderConfig{Width: 32, Height: 32, FPS: 30, StartBitrate: 200_000,
		Fmtp: map[string]string{"packetization-mode": "1"}}
	// First Configure hits transient NewEncoder failure; second hits transient Configure failure.
	for i := 0; i < 2; i++ {
		if err := e.Configure(cfg); !errors.Is(err, hw.ErrTransient) {
			t.Fatalf("Configure %d: %v, want transient error", i, err)
		}
	}
	// Third attempt (via Encode, since Configure already recorded cfg) succeeds.
	fr := video.NewI420(32, 32)
	ef, err := e.Encode(fr, true)
	if err != nil || ef == nil {
		t.Fatalf("Encode after transient open failures: ef=%v err=%v", ef, err)
	}
	if f.Encoders.Load() != 2 { // 1 failed Configure + 1 succeeded
		t.Errorf("%d encoders opened, want 2", f.Encoders.Load())
	}
}

// Transient encoder open failures are bounded like decoder open failures.
func TestTransientEncoderOpenBounded(t *testing.T) {
	f := setupFlaky(t, 0)
	f.encFails = 100
	e := hw.NewEncoder(media.CodecH264)
	defer e.Close()
	cfg := video.EncoderConfig{Width: 32, Height: 32, FPS: 30, StartBitrate: 200_000,
		Fmtp: map[string]string{"packetization-mode": "1"}}
	for i := 0; i < 10; i++ {
		_ = e.Configure(cfg)
	}
	if tried := 100 - f.encFails; tried != 4 {
		t.Errorf("encoder backend tried %d times, want 4 (3 transient retries, then ruled out)", tried)
	}
}
