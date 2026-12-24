package engine

import (
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/brand"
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
// macOS VoiceProcessingIO cancels echo only of audio it renders itself,
// and on the macOS VM an ordinary output open in the same process (even
// idle) stopped its cancellation altogether. So while such a capture is
// open (an AudioCapture implementing platform.VoiceOutputter, opened with
// Voice), all of the process's playback goes through its voice outputs,
// which the platform mixes into the unit's render bus: opening the
// capture moves every page output stream (media, Web Audio, paused ones
// too) onto a voice output at once, closing its normal output; new
// streams open on a voice output. Before the capture closes, the streams
// that play move back to normal outputs, carrying their unplayed audio
// (paused ones move when they play again: no output is opened for a
// stream that plays nothing). audioproc skips the stages the OS reports
// (Processing() -> audioproc.Config.OS).

var callAudio struct {
	once sync.Once
	e    atomic.Pointer[audiodevice.Engine]

	mu      sync.Mutex
	voice   []*callInput // open captures with a voice output
	streams map[*callStream]struct{}
	gen     atomic.Uint64
}

// Lock order: callStream.mu before callAudio.mu (never take a stream's
// lock while holding callAudio.mu).

// addVoice registers an open VoiceProcessingIO capture and moves every
// page output stream onto a voice output.
func addVoice(in *callInput) {
	callAudio.mu.Lock()
	callAudio.voice = append(callAudio.voice, in)
	callAudio.mu.Unlock()
	callAudio.gen.Add(1)
	moveStreams()
}

// removeVoice unregisters a capture before it closes (no stream may pick
// its voice output any more) and moves the streams that play through it
// to another capture's voice output, else back to normal outputs.
func removeVoice(in *callInput) {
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
	moveStreams()
}

// moveStreams puts every open page stream on the output it should use
// now (callStream.followLocked).
func moveStreams() {
	callAudio.mu.Lock()
	list := make([]*callStream, 0, len(callAudio.streams))
	for s := range callAudio.streams {
		list = append(list, s)
	}
	callAudio.mu.Unlock()
	for _, s := range list {
		s.mu.Lock()
		if !s.closed {
			s.followLocked()
		}
		s.mu.Unlock()
	}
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
		addVoice(in)
	}
	return in, nil
}

// OSProcessing implements audiodevice.OSProcessor.
func (in *callInput) OSProcessing() audiodevice.OSProcessing {
	f := in.Processing()
	ec := f.EchoCancelled
	if in.vo != nil {
		// VoiceProcessingIO cancels only what its voice outputs render.
		// Every page stream is on one, unless the platform refused it
		// (its limit): such a stream plays normally and feeds our
		// reference, so our canceller stays on for it (its reference is
		// silent while every stream is on a voice output).
		ec = false
	}
	return audiodevice.OSProcessing{EchoCancelled: ec, NoiseSuppressed: f.NoiseSuppressed, GainControlled: f.GainControlled}
}

func (in *callInput) Close() error {
	// Unregister and move the playing streams off its voice outputs
	// first: none may pick a voice output of a capture being closed, and
	// their queued audio continues on the new output.
	in.once.Do(func() {
		if in.vo != nil {
			removeVoice(in)
		}
	})
	return in.AudioCapture.Close()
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
	cfg := platform.AudioConfig{SampleRate: c.SampleRate, Channels: c.Channels, TargetLatency: c.TargetLatency, Name: brand.Name + " call"}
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
	ps := &procMicSource{Source: src, label: dev.Label, settings: st, caps: caps, sel: sel, cons: c}
	src.OnEnded(ps.ended) // the device was lost or the engine closed
	return ps, nil
}

// procMicSource is an engine microphone with the selection's face. It
// keeps its own end: the engine's sources do not run their OnEnded
// callbacks when stopped, but the capture registry (capture.go) learns
// from them that the device is closed, or the microphone indicator
// would stay on after the page stopped its tracks.
type procMicSource struct {
	mstream.Source
	label    string
	settings mstream.Settings
	caps     mstream.Capabilities
	sel      mstream.Selection
	cons     mstream.Constraints

	endMu   sync.Mutex
	done    bool
	onEnded []func()
}

// Stop releases the microphone and ends the source.
func (s *procMicSource) Stop() {
	s.Source.Stop()
	s.ended()
}

// OnEnded implements mstream.Source: fn runs once when the source ends
// (at once if it has).
func (s *procMicSource) OnEnded(fn func()) {
	s.endMu.Lock()
	if s.done {
		s.endMu.Unlock()
		fn()
		return
	}
	s.onEnded = append(s.onEnded, fn)
	s.endMu.Unlock()
}

func (s *procMicSource) ended() {
	s.endMu.Lock()
	if s.done {
		s.endMu.Unlock()
		return
	}
	s.done = true
	fns := s.onEnded
	s.onEnded = nil
	s.endMu.Unlock()
	for _, fn := range fns {
		fn()
	}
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
// underlying stream, and carries the audio written to the old stream but
// not yet played over to the new one (or, beyond what it kept, counts it
// as played), so a media clock comparing Position with what it wrote
// does not fall behind at each switch.
type callStream struct {
	cfg platform.AudioConfig

	mu      sync.Mutex
	cur     platform.AudioStream
	vo      platform.VoiceOutputter // the capture whose voice output cur is (nil: a normal output)
	gen     uint64                  // callAudio.gen when cur was chosen
	base    int64                   // content frames played (or dropped) before cur
	written int64                   // frames queued into cur
	tail    []float32               // the last frames written (ring; nil until a switch may happen)
	tailAt  int                     // ring write index (samples)
	tailN   int                     // valid samples in the ring
	paused  bool
	closed  bool
	err     error
	done    chan struct{}
}

// keepTail: whether page streams keep their unplayed tail for a switch
// (only VoiceProcessingIO captures cause switches; tests set it).
var keepTail = runtime.GOOS == "darwin"

// tailDur bounds the carried tail: more than a VoiceProcessingIO slice
// (4096 frames) plus a normal output's buffer.
const tailDur = 300 * time.Millisecond

// openNormalAudio opens a page output stream that is not a voice output
// (tests replace it).
var openNormalAudio = platform.OpenAudioOrSilent

// openPageAudio opens a page output stream (the silent fallback when no
// device exists); warn reports that fallback.
func openPageAudio(cfg platform.AudioConfig) (platform.AudioStream, error, error) {
	gen := callAudio.gen.Load()
	if vo := voiceOutputter(); vo != nil {
		if s, err := vo.OpenVoiceOutput(cfg); err == nil {
			return newCallStream(cfg, s, vo, gen), nil, nil
		}
		// The platform refused another voice output (its limit): this
		// stream plays normally and feeds the engine's echo reference
		// (callInput.OSProcessing keeps our canceller on for it).
	}
	s, warn, err := openNormalAudio(cfg)
	if err != nil {
		return nil, nil, err
	}
	return newCallStream(cfg, s, nil, gen), warn, nil
}

func newCallStream(cfg platform.AudioConfig, s platform.AudioStream, vo platform.VoiceOutputter, gen uint64) *callStream {
	cs := &callStream{cfg: cfg, cur: s, vo: vo, gen: gen, done: make(chan struct{})}
	callAudio.mu.Lock()
	if callAudio.streams == nil {
		callAudio.streams = map[*callStream]struct{}{}
	}
	callAudio.streams[cs] = struct{}{}
	callAudio.mu.Unlock()
	go cs.watch(s)
	if callAudio.gen.Load() != gen {
		// a capture opened or closed while this stream was being opened
		cs.mu.Lock()
		cs.followLocked()
		cs.mu.Unlock()
	}
	return cs
}

// forget drops a closed stream from the registry.
func (s *callStream) forget() {
	callAudio.mu.Lock()
	delete(callAudio.streams, s)
	callAudio.mu.Unlock()
}

// followLocked moves s to the output it should use now: it stays on the
// voice output of a capture still open (moving would take the echo
// reference from that capture), else takes the newest capture's voice
// output, else a normal output. A paused stream on the voice output of a
// closed capture stays there until it plays again (Resume, Write): no
// output is opened for a stream that plays nothing.
func (s *callStream) followLocked() {
	s.gen = callAudio.gen.Load()
	if s.vo != nil && voiceOpen(s.vo) {
		return
	}
	want := voiceOutputter()
	if want == s.vo {
		return
	}
	if want == nil && s.paused {
		return
	}
	if !s.switchLocked(want) && want != nil && s.vo != nil {
		s.switchLocked(nil) // no voice output to be had: off the closed capture's
	}
}

// watch ends the callStream when its current stream ends on its own
// (device lost), unless that stream was replaced or was a voice output
// (the next Write moves to a normal output).
func (s *callStream) watch(cur platform.AudioStream) {
	<-cur.Done()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.cur != cur || s.vo != nil {
		return
	}
	s.err = cur.Err()
	if s.err == nil {
		s.err = platform.ErrAudioLost
	}
	s.closed = true
	close(s.done)
	go s.forget()
}

// switchLocked replaces cur by vo's voice output (vo nil: a normal
// output); false leaves cur as it is.
func (s *callStream) switchLocked(vo platform.VoiceOutputter) bool {
	var ns platform.AudioStream
	var err error
	if vo != nil {
		ns, err = vo.OpenVoiceOutput(s.cfg)
	} else {
		ns, _, err = openNormalAudio(s.cfg)
	}
	if err != nil {
		return false
	}
	old := s.cur
	played, _ := old.Position()
	if s.paused {
		_ = ns.Pause()
	}
	// The frames queued into old but not played go to ns first, as far
	// as the ring kept them and ns takes them without blocking; the rest
	// is skipped content, counted as played.
	ch := max(1, s.cfg.Channels)
	unplayed := max(s.written-played, 0)
	carry := min(unplayed, int64(s.tailN/ch), int64(max(ns.Writable(), 0)))
	var carried int64
	if carry > 0 {
		n, _ := ns.Write(s.tailFrames(int(carry)))
		carried = int64(n / ch)
	}
	s.base += played + unplayed - carried
	s.written = carried
	s.cur, s.vo = ns, vo
	go old.Close()
	go s.watch(ns)
	return true
}

// tailFrames returns the last n frames of the ring, in order.
func (s *callStream) tailFrames(n int) []float32 {
	k := n * max(1, s.cfg.Channels)
	out := make([]float32, k)
	start := s.tailAt - k
	if start < 0 {
		start += len(s.tail)
		c := copy(out, s.tail[start:])
		copy(out[c:], s.tail[:s.tailAt])
	} else {
		copy(out, s.tail[start:s.tailAt])
	}
	return out
}

// keptLocked records p (queued into cur) in the ring.
func (s *callStream) keptLocked(p []float32) {
	if !keepTail {
		return
	}
	ch := max(1, s.cfg.Channels)
	if s.tail == nil {
		s.tail = make([]float32, max(int(tailDur*time.Duration(s.cfg.SampleRate)/time.Second), 1)*ch)
	}
	if len(p) > len(s.tail) {
		p = p[len(p)-len(s.tail):]
	}
	for len(p) > 0 {
		c := copy(s.tail[s.tailAt:], p)
		p = p[c:]
		s.tailAt = (s.tailAt + c) % len(s.tail)
		s.tailN = min(s.tailN+c, len(s.tail))
	}
}

// voiceGone reports whether err says the output itself ended (its
// capture closed or the device went away), not a caller error.
func voiceGone(err error) bool {
	return errors.Is(err, platform.ErrAudioClosed) || errors.Is(err, platform.ErrAudioLost)
}

func (s *callStream) Write(p []float32) (int, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, platform.ErrAudioClosed
	}
	if callAudio.gen.Load() != s.gen {
		s.followLocked()
	}
	s.mu.Unlock()
	total := 0
	for attempt := 0; ; attempt++ {
		s.mu.Lock()
		cur, vo := s.cur, s.vo
		s.mu.Unlock()
		if vo == nil {
			if e := callAudio.e.Load(); e != nil && e.WantsReference() {
				e.AddRenderReference(p, s.cfg.SampleRate, s.cfg.Channels)
			}
		}
		n, err := cur.Write(p)
		total += n
		ch := max(1, s.cfg.Channels)
		s.mu.Lock()
		if s.cur == cur {
			s.written += int64(n / ch)
			s.keptLocked(p[:n])
		} else {
			s.base += int64(n / ch) // queued into a stream replaced meanwhile: skipped
		}
		if err != nil && voiceGone(err) && s.cur != cur && !s.closed && attempt < 2 {
			// cur was replaced (and closed) while this Write was blocked
			// on it: the rest goes to the new output
			s.mu.Unlock()
			p = p[n:]
			continue
		}
		if err == nil || vo == nil || !voiceGone(err) || attempt == 2 || s.closed || s.cur != cur {
			s.mu.Unlock()
			return total, err
		}
		// The voice output ended with its capture: continue on the
		// voice output of another open capture, else a normal output.
		want := voiceOutputter()
		if want == vo {
			want = nil
		}
		ok := (want != nil && s.switchLocked(want)) || s.switchLocked(nil)
		s.gen = callAudio.gen.Load()
		s.mu.Unlock()
		if !ok {
			return total, err
		}
		p = p[n:]
	}
}

// voiceOpen reports whether vo belongs to a capture still open.
func voiceOpen(vo platform.VoiceOutputter) bool {
	callAudio.mu.Lock()
	defer callAudio.mu.Unlock()
	for _, in := range callAudio.voice {
		if in.vo == vo {
			return true
		}
	}
	return false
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
	if !s.closed && (callAudio.gen.Load() != s.gen || (s.vo != nil && !voiceOpen(s.vo))) {
		s.followLocked() // left on a closed capture's voice output while paused
	}
	cur := s.cur
	s.mu.Unlock()
	return cur.Resume()
}

func (s *callStream) Flush() error {
	cur := s.current()
	err := cur.Flush()
	s.mu.Lock()
	if s.cur == cur { // nothing queued is left to carry over
		s.written, _ = cur.Position()
		s.tailN = 0
	}
	s.mu.Unlock()
	return err
}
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
	s.forget()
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
