package pc_test

import (
	"errors"
	"testing"
	"time"

	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/vnet"
	"browser/media/codec/video"
)

// flakyEncoders replaces the fake video encoder factory with one whose
// Configure fails while fail says so, recording each attempt.
type flakyEncoders struct {
	clk      *vnet.Clock
	fail     func(n int, c video.EncoderConfig) bool // n counts attempts from 0
	attempts []encAttempt
}

type encAttempt struct {
	at         time.Time
	noPlatform bool
	ok         bool
}

type flakyEncoder struct {
	fake.VideoEncoder
	f *flakyEncoders
}

func (e *flakyEncoder) Configure(c video.EncoderConfig) error {
	n := len(e.f.attempts)
	bad := e.f.fail(n, c)
	e.f.attempts = append(e.f.attempts, encAttempt{at: e.f.clk.Now(), noPlatform: c.NoPlatform, ok: !bad})
	if bad {
		return errors.New("encoder busy")
	}
	return e.VideoEncoder.Configure(c)
}

func installFlaky(t *testing.T, m *mediaCall, fail func(int, video.EncoderConfig) bool) *flakyEncoders {
	f := &flakyEncoders{clk: m.w.clk, fail: fail}
	// newMediaCall registered the fakes; no frame has been encoded yet
	// (the sources run on the virtual clock).
	video.RegisterEncoder(fake.VideoCodec, func() video.Encoder { return &flakyEncoder{f: f} })
	t.Cleanup(fake.Register)
	return f
}

// TestVideoEncoderSetupRetry: transient set-up failures are retried after
// 1 s, then 2 s, and the stream then flows.
func TestVideoEncoderSetupRetry(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	f := installFlaky(t, m, func(n int, _ video.EncoderConfig) bool { return n < 2 })
	m.run(6 * time.Second)
	if len(f.attempts) != 3 {
		t.Fatalf("%d set-up attempts, want 3: %+v", len(f.attempts), f.attempts)
	}
	slack := 50 * time.Millisecond // one frame interval at 30 fps
	for i, want := range []time.Duration{time.Second, 2 * time.Second} {
		got := f.attempts[i+1].at.Sub(f.attempts[i].at)
		if got < want || got > want+slack {
			t.Fatalf("retry %d after %v, want %v", i+1, got, want)
		}
	}
	if f.attempts[2].noPlatform || !f.attempts[2].ok {
		t.Fatalf("third attempt %+v, want a hardware-allowed success", f.attempts[2])
	}
	// About 6 s - 3 s of 30 fps video after the successful set-up.
	if n := m.sink.Count(); n < 60 {
		t.Fatalf("video frames received %d after the retry, want ~85", n)
	}
}

// TestVideoEncoderSoftwareFallback: when every hardware-allowed set-up
// fails, the backoff is capped, attempts are bounded, and the sender
// falls back to a software (NoPlatform) encoder.
func TestVideoEncoderSoftwareFallback(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	f := installFlaky(t, m, func(_ int, c video.EncoderConfig) bool { return !c.NoPlatform })
	m.run(36 * time.Second)
	if len(f.attempts) != 8 {
		t.Fatalf("%d set-up attempts, want 7 hardware + 1 software: %+v", len(f.attempts), f.attempts)
	}
	slack := 50 * time.Millisecond
	want := []time.Duration{1, 2, 4, 8, 8, 8}
	for i, w := range want {
		got := f.attempts[i+1].at.Sub(f.attempts[i].at)
		if w := w * time.Second; got < w || got > w+slack {
			t.Fatalf("retry %d after %v, want %v", i+1, got, w)
		}
	}
	for i, a := range f.attempts[:7] {
		if a.noPlatform || a.ok {
			t.Fatalf("attempt %d %+v, want a failed hardware-allowed set-up", i, a)
		}
	}
	if a := f.attempts[7]; !a.noPlatform || !a.ok {
		t.Fatalf("last attempt %+v, want the software fallback", a)
	}
	if d := f.attempts[7].at.Sub(f.attempts[6].at); d > slack {
		t.Fatalf("software fallback %v after the last failure, want the next frame", d)
	}
	// Fallback at ~31 s: ~5 s of video by 36 s.
	if n := m.sink.Count(); n < 100 {
		t.Fatalf("video frames received %d after the fallback, want ~150", n)
	}
}

// TestVideoEncoderGivesUp: with no encoder that works (no software
// fallback for the codec), the sender stops trying after a bounded number
// of attempts and the rest of the call goes on.
func TestVideoEncoderGivesUp(t *testing.T) {
	m := newMediaCall(t, vnet.LinkConfig{Delay: 20 * time.Millisecond})
	f := installFlaky(t, m, func(int, video.EncoderConfig) bool { return true })
	audible := m.run(45 * time.Second)
	if len(f.attempts) != 8 {
		t.Fatalf("%d set-up attempts, want 8 then none: %+v", len(f.attempts), f.attempts)
	}
	if n := m.sink.Count(); n != 0 {
		t.Fatalf("%d video frames without an encoder", n)
	}
	if audible < 3700 {
		t.Fatalf("audible 10 ms blocks %d of ~4500: audio stopped with video", audible)
	}
}
