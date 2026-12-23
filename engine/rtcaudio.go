package engine

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"browser/media/mstream"
	"browser/platform"
	"browser/rtc/audiodevice"
	"browser/rtc/audioproc"
)

// The process audio engine for calls (rtc/audiodevice) and echo
// cancellation. Owner: LEAD-PC (WebRTC wiring).
//
// Remote call audio plays through media elements (and Web Audio), like
// every other page audio, so volume, mute, setSinkId and tab muting keep
// their meaning. Echo cancellation therefore works on what the page
// plays: every output stream opened for a page (webHost.OpenAudio) is a
// callStream, which hands the samples it writes (after tab muting) to
// the engine as render reference (AddRenderReference) while a microphone
// with processing is open. Microphones whose constraints ask for
// processing (echoCancellation, noiseSuppression, autoGainControl: on by
// default) are opened through the engine, whose capture loop runs
// rtc/audioproc against that reference.
//
// macOS VoiceProcessingIO cancels echo only of audio it renders itself:
// while such a capture is open (an AudioCapture implementing
// platform.VoiceOutputter, opened with Voice), page output streams move
// to its voice output (OpenVoiceOutput) and back to a normal output when
// it closes; audioproc skips the stages the OS reports
// (Processing() -> audioproc.Config.OS).

var callAudio struct {
	once sync.Once
	e    atomic.Pointer[audiodevice.Engine]

	mu    sync.Mutex
	voice []*callInput // open captures with a voice output
	gen   atomic.Uint64
}

// rtcAudioEngine returns the process audio engine (created on first use;
// it opens no device until a microphone or playout needs one).
func rtcAudioEngine() *audiodevice.Engine {
	callAudio.once.Do(func() {
		callAudio.e.Store(audiodevice.New(audiodevice.Config{
			OpenInput:    openCallInput,
			OpenOutput:   openCallOutput,
			NewProcessor: newCallProcessor,
		}))
	})
	return callAudio.e.Load()
}

// callInput is a platform capture as an audiodevice.Input.
type callInput struct {
	platform.AudioCapture
	vo   platform.VoiceOutputter // nil: none
	once sync.Once
}

func openCallInput(c audiodevice.InputConfig) (audiodevice.Input, error) {
	ac, err := platform.OpenAudioInput(platform.AudioCaptureConfig{DeviceID: c.DeviceID, SampleRate: c.SampleRate,
		Channels: c.Channels, Frames: c.Frames, Voice: c.Voice})
	if err != nil {
		return nil, err
	}
	in := &callInput{AudioCapture: ac}
	if vo, ok := ac.(platform.VoiceOutputter); ok && c.Voice {
		in.vo = vo
		callAudio.mu.Lock()
		callAudio.voice = append(callAudio.voice, in)
		callAudio.mu.Unlock()
		callAudio.gen.Add(1)
	}
	return in, nil
}

// OSProcessing implements audiodevice.OSProcessor.
func (in *callInput) OSProcessing() audiodevice.OSProcessing {
	f := in.Processing()
	return audiodevice.OSProcessing{EchoCancelled: f.EchoCancelled, NoiseSuppressed: f.NoiseSuppressed, GainControlled: f.GainControlled}
}

func (in *callInput) Close() error {
	err := in.AudioCapture.Close()
	in.once.Do(func() {
		if in.vo == nil {
			return
		}
		callAudio.mu.Lock()
		for i, x := range callAudio.voice {
			if x == in {
				callAudio.voice = slices.Delete(callAudio.voice, i, i+1) // zeroes the tail
				if len(callAudio.voice) == 0 {
					callAudio.voice = nil
				}
				break
			}
		}
		callAudio.mu.Unlock()
		callAudio.gen.Add(1)
	})
	return err
}

// voiceOutputter is the open capture whose voice output page audio
// should use (nil: none).
func voiceOutputter() platform.VoiceOutputter {
	callAudio.mu.Lock()
	defer callAudio.mu.Unlock()
	if len(callAudio.voice) == 0 {
		return nil
	}
	return callAudio.voice[len(callAudio.voice)-1].vo
}

func openCallOutput(c audiodevice.OutputConfig) (audiodevice.Output, error) {
	cfg := platform.AudioConfig{SampleRate: c.SampleRate, Channels: c.Channels, TargetLatency: c.TargetLatency, Name: "browser-go call"}
	if vo := voiceOutputter(); vo != nil {
		if s, err := vo.OpenVoiceOutput(cfg); err == nil {
			return s, nil
		}
	}
	return platform.OpenAudio(cfg)
}

func newCallProcessor(c audiodevice.ProcessorConfig) (audiodevice.Processor, error) {
	return audioproc.New(audioproc.Config{SampleRate: c.SampleRate, CaptureChannels: c.CaptureChannels, RenderChannels: c.RenderChannels,
		EchoCancellation: c.EchoCancellation, NoiseSuppression: c.NoiseSuppression, AutoGainControl: c.AutoGainControl, HighPass: c.HighPass,
		OS: audioproc.OSProcessing{EchoCancelled: c.OS.EchoCancelled, NoiseSuppressed: c.OS.NoiseSuppressed, GainControlled: c.OS.GainControlled}})
}

// processedMic opens a microphone through the engine (processing against
// the page's output) and presents it with the settings and capabilities
// of the selection (label, page-visible ids, constraints).
func processedMic(dev platform.DeviceInfo, sel mstream.Selection, c mstream.Constraints) (mstream.Source, error) {
	st := sel.Settings
	src, err := rtcAudioEngine().OpenMicrophone(dev.ID, audiodevice.MicOptions{EchoCancellation: st.EchoCancellation,
		NoiseSuppression: st.NoiseSuppression, AutoGainControl: st.AutoGainControl, SampleRate: 48000, Channels: max(1, st.ChannelCount)})
	if err != nil {
		return nil, err
	}
	in := src.Settings()
	st.DeviceID, st.GroupID = dev.ID, dev.GroupID
	st.SampleRate, st.ChannelCount = in.SampleRate, in.ChannelCount
	if st.SampleSize == 0 {
		st.SampleSize = mstream.DefaultSampleSize
	}
	if st.Latency == 0 {
		st.Latency = mstream.DefaultAudioLatency
	}
	// the engine shares a device between sources: the first opener's
	// processing applies (its settings say what runs)
	st.EchoCancellation, st.NoiseSuppression, st.AutoGainControl = in.EchoCancellation, in.NoiseSuppression, in.AutoGainControl
	caps := src.Capabilities()
	caps.DeviceID, caps.GroupID = dev.ID, dev.GroupID
	caps.SampleSize = mstream.Range{Min: mstream.DefaultSampleSize, Max: mstream.DefaultSampleSize}
	caps.Latency = mstream.Range{Min: st.Latency, Max: st.Latency}
	caps.EchoCancellationModes = []string{"remote-only"}
	return &procMicSource{Source: src, label: dev.Label, settings: st, caps: caps, sel: sel, cons: c}, nil
}

// procMicSource is an engine microphone with the selection's face.
type procMicSource struct {
	mstream.Source
	label    string
	settings mstream.Settings
	caps     mstream.Capabilities
	sel      mstream.Selection
	cons     mstream.Constraints
}

func (s *procMicSource) Label() string                      { return s.label }
func (s *procMicSource) Settings() mstream.Settings         { return s.settings }
func (s *procMicSource) Capabilities() mstream.Capabilities { return s.caps }

// InitialTrack implements mstream.InitialTrackSource.
func (s *procMicSource) InitialTrack() (mstream.Selection, mstream.Constraints, bool) {
	return s.sel, s.cons, true
}

// ---------------------------------------------------------------------------
// Page output streams

// callStream is a page output stream that feeds the echo reference and
// follows the voice output of an open VoiceProcessingIO capture. It
// keeps Position monotonic and its own Done across a switch of the
// underlying stream.
type callStream struct {
	cfg platform.AudioConfig

	mu     sync.Mutex
	cur    platform.AudioStream
	voice  bool   // cur is a voice output
	gen    uint64 // callAudio.gen when cur was chosen
	base   int64  // frames played by the streams before cur
	paused bool
	closed bool
	err    error
	done   chan struct{}
}

// openNormalAudio opens a page output stream that is not a voice output
// (tests replace it).
var openNormalAudio = platform.OpenAudioOrSilent

// openPageAudio opens a page output stream (the silent fallback when no
// device exists); warn reports that fallback.
func openPageAudio(cfg platform.AudioConfig) (platform.AudioStream, error, error) {
	gen := callAudio.gen.Load()
	if vo := voiceOutputter(); vo != nil {
		if s, err := vo.OpenVoiceOutput(cfg); err == nil {
			return newCallStream(cfg, s, true, gen), nil, nil
		}
	}
	s, warn, err := openNormalAudio(cfg)
	if err != nil {
		return nil, nil, err
	}
	return newCallStream(cfg, s, false, gen), warn, nil
}

func newCallStream(cfg platform.AudioConfig, s platform.AudioStream, voice bool, gen uint64) *callStream {
	cs := &callStream{cfg: cfg, cur: s, voice: voice, gen: gen, done: make(chan struct{})}
	go cs.watch(s)
	return cs
}

// watch ends the callStream when its current stream ends on its own
// (device lost), unless that stream was replaced or was a voice output
// (the next Write moves to a normal output).
func (s *callStream) watch(cur platform.AudioStream) {
	<-cur.Done()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.cur != cur || s.voice {
		return
	}
	s.err = cur.Err()
	if s.err == nil {
		s.err = platform.ErrAudioLost
	}
	s.closed = true
	close(s.done)
}

// switchLocked replaces cur (voice: by the capture's voice output, else a
// normal output); false leaves cur as it is.
func (s *callStream) switchLocked(voice bool) bool {
	var ns platform.AudioStream
	if voice {
		vo := voiceOutputter()
		if vo == nil {
			return false
		}
		var err error
		if ns, err = vo.OpenVoiceOutput(s.cfg); err != nil {
			return false
		}
	} else {
		var err error
		if ns, _, err = openNormalAudio(s.cfg); err != nil {
			return false
		}
	}
	old := s.cur
	f, _ := old.Position()
	s.base += f
	s.cur, s.voice = ns, voice
	if s.paused {
		_ = ns.Pause()
	}
	go old.Close()
	go s.watch(ns)
	return true
}

func (s *callStream) Write(p []float32) (int, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, platform.ErrAudioClosed
	}
	if g := callAudio.gen.Load(); g != s.gen {
		s.gen = g
		want := voiceOutputter() != nil
		if want != s.voice {
			s.switchLocked(want)
		}
	}
	cur, voice := s.cur, s.voice
	s.mu.Unlock()
	if !voice {
		if e := callAudio.e.Load(); e != nil && e.WantsReference() {
			e.AddRenderReference(p, s.cfg.SampleRate, s.cfg.Channels)
		}
	}
	n, err := cur.Write(p)
	if err != nil && voice && s.isCur(cur) {
		// the voice output ended with its capture: continue on a
		// normal output
		s.mu.Lock()
		ok := !s.closed && s.cur == cur && s.switchLocked(false)
		cur = s.cur
		s.mu.Unlock()
		if ok {
			m, err2 := cur.Write(p[n:])
			return n + m, err2
		}
	}
	return n, err
}

func (s *callStream) isCur(c platform.AudioStream) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur == c && !s.closed
}

func (s *callStream) current() platform.AudioStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

func (s *callStream) Writable() int { return s.current().Writable() }

func (s *callStream) Position() (int64, time.Time) {
	s.mu.Lock()
	cur, base := s.cur, s.base
	s.mu.Unlock()
	f, at := cur.Position()
	return base + f, at
}

func (s *callStream) Latency() time.Duration { return s.current().Latency() }

func (s *callStream) Pause() error {
	s.mu.Lock()
	s.paused = true
	cur := s.cur
	s.mu.Unlock()
	return cur.Pause()
}

func (s *callStream) Resume() error {
	s.mu.Lock()
	s.paused = false
	cur := s.cur
	s.mu.Unlock()
	return cur.Resume()
}

func (s *callStream) Flush() error { return s.current().Flush() }
func (s *callStream) Drain() error { return s.current().Drain() }

func (s *callStream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.done)
	cur := s.cur
	s.mu.Unlock()
	return cur.Close()
}

func (s *callStream) Done() <-chan struct{} { return s.done }

func (s *callStream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if s.closed {
		return platform.ErrAudioClosed
	}
	return s.cur.Err()
}

func (s *callStream) Config() platform.AudioConfig { return s.current().Config() }
