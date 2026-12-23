//go:build windows

package windows

import (
	"errors"
	"math"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"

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

// TestAudioNotifyClient calls the Go-implemented IMMNotificationClient
// through its vtable, as the device enumerator would.
func TestAudioNotifyClient(t *testing.T) {
	wake, _, _ := procCreateEventW.Call(0, 0, 0, 0)
	defer procCloseHandle.Call(wake)
	s := &AudioStream{wake: wake}
	notifyVtblOnce.Do(initNotifyVtbl)
	n := &notifyClient{vtbl: &notifyVtbl, s: s, devID: "dev-1"}
	this := uintptr(unsafe.Pointer(n))
	var out uintptr
	if hr := comCall(this, 0, uintptr(unsafe.Pointer(&iidIMMNotificationClient)), uintptr(unsafe.Pointer(&out))); hr != sOK || out != this {
		t.Fatalf("QueryInterface: %#x %#x", hr, out)
	}
	if hr := comCall(this, 0, uintptr(unsafe.Pointer(&iidIAudioClient)), uintptr(unsafe.Pointer(&out))); hr != eNoInterface || out != 0 {
		t.Fatalf("QueryInterface(other): %#x", hr)
	}
	same := utf16Ptr("dev-1", 64)
	other := utf16Ptr("dev-2", 64)
	comCall(this, 6, eRender, 1 /* eMultimedia */, uintptr(unsafe.Pointer(other)))
	comCall(this, 6, 1 /* eCapture */, eConsole, uintptr(unsafe.Pointer(other)))
	comCall(this, 6, eRender, eConsole, uintptr(unsafe.Pointer(same)))
	comCall(this, 3, uintptr(unsafe.Pointer(other)), 4)
	comCall(this, 5, uintptr(unsafe.Pointer(other)))
	if s.lostFlag.Load() {
		t.Fatal("lost on an unrelated notification")
	}
	comCall(this, 6, eRender, eConsole, uintptr(unsafe.Pointer(other)))
	if !s.lostFlag.Load() {
		t.Fatal("default device change not reported")
	}
	s.lostFlag.Store(false)
	comCall(this, 3, uintptr(unsafe.Pointer(same)), 4 /* DEVICE_STATE_NOTPRESENT */)
	if !s.lostFlag.Load() {
		t.Fatal("device state change not reported")
	}
	runtime.KeepAlive(n)
}
