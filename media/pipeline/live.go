package pipeline

// Live playback of a MediaStream (srcObject; videoconferencing design
// seat 12, WEB-MEDIA). Unlike Player there is nothing to demux, decode,
// buffer or seek: video is newest-frame-wins (a frame replaces the one
// not yet painted), audio goes to the output through a short bounded
// queue per input (drop-oldest past MaxLiveAudioQueue, so a stalled
// device costs at most that much latency and never blocks the capture
// goroutines that push).
//
// Threading: Push* and AudioInput methods may be called from any
// goroutine and never block. Update, CurrentFrame, SetPlaying, SetVolume
// and Close are called from the page loop. One goroutine writes the audio
// output while there are audio inputs.

import (
	"image"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"browser/media"
	"browser/media/codec/video"
)

const (
	// LiveSampleRate and LiveChannels are the output format of live
	// audio (inputs at other rates/layouts are converted).
	LiveSampleRate = 48000
	LiveChannels   = 2
	// MaxLiveAudioQueue bounds the audio queued per input; past it the
	// oldest samples are dropped down to liveAudioTarget.
	MaxLiveAudioQueue = 200 * time.Millisecond
	liveAudioTarget   = 40 * time.Millisecond
	// MaxLiveAudioInputs bounds the mixed inputs (audio tracks).
	MaxLiveAudioInputs = 64
	liveChunk          = LiveSampleRate / 100 // 10 ms output frames
	liveFrameBuffers   = 3                    // RGBA images rotated for painting
)

// LiveConfig configures a Live.
type LiveConfig struct {
	// Notify is called from any goroutine when the state changed (a new
	// frame, a size change); calls are coalesced until the next Update.
	Notify func()
	// OpenAudio opens the audio output (nil: audio is discarded).
	OpenAudio AudioOpener
	// Now is the clock (nil: time.Now).
	Now func() time.Time
}

// LiveState is what Live.Update reports.
type LiveState struct {
	HasFrame      bool // a video frame arrived since the last Reset
	Width, Height int  // its natural size
	FrameGen      uint64
	Position      time.Duration // time played (the clock runs while playing)
	Frames        int           // frames received
	Dropped       int           // frames replaced before they were painted
}

// Live plays live video frames and audio chunks.
type Live struct {
	cfg LiveConfig

	notifyPending atomic.Bool

	mu        sync.Mutex
	cond      *sync.Cond
	pending   *video.Frame // newest frame not yet taken for painting
	seq       uint64       // frames received
	cur       *video.Frame // frame being shown (taken from pending)
	curSeq    uint64
	shownSeq  uint64 // frame converted into shown
	width     int
	height    int
	dropped   int
	shown     *image.RGBA // cur at its display size (CurrentFrame)
	imgs      [liveFrameBuffers]*image.RGBA
	imgNext   int
	sc        *image.RGBA // cur at the painted size (CurrentFrameScaled)
	scSeq     uint64
	scImgs    [liveFrameBuffers]*image.RGBA
	scNext    int
	red       reducer // page loop (CurrentFrameScaled)
	playing   bool
	clockRun  bool
	anchor    time.Time
	played    time.Duration
	volume    float32
	muted     bool
	inputs    []*LiveAudioIn
	writerRun bool
	closed    bool

	// written by the audio goroutine only
	out     AudioStream
	outFail bool
}

// NewLive creates a live player (paused).
func NewLive(cfg LiveConfig) *Live {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	l := &Live{cfg: cfg, volume: 1}
	l.cond = sync.NewCond(&l.mu)
	return l
}

func (l *Live) notify() {
	if l.cfg.Notify != nil && l.notifyPending.CompareAndSwap(false, true) {
		l.cfg.Notify()
	}
}

// PushVideo offers a frame (any goroutine). Frames that arrive faster
// than the page paints replace each other.
func (l *Live) PushVideo(f *video.Frame, captured time.Time) {
	if f == nil || f.Width <= 0 || f.Height <= 0 || f.Width > media.MaxVideoWidth || f.Height > media.MaxVideoHeight {
		return
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	if l.pending != nil {
		l.dropped++
	}
	l.pending = f
	l.seq++
	w, h := f.Width, f.Height
	if f.DisplayWidth > 0 && f.DisplayHeight > 0 && f.DisplayWidth <= media.MaxVideoWidth && f.DisplayHeight <= media.MaxVideoHeight {
		w, h = f.DisplayWidth, f.DisplayHeight
	}
	l.width, l.height = w, h
	l.mu.Unlock()
	l.notify()
}

// ResetVideo forgets the current frame (the video track changed or
// ended without a replacement: paint nothing until the next frame).
func (l *Live) ResetVideo() {
	l.mu.Lock()
	l.pending, l.shown, l.cur, l.sc = nil, nil, nil, nil
	l.seq, l.shownSeq, l.curSeq, l.scSeq = 0, 0, 0, 0
	l.width, l.height = 0, 0
	l.mu.Unlock()
	l.notify()
}

// Update reports the state (page loop).
func (l *Live) Update() LiveState {
	l.notifyPending.Store(false)
	l.mu.Lock()
	defer l.mu.Unlock()
	return LiveState{HasFrame: l.seq > 0, Width: l.width, Height: l.height, FrameGen: l.seq,
		Position: l.positionLocked(), Frames: int(l.seq), Dropped: l.dropped}
}

func (l *Live) positionLocked() time.Duration {
	p := l.played
	if l.clockRun {
		p += l.cfg.Now().Sub(l.anchor)
	}
	return p
}

// Position returns the time played so far.
func (l *Live) Position() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.positionLocked()
}

// takeLocked returns the frame to show: the newest one while playing
// (or before any was shown); while paused the frame shown when pausing
// stays.
func (l *Live) takeLocked() (*video.Frame, uint64) {
	if l.pending != nil && (l.playing || l.cur == nil) {
		l.cur, l.curSeq = l.pending, l.seq
		l.pending = nil
	}
	return l.cur, l.curSeq
}

// HasCurrentFrame reports whether CurrentFrame would return a frame,
// without converting one (page loop).
func (l *Live) HasCurrentFrame() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cur != nil || l.pending != nil
}

// CurrentFrame returns the frame to paint (nil: none yet) converted to
// RGBA at its display size; while paused the frame shown when pausing
// stays. The image stays valid until two later frames were converted.
func (l *Live) CurrentFrame() *image.RGBA {
	l.mu.Lock()
	f, seq := l.takeLocked()
	if f == nil || l.shown != nil && l.shownSeq == seq {
		img := l.shown
		if f == nil {
			img = nil
		}
		l.mu.Unlock()
		return img
	}
	img := l.imgs[l.imgNext]
	l.mu.Unlock()
	img = convertInto(img, f)
	l.mu.Lock()
	if seq == l.curSeq && !l.closed {
		l.imgs[l.imgNext] = img
		l.imgNext = (l.imgNext + 1) % liveFrameBuffers
		l.shown, l.shownSeq = img, seq
	}
	l.mu.Unlock()
	return img
}

// CurrentFrameScaled is CurrentFrame converted straight to w x h pixels
// (the size it is painted at), so that a large frame shown small is not
// converted at full size and then scaled down again by the painter. It
// returns CurrentFrame's image when w x h is the display size or an
// enlargement past maxScaleUpArea (left to the painter). The image stays
// valid until two later scaled frames were converted.
func (l *Live) CurrentFrameScaled(w, h int) *image.RGBA {
	l.mu.Lock()
	f, seq := l.takeLocked()
	if f == nil {
		l.mu.Unlock()
		return nil
	}
	dw, dh := displaySize(f)
	if w <= 0 || h <= 0 || w == dw && h == dh || (w > dw || h > dh) && !scaleUp(w, h) {
		l.mu.Unlock()
		return l.CurrentFrame()
	}
	if s := l.sc; s != nil && l.scSeq == seq && s.Rect.Dx() == w && s.Rect.Dy() == h {
		l.mu.Unlock()
		return s
	}
	img := l.scImgs[l.scNext]
	l.mu.Unlock()
	if img == nil || img.Rect.Dx() != w || img.Rect.Dy() != h {
		img = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	video.ToRGBAScaled(img, img.Rect, l.red.reduce(f, w, h))
	l.mu.Lock()
	if seq == l.curSeq && !l.closed {
		l.scImgs[l.scNext] = img
		l.scNext = (l.scNext + 1) % liveFrameBuffers
		l.sc, l.scSeq = img, seq
	}
	l.mu.Unlock()
	return img
}

// maxScaleUpArea bounds the painted size a frame is converted at when it
// is enlarged (4K); larger enlargements are left to the painter. A player
// then keeps at most liveFrameBuffers scaled images of 4K area (about
// 100 MiB), less than shrinking a frame at the largest size the decoders
// accept already allows.
const maxScaleUpArea = 3840 * 2160

// scaleUp reports whether a frame painted enlarged at w x h is converted
// straight to that size. Converting YUV to RGBA at the painted size is
// cheaper than converting at the frame's size and letting the painter
// scale the RGBA up (a bilinear pattern fill, through any clip mask, on
// every frame): a phone shows 360p video at 1080 device pixels.
func scaleUp(w, h int) bool { return int64(w)*int64(h) <= maxScaleUpArea }

// reducer halves 8-bit 4:2:0 frames with a 2x2 box (fast, SWAR) until
// they are less than twice the target size, so that the scaled RGBA
// conversion that follows filters at most about 2x2 samples per pixel
// (its general area filter costs several times more per source sample).
// The scratch frames are reused; the result is valid until the next call.
type reducer struct {
	bufs [2]video.Frame
}

func (r *reducer) reduce(f *video.Frame, w, h int) *video.Frame {
	if f.BitDepth != 8 || f.ChromaShiftX != 1 || f.ChromaShiftY != 1 || f.HighBitDepth() || w <= 0 || h <= 0 {
		return f
	}
	for i := 0; i < 4 && f.Width >= 2*w && f.Height >= 2*h; i++ {
		d := &r.bufs[i&1]
		hw, hh := f.Width/2, f.Height/2
		d.Width, d.Height = hw, hh
		video.ScaleI420(d, f, image.Rect(0, 0, 2*hw, 2*hh), video.ScaleBox)
		d.Color = f.Color
		f = d
	}
	return f
}

// displaySize is the size f is shown at (its display size when valid).
func displaySize(f *video.Frame) (w, h int) {
	if f.DisplayWidth > 0 && f.DisplayHeight > 0 && f.DisplayWidth <= media.MaxVideoWidth && f.DisplayHeight <= media.MaxVideoHeight {
		return f.DisplayWidth, f.DisplayHeight
	}
	return f.Width, f.Height
}

// convertInto converts f to RGBA at its display size, reusing img when
// its size matches.
func convertInto(img *image.RGBA, f *video.Frame) *image.RGBA {
	w, h := displaySize(f)
	if img == nil || img.Rect.Dx() != w || img.Rect.Dy() != h {
		img = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	if w == f.Width && h == f.Height {
		video.ToRGBA(img, f)
	} else {
		video.ToRGBAScaled(img, img.Rect, f)
	}
	return img
}

// SetPlaying starts or stops the clock and the audio (page loop). While
// paused audio is discarded and the shown frame stays.
func (l *Live) SetPlaying(b bool) {
	l.mu.Lock()
	if b == l.playing {
		l.mu.Unlock()
		return
	}
	l.playing = b
	now := l.cfg.Now()
	if b {
		l.clockRun, l.anchor = true, now
	} else if l.clockRun {
		l.played += now.Sub(l.anchor)
		l.clockRun = false
	}
	for _, in := range l.inputs {
		in.clearLocked()
	}
	l.cond.Broadcast()
	l.mu.Unlock()
	l.notify()
}

// SetVolume sets the output gain (page loop).
func (l *Live) SetVolume(v float64, muted bool) {
	if v < 0 || v != v {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	l.mu.Lock()
	l.volume, l.muted = float32(v), muted
	l.mu.Unlock()
}

// ReopenAudio makes the writer open a new output before its next write
// (the element was routed into a Web Audio graph).
func (l *Live) ReopenAudio() {
	l.mu.Lock()
	l.outFail = false
	if l.out != nil {
		out := l.out
		l.out = nil
		go out.Close()
	}
	l.mu.Unlock()
}

// Close stops the audio goroutine and releases the output.
func (l *Live) Close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	l.pending, l.shown, l.cur, l.sc = nil, nil, nil, nil
	l.imgs, l.scImgs = [liveFrameBuffers]*image.RGBA{}, [liveFrameBuffers]*image.RGBA{}
	l.inputs = nil
	if l.clockRun {
		l.played += l.cfg.Now().Sub(l.anchor)
		l.clockRun = false
	}
	var out AudioStream
	if !l.writerRun { // else the writer closes it
		out, l.out = l.out, nil
	}
	l.cond.Broadcast()
	l.mu.Unlock()
	if out != nil {
		out.Close()
	}
}

// ---------------------------------------------------------------- audio

// LiveAudioIn is one audio input (track) of a Live.
type LiveAudioIn struct {
	l       *Live
	buf     []float32 // queued output-format frames (interleaved stereo)
	removed bool
	// linear resampler state (input rate != output rate)
	rate  int
	pos   float64 // next output frame, in input frames of the coming chunk
	lastL float32
	lastR float32
}

// AudioInput adds an audio input (nil past MaxLiveAudioInputs or after
// Close).
func (l *Live) AudioInput() *LiveAudioIn {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || len(l.inputs) >= MaxLiveAudioInputs {
		return nil
	}
	in := &LiveAudioIn{l: l}
	l.inputs = append(l.inputs, in)
	if !l.writerRun && l.cfg.OpenAudio != nil {
		l.writerRun = true
		go l.audioWriter()
	}
	return in
}

// Remove detaches the input.
func (in *LiveAudioIn) Remove() {
	if in == nil {
		return
	}
	l := in.l
	l.mu.Lock()
	in.removed = true
	in.buf = nil
	for i, x := range l.inputs {
		if x == in {
			l.inputs = slices.Delete(l.inputs, i, i+1) // zeroes the tail: the input must not stay reachable
			break
		}
	}
	l.cond.Broadcast()
	l.mu.Unlock()
}

func (in *LiveAudioIn) clearLocked() { in.buf = in.buf[:0] }

// Push queues interleaved samples (any goroutine; copies data; never
// blocks). Mono is duplicated, more than two channels keep the first
// two; other rates are resampled linearly.
func (in *LiveAudioIn) Push(data []float32, rate, channels int) {
	if in == nil || rate <= 0 || rate > 384000 || channels <= 0 || channels > 32 || len(data) < channels {
		return
	}
	l := in.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if in.removed || l.closed || !l.playing || !l.writerRun {
		return
	}
	frames := len(data) / channels
	if frames > rate { // at most one second per call
		frames = rate
	}
	at := func(i int) (float32, float32) {
		s := data[i*channels:]
		if channels == 1 {
			return s[0], s[0]
		}
		return s[0], s[1]
	}
	if rate == LiveSampleRate {
		for i := 0; i < frames; i++ {
			a, b := at(i)
			in.buf = append(in.buf, a, b)
		}
	} else {
		if in.rate != rate {
			in.rate, in.pos = rate, 0
		}
		step := float64(rate) / LiveSampleRate
		// input frame -1 is the previous chunk's last frame
		x := func(i int) (float32, float32) {
			if i < 0 {
				return in.lastL, in.lastR
			}
			return at(i)
		}
		for in.pos < float64(frames-1) {
			i0 := int(math.Floor(in.pos))
			fr := float32(in.pos - float64(i0))
			a0, b0 := x(i0)
			a1, b1 := x(i0 + 1)
			in.buf = append(in.buf, a0+(a1-a0)*fr, b0+(b1-b0)*fr)
			in.pos += step
		}
		in.pos -= float64(frames)
		in.lastL, in.lastR = at(frames - 1)
	}
	maxFrames := int(MaxLiveAudioQueue.Seconds() * LiveSampleRate)
	if n := len(in.buf) / LiveChannels; n > maxFrames {
		keep := int(liveAudioTarget.Seconds() * LiveSampleRate)
		in.buf = append(in.buf[:0], in.buf[(n-keep)*LiveChannels:]...)
	}
	l.cond.Broadcast()
}

// audioWriter mixes the inputs 10 ms at a time into the output.
func (l *Live) audioWriter() {
	mix := make([]float32, liveChunk*LiveChannels)
	for {
		l.mu.Lock()
		for !l.closed && !l.readyLocked() {
			l.cond.Wait()
		}
		if l.closed {
			l.writerRun = false
			out := l.out
			l.out = nil
			l.mu.Unlock()
			if out != nil {
				out.Close()
			}
			return
		}
		clear(mix)
		for _, in := range l.inputs {
			n := min(len(in.buf), len(mix))
			for i := 0; i < n; i++ {
				mix[i] += in.buf[i]
			}
			in.buf = append(in.buf[:0], in.buf[n:]...)
		}
		gain := l.volume
		if l.muted {
			gain = 0
		}
		out, fail := l.out, l.outFail
		l.mu.Unlock()
		for i := range mix {
			v := mix[i] * gain
			if v > 1 {
				v = 1
			} else if v < -1 {
				v = -1
			}
			mix[i] = v
		}
		if out == nil && !fail {
			o, err := l.cfg.OpenAudio(LiveSampleRate, LiveChannels)
			l.mu.Lock()
			if err != nil || o == nil {
				l.outFail = true
			} else if l.closed {
				go o.Close()
			} else {
				l.out = o
				out = o
			}
			l.mu.Unlock()
		}
		if out != nil {
			if _, err := out.Write(mix); err != nil {
				l.mu.Lock()
				if l.out == out {
					l.out = nil
					l.outFail = true
				}
				l.mu.Unlock()
				out.Close()
			}
		}
	}
}

// readyLocked reports whether some input has 10 ms queued.
func (l *Live) readyLocked() bool {
	for _, in := range l.inputs {
		if len(in.buf) >= liveChunk*LiveChannels {
			return true
		}
	}
	return false
}
