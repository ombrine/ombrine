package fake

import (
	"math"
	"sync"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media/codec/video"
	"browser/media/mstream"
)

// sourceBase is the sink bookkeeping shared by the fake sources.
type sourceBase struct {
	mu      sync.Mutex
	label   string
	vsinks  map[mstream.VideoSink]mstream.Wants
	asinks  map[mstream.AudioSink]struct{}
	ended   bool
	muted   bool
	onEnded []func()
	onMuted []func(bool)
}

func (s *sourceBase) Label() string { return s.label }
func (s *sourceBase) Remote() bool  { return false }

func (s *sourceBase) AddVideoSink(k mstream.VideoSink, w mstream.Wants) {
	s.mu.Lock()
	if s.vsinks == nil {
		s.vsinks = map[mstream.VideoSink]mstream.Wants{}
	}
	s.vsinks[k] = w
	s.mu.Unlock()
}

func (s *sourceBase) RemoveVideoSink(k mstream.VideoSink) {
	s.mu.Lock()
	delete(s.vsinks, k)
	s.mu.Unlock()
}

func (s *sourceBase) AddAudioSink(k mstream.AudioSink) {
	s.mu.Lock()
	if s.asinks == nil {
		s.asinks = map[mstream.AudioSink]struct{}{}
	}
	s.asinks[k] = struct{}{}
	s.mu.Unlock()
}

func (s *sourceBase) RemoveAudioSink(k mstream.AudioSink) {
	s.mu.Lock()
	delete(s.asinks, k)
	s.mu.Unlock()
}

func (s *sourceBase) Apply(c mstream.Constraints) error { return nil }

func (s *sourceBase) OnEnded(fn func()) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		fn()
		return
	}
	s.onEnded = append(s.onEnded, fn)
	s.mu.Unlock()
}

func (s *sourceBase) OnMuted(fn func(bool)) {
	s.mu.Lock()
	s.onMuted = append(s.onMuted, fn)
	s.mu.Unlock()
}

// SetMuted simulates the device delivering nothing (muted) or resuming.
func (s *sourceBase) SetMuted(m bool) {
	s.mu.Lock()
	s.muted = m
	fns := append([]func(bool){}, s.onMuted...)
	s.mu.Unlock()
	for _, fn := range fns {
		fn(m)
	}
}

// end marks the source ended and runs the callbacks once.
func (s *sourceBase) end() bool {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return false
	}
	s.ended = true
	fns := s.onEnded
	s.onEnded = nil
	s.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
	return true
}

// VideoSource is a synthetic camera (mstream.Source) driven by a virtual
// clock: after Start it produces Width x Height I420 frames at FPS on the
// goroutine advancing the clock. Each frame carries the frame counter as a
// marker (ReadMarker) and a moving bar, so encoders see motion.
type VideoSource struct {
	sourceBase
	clk           *vnet.Clock
	Width, Height int
	FPS           float64

	tmu     sync.Mutex
	timer   *vnet.Timer
	counter uint32
}

var _ mstream.Source = (*VideoSource)(nil)

// NewVideoSource returns a stopped synthetic camera (Start begins frames).
func NewVideoSource(clk *vnet.Clock, w, h int, fps float64) *VideoSource {
	if fps <= 0 {
		fps = 30
	}
	s := &VideoSource{clk: clk, Width: w, Height: h, FPS: fps}
	s.label = "fake-camera-0"
	return s
}

// Kind implements mstream.Source.
func (s *VideoSource) Kind() mstream.Kind { return mstream.Video }

// Start begins producing frames (the first one immediately).
func (s *VideoSource) Start() {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	if s.timer != nil {
		return
	}
	s.timer = s.clk.AfterFunc(0, s.tick)
}

func (s *VideoSource) tick() {
	s.mu.Lock()
	ended, muted := s.ended, s.muted
	sinks := make([]mstream.VideoSink, 0, len(s.vsinks))
	for k := range s.vsinks {
		sinks = append(sinks, k)
	}
	s.mu.Unlock()
	if ended {
		return
	}
	s.tmu.Lock()
	n := s.counter
	s.counter++
	interval := time.Duration(float64(time.Second) / s.FPS)
	s.timer = s.clk.AfterFunc(interval, s.tick)
	s.tmu.Unlock()
	if muted || len(sinks) == 0 {
		return
	}
	now := s.clk.Now()
	f := NewI420(s.Width, s.Height, 96)
	f.PTS = time.Duration(n) * interval
	// Moving vertical bar below the marker.
	x0 := int(n*4) % max(s.Width, 1)
	for y := markerBlock * 2; y < s.Height; y++ {
		row := f.Y[y*f.YStride:]
		for x := x0; x < x0+16 && x < s.Width; x++ {
			row[x] = 200
		}
	}
	WriteMarker(f, uint16(n))
	for _, k := range sinks {
		k.OnFrame(f, now)
	}
}

// Frames returns how many frames were produced.
func (s *VideoSource) Frames() uint32 {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	return s.counter
}

// Capabilities implements mstream.Source.
func (s *VideoSource) Capabilities() mstream.Capabilities {
	return mstream.Capabilities{
		DeviceID:  "fake:camera-0",
		Width:     mstream.Range{Min: 1, Max: float64(s.Width)},
		Height:    mstream.Range{Min: 1, Max: float64(s.Height)},
		FrameRate: mstream.Range{Min: 1, Max: s.FPS},
	}
}

// Settings implements mstream.Source.
func (s *VideoSource) Settings() mstream.Settings {
	return mstream.Settings{DeviceID: "fake:camera-0", Width: s.Width, Height: s.Height,
		FrameRate: s.FPS, AspectRatio: float64(s.Width) / float64(max(s.Height, 1))}
}

// Stop implements mstream.Source.
func (s *VideoSource) Stop() {
	s.tmu.Lock()
	if s.timer != nil {
		s.timer.Stop()
	}
	s.tmu.Unlock()
	s.end()
}

// AudioSource is a synthetic microphone (mstream.Source): after Start it
// delivers 10 ms chunks at Rate (48000 by default), mono, every 10 ms of
// virtual time: a 440 Hz tone at -12 dBFS with a 1 kHz burst during the
// first 50 ms of every second (latency and discontinuity marker).
type AudioSource struct {
	sourceBase
	clk  *vnet.Clock
	Rate int

	tmu    sync.Mutex
	timer  *vnet.Timer
	pos    int64 // samples produced
	chunk  []float32
	chunks uint64
}

var _ mstream.Source = (*AudioSource)(nil)

// NewAudioSource returns a stopped synthetic microphone.
func NewAudioSource(clk *vnet.Clock, rate int) *AudioSource {
	if rate <= 0 {
		rate = 48000
	}
	s := &AudioSource{clk: clk, Rate: rate}
	s.label = "fake-mic-0"
	return s
}

// Kind implements mstream.Source.
func (s *AudioSource) Kind() mstream.Kind { return mstream.Audio }

// Start begins producing chunks.
func (s *AudioSource) Start() {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	if s.timer != nil {
		return
	}
	s.timer = s.clk.AfterFunc(10*time.Millisecond, s.tick)
}

// Sample returns sample i of the synthetic signal.
func (s *AudioSource) Sample(i int64) float32 {
	t := float64(i) / float64(s.Rate)
	inSec := i % int64(s.Rate)
	if inSec < int64(s.Rate)/20 {
		return float32(0.25 * math.Sin(2*math.Pi*1000*t))
	}
	return float32(0.25 * math.Sin(2*math.Pi*440*t))
}

func (s *AudioSource) tick() {
	s.mu.Lock()
	ended, muted := s.ended, s.muted
	sinks := make([]mstream.AudioSink, 0, len(s.asinks))
	for k := range s.asinks {
		sinks = append(sinks, k)
	}
	s.mu.Unlock()
	if ended {
		return
	}
	s.tmu.Lock()
	n := s.Rate / 100
	if cap(s.chunk) < n {
		s.chunk = make([]float32, n)
	}
	c := s.chunk[:n]
	for i := range c {
		if muted {
			c[i] = 0
		} else {
			c[i] = s.Sample(s.pos + int64(i))
		}
	}
	s.pos += int64(n)
	s.chunks++
	s.timer = s.clk.AfterFunc(10*time.Millisecond, s.tick)
	s.tmu.Unlock()
	ch := &mstream.AudioChunk{Data: c, SampleRate: s.Rate, Channels: 1, Captured: s.clk.Now().Add(-10 * time.Millisecond)}
	for _, k := range sinks {
		k.OnAudio(ch)
	}
}

// Chunks returns how many 10 ms chunks were produced.
func (s *AudioSource) Chunks() uint64 {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	return s.chunks
}

// Capabilities implements mstream.Source.
func (s *AudioSource) Capabilities() mstream.Capabilities {
	r := float64(s.Rate)
	return mstream.Capabilities{DeviceID: "fake:mic-0", SampleRate: mstream.Range{Min: r, Max: r},
		ChannelCount: mstream.Range{Min: 1, Max: 1}, EchoCancellation: []bool{false}}
}

// Settings implements mstream.Source.
func (s *AudioSource) Settings() mstream.Settings {
	return mstream.Settings{DeviceID: "fake:mic-0", SampleRate: s.Rate, SampleSize: 16, ChannelCount: 1}
}

// Stop implements mstream.Source.
func (s *AudioSource) Stop() {
	s.tmu.Lock()
	if s.timer != nil {
		s.timer.Stop()
	}
	s.tmu.Unlock()
	s.end()
}

// FrameSink collects frames for tests (mstream.VideoSink).
type FrameSink struct {
	mu      sync.Mutex
	Markers []uint16
	Times   []time.Time
	Last    *video.Frame
}

// OnFrame implements mstream.VideoSink.
func (k *FrameSink) OnFrame(f *video.Frame, captured time.Time) {
	m, _ := ReadMarker(f)
	k.mu.Lock()
	k.Markers = append(k.Markers, m)
	k.Times = append(k.Times, captured)
	k.Last = f
	k.mu.Unlock()
}

// MarkerList returns a copy of the markers received so far.
func (k *FrameSink) MarkerList() []uint16 {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]uint16(nil), k.Markers...)
}

// Count returns the frames received.
func (k *FrameSink) Count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.Markers)
}

// AudioCollector collects audio for tests (mstream.AudioSink).
type AudioCollector struct {
	mu      sync.Mutex
	Samples []float32
	Chunks  int
}

// OnAudio implements mstream.AudioSink.
func (k *AudioCollector) OnAudio(c *mstream.AudioChunk) {
	k.mu.Lock()
	k.Samples = append(k.Samples, c.Data...)
	k.Chunks++
	k.mu.Unlock()
}
