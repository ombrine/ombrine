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
	fails int
}

func (f *flakyOpen) NewDecoder(c hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	if f.fails > 0 {
		f.fails--
		return nil, fmt.Errorf("%w (%w)", video.ErrUnsupported, hw.ErrTransient)
	}
	return f.Backend.NewDecoder(c, cfg)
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
