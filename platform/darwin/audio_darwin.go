//go:build darwin && !ios

package darwin

// AudioQueue audio output (platform.AudioStream) over purego: no cgo.
//
// A stream owns an output AudioQueue (interleaved float32 linear PCM at
// the requested rate/channels) with a few small buffers. The queue calls
// back on its own internal thread whenever it has finished with a
// buffer; the callback refills it from the Go-side ring that Write feeds
// and re-enqueues it right away (when the ring is empty it enqueues a
// short silence chunk instead). Every enqueued chunk is recorded in an
// audiobuf.Timeline; Position maps the queue's sample time (which counts
// the silence too, and stops while paused) back to real frames played.
//
// Flush bumps a generation counter and calls AudioQueueReset: buffers
// returned by the reset are re-primed once the reset returns (enqueueing
// during a reset is an error), and the timeline restarts at the queue's
// current sample time, which runs on across the reset.
//
// The queue follows the system's default output device by itself. If it
// stops running without being asked to (device gone) or enqueueing
// fails, the stream ends with ErrAudioLost.

import (
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"

	"browser/internal/brand"
	"browser/platform/internal/audiobuf"
	"browser/platform/internal/ptypes"
)

const fwAudioToolbox = "/System/Library/Frameworks/AudioToolbox.framework/AudioToolbox"

// CoreAudio constants.
const (
	kAudioFormatLinearPCM                   = 0x6C70636D // 'lpcm'
	kAudioFormatFlagIsFloat                 = 1 << 0
	kAudioFormatFlagIsPacked                = 1 << 3
	kAudioQueueProperty_IsRunning           = 0x6171726E // 'aqrn'
	kAudioQueueProperty_ChannelLayout       = 0x6171636C // 'aqcl'
	kAudioChannelLayoutTag_UseChannelBitmap = 1 << 16

	kAudioQueueErr_EnqueueDuringReset = -66632
	kAudioFormatUnsupportedDataFormat = 0x666D743F // 'fmt?'
	kAudioQueueErr_InvalidParameter   = -66687
)

// audioStreamBasicDescription is AudioStreamBasicDescription (40 bytes).
type audioStreamBasicDescription struct {
	SampleRate       float64
	FormatID         uint32
	FormatFlags      uint32
	BytesPerPacket   uint32
	FramesPerPacket  uint32
	BytesPerFrame    uint32
	ChannelsPerFrame uint32
	BitsPerChannel   uint32
	Reserved         uint32
}

// audioChannelLayout is AudioChannelLayout with one (unused) channel
// description slot (32 bytes, sizeof in C).
type audioChannelLayout struct {
	Tag      uint32
	Bitmap   uint32
	NumDescs uint32
	Desc     [5]uint32 // AudioChannelDescription
}

// audioTimeStamp is AudioTimeStamp (64 bytes).
type audioTimeStamp struct {
	SampleTime    float64
	HostTime      uint64
	RateScalar    float64
	WordClockTime uint64
	SMPTE         [24]byte
	Flags         uint32
	Reserved      uint32
}

// audioQueueBuffer mirrors the head of AudioQueueBuffer (64-bit layout).
type audioQueueBuffer struct {
	Capacity uint32
	_        uint32
	Data     uintptr
	ByteSize uint32
	_        uint32
	UserData uintptr
}

var (
	aqNewOutput            func(format unsafe.Pointer, cb, user, runLoop, mode uintptr, flags uint32, out unsafe.Pointer) int32
	aqAllocateBuffer       func(q uintptr, size uint32, out unsafe.Pointer) int32
	aqEnqueueBuffer        func(q, buf uintptr, nDescs uint32, descs uintptr) int32
	aqStart                func(q, startTime uintptr) int32
	aqPause                func(q uintptr) int32
	aqStop                 func(q uintptr, immediate bool) int32
	aqReset                func(q uintptr) int32
	aqDispose              func(q uintptr, immediate bool) int32
	aqGetCurrentTime       func(q, timeline uintptr, ts unsafe.Pointer, disc unsafe.Pointer) int32
	aqSetProperty          func(q uintptr, id uint32, data unsafe.Pointer, size uint32) int32
	aqGetProperty          func(q uintptr, id uint32, data unsafe.Pointer, size unsafe.Pointer) int32
	aqAddPropertyListener  func(q uintptr, id uint32, proc, user uintptr) int32
	aqRemovePropertyListen func(q uintptr, id uint32, proc, user uintptr) int32

	aqOutputCB   uintptr // purego callback: void (*)(void *user, AudioQueueRef, AudioQueueBufferRef)
	aqListenerCB uintptr // purego callback: void (*)(void *user, AudioQueueRef, AudioQueuePropertyID)

	audioLoadOnce sync.Once
	audioLoadErr  error
)

// loadAudio binds AudioToolbox (lazily; a missing symbol is an error).
func loadAudio() error {
	audioLoadOnce.Do(func() { audioLoadErr = doLoadAudio() })
	return audioLoadErr
}

func doLoadAudio() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("darwin: binding AudioToolbox: %v", r)
		}
	}()
	lib, err := purego.Dlopen(fwAudioToolbox, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return fmt.Errorf("darwin: dlopen %s: %w", fwAudioToolbox, err)
	}
	var firstErr error
	bind := func(fptr any, name string) {
		if firstErr != nil {
			return
		}
		sym, err := purego.Dlsym(lib, name)
		if err != nil || sym == 0 {
			firstErr = fmt.Errorf("darwin: missing symbol %s: %v", name, err)
			return
		}
		purego.RegisterFunc(fptr, sym)
	}
	bind(&aqNewOutput, "AudioQueueNewOutput")
	bind(&aqAllocateBuffer, "AudioQueueAllocateBuffer")
	bind(&aqEnqueueBuffer, "AudioQueueEnqueueBuffer")
	bind(&aqStart, "AudioQueueStart")
	bind(&aqPause, "AudioQueuePause")
	bind(&aqStop, "AudioQueueStop")
	bind(&aqReset, "AudioQueueReset")
	bind(&aqDispose, "AudioQueueDispose")
	bind(&aqGetCurrentTime, "AudioQueueGetCurrentTime")
	bind(&aqSetProperty, "AudioQueueSetProperty")
	bind(&aqGetProperty, "AudioQueueGetProperty")
	bind(&aqAddPropertyListener, "AudioQueueAddPropertyListener")
	bind(&aqRemovePropertyListen, "AudioQueueRemovePropertyListener")
	if firstErr != nil {
		return firstErr
	}
	// One callback each for all streams (purego callbacks are a finite,
	// never-freed resource); user data is a registry key.
	aqOutputCB = purego.NewCallback(audioOutputCallback)
	aqListenerCB = purego.NewCallback(audioListenerCallback)
	return nil
}

// osStatusError is a failed AudioToolbox call.
type osStatusError struct {
	op     string
	status int32
}

func (e *osStatusError) Error() string {
	s := uint32(e.status)
	if b := [4]byte{byte(s >> 24), byte(s >> 16), byte(s >> 8), byte(s)}; isFourCC(b) {
		return fmt.Sprintf("audioqueue: %s: OSStatus '%s'", e.op, b[:])
	}
	return fmt.Sprintf("audioqueue: %s: OSStatus %d", e.op, e.status)
}

func isFourCC(b [4]byte) bool {
	for _, c := range b {
		if c < 0x20 || c > 0x7E {
			return false
		}
	}
	return true
}

// Registry of live streams, keyed by the user-data value given to the
// queue (never a Go pointer).
var (
	audioRegMu  sync.Mutex
	audioReg    = map[uintptr]*AudioStream{}
	audioNextID uintptr
)

func lookupAudio(id uintptr) *AudioStream {
	audioRegMu.Lock()
	defer audioRegMu.Unlock()
	return audioReg[id]
}

const audioNumBuffers = 3

type aqBuf struct {
	ref      uintptr // AudioQueueBufferRef
	enqueued bool
	gen      uint64
	real     int // real frames in the buffer
	total    int // frames in the buffer
}

// AudioStream is an AudioQueue playback stream. It implements
// platform.AudioStream; all methods are goroutine-safe.
type AudioStream struct {
	cfg       ptypes.AudioConfig
	ring      *audiobuf.Ring
	id        uintptr
	q         uintptr
	bufFrames int // capacity of each buffer
	silFrames int // silence chunk enqueued on underrun

	// opMu serialises control operations; Position holds it shared so
	// that the queue is never disposed under a clock read.
	opMu sync.RWMutex

	mu        sync.Mutex // guards the fields below; never held across AudioQueue calls
	bufs      [audioNumBuffers]aqBuf
	gen       uint64
	resetting bool
	closing   bool
	paused    bool
	tl        audiobuf.Timeline // enqueued frames (queue sample time - devOff) -> real frames
	devOff    int64             // queue sample time at the current timeline origin
	played    int64             // last Position result
	at        time.Time
	inReal    int // current-generation real frames enqueued, not yet completed
	inTotal   int // frames enqueued, not yet completed

	closeOnce sync.Once
}

// OpenAudio opens an output AudioQueue on the default output device. It
// returns an error wrapping ErrNoAudio when no output is available.
func OpenAudio(c ptypes.AudioConfig) (*AudioStream, error) {
	if err := ptypes.ValidAudioConfig(c); err != nil {
		return nil, err
	}
	if err := loadAudio(); err != nil {
		return nil, errors.Join(ptypes.ErrNoAudio, err)
	}
	c.ChannelMask = audiobuf.ChannelMask(c)
	c.TargetLatency = audiobuf.ClampLatency(c.TargetLatency)
	if c.Name == "" {
		c.Name = brand.Name
	}
	bufDur := min(max(c.TargetLatency/5, 10*time.Millisecond), 50*time.Millisecond)
	s := &AudioStream{
		cfg:       c,
		bufFrames: audiobuf.Frames(bufDur, c.SampleRate),
		at:        time.Now(),
	}
	s.silFrames = min(s.bufFrames, audiobuf.Frames(10*time.Millisecond, c.SampleRate))
	ringDur := max(c.TargetLatency-audioNumBuffers*bufDur, 2*bufDur)
	s.ring = audiobuf.NewRing(c.Channels, audiobuf.Frames(ringDur, c.SampleRate))

	audioRegMu.Lock()
	audioNextID++
	s.id = audioNextID
	audioReg[s.id] = s
	audioRegMu.Unlock()

	if err := s.open(); err != nil {
		s.teardown()
		return nil, err
	}
	return s, nil
}

func (s *AudioStream) open() error {
	c := s.cfg
	asbd := &audioStreamBasicDescription{
		SampleRate:       float64(c.SampleRate),
		FormatID:         kAudioFormatLinearPCM,
		FormatFlags:      kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked,
		BytesPerPacket:   uint32(4 * c.Channels),
		FramesPerPacket:  1,
		BytesPerFrame:    uint32(4 * c.Channels),
		ChannelsPerFrame: uint32(c.Channels),
		BitsPerChannel:   32,
	}
	var q uintptr
	if st := aqNewOutput(unsafe.Pointer(asbd), aqOutputCB, s.id, 0, 0, 0, unsafe.Pointer(&q)); st != 0 || q == 0 {
		return openError("AudioQueueNewOutput", st)
	}
	s.q = q
	if c.Channels > 2 || c.ChannelMask != ptypes.DefaultChannelMask(c.Channels) {
		// CoreAudio's channel bitmap uses the WAVE mask bits.
		l := &audioChannelLayout{Tag: kAudioChannelLayoutTag_UseChannelBitmap, Bitmap: c.ChannelMask}
		aqSetProperty(q, kAudioQueueProperty_ChannelLayout, unsafe.Pointer(l), uint32(unsafe.Sizeof(*l)))
	}
	for i := range s.bufs {
		var ref uintptr
		if st := aqAllocateBuffer(q, uint32(s.bufFrames*4*c.Channels), unsafe.Pointer(&ref)); st != 0 || ref == 0 {
			return openError("AudioQueueAllocateBuffer", st)
		}
		s.bufs[i].ref = ref
	}
	aqAddPropertyListener(q, kAudioQueueProperty_IsRunning, aqListenerCB, s.id)
	// Prime every buffer (silence until Write supplies audio) and start.
	s.mu.Lock()
	var refs []uintptr
	for i := range s.bufs {
		refs = append(refs, s.fillLocked(i))
	}
	s.mu.Unlock()
	for _, ref := range refs {
		if st := aqEnqueueBuffer(q, ref, 0, 0); st != 0 {
			return openError("AudioQueueEnqueueBuffer", st)
		}
	}
	if st := aqStart(q, 0); st != 0 {
		return openError("AudioQueueStart", st)
	}
	return nil
}

func openError(op string, st int32) error {
	e := &osStatusError{op, st}
	if uint32(st) == kAudioFormatUnsupportedDataFormat || st == kAudioQueueErr_InvalidParameter {
		return errors.Join(ptypes.ErrAudioFormat, e)
	}
	return errors.Join(ptypes.ErrNoAudio, e)
}

// fillLocked fills buffer i from the ring (or with a silence chunk),
// marks it enqueued and returns its ref; the caller enqueues it after
// releasing s.mu.
func (s *AudioStream) fillLocked(i int) uintptr {
	b := &s.bufs[i]
	ab := (*audioQueueBuffer)(audioPtr(b.ref))
	ch := s.cfg.Channels
	frames := min(int(ab.Capacity)/(4*ch), s.bufFrames)
	data := unsafe.Slice((*float32)(audioPtr(ab.Data)), frames*ch)
	real := s.ring.Read(data) / ch
	total := real
	if real == 0 {
		total = s.silFrames
		clear(data[:total*ch])
	}
	ab.ByteSize = uint32(total * ch * 4)
	b.enqueued, b.gen, b.real, b.total = true, s.gen, real, total
	s.tl.Submit(total, real)
	s.inReal += real
	s.inTotal += total
	return b.ref
}

// unfillLocked undoes fillLocked for a buffer that could not be
// enqueued.
func (s *AudioStream) unfillLocked(ref uintptr) {
	for i := range s.bufs {
		if b := &s.bufs[i]; b.ref == ref && b.enqueued {
			b.enqueued = false
			if b.gen == s.gen {
				s.inReal -= b.real
			}
			s.inTotal -= b.total
		}
	}
}

// audioOutputCallback runs on the queue's thread when a buffer is done.
func audioOutputCallback(user, q, ref uintptr) {
	s := lookupAudio(user)
	if s == nil {
		return
	}
	defer func() { recover() }() // never unwind into AudioToolbox
	s.mu.Lock()
	idx := -1
	for i := range s.bufs {
		if s.bufs[i].ref == ref {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return
	}
	b := &s.bufs[idx]
	if b.enqueued {
		b.enqueued = false
		s.inTotal -= b.total
		if b.gen == s.gen {
			s.inReal -= b.real
		}
	}
	if s.closing || s.resetting {
		s.mu.Unlock()
		return
	}
	s.fillLocked(idx)
	s.mu.Unlock()
	if st := aqEnqueueBuffer(q, ref, 0, 0); st != 0 {
		s.mu.Lock()
		s.unfillLocked(ref)
		lost := !s.closing && !s.resetting && st != kAudioQueueErr_EnqueueDuringReset
		s.mu.Unlock()
		if lost {
			s.ring.Close(errors.Join(ptypes.ErrAudioLost, &osStatusError{"AudioQueueEnqueueBuffer", st}))
		}
	}
}

// audioListenerCallback runs when kAudioQueueProperty_IsRunning changes.
func audioListenerCallback(user, q uintptr, id uint32) {
	s := lookupAudio(user)
	if s == nil || id != kAudioQueueProperty_IsRunning {
		return
	}
	if s.isRunning() {
		return
	}
	// Pause/Stop/Reset can toggle the property transiently: confirm a
	// little later, off the queue's thread.
	go func() {
		time.Sleep(200 * time.Millisecond)
		s.opMu.Lock()
		defer s.opMu.Unlock()
		s.mu.Lock()
		expected := s.closing || s.paused
		s.mu.Unlock()
		if !expected && s.q != 0 && !s.isRunning() {
			s.ring.Close(errors.Join(ptypes.ErrAudioLost, errors.New("audioqueue: queue stopped (output device lost)")))
		}
	}()
}

func (s *AudioStream) isRunning() bool {
	var v, size uint32 = 0, 4
	if s.q == 0 || aqGetProperty(s.q, kAudioQueueProperty_IsRunning, unsafe.Pointer(&v), unsafe.Pointer(&size)) != 0 {
		return false
	}
	return v != 0
}

// audioPtr converts an address owned by AudioToolbox into a pointer.
func audioPtr(u uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&u))
}

// teardown disposes of the queue and unregisters the stream.
func (s *AudioStream) teardown() {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	if s.q != 0 {
		aqRemovePropertyListen(s.q, kAudioQueueProperty_IsRunning, aqListenerCB, s.id)
		aqStop(s.q, true)
		aqDispose(s.q, true)
	}
	audioRegMu.Lock()
	delete(audioReg, s.id)
	audioRegMu.Unlock()
}

// --- AudioStream methods ---------------------------------------------------

// Write queues interleaved samples; see platform.AudioStream.
func (s *AudioStream) Write(p []float32) (int, error) { return s.ring.Write(p) }

// Writable returns the frames Write accepts without blocking.
func (s *AudioStream) Writable() int { return s.ring.Writable() }

// Position returns the real frames played and when that was observed:
// the queue's current sample time (which stops while paused and counts
// the silence chunks too) mapped through the enqueue timeline.
func (s *AudioStream) Position() (int64, time.Time) {
	p, at, _ := s.position()
	return p, at
}

// position also reports whether the queue clock could be read.
func (s *AudioStream) position() (int64, time.Time, bool) {
	s.opMu.RLock()
	defer s.opMu.RUnlock()
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()
	var st float64
	var err error = ptypes.ErrAudioClosed
	if !closing {
		st, _, err = s.currentSampleTime()
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		return s.played, s.at, false
	}
	s.played = s.tl.Played(int64(st) - s.devOff)
	s.at = now
	return s.played, s.at, true
}

// Latency returns the delay for the next sample written: ring plus
// enqueued frames.
func (s *AudioStream) Latency() time.Duration {
	s.mu.Lock()
	in := s.inTotal
	s.mu.Unlock()
	return audiobuf.Duration(int64(s.ring.Buffered()+in), s.cfg.SampleRate)
}

func (s *AudioStream) closedErr() error {
	if err := s.ring.Err(); err != nil {
		return err
	}
	return nil
}

// Pause stops playback, keeping queued samples.
func (s *AudioStream) Pause() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.closedErr(); err != nil {
		return err
	}
	s.mu.Lock()
	s.paused = true
	s.at = time.Now()
	s.mu.Unlock()
	if st := aqPause(s.q); st != 0 {
		return errors.Join(ptypes.ErrAudioLost, &osStatusError{"AudioQueuePause", st})
	}
	return nil
}

// Resume restarts playback.
func (s *AudioStream) Resume() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.closedErr(); err != nil {
		return err
	}
	s.mu.Lock()
	s.paused = false
	s.at = time.Now()
	s.mu.Unlock()
	if st := aqStart(s.q, 0); st != 0 {
		err := errors.Join(ptypes.ErrAudioLost, &osStatusError{"AudioQueueStart", st})
		s.ring.Close(err)
		return err
	}
	return nil
}

// Flush discards queued, unplayed samples.
func (s *AudioStream) Flush() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := s.closedErr(); err != nil {
		return err
	}
	t0, _, err0 := s.currentSampleTime()
	s.mu.Lock()
	s.gen++
	s.inReal = 0
	s.resetting = true
	if err0 == nil {
		s.played = s.tl.Played(int64(t0) - s.devOff)
	}
	s.at = time.Now()
	s.mu.Unlock()
	s.ring.Discard()
	st := aqReset(s.q)
	// The queue's sample time runs on across the reset; the discarded
	// frames will never play, so restart the timeline at the current
	// sample time. Then re-prime every buffer the reset handed back.
	t1, _, err1 := s.currentSampleTime()
	s.mu.Lock()
	s.resetting = false
	s.tl.Reset(s.played)
	switch {
	case err1 == nil:
		s.devOff = int64(t1)
	case err0 == nil:
		s.devOff = int64(t0)
	}
	var refs []uintptr
	for i := range s.bufs {
		if !s.bufs[i].enqueued {
			refs = append(refs, s.fillLocked(i))
		}
	}
	paused := s.paused
	s.mu.Unlock()
	for _, ref := range refs {
		if est := aqEnqueueBuffer(s.q, ref, 0, 0); est != 0 {
			s.mu.Lock()
			s.unfillLocked(ref)
			s.mu.Unlock()
			if st == 0 {
				st = est
			}
		}
	}
	if !paused {
		aqStart(s.q, 0)
	}
	if st != 0 {
		err := errors.Join(ptypes.ErrAudioLost, &osStatusError{"AudioQueueReset", st})
		s.ring.Close(err)
		return err
	}
	return nil
}

// Drain blocks until every queued sample has been played.
func (s *AudioStream) Drain() error {
	if err := s.ring.WaitEmpty(); err != nil {
		return err
	}
	t := time.NewTicker(5 * time.Millisecond)
	defer t.Stop()
	for {
		if err := s.ring.Err(); err != nil {
			return err
		}
		p, _, clockOK := s.position()
		s.mu.Lock()
		done := s.inReal == 0 && (!clockOK || p >= s.tl.SubmittedReal())
		s.mu.Unlock()
		if done && s.ring.Buffered() == 0 {
			return nil
		}
		select {
		case <-s.ring.Done():
		case <-t.C:
		}
	}
}

// Close stops playback and releases the stream.
func (s *AudioStream) Close() error {
	s.closeOnce.Do(func() {
		s.ring.Close(ptypes.ErrAudioClosed)
		s.opMu.Lock()
		defer s.opMu.Unlock()
		s.teardown()
	})
	return nil
}

// Done is closed when the stream ends (Close or device loss).
func (s *AudioStream) Done() <-chan struct{} { return s.ring.Done() }

// Err reports why the stream ended (nil while open).
func (s *AudioStream) Err() error { return s.ring.Err() }

// Config returns the stream's format (with defaults filled in).
func (s *AudioStream) Config() ptypes.AudioConfig { return s.cfg }

// currentSampleTime returns the queue's timeline position (in frames
// since the queue first started rendering) and whether it was
// discontinuous. The caller holds opMu (or owns the queue).
func (s *AudioStream) currentSampleTime() (float64, bool, error) {
	var ts audioTimeStamp
	var disc uint8
	if st := aqGetCurrentTime(s.q, 0, unsafe.Pointer(&ts), unsafe.Pointer(&disc)); st != 0 {
		return 0, false, &osStatusError{"AudioQueueGetCurrentTime", st}
	}
	return ts.SampleTime, disc != 0, nil
}
