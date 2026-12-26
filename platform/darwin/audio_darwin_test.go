//go:build darwin && !ios

package darwin

import (
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

// These tests need an audio output device; they skip when OpenAudio
// reports ErrNoAudio (CI machines, VMs without a sound card).

func openTestAudio(t *testing.T, c ptypes.AudioConfig) *AudioStream {
	t.Helper()
	s, err := OpenAudio(c)
	if errors.Is(err, ptypes.ErrNoAudio) {
		t.Skipf("no audio output: %v", err)
	}
	if err != nil {
		t.Fatalf("OpenAudio: %v", err)
	}
	return s
}

func sine(frames, ch, rate int, f float64) []float32 {
	p := make([]float32, frames*ch)
	for i := 0; i < frames; i++ {
		v := float32(0.1 * math.Sin(2*math.Pi*f*float64(i)/float64(rate)))
		for c := 0; c < ch; c++ {
			p[i*ch+c] = v
		}
	}
	return p
}

func TestAudioBadConfig(t *testing.T) {
	for _, c := range []ptypes.AudioConfig{
		{SampleRate: 1000, Channels: 2},
		{SampleRate: 48000, Channels: 0},
		{SampleRate: 48000, Channels: 9},
		{SampleRate: 400000, Channels: 1},
	} {
		if _, err := OpenAudio(c); !errors.Is(err, ptypes.ErrAudioFormat) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestAudioPlayback(t *testing.T) {
	const rate, ch = 48000, 2
	s := openTestAudio(t, ptypes.AudioConfig{SampleRate: rate, Channels: ch})
	defer s.Close()
	if got := s.Config(); got.ChannelMask != 3 || got.TargetLatency <= 0 || got.Name == "" {
		t.Errorf("config defaults: %+v", got)
	}
	if s.Writable() <= 0 {
		t.Fatalf("writable %d", s.Writable())
	}
	if _, err := s.Write([]float32{0}); !errors.Is(err, ptypes.ErrAudioFormat) {
		t.Errorf("partial frame: %v", err)
	}
	// 0.5 s tone; Position must advance at about the nominal rate.
	start := time.Now()
	if n, err := s.Write(sine(rate/2, ch, rate, 440)); n != rate || err != nil {
		t.Fatalf("write %d %v", n, err)
	}
	p1, at1 := s.Position()
	if err := s.Drain(); err != nil {
		t.Fatal(err)
	}
	p2, at2 := s.Position()
	if p2 != rate/2 {
		t.Errorf("played %d of %d after Drain", p2, rate/2)
	}
	if el := time.Since(start); el < 400*time.Millisecond || el > 2*time.Second {
		t.Errorf("0.5 s of audio took %v to drain", el)
	}
	if d := at2.Sub(at1).Seconds(); d > 0.15 {
		r := float64(p2-p1) / d
		if math.Abs(r/rate-1) > 0.1 {
			t.Errorf("clock rate %.0f frames/s (%d frames in %.3f s)", r, p2-p1, d)
		}
	}
	// Idle (underrun): silence must not count.
	time.Sleep(100 * time.Millisecond)
	if p, _ := s.Position(); p != p2 {
		t.Errorf("position moved while idle: %d -> %d", p2, p)
	}
	// Pause holds the position; Resume continues.
	go s.Write(sine(rate/2, ch, rate, 660))
	time.Sleep(150 * time.Millisecond)
	if err := s.Pause(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	a, _ := s.Position()
	time.Sleep(150 * time.Millisecond)
	b, _ := s.Position()
	if a != b || a <= p2 {
		t.Errorf("paused: %d -> %d (base %d)", a, b, p2)
	}
	if err := s.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := s.Drain(); err != nil {
		t.Fatal(err)
	}
	// Flush discards what is queued.
	base, _ := s.Position()
	s.Write(sine(rate/4, ch, rate, 550))
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := s.Drain(); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Position(); p < base || p >= base+rate/4 {
		t.Errorf("after flush played %d of %d", p-base, rate/4)
	}
	if l := s.Latency(); l < 0 || l > time.Second {
		t.Errorf("latency %v", l)
	}
}

func TestAudioCloseUnblocks(t *testing.T) {
	s := openTestAudio(t, ptypes.AudioConfig{SampleRate: 44100, Channels: 1, TargetLatency: 50 * time.Millisecond})
	if err := s.Pause(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := s.Write(make([]float32, 44100)) // blocks: paused, ring full
		if !errors.Is(err, ptypes.ErrAudioClosed) {
			t.Errorf("blocked write: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		time.Sleep(20 * time.Millisecond)
		if err := s.Drain(); !errors.Is(err, ptypes.ErrAudioClosed) {
			t.Errorf("blocked drain: %v", err)
		}
	}()
	time.Sleep(100 * time.Millisecond)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	select {
	case <-s.Done():
	default:
		t.Fatal("Done not closed")
	}
	if !errors.Is(s.Err(), ptypes.ErrAudioClosed) || s.Close() != nil {
		t.Errorf("err %v", s.Err())
	}
	if err := s.Pause(); err == nil {
		t.Error("pause after close succeeded")
	}
	if s.Writable() != 0 {
		t.Error("writable after close")
	}
}

func TestAudioManyStreams(t *testing.T) {
	// Opening and closing repeatedly must not leak callbacks/threads.
	for i := 0; i < 20; i++ {
		s := openTestAudio(t, ptypes.AudioConfig{SampleRate: 22050 + i*1000, Channels: 1 + i%8})
		s.Write(make([]float32, 64*s.Config().Channels))
		s.Close()
	}
}

// TestAudioQueueTimeline logs how the queue's sample time relates to the
// completion-counted Position across pause and flush (diagnostics for
// the Position implementation; it only fails on errors).
func TestAudioQueueTimeline(t *testing.T) {
	const rate = 48000
	s := openTestAudio(t, ptypes.AudioConfig{SampleRate: rate, Channels: 2})
	defer s.Close()
	logPos := func(what string) {
		st, disc, err := s.currentSampleTime()
		p, at := s.Position()
		t.Logf("%-14s sampleTime=%9.0f disc=%v err=%v played=%6d (at %v ago) latency=%v", what, st, disc, err, p, time.Since(at).Round(time.Millisecond), s.Latency())
	}
	logPos("open")
	time.Sleep(100 * time.Millisecond)
	logPos("idle 100ms")
	go s.Write(sine(rate, 2, rate, 440))
	for i := 0; i < 5; i++ {
		time.Sleep(50 * time.Millisecond)
		logPos("playing")
	}
	s.Pause()
	logPos("paused")
	time.Sleep(100 * time.Millisecond)
	logPos("paused 100ms")
	s.Resume()
	time.Sleep(50 * time.Millisecond)
	logPos("resumed 50ms")
	s.Flush()
	logPos("flushed")
	time.Sleep(50 * time.Millisecond)
	logPos("flushed 50ms")
	s.Drain()
	logPos("drained")
}
