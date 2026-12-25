// Package pipeline is the playback engine behind HTMLMediaElement: it
// opens progressive resources (demuxers from the container registry) or
// takes MSE track buffer readers, runs one decode worker goroutine per
// track with bounded queues of decoded frames and samples, keeps the
// media clock (the audio output's position when there is one, else the
// wall clock), drops late video frames, and feeds the audio output.
//
// Threading: Player methods are called from the page's event loop; the
// workers only touch Player state under its mutex. The loop calls Update
// to advance presentation (pick the frame to show, consume audio without
// an output device) and learn the state; Config.Notify asks for such a
// call from any goroutine.
package pipeline

import (
	"errors"
	"image"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
	"browser/media/support"
)

// AudioStream is the audio output the pipeline writes to (satisfied by
// platform.AudioStream).
type AudioStream interface {
	Write(p []float32) (int, error)
	Position() (framesPlayed int64, at time.Time)
	Pause() error
	Resume() error
	Flush() error
	Close() error
}

// AudioOpener opens an output stream; nil (or an error) means no device:
// the clock then follows the wall clock and audio is decoded and
// discarded in time.
type AudioOpener func(sampleRate, channels int) (AudioStream, error)

// Config configures a Player.
type Config struct {
	// Notify is called from any goroutine when the state changed (the
	// owner posts a task that calls Update). Calls are coalesced until
	// the next Update.
	Notify func()
	// OpenAudio opens the audio output (nil: none).
	OpenAudio AudioOpener
	// Now is the clock (nil: time.Now); tests use a virtual clock.
	Now func() time.Time
	// RealClock marks Now as advancing in real wall-clock time (implicit
	// when Now == nil). Enables the autonomous hardware Surface pacer.
	RealClock bool
	// VideoQueue is the number of decoded frames kept ahead (default 6).
	VideoQueue int
	// AudioAhead is how much decoded audio is kept ahead (default 1s).
	AudioAhead time.Duration
	// DecoderThreads bounds each video decoder's internal workers.
	DecoderThreads int
	// MaxPixels lowers the frame size limit (memory budget), 0 = default.
	MaxPixels int
	// NoPlatformVideo: hardware and OS video decoders are not allowed for
	// the element's site (video.Options.NoPlatform, the per-site hardware
	// video policy); VP8/VP9/AV1 use the Go decoders.
	NoPlatformVideo bool
	// OnPlatformNeeded, if set, is called (decode goroutine) when the
	// video needs a hardware/OS decoder NoPlatformVideo forbids (H.264,
	// HEVC); playback then fails with ErrSrcUnsupported.
	OnPlatformNeeded func(codec string)
}

// Readiness mirrors HTMLMediaElement readyState values.
type Readiness int

const (
	HaveNothing Readiness = iota
	HaveMetadata
	HaveCurrentData
	HaveFutureData
	HaveEnoughData
)

// Error codes (MediaError.code).
const (
	ErrAborted        = 1
	ErrNetwork        = 2
	ErrDecode         = 3
	ErrSrcUnsupported = 4
)

// MediaError is a pipeline failure with its MediaError code.
type MediaError struct {
	Code int
	Msg  string
}

func (e *MediaError) Error() string { return e.Msg }

// DurationInf marks an unknown/unbounded duration (live streams, WebM
// without a duration): the element reports +Infinity.
const DurationInf = time.Duration(math.MaxInt64)

// State is what Update reports.
type State struct {
	Metadata         bool
	Duration         time.Duration // DurationInf when unbounded
	HasVideo         bool
	HasAudio         bool
	Width, Height    int // natural video size
	Ready            Readiness
	Position         time.Duration
	Ended            bool
	Err              *MediaError
	FrameGen         uint64 // changes when the frame to paint changed
	SeekDone         uint64 // last completed seek generation
	Waiting          bool   // playback stalled for lack of data
	NextWake         time.Duration
	Dropped, Decoded int
	// SurfaceLayer is non-zero when the currently shown video frame was
	// presented directly to that hardware Surface layer (no CPU image).
	SurfaceLayer uint32
}

// Frame is a video frame for painting. CurrentFrame returns it with Img
// set (converted from the decoded YUV on first use). When Surface is true
// the frame was rendered directly to a hardware Surface (Img is nil).
type Frame struct {
	Img      *image.RGBA
	PTS, Dur time.Duration
	Surface  bool
	yuv      *video.Frame // decoded frame, owned while shown
	yuvBusy  int          // readers converting yuv outside p.mu
	yuvRel   bool         // release yuv when yuvBusy reaches 0
}

func releaseShownLocked(old *Frame) {
	if old == nil || old.yuv == nil {
		return
	}
	if old.yuvBusy > 0 {
		old.yuvRel = true
		return
	}
	old.yuv.Release()
	old.yuv = nil
}

func acquireYUVLocked(s *Frame) *video.Frame {
	if s == nil || s.yuv == nil || s.yuvRel {
		return nil
	}
	s.yuvBusy++
	return s.yuv
}

func releaseYUVLocked(s *Frame, y *video.Frame) {
	s.yuvBusy--
	if s.yuvBusy == 0 && s.yuvRel {
		y.Release()
		s.yuv = nil
		s.yuvRel = false
	}
}

type vframe struct {
	yuv      *video.Frame
	img      *image.RGBA
	pts, dur time.Duration
}

type vtrack struct {
	r             Reader
	cfg           *media.Track
	dec           video.Decoder
	queue         []*vframe
	eos           bool
	starved       bool
	seekGen       uint64 // seek generation the worker has applied
	ready         bool   // the frame for the seek target was found
	err           error
	decoding      bool
	maxEnd        time.Duration // highest frame end decoded (unknown durations)
	wantLayer     uint32        // requested hardware Surface layer ID (0 = software)
	curLayer      uint32        // active Surface layer ID on dec
	surfaceActive bool          // at least one Surface frame presented for curLayer
	showNext      bool          // present first post-switch frame immediately
	prerollTarget time.Duration // preroll target (p.target on seek, curPos on layer switch)
}

type atrack struct {
	r       Reader
	cfg     *media.Track
	dec     audio.Decoder
	queue   []*audio.Buffer
	queued  time.Duration
	eos     bool
	starved bool
	seekGen uint64
	ready   bool
	end     time.Duration // end time of the last buffer decoded
	maxEnd  time.Duration // highest end decoded (unknown durations)
	err     error

	out      AudioStream
	outRate  int
	outCh    int
	outFail  bool
	reopen   bool  // ReopenAudio: open a new output before the next write
	writing  bool  // a popped buffer is being prepared for Write (not yet in written)
	written  int64 // frames written since the last flush base
	segs     []aseg
	outEnded bool // every decoded sample was written and played
}

type aseg struct {
	frame0 int64
	pts    time.Duration
	rate   float64
}

// Player plays one media resource.
type Player struct {
	cfg  Config
	mu   sync.Mutex
	cond *sync.Cond

	notifyPending atomic.Bool

	v *vtrack
	a *atrack

	metadata bool
	duration time.Duration
	width    int
	height   int

	playing  bool // the element is potentially playing (not paused)
	rate     float64
	volume   float64
	muted    bool
	suspend  bool // decode suspended (hidden, frozen)
	seekGen  uint64
	seekDone uint64
	target   time.Duration

	clockRun    bool
	anchorMedia time.Duration
	anchorWall  time.Time
	position    time.Duration
	waiting     bool
	ended       bool

	shown     *Frame
	sc        *image.RGBA // shown at the painted size (CurrentFrameScaled)
	scOf      *Frame
	scImgs    [liveFrameBuffers]*image.RGBA
	scNext    int
	red       reducer // page loop (CurrentFrameScaled)
	shownSeek uint64  // seek generation of shown
	frameGen  uint64
	dropped   int
	decoded   int

	err          *MediaError
	closed       bool
	done         chan struct{} // closed by Close (wakes a probe waiting for bytes)
	frozen       bool
	progSrc      *ByteSource // progressive resource (nil: MSE)
	dataSeq      uint64
	lastReady    Readiness
	wantLayer    uint32        // pending SetSurfaceLayer before Attach
	realClock    bool          // cfg.Now was nil (wall clock)
	hasRVFC      bool          // page has pending requestVideoFrameCallback callbacks
	pacerStarted bool          // surfacePacer goroutine started
	pacerWake    chan struct{} // wakes surfacePacer
	wg           sync.WaitGroup
}

// New creates a player.
func New(cfg Config) *Player {
	realClock := cfg.Now == nil || cfg.RealClock
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.VideoQueue <= 0 {
		cfg.VideoQueue = 6
	}
	if cfg.AudioAhead <= 0 {
		cfg.AudioAhead = time.Second
	}
	p := &Player{
		cfg:       cfg,
		rate:      1,
		volume:    1,
		done:      make(chan struct{}),
		realClock: realClock,
		pacerWake: make(chan struct{}, 1),
	}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *Player) wakePacer() {
	select {
	case p.pacerWake <- struct{}{}:
	default:
	}
}

func (p *Player) ensureSurfacePacerLocked() {
	if !p.realClock || p.pacerStarted || p.closed {
		return
	}
	p.pacerStarted = true
	p.wg.Add(1)
	go p.surfacePacer()
}

func (p *Player) notify() {
	if p.cfg.Notify != nil && p.notifyPending.CompareAndSwap(false, true) {
		p.cfg.Notify()
	}
}

func (p *Player) wake() {
	p.mu.Lock()
	p.cond.Broadcast()
	p.mu.Unlock()
}

func (p *Player) fail(code int, msg string) {
	p.mu.Lock()
	if p.err == nil && !p.closed {
		p.err = &MediaError{Code: code, Msg: msg}
	}
	p.cond.Broadcast()
	p.mu.Unlock()
	p.notify()
}

// OpenProgressive starts playback of a progressive resource: the
// container is chosen from the MIME type essence (or sniffed), opened as
// soon as enough bytes arrived, and the first playable video and audio
// tracks are selected.
func (p *Player) OpenProgressive(src *ByteSource, mime string) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				p.fail(ErrDecode, "PIPELINE_ERROR_DECODE: internal error")
			}
		}()
		p.probe(src, mime)
	}()
	p.mu.Lock()
	p.progSrc = src
	p.mu.Unlock()
}

func (p *Player) probe(src *ByteSource, mime string) {
	var dm media.Demuxer
	var format *media.ContainerFormat
	wakeCh := make(chan struct{}, 1)
	src.OnData(func() {
		select {
		case wakeCh <- struct{}{}:
		default:
		}
	})
	for {
		p.mu.Lock()
		closed := p.closed
		p.mu.Unlock()
		if closed {
			return
		}
		n, complete := src.Size()
		if format == nil && (n >= 64 || complete) {
			format = media.SniffContainer(src.Head(4096))
			if format == nil {
				format = support.ContainerFor(mime)
			}
			if format == nil || format.Open == nil {
				if src.Err() != nil && n == 0 {
					p.fail(ErrNetwork, "MEDIA_ELEMENT_ERROR: Network error")
				} else {
					p.fail(ErrSrcUnsupported, "MEDIA_ELEMENT_ERROR: Format error")
				}
				return
			}
		}
		if format != nil {
			d, err := format.Open(src)
			if err == nil {
				dm = d
				break
			}
			if !errors.Is(err, media.ErrNeedMore) || complete {
				if src.Err() != nil && n == 0 {
					p.fail(ErrNetwork, "MEDIA_ELEMENT_ERROR: Network error")
				} else {
					p.fail(ErrSrcUnsupported, "DEMUXER_ERROR_COULD_NOT_OPEN: "+err.Error())
				}
				return
			}
		}
		if complete && n == 0 {
			if src.Err() != nil {
				p.fail(ErrNetwork, "MEDIA_ELEMENT_ERROR: Network error")
			} else {
				p.fail(ErrSrcUnsupported, "MEDIA_ELEMENT_ERROR: Empty src attribute")
			}
			return
		}
		select {
		case <-wakeCh:
		case <-p.done: // closed while a stalled source sends nothing
			return
		}
	}
	tracks := dm.Tracks()
	var vt, at *media.Track
	for i := range tracks {
		t := &tracks[i]
		switch t.Kind {
		case media.KindVideo:
			if vt == nil && support.TrackPlayable(t) {
				vt = t
			}
		case media.KindAudio:
			if at == nil && support.TrackPlayable(t) {
				at = t
			}
		}
	}
	if vt == nil && at == nil {
		p.fail(ErrSrcUnsupported, "DEMUXER_ERROR_NO_SUPPORTED_STREAMS")
		return
	}
	var vr, ar Reader
	first := true
	mk := func(t *media.Track) Reader {
		d := dm
		if !first {
			var err error
			d, err = format.Open(src)
			if err != nil {
				return nil
			}
		}
		first = false
		return newDemuxReader(d, t, src)
	}
	if vt != nil {
		vr = mk(vt)
	}
	if at != nil {
		ar = mk(at)
	}
	dur := dm.Duration()
	if dur <= 0 {
		dur = DurationInf
	}
	p.Attach(vr, vt, ar, at, dur)
}

// Attach starts playback from track readers (MSE, or after probing).
// Either reader may be nil. duration is DurationInf when unknown.
func (p *Player) Attach(vr Reader, vcfg *media.Track, ar Reader, acfg *media.Track, duration time.Duration) {
	p.mu.Lock()
	if p.closed || p.metadata {
		p.mu.Unlock()
		return
	}
	if vr != nil && vcfg != nil {
		p.v = &vtrack{r: vr, cfg: vcfg, wantLayer: p.wantLayer}
		p.width, p.height = naturalSize(vcfg)
		vr.SetWake(p.dataWake)
	}
	if ar != nil && acfg != nil {
		p.a = &atrack{r: ar, cfg: acfg}
		ar.SetWake(p.dataWake)
	}
	p.duration = duration
	p.metadata = true
	// position the readers at the current target (0 or a pending seek)
	p.seekGen++
	gen := p.seekGen
	if p.v != nil {
		p.wg.Add(1)
		go p.videoWorker(p.v, gen)
	}
	if p.a != nil {
		p.wg.Add(1)
		go p.audioWorker(p.a, gen)
	}
	p.mu.Unlock()
	p.notify()
}

func naturalSize(t *media.Track) (int, int) {
	w, h := t.Width, t.Height
	if t.DisplayWidth > 0 && t.DisplayHeight > 0 {
		w, h = t.DisplayWidth, t.DisplayHeight
	}
	if w < 0 || h < 0 || w > media.MaxVideoWidth || h > media.MaxVideoHeight {
		return 0, 0
	}
	return w, h
}

// SetDuration updates the duration (MediaSource duration changes).
// ReopenAudio makes the audio output open a new stream (through
// Config.OpenAudio) before its next write, e.g. when the element's audio
// was routed into a Web Audio graph; it also retries a failed device.
func (p *Player) ReopenAudio() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if a := p.a; a != nil {
		a.reopen = true
		if a.outFail {
			a.outFail = false
		}
		p.cond.Broadcast()
	}
}

// DecodedEnd returns the highest media time decoded so far (a lower
// bound of the buffered data when the resource size is unknown).
func (p *Player) DecodedEnd() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	end := time.Duration(0)
	if p.v != nil {
		end = max(end, p.v.maxEnd)
	}
	if p.a != nil {
		end = max(end, p.a.maxEnd)
	}
	return end
}

func (p *Player) SetDuration(d time.Duration) {
	p.mu.Lock()
	p.duration = d
	p.mu.Unlock()
	p.notify()
}

// Close stops every worker and releases decoders and the audio output.
func (p *Player) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	close(p.done)
	p.cond.Broadcast()
	var out AudioStream
	if p.a != nil {
		out = p.a.out
	}
	p.mu.Unlock()
	if out != nil {
		// A Write on a paused output blocks once its buffer is full and
		// returns only when the output closes (the element was paused, or
		// its page hidden, while audioOut was writing): close it before
		// waiting for the workers, or the wait never ends and keeps the
		// player, the output and the page that owns them.
		out.Close()
	}
	go func() {
		p.wg.Wait()
		p.mu.Lock()
		if p.a != nil && p.a.out != nil {
			p.a.out.Close()
			p.a.out = nil
		}
		v, a := p.v, p.a
		p.mu.Unlock()
		if v != nil {
			if v.dec != nil {
				v.dec.Close()
			}
			v.r.Close()
		}
		if a != nil {
			if a.dec != nil {
				a.dec.Close()
			}
			a.r.Close()
		}
	}()
}

// ---------------------------------------------------------------------------
// Control (event loop)

// Play marks the element potentially playing (the clock runs once enough
// data is decoded).
func (p *Player) Play() {
	p.mu.Lock()
	p.playing = true
	if p.lastReady >= HaveEnoughData && p.seekDone == p.seekGen && !p.ended {
		p.startClockLocked(p.cfg.Now())
	}
	p.cond.Broadcast()
	p.mu.Unlock()
	p.notify()
}

// Pause stops the clock.
func (p *Player) Pause() {
	p.mu.Lock()
	now := p.cfg.Now()
	p.stopClockLocked(now)
	p.playing = false
	p.cond.Broadcast()
	p.mu.Unlock()
}

// Seek moves the playback position; the frame and audio at t are decoded
// before State.SeekDone reports the returned generation.
func (p *Player) Seek(t time.Duration) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t < 0 {
		t = 0
	}
	p.stopClockLocked(p.cfg.Now())
	p.target = t
	p.position = t
	p.anchorMedia = t
	p.ended = false
	p.seekGen++
	if p.v != nil {
		p.v.ready = false
		p.v.eos = false
	}
	if p.a != nil {
		p.a.ready = false
		p.a.eos = false
		p.a.outEnded = false
		// the output still holds (and may still be writing) audio of
		// the old position until the audio goroutine flushes it: the
		// clock must not map played frames through the old segments
		// (it follows the wall clock from the target meanwhile)
		p.a.segs = nil
	}
	if !p.metadata {
		p.seekDone = p.seekGen
	}
	p.cond.Broadcast()
	p.wakePacer()
	gen := p.seekGen
	go p.notify()
	return gen
}

// SetRate sets the playback rate (0, or clamped to [0.0625, 16]).
func (p *Player) SetRate(r float64) {
	p.mu.Lock()
	now := p.cfg.Now()
	running := p.clockRun
	p.stopClockLocked(now)
	if r <= 0 || math.IsNaN(r) || math.IsInf(r, 0) {
		r = 0
	} else {
		r = max(0.0625, min(16, r))
	}
	p.rate = r
	if running {
		p.startClockLocked(now)
	}
	p.wakePacer()
	p.mu.Unlock()
}

// SetVolume sets the output gain.
func (p *Player) SetVolume(v float64, muted bool) {
	p.mu.Lock()
	p.volume, p.muted = v, muted
	p.mu.Unlock()
}

// SetSuspended stops (or restarts) video decoding without changing the
// playback state (hidden pages: audio-less video).
func (p *Player) SetSuspended(s bool) {
	p.mu.Lock()
	if p.suspend == s {
		p.mu.Unlock()
		return
	}
	p.suspend = s
	if !s && p.v != nil && p.metadata {
		// resume decoding at the current position
		t := p.clockLocked(p.cfg.Now())
		p.target = t
		p.seekGen++
		p.v.ready, p.v.eos = false, false
		if p.a != nil {
			p.a.ready, p.a.eos, p.a.outEnded = false, false, false
		}
		p.stopClockLocked(p.cfg.Now())
		p.anchorMedia = t
	}
	p.cond.Broadcast()
	p.mu.Unlock()
	p.notify()
}

// SetFrozen stops every worker and the clock (bfcache, frozen pages).
func (p *Player) SetFrozen(f bool) {
	p.mu.Lock()
	p.frozen = f
	p.suspend = f
	if f {
		p.stopClockLocked(p.cfg.Now())
		p.playing = false
	}
	p.cond.Broadcast()
	p.mu.Unlock()
}

// CurrentFrame returns the frame to paint (nil before the first).
//
// Frames are converted to RGBA when first asked for here or by
// CurrentFrameScaled (page loop, like Update, which releases the decoded
// planes of a frame it replaces), not by the decode worker: frames that
// are dropped or only painted small are never converted at full size.
func (p *Player) CurrentFrame() *Frame {
	p.mu.Lock()
	s := p.shown
	if s == nil || s.Img != nil {
		p.mu.Unlock()
		return s
	}
	y := acquireYUVLocked(s)
	p.mu.Unlock()
	if y == nil {
		return s
	}
	img := convert(y)
	p.mu.Lock()
	if s.Img == nil {
		s.Img = img
	}
	releaseYUVLocked(s, y)
	p.mu.Unlock()
	return s
}

// SetSurfaceLayer directs the video track to decode directly to hardware
// Surface layerID (>0) or back to CPU YUV frames (0).
func (p *Player) SetSurfaceLayer(layerID uint32) {
	p.mu.Lock()
	p.wantLayer = layerID
	if layerID != 0 {
		p.ensureSurfacePacerLocked()
	}
	if p.v != nil && p.v.wantLayer != layerID {
		p.v.wantLayer = layerID
		if layerID == 0 {
			p.v.surfaceActive = false
		}
		p.cond.Broadcast()
		p.wakePacer()
	}
	p.mu.Unlock()
}

// SetHasRVFC tells the player whether script has pending
// requestVideoFrameCallback callbacks that need page-loop wakeups on
// hardware Surface frames.
func (p *Player) SetHasRVFC(has bool) {
	p.mu.Lock()
	p.hasRVFC = has
	p.mu.Unlock()
}

// HardwareLayer reports the active hardware Surface layer ID and whether
// at least one hardware frame has been presented on it.
func (p *Player) HardwareLayer() (uint32, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.v == nil || p.v.curLayer == 0 || !p.v.surfaceActive || p.shown == nil || !p.shown.Surface {
		return 0, false
	}
	return p.v.curLayer, true
}

// VideoDecoderImpl reports the active video decoder implementation name
// and hardware flag ("" before the first decoded frame).
func (p *Player) VideoDecoderImpl() (string, bool) {
	p.mu.Lock()
	var dec video.Decoder
	if p.v != nil {
		dec = p.v.dec
	}
	p.mu.Unlock()
	if r, ok := dec.(video.ImplementationReporter); ok {
		return r.Implementation()
	}
	return "", false
}

// HasCurrentFrame reports whether CurrentFrame would return a frame,
// without converting one.
func (p *Player) HasCurrentFrame() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shown != nil && (p.shown.Img != nil || p.shown.yuv != nil || p.shown.Surface)
}

// HasSoftwareFrame reports whether the shown frame has pixels
// (CurrentFrame converts it): false before the first frame and while a
// frame presented to a hardware Surface layer is shown, as right after
// SetSurfaceLayer(0) until the first CPU frame is shown.
func (p *Player) HasSoftwareFrame() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shown != nil && !p.shown.Surface && (p.shown.Img != nil || p.shown.yuv != nil)
}

// CurrentFrameScaled returns the shown frame converted straight to w x h
// pixels (the size it is painted at), or CurrentFrame's image when w x h
// is the display size or an enlargement past maxScaleUpArea (left to the
// painter). The image stays valid until two later scaled frames were
// converted.
func (p *Player) CurrentFrameScaled(w, h int) *image.RGBA {
	p.mu.Lock()
	s := p.shown
	if s == nil {
		p.mu.Unlock()
		return nil
	}
	if s.yuv == nil || s.yuvRel {
		img := s.Img
		p.mu.Unlock()
		return img
	}
	dw, dh := displaySize(s.yuv)
	if w <= 0 || h <= 0 || w == dw && h == dh || (w > dw || h > dh) && !scaleUp(w, h) {
		p.mu.Unlock()
		if f := p.CurrentFrame(); f != nil {
			return f.Img
		}
		return nil
	}
	if p.scOf == s && p.sc != nil && p.sc.Rect.Dx() == w && p.sc.Rect.Dy() == h {
		img := p.sc
		p.mu.Unlock()
		return img
	}
	img := p.scImgs[p.scNext]
	y := acquireYUVLocked(s)
	p.mu.Unlock()
	if y == nil {
		return nil
	}
	if img == nil || img.Rect.Dx() != w || img.Rect.Dy() != h {
		img = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	video.ToRGBAScaled(img, img.Rect, p.red.reduce(y, w, h))
	p.mu.Lock()
	if p.shown == s {
		p.scImgs[p.scNext] = img
		p.scNext = (p.scNext + 1) % liveFrameBuffers
		p.sc, p.scOf = img, s
	}
	releaseYUVLocked(s, y)
	p.mu.Unlock()
	return img
}

// Position returns the current playback position (as of now).
func (p *Player) Position() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.clockLocked(p.cfg.Now())
}

// ---------------------------------------------------------------------------
// Clock

func (p *Player) clockLocked(now time.Time) time.Duration {
	if !p.clockRun {
		return p.anchorMedia
	}
	if t, ok := p.audioClockLocked(now); ok {
		return t
	}
	d := now.Sub(p.anchorWall)
	if d < 0 {
		d = 0
	}
	return p.anchorMedia + time.Duration(float64(d)*p.rate)
}

// audioClockLocked maps the output's played frames to media time.
func (p *Player) audioClockLocked(now time.Time) (time.Duration, bool) {
	a := p.a
	if a == nil || a.out == nil || len(a.segs) == 0 || a.outEnded || a.outRate <= 0 {
		return 0, false
	}
	played, at := a.out.Position()
	if !at.IsZero() {
		if d := now.Sub(at); d > 0 && d < 200*time.Millisecond {
			played += int64(d.Seconds() * float64(a.outRate))
		}
	}
	if played > a.written {
		played = a.written
	}
	var s *aseg
	for i := len(a.segs) - 1; i >= 0; i-- {
		if a.segs[i].frame0 <= played {
			s = &a.segs[i]
			break
		}
	}
	if s == nil {
		return p.anchorMedia, true
	}
	t := s.pts + time.Duration(float64(played-s.frame0)/float64(a.outRate)*s.rate*float64(time.Second))
	if t < p.anchorMedia {
		t = p.anchorMedia
	}
	return t, true
}

func (p *Player) startClockLocked(now time.Time) {
	if p.clockRun {
		return
	}
	p.clockRun = true
	p.anchorWall = now
	if a := p.a; a != nil && a.out != nil {
		a.out.Resume()
	}
	p.cond.Broadcast()
	p.wakePacer()
}

func (p *Player) stopClockLocked(now time.Time) {
	if !p.clockRun {
		return
	}
	p.anchorMedia = p.clockLocked(now)
	p.clockRun = false
	if a := p.a; a != nil && a.out != nil {
		a.out.Pause()
	}
}

// ---------------------------------------------------------------------------
// Hardware Surface pacing (autonomous of the page event loop)

const surfaceLookahead = 40 * time.Millisecond

type surfAction struct {
	yuv    *video.Frame
	render bool
	delay  time.Duration
}

func execSurfActions(acts []surfAction) {
	for _, a := range acts {
		if a.yuv != nil {
			a.yuv.Present(a.render, a.delay)
		}
	}
}

// advanceSurfaceLocked pops due hardware Surface frames from v.queue and
// returns the OpPresent actions to run outside p.mu.
func (p *Player) advanceSurfaceLocked(t time.Duration) (acts []surfAction, firstOrMeta bool, nextDelay time.Duration) {
	v := p.v
	if v == nil || v.seekGen != p.seekGen {
		return nil, false, 0
	}
	fresh := p.shownSeek != p.seekGen || v.showNext
	prerolling := false
	for len(v.queue) > 0 {
		f := v.queue[0]
		if f.yuv == nil || !f.yuv.IsSurface() {
			break
		}
		if fresh && !v.ready && !v.eos {
			prerolling = true // pushLocked wakes the pacer
			break
		}
		var surfDelay time.Duration
		if !fresh {
			if !p.clockRun {
				break
			}
			surfDelay = time.Duration(float64(f.pts-t) / math.Max(p.rate, 0.0625))
			if surfDelay > surfaceLookahead {
				break
			}
			if surfDelay < 0 {
				surfDelay = 0
			}
		}
		if !fresh && len(v.queue) > 1 && v.queue[1].pts <= t {
			p.dropped++
			v.queue = v.queue[1:]
			acts = append(acts, surfAction{yuv: f.yuv, render: false})
			f.yuv = nil
			p.cond.Broadcast()
			continue
		}
		v.queue = v.queue[1:]
		p.cond.Broadcast()
		w, h := displaySize(f.yuv)
		acts = append(acts, surfAction{yuv: f.yuv, render: true, delay: surfDelay})
		f.yuv = nil
		releaseShownLocked(p.shown)
		wasActive := v.surfaceActive
		p.shown = &Frame{PTS: f.pts, Dur: f.dur, Surface: true}
		v.surfaceActive = v.curLayer != 0
		p.shownSeek = p.seekGen
		v.showNext = false
		p.frameGen++
		fresh = false
		if !wasActive && v.surfaceActive {
			firstOrMeta = true
		}
		if w > 0 && h > 0 && (p.width == 0 || p.height == 0) {
			p.width, p.height = w, h
			firstOrMeta = true
		}
	}
	if !prerolling && len(v.queue) > 0 && p.clockRun && v.queue[0].yuv != nil && v.queue[0].yuv.IsSurface() {
		d := time.Duration(float64(v.queue[0].pts-t)/math.Max(p.rate, 0.0625)) - surfaceLookahead/2
		if d < 2*time.Millisecond {
			d = 2 * time.Millisecond
		}
		nextDelay = d
	}
	return acts, firstOrMeta, nextDelay
}

// surfacePacer presents hardware Surface frames on the audio/wall clock
// without blocking on the page event loop (JS, layout, or paint stalls).
func (p *Player) surfacePacer() {
	defer p.wg.Done()
	defer p.guardWorker("surface-pacer")
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()
	for {
		p.mu.Lock()
		if p.closed || p.err != nil {
			p.mu.Unlock()
			return
		}
		want := p.wantLayer
		if p.v != nil {
			want = p.v.wantLayer
		}
		if want == 0 && (p.v == nil || p.v.curLayer == 0) {
			// software mode: Update presents any Surface frame left
			// over; SetSurfaceLayer or the worker starts a new pacer
			p.pacerStarted = false
			p.mu.Unlock()
			return
		}
		var acts []surfAction
		var firstOrMeta, needNotify bool
		var nextDelay time.Duration
		if v := p.v; v != nil && v.curLayer != 0 && v.seekGen == p.seekGen && len(v.queue) > 0 && (p.clockRun || p.shownSeek != p.seekGen || v.showNext) {
			now := p.cfg.Now()
			t := p.clockLocked(now)
			if p.metadata && p.duration != DurationInf && p.duration > 0 && t > p.duration {
				t = p.duration
			}
			acts, firstOrMeta, nextDelay = p.advanceSurfaceLocked(t)
			if len(acts) > 0 {
				needNotify = firstOrMeta || p.seekDone != p.seekGen || p.lastReady < HaveEnoughData || p.hasRVFC
			}
		}
		p.mu.Unlock()

		execSurfActions(acts)
		if needNotify {
			p.notify()
		}

		if nextDelay > 0 {
			if nextDelay > 50*time.Millisecond {
				nextDelay = 50 * time.Millisecond
			}
			timer.Reset(nextDelay)
			select {
			case <-timer.C:
			case <-p.pacerWake:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			case <-p.done:
				return
			}
		} else {
			select {
			case <-p.pacerWake:
			case <-p.done:
				return
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Update (event loop)

// Update advances presentation to now and returns the state.
func (p *Player) Update() State {
	p.notifyPending.Store(false)
	var surfActs []surfAction
	defer func() { execSurfActions(surfActs) }()
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.Now()
	t := p.clockLocked(now)
	if p.metadata && p.duration != DurationInf && p.duration > 0 && t > p.duration {
		t = p.duration
	}
	p.position = t
	var next time.Duration = -1

	seekPending := p.seekDone != p.seekGen
	if seekPending && p.metadata {
		vOK := p.v == nil || p.v.seekGen == p.seekGen && (p.v.ready || p.v.eos || p.v.err != nil)
		aOK := p.a == nil || p.a.seekGen == p.seekGen && (p.a.ready || p.a.eos || p.a.err != nil)
		// as Chromium, a seek completes once the renderers prerolled
		// (enough decoded at the target), or at the end of the data
		if vOK && aOK && (p.enoughLocked() || p.drainingLocked()) {
			p.seekDone = p.seekGen
			seekPending = false
		}
	}

	// video: show the latest frame due at t; frames overtaken before
	// being shown are dropped. Right after a seek the worker keeps only
	// the frame for the target at the head of the queue. Hardware Surface
	// frames are released slightly ahead (surfaceLookahead) with an exact
	// render delay so SurfaceFlinger latches them on VSYNC without jitter.
	if v := p.v; v != nil && v.seekGen == p.seekGen {
		var surfNext time.Duration
		// (the running pacer presents a layer's frames alone: two
		// presenters could send OpPresent out of order)
		pacer := p.pacerStarted && v.curLayer != 0
		if !pacer && len(v.queue) > 0 && v.queue[0].yuv != nil && v.queue[0].yuv.IsSurface() {
			surfActs, _, surfNext = p.advanceSurfaceLocked(t)
		}
		fresh := p.shownSeek != p.seekGen || v.showNext
		// back from a Surface, which has no pixels: show the preroll's
		// frames as they come rather than nothing until the target
		noPixels := v.showNext && p.shown != nil && p.shown.Surface
		for len(v.queue) > 0 {
			f := v.queue[0]
			if f.yuv != nil && f.yuv.IsSurface() {
				break
			}
			if fresh && !v.ready && !v.eos && !noPixels {
				break
			}
			if !fresh && f.pts > t {
				break
			}
			if !fresh && len(v.queue) > 1 && v.queue[1].pts <= t {
				p.dropped++
				v.queue = v.queue[1:]
				releaseV(f)
				p.cond.Broadcast()
				continue
			}
			v.queue = v.queue[1:]
			p.cond.Broadcast()
			if f.img == nil && f.yuv == nil {
				continue
			}
			// the frame keeps its planes while shown (converted on
			// demand, CurrentFrame); the one it replaces gives them back
			releaseShownLocked(p.shown)
			p.shown = &Frame{Img: f.img, PTS: f.pts, Dur: f.dur, yuv: f.yuv}
			f.yuv = nil
			v.surfaceActive = false
			v.showNext = false
			p.shownSeek = p.seekGen
			p.frameGen++
			fresh = false
			w, h := 0, 0
			if f.img != nil {
				w, h = f.img.Rect.Dx(), f.img.Rect.Dy()
			} else {
				w, h = displaySize(p.shown.yuv)
			}
			if w > 0 && h > 0 && (p.width == 0 || p.height == 0) {
				p.width, p.height = w, h
			}
		}
		if len(v.queue) > 0 && p.clockRun {
			if v.queue[0].yuv != nil && v.queue[0].yuv.IsSurface() {
				// Autonomous surfacePacer drives real-time Surface frames;
				// only wake the page loop per frame when rvfc or a virtual
				// clock needs it.
				if !pacer && surfNext > 0 {
					next = surfNext
				}
			} else {
				d := time.Duration(float64(v.queue[0].pts-t) / math.Max(p.rate, 0.0625))
				if d < 0 {
					d = 0
				}
				next = d
			}
		}
	}
	// audio without an output: consume in time
	// (the clock stops at the duration: data past it, such as the
	// padding of a last AAC frame, is consumed there)
	atEnd := p.duration > 0 && p.duration != DurationInf && t >= p.duration
	if a := p.a; a != nil && a.out == nil && a.seekGen == p.seekGen {
		for len(a.queue) > 0 {
			b := a.queue[0]
			if !atEnd && b.PTS+b.Duration() > t || !p.clockRun && !(atEnd && a.eos) {
				break
			}
			a.queue = a.queue[1:]
			a.queued -= b.Duration()
			p.cond.Broadcast()
		}
	}

	if a := p.a; a != nil && a.out != nil && a.eos && len(a.queue) == 0 && !a.writing && !a.outEnded {
		if played, _ := a.out.Position(); played >= a.written {
			// rebase while the audio clock still counts, then hand
			// over to the wall clock
			p.rebaseWallLocked()
			a.outEnded = true
		}
	}

	// readiness
	ready := HaveNothing
	if p.metadata {
		ready = HaveMetadata
		cur := !seekPending && (p.v == nil || p.shown != nil && p.shownSeek == p.seekGen || p.v.eos) &&
			(p.a == nil || p.a.ready || p.a.eos)
		if cur {
			ready = HaveCurrentData
			// hysteresis: starting needs a few frames queued, a running
			// clock only stops when a queue runs dry
			if p.enoughLocked() || p.clockRun && !p.underflowLocked(t) {
				ready = HaveEnoughData
			}
		}
	}
	// an unknown duration (streamed resource without one in its
	// headers) becomes the end of the data once the whole resource is
	// demuxed, as Chromium's demuxer reports at end of stream
	if p.duration == DurationInf && p.progSrc != nil && p.metadata && !seekPending &&
		(p.v == nil || p.v.eos) && (p.a == nil || p.a.eos) {
		if _, complete := p.progSrc.Size(); complete {
			end := time.Duration(0)
			if p.v != nil {
				end = max(end, p.v.maxEnd)
			}
			if p.a != nil {
				end = max(end, p.a.maxEnd)
			}
			if end > 0 {
				p.duration = end
			}
		}
	}
	// ended: every track drained and the clock past the last data
	ended := false
	if p.metadata && !seekPending && p.err == nil {
		// (the clock stops at the duration: a last frame reaching past it,
		// as B-frame streams whose PTS start one frame late have, ends
		// there)
		vDone := p.v == nil || p.v.eos && len(p.v.queue) == 0 && (p.shown == nil || t >= p.shown.PTS+p.shown.Dur || atEnd || !p.clockRun && p.ended)
		aDone := p.a == nil || p.a.eos && len(p.a.queue) == 0 && !p.a.writing && (p.a.out == nil || p.a.outEnded || p.a.outFail) && (t >= p.a.end-time.Millisecond || atEnd)
		if p.a != nil && p.a.eos && len(p.a.queue) == 0 && !p.a.writing && p.a.out == nil && (t >= p.a.end || atEnd) {
			aDone = true
		}
		if p.v != nil && p.v.eos && len(p.v.queue) == 0 && p.shown == nil {
			vDone = true
		}
		ended = vDone && aDone && (p.v != nil || p.a != nil)
		if ended && p.duration != DurationInf && p.duration > 0 && t < p.duration && (p.v == nil || p.shown == nil) && p.a != nil {
			// audio shorter than the declared duration: wait out the clock
			ended = t >= p.a.end || atEnd
		}
	}
	if ended && !p.ended {
		p.stopClockLocked(now)
		p.ended = true
	} else if !ended {
		p.ended = false
	}

	// clock: runs while playing with data; stalls (waiting) on underflow
	underflow := p.playing && !p.ended && ready < HaveEnoughData && !(ready >= HaveCurrentData && p.drainingLocked())
	switch {
	case p.playing && !p.ended && !seekPending && ready >= HaveEnoughData:
		p.waiting = false
		p.startClockLocked(now)
	case p.playing && !p.ended && !seekPending && ready >= HaveCurrentData && p.drainingLocked():
		// the end of the data is reached: play it out
		p.waiting = false
		p.startClockLocked(now)
	case underflow:
		if p.clockRun {
			p.stopClockLocked(now)
		}
		p.waiting = ready >= HaveMetadata && !seekPending
	default:
		if !p.playing || p.ended {
			p.stopClockLocked(now)
		}
		p.waiting = false
	}
	p.lastReady = ready
	if p.clockRun && next < 0 {
		next = 250 * time.Millisecond
	}
	if p.clockRun && p.a != nil && p.a.out == nil {
		// wake when the audio data runs out
		if d := p.a.end - t; d > 0 && (next < 0 || d < next) {
			next = d
		}
	}
	if p.clockRun && p.v != nil && p.shown != nil && len(p.v.queue) == 0 {
		if d := p.shown.PTS + p.shown.Dur - t; d > 0 && (next < 0 || d < next) {
			next = d
		}
	}
	if next < 0 {
		next = 0
	}
	var surfLayer uint32
	if p.v != nil && p.v.curLayer != 0 && p.v.surfaceActive && p.shown != nil && p.shown.Surface {
		surfLayer = p.v.curLayer
	}
	return State{
		Metadata:     p.metadata,
		Duration:     p.duration,
		HasVideo:     p.v != nil,
		HasAudio:     p.a != nil,
		Width:        p.width,
		Height:       p.height,
		Ready:        ready,
		Position:     t,
		Ended:        p.ended,
		Err:          p.err,
		FrameGen:     p.frameGen,
		SeekDone:     p.seekDone,
		Waiting:      p.waiting,
		NextWake:     next,
		Dropped:      p.dropped,
		Decoded:      p.decoded,
		SurfaceLayer: surfLayer,
	}
}

// enoughLocked: the decoded queues hold enough to start or keep playing.
func (p *Player) enoughLocked() bool {
	if v := p.v; v != nil && !v.eos {
		minV := min(3, p.cfg.VideoQueue)
		if v.curLayer != 0 && v.surfaceActive {
			// SurfaceFlinger already holds lookahead buffers in flight.
			minV = 1
		}
		if len(v.queue) < minV {
			return false
		}
	}
	if a := p.a; a != nil && !a.eos && a.queued < 200*time.Millisecond && len(a.queue) < 8 {
		return false
	}
	return true
}

// underflowLocked: a track ran out of decoded data at t while playing.
func (p *Player) underflowLocked(t time.Duration) bool {
	if v := p.v; v != nil && !v.eos && len(v.queue) == 0 && (p.shown == nil || t >= p.shown.PTS+p.shown.Dur) {
		return true
	}
	if a := p.a; a != nil && !a.eos && len(a.queue) == 0 && (a.out == nil && t >= a.end || a.out != nil && p.audioDrainedLocked()) {
		return true
	}
	return false
}

// audioDrainedLocked: the output played everything written.
func (p *Player) audioDrainedLocked() bool {
	a := p.a
	if a == nil || a.out == nil {
		return true
	}
	played, _ := a.out.Position()
	return played >= a.written
}

// drainingLocked: no more data will come for the tracks that are short
// of data (end of stream), so playback continues to the end.
func (p *Player) drainingLocked() bool {
	if v := p.v; v != nil && !v.eos {
		minV := min(3, p.cfg.VideoQueue)
		if v.curLayer != 0 && v.surfaceActive {
			minV = 1
		}
		if len(v.queue) < minV {
			return false
		}
	}
	if a := p.a; a != nil && !a.eos && a.queued < 200*time.Millisecond {
		return false
	}
	return true
}

func releaseV(f *vframe) {
	if f.yuv != nil {
		f.yuv.Release()
		f.yuv = nil
	}
}

// convert turns a decoded frame into RGBA at its display size.
func convert(f *video.Frame) *image.RGBA {
	w, h := displaySize(f)
	if w <= 0 || h <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if w == f.Width && h == f.Height {
		video.ToRGBA(img, f)
	} else {
		video.ToRGBAScaled(img, img.Rect, f)
	}
	return img
}
