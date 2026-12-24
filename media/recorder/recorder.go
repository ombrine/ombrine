// Package recorder is the Go side of MediaRecorder (webapi/mediarecorder.go).
//
// A Recorder consumes the first video track and the first audio track of
// an mstream.Stream (as Chromium's MediaRecorderHandler does) through
// track sinks, encodes them off the producer goroutines on one worker
// goroutine (Opus or 32-bit float PCM audio at 48 kHz, at most two
// channels; VP8, or VP9 / AV1 / H.264 when the encoder registry has an
// encoder, video) and muxes them into WebM / Matroska
// (media/container/webmmux) the way Chromium's WebmMuxer does, or into
// fragmented MP4 (media/container/mp4mux; H.264 + Opus, only with an
// H.264 encoder).
//
// Timing: timestamps are the capture times relative to Start, minus the
// time spent paused (a paused recording has no gap). Audio timestamps
// advance by the encoded sample count from the first chunk after Start or
// Resume.
//
// Output: the muxed bytes accumulate in the recorder until Take. Events
// (EventFirstData, EventData when a timeslice elapsed or the buffer
// reached MaxBuffered, track set changes, all tracks ended, errors,
// EventStopped after Stop) are delivered through the notify callback on
// the worker or a producer goroutine; the caller posts them to its event
// loop and calls Take there. When nothing was taken before Stop, the
// file is finalized (seekable: sizes, Duration, Cues), as Chromium does
// for a recording delivered in one blob.
//
// Memory bounds: at most maxVideoQueue frames (references, not copies)
// and maxAudioQueue of audio wait for the encoder (older frames and
// chunks are dropped); encoded packets wait at most stallWait for the
// other track (maxPackets per track); unretrieved output past
// MaxBuffered asks for a Take (EventData), and past twice that the
// recording fails with ErrBufferFull.
package recorder

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/audio/mix"
	"browser/media/codec/audio/resample"
	"browser/media/codec/video"
	"browser/media/container/mp4mux"
	"browser/media/container/webmmux"
	"browser/media/mstream"

	// the encoders MediaRecorder always has
	_ "browser/media/codec/audio/opus"
	_ "browser/media/codec/video/vp8enc"
)

// DefaultMaxBuffered is the default Config.MaxBuffered.
const DefaultMaxBuffered = 64 << 20

// Encoding parameters.
const (
	sampleRate     = 48000
	frameDuration  = 60 * time.Millisecond // Chromium's Opus frame
	frameSamples   = sampleRate * int(frameDuration/time.Millisecond) / 1000
	defaultKeyDist = 100 // frames between video key frames by default
	maxVideoQueue  = 2
	maxAudioQueue  = time.Second
	maxPackets     = 256
	stallWait      = 300 * time.Millisecond
	headerWait     = time.Second
	tickInterval   = 50 * time.Millisecond
	maxEncodeErrs  = 10
)

// Config configures a recording.
type Config struct {
	Format Format
	// AudioBitrate and VideoBitrate are the target bitrates (bits/s);
	// they are clamped to what the encoders accept.
	AudioBitrate, VideoBitrate int
	// ConstantAudioBitrate selects CBR Opus (audioBitrateMode
	// "constant").
	ConstantAudioBitrate bool
	// KeyFrameInterval / KeyFrameCount force video key frames
	// (videoKeyFrameIntervalDuration / Count); both 0: every 100 frames.
	KeyFrameInterval time.Duration
	KeyFrameCount    int
	// Timeslice > 0 sends EventData once that much time passed since the
	// previous slice and data is waiting.
	Timeslice time.Duration
	// MaxBuffered bounds the output waiting for Take (0 = default).
	MaxBuffered int
	// Done, when closed, aborts the recording without further events
	// (the page went away).
	Done <-chan struct{}
	// NoPlatformVideo: hardware and OS video encoders are not allowed for
	// the page's site (video.EncoderConfig.NoPlatform; ParseFor already
	// refused H.264 for such a site).
	NoPlatformVideo bool
}

// EventKind tells what happened.
type EventKind int

// Events.
const (
	// EventFirstData: the first bytes were muxed (the start event).
	EventFirstData EventKind = iota + 1
	// EventData: a timeslice elapsed or the buffer is full; Take.
	EventData
	// EventTracksAdded / EventTracksRemoved: the stream's track set
	// changed (the recording must stop with an error).
	EventTracksAdded
	EventTracksRemoved
	// EventEnded: every recorded track ended.
	EventEnded
	// EventError: encoding or muxing failed (Err); the worker stopped.
	EventError
	// EventStopped: Stop finished; Take returns the last bytes.
	EventStopped
)

// Event is one notification.
type Event struct {
	Kind EventKind
	Err  error
}

// Errors.
var (
	ErrNoTracks   = errors.New("recorder: no audio or video track")
	ErrBufferFull = errors.New("recorder: recording buffer full")
)

// Recorder records one session (MediaRecorder.start to stop).
type Recorder struct {
	cfg    Config
	stream *mstream.Stream
	notify func(Event)
	start  time.Time

	snapshot map[*mstream.Track]bool
	vin      *videoIn
	ain      *audioIn

	mu          sync.Mutex // guards the fields below and mux
	paused      bool
	pauseAt     time.Time
	pausedTotal time.Duration
	resumeGen   int
	stopping    bool
	failed      bool
	mux         muxer
	firstSent   bool
	dataPending bool
	lastSlice   time.Time
	trackEvent  bool
	endedSent   bool
	liveAtStart int
	endedCount  int

	wake    chan struct{}
	quit    chan struct{}
	done    chan struct{}
	aborted atomic.Bool
}

// Start begins recording stream (its first video and first audio track,
// as cfg.Format says) and calls notify with events (see Event). notify
// must not block.
func Start(stream *mstream.Stream, cfg Config, notify func(Event)) (*Recorder, error) {
	if stream == nil {
		return nil, ErrNoTracks
	}
	var vt, at *mstream.Track
	snap := map[*mstream.Track]bool{}
	for _, t := range stream.Tracks() {
		snap[t] = true
		switch t.Kind() {
		case mstream.Video:
			if vt == nil {
				vt = t
			}
		case mstream.Audio:
			if at == nil {
				at = t
			}
		}
	}
	if (cfg.Format.Video != "") != (vt != nil) || (cfg.Format.Audio != "") != (at != nil) {
		return nil, ErrNotSupported
	}
	if vt == nil && at == nil {
		return nil, ErrNoTracks
	}
	if cfg.MaxBuffered <= 0 {
		cfg.MaxBuffered = DefaultMaxBuffered
	}
	if notify == nil {
		notify = func(Event) {}
	}
	r := &Recorder{cfg: cfg, stream: stream, notify: notify, start: time.Now(), snapshot: snap,
		wake: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{})}
	r.lastSlice = r.start

	var tracks []webmmux.Track
	if vt != nil {
		r.vin = &videoIn{r: r, t: vt, idx: len(tracks), codec: cfg.Format.Video}
		s := vt.Settings()
		r.vin.fps = s.FrameRate
		tracks = append(tracks, webmmux.Track{Video: true, Codec: cfg.Format.Video, Width: s.Width, Height: s.Height})
	}
	if at != nil {
		a, err := newAudioIn(r, at, len(tracks))
		if err != nil {
			return nil, err
		}
		r.ain = a
		tracks = append(tracks, webmmux.Track{Codec: cfg.Format.Audio, SampleRate: sampleRate, Channels: a.ch, CodecPrivate: a.head})
	}
	mux, err := newMuxer(cfg.Format, tracks)
	if err != nil {
		return nil, err
	}
	r.mux = mux
	go r.run()
	if r.vin != nil {
		r.watch(r.vin.t)
		r.vin.t.AddVideoSink(r.vin)
	}
	if r.ain != nil {
		r.watch(r.ain.t)
		r.ain.t.AddAudioSink(r.ain)
	}
	return r, nil
}

// watch counts t if live and reports EventEnded when every counted track
// ended.
func (r *Recorder) watch(t *mstream.Track) {
	if t.ReadyState() != mstream.Live {
		return
	}
	r.mu.Lock()
	r.liveAtStart++
	r.mu.Unlock()
	t.OnEnded(func() {
		r.mu.Lock()
		r.endedCount++
		send := r.endedCount >= r.liveAtStart && !r.endedSent && !r.stopping
		if send {
			r.endedSent = true
		}
		r.mu.Unlock()
		if send {
			r.send(Event{Kind: EventEnded})
		}
	})
}

func (r *Recorder) send(e Event) {
	if !r.aborted.Load() {
		r.notify(e)
	}
}

func (r *Recorder) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// mediaTime maps a capture time to the recording's timeline; ok is false
// while paused or stopping.
func (r *Recorder) mediaTime(captured time.Time) (ts time.Duration, gen int, ok bool) {
	now := time.Now()
	if captured.IsZero() || captured.After(now) || now.Sub(captured) > 2*time.Second {
		captured = now
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paused || r.stopping || r.failed {
		return 0, 0, false
	}
	return max(captured.Sub(r.start)-r.pausedTotal, 0), r.resumeGen, true
}

// Pause stops gathering media; the timeline does not advance while
// paused.
func (r *Recorder) Pause() {
	r.mu.Lock()
	if !r.paused && !r.stopping {
		r.paused, r.pauseAt = true, time.Now()
	}
	r.mu.Unlock()
}

// Resume continues a paused recording.
func (r *Recorder) Resume() {
	r.mu.Lock()
	if r.paused {
		r.paused = false
		r.pausedTotal += time.Since(r.pauseAt)
		r.resumeGen++
	}
	r.mu.Unlock()
}

// Take returns the muxed bytes not taken yet (the caller owns them).
func (r *Recorder) Take() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dataPending = false
	return r.mux.Take()
}

// Pending returns the number of bytes waiting for Take.
func (r *Recorder) Pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mux.Pending()
}

// Stop ends the recording: the sinks are detached, the queued media is
// encoded and the file closed; EventStopped follows (asynchronously).
func (r *Recorder) Stop() {
	r.mu.Lock()
	if r.stopping {
		r.mu.Unlock()
		return
	}
	r.stopping = true
	r.mu.Unlock()
	r.detach()
	close(r.quit)
}

// Abort stops without further events (the page went away).
func (r *Recorder) Abort() {
	r.aborted.Store(true)
	r.Stop()
}

// Wait blocks until the worker exited (tests).
func (r *Recorder) Wait() { <-r.done }

func (r *Recorder) detach() {
	if r.vin != nil {
		r.vin.t.RemoveVideoSink(r.vin)
	}
	if r.ain != nil {
		r.ain.t.RemoveAudioSink(r.ain)
	}
}

// fail stops the recording with err (on the worker).
func (r *Recorder) fail(err error) {
	r.mu.Lock()
	if r.failed {
		r.mu.Unlock()
		return
	}
	r.failed = true
	r.mu.Unlock()
	r.send(Event{Kind: EventError, Err: err})
}

// ---------------------------------------------------------------- worker

func (r *Recorder) run() {
	defer close(r.done)
	defer func() {
		if p := recover(); p != nil {
			r.fail(fmt.Errorf("recorder: internal error: %v", p))
			r.detach()
		}
		if r.vin != nil && r.vin.enc != nil {
			r.vin.enc.Close()
		}
		if r.ain != nil && r.ain.enc != nil {
			r.ain.enc.Close()
		}
	}()
	tick := time.NewTicker(tickInterval)
	defer tick.Stop()
	for {
		select {
		case <-r.wake:
		case <-tick.C:
			r.checkTracks()
		case <-r.cfg.Done:
			r.Abort()
			<-r.quit
			return
		case <-r.quit:
			r.process(true)
			r.mu.Lock()
			r.mux.Close()
			failed := r.failed
			r.mu.Unlock()
			if !failed {
				r.send(Event{Kind: EventStopped})
			}
			return
		}
		r.mu.Lock()
		failed := r.failed
		r.mu.Unlock()
		if failed {
			r.detach()
			// the page's Stop (on the error event), or the page going
			// away first: its error event never runs, and the worker
			// would wait for a Stop that never comes, keeping the page
			select {
			case <-r.quit:
			case <-r.cfg.Done:
			}
			return
		}
		r.process(false)
	}
}

// checkTracks reports a change of the stream's track set (once).
func (r *Recorder) checkTracks() {
	r.mu.Lock()
	if r.trackEvent || r.stopping {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	cur := r.stream.Tracks()
	seen := 0
	added := false
	for _, t := range cur {
		if r.snapshot[t] {
			seen++
		} else {
			added = true
		}
	}
	kind := EventKind(0)
	switch {
	case seen < len(r.snapshot):
		kind = EventTracksRemoved
	case added:
		kind = EventTracksAdded
	}
	if kind == 0 {
		return
	}
	r.mu.Lock()
	r.trackEvent = true
	r.mu.Unlock()
	r.send(Event{Kind: kind})
}

// process encodes the queued media and muxes the packets that are
// ready (all of them when flush).
func (r *Recorder) process(flush bool) {
	if r.ain != nil {
		if err := r.ain.process(flush); err != nil {
			r.fail(err)
			return
		}
	}
	if r.vin != nil {
		if err := r.vin.process(); err != nil {
			r.fail(err)
			return
		}
	}
	r.emit(flush)
}

// emit writes the ready packets in timestamp order and sends the data
// events.
func (r *Recorder) emit(flush bool) {
	now := time.Now()
	var ins []*packetQueue
	if r.vin != nil {
		ins = append(ins, &r.vin.packetQueue)
	}
	if r.ain != nil {
		ins = append(ins, &r.ain.packetQueue)
	}
	r.mu.Lock()
	if !r.mux.HeaderWritten() {
		ready := r.vin == nil || (r.vin.configured && (r.vin.codec != media.CodecH264 || r.vin.private != nil))
		queued := 0
		for _, q := range ins {
			queued += len(q.q)
		}
		if !ready && !flush && now.Sub(r.start) < headerWait && queued < maxPackets {
			r.mu.Unlock()
			return
		}
		if r.vin != nil {
			r.mux.SetVideoSize(r.vin.idx, r.vin.w, r.vin.h)
			if r.vin.private != nil {
				r.mux.SetCodecPrivate(r.vin.idx, r.vin.private)
			}
		}
		r.mux.WriteHeader()
	}
	var err error
	for err == nil {
		var best *packetQueue
		for _, q := range ins {
			if len(q.q) > 0 && (best == nil || q.q[0].ts < best.q[0].ts) {
				best = q
			}
		}
		if best == nil {
			break
		}
		if !flush && len(best.q) < maxPackets {
			wait := false
			for _, q := range ins {
				if q != best && len(q.q) == 0 && !q.stalled(now, r.start) {
					wait = true
				}
			}
			if wait {
				break
			}
		}
		p := best.q[0]
		best.q[0] = packet{}
		best.q = best.q[1:]
		err = r.mux.Write(best.idx, p.ts, p.dur, p.key, p.data)
	}
	var evs []Event
	if r.mux.Written() > 0 && !r.firstSent {
		r.firstSent = true
		evs = append(evs, Event{Kind: EventFirstData})
	}
	pending := r.mux.Pending()
	switch {
	case pending >= 2*r.cfg.MaxBuffered:
		err = ErrBufferFull
	case pending > 0 && !r.dataPending && !r.stopping &&
		(pending >= r.cfg.MaxBuffered || (r.cfg.Timeslice > 0 && now.Sub(r.lastSlice) >= r.cfg.Timeslice)):
		r.dataPending, r.lastSlice = true, now
		evs = append(evs, Event{Kind: EventData})
	}
	r.mu.Unlock()
	for _, e := range evs {
		r.send(e)
	}
	if err != nil {
		r.fail(err)
	}
}

// ---------------------------------------------------------------- muxers

// muxer is what webmmux.Muxer and mp4mux.Muxer have in common.
type muxer interface {
	HeaderWritten() bool
	SetVideoSize(i, w, h int)
	SetCodecPrivate(i int, p []byte)
	WriteHeader()
	Write(i int, pts, dur time.Duration, key bool, data []byte) error
	Take() []byte
	Pending() int
	Written() int64
	Close()
}

func newMuxer(f Format, tracks []webmmux.Track) (muxer, error) {
	if f.Container != MP4 {
		return webmmux.New(f.DocType, tracks)
	}
	var mt []mp4mux.Track
	for _, t := range tracks {
		mt = append(mt, mp4mux.Track{Video: t.Video, Codec: t.Codec, Width: t.Width, Height: t.Height,
			SampleRate: t.SampleRate, Channels: t.Channels, CodecPrivate: t.CodecPrivate})
	}
	return mp4mux.New(mt)
}

// ---------------------------------------------------------------- packets

type packet struct {
	ts, dur time.Duration
	key     bool
	data    []byte
}

// packetQueue holds the encoded packets of one track (worker only).
type packetQueue struct {
	idx  int
	q    []packet
	last time.Time // when the last packet was queued
}

func (q *packetQueue) push(p packet) {
	q.q = append(q.q, p)
	q.last = time.Now()
}

// stalled: the track produced nothing recently, so the others need not
// wait for it.
func (q *packetQueue) stalled(now, start time.Time) bool {
	if q.last.IsZero() {
		return now.Sub(start) >= stallWait
	}
	return now.Sub(q.last) >= stallWait
}

// ---------------------------------------------------------------- video

type videoItem struct {
	f  *video.Frame
	ts time.Duration
}

type videoIn struct {
	packetQueue
	r     *Recorder
	t     *mstream.Track
	codec string
	fps   float64

	mu      sync.Mutex
	pending []videoItem

	// worker state
	enc        video.Encoder
	configured bool
	w, h       int // size in the track header
	srcW, srcH int // frame size the encoder was configured for
	encW, encH int // encoder size (scaled when it refused srcW x srcH)
	scaled     *video.Frame
	frames     int64
	sinceKey   int
	lastKey    time.Duration
	lastTS     time.Duration
	errs       int
	private    []byte // avcC (H.264)
	h264       h264Converter
}

// OnFrame implements mstream.VideoSink (producer goroutine).
func (v *videoIn) OnFrame(f *video.Frame, captured time.Time) {
	if f == nil || f.Width <= 0 || f.Height <= 0 {
		return
	}
	ts, _, ok := v.r.mediaTime(captured)
	if !ok {
		return
	}
	v.mu.Lock()
	if len(v.pending) >= maxVideoQueue {
		copy(v.pending, v.pending[1:])
		v.pending = v.pending[:len(v.pending)-1] // drop the oldest: the encoder is behind
	}
	v.pending = append(v.pending, videoItem{f, ts})
	v.mu.Unlock()
	v.r.signal()
}

func (v *videoIn) take() []videoItem {
	v.mu.Lock()
	defer v.mu.Unlock()
	q := v.pending
	v.pending = nil
	return q
}

func (v *videoIn) bitrate() int {
	return max(75000, min(v.r.cfg.VideoBitrate, 100_000_000))
}

// configure (re)configures the encoder for w x h frames. When the encoder
// refuses that size it tries even sizes, scaled up 1x, 2x, 4x and 8x
// (hardware encoders want even sizes above a minimum).
func (v *videoIn) configure(w, h int) error {
	fps := v.fps
	if fps <= 0 || fps > 240 {
		fps = 30
	}
	br := v.bitrate()
	cands := [][2]int{{w, h}}
	for k := 1; k <= 8; k *= 2 {
		c := [2]int{(w*k + 1) &^ 1, (h*k + 1) &^ 1}
		if c != cands[len(cands)-1] && c[0] <= media.MaxVideoWidth && c[1] <= media.MaxVideoHeight {
			cands = append(cands, c)
		}
	}
	var err error
	for i, c := range cands {
		if i > 0 {
			// the registry's wrapper remembers backends that failed: try
			// the next size on a fresh encoder
			e, nerr := video.NewEncoder(v.codec)
			if nerr != nil {
				return nerr
			}
			v.enc.Close()
			v.enc = e
		}
		cfg := video.EncoderConfig{Width: c[0], Height: c[1], FPS: fps,
			StartBitrate: br, MaxBitrate: br, Threads: min(4, max(1, runtime.NumCPU()/2)), NoPlatform: v.r.cfg.NoPlatformVideo}
		if v.codec == media.CodecH264 {
			// whole access units (no RTP slice size limit), Constrained
			// Baseline level 5.1
			cfg.Fmtp = map[string]string{"packetization-mode": "1", "profile-level-id": "42e033"}
		}
		err = v.enc.Configure(cfg)
		if err == nil {
			v.encW, v.encH = c[0], c[1]
			break
		}
	}
	if err != nil {
		return fmt.Errorf("recorder: video encoder: %w", err)
	}
	if !v.configured {
		v.w, v.h = v.encW, v.encH
	}
	v.srcW, v.srcH = w, h
	v.configured = true
	v.sinceKey = 0
	v.frames = 0
	return nil
}

func (v *videoIn) process() error {
	for _, it := range v.take() {
		if err := v.encode(it); err != nil {
			return err
		}
	}
	return nil
}

func (v *videoIn) encode(it videoItem) error {
	f := it.f
	if f.HighBitDepth() || (f.BitDepth != 0 && f.BitDepth != 8) || f.ChromaShiftX != 1 || f.ChromaShiftY != 1 ||
		f.Width > media.MaxVideoWidth || f.Height > media.MaxVideoHeight {
		return nil // not an I420 frame (the mstream contract): skip it
	}
	if v.enc == nil {
		e, err := video.NewEncoder(v.codec)
		if err != nil {
			return err
		}
		v.enc = e
	}
	if !v.configured || f.Width != v.srcW || f.Height != v.srcH {
		if err := v.configure(f.Width, f.Height); err != nil {
			return err
		}
	}
	if v.encW != f.Width || v.encH != f.Height {
		// the encoder cannot take this size (hardware encoders want even
		// sizes above a minimum): scale into the size it accepted
		if v.scaled == nil || v.scaled.Width != v.encW || v.scaled.Height != v.encH {
			v.scaled = &video.Frame{Width: v.encW, Height: v.encH}
		}
		video.ScaleI420(v.scaled, f, image.Rect(0, 0, f.Width, f.Height), video.ScaleBilinear)
		f = v.scaled
	}
	cfg := v.r.cfg
	force := v.frames == 0
	switch {
	case cfg.KeyFrameCount > 0:
		force = force || v.sinceKey >= cfg.KeyFrameCount
	case cfg.KeyFrameInterval > 0:
		force = force || it.ts-v.lastKey >= cfg.KeyFrameInterval
	default:
		force = force || v.sinceKey >= defaultKeyDist
	}
	ef, err := v.enc.Encode(f, force)
	if err != nil {
		v.errs++
		if v.errs >= maxEncodeErrs {
			return fmt.Errorf("recorder: video encoder: %w", err)
		}
		return nil
	}
	v.errs = 0
	v.frames++
	if ef == nil || len(ef.Data) == 0 {
		return nil // dropped by rate control
	}
	var data []byte
	if v.codec == media.CodecH264 {
		var private []byte
		data, private = v.h264.convert(ef.Data)
		if data == nil {
			return nil
		}
		if v.private == nil && private != nil {
			v.private = private
		}
	} else {
		data = append([]byte(nil), ef.Data...)
	}
	if ef.Key {
		v.sinceKey, v.lastKey = 0, it.ts
	} else {
		v.sinceKey++
	}
	dur := 33 * time.Millisecond
	if d := it.ts - v.lastTS; v.frames > 1 && d > 0 && d < time.Second {
		dur = d
	}
	v.lastTS = it.ts
	v.push(packet{ts: it.ts, dur: dur, key: ef.Key, data: data})
	return nil
}

// ---------------------------------------------------------------- audio

type audioChunk struct {
	data     []float32
	rate, ch int
	ts       time.Duration
	gen      int
	disc     bool // audio before it was dropped: re-anchor
}

type audioIn struct {
	packetQueue
	r    *Recorder
	t    *mstream.Track
	pcm  bool
	ch   int    // encoded channels (1 or 2)
	head []byte // OpusHead

	mu      sync.Mutex
	pending []audioChunk
	queued  time.Duration
	gap     bool

	// worker state
	enc      audio.Encoder
	rs       *resample.Resampler
	rsRate   int
	mixer    *mix.Mixer
	mixIn    int
	conv     []float32
	tmp      []float32
	acc      []float32 // 48 kHz, ch channels
	anchored bool
	gen      int
	ts0      time.Duration
	samples  int64
	out      []byte
}

func newAudioIn(r *Recorder, t *mstream.Track, idx int) (*audioIn, error) {
	a := &audioIn{r: r, t: t, pcm: r.cfg.Format.Audio == media.CodecPCM}
	a.idx = idx
	a.ch = 2
	if n := t.Settings().ChannelCount; n == 1 {
		a.ch = 1
	}
	if a.pcm {
		return a, nil
	}
	enc, err := audio.NewEncoder(media.CodecOpus)
	if err != nil {
		return nil, err
	}
	br := r.cfg.AudioBitrate
	br = max(6000, min(br, 510000))
	if err := enc.Configure(audio.EncoderConfig{SampleRate: sampleRate, Channels: a.ch, Bitrate: br,
		FrameDuration: frameDuration, CBR: r.cfg.ConstantAudioBitrate}); err != nil {
		enc.Close()
		return nil, err
	}
	a.enc = enc
	a.out = make([]byte, 4000)
	pre := max(0, min(enc.Lookahead(), 0xffff))
	h := []byte("OpusHead")
	h = append(h, 1, byte(a.ch))
	h = binary.LittleEndian.AppendUint16(h, uint16(pre))
	h = binary.LittleEndian.AppendUint32(h, sampleRate)
	h = append(h, 0, 0, 0) // output gain 0, mapping family 0
	a.head = h
	return a, nil
}

// OnAudio implements mstream.AudioSink (producer goroutine).
func (a *audioIn) OnAudio(c *mstream.AudioChunk) {
	if c == nil || c.Channels < 1 || c.Channels > media.MaxChannels || c.SampleRate < 3000 || c.SampleRate > media.MaxSampleRate {
		return
	}
	n := len(c.Data) - len(c.Data)%c.Channels
	if n == 0 {
		return
	}
	if lim := c.SampleRate / 10 * c.Channels; n > lim {
		n = lim - lim%c.Channels // a 10 ms chunk; at most 100 ms
	}
	ts, gen, ok := a.r.mediaTime(c.Captured)
	if !ok {
		return
	}
	d := time.Duration(n/c.Channels) * time.Second / time.Duration(c.SampleRate)
	a.mu.Lock()
	for a.queued+d > maxAudioQueue && len(a.pending) > 0 {
		// the encoder is behind: drop the oldest audio
		p := a.pending[0]
		a.queued -= time.Duration(len(p.data)/p.ch) * time.Second / time.Duration(p.rate)
		a.pending[0] = audioChunk{}
		a.pending = a.pending[1:]
		if len(a.pending) > 0 {
			a.pending[0].disc = true
		} else {
			a.gap = true
		}
	}
	a.pending = append(a.pending, audioChunk{data: append([]float32(nil), c.Data[:n]...), rate: c.SampleRate, ch: c.Channels,
		ts: ts, gen: gen, disc: a.gap})
	a.gap = false
	a.queued += d
	a.mu.Unlock()
	a.r.signal()
}

func (a *audioIn) take() []audioChunk {
	a.mu.Lock()
	defer a.mu.Unlock()
	q := a.pending
	a.pending = nil
	a.queued = 0
	return q
}

func (a *audioIn) process(flush bool) error {
	for _, c := range a.take() {
		if !a.anchored || c.gen != a.gen || c.disc {
			if err := a.flushPartial(); err != nil {
				return err
			}
			a.anchored, a.gen, a.ts0, a.samples = true, c.gen, c.ts, 0
		}
		a.appendConverted(c)
		for len(a.acc) >= frameSamples*a.ch {
			if err := a.encodeFrame(a.acc[:frameSamples*a.ch], frameDuration); err != nil {
				return err
			}
			n := copy(a.acc, a.acc[frameSamples*a.ch:])
			a.acc = a.acc[:n]
		}
	}
	if flush {
		return a.flushPartial()
	}
	return nil
}

// flushPartial encodes the incomplete frame, padded with silence.
func (a *audioIn) flushPartial() error {
	if len(a.acc) == 0 {
		return nil
	}
	n := len(a.acc) / a.ch
	dur := time.Duration(n) * time.Second / sampleRate
	for len(a.acc) < frameSamples*a.ch {
		a.acc = append(a.acc, 0)
	}
	err := a.encodeFrame(a.acc[:frameSamples*a.ch], dur)
	a.acc = a.acc[:0]
	return err
}

// appendConverted converts c to a.ch channels at 48 kHz onto a.acc.
func (a *audioIn) appendConverted(c audioChunk) {
	src := c.data
	switch {
	case c.ch == a.ch:
	case a.ch == 1:
		a.conv = a.conv[:0]
		for i := 0; i+c.ch <= len(src); i += c.ch {
			var s float32
			for _, x := range src[i : i+c.ch] {
				s += x
			}
			a.conv = append(a.conv, s/float32(c.ch))
		}
		src = a.conv
	case c.ch == 1:
		a.conv = a.conv[:0]
		for _, x := range src {
			a.conv = append(a.conv, x, x)
		}
		src = a.conv
	default:
		if a.mixer == nil || a.mixIn != c.ch {
			a.mixer, a.mixIn = mix.New(c.ch, audio.DefaultLayout(c.ch), 2, audio.LayoutStereo), c.ch
		}
		if a.mixer == nil {
			return
		}
		a.conv = a.mixer.Mix(a.conv[:0], src)
		src = a.conv
	}
	if c.rate == sampleRate {
		a.acc = append(a.acc, src...)
		return
	}
	if a.rs == nil || a.rsRate != c.rate {
		a.rs, a.rsRate = resample.New(a.ch, c.rate, sampleRate), c.rate
		if a.rs == nil {
			return
		}
	}
	a.tmp = a.rs.Process(a.tmp[:0], src)
	a.acc = append(a.acc, a.tmp...)
}

func (a *audioIn) encodeFrame(pcm []float32, dur time.Duration) error {
	ts := a.ts0 + time.Duration(a.samples)*time.Second/sampleRate
	a.samples += int64(len(pcm) / a.ch)
	if a.pcm {
		data := make([]byte, 4*len(pcm))
		for i, x := range pcm {
			if x != x { // NaN
				x = 0
			}
			binary.LittleEndian.PutUint32(data[4*i:], math.Float32bits(x))
		}
		a.push(packet{ts: ts, dur: dur, key: true, data: data})
		return nil
	}
	n, err := a.enc.Encode(pcm, a.out)
	if err != nil {
		return fmt.Errorf("recorder: audio encoder: %w", err)
	}
	if n <= 2 || n > len(a.out) {
		return nil
	}
	a.push(packet{ts: ts, dur: dur, key: true, data: append([]byte(nil), a.out[:n]...)})
	return nil
}
