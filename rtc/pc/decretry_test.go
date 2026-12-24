package pc_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/vnet"
	"browser/media"
	"browser/media/codec/video"
)

// flakyDecoders replaces the fake video decoder factory: decoder n (from
// 0) fails Configure when failSetup says so, and rejects key frames as
// unsupported (no backend, as the hardware wrapper does) when noBackend
// says so.
type flakyDecoders struct {
	clk       *vnet.Clock
	failSetup func(n int) bool
	noBackend func(n int) bool
	attempts  []decAttempt
	rejected  int // key frames rejected
}

type decAttempt struct {
	at         time.Time
	noPlatform bool
	ok         bool
}

type flakyDecoder struct {
	fake.VideoDecoder
	f          *flakyDecoders
	n          int
	noPlatform bool
}

func (d *flakyDecoder) SetOptions(o video.Options) { d.noPlatform = o.NoPlatform }

func (d *flakyDecoder) Configure(cfg []byte, w, h int) error {
	d.n = len(d.f.attempts)
	bad := d.f.failSetup != nil && d.f.failSetup(d.n)
	d.f.attempts = append(d.f.attempts, decAttempt{at: d.f.clk.Now(), noPlatform: d.noPlatform, ok: !bad})
	if bad {
		return errors.New("decoder busy")
	}
	return d.VideoDecoder.Configure(cfg, w, h)
}

func (d *flakyDecoder) Decode(s media.Sample) ([]*video.Frame, error) {
	if d.f.noBackend != nil && d.f.noBackend(d.n) {
		if !s.Key {
			return nil, video.ErrNeedKeyFrame
		}
		d.f.rejected++
		return nil, fmt.Errorf("%w: no backend decodes it", video.ErrUnsupported)
	}
	return d.VideoDecoder.Decode(s)
}

func installFlakyDec(t *testing.T, m *mediaCall, f *flakyDecoders) *flakyDecoders {
	f.clk = m.w.clk
	video.Register(fake.VideoCodec, func() video.Decoder { return &flakyDecoder{f: f} })
	t.Cleanup(fake.Register)
	return f
}

// TestVideoDecoderSetupRetry: a decoder whose set-up fails is set up
// again after 1 s, then 2 s (not at every frame), and video then flows.
func TestVideoDecoderSetupRetry(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	f := installFlakyDec(t, m, &flakyDecoders{failSetup: func(n int) bool { return n < 2 }})
	m.run(6 * time.Second)
	if len(f.attempts) != 3 {
		t.Fatalf("%d set-up attempts, want 3: %+v", len(f.attempts), f.attempts)
	}
	slack := 50 * time.Millisecond
	for i, want := range []time.Duration{time.Second, 2 * time.Second} {
		got := f.attempts[i+1].at.Sub(f.attempts[i].at)
		if got < want || got > want+slack {
			t.Fatalf("retry %d after %v, want %v", i+1, got, want)
		}
	}
	if a := f.attempts[2]; a.noPlatform || !a.ok {
		t.Fatalf("third attempt %+v, want a hardware-allowed success", a)
	}
	if n := m.sink.Count(); n < 60 {
		t.Fatalf("%d frames decoded after the retry, want ~85", n)
	}
}

// TestVideoDecoderNoBackendRecreated: a decoder that keeps rejecting key
// frames as unsupported (its backends failed to open) is replaced, after
// 4 key frames and the 1 s backoff, and video then flows.
func TestVideoDecoderNoBackendRecreated(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	f := installFlakyDec(t, m, &flakyDecoders{noBackend: func(n int) bool { return n == 0 }})
	m.run(8 * time.Second)
	if len(f.attempts) != 2 || f.rejected != 4 {
		t.Fatalf("%d set-ups, %d key frames rejected; want 2 and 4: %+v", len(f.attempts), f.rejected, f.attempts)
	}
	if n := m.sink.Count(); n < 90 {
		t.Fatalf("%d frames decoded after the decoder was replaced", n)
	}
}

// TestVideoDecoderSoftwareFallbackAndGiveUp: when every set-up fails,
// the backoff is capped at 8 s, a last attempt excludes hardware/OS
// decoders, and then the receiver stops trying for the stream.
func TestVideoDecoderSoftwareFallbackAndGiveUp(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	f := installFlakyDec(t, m, &flakyDecoders{failSetup: func(int) bool { return true }})
	m.run(60 * time.Second)
	if len(f.attempts) != 8 {
		t.Fatalf("%d set-up attempts, want 8: %+v", len(f.attempts), f.attempts)
	}
	slack := 50 * time.Millisecond
	for i, want := range []time.Duration{1, 2, 4, 8, 8, 8, 0} {
		got := f.attempts[i+1].at.Sub(f.attempts[i].at)
		if want *= time.Second; got < want || got > want+slack {
			t.Fatalf("attempt %d after %v, want %v", i+1, got, want)
		}
	}
	for i, a := range f.attempts {
		if a.noPlatform != (i == 7) {
			t.Fatalf("attempt %d noPlatform %v", i, a.noPlatform)
		}
	}
	if n := m.sink.Count(); n != 0 {
		t.Fatalf("%d frames decoded", n)
	}
}
