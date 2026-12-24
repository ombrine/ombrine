package darwin

// VoiceProcessingIO, portable parts: AudioUnit constants and struct
// layouts, the lock-free rings shared with the real-time callbacks, the
// lock-free callback registry, the voice output stream (ptypes.AudioStream
// fed to the unit's render callback) and its format conversion. The
// AudioUnit itself is in capture_vpio_darwin.go.
//
// Real-time rule: everything a CoreAudio I/O callback calls here
// (rtRing.write/read, rtCapture.put, rtPlayback.render, rtRegistry.enter
// and leave) only touches preallocated memory and atomics: no allocation,
// no lock, no channel operation, no blocking.

import (
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"browser/platform/internal/ptypes"
)

// AudioUnit component description of the voice-processing I/O unit.
var (
	kAudioUnitTypeOutput               = fourCC("auou")
	kAudioUnitSubTypeVoiceProcessingIO = fourCC("vpio")
	kAudioUnitManufacturerApple        = fourCC("appl")
)

// AudioUnit scopes, elements and property ids (AudioUnitProperties.h,
// AUComponent.h).
const (
	kAudioUnitScopeGlobal = 0
	kAudioUnitScopeInput  = 1
	kAudioUnitScopeOutput = 2

	// vpioBusOutput is element 0, the speaker side: the render callback
	// feeds its input scope. vpioBusInput is element 1, the microphone
	// side: its output scope carries the processed microphone signal.
	vpioBusOutput = 0
	vpioBusInput  = 1

	kAudioUnitPropertyStreamFormat           = 8
	kAudioUnitPropertyLatency                = 12
	kAudioUnitPropertyMaximumFramesPerSlice  = 14
	kAudioUnitPropertySetRenderCallback      = 23
	kAudioUnitPropertyShouldAllocateBuffer   = 51
	kAudioOutputUnitPropertyCurrentDevice    = 2000
	kAudioOutputUnitPropertyIsRunning        = 2001
	kAudioOutputUnitPropertyEnableIO         = 2003
	kAudioOutputUnitPropertySetInputCallback = 2005

	kAUVoiceIOPropertyBypassVoiceProcessing                = 2100
	kAUVoiceIOPropertyVoiceProcessingEnableAGC             = 2101
	kAUVoiceIOPropertyMuteOutput                           = 2104
	kAUVoiceIOPropertyOtherAudioDuckingConfiguration       = 2108 // macOS 14+
	kAUVoiceIOOtherAudioDuckingLevelMin                    = 10
	kAudioUnitRenderActionOutputIsSilence                  = 1 << 4
	kAudioUnitErrCannotDoInCurrentContext            int32 = -10863
	kAudioUnitErrTooManyFramesToProcess              int32 = -10874
	kAudioUnitErrFormatNotSupported                  int32 = -10868
	kAudioUnitErrUnauthorized                        int32 = -10847
	kAudioComponentErrInstanceInvalidated            int32 = -66749
	kAudioComponentErrNotPermitted                   int32 = -66748
)

// CoreAudio device properties used for latency.
var (
	kAudioDevicePropertyLatency         = fourCC("ltnc")
	kAudioDevicePropertySafetyOffset    = fourCC("saft")
	kAudioDevicePropertyBufferFrameSize = fourCC("fsiz")
)

// VPIO sizes.
const (
	// vpioMaxFrames is the largest slice the unit may ask for in one
	// callback (kAudioUnitProperty_MaximumFramesPerSlice); the input
	// buffer is preallocated for it.
	vpioMaxFrames = 4096
	// vpioUnitChannels: the unit runs mono on both buses (its processed
	// microphone signal is mono); capture duplicates to the requested
	// channel count, the voice output downmixes.
	vpioUnitChannels = 1
	// maxVPIO bounds the voice-processing units open at once.
	maxVPIO = 4
)

// audioComponentDescription is AudioComponentDescription (20 bytes).
type audioComponentDescription struct {
	Type, SubType, Manufacturer, Flags, FlagsMask uint32
}

func vpioDescription() audioComponentDescription {
	return audioComponentDescription{Type: kAudioUnitTypeOutput, SubType: kAudioUnitSubTypeVoiceProcessingIO,
		Manufacturer: kAudioUnitManufacturerApple}
}

// auRenderCallbackStruct is AURenderCallbackStruct (16 bytes).
type auRenderCallbackStruct struct{ Proc, RefCon uintptr }

// audioBuffer is AudioBuffer (16 bytes).
type audioBuffer struct {
	NumberChannels uint32
	DataByteSize   uint32
	Data           uintptr
}

// audioBufferList1 is an AudioBufferList with one buffer (24 bytes: the
// UInt32 count is padded to the 8-byte alignment of AudioBuffer).
type audioBufferList1 struct {
	NumberBuffers uint32
	_             uint32
	Buffers       [1]audioBuffer
}

// duckingConfig is AUVoiceIOOtherAudioDuckingConfiguration (Boolean,
// padding, UInt32 level: 8 bytes).
type duckingConfig struct {
	EnableAdvanced uint8
	_              [3]byte
	Level          uint32
}

// maxRenderBuffers bounds the AudioBuffers of a render callback's list.
const maxRenderBuffers = 16

// renderListBuffers returns how many AudioBuffers an AudioBufferList
// header announces, given that size bytes of it are readable; lists that
// are too long or truncated are refused. The list comes from the OS.
func renderListBuffers(count uint32, size int) (int, bool) {
	if count > maxRenderBuffers || size < 8 || int(count) > (size-8)/16 {
		return 0, false
	}
	return int(count), true
}

// renderListSize is the byte size of an AudioBufferList with n buffers.
func renderListSize(n int) int { return 8 + 16*n }

// vpioStatusError maps a failed AudioUnit call.
func vpioStatusError(op string, st int32) error {
	switch st {
	case kAudioComponentErrInstanceInvalidated:
		return errors.Join(ptypes.ErrDeviceLost, &captureStatusError{op, st})
	case kAudioComponentErrNotPermitted, kAudioUnitErrUnauthorized:
		return errors.Join(ptypes.ErrCaptureDenied, &captureStatusError{op, st})
	case kAudioUnitErrFormatNotSupported:
		return errors.Join(ptypes.ErrCaptureFormat, &captureStatusError{op, st})
	}
	return statusError(op, st)
}

// ---------------------------------------------------------------- rings

// rtRing is a single-producer, single-consumer float32 ring. One thread
// writes and one reads; head and tail are atomics (each owned by one
// side), so neither side locks or allocates. head and tail sit on
// separate cache lines.
type rtRing struct {
	buf  []float32
	mask uint64
	_    [48]byte
	head atomic.Uint64 // samples written (producer only)
	_    [56]byte
	tail atomic.Uint64 // samples read (consumer only)
	_    [56]byte
}

// Ring sizes, in samples.
const (
	rtRingMin = 64
	rtRingMax = 1 << 22
)

// newRTRing returns a ring holding at least samples samples (rounded up
// to a power of two, clamped to [rtRingMin, rtRingMax]).
func newRTRing(samples int) *rtRing {
	n := rtRingMin
	for n < samples && n < rtRingMax {
		n <<= 1
	}
	return &rtRing{buf: make([]float32, n), mask: uint64(n - 1)}
}

func (r *rtRing) size() int { return len(r.buf) }

// buffered returns the samples written and not yet read (either side).
func (r *rtRing) buffered() int { return int(r.head.Load() - r.tail.Load()) }

// write (producer) copies a prefix of p that fits, rounded down to a
// multiple of gran samples, and returns its length.
func (r *rtRing) write(p []float32, gran int) int {
	h := r.head.Load()
	free := len(r.buf) - int(h-r.tail.Load())
	n := min(len(p), free)
	if gran > 1 {
		n -= n % gran
	}
	if n <= 0 {
		return 0
	}
	i := int(h & r.mask)
	c := copy(r.buf[i:], p[:n])
	copy(r.buf, p[c:n])
	r.head.Store(h + uint64(n))
	return n
}

// read (consumer) moves up to len(p) samples, rounded down to a multiple
// of gran, into p and returns the count.
func (r *rtRing) read(p []float32, gran int) int {
	t := r.tail.Load()
	n := min(len(p), int(r.head.Load()-t))
	if gran > 1 {
		n -= n % gran
	}
	if n <= 0 {
		return 0
	}
	i := int(t & r.mask)
	c := copy(p[:n], r.buf[i:])
	copy(p[c:n], r.buf)
	r.tail.Store(t + uint64(n))
	return n
}

// discard (consumer) drops up to n samples and returns the count.
func (r *rtRing) discard(n int) int {
	t := r.tail.Load()
	n = max(min(n, int(r.head.Load()-t)), 0)
	r.tail.Store(t + uint64(n))
	return n
}

// rtCapture is the capture side: the unit's input callback produces
// (put), Read consumes (take). When the reader falls behind, the callback
// drops what does not fit and raises overflow; the reader then drops the
// oldest audio down to half the ring, so the buffered delay stays below
// the ring's span (ptypes.MaxAudioCaptureBuffer).
type rtCapture struct {
	ring     *rtRing
	ch       int
	frames   atomic.Int64 // frames captured since the start (dropped ones included)
	at       atomic.Int64 // UnixNano of the last put
	overflow atomic.Bool
	dropped  atomic.Int64 // frames the callback could not store
}

func newRTCapture(channels, frames int) *rtCapture {
	channels = max(channels, 1)
	return &rtCapture{ring: newRTRing(channels * max(frames, 1)), ch: channels}
}

// put (real time) stores whole frames of p.
func (c *rtCapture) put(p []float32, now int64) {
	frames := len(p) / c.ch
	w := c.ring.write(p[:frames*c.ch], c.ch) / c.ch
	if w < frames {
		c.dropped.Add(int64(frames - w))
		c.overflow.Store(true)
	}
	c.frames.Add(int64(frames))
	c.at.Store(now)
}

// take (consumer) moves up to len(p)/ch whole frames into p without
// waiting and returns the samples moved.
func (c *rtCapture) take(p []float32) int {
	if c.overflow.Swap(false) {
		if extra := c.ring.buffered() - c.ring.size()/2; extra > 0 {
			c.ring.discard(extra + (c.ch-extra%c.ch)%c.ch)
		}
	}
	return c.ring.read(p, c.ch)
}

// bufferedFrames returns the frames waiting for Read.
func (c *rtCapture) bufferedFrames() int { return c.ring.buffered() / c.ch }

// position returns the frames captured and when the last arrived.
func (c *rtCapture) position() (int64, time.Time) {
	at := c.at.Load()
	if at == 0 {
		return c.frames.Load(), time.Now()
	}
	return c.frames.Load(), time.Unix(0, at)
}

// pollDelay is how long a reader or writer waiting for frames at rate
// sleeps before looking again (bounded to [1 ms, 20 ms]).
func pollDelay(frames, rate int) time.Duration {
	if rate <= 0 {
		return 20 * time.Millisecond
	}
	d := time.Duration(int64(max(frames, 0)) * int64(time.Second) / int64(rate))
	return min(max(d, time.Millisecond), 20*time.Millisecond)
}

// readFull fills p (outCh interleaved channels) from c, converting from
// the ring's channel count (equal counts copy; mono is duplicated; other
// counts average down or repeat the last channel). scratch is the
// caller's buffer (a multiple of c.ch samples). wait sleeps up to d and
// returns non-nil once the stream ended; the error is returned as is.
func (c *rtCapture) readFull(p []float32, outCh, rate int, scratch []float32, wait func(d time.Duration) error) (int, error) {
	filled := 0
	for filled < len(p) {
		need := (len(p) - filled) / outCh
		var n int
		if outCh == c.ch {
			n = c.take(p[filled:]) / c.ch
		} else {
			n = c.take(scratch[:min(need, len(scratch)/c.ch)*c.ch]) / c.ch
			mapChannels(p[filled:filled+n*outCh], scratch[:n*c.ch], c.ch, outCh)
		}
		filled += n * outCh
		if filled == len(p) {
			break
		}
		if err := wait(pollDelay(need-n, rate)); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// mapChannels converts interleaved frames from inCh to outCh channels:
// mono is repeated, a down-conversion averages the extra channels into
// the last output channel's mix, an up-conversion repeats the last input
// channel.
func mapChannels(dst, src []float32, inCh, outCh int) {
	frames := min(len(src)/inCh, len(dst)/outCh)
	for f := 0; f < frames; f++ {
		in, out := src[f*inCh:f*inCh+inCh], dst[f*outCh:f*outCh+outCh]
		switch {
		case inCh == 1:
			for i := range out {
				out[i] = in[0]
			}
		case outCh == 1:
			var s float32
			for _, v := range in {
				s += v
			}
			out[0] = s / float32(inCh)
		default:
			for i := range out {
				out[i] = in[min(i, inCh-1)]
			}
		}
	}
}

// rtPlayback is the voice output side: Write produces (push), the unit's
// render callback consumes (render). Flush and pause are requests the
// callback applies; the producer accounts for a pending flush at once.
type rtPlayback struct {
	ring      *rtRing
	capFrames int           // requested capacity (unit frames, mono)
	slice     atomic.Int64  // largest slice the callback asked for
	flushTo   atomic.Uint64 // head position a Flush discards up to
	paused    atomic.Bool
	stopped   atomic.Bool  // ended: render outputs silence
	played    atomic.Int64 // frames taken by the callback
	at        atomic.Int64 // UnixNano of the last render that played audio
	underruns atomic.Int64
}

func newRTPlayback(capFrames int) *rtPlayback {
	capFrames = max(capFrames, 1)
	// Twice the largest capacity: a flush the callback has not applied
	// yet still occupies space physically.
	return &rtPlayback{ring: newRTRing(2 * max(capFrames, 2*vpioMaxFrames)), capFrames: capFrames}
}

// capacity is the queue size: the requested one, but at least two of the
// slices the unit asks for (some devices run 4096-frame slices, which a
// 20 ms queue could never fill).
func (p *rtPlayback) capacity() int {
	return min(max(p.capFrames, 2*int(p.slice.Load())), p.ring.size()/2)
}

// render (real time) fills out with queued frames and silence after them
// and returns the frames that came from the queue.
func (p *rtPlayback) render(out []float32, now int64) int {
	t := p.ring.tail.Load()
	if f := p.flushTo.Load(); f > t {
		p.ring.tail.Store(f)
	}
	if int64(len(out)) > p.slice.Load() {
		p.slice.Store(int64(len(out))) // this callback is the only writer
	}
	n := 0
	if !p.paused.Load() && !p.stopped.Load() {
		n = p.ring.read(out, 1)
		if n > 0 {
			p.played.Add(int64(n))
			p.at.Store(now)
		}
		if n > 0 && n < len(out) {
			p.underruns.Add(1) // ran dry inside this buffer
		}
	}
	clear(out[n:])
	return n
}

// queued returns the frames written and not yet played (a pending flush
// counts as applied).
func (p *rtPlayback) queued() int {
	h := p.ring.head.Load()
	t := max(p.ring.tail.Load(), p.flushTo.Load())
	if t > h {
		return 0
	}
	return int(h - t)
}

func (p *rtPlayback) free() int { return max(p.capacity()-p.queued(), 0) }

// push (producer) queues a prefix of x that fits and returns its length.
func (p *rtPlayback) push(x []float32) int {
	return p.ring.write(x[:min(len(x), p.free())], 1)
}

// flush (any goroutine) discards everything queued so far.
func (p *rtPlayback) flush() { p.flushTo.Store(p.ring.head.Load()) }

// ---------------------------------------------------------------- conversion

// voiceConverter converts interleaved client frames to the unit's mono
// stream: channels are averaged (LFE left out), the rate is converted by
// linear interpolation (phase kept across calls).
type voiceConverter struct {
	inRate, outRate int
	ch              int
	weights         []float32
	step            float64
	pos             float64 // next output position relative to the next input chunk (>= -1)
	prev            float32 // last mono input sample of the previous chunk
	mono            []float32
}

// voiceChunkFrames bounds the client frames converted at once.
const voiceChunkFrames = 512

func newVoiceConverter(c ptypes.AudioConfig, outRate int) *voiceConverter {
	v := &voiceConverter{inRate: c.SampleRate, outRate: outRate, ch: c.Channels,
		weights: make([]float32, c.Channels), mono: make([]float32, voiceChunkFrames)}
	mask, k, count := c.EffectiveChannelMask(), 0, 0
	const lfe = 1 << 3
	for bit := uint32(1); bit != 0 && k < c.Channels; bit <<= 1 {
		if mask&bit == 0 {
			continue
		}
		if bit != lfe || c.Channels == 1 {
			v.weights[k] = 1
			count++
		}
		k++
	}
	if count == 0 {
		for i := range v.weights {
			v.weights[i] = 1
		}
		count = c.Channels
	}
	for i := range v.weights {
		v.weights[i] /= float32(count)
	}
	v.step = float64(c.SampleRate) / float64(outRate)
	return v
}

// maxOut bounds the output samples of convert for frames input frames.
func (v *voiceConverter) maxOut(frames int) int {
	return int(math.Ceil(float64(frames)*float64(v.outRate)/float64(v.inRate))) + 2
}

// convert appends the converted samples of src (at most
// voiceChunkFrames whole frames are used) to dst and returns it with the
// input samples used.
func (v *voiceConverter) convert(dst, src []float32) ([]float32, int) {
	frames := min(len(src)/v.ch, voiceChunkFrames)
	x := v.mono[:frames]
	for f := range x {
		var s float32
		for c, w := range v.weights {
			s += w * src[f*v.ch+c]
		}
		x[f] = s
	}
	if v.inRate == v.outRate {
		return append(dst, x...), frames * v.ch
	}
	p := v.pos
	for {
		i := int(math.Floor(p))
		if i+1 >= frames {
			break
		}
		a := v.prev
		if i >= 0 {
			a = x[i]
		}
		b := x[i+1]
		dst = append(dst, a+(b-a)*float32(p-float64(i)))
		p += v.step
	}
	if frames > 0 {
		v.prev = x[frames-1]
		v.pos = max(p-float64(frames), -1)
	}
	return dst, frames * v.ch
}

// ---------------------------------------------------------------- registry

// rtRegistry maps the user-data word of a real-time callback to its Go
// object without locks on the callback side. Keys carry a generation, so
// a stale callback after a slot was reused finds nothing.
type rtRegistry[T any] struct {
	mu    sync.Mutex // add and remove only
	gen   uint32
	slots [maxVPIO]rtSlot[T]
}

type rtSlot[T any] struct {
	active atomic.Int32 // callbacks inside enter/leave
	key    atomic.Uintptr
	p      atomic.Pointer[T]
	used   bool // guarded by rtRegistry.mu
}

// add stores v and returns its key (false when every slot is taken).
func (r *rtRegistry[T]) add(v *T) (uintptr, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.slots {
		s := &r.slots[i]
		if s.used {
			continue
		}
		r.gen++
		key := uintptr(r.gen)<<8 | uintptr(i+1)
		s.used = true
		s.p.Store(v)
		s.key.Store(key)
		return key, true
	}
	return 0, false
}

func (r *rtRegistry[T]) slot(key uintptr) *rtSlot[T] {
	i := int(key&0xff) - 1
	if i < 0 || i >= len(r.slots) {
		return nil
	}
	return &r.slots[i]
}

// enter (real time) returns the object for key, or nil; a non-nil result
// must be followed by leave(key). remove waits for leave.
func (r *rtRegistry[T]) enter(key uintptr) *T {
	s := r.slot(key)
	if s == nil {
		return nil
	}
	s.active.Add(1)
	if s.key.Load() != key {
		s.active.Add(-1)
		return nil
	}
	if v := s.p.Load(); v != nil {
		return v
	}
	s.active.Add(-1)
	return nil
}

// leave (real time) ends an enter that returned an object.
func (r *rtRegistry[T]) leave(key uintptr) {
	if s := r.slot(key); s != nil {
		s.active.Add(-1)
	}
}

// remove unpublishes key, then waits up to timeout for callbacks still
// inside enter/leave. It reports whether none is left (then memory the
// callbacks used may be freed); the slot is reused only then.
func (r *rtRegistry[T]) remove(key uintptr, timeout time.Duration) bool {
	s := r.slot(key)
	if s == nil || s.key.Load() != key {
		return true
	}
	s.key.Store(0)
	s.p.Store(nil)
	deadline := time.Now().Add(timeout)
	for s.active.Load() != 0 {
		if time.Now().After(deadline) {
			return false // the slot stays used: never reused
		}
		time.Sleep(time.Millisecond)
	}
	r.mu.Lock()
	s.used = false
	r.mu.Unlock()
	return true
}

// ---------------------------------------------------------------- callbacks

// rtPtr turns an address owned by the OS (or a test's buffer) into a
// pointer.
func rtPtr(u uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&u)) }

// vpioRT is the state the unit's real-time callbacks use. Everything is
// set up before the unit starts; the callbacks only read the fields and
// update atomics.
type vpioRT struct {
	ch     int // unit channels
	cap    *rtCapture
	outs   [maxVoiceOutputs]atomic.Pointer[voiceOut] // open voice outputs (nil: free slot), mixed
	mix    []float32                                 // render scratch for the second and later outputs
	inList *audioBufferList1                         // preallocated (C memory on macOS)
	inAddr uintptr                                   // inList's address
	inData []float32                                 // preallocated input samples, vpioMaxFrames*ch
	// renderInput pulls the microphone signal (AudioUnitRender on bus 1).
	renderInput func(flags, ts, frames, list uintptr) int32

	inputs, renders atomic.Int64 // callbacks so far
	errRun          atomic.Int32 // consecutive failed input renders
	lastErr         atomic.Int32
	lastCB          atomic.Int64 // UnixNano of the last input callback
}

// input is the body of the unit's input callback: render the microphone
// slice into the preallocated list and store it in the capture ring.
func (r *vpioRT) input(flags, ts uintptr, frames uint32) int32 {
	r.inputs.Add(1)
	now := time.Now().UnixNano()
	r.lastCB.Store(now)
	n := int(frames)
	if n <= 0 || n > vpioMaxFrames {
		r.lastErr.Store(kAudioUnitErrTooManyFramesToProcess)
		r.errRun.Add(1)
		return kAudioUnitErrTooManyFramesToProcess
	}
	want := n * r.ch
	r.inList.NumberBuffers = 1
	r.inList.Buffers[0] = audioBuffer{NumberChannels: uint32(r.ch), DataByteSize: uint32(4 * want),
		Data: uintptr(unsafe.Pointer(&r.inData[0]))}
	if st := r.renderInput(flags, ts, uintptr(frames), r.inAddr); st != 0 {
		r.lastErr.Store(st)
		r.errRun.Add(1)
		return 0
	}
	r.errRun.Store(0)
	b := r.inList.Buffers[0]
	k := min(int(b.DataByteSize/4), want)
	if r.inList.NumberBuffers < 1 || b.Data == 0 || k <= 0 {
		return 0
	}
	src := r.inData[:k]
	if b.Data != uintptr(unsafe.Pointer(&r.inData[0])) {
		src = unsafe.Slice((*float32)(rtPtr(b.Data)), k) // the unit supplied its own buffer
	}
	r.cap.put(src, now)
	return 0
}

// maxVoiceOutputs bounds the voice outputs of one capture: while a call
// runs, every output stream of the process plays through them (page
// media, Web Audio, call audio), so they all are in the echo reference.
const maxVoiceOutputs = 64

// render is the body of the unit's render callback (bus 0): the voice
// outputs' queued frames mixed, silence on underrun or without any.
func (r *vpioRT) render(flags uintptr, list uintptr) int32 {
	r.renders.Add(1)
	renderSilenceOr(flags, list, r.outs[:], r.mix)
	return 0
}

// renderSilenceOr fills the render list (first buffer; any other buffer
// gets silence) with the sum of the open outputs' queues, clipped to
// [-1, 1], or with silence when none plays, and flags silent output. The
// first output renders in place; the others go through mix (only its
// length is mixed: no allocation here). It reports whether audio was
// played. The list comes from the OS: the buffer count and sizes are
// bounded.
func renderSilenceOr(flags, list uintptr, outs []atomic.Pointer[voiceOut], mix []float32) bool {
	if list == 0 {
		return false
	}
	hdr := (*audioBufferList1)(rtPtr(list))
	n, ok := renderListBuffers(hdr.NumberBuffers, renderListSize(maxRenderBuffers))
	if !ok || n == 0 {
		return false
	}
	bufs := unsafe.Slice(&hdr.Buffers[0], n)
	played := 0
	for i := range bufs {
		b := &bufs[i]
		if b.Data == 0 {
			continue
		}
		out := unsafe.Slice((*float32)(rtPtr(b.Data)), min(b.DataByteSize, maxRenderBytes)/4)
		if i == 0 {
			played = mixVoices(out, outs, mix, time.Now().UnixNano())
		} else {
			clear(out)
		}
	}
	if played == 0 && flags != 0 {
		*(*uint32)(rtPtr(flags)) |= kAudioUnitRenderActionOutputIsSilence
	}
	return played > 0
}

// mixVoices (real time) fills out with the sum of the outputs' queued
// frames and returns the most frames any of them supplied.
func mixVoices(out []float32, outs []atomic.Pointer[voiceOut], mix []float32, now int64) int {
	played, rendered := 0, 0
	for i := range outs {
		o := outs[i].Load()
		if o == nil {
			continue
		}
		if rendered == 0 {
			played = o.pb.render(out, now) // silence after its frames
			rendered = 1
			continue
		}
		k := min(len(out), len(mix))
		n := o.pb.render(mix[:k], now)
		for j, v := range mix[:n] {
			out[j] += v
		}
		played = max(played, n)
		rendered++
	}
	if rendered == 0 {
		clear(out)
		return 0
	}
	if rendered > 1 {
		for j, v := range out[:played] {
			out[j] = min(max(v, -1), 1)
		}
	}
	return played
}

// maxRenderBytes bounds one render buffer (8 channels of vpioMaxFrames).
const maxRenderBytes = vpioMaxFrames * 4 * 8

// ---------------------------------------------------------------- voice output

// voiceOut is the ptypes.AudioStream returned by OpenVoiceOutput: Write
// converts to the unit's format and queues into an rtPlayback that the
// unit's render callback drains.
type voiceOut struct {
	cfg        ptypes.AudioConfig
	unitRate   int
	pb         *rtPlayback
	devLatency time.Duration
	detach     func(*voiceOut) // called once when the stream ends

	writeMu sync.Mutex // serialises Write (single producer)
	conv    *voiceConverter
	pending []float32 // converted, not yet queued
	pendIn  int       // client samples pending stands for

	wake chan struct{} // capacity 1: Resume/Flush happened
	done chan struct{}

	mu       sync.Mutex
	err      error // why the stream ended
	closed   bool
	doneOnce sync.Once
}

// Voice output buffering.
const (
	voiceDefaultLatency = 100 * time.Millisecond
	voiceMinLatency     = 20 * time.Millisecond
	voiceMaxLatency     = time.Second
)

// newVoiceOut makes the stream for a unit running at unitRate (mono).
func newVoiceOut(c ptypes.AudioConfig, unitRate int, devLatency time.Duration, detach func(*voiceOut)) (*voiceOut, error) {
	if err := ptypes.ValidAudioConfig(c); err != nil {
		return nil, err
	}
	if unitRate < ptypes.AudioMinRate || unitRate > ptypes.AudioMaxRate {
		return nil, ptypes.ErrAudioFormat
	}
	lat := c.TargetLatency
	if lat <= 0 {
		lat = voiceDefaultLatency
	}
	lat = min(max(lat, voiceMinLatency), voiceMaxLatency)
	v := &voiceOut{cfg: c, unitRate: unitRate, devLatency: devLatency, detach: detach,
		pb:   newRTPlayback(int(int64(unitRate) * int64(lat) / int64(time.Second))),
		conv: newVoiceConverter(c, unitRate), wake: make(chan struct{}, 1), done: make(chan struct{})}
	v.pending = make([]float32, 0, v.conv.maxOut(voiceChunkFrames))
	return v, nil
}

func (v *voiceOut) kick() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

// end stops the stream with err (the first reason is kept; Close always
// reports ErrAudioClosed afterwards).
func (v *voiceOut) end(err error, closing bool) {
	v.mu.Lock()
	if v.err == nil {
		v.err = err
	}
	if closing {
		v.closed = true
	}
	v.mu.Unlock()
	v.doneOnce.Do(func() {
		v.pb.stopped.Store(true)
		close(v.done)
		if v.detach != nil {
			v.detach(v)
		}
	})
}

// lose ends the stream because the capture (and its unit) went away.
func (v *voiceOut) lose() { v.end(ptypes.ErrAudioLost, false) }

func (v *voiceOut) Err() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return ptypes.ErrAudioClosed
	}
	return v.err
}

// wait sleeps up to d, or until Resume/Flush or the end.
func (v *voiceOut) wait(t *time.Timer, d time.Duration) {
	t.Reset(d)
	select {
	case <-t.C:
	case <-v.wake:
	case <-v.done:
	}
	t.Stop()
}

// toClient converts unit frames to client frames.
func (v *voiceOut) toClient(frames int64) int64 {
	return frames * int64(v.cfg.SampleRate) / int64(v.unitRate)
}

// Write queues interleaved client samples; it blocks while the queue is
// full (backpressure) and returns the samples consumed.
func (v *voiceOut) Write(p []float32) (int, error) {
	ch := v.cfg.Channels
	if len(p)%ch != 0 {
		return 0, ptypes.ErrAudioFormat
	}
	v.writeMu.Lock()
	defer v.writeMu.Unlock()
	var t *time.Timer
	done := 0
	for done < len(p) || len(v.pending) > 0 {
		if err := v.Err(); err != nil {
			v.pending, v.pendIn = v.pending[:0], 0
			return done, err
		}
		if len(v.pending) == 0 {
			var used int
			v.pending, used = v.conv.convert(v.pending[:0], p[done:])
			v.pendIn = used
			if len(v.pending) == 0 {
				done += used
				continue
			}
		}
		n := v.pb.push(v.pending)
		if n == len(v.pending) {
			done += v.pendIn
			v.pending, v.pendIn = v.pending[:0], 0
			continue
		}
		v.pending = v.pending[:copy(v.pending, v.pending[n:])]
		if t == nil {
			t = time.NewTimer(time.Hour)
			t.Stop()
		}
		d := 20 * time.Millisecond
		if !v.pb.paused.Load() {
			d = pollDelay(len(v.pending), v.unitRate)
		}
		v.wait(t, d)
	}
	return done, nil
}

// Writable returns the client frames Write would accept without blocking.
func (v *voiceOut) Writable() int {
	if v.Err() != nil {
		return 0
	}
	return int(v.toClient(int64(v.pb.free())))
}

// Position returns the client frames the unit has taken and when.
func (v *voiceOut) Position() (int64, time.Time) {
	played := v.toClient(v.pb.played.Load())
	if at := v.pb.at.Load(); at != 0 && !v.pb.paused.Load() && v.pb.queued() > 0 {
		return played, time.Unix(0, at)
	}
	return played, time.Now()
}

// Latency is the queued audio plus the output device latency.
func (v *voiceOut) Latency() time.Duration {
	return time.Duration(int64(v.pb.queued())*int64(time.Second)/int64(v.unitRate)) + v.devLatency
}

func (v *voiceOut) Pause() error {
	if err := v.Err(); err != nil {
		return err
	}
	v.pb.paused.Store(true)
	return nil
}

func (v *voiceOut) Resume() error {
	if err := v.Err(); err != nil {
		return err
	}
	v.pb.paused.Store(false)
	v.kick()
	return nil
}

func (v *voiceOut) Flush() error {
	if err := v.Err(); err != nil {
		return err
	}
	v.pb.flush()
	v.kick()
	return nil
}

// Drain waits until the callback has taken every queued frame.
func (v *voiceOut) Drain() error {
	var t *time.Timer
	for {
		if err := v.Err(); err != nil {
			return err
		}
		q := v.pb.queued()
		if q == 0 {
			return nil
		}
		if t == nil {
			t = time.NewTimer(time.Hour)
			t.Stop()
		}
		d := 20 * time.Millisecond
		if !v.pb.paused.Load() {
			d = pollDelay(q, v.unitRate)
		}
		v.wait(t, d)
	}
}

func (v *voiceOut) Close() error {
	v.end(ptypes.ErrAudioClosed, true)
	return nil
}

func (v *voiceOut) Done() <-chan struct{}      { return v.done }
func (v *voiceOut) Config() ptypes.AudioConfig { return v.cfg }

var _ ptypes.AudioStream = (*voiceOut)(nil)
